package invoke

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zaentrum/zae/internal/exitcode"
	"github.com/zaentrum/zae/internal/idptest"
	"github.com/zaentrum/zae/internal/instance"
)

// givenTime is the time of a watch in a test: no wait takes any, and each one
// moves the clock by what zae would have waited.
type givenTime struct {
	mu    sync.Mutex
	at    time.Time
	waits []time.Duration
	// then is what happens during the n-th wait, from 1.
	then func(n int)
	// press is Ctrl-C.
	press  func()
	stopAt int
}

// givesTime replaces the clock and the wait of watching for one test.
func givesTime(t *testing.T) *givenTime {
	t.Helper()
	g := &givenTime{at: time.Date(2027, 1, 1, 9, 0, 0, 0, time.UTC), press: interrupts(t)}
	wasNow, wasSleep := watchNow, watchSleep
	watchNow = func() time.Time {
		g.mu.Lock()
		defer g.mu.Unlock()
		return g.at
	}
	watchSleep = func(r *run, d time.Duration) bool {
		g.mu.Lock()
		g.at = g.at.Add(d)
		g.waits = append(g.waits, d)
		n, then := len(g.waits), g.then
		g.mu.Unlock()
		if n > 400 {
			t.Error("the watch does not end")
			return false
		}
		if then != nil {
			then(n)
		}
		if n == g.stopAt {
			g.press()
			<-r.s.ctx.Done()
		}
		return r.s.ctx.Err() == nil
	}
	t.Cleanup(func() { watchNow, watchSleep = wasNow, wasSleep })
	return g
}

// waited asserts how often zae waited, and each time as long.
func (g *givenTime) waited(t *testing.T, times int, each time.Duration) {
	t.Helper()
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.waits) != times {
		t.Errorf("zae waited %d times, want %d", len(g.waits), times)
	}
	for _, d := range g.waits {
		if d != each {
			t.Errorf("zae waited %s, want %s", d, each)
			return
		}
	}
}

// flow is a run as a service holds it: its state, and its steps with the
// newest first, paged by offset as `next`.
type flow struct {
	mu    sync.Mutex
	state string
	steps []string // "name:state"
	// served is called after the n-th page was written, from 1.
	served func(n int)
	n      int
}

func (fl *flow) set(state string, steps ...string) {
	fl.mu.Lock()
	defer fl.mu.Unlock()
	fl.state, fl.steps = state, steps
}

func (fl *flow) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	fl.mu.Lock()
	offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	type step struct {
		Path  string `json:"path"`
		Kind  string `json:"kind"`
		Name  string `json:"name"`
		State string `json:"state"`
	}
	page := struct {
		State string `json:"state"`
		Steps []step `json:"steps"`
		Next  int    `json:"next,omitempty"`
	}{State: fl.state, Steps: []step{}}
	for i := offset; i < len(fl.steps) && i < offset+limit; i++ {
		name, state, _ := strings.Cut(fl.steps[i], ":")
		page.Steps = append(page.Steps, step{Path: name + ":1", Kind: "action", Name: name, State: state})
	}
	if offset+limit < len(fl.steps) {
		page.Next = offset + limit
	}
	b, _ := json.Marshal(page)
	fl.n++
	n, served := fl.n, fl.served
	fl.mu.Unlock()
	if served != nil {
		served(n)
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(b)
}

const runCommand = `
  {"name": "run", "summary": "one run", "method": "GET", "path": "/runs/{id}",
   "params": [{"name": "id", "in": "path", "required": true, "positional": true},
              {"name": "limit", "in": "query", "type": "int"}, {"name": "offset", "in": "query", "type": "int"}],
   "page": {"size": "limit", "cursor": "offset", "next": "next", "default": 50, "max": 100},
   "output": {"sections": [
     {"fields": [{"label": "state", "path": "state"}]},
     {"title": "steps", "items": "steps", "columns": [{"heading": "step", "path": "name"}, {"heading": "state", "path": "state"}]}]},
   "watch": {"every": 2, "key": ["path", "kind"],
             "row": {"path": "state", "not": ["running", "waiting"]},
             "until": {"path": "state", "not": ["running", "waiting"]},
             "failed": {"path": "state", "is": ["failed", "stopped"]}}}`

const runRoute = "GET /api/portal/runs/7"

// watchesRun is an instance with one run.
func watchesRun(t *testing.T, state string, steps ...string) (*fake, *flow, *givenTime) {
	t.Helper()
	t.Setenv(instance.TokenEnv, "the-bearer")
	f := instanceOf(t, document(platform("portal", "/api/portal", runCommand)))
	fl := &flow{}
	fl.set(state, steps...)
	f.on(runRoute, fl.ServeHTTP)
	return f, fl, givesTime(t)
}

// watchesPaged is watchesRun with pages of a few rows: a watch asks for the
// largest pages its page declares.
func watchesPaged(t *testing.T, size int, state string, steps ...string) (*fake, *flow, *givenTime) {
	t.Helper()
	f, fl, g := watchesRun(t, state, steps...)
	paged := strings.Replace(runCommand, `"max": 100`, `"max": `+strconv.Itoa(size), 1)
	f.doc = document(platform("portal", "/api/portal", paged))
	return f, fl, g
}

// queries are the queries of what was sent, each a GET of the run with no key.
func queries(t *testing.T, f *fake) []string {
	t.Helper()
	var out []string
	for _, c := range f.got() {
		if c.method != "GET" || c.path != "/api/portal/runs/7" || c.body != "" || c.key != "" || c.auth != "Bearer the-bearer" {
			t.Errorf("a reading is a GET of the run, with no body and no key: %+v", c)
		}
		out = append(out, c.query)
	}
	return out
}

func same(t *testing.T, what, got, want string) {
	t.Helper()
	if got != want {
		t.Errorf("%s:\n%q\nwant\n%q", what, got, want)
	}
}

// Each row once, in the order the run came to it, in the state of the first
// reading its `row` holds in; what stands above the rows is said again where
// it reads differently at the end.
func TestWatchPrintsEachRowOnceAsItEnds(t *testing.T) {
	f, fl, g := watchesRun(t, "running", "bbbbbbb:running", "a:done")
	g.then = func(n int) {
		switch n {
		case 1:
			fl.set("running", "c:running", "bbbbbbb:done", "a:done")
		case 2:
			// A row that was printed changes; it is not printed again.
			fl.set("done", "c:done", "bbbbbbb:done", "a:failed")
		}
	}
	code, out, errs := f.zae(t, "portal", "run", "7", "--follow")
	if code != exitcode.OK || errs != "" {
		t.Fatalf("%d %q", code, errs)
	}
	same(t, "printed", out, "state  running\n\nsteps\nSTEP  STATE\na     done\nbbbbbbb  done\nc        done\n\nstate  done\n")
	same(t, "sent", strings.Join(queries(t, f), " "), "limit=100 limit=100 limit=100")
	g.waited(t, 2, 2*time.Second)
}

// A run that has ended is printed once: what stands above the rows is not said
// twice. A run that failed ends with 1.
func TestWatchOfWhatHasEnded(t *testing.T) {
	for state, want := range map[string]int{"done": exitcode.OK, "failed": exitcode.Failed, "stopped": exitcode.Failed} {
		f, _, g := watchesRun(t, state, "b:done", "a:done")
		code, out, errs := f.zae(t, "portal", "run", "7", "--follow")
		if code != want || errs != "" {
			t.Errorf("%s: %d %q", state, code, errs)
		}
		same(t, state, out, "state  "+state+"\n\nsteps\nSTEP  STATE\na     done\nb     done\n")
		same(t, "sent", strings.Join(queries(t, f), " "), "limit=100")
		g.waited(t, 0, 0)
	}
}

// Without --follow a command that doesn't watch always answers once, as it
// did.
func TestWatchNeedsFollow(t *testing.T) {
	f, _, g := watchesRun(t, "running", "a:done")
	code, out, errs := f.zae(t, "portal", "run", "7")
	if code != exitcode.OK || errs != "" {
		t.Fatalf("%d %q", code, errs)
	}
	same(t, "printed", out, "state  running\n\nsteps\nSTEP  STATE\na     done\n")
	same(t, "sent", strings.Join(queries(t, f), " "), "limit=50")
	g.waited(t, 0, 0)
}

// column is the names of the rows printed, in the order printed.
func column(out string) string {
	var names []string
	_, table, _ := strings.Cut(out, "STATE\n")
	table, _, _ = strings.Cut(table, "\n\n")
	for _, line := range strings.Split(strings.TrimSpace(table), "\n") {
		names = append(names, strings.Fields(line)[0])
	}
	return strings.Join(names, " ")
}

// A page that grows while it is read: the rows that shift onto the next page
// are not printed twice, every page is read, and a row that came in meanwhile
// is printed after those before it — also where more came in than a page
// holds.
func TestWatchAListThatGrowsWhileItIsRead(t *testing.T) {
	for _, c := range []struct {
		name  string
		added []string
		sent  string
	}{
		{"one", []string{"e:done"}, "limit=2 limit=2&offset=2 limit=2&offset=4 limit=2"},
		{"more than a page", []string{"g:done", "f:done", "e:done"},
			"limit=2 limit=2&offset=2 limit=2&offset=4 limit=2&offset=6 limit=2 limit=2&offset=2"},
	} {
		t.Run(c.name, func(t *testing.T) {
			first := []string{"d:done", "c:done", "b:done", "a:done"}
			f, fl, g := watchesPaged(t, 2, "running", first...)
			grown := append(append([]string{}, c.added...), first...)
			fl.served = func(n int) {
				if n == 1 {
					fl.set("running", grown...)
				}
			}
			g.then = func(n int) {
				if n == 2 {
					fl.set("done", grown...)
				}
			}
			code, out, errs := f.zae(t, "portal", "run", "7", "--follow")
			if code != exitcode.OK || errs != "" {
				t.Fatalf("%d %q", code, errs)
			}
			want := "a b c d e"
			if len(c.added) == 3 {
				want = "a b c d e f g"
			}
			same(t, "printed", column(out), want)
			if got := strings.Join(queries(t, f), " "); !strings.HasPrefix(got, c.sent) {
				t.Errorf("sent %q, want it to begin %q", got, c.sent)
			}
		})
	}
}

// A later reading reads no further than the rows it has read before: one page
// where the first holds nothing new, and down to a row that is still waited
// for.
func TestWatchReadsNoFurtherThanItNeeds(t *testing.T) {
	for _, c := range []struct {
		name          string
		first, second []string
		sent          string
	}{
		{"nothing new", []string{"f:done", "e:done", "d:done", "c:done", "b:done", "a:done"},
			[]string{"f:done", "e:done", "d:done", "c:done", "b:done", "a:done"}, "limit=2"},
		{"one new", []string{"e:done", "d:done", "c:done", "b:done", "a:done"},
			[]string{"f:done", "e:done", "d:done", "c:done", "b:done", "a:done"}, "limit=2 limit=2&offset=2"},
		// d, on the second page, is still running.
		{"one waited for", []string{"f:done", "e:done", "d:running", "c:done", "b:done", "a:done"},
			[]string{"f:done", "e:done", "d:done", "c:done", "b:done", "a:done"}, "limit=2 limit=2&offset=2"},
	} {
		t.Run(c.name, func(t *testing.T) {
			f, fl, g := watchesPaged(t, 2, "running", c.first...)
			var before int
			g.then = func(n int) {
				switch n {
				case 1:
					before = len(f.got())
					fl.set("running", c.second...)
				case 2:
					same(t, "the second reading", strings.Join(queries(t, f)[before:], " "), c.sent)
					fl.set("done", c.second...)
				}
			}
			code, out, errs := f.zae(t, "portal", "run", "7", "--follow")
			if code != exitcode.OK || errs != "" {
				t.Fatalf("%d %q", code, errs)
			}
			all := map[int]string{5: "a b c d e", 6: "a b c d e f"}[len(c.second)]
			if c.name == "one new" {
				all = "a b c d e f"
			}
			if c.name == "one waited for" {
				all = "a b c e f d"
			}
			same(t, "printed", column(out), all)
		})
	}
}

// The end is read whole before it ends: a row a later reading would have
// stopped short of is printed.
func TestWatchReadsTheEndWhole(t *testing.T) {
	f, fl, g := watchesPaged(t, 2, "running", "c:done", "b:done", "a:done")
	g.then = func(n int) { fl.set("done", "c:done", "b:done", "a:done", "z:done") }
	code, out, errs := f.zae(t, "portal", "run", "7", "--follow")
	if code != exitcode.OK || errs != "" {
		t.Fatalf("%d %q", code, errs)
	}
	same(t, "printed", column(out), "a b c z")
	same(t, "sent", strings.Join(queries(t, f), " "), "limit=2 limit=2&offset=2 limit=2 limit=2 limit=2&offset=2")
	g.waited(t, 1, 2*time.Second)
}

// broken drops the connection of a reading without an answer.
func broken(w http.ResponseWriter, _ *http.Request) {
	if conn, _, err := w.(http.Hijacker).Hijack(); err == nil {
		conn.Close()
	}
}

// A reading that gets no answer, or the answer of a service that is being
// restarted, is made again, and said once; one that is answered again starts
// the time anew.
func TestWatchGoesOnAfterABrokenReading(t *testing.T) {
	status := func(code int, body string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(code)
			_, _ = io.WriteString(w, body)
		}
	}
	for name, down := range map[string]http.HandlerFunc{
		"no answer":  broken,
		"500":        status(500, `{"error": "down"}`),
		"503":        status(503, "starting"),
		"408":        status(408, ""),
		"429":        status(429, ""),
		"a bare 404": status(404, "404 page not found\n"),
		"no JSON":    status(200, "<html>back soon</html>"),
		"a broken body": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Length", "99")
			_, _ = io.WriteString(w, "{")
		},
	} {
		t.Run(name, func(t *testing.T) {
			f, fl, g := watchesRun(t, "running", "a:done")
			g.then = func(n int) {
				switch n {
				case 1, 62:
					f.on(runRoute, down)
				case 60, 121:
					f.on(runRoute, fl.ServeHTTP)
				case 122:
					fl.set("done", "b:done", "a:done")
				}
			}
			code, out, errs := f.zae(t, "portal", "run", "7", "--follow")
			if code != exitcode.OK {
				t.Fatalf("%d %q %q", code, out, errs)
			}
			same(t, "printed", column(out), "a b")
			lines := strings.Split(strings.TrimSuffix(errs, "\n"), "\n")
			if len(lines) != 2 || lines[0] != lines[1] ||
				!strings.HasPrefix(lines[0], "zae: portal run: a reading failed: ") || !strings.HasSuffix(lines[0], "; reading again for up to 2 minutes") {
				t.Errorf("said once each time it breaks: %q", errs)
			}
		})
	}
}

// After two minutes without a reading it ends, and says that it stopped
// nothing.
func TestWatchGivesUpAfterTwoMinutes(t *testing.T) {
	f, _, g := watchesRun(t, "running", "a:done")
	g.then = func(n int) {
		f.on(runRoute, func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(502)
			_, _ = io.WriteString(w, `{"message": "no upstream"}`)
		})
	}
	start := watchNow()
	code, _, errs := f.zae(t, "portal", "run", "7", "--follow")
	if code != exitcode.Undetermined {
		t.Errorf("exit %d", code)
	}
	same(t, "said", errs, "zae: portal run: a reading failed: HTTP 502: no upstream; reading again for up to 2 minutes\n"+
		"zae: undetermined: portal run: no reading succeeded for 2 minutes: HTTP 502: no upstream; watching ended, and nothing was stopped\n")
	// The first wait, then the first failure, and two minutes after it.
	g.waited(t, 61, 2*time.Second)
	if took := watchNow().Sub(start); took != 2*time.Minute+2*time.Second {
		t.Errorf("zae gave up after %s", took)
	}
}

// What is gone, a refusal, and a sign-in that ran out end the watching at once.
func TestWatchEndsOnWhatDoesNotPass(t *testing.T) {
	for _, c := range []struct {
		name   string
		status int
		body   string
		code   int
		line   string
	}{
		{"gone", 404, `{"error": "not-found", "message": "no such run"}`, exitcode.Failed, "zae: failed: portal run: HTTP 404: no such run"},
		{"refused", 400, `{"message": "bad offset"}`, exitcode.Failed, "zae: failed: portal run: HTTP 400: bad offset"},
		{"signed out", 401, ``, exitcode.Forbidden, "zae: forbidden: portal run is declared by "},
		{"not allowed", 403, ``, exitcode.Forbidden, "zae: forbidden: portal run is declared by "},
		{"moved", 302, ``, exitcode.Failed, "zae: portal run was answered with a redirect, which zae doesn't follow; nothing further was sent"},
	} {
		t.Run(c.name, func(t *testing.T) {
			f, _, g := watchesRun(t, "running", "a:done")
			g.then = func(int) {
				f.on(runRoute, func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					if c.status == 302 {
						w.Header().Set("Location", "/elsewhere")
					}
					w.WriteHeader(c.status)
					_, _ = io.WriteString(w, c.body)
				})
			}
			code, _, errs := f.zae(t, "portal", "run", "7", "--follow")
			lines := strings.Split(strings.TrimSuffix(errs, "\n"), "\n")
			if code != c.code || len(lines) != 2 || !strings.HasPrefix(lines[0], c.line) ||
				lines[1] != "zae: portal run: watching ended; nothing was stopped" {
				t.Errorf("%d %q", code, errs)
			}
			g.waited(t, 1, 2*time.Second)
			if n := len(f.got()); n != 2 {
				t.Errorf("%d requests", n)
			}
		})
	}
}

// The command's own call that fails is a command that failed: nothing was
// watched, and nothing is read again.
func TestWatchWhoseFirstCallFails(t *testing.T) {
	f, _, g := watchesRun(t, "running")
	f.on(runRoute, broken)
	code, out, errs := f.zae(t, "portal", "run", "7", "--follow")
	if code != exitcode.Undetermined || out != "" || !strings.HasPrefix(errs, "zae: undetermined: portal run could not be executed") ||
		strings.Contains(errs, "watching") || strings.Contains(errs, "reading") {
		t.Errorf("%d %q %q", code, out, errs)
	}
	g.waited(t, 0, 0)
}

// Ctrl-C ends the watching, sends nothing, and says that nothing was stopped.
func TestWatchCtrlC(t *testing.T) {
	f, _, g := watchesRun(t, "running", "a:done")
	g.stopAt = 2
	code, out, errs := f.zae(t, "portal", "run", "7", "--follow")
	if code != 130 {
		t.Errorf("exit %d", code)
	}
	same(t, "said", errs, "zae: portal run: watching ended; nothing was stopped\n")
	same(t, "printed", out, "state  running\n\nsteps\nSTEP  STATE\na     done\n")
	same(t, "sent", strings.Join(queries(t, f), " "), "limit=100 limit=100")
}

// Ctrl-C while a reading is under way ends the watching as it does between
// two.
func TestWatchCtrlCDuringAReading(t *testing.T) {
	f, _, g := watchesRun(t, "running", "a:done")
	g.then = func(int) {
		f.on(runRoute, func(_ http.ResponseWriter, r *http.Request) {
			g.press()
			<-r.Context().Done()
		})
	}
	code, _, errs := f.zae(t, "portal", "run", "7", "--follow")
	if code != 130 {
		t.Errorf("exit %d", code)
	}
	same(t, "said", errs, "zae: portal run: watching ended; nothing was stopped\n")
	g.waited(t, 1, 2*time.Second)
}

// A sign-in that can't be renewed while zae watches ends it; one whose
// provider doesn't answer is tried again.
func TestWatchASignInThatRunsOut(t *testing.T) {
	for how, want := range map[string]int{idptest.Refusal: exitcode.Forbidden, idptest.NoAnswer: exitcode.OK} {
		t.Run(how, func(t *testing.T) {
			f := instanceOf(t, document(platform("portal", "/api/portal", runCommand)))
			idp := idptest.New(t)
			idp.SignIn(t, f.URL)
			fl := &flow{}
			fl.set("running", "a:done")
			f.on(runRoute, fl.ServeHTTP)
			g := givesTime(t)
			g.then = func(n int) {
				if n == 1 {
					fl.set("done", "a:done")
					idp.ComesUp(t, f.URL, how, 1)
				}
			}
			code, _, errs := f.zae(t, "portal", "run", "7", "--follow")
			if code != want {
				t.Fatalf("%d %q", code, errs)
			}
			if how == idptest.Refusal {
				if !strings.HasPrefix(errs, "zae: forbidden: portal run: ") || !strings.Contains(errs, "session expired — run: zae login") ||
					!strings.HasSuffix(errs, "\nzae: portal run: watching ended; nothing was stopped\n") {
					t.Errorf("said %q", errs)
				}
				return
			}
			if !strings.HasPrefix(errs, "zae: portal run: a reading failed: ") || !strings.Contains(errs, "no answer from its identity provider") {
				t.Errorf("said %q", errs)
			}
		})
	}
}

// What a service says back of a reading that fails is printed without the
// bearer, also where the line is cut through it.
func TestWatchSaysNoBearer(t *testing.T) {
	f, fl, g := watchesRun(t, "running", "a:done")
	g.then = func(n int) {
		switch n {
		case 1:
			f.on(runRoute, func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(503)
				// Two bearers, which become shorter, and one that a cut made
				// before they are taken out would go through.
				_, _ = fmt.Fprintf(w, `{"message": "the-bearer the-bearer %s the-bearer"}`, strings.Repeat("x", 171))
			})
		case 2:
			fl.set("done", "a:done")
			f.on(runRoute, fl.ServeHTTP)
		}
	}
	_, _, errs := f.zae(t, "portal", "run", "7", "--follow")
	if !strings.Contains(errs, "HTTP 503: set set xxx") || strings.Contains(errs, "the-be") {
		t.Errorf("said %q", errs)
	}
}

// With --json each line is one document: each row once, and last the answer
// that ended the watching.
func TestWatchJSON(t *testing.T) {
	f, fl, g := watchesRun(t, "running", "b:running", "a:done")
	g.then = func(int) { fl.set("failed", "b:failed", "a:done") }
	code, out, errs := f.zae(t, "portal", "run", "7", "--follow", "--json")
	if code != exitcode.Failed || errs != "" {
		t.Fatalf("%d %q", code, errs)
	}
	same(t, "printed", out, `{"path":"a:1","kind":"action","name":"a","state":"done"}`+"\n"+
		`{"path":"b:1","kind":"action","name":"b","state":"failed"}`+"\n"+
		`{"state":"failed","steps":[{"path":"b:1","kind":"action","name":"b","state":"failed"},{"path":"a:1","kind":"action","name":"a","state":"done"}]}`+"\n")
}

// Rows that hold nothing at the key are told apart by what they hold, and what
// is printed of a row holds no character a terminal acts on.
func TestWatchPrintsRowsAsText(t *testing.T) {
	f := instanceOf(t, document(platform("portal", "/api/portal", `
	  {"name": "log", "summary": "", "method": "GET", "path": "/log",
	   "output": {"items": "rows", "columns": [{"heading": "text", "path": "text"}]},
	   "watch": {"always": true, "key": "id", "until": {"path": "over", "is": [true]}}}`)))
	g := givesTime(t)
	f.answers("GET /api/portal/log", `{"rows": [{"text": "two\u001b[2J"}, {"text": "one"}]}`)
	g.then = func(int) {
		f.answers("GET /api/portal/log", `{"over": true, "rows": [{"text": "three"}, {"text": "two\u001b[2J"}, {"text": "one"}]}`)
	}
	code, out, errs := f.zae(t, "portal", "log")
	if code != exitcode.OK || errs != "" {
		t.Fatalf("%d %q", code, errs)
	}
	same(t, "printed", out, "TEXT\none\ntwo [2J\nthree\n")
	// A watch that names no time waits five seconds.
	g.waited(t, 1, 5*time.Second)
}

// zae waits a second at least and a minute at most, whatever a watch says.
func TestWatchKeepsItsPace(t *testing.T) {
	for declared, want := range map[string]time.Duration{`0.001`: time.Second, `"90s"`: time.Minute, `"10m"`: time.Minute, `7`: 7 * time.Second} {
		f := instanceOf(t, document(platform("portal", "/api/portal", `
		  {"name": "log", "summary": "", "method": "GET", "path": "/log",
		   "output": {"columns": [{"heading": "id", "path": "id"}]},
		   "watch": {"always": true, "every": `+declared+`, "key": "id", "until": {"path": "0.over", "set": true}}}`)))
		g := givesTime(t)
		g.stopAt = 1
		f.answers("GET /api/portal/log", `[]`)
		f.zae(t, "portal", "log")
		g.waited(t, 1, want)
	}
}

const testCommands = `
  {"name": "test", "summary": "tests a draft", "method": "POST", "path": "/automations/{name}/test", "key": true,
   "params": [{"name": "name", "in": "path", "required": true, "positional": true}, {"name": "run", "in": "body"}],
   "body": {"run": "{run}"},
   "output": {"sections": [
     {"fields": [{"label": "state", "path": "state"}]},
     {"title": "not called", "when": {"path": "notCalled", "set": true}, "lines": [{"text": "not called: {notCalled}"}]},
     {"title": "steps", "when": {"path": "hidden", "not": true}, "items": "steps", "columns": "{name}: {state}"}]},
   "watch": {"always": true, "read": {"path": "/runs/{answer.id}?of={answer.n}"}, "key": "path",
             "row": {"path": "state", "not": "running"},
             "until": {"path": "state", "not": ["running"]}, "failed": {"path": "state", "is": ["failed", "stopped"]},
             "page": {"size": "limit", "offset": "offset", "total": "total"}}},
  {"name": "other", "summary": "", "method": "GET", "path": "/other"}`

// testsDraft is an instance whose test command answers a run that goes on.
func testsDraft(t *testing.T, started, ended string) (*fake, *givenTime) {
	t.Helper()
	t.Setenv(instance.TokenEnv, "the-bearer")
	f := instanceOf(t, document(platform("portal", "/api/portal", testCommands)))
	f.on("POST /api/portal/automations/own.a/test", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, started)
	})
	g := givesTime(t)
	f.answers("GET /api/portal/runs/abc123", `{"state": "running", "total": 1, "steps": [{"path": "s0", "name": "find", "state": "running"}]}`)
	g.then = func(int) { f.answers("GET /api/portal/runs/abc123", ended) }
	return f, g
}

const startedTest = `{"id": "abc123", "n": 4, "state": "running", "steps": []}`

// A watch with a read of its own: the command is sent once, with its key, and
// what it answers says where to read; the readings are GETs with no key. The
// end is said, and the exit code is the run's.
func TestWatchReadsWhatTheAnswerNames(t *testing.T) {
	for state, want := range map[string]int{"done": exitcode.OK, "failed": exitcode.Failed, "stopped": exitcode.Failed} {
		t.Run(state, func(t *testing.T) {
			f, g := testsDraft(t, startedTest, `{"state": "`+state+`", "notCalled": 1, "total": 2, "steps": [
			  {"path": "s1", "name": "queue\nnow", "state": "not-called"}, {"path": "s0", "name": "find", "state": "done"}]}`)
			code, out, errs := f.zae(t, "portal", "test", "own.a", "--run", "r1")
			if code != want || errs != "" {
				t.Fatalf("%d %q", code, errs)
			}
			same(t, "printed", out, "state  running\n\nsteps\nfind: done\nqueue\\nnow: not-called\n\nstate  "+state+"\n\nnot called\nnot called: 1\n")
			calls := f.only(t, "POST /api/portal/automations/own.a/test", "GET /api/portal/runs/abc123", "GET /api/portal/runs/abc123")
			if calls[0].body != `{"run":"r1"}` || calls[0].key == "" || calls[0].query != "" {
				t.Errorf("the command: %+v", calls[0])
			}
			for _, c := range calls[1:] {
				if c.key != "" || c.body != "" || c.query != "of=4&limit=50&offset=0" {
					t.Errorf("a reading: %+v", c)
				}
			}
			g.waited(t, 1, 5*time.Second)
		})
	}
}

// A section that a reading leaves out has no rows printed.
func TestWatchASectionLeftOut(t *testing.T) {
	f, _ := testsDraft(t, startedTest, `{"state": "done", "hidden": true, "total": 1, "steps": [{"path": "s0", "name": "find", "state": "done"}]}`)
	code, out, errs := f.zae(t, "portal", "test", "own.a")
	if code != exitcode.OK || errs != "" {
		t.Fatalf("%d %q", code, errs)
	}
	same(t, "printed", out, "state  running\n\nstate  done\n")
}

// While a command watches, --limit would set no more than the size of a page:
// it is refused before anything is sent, and not offered by the help of a
// command that watches always. Without --follow it sets how many rows.
func TestWatchTakesNoLimit(t *testing.T) {
	always := strings.Replace(runCommand, `"watch": {`, `"watch": {"always": true, `, 1)
	for name, c := range map[string]struct {
		command string
		args    []string
	}{
		"--follow":     {runCommand, []string{"portal", "run", "7", "--follow", "--limit", "5"}},
		"over the max": {runCommand, []string{"portal", "run", "7", "--follow", "--limit", "101"}},
		"always":       {always, []string{"portal", "run", "7", "--limit", "5"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv(instance.TokenEnv, "the-bearer")
			f := instanceOf(t, document(platform("portal", "/api/portal", c.command)))
			code, out, errs := f.zae(t, c.args[0], c.args[1:]...)
			if code != exitcode.Usage || out != "" {
				t.Errorf("%d %q", code, out)
			}
			same(t, "said", errs, "zae: usage: portal run watches every row of its list, and takes no --limit\n")
			f.nothingSent(t)
		})
	}

	f, _, _ := watchesRun(t, "done", "b:done", "a:done")
	if code, _, errs := f.zae(t, "portal", "run", "7", "--limit", "5"); code != exitcode.OK || errs != "" {
		t.Errorf("without --follow: %d %q", code, errs)
	}
	same(t, "sent", strings.Join(queries(t, f), " "), "limit=5")
	if _, out, _ := f.zae(t, "portal", "run", "--help"); !strings.Contains(out, "--limit N") {
		t.Errorf("help: %q", out)
	}
	f = instanceOf(t, document(platform("portal", "/api/portal", always)))
	if _, out, _ := f.zae(t, "portal", "run", "--help"); strings.Contains(out, "--limit") || !strings.Contains(out, "--all ") {
		t.Errorf("help of a command that watches always: %q", out)
	}
}

// What the watching needs of the line is looked at before the command's call:
// where no reading could be made, nothing is sent.
func TestWatchChecksBeforeTheCall(t *testing.T) {
	const command = `{"name": "test", "summary": "", "method": "POST", "path": "/test",
	  "params": [{"name": "zone"}, {"name": "limit", "in": "query", "type": "int"}],
	  "output": {"items": "steps", "columns": "{name}"},
	  "watch": {"always": true, "read": {"path": "PATH"}, "key": "name", "until": {"path": "state", "set": true},
	            "page": {"size": "limit"}}}`
	of := func(path string) *fake {
		t.Setenv(instance.TokenEnv, "the-bearer")
		f := instanceOf(t, document(platform("portal", "/api/portal", strings.Replace(command, "PATH", path, 1))))
		f.answers("POST /api/portal/test", `{"id": "abc"}`)
		f.answers("GET /api/portal/runs/abc", `{"state": "done", "steps": []}`)
		return f
	}
	for name, c := range map[string]struct {
		path string
		args []string
		exit int
		says string
	}{
		"an input left out":   {"/runs/{answer.id}?zone={zone}", nil, exitcode.Usage, "zae: usage: test needs a value for zone\n"},
		"an input that is ..": {"/runs/{answer.id}/{zone}", []string{"--zone", ".."}, exitcode.Usage, "zae: usage: zone cannot be empty, . or ..\n"},
	} {
		t.Run(name, func(t *testing.T) {
			f := of(c.path)
			code, out, errs := f.zae(t, "portal", append([]string{"test"}, c.args...)...)
			if code != c.exit || out != "" || !strings.Contains(errs, c.says) {
				t.Errorf("%d %q %q", code, out, errs)
			}
			f.nothingSent(t)
		})
	}
	// Given, and with what zae fills itself, the call is made.
	f := of("/runs/{answer.id}?zone={zone}&size={limit}")
	givesTime(t)
	if code, _, errs := f.zae(t, "portal", "test", "--zone", "z"); code != exitcode.OK || errs != "" {
		t.Fatalf("%d %q", code, errs)
	}
	f.only(t, "POST /api/portal/test", "GET /api/portal/runs/abc")
}

// Ctrl-C while the command's own call is under way: whether it was done is not
// known, and zae says so.
func TestWatchCtrlCDuringTheCall(t *testing.T) {
	f, g := testsDraft(t, startedTest, `{}`)
	f.on("POST /api/portal/automations/own.a/test", func(_ http.ResponseWriter, r *http.Request) {
		g.press()
		<-r.Context().Done()
	})
	code, out, errs := f.zae(t, "portal", "test", "own.a")
	if code != 130 || out != "" {
		t.Errorf("%d %q", code, out)
	}
	same(t, "said", errs, "zae: undetermined: portal test: interrupted; whether it was done is not known\n")
	f.only(t, "POST /api/portal/automations/own.a/test")
}

// A watched section's title and its columns' headings are a service's words,
// and hold no character a terminal acts on.
func TestWatchCleansTitleAndHeadings(t *testing.T) {
	f, _, _ := watchesRun(t, "done", "a:done")
	f.doc = document(platform("portal", "/api/portal", strings.NewReplacer(
		`"title": "steps"`, `"title": "ste\u001b[2Jps"`, `"heading": "step"`, `"heading": "st\u001b[1mep"`).Replace(runCommand)))
	code, out, errs := f.zae(t, "portal", "run", "7", "--follow")
	if code != exitcode.OK || errs != "" {
		t.Fatalf("%d %q", code, errs)
	}
	same(t, "printed", out, "state  done\n\nste [2Jps\nST [1MEP  STATE\na         done\n")
}

// Where the command's own call is what is read again, the first reading is the
// command's call, with its key; the ones after it are readings, with none.
func TestWatchFirstCallKeepsItsKey(t *testing.T) {
	f, fl, g := watchesRun(t, "running", "a:done")
	f.doc = document(platform("portal", "/api/portal", strings.Replace(runCommand, `"method": "GET",`, `"method": "GET", "key": true,`, 1)))
	g.then = func(int) { fl.set("done", "a:done") }
	if code, _, errs := f.zae(t, "portal", "run", "7", "--follow"); code != exitcode.OK || errs != "" {
		t.Fatalf("%d %q", code, errs)
	}
	calls := f.got()
	if len(calls) < 2 || calls[0].key == "" {
		t.Fatalf("the first call: %+v", calls)
	}
	for _, c := range calls[1:] {
		if c.key != "" {
			t.Errorf("a reading: %+v", c)
		}
	}
}

// A row that was waited for and left the list is waited for no longer: a later
// reading ends with the first page again.
func TestWatchForgetsARowThatLeft(t *testing.T) {
	f, fl, g := watchesPaged(t, 2, "running", "e:done", "d:done", "c:done", "b:running", "a:done")
	left := []string{"e:done", "d:done", "c:done", "a:done"}
	var before int
	g.then = func(n int) {
		switch n {
		case 1:
			fl.set("running", left...)
			before = len(f.got())
		case 2:
			// The reading that reads down for it, and finds it gone.
			same(t, "the second reading", strings.Join(queries(t, f)[before:], " "), "limit=2 limit=2&offset=2")
			before = len(f.got())
		case 3:
			same(t, "the third reading", strings.Join(queries(t, f)[before:], " "), "limit=2")
			fl.set("done", left...)
		}
	}
	code, out, errs := f.zae(t, "portal", "run", "7", "--follow")
	if code != exitcode.OK || errs != "" {
		t.Fatalf("%d %q", code, errs)
	}
	same(t, "printed", column(out), "a c d e")
	g.waited(t, 3, 2*time.Second)
}

// What `failed` compares with may be a value of the command's own answer.
func TestWatchFailedByWhatTheAnswerNames(t *testing.T) {
	f, _ := testsDraft(t, `{"id": "abc123", "n": 4, "state": "running", "bad": "broke"}`, `{"state": "broke", "total": 0, "steps": []}`)
	f.doc = document(platform("portal", "/api/portal",
		strings.Replace(testCommands, `"is": ["failed", "stopped"]`, `"is": "{answer.bad}"`, 1)))
	if code, _, errs := f.zae(t, "portal", "test", "own.a"); code != exitcode.Failed || errs != "" {
		t.Errorf("%d %q", code, errs)
	}
}

// With --json the command's answer comes first, then each row, and last the
// answer that ended it.
func TestWatchJSONWithARead(t *testing.T) {
	f, _ := testsDraft(t, startedTest, `{"state": "done", "total": 1, "steps": [{"path": "s0", "name": "find", "state": "done"}]}`)
	code, out, errs := f.zae(t, "portal", "test", "own.a", "--json")
	if code != exitcode.OK || errs != "" {
		t.Fatalf("%d %q", code, errs)
	}
	same(t, "printed", out, `{"id":"abc123","n":4,"state":"running","steps":[]}`+"\n"+
		`{"path":"s0","name":"find","state":"done"}`+"\n"+
		`{"state":"done","total":1,"steps":[{"path":"s0","name":"find","state":"done"}]}`+"\n")
}

// The command's answer is a service's: a value of it goes into the read only
// in the form of an id. The call was made, and zae says so.
func TestWatchTakesNoPathFromAnAnswer(t *testing.T) {
	for _, id := range []string{`"../people"`, `"a/b"`, `".."`, `""`, `"a?x=1"`, `"a b"`, `1.5`, `null`, `{"a": 1}`, `true`} {
		f, g := testsDraft(t, `{"id": `+id+`, "n": 4, "state": "running"}`, `{}`)
		code, _, errs := f.zae(t, "portal", "test", "own.a")
		if code != exitcode.Failed {
			t.Errorf("%s: exit %d", id, code)
		}
		same(t, id, errs, "zae: failed: portal test watches what its answer names at id, and the answer holds no id there; the call was made, and nothing is watched\n")
		f.only(t, "POST /api/portal/automations/own.a/test")
		g.waited(t, 0, 0)
	}
}

// A watch's first reading after the command answered is tried again like any
// other: the command ran.
func TestWatchKeepsReadingAfterTheCommandRan(t *testing.T) {
	f, g := testsDraft(t, startedTest, `{"state": "done", "total": 0, "steps": []}`)
	f.on("GET /api/portal/runs/abc123", broken)
	code, _, errs := f.zae(t, "portal", "test", "own.a")
	if code != exitcode.OK || !strings.HasPrefix(errs, "zae: portal test: a reading failed: ") {
		t.Errorf("%d %q", code, errs)
	}
	g.waited(t, 1, 5*time.Second)
}

// --follow is taken for a watch, and listed by --help but for one that watches
// always.
func TestWatchHelp(t *testing.T) {
	f, _, _ := watchesRun(t, "running")
	_, out, _ := f.zae(t, "portal", "run", "--help")
	if !strings.Contains(out, "--follow ") || !strings.Contains(out, "stay, and print each row once until it ends or Ctrl-C") {
		t.Errorf("help: %q", out)
	}
	f = instanceOf(t, document(platform("portal", "/api/portal", testCommands)))
	if _, out, _ = f.zae(t, "portal", "test", "--help"); strings.Contains(out, "--follow") {
		t.Errorf("help of a command that watches always: %q", out)
	}
	_, _, errs := f.zae(t, "portal", "other", "--follow")
	if !strings.Contains(errs, "has nothing to follow") {
		t.Errorf("%q", errs)
	}
}

// A list that goes on past what zae reads ends the watching, and says so.
func TestWatchReadsToABound(t *testing.T) {
	f, _, _ := watchesPaged(t, 1, "done", "c:done", "b:done", "a:done")
	was := allPages
	allPages = 2
	t.Cleanup(func() { allPages = was })
	code, _, errs := f.zae(t, "portal", "run", "7", "--follow")
	if code != exitcode.Failed {
		t.Errorf("exit %d", code)
	}
	same(t, "said", errs, fmt.Sprintf("zae: failed: portal run: the list goes on past what zae reads, 2 pages or %d rows\n", allRows)+
		"zae: portal run: watching ended; nothing was stopped\n")
	same(t, "sent", strings.Join(queries(t, f), " "), "limit=1 limit=1&offset=1")
}
