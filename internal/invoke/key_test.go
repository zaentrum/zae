package invoke

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/zaentrum/zae/internal/capability"
	"github.com/zaentrum/zae/internal/exitcode"
	"github.com/zaentrum/zae/internal/instance"
)

// The commands the tests of the key run: start says key and asks, poke says
// none, and the others are a file sent, a file fetched, a read and a wait, a
// GraphQL mutation and a command with a time of its own.
const keyCommands = `
  {"name": "start", "method": "POST", "path": "/things/{id}/start", "role": "admin", "key": true,
   "params": [{"name": "id", "in": "path", "required": true, "positional": true}, {"name": "note", "in": "body"}],
   "body": {"note": "{note}"},
   "confirm": {"plan": {"path": "/things/{id}", "output": {"lines": [{"text": "starts {title}"}]}}},
   "wait": {"read": {"path": "/things/{id}/state"}, "until": {"path": "done", "is": true}},
   "output": {"lines": [{"text": "started {id}"}]}},
  {"name": "poke", "method": "POST", "path": "/poke", "role": "admin", "output": {"lines": [{"text": "poked"}]}},
  {"name": "load", "method": "POST", "path": "/load", "role": "admin", "key": true,
   "params": [{"name": "file", "type": "file", "positional": true, "required": true}]},
  {"name": "pull", "method": "POST", "path": "/pull", "role": "admin", "key": true, "output": {"file": true}},
  {"name": "slow", "method": "POST", "path": "/slow", "role": "admin", "key": true, "timeout": 1,
   "output": {"lines": [{"text": "done"}]}},
  {"name": "move", "method": "POST", "path": "/graphql", "role": "admin", "key": true,
   "body": {"query": "mutation { move { id } }", "result": "move"}, "output": {"lines": [{"text": "moved {id}"}]}},
  {"name": "drag", "method": "POST", "path": "/drag", "role": "admin", "key": true, "timeout": 1, "output": {"file": true}},
  {"name": "sweep", "method": "GET", "path": "/sweep", "role": "admin", "key": true,
   "params": [{"name": "limit", "in": "query", "type": "int"}, {"name": "offset", "in": "query", "type": "int"}],
   "page": {"size": "limit", "offset": "offset", "total": "total", "default": 1, "max": 1},
   "output": {"items": "items", "columns": [{"heading": "N", "path": "n"}]}},
  {"name": "browse", "method": "GET", "path": "/browse", "role": "admin",
   "params": [{"name": "limit", "in": "query", "type": "int"}, {"name": "offset", "in": "query", "type": "int"}],
   "page": {"size": "limit", "offset": "offset", "total": "total", "default": 1, "max": 1},
   "output": {"items": "items", "columns": [{"heading": "N", "path": "n"}]}}`

const (
	thingRoute = "GET /api/portal/things/t1"
	startRoute = "POST /api/portal/things/t1/start"
)

// keyed is a portal with the key's commands.
func keyed(t *testing.T) *fake {
	t.Helper()
	t.Setenv(instance.TokenEnv, "the-bearer")
	f := instanceOf(t, document(platform("portal", "/api/portal", keyCommands)))
	f.answers(thingRoute, `{"title": "Thing one"}`)
	return f
}

// drops breaks the connection on the first n calls of a route, without an
// answer, and then answers with status and body.
func drops(n, status int, body string) http.HandlerFunc {
	var mu sync.Mutex
	seen := 0
	return func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen++
		now := seen
		mu.Unlock()
		if now <= n {
			panic(http.ErrAbortHandler)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		fmt.Fprint(w, body)
	}
}

// sentKeys are the keys of the requests that had the method.
func sentKeys(calls []sent, method string) []string {
	var keys []string
	for _, c := range calls {
		if c.method == method {
			keys = append(keys, c.key)
		}
	}
	return keys
}

// R.C31: the command's own call has a key, one for each run; a read of its
// plan or its wait has none, and a command that declares none sends none.
func TestACommandsOwnCallHasAKeyOfItsOwn(t *testing.T) {
	f := keyed(t)
	f.answers(startRoute, `{"id": "r1"}`)
	f.answers("GET /api/portal/things/t1/state", `{"done": true}`)
	f.answers("POST /api/portal/poke", `{}`)
	for _, args := range [][]string{{"start", "t1", "--yes", "--wait"}, {"start", "t1", "--yes"}, {"poke"}} {
		if code, out, errs := f.zae(t, "portal", args...); code != exitcode.OK {
			t.Fatalf("%v: %d %q %q", args, code, out, errs)
		}
	}
	calls := f.only(t, thingRoute, startRoute, "GET /api/portal/things/t1/state", thingRoute, startRoute, "POST /api/portal/poke")
	first, second := calls[1].key, calls[4].key
	if len(first) < 20 || len(second) < 20 || first == second || strings.ContainsAny(first, " \t\r\n") {
		t.Errorf("each run has a key of its own: %q, %q", first, second)
	}
	for _, i := range []int{0, 2, 3, 5} {
		if calls[i].key != "" {
			t.Errorf("%s: no key, got %q", calls[i], calls[i].key)
		}
	}
}

// A call with a key that got no answer is made once more: the same bytes and
// the same key.
func TestACallWithAKeyAndNoAnswerIsMadeOnceMore(t *testing.T) {
	f := keyed(t)
	f.on(startRoute, drops(1, 200, `{"id": "r1"}`))
	code, out, errs := f.zae(t, "portal", "start", "t1", "--note", "n", "--yes")
	calls := f.only(t, thingRoute, startRoute, startRoute)
	if code != exitcode.OK || !strings.Contains(out, "started r1") {
		t.Errorf("the second answer counts: %d %q %q", code, out, errs)
	}
	if a, b := calls[1], calls[2]; a.key == "" || a.key != b.key || a.body != b.body || a.query != b.query || !strings.Contains(b.body, `"note":"n"`) {
		t.Errorf("the same call with the same key: %q %q, %q %q", a.key, a.body, b.key, b.body)
	}
}

// Once more and no more: where the second call gets no answer either, that is
// the end of it. The plan's read before leaves a connection open, on which
// Go's transport would send a request with a key again by itself.
func TestACallIsMadeTwiceAtMost(t *testing.T) {
	f := keyed(t)
	f.on(startRoute, drops(99, 200, ""))
	code, out, errs := f.zae(t, "portal", "start", "t1", "--yes")
	f.only(t, thingRoute, startRoute, startRoute)
	if code != exitcode.Undetermined || !strings.Contains(errs, "undetermined: portal start") {
		t.Errorf("no answer is exit 4: %d %q %q", code, out, errs)
	}
}

func TestWithoutAKeyNoCallIsMadeAgain(t *testing.T) {
	f := keyed(t)
	f.on("POST /api/portal/poke", drops(1, 200, `{}`))
	code, _, errs := f.zae(t, "portal", "poke")
	f.only(t, "POST /api/portal/poke")
	if code != exitcode.Undetermined {
		t.Errorf("no answer is exit 4: %d %q", code, errs)
	}
}

// An answer of any kind, a half one too, is an answer: nothing is sent again.
func TestAfterAnAnswerNothingIsSentAgain(t *testing.T) {
	for name, c := range map[string]struct {
		answer http.HandlerFunc
		code   int
	}{
		"done":          {drops(0, 200, `{"id": "r1"}`), exitcode.OK},
		"a failure":     {drops(0, 500, `{"error": "unavailable"}`), exitcode.Failed},
		"a gateway":     {drops(0, 503, `<html>away</html>`), exitcode.Failed},
		"not signed in": {drops(0, 401, ``), exitcode.Forbidden},
		"not there":     {drops(0, 404, `{"message": "no such thing"}`), exitcode.Failed},
		"a redirect":    {drops(0, 302, ``), exitcode.Failed},
		"half an answer": {func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Length", "100")
			fmt.Fprint(w, `{"id":`)
		}, exitcode.Undetermined},
	} {
		t.Run(name, func(t *testing.T) {
			f := keyed(t)
			f.on(startRoute, c.answer)
			code, out, errs := f.zae(t, "portal", "start", "t1", "--yes")
			f.only(t, thingRoute, startRoute)
			if code != c.code {
				t.Errorf("%d %q %q, want %d", code, out, errs, c.code)
			}
		})
	}
}

// A call that got none in time got no answer at all: it is made once more,
// with a time of its own.
func TestNoAnswerInTimeIsNoAnswer(t *testing.T) {
	f := keyed(t)
	var mu sync.Mutex
	seen := 0
	f.on("POST /api/portal/slow", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen++
		first := seen == 1
		mu.Unlock()
		if first {
			<-r.Context().Done()
			return
		}
		fmt.Fprint(w, `{}`)
	})
	code, out, errs := f.zae(t, "portal", "slow")
	calls := f.only(t, "POST /api/portal/slow", "POST /api/portal/slow")
	if code != exitcode.OK || !strings.Contains(out, "done") || calls[0].key == "" || calls[0].key != calls[1].key {
		t.Errorf("%d %q %q, keys %q", code, out, errs, sentKeys(calls, "POST"))
	}
}

// A file that is the body is read once, and sent once.
func TestAFileSentAsTheBodyIsSentOnce(t *testing.T) {
	f := keyed(t)
	f.on("POST /api/portal/load", drops(99, 200, ""))
	code, _, errs := f.zae(t, "portal", "load", writeFile(t, "the file"))
	calls := f.only(t, "POST /api/portal/load")
	if code != exitcode.Undetermined || calls[0].key == "" || calls[0].body != "the file" {
		t.Errorf("%d %q, key %q body %q", code, errs, calls[0].key, calls[0].body)
	}
}

func TestADownloadWithAKeyIsMadeOnceMore(t *testing.T) {
	f := keyed(t)
	f.on("POST /api/portal/pull", drops(1, 200, `the file`))
	to := filepath.Join(t.TempDir(), "got")
	code, out, errs := f.zae(t, "portal", "pull", "--output", to)
	calls := f.only(t, "POST /api/portal/pull", "POST /api/portal/pull")
	if got, _ := os.ReadFile(to); code != exitcode.OK || string(got) != "the file" || calls[0].key == "" || calls[0].key != calls[1].key {
		t.Errorf("%d %q %q: %q, keys %q", code, out, errs, got, sentKeys(calls, "POST"))
	}

	f = keyed(t)
	f.on("POST /api/portal/pull", drops(99, 200, ""))
	code, out, errs = f.zae(t, "portal", "pull", "--output", filepath.Join(t.TempDir(), "got"))
	f.only(t, "POST /api/portal/pull", "POST /api/portal/pull")
	if code != exitcode.Undetermined {
		t.Errorf("twice at most: %d %q %q", code, out, errs)
	}
}

func TestWhenACallIsMadeAgain(t *testing.T) {
	ended, cancel := context.WithCancel(context.Background())
	cancel()
	none := &errNoAnswer{errors.New("connection refused")}
	for name, c := range map[string]struct {
		cl   *call
		ctx  context.Context
		err  error
		want bool
	}{
		"a key and no answer": {&call{key: "k"}, context.Background(), none, true},
		"no key":              {&call{}, context.Background(), none, false},
		"a stream":            {&call{key: "k", stream: strings.NewReader("")}, context.Background(), none, false},
		"after Ctrl-C":        {&call{key: "k"}, ended, none, false},
		"a refusal":           {&call{key: "k"}, context.Background(), &errRefused{}, false},
		"no sign-in":          {&call{key: "k"}, context.Background(), &errNoSession{errors.New("x")}, false},
		"done":                {&call{key: "k"}, context.Background(), nil, false},
	} {
		if got := c.cl.again(c.ctx, c.err); got != c.want {
			t.Errorf("%s: again = %v", name, got)
		}
	}
}

// The specification's lines for a key's refusals and a changed selection,
// whichever way a service says the code.
func TestTheRefusalsOfAKey(t *testing.T) {
	const (
		used    = "zae: refused: portal start was run with this key and other inputs\n"
		running = "zae: portal start still runs; nothing more was started\n"
		broke   = "zae: failed: portal start: the call with this key broke off; whether it was done is not known; nothing more was started\n"
		changed = "zae: refused: what portal start would change is not what was shown; run it again\n"
	)
	for name, c := range map[string]struct {
		status int
		body   string
		code   int
		line   string
	}{
		"key-used":          {409, `{"error": "key-used", "values": {}, "message": "key: used"}`, exitcode.Failed, used},
		"key-running":       {409, `{"error": "key-running"}`, exitcode.Undetermined, running},
		"key-broken-off":    {500, `{"error": "key-broken-off"}`, exitcode.Undetermined, broke},
		"selection-changed": {409, `{"error": "selection-changed"}`, exitcode.Failed, changed},
		"as a code":         {409, `{"error": "a sentence", "code": "key-used"}`, exitcode.Failed, used},
		"in the errors":     {409, `{"error": "a sentence", "errors": [{"message": "m", "extensions": {"code": "key-running"}}]}`, exitcode.Undetermined, running},
		"another code":      {409, `{"error": "busy", "message": "Busy now."}`, exitcode.Failed, "zae: failed: portal start: HTTP 409: Busy now.\n"},
	} {
		t.Run(name, func(t *testing.T) {
			f := keyed(t)
			f.on(startRoute, drops(0, c.status, c.body))
			code, _, errs := f.zae(t, "portal", "start", "t1", "--yes")
			f.only(t, thingRoute, startRoute)
			if code != c.code || errs != c.line {
				t.Errorf("%d %q, want %d %q", code, errs, c.code, c.line)
			}
		})
	}
}

// A GraphQL service says the code in its errors, with a status of 200.
func TestTheRefusalsOfAKeyFromAGraphQLService(t *testing.T) {
	f := keyed(t)
	f.on("POST /api/portal/graphql", drops(0, 200, `{"errors": [{"message": "m", "extensions": {"code": "key-running"}}]}`))
	code, _, errs := f.zae(t, "portal", "move")
	if code != exitcode.Undetermined || errs != "zae: portal move still runs; nothing more was started\n" {
		t.Errorf("%d %q", code, errs)
	}
	if calls := f.only(t, "POST /api/portal/graphql"); calls[0].key == "" {
		t.Error("a mutation that declares key has one")
	}
}

// The repeat's answer is said as it is: a first call that still runs is not
// waited for.
func TestKeyRunningOnTheRepeatIsNotWaitedFor(t *testing.T) {
	f := keyed(t)
	f.on(startRoute, drops(1, 409, `{"error": "key-running"}`))
	code, _, errs := f.zae(t, "portal", "start", "t1", "--yes")
	f.only(t, thingRoute, startRoute, startRoute)
	if code != exitcode.Undetermined || errs != "zae: portal start still runs; nothing more was started\n" {
		t.Errorf("%d %q", code, errs)
	}
}

// A command without a key has no key's refusals: the service's words stand. A
// changed selection is one for every command.
func TestAKeysRefusalsAreOnlyForACallWithAKey(t *testing.T) {
	for code, want := range map[string]string{
		"key-used":          "zae: failed: portal poke: HTTP 409: the words\n",
		"key-running":       "zae: failed: portal poke: HTTP 409: the words\n",
		"key-broken-off":    "zae: failed: portal poke: HTTP 409: the words\n",
		"selection-changed": "zae: refused: what portal poke would change is not what was shown; run it again\n",
	} {
		f := keyed(t)
		f.on("POST /api/portal/poke", drops(0, 409, `{"error": "`+code+`", "message": "the words"}`))
		exit, _, errs := f.zae(t, "portal", "poke")
		if exit != exitcode.Failed || errs != want {
			t.Errorf("%s: %d %q", code, exit, errs)
		}
	}
}

// The first call may have arrived. A repeat that was not let in, not looked at
// or failed without a key's code says nothing of it: the outcome stays unknown,
// for an answer read whole and for a file alike.
func TestARepeatThatSaysNothingOfTheFirstCallLeavesItUndetermined(t *testing.T) {
	answers := map[string]struct {
		status int
		body   string
	}{
		"401":                {401, ``},
		"403":                {403, `{"error": "forbidden"}`},
		"408":                {408, ``},
		"429":                {429, `{"message": "slow down"}`},
		"500":                {500, `{"error": "unavailable"}`},
		"502":                {502, `<html>bad gateway</html>`},
		"a router's 503":     {503, `<html>not available</html>`},
		"a service's 503":    {503, `{"error": "unavailable", "message": "unavailable"}`},
		"504":                {504, ``},
		"a redirect":         {302, ``},
		"a route's 404":      {404, `404 page not found`},
		"another 5xx's code": {500, `{"code": "fault"}`},
	}
	for name, a := range answers {
		for _, args := range [][]string{{"start", "t1", "--yes"}, {"pull", "--output", "got"}} {
			t.Run(name+" "+args[0], func(t *testing.T) {
				t.Chdir(t.TempDir())
				f := keyed(t)
				f.on(startRoute, drops(1, a.status, a.body))
				f.on("POST /api/portal/pull", drops(1, a.status, a.body))
				code, out, errs := f.zae(t, "portal", args...)
				if got := len(sentKeys(f.got(), "POST")); got != 2 {
					t.Fatalf("made twice: %d %q", got, errs)
				}
				if code != exitcode.Undetermined || !strings.Contains(errs, "undetermined: portal "+args[0]+" could not be executed") {
					t.Errorf("%d %q %q", code, out, errs)
				}
				if _, err := os.Stat("got"); err == nil {
					t.Error("no file was written")
				}
			})
		}
	}
}

// What the repeat does say of the first call is said: the key's codes, with a
// 5xx too, and the service's own refusal.
func TestARepeatThatSaysSomethingIsSaid(t *testing.T) {
	for name, c := range map[string]struct {
		status int
		body   string
		code   int
		line   string
	}{
		"used":        {409, `{"error": "key-used"}`, exitcode.Failed, "zae: refused: portal start was run with this key and other inputs\n"},
		"broken off":  {500, `{"error": "key-broken-off"}`, exitcode.Undetermined, "zae: failed: portal start: the call with this key broke off; whether it was done is not known; nothing more was started\n"},
		"a refusal":   {409, `{"error": "busy", "message": "Busy now."}`, exitcode.Failed, "zae: failed: portal start: HTTP 409: Busy now.\n"},
		"not there":   {404, `{"message": "no such thing"}`, exitcode.Failed, "zae: failed: portal start: HTTP 404: no such thing\n"},
		"still going": {503, `{"error": "key-running"}`, exitcode.Undetermined, "zae: portal start still runs; nothing more was started\n"},
	} {
		t.Run(name, func(t *testing.T) {
			f := keyed(t)
			f.on(startRoute, drops(1, c.status, c.body))
			code, _, errs := f.zae(t, "portal", "start", "t1", "--yes")
			if code != c.code || errs != c.line {
				t.Errorf("%d %q, want %d %q", code, errs, c.code, c.line)
			}
		})
	}
}

// No sign-in left for the repeat: it was not sent, and says nothing.
func TestARepeatWithoutASignInSaysNothing(t *testing.T) {
	if !silent(&errNoSession{errors.New("x")}) {
		t.Error("a repeat that was not sent tells nothing of the first call")
	}
	for name, err := range map[string]error{
		"done":      nil,
		"no answer": &errNoAnswer{errors.New("x")},
		"refused":   &errRefused{status: 409},
		"not sent":  &errRefused{},
	} {
		if silent(err) {
			t.Errorf("%s: its own failure stands", name)
		}
	}
}

// commands[].key is read, and a command that says it in another form is one
// this zae can't read.
func TestKeyOfADescriptor(t *testing.T) {
	var names []string
	for _, c := range []string{`{"name":"a","key":true}`, `{"name":"b","key":false}`, `{"name":"c"}`, `{"name":"d","key":"yes"}`} {
		var cmd capability.Command
		if err := cmd.UnmarshalJSON([]byte(c)); err != nil {
			t.Fatal(err)
		}
		names = append(names, fmt.Sprintf("%s %v %v", cmd.Name, cmd.Key, cmd.Unreadable != ""))
	}
	if want := []string{"a true false", "b false false", "c false false", "d false true"}; !slices.Equal(names, want) {
		t.Errorf("%q", names)
	}
}
