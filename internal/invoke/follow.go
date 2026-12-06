package invoke

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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
// --wait follows a state: zae makes the command's read every 5 seconds until
// what the command waits for holds, and prints what it read last.

var (
	// reopenFirst is how long zae waits before it opens a broken stream
	// again, the first time; it waits longer each time, and never more than
	// reopenMost.
	reopenFirst = time.Second
	reopenMost  = 30 * time.Second
	// waitEvery is how often --wait reads.
	waitEvery = 5 * time.Second
	// waitMost is the longest a command's wait may say it lasts, and how
	// long it lasts where neither the command nor --timeout says.
	waitMost = 60 * time.Minute
)

// maxEventLine bounds one line of a stream.
const maxEventLine = 1 << 20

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

	wait, opened, said := reopenFirst, false, false
	for {
		resp, err := r.c.open(r.s.ctx, stream, "text/event-stream")
		var noAnswer *errNoAnswer
		switch {
		case r.s.interrupted():
			return r.s.exitCode()
		case errors.As(err, &noAnswer):
			// The stream is not there right now: opened again, soon.
		case err != nil:
			return r.failed(err, stream)
		default:
			wait, said = reopenFirst, false
			if opened && len(f.Key) > 0 {
				// Open again after a break: the call is made once, for what
				// the stream did not say meanwhile.
				if code, ok := r.readAgain(part, f, seen); !ok {
					resp.Body.Close()
					return code
				}
			}
			opened = true
			code, ok := r.events(resp.Body, func(data string) (int, bool) {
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
func (r *run) events(body io.Reader, handle func(data string) (int, bool)) (code int, ok bool) {
	sc := bufio.NewScanner(body)
	sc.Buffer(make([]byte, 64<<10), maxEventLine)
	var data []string
	some := false
	for sc.Scan() {
		line := sc.Text()
		switch {
		case line == "":
			if some {
				if code, ok := handle(strings.Join(data, "\n")); !ok {
					return code, false
				}
			}
			data, some = nil, false
		case strings.HasPrefix(line, ":"):
			// A comment: what a service sends to keep the stream open.
		default:
			some = true
			if value, isData := strings.CutPrefix(line, "data:"); isData {
				data = append(data, strings.TrimPrefix(value, " "))
			}
		}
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
	var noAnswer *errNoAnswer
	switch {
	case r.s.interrupted():
		return r.s.exitCode(), false
	case errors.As(err, &noAnswer):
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
// no answer is made again.
func (r *run) waitFor(called *answer) int {
	w, own := r.cmd.Wait, &r.cl.own
	r.print(r.cmd.Output, called)
	if w.Read == nil {
		return exitcode.OK
	}
	deadline := time.Now().Add(waitLimit(w, own))
	until, failed := ofAnswer(w.Until, called.value), ofAnswer(w.Failed, called.value)
	out := r.outputOf(w.Output, w.As)

	var last *answer
	for {
		ans, cl, err := r.read(w.Read)
		var noAnswer *errNoAnswer
		switch {
		case r.s.interrupted():
			return r.s.exitCode()
		case errors.As(err, &noAnswer):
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
