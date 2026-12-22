package invoke

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/zaentrum/zae/internal/capability"
	"github.com/zaentrum/zae/internal/exitcode"
)

// Following, and waiting.
//
// --follow keeps the stream a command declares open until Ctrl-C. Where the
// command names a key, zae makes the command's call again at each event and
// prints only the rows whose key it hasn't printed, so that a note telling a
// view to read again becomes the rows that are new; a row that changes in
// place is printed again where its key holds what changes. Where it names
// none, zae prints each event as it comes. A stream that breaks is opened
// again within 30 seconds, and the call made once.
//
// The call is made again, so it is a read: a command that declares a stream
// and is none is not run (capability.FollowChanges). And a service does not
// keep zae busy without an end: a stream that ends at once, before an event,
// is opened a few times, each after a longer wait, and then no more; and an
// event past its bound ends the command, and is not cut.
//
// --wait follows a state: zae makes the command's read every 5 seconds until
// what the command waits for holds, and prints what it read last.

var (
	// reopenFirst is how long zae waits before it opens a broken stream
	// again, the first time; it waits longer each time, and never more than
	// reopenMost.
	reopenFirst = time.Second
	reopenMost  = 30 * time.Second
	// A stream that ends before it sent an event, and sooner than atOnce
	// after it was opened, ended at once. zae opens it again, waiting longer
	// each time, and after reopenTries of them in a row no more: a route
	// that answers and closes is no stream, and zae does not call it, and
	// the command's read with it, for as long as it is left running.
	atOnce      = 5 * time.Second
	reopenTries = 5
	// waitEvery is how often --wait reads.
	waitEvery = 5 * time.Second
	// waitMost is the longest a command's wait may say it lasts, and how
	// long it lasts where neither the command nor --timeout says.
	waitMost = 60 * time.Minute
)

// maxEvent bounds one event of a stream, and so each line of it. An event
// past it is not cut: the command ends, and says so. A variable, so that a
// test is small.
var maxEvent = 1 << 20

// pause waits for d, or less where the session ends: false then.
func (r *run) pause(d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-r.s.ctx.Done():
		return false
	}
}

// rowKey is a row's key: the values at the key's paths, together.
func rowKey(key capability.OneOrPath, row any) string {
	parts := make([]string, len(key))
	for i, path := range key {
		parts[i] = word(at(row, path))
	}
	return strings.Join(parts, "\x00")
}

// follow keeps the command's stream open until Ctrl-C. printed are the rows
// the command's own call has printed already, of the part of its output that
// is its list.
func (r *run) follow(part *capability.Output, printed []any) int {
	f := r.cmd.Output.Follow
	seen := map[string]bool{}
	for _, row := range printed {
		seen[rowKey(f.Key, row)] = true
	}
	stream, err := build(r.cmd, spec{method: "GET", path: f.Stream}, r.in, nil, nil)
	if err != nil {
		return r.failed(err, nil)
	}

	wait, opened, said, empty := reopenFirst, false, false, 0
	for {
		resp, err := r.c.open(r.s.ctx, stream, "text/event-stream")
		switch {
		case r.s.interrupted():
			return r.s.exitCode()
		case passes(err):
			// The stream is not there right now: opened again, soon.
		case err != nil:
			return r.failed(err, stream)
		default:
			if opened && len(f.Key) > 0 {
				// Open again after a break: the call is made once, for what
				// the stream did not say meanwhile.
				if code, ok := r.readAgain(part, f, seen); !ok {
					resp.Body.Close()
					return code
				}
			}
			opened = true
			began, events := time.Now(), 0
			code, ok := r.events(resp.Body, func(data string) (int, bool) {
				events++
				if len(f.Key) > 0 {
					return r.readAgain(part, f, seen)
				}
				if r.cl.own.json {
					printAsItCame(stdout, []byte(data))
				} else if text := strings.TrimRight(cleanLines(data), "\n"); text != "" {
					fmt.Fprintln(stdout, text)
				}
				return exitcode.OK, true
			})
			resp.Body.Close()
			if !ok {
				return code
			}
			if r.s.interrupted() {
				return r.s.exitCode()
			}
			if events > 0 || time.Since(began) >= atOnce {
				// The stream was there, and broke: opened again as soon as
				// the first time.
				wait, said, empty = reopenFirst, false, 0
			} else if empty++; empty >= reopenTries {
				errf("failed: %s: its stream ended %d times in a row before it sent an event; zae stops opening it", r.name(), empty)
				return exitcode.Failed
			}
		}
		if r.s.interrupted() {
			return r.s.exitCode()
		}
		if !said {
			said = true
			errf("the stream of %s broke; opening it again", r.name())
		}
		if !r.pause(wait) {
			return r.s.exitCode()
		}
		if wait *= 2; wait > reopenMost {
			wait = reopenMost
		}
	}
}

// events reads server-sent events from a stream and hands each one's data to
// handle, until the stream ends or handle says to stop (ok false, with the
// exit code).
//
// One event is maxEvent at most, its lines together. A longer one is not cut
// and not skipped, and the stream is not opened again for it: the command
// ends with the line that names the bound.
func (r *run) events(body io.Reader, handle func(data string) (int, bool)) (code int, ok bool) {
	tooLarge := func() (int, bool) {
		errf("failed: %s: an event of its stream is larger than %s, the most zae reads of one; the stream was closed", r.name(), bytesText(float64(maxEvent)))
		return exitcode.Failed, false
	}
	// A line is as long as an event at most: the scanner's buffer starts
	// below the bound, which is the longest line it then takes.
	sc := bufio.NewScanner(body)
	sc.Buffer(make([]byte, 0, min(64<<10, maxEvent)), maxEvent)
	var data []string
	some, size := false, 0
	for sc.Scan() {
		line := sc.Text()
		switch {
		case line == "":
			if some {
				if code, ok := handle(strings.Join(data, "\n")); !ok {
					return code, false
				}
			}
			data, some, size = nil, false, 0
		case strings.HasPrefix(line, ":"):
			// A comment: what a service sends to keep the stream open.
		default:
			some = true
			if value, isData := strings.CutPrefix(line, "data:"); isData {
				if size += len(value) + 1; size > maxEvent {
					return tooLarge()
				}
				data = append(data, strings.TrimPrefix(value, " "))
			}
		}
	}
	if errors.Is(sc.Err(), bufio.ErrTooLong) {
		return tooLarge()
	}
	return exitcode.OK, true
}

// readAgain makes the command's call again and prints the rows whose key it
// hasn't printed, oldest first: a list has its newest row first, so the rows
// that are new are printed from the last of them to the first.
func (r *run) readAgain(part *capability.Output, f *capability.Follow, seen map[string]bool) (code int, ok bool) {
	var paged map[string]json.RawMessage
	if page := r.cmd.Page; page != nil {
		n := page.Default
		if n <= 0 {
			n = pageDefault
		}
		if r.cl.own.given["limit"] {
			n = r.cl.own.limit
		}
		paged = pageOf(page, n, 0, nil)
	}
	cl, err := build(r.cmd, r.spec(), r.in, paged, r.plan)
	if err != nil {
		return r.failed(err, nil), false
	}
	ans, err := r.c.send(r.s.ctx, cl)
	switch {
	case r.s.interrupted():
		return r.s.exitCode(), false
	case passes(err):
		return exitcode.OK, true // the next event reads again
	case err != nil:
		return r.failed(err, cl), false
	}
	rows := rowsOf(part, ans.value)
	var fresh []any
	for i := len(rows) - 1; i >= 0; i-- {
		if k := rowKey(f.Key, rows[i]); !seen[k] {
			seen[k] = true
			fresh = append(fresh, rows[i])
		}
	}
	switch {
	case len(fresh) == 0:
	case r.cl.own.json:
		for _, row := range fresh {
			printAsItCame(stdout, encode(row))
		}
	default:
		r.show.table(part, fresh, false)
	}
	return exitcode.OK, true
}

// waitFor follows what the command waits for, once its call is answered: it
// makes the wait's read every 5 seconds until `until` holds, and prints what
// it read last. `failed` is read on that same read, once `until` holds: one
// of its values ends the wait with exit 1, any other with exit 0. While
// `until` doesn't hold, `failed` isn't read, so what an earlier run left
// doesn't end the wait for the one asked for now. At its limit, or at
// --timeout, it prints where it stood and ends with exit 4. A read that gets
// no answer is made again. What it prints of a read is held to the call's
// answer as `until` is, so that a part of it may require that the read
// answers the request asked for, which where the time is up it doesn't.
func (r *run) waitFor(called *answer) int {
	w, own := r.cmd.Wait, &r.cl.own
	r.print(r.cmd.Output, called)
	if w.Read == nil {
		return exitcode.OK
	}
	deadline := time.Now().Add(waitLimit(w, own))
	until, failed := ofAnswer(w.Until, called.value), ofAnswer(w.Failed, called.value)
	out := answeredOutput(r.outputOf(w.Output, w.As), called.value)

	var last *answer
	for {
		ans, cl, err := r.read(w.Read)
		switch {
		case r.s.interrupted():
			return r.s.exitCode()
		case passes(err):
			// Made again.
		case err != nil:
			return r.failed(err, cl)
		default:
			last = ans
			if holds(until, ans.value) {
				r.print(out, ans)
				if conditioned(failed) && holds(failed, ans.value) {
					return exitcode.Failed
				}
				return exitcode.OK
			}
		}
		left := time.Until(deadline)
		if left <= 0 {
			if last != nil {
				r.print(out, last)
			}
			return exitcode.Undetermined
		}
		every := waitEvery
		if left < every {
			every = left
		}
		if !r.pause(every) {
			return r.s.exitCode()
		}
	}
}

// waitLimit is how long a wait lasts: as --timeout says, else as the command
// does, 60 minutes at most — and 60 minutes where neither says.
func waitLimit(w *capability.Wait, own *ownFlags) time.Duration {
	if own.given["timeout"] {
		return own.timeout
	}
	if limit := time.Duration(w.Limit); limit > 0 && limit < waitMost {
		return limit
	}
	return waitMost
}

// conditioned reports whether a when says anything: one without is, not or
// set holds for every answer, and as `failed` would fail every wait.
func conditioned(w *capability.When) bool {
	return w != nil && (len(w.Is) > 0 || len(w.Not) > 0 || w.Set != nil)
}

// ofAnswer puts the values of the call's own answer into a when: a value
// "{answer.<path>}" stands for what the answer holds at that path.
func ofAnswer(w *capability.When, answer any) *capability.When {
	if w == nil {
		return nil
	}
	out := *w
	put := func(values capability.OneOrMany) capability.OneOrMany {
		filled := make(capability.OneOrMany, len(values))
		for i, raw := range values {
			filled[i] = raw
			var text string
			if json.Unmarshal(raw, &text) != nil {
				continue
			}
			if path, ok := strings.CutPrefix(text, "{answer."); ok && strings.HasSuffix(path, "}") {
				filled[i] = encode(at(answer, strings.TrimSuffix(path, "}")))
			}
		}
		return filled
	}
	out.Is, out.Not = put(w.Is), put(w.Not)
	return &out
}

// answeredOutput is an output with every when in it put through ofAnswer:
// its sentences', its lines of a label and a value's and its sections'. o is
// left as it is declared, as with as it is another command's output.
func answeredOutput(o *capability.Output, answer any) *capability.Output {
	if o == nil {
		return nil
	}
	out := *o
	out.Lines, out.Fields, out.Sections = slices.Clone(o.Lines), slices.Clone(o.Fields), slices.Clone(o.Sections)
	for i := range out.Lines {
		out.Lines[i].When = ofAnswer(out.Lines[i].When, answer)
	}
	for i := range out.Fields {
		out.Fields[i].When = ofAnswer(out.Fields[i].When, answer)
	}
	for i := range out.Sections {
		sec := &out.Sections[i]
		sec.When, sec.Output = ofAnswer(sec.When, answer), *answeredOutput(&sec.Output, answer)
	}
	return &out
}
