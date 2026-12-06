package invoke

import (
	"bytes"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zaentrum/zae/internal/exitcode"
)

// interrupts lets a test press Ctrl-C on the command that runs.
func interrupts(t *testing.T) func() {
	t.Helper()
	var mu sync.Mutex
	var to chan<- os.Signal
	was := notifySignals
	notifySignals = func(c chan<- os.Signal) func() {
		mu.Lock()
		to = c
		mu.Unlock()
		return func() {}
	}
	t.Cleanup(func() { notifySignals = was })
	return func() {
		mu.Lock()
		c := to
		mu.Unlock()
		c <- os.Interrupt
	}
}

// eventually waits until what holds, and fails the test where it never does.
func eventually(t *testing.T, what string, holds func() bool) {
	t.Helper()
	for i := 0; i < 400; i++ {
		if holds() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("it never came to: %s", what)
}

// quickly makes the pauses of following and waiting short for one test.
func quickly(t *testing.T) {
	t.Helper()
	wasReopen, wasEvery := reopenFirst, waitEvery
	reopenFirst, waitEvery = 10*time.Millisecond, 10*time.Millisecond
	t.Cleanup(func() { reopenFirst, waitEvery = wasReopen, wasEvery })
}

// watched is a buffer a test reads while the command that writes it runs.
type watched struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (w *watched) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.b.Write(p)
}

func (w *watched) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.b.String()
}

// running is a run of zae that goes on while the test does: what it has
// printed so far can be read, and how it ended once it has.
type running struct {
	out, errs *watched
	ended     chan int
}

// start runs `zae <service> <args…> --url <instance>` beside the test.
func (f *fake) start(t *testing.T, service string, args ...string) *running {
	t.Helper()
	r := &running{out: &watched{}, errs: &watched{}, ended: make(chan int, 1)}
	stdout, stderr = r.out, r.errs
	go func() { r.ended <- Run(service, append(args, "--url", f.URL)) }()
	t.Cleanup(func() { stdout, stderr = os.Stdout, os.Stderr })
	return r
}

// prints waits until the run has printed what, to stdout.
func (r *running) prints(t *testing.T, what string) {
	t.Helper()
	eventually(t, "zae prints "+what, func() bool { return strings.Contains(r.out.String(), what) })
}

// stream is a route that sends server-sent events as the test says.
type stream struct {
	connected chan struct{}
	events    chan string
	// breakNow ends the connection that is open, as a proxy that restarts
	// does.
	breakNow chan struct{}
}

func (f *fake) stream(route string) *stream {
	s := &stream{connected: make(chan struct{}, 16), events: make(chan string), breakNow: make(chan struct{})}
	f.on(route, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		fmt.Fprint(w, ": open\n\n")
		w.(http.Flusher).Flush()
		s.connected <- struct{}{}
		for {
			select {
			case e := <-s.events:
				fmt.Fprint(w, e)
				w.(http.Flusher).Flush()
			case <-s.breakNow:
				return
			case <-r.Context().Done():
				return
			}
		}
	})
	return s
}

const activity = `
  {"name": "activity", "summary": "the pipeline's steps", "method": "GET", "path": "/steps",
   "output": {"items": "steps", "columns": [{"heading": "step", "path": "name"}, {"heading": "state", "path": "state"}],
              "follow": {"stream": "/events", "key": ["id", "state"]}}},
  {"name": "events", "summary": "the events as they come", "method": "GET", "path": "/steps",
   "output": {"follow": {"stream": "/events"}}}`

// R.C23: --follow keeps the stream open until Ctrl-C. Where the command
// names a key, zae makes the command's call again at each event and prints
// only the rows whose key it hasn't printed, oldest first; a row that
// changes in place is printed again where its key holds what changes.
func TestRC23FollowPrintsTheRowsThatAreNew(t *testing.T) {
	quickly(t)
	f := instanceOf(t, document(platform("catalog", "/api/manage", activity)))
	var mu sync.Mutex
	steps := `{"id": 1, "name": "analyse", "state": "done"}`
	f.on("GET /api/manage/steps", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		fmt.Fprintf(w, `{"steps": [%s]}`, steps)
	})
	set := func(s string) {
		mu.Lock()
		steps = s
		mu.Unlock()
	}
	calls := func() int {
		n := 0
		for _, c := range f.got() {
			if c.path == "/api/manage/steps" {
				n++
			}
		}
		return n
	}
	s := f.stream("GET /api/manage/events")
	ctrlC := interrupts(t)
	run := f.start(t, "catalog", "activity", "--follow")
	<-s.connected
	run.prints(t, "analyse  done\n")

	// A new step, the newest first as the list has it; then that step
	// changes in place, and a third one comes with it.
	set(`{"id": 2, "name": "package", "state": "running"}, {"id": 1, "name": "analyse", "state": "done"}`)
	s.events <- "event: changed\ndata: {\"what\": \"steps\"}\n\n"
	run.prints(t, "package  running\n")
	set(`{"id": 3, "name": "publish", "state": "running"}, {"id": 2, "name": "package", "state": "done"}, {"id": 1, "name": "analyse", "state": "done"}`)
	s.events <- "data: again\n\n"
	run.prints(t, "publish  running\n")
	// A comment keeps the stream open and is no event; the event after it is
	// one, and brings no row that is new.
	s.events <- ": keep-alive\n\n"
	s.events <- "data: nothing new\n\n"
	eventually(t, "the call made again at the third event", func() bool { return calls() == 4 })

	ctrlC()
	code := <-run.ended
	want := "STEP     STATE\nanalyse  done\npackage  running\npackage  done\npublish  running\n"
	if code != 130 || run.out.String() != want {
		t.Errorf("--follow until Ctrl-C:\n code %d\n got %q\nwant %q\n(stderr %q)", code, run.out.String(), want, run.errs.String())
	}
	if n := calls(); n != 4 {
		t.Errorf("the call is made once for each event, and not for a comment: %d", n)
	}
	for _, c := range f.got() {
		if c.path == "/api/manage/events" && c.accept != "text/event-stream" {
			t.Errorf("the stream is asked for as a stream: %q", c.accept)
		}
	}
}

// R.C23: a stream that breaks is opened again within 30 seconds, and the
// call made once, for what the stream did not say meanwhile.
func TestRC23AStreamThatBreaksIsOpenedAgain(t *testing.T) {
	quickly(t)
	f := instanceOf(t, document(platform("catalog", "/api/manage", activity)))
	var mu sync.Mutex
	steps := `{"id": 1, "name": "analyse", "state": "done"}`
	f.on("GET /api/manage/steps", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		fmt.Fprintf(w, `{"steps": [%s]}`, steps)
	})
	s := f.stream("GET /api/manage/events")
	ctrlC := interrupts(t)
	run := f.start(t, "catalog", "activity", "--follow")
	<-s.connected
	run.prints(t, "analyse  done\n")

	// While the stream is down, a step comes that no event told of.
	mu.Lock()
	steps = `{"id": 2, "name": "package", "state": "running"}, ` + steps
	mu.Unlock()
	s.breakNow <- struct{}{}
	<-s.connected
	run.prints(t, "package  running\n")
	ctrlC()
	code := <-run.ended
	if code != 130 || run.out.String() != "STEP     STATE\nanalyse  done\npackage  running\n" {
		t.Errorf("what came while the stream was down is printed: %d %q", code, run.out.String())
	}
	if !strings.Contains(run.errs.String(), "the stream of catalog activity broke; opening it again") {
		t.Errorf("zae says the stream broke: %q", run.errs.String())
	}
	n := 0
	for _, c := range f.got() {
		if c.path == "/api/manage/steps" {
			n++
		}
	}
	if n != 2 {
		t.Errorf("after the stream is open again the call is made once: %d calls", n)
	}
}

// R.C23: where a command names no key, --follow prints each event as it
// comes — as text, and nothing a terminal acts on.
func TestRC23FollowWithoutAKeyPrintsEachEvent(t *testing.T) {
	quickly(t)
	f := instanceOf(t, document(platform("catalog", "/api/manage", activity)))
	f.answers("GET /api/manage/steps", `{"steps": []}`)
	s := f.stream("GET /api/manage/events")
	ctrlC := interrupts(t)
	run := f.start(t, "catalog", "events", "--follow")
	<-s.connected
	s.events <- "event: step\ndata: analyse done\n\n"
	s.events <- "data: two\ndata: lines\n\n"
	s.events <- "id: 7\nretry: 100\n\n" // an event without data: no line of its own is printed
	s.events <- "data: an \x1b]0;owned\x07 escape\r\n\n"
	run.prints(t, "escape")
	ctrlC()
	code := <-run.ended
	out := run.out.String()
	if code != 130 || !strings.HasSuffix(out, "analyse done\ntwo\nlines\nan  ]0;owned  escape\n") {
		t.Errorf("each event as it comes: %d %q %q", code, out, run.errs.String())
	}
	onlyText(t, "an event", out)
	if n := len(f.got()); n != 2 {
		t.Errorf("without a key the call is made once, and the stream opened: %v", f.got())
	}
}

const backupsNow = `
  {"name": "backups", "summary": "the backups", "method": "GET", "path": "/backups",
   "output": {"lines": [{"text": "state: {state}"}]}},
  {"name": "backups now", "summary": "asks for a backup", "method": "POST", "path": "/backups/now",
   "output": {"lines": [{"text": "a backup was asked for"}]},
   "wait": {"read": {"path": "/backups"},
            "until": {"path": "request.answered", "is": "{answer.request}"},
            "failed": {"path": "state", "is": ["failed"]},
            "limit": %s,
            "output": {"lines": [
              {"text": "a backup was made: {last.name}, {last.bytes|bytes}", "when": {"path": "state", "is": ["ok"]}},
              {"text": "the backup failed: {failure.reason}", "when": {"path": "state", "is": ["failed"]}},
              {"text": "a backup runs", "when": {"path": "state", "is": ["running"]}}]}}},
  {"name": "backups look", "summary": "reads the claim", "method": "POST", "path": "/backups/now",
   "wait": {"read": {"path": "/backups"}, "until": {"path": "request.answered", "is": "{answer.request}"}, "as": "backups"}}`

// R.C23: --wait follows a command's wait once the call is answered: zae
// makes its read until `until` holds, and prints what it read last. `failed`
// is read on that same read: one of its values ends the wait with exit 1,
// any other with exit 0. While `until` doesn't hold, `failed` isn't read, so
// what an earlier run left doesn't end the wait for the one asked for now.
// A read that gets no answer is made again.
func TestRC23WaitFollowsTheRunThatWasAskedFor(t *testing.T) {
	quickly(t)
	f := instanceOf(t, document(platform("portal", "/api/portal", fmt.Sprintf(backupsNow, "60"))))
	f.answers("POST /api/portal/backups/now", `{"request": "r2"}`)
	var mu sync.Mutex
	reads, end := 0, ""
	f.on("GET /api/portal/backups", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		reads++
		switch reads {
		case 1:
			// An earlier run failed: the request asked for now isn't answered.
			fmt.Fprint(w, `{"request": {"answered": "r1"}, "state": "failed", "failure": {"reason": "the claim was full"}}`)
		case 2:
			// No answer at all: the read is made again.
			if conn, _, err := w.(http.Hijacker).Hijack(); err == nil {
				conn.Close()
			}
		case 3:
			fmt.Fprint(w, `{"request": {"answered": "r1"}, "state": "running"}`)
		default:
			fmt.Fprint(w, end)
		}
	})
	run := func(args ...string) (int, string, string) {
		mu.Lock()
		reads = 0
		mu.Unlock()
		return f.zae(t, "portal", args...)
	}

	end = `{"request": {"answered": "r2"}, "state": "ok", "last": {"name": "2026-11-15-1200", "bytes": 1400000000}}`
	code, out, errs := run("backups", "now", "--wait")
	if code != exitcode.OK || out != "a backup was asked for\na backup was made: 2026-11-15-1200, 1.4 GB\n" {
		t.Errorf("the wait ends where the run asked for now did: %d %q %q", code, out, errs)
	}
	if reads != 4 {
		t.Errorf("an earlier failure ends nothing, and a read without an answer is made again: %d reads", reads)
	}

	end = `{"request": {"answered": "r2"}, "state": "failed", "failure": {"reason": "the claim is full"}}`
	code, out, _ = run("backups", "now", "--wait")
	if code != exitcode.Failed || out != "a backup was asked for\nthe backup failed: the claim is full\n" {
		t.Errorf("the run asked for failed: want what it read and exit 1, got %d %q", code, out)
	}

	// Without --wait the command ends with its own answer.
	code, out, _ = run("backups", "now")
	if code != exitcode.OK || out != "a backup was asked for\n" || reads != 0 {
		t.Errorf("without --wait: %d %q, %d reads", code, out, reads)
	}

	// as: the wait ends with what another command of the service prints.
	end = `{"request": {"answered": "r2"}, "state": "ok"}`
	if code, out, _ := run("backups", "look", "--wait"); code != exitcode.OK || !strings.HasSuffix(out, "state: ok\n") {
		t.Errorf("as borrows the output of the command it names: %d %q", code, out)
	}
	// --json prints the call's answer and the last read as they came.
	if _, out, _ := run("backups", "now", "--wait", "--json"); out != `{"request":"r2"}`+"\n"+`{"request":{"answered":"r2"},"state":"ok"}`+"\n" {
		t.Errorf("--wait with --json: %q", out)
	}
}

// R.C23: at its limit, or at --timeout, a wait prints where it stood and
// ends with exit 4.
func TestRC23AWaitWhoseTimeIsUp(t *testing.T) {
	quickly(t)
	for name, c := range map[string]struct {
		limit string
		args  []string
	}{
		"at --timeout": {"60", []string{"backups", "now", "--wait", "--timeout", "80ms"}},
		"at its limit": {"0.08", []string{"backups", "now", "--wait"}},
	} {
		t.Run(name, func(t *testing.T) {
			f := instanceOf(t, document(platform("portal", "/api/portal", fmt.Sprintf(backupsNow, c.limit))))
			f.answers("POST /api/portal/backups/now", `{"request": "r2"}`)
			f.answers("GET /api/portal/backups", `{"request": {"answered": "r1"}, "state": "running"}`)
			start := time.Now()
			code, out, errs := f.zae(t, "portal", c.args...)
			if code != exitcode.Undetermined || out != "a backup was asked for\na backup runs\n" {
				t.Errorf("want where it stood and exit 4, got %d %q %q", code, out, errs)
			}
			if took := time.Since(start); took > 5*time.Second {
				t.Errorf("the wait did not end at its time: %v", took)
			}
		})
	}
	// A wait's limit is 60 minutes at most, and that where it names none;
	// --timeout says otherwise.
	for limit, want := range map[string]time.Duration{"0": waitMost, "7200": waitMost, `"90m"`: waitMost, "600": 10 * time.Minute, `"45s"`: 45 * time.Second} {
		f := instanceOf(t, document(platform("portal", "/api/portal", fmt.Sprintf(backupsNow, limit))))
		doc, _ := discover(f.URL)
		wait := doc.Service("portal").Command("backups now").Wait
		if got := waitLimit(wait, &ownFlags{given: map[string]bool{}}); got != want {
			t.Errorf("a limit of %s is %v, want %v", limit, got, want)
		}
		if got := waitLimit(wait, &ownFlags{given: map[string]bool{"timeout": true}, timeout: 2 * time.Hour}); got != 2*time.Hour {
			t.Errorf("--timeout says how long --wait waits: %v", got)
		}
	}
}

// R.C23, a hostile case: a wait's sentence that names a secret input says
// "set" in its place, as a command's own sentence does.
func TestRC23AWaitsSentenceThatNamesASecretInputSaysSet(t *testing.T) {
	quickly(t)
	const secret = "the-secret-of-the-test"
	f := instanceOf(t, document(addon("sample", `
	  {"name": "set", "summary": "", "method": "POST", "path": "/api/set",
	   "params": [{"name": "apiKey", "in": "body", "secret": true, "required": true}],
	   "body": {"apiKey": "{apiKey}"},
	   "wait": {"read": {"path": "/api/state"}, "until": {"path": "done", "is": true}, "output": {"lines": [{"text": "done with {input.apiKey}"}]}}}`)))
	f.fallback = func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{"done": true}`) }
	code, out, errs := f.zae(t, "sample", "set", "--api-key-file", writeFile(t, secret+"\n"), "--wait")
	if code != exitcode.OK || !strings.Contains(out, "done with set") {
		t.Errorf("a wait's sentence says \"set\" where it names a secret: %d %q %q", code, out, errs)
	}
	noSecret(t, secret, out, errs)
}
