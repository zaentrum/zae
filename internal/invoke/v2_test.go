package invoke

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/zaentrum/zae/internal/capability"
	"github.com/zaentrum/zae/internal/exitcode"
	"github.com/zaentrum/zae/internal/instance"
)

// sent is one request an instance received.
type sent struct {
	method, path, query, body, auth, accept, ctype string
}

func (s sent) String() string { return s.method + " " + s.path }

// fake is an instance: it answers discovery with a document, records every
// other request, and answers those as the test says.
type fake struct {
	*httptest.Server
	t   *testing.T
	doc string

	mu       sync.Mutex
	calls    []sent
	routes   map[string]http.HandlerFunc
	asked    []string // the queries discovery was asked with
	fallback http.HandlerFunc
}

// instanceOf starts an instance that answers discovery with doc. A %[1]s in
// doc is the instance's own address.
func instanceOf(t *testing.T, doc string) *fake {
	t.Helper()
	f := &fake{t: t, doc: doc, routes: map[string]http.HandlerFunc{}}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == capability.Path {
			f.mu.Lock()
			f.asked = append(f.asked, r.URL.RawQuery)
			doc := f.doc
			f.mu.Unlock()
			fmt.Fprint(w, strings.ReplaceAll(doc, "%[1]s", f.URL))
			return
		}
		body, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.calls = append(f.calls, sent{method: r.Method, path: r.URL.EscapedPath(), query: r.URL.RawQuery, body: string(body),
			auth: r.Header.Get("Authorization"), accept: r.Header.Get("Accept"), ctype: r.Header.Get("Content-Type")})
		h := f.routes[r.Method+" "+r.URL.Path]
		if h == nil {
			h = f.fallback
		}
		f.mu.Unlock()
		if h == nil {
			http.NotFound(w, r)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		h(w, r)
	}))
	t.Cleanup(f.Close)
	return f
}

// on answers one route: "GET /api/portal/apps/sample/api/things".
func (f *fake) on(route string, h http.HandlerFunc) *fake {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.routes[route] = h
	return f
}

// answers answers one route with a body, as JSON.
func (f *fake) answers(route, body string) *fake {
	return f.on(route, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, body)
	})
}

// got are the requests the instance received, discovery aside.
func (f *fake) got() []sent {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]sent(nil), f.calls...)
}

// nothingSent asserts that zae sent nothing but its question to discovery.
func (f *fake) nothingSent(t *testing.T) {
	t.Helper()
	if calls := f.got(); len(calls) != 0 {
		t.Errorf("nothing may be sent, and the instance received %v", calls)
	}
}

// only asserts the requests the instance received, each as "METHOD /path".
func (f *fake) only(t *testing.T, want ...string) []sent {
	t.Helper()
	calls := f.got()
	var have []string
	for _, c := range calls {
		have = append(have, c.String())
	}
	if strings.Join(have, "\n") != strings.Join(want, "\n") {
		t.Fatalf("the instance received\n  %s\nwant\n  %s", strings.Join(have, "\n  "), strings.Join(want, "\n  "))
	}
	return calls
}

// zae runs `zae <service> <args…> --url <instance>`.
func (f *fake) zae(t *testing.T, service string, args ...string) (code int, out, errs string) {
	t.Helper()
	return capture(t, func() int { return Run(service, append(args, "--url", f.URL)) })
}

// document is a discovery document of version 2 with these services.
func document(services ...string) string {
	return `{"capabilityVersion": 2, "newer": [], "services": [` + strings.Join(services, ",") + `]}`
}

// addon is an addon's service of version 2, reached under its own name.
func addon(name string, commands ...string) string {
	return fmt.Sprintf(`{"capabilityVersion": 2, "service": %q, "kind": "addon", "proxyKey": %q, "commands": [%s]}`,
		name, name, strings.Join(commands, ","))
}

// platform is a service the document marks platform, at a base.
func platform(name, base string, commands ...string) string {
	return fmt.Sprintf(`{"capabilityVersion": 2, "service": %q, "kind": "platform", "base": %q, "commands": [%s]}`,
		name, base, strings.Join(commands, ","))
}

// person puts a person at the terminal who types these lines.
func person(t *testing.T, typed string) {
	t.Helper()
	was, wasTerminal := stdin, stdinIsTerminal
	stdin, stdinIsTerminal = strings.NewReader(typed), func() bool { return true }
	t.Cleanup(func() { stdin, stdinIsTerminal = was, wasTerminal })
}

// piped puts a pipe on stdin that holds this.
func piped(t *testing.T, content string) {
	t.Helper()
	was, wasTerminal := stdin, stdinIsTerminal
	stdin, stdinIsTerminal = strings.NewReader(content), func() bool { return false }
	t.Cleanup(func() { stdin, stdinIsTerminal = was, wasTerminal })
}

// secretTyped answers every secret zae asks for on the terminal, and counts
// the questions.
func secretTyped(t *testing.T, value string) *int {
	t.Helper()
	asked := 0
	was := readSecret
	readSecret = func(_ *session, name string) (string, error) {
		asked++
		fmt.Fprintf(stderr, "%s (not shown): \n", name)
		return value, nil
	}
	t.Cleanup(func() { readSecret = was })
	return &asked
}

// filesOpened counts the files zae opens for an input or a secret.
func filesOpened(t *testing.T) *[]string {
	t.Helper()
	var opened []string
	was := openFile
	openFile = func(name string) (*os.File, error) {
		opened = append(opened, name)
		return was(name)
	}
	t.Cleanup(func() { openFile = was })
	return &opened
}

const people = `
  {"name": "people", "summary": "the people of the platform", "method": "GET", "path": "/people", "role": "admin",
   "output": {"items": "people", "columns": [{"heading": "username", "path": "username"}, {"heading": "role", "path": "role"}]}},
  {"name": "people add", "summary": "adds a person", "method": "POST", "path": "/people", "role": "admin",
   "params": [
     {"name": "username", "in": "body", "type": "string", "required": true, "positional": true, "summary": "the name they sign in with"},
     {"name": "displayName", "in": "body", "type": "string", "summary": "the name shown"},
     {"name": "role", "in": "body", "type": "string", "values": {"admin": "ADMIN", "user": "USER"}, "default": "USER"},
     {"name": "ratingCap", "in": "body", "type": "int", "clear": "none"},
     {"name": "sendInvite", "in": "body", "type": "bool"},
     {"name": "tags", "in": "body", "type": "list"}
   ],
   "body": {"username": "{username}", "displayName": "{displayName}", "role": "{role}", "ratingCap": "{ratingCap}",
            "sendInvite": "{sendInvite}", "tags": "{tags}", "kind": "person"},
   "output": {"lines": [{"text": "added {username} as {role}"}]}},
  {"name": "people remove", "summary": "removes a person and what they kept", "method": "DELETE", "path": "/people/{id}", "role": "admin",
   "params": [{"name": "id", "in": "path", "required": true, "positional": true},
              {"name": "keepData", "in": "query", "type": "bool"}],
   "confirm": {"plan": {"path": "/people/{id}/removal", "output": {"lines": [{"text": "removes {username}, {lists} lists and {history} plays"}]}},
               "type": {"plan": "username"}, "typeWhen": "keepData"},
   "output": {"lines": [{"text": "removed {input.id}"}]}}`

// R.C23: `zae <service> <words…>` is matched against the service's commands,
// the longest name first: `people add mia` runs "people add" with mia as its
// first argument, and `people` runs "people".
func TestRC23TheLongestNameIsMatchedFirst(t *testing.T) {
	f := instanceOf(t, document(platform("portal", "/api/portal", people)))
	f.answers("GET /api/portal/people", `{"people": [{"username": "mia", "role": "admin"}]}`)
	f.answers("POST /api/portal/people", `{"username": "mia", "role": "USER"}`)

	code, out, errs := f.zae(t, "portal", "people")
	if code != exitcode.OK || !strings.Contains(out, "USERNAME") || !strings.Contains(out, "mia") {
		t.Fatalf("zae portal people runs \"people\": %d %q %q", code, out, errs)
	}
	code, out, errs = f.zae(t, "portal", "people", "add", "mia")
	if code != exitcode.OK || strings.TrimSpace(out) != "added mia as USER" {
		t.Fatalf("zae portal people add mia runs \"people add\" with mia as its first argument: %d %q %q", code, out, errs)
	}
	calls := f.only(t, "GET /api/portal/people", "POST /api/portal/people")
	if !strings.Contains(calls[1].body, `"username":"mia"`) {
		t.Errorf("mia is the first argument: %s", calls[1].body)
	}

	// A word that is no command's name is not offered, and says what is.
	code, _, errs = f.zae(t, "portal", "persons")
	if code != exitcode.NotOffered || !strings.Contains(errs, `declares no command "persons"`) || !strings.Contains(errs, "people add") {
		t.Errorf("want 3 and the commands there are: %d %q", code, errs)
	}
	// zae's own flags may stand anywhere; the command's words come before
	// the first flag that is its own.
	code, out, _ = capture(t, func() int {
		return Run("portal", []string{"--url", f.URL, "--json", "people", "add", "mia", "--role", "admin"})
	})
	if code != exitcode.OK || !strings.Contains(out, `"username":"mia"`) {
		t.Errorf("zae's own flags before the command's words: %d %q", code, out)
	}
}

// R.C23: inputs are flags named after them in kebab-case, and the positional
// ones arguments. An input that is not given is left out: its key leaves the
// body. A default counts as given; "{name}" stands for the value as JSON of
// its type; a word of `values` is sent as what the descriptor maps it to; the
// clear value is sent as null; a list takes its flag again for each value,
// and given once and empty is [].
func TestRC23InputsAreFlagsAndArguments(t *testing.T) {
	f := instanceOf(t, document(platform("portal", "/api/portal", people)))
	f.answers("POST /api/portal/people", `{}`)
	body := func(args ...string) string {
		t.Helper()
		f.mu.Lock()
		f.calls = nil
		f.mu.Unlock()
		code, _, errs := f.zae(t, "portal", append([]string{"people", "add"}, args...)...)
		if code != exitcode.OK {
			t.Fatalf("zae portal people add %v: %d %q", args, code, errs)
		}
		return f.only(t, "POST /api/portal/people")[0].body
	}

	// Only what is given, and the default; the text that is no placeholder
	// stays.
	if got := body("mia"); got != `{"username":"mia","role":"USER","kind":"person"}` {
		t.Errorf("an input that is not given leaves the body: %s", got)
	}
	// Each type as JSON of its type, in the body's own order.
	got := body("mia", "--display-name", "Mia M.", "--role", "admin", "--rating-cap", "12", "--send-invite", "--tags", "kids", "--tags", "guest")
	want := `{"username":"mia","displayName":"Mia M.","role":"ADMIN","ratingCap":12,"sendInvite":true,"tags":["kids","guest"],"kind":"person"}`
	if got != want {
		t.Errorf("each input as JSON of its type:\n got %s\nwant %s", got, want)
	}
	// --name=false for false; --rating-cap none empties it; a list given
	// once and empty is the empty list; an empty text is sent as it is.
	got = body("mia", "--send-invite=false", "--rating-cap", "none", "--tags", "", "--display-name", "")
	want = `{"username":"mia","displayName":"","role":"USER","ratingCap":null,"sendInvite":false,"tags":[],"kind":"person"}`
	if got != want {
		t.Errorf("false, the clear value, the empty list and the empty text:\n got %s\nwant %s", got, want)
	}
	// = works as a space does.
	if got := body("mia", "--display-name=Mia", "--rating-cap=16"); !strings.Contains(got, `"displayName":"Mia"`) || !strings.Contains(got, `"ratingCap":16`) {
		t.Errorf("--name=value: %s", got)
	}

	// What is not the line's to give is usage, exit 2, and nothing is sent.
	for name, args := range map[string][]string{
		"a required argument left out":  {},
		"a word values does not name":   {"mia", "--role", "owner"},
		"a number that is none":         {"mia", "--rating-cap", "twelve"},
		"a flag the command has not":    {"mia", "--colour", "red"},
		"an argument too many":          {"mia", "lea"},
		"a bool that is neither":        {"mia", "--send-invite=perhaps"},
		"a flag without its value":      {"mia", "--display-name"},
		"version 1's --data":            {"mia", "--data", `{"username":"lea"}`},
		"a flag it has no use for":      {"mia", "--limit", "5"},
		"--timeout without --wait":      {"mia", "--timeout", "5m"},
		"--follow with nothing to tail": {"mia", "--follow"},
	} {
		f.mu.Lock()
		f.calls = nil
		f.mu.Unlock()
		code, _, errs := f.zae(t, "portal", append([]string{"people", "add"}, args...)...)
		if code != exitcode.Usage || !strings.Contains(errs, "usage") {
			t.Errorf("%s: want exit 2 and a usage line, got %d %q", name, code, errs)
		}
		f.nothingSent(t)
	}
	// A word that values does not name lists the ones it does.
	if _, _, errs := f.zae(t, "portal", "people", "add", "mia", "--role", "owner"); !strings.Contains(errs, "admin, user") {
		t.Errorf("the words values takes are listed: %q", errs)
	}
}

// R.C23: a path's placeholder is filled with the value, escaped as one
// segment of a path; a value that is empty, . or .. is refused, as usage,
// before anything is sent. An input in the query is a parameter of its name.
func TestRC23APlaceholderIsFilledInsideOneSegment(t *testing.T) {
	f := instanceOf(t, document(platform("portal", "/api/portal", people)))
	f.fallback = func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"username": "mia", "lists": 2, "history": 40}`)
	}

	code, _, errs := f.zae(t, "portal", "people", "remove", "username:mia/../x y", "--keep-data=false", "--yes")
	if code != exitcode.OK {
		t.Fatalf("%d %q", code, errs)
	}
	calls := f.got()
	last := calls[len(calls)-1]
	if last.method != "DELETE" || last.path != "/api/portal/people/username:mia%2F..%2Fx%20y" || last.query != "keepData=false" {
		t.Errorf("the value is one segment of the path, and the flag a parameter of the query: %s %s?%s", last.method, last.path, last.query)
	}

	for _, value := range []string{"", ".", ".."} {
		f.mu.Lock()
		f.calls = nil
		f.mu.Unlock()
		code, _, errs := f.zae(t, "portal", "people", "remove", value, "--yes")
		if code != exitcode.Usage || !strings.Contains(errs, "zae: usage: id cannot be empty, . or ..") {
			t.Errorf("the value %q: want exit 2 and the usage line for it, got %d %q", value, code, errs)
		}
		f.nothingSent(t)
	}
}

// R.C23: a command that changes something shows its plan and asks: the
// instance, what the command does, each input with its value, and the answer
// of its plan; then "go on? [y/N]". --yes goes on without asking. Answered
// no, nothing is sent: "nothing changed", exit 1.
func TestRC23ACommandThatChangesSomethingShowsItsPlanAndAsks(t *testing.T) {
	f := instanceOf(t, document(platform("portal", "/api/portal", people)))
	f.answers("GET /api/portal/people/mia/removal", `{"username": "mia", "lists": 2, "history": 40}`)
	f.answers("DELETE /api/portal/people/mia", `{}`)

	person(t, "y\n")
	code, out, errs := f.zae(t, "portal", "people", "remove", "mia")
	if code != exitcode.OK {
		t.Fatalf("%d %q %q", code, out, errs)
	}
	for _, want := range []string{
		f.URL + " — portal people remove", // the instance, and the command
		"removes a person and what they kept",
		"id", "mia", // each input with its value
		"removes mia, 2 lists and 40 plays", // the answer of its plan
		"go on? [y/N]",
		"removed mia",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the plan and the question hold %q:\n%s", want, out)
		}
	}
	f.only(t, "GET /api/portal/people/mia/removal", "DELETE /api/portal/people/mia")

	// Anything but y or yes is no: the plan was read, and nothing is sent.
	for _, typed := range []string{"n\n", "\n", "", "yes please\n"} {
		f.mu.Lock()
		f.calls = nil
		f.mu.Unlock()
		person(t, typed)
		code, out, _ := f.zae(t, "portal", "people", "remove", "mia")
		if code != exitcode.Failed || !strings.Contains(out, "nothing changed") {
			t.Errorf("typed %q: want \"nothing changed\" and exit 1, got %d %q", typed, code, out)
		}
		f.only(t, "GET /api/portal/people/mia/removal")
	}

	// --yes goes on without asking, with the plan shown all the same.
	f.mu.Lock()
	f.calls = nil
	f.mu.Unlock()
	piped(t, "")
	code, out, _ = f.zae(t, "portal", "people", "remove", "mia", "--yes")
	if code != exitcode.OK || strings.Contains(out, "go on?") || !strings.Contains(out, "removes mia, 2 lists and 40 plays") || !strings.Contains(out, "removed mia") {
		t.Errorf("--yes: %d %q", code, out)
	}
	f.only(t, "GET /api/portal/people/mia/removal", "DELETE /api/portal/people/mia")
}

// R.C23: without a terminal to ask on, a command that asks needs --yes, and
// exits 2 before anything is sent — and before a secret or a file is read.
func TestRC23ACommandThatAsksWithNoTerminalNeedsYes(t *testing.T) {
	f := instanceOf(t, document(platform("portal", "/api/portal", people)))
	opened := filesOpened(t)
	piped(t, "y\n")
	code, out, errs := f.zae(t, "portal", "people", "remove", "mia")
	want := "zae: usage: stdin is not a terminal, so zae will not ask before removes a person and what they kept — add --yes"
	if code != exitcode.Usage || strings.TrimSpace(errs) != want || out != "" {
		t.Errorf("want exit 2 and the line that asks for --yes, got %d %q %q", code, out, errs)
	}
	f.nothingSent(t)
	if len(*opened) != 0 {
		t.Errorf("no file is read: %v", *opened)
	}
}

// R.C23: where confirm.type names a value, the question asks for that value
// to be typed instead, and with typeWhen only while that input is given.
func TestRC23WhatCannotBeGotBackIsTyped(t *testing.T) {
	f := instanceOf(t, document(platform("portal", "/api/portal", people)))
	f.answers("GET /api/portal/people/mia/removal", `{"username": "mia", "lists": 2, "history": 40}`)
	f.answers("DELETE /api/portal/people/mia", `{}`)

	// typeWhen names keepData: not given, the question is y/N.
	person(t, "y\n")
	if code, out, _ := f.zae(t, "portal", "people", "remove", "mia"); code != exitcode.OK || !strings.Contains(out, "go on? [y/N]") {
		t.Errorf("without the input typeWhen names, the question is go on?: %d %q", code, out)
	}
	// Given, the plan's value has to be typed: y is not it.
	person(t, "y\n")
	code, out, _ := f.zae(t, "portal", "people", "remove", "mia", "--keep-data")
	if code != exitcode.Failed || !strings.Contains(out, "type mia to go on:") || !strings.Contains(out, "nothing changed") {
		t.Errorf("y is not the value: %d %q", code, out)
	}
	person(t, "mia\n")
	code, out, _ = f.zae(t, "portal", "people", "remove", "mia", "--keep-data")
	if code != exitcode.OK || !strings.Contains(out, "type mia to go on:") || !strings.Contains(out, "removed mia") {
		t.Errorf("the value typed goes on: %d %q", code, out)
	}
}

// R.C23: "{plan.<path>}" is the value at that path of the plan's answer, as
// the question showed it, so that nothing is done when what was asked about
// changed meanwhile.
func TestRC23ABodySendsBackWhatThePlanAnswered(t *testing.T) {
	f := instanceOf(t, document(platform("catalog", "/api/manage", `
	  {"name": "rework matching", "summary": "queues the titles that match", "method": "POST", "path": "/rework",
	   "params": [{"name": "rule", "in": "body", "required": true, "positional": true}],
	   "confirm": {"plan": {"path": "/rework/matching?rule={rule}"}},
	   "body": {"rule": "{rule}", "count": "{plan.count}", "fingerprint": "{plan.titles.fingerprint}", "missing": "{plan.none}"}}`)))
	f.answers("GET /api/manage/rework/matching", `{"count": 1204, "titles": {"fingerprint": "9f3a"}}`)
	f.answers("POST /api/manage/rework", `{"queued": 1204}`)
	piped(t, "")
	code, out, errs := f.zae(t, "catalog", "rework", "matching", "package-size", "--yes")
	if code != exitcode.OK {
		t.Fatalf("%d %q %q", code, out, errs)
	}
	calls := f.only(t, "GET /api/manage/rework/matching", "POST /api/manage/rework")
	if calls[0].query != "rule=package-size" {
		t.Errorf("the plan's read is filled from the command's inputs: %q", calls[0].query)
	}
	if calls[1].body != `{"rule":"package-size","count":1204,"fingerprint":"9f3a","missing":null}` {
		t.Errorf("the body sends back the plan's values as they came: %s", calls[1].body)
	}
	// A plan without an output is printed as fields, a label for each value
	// at the top of its answer.
	if !strings.Contains(out, "count") || !strings.Contains(out, "1204") {
		t.Errorf("the plan is printed as fields: %q", out)
	}
}

const mail = `
  {"name": "mail set", "summary": "changes the mail settings", "method": "PATCH", "path": "/mail", "role": "admin",
   "params": [{"name": "host", "in": "body"}, {"name": "password", "in": "body", "secret": true},
              {"name": "token", "in": "body", "secret": true, "required": true}],
   "body": {"host": "{host}", "password": "{password}", "token": "{token}"},
   "confirm": {},
   "output": {"lines": [{"text": "Saved."}, {"text": "password: {input.password}", "when": {"path": "passwordSet", "set": true}}]}}`

// noSecret asserts that no text holds a secret.
func noSecret(t *testing.T, secret string, texts ...string) {
	t.Helper()
	for _, text := range texts {
		if strings.Contains(text, secret) {
			t.Fatalf("a secret reached what zae printed: %q", text)
		}
	}
}

// R.C23: a secret is asked for on the terminal without echo, or read from a
// file, --<name>-file FILE, or from stdin, --<name>-stdin. It is never taken
// from the command line, and never printed: the plan says "set". A required
// secret given neither way is asked for; an optional one only when its flag
// is given, bare — otherwise it is left out of the body, so that the one
// kept stays.
func TestRC23ASecretNeverGoesOnTheCommandLine(t *testing.T) {
	const secret, token = "correct horse battery", "t0ken-of-the-test"
	f := instanceOf(t, document(platform("portal", "/api/portal", mail)))
	// The service says the secret back, as a careless one does.
	f.on("PATCH /api/portal/mail", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if strings.Contains(string(body), "refuse") {
			http.Error(w, `{"error": "cannot sign in with `+secret+`"}`, http.StatusBadGateway)
			return
		}
		fmt.Fprint(w, `{"passwordSet": true}`)
	})
	sent := func() string {
		t.Helper()
		calls := f.got()
		f.mu.Lock()
		f.calls = nil
		f.mu.Unlock()
		if len(calls) != 1 {
			t.Fatalf("one call is made: %v", calls)
		}
		return calls[0].body
	}

	// The required secret is asked for; the optional one, not named, is
	// left out of the body.
	asked := secretTyped(t, token)
	person(t, "y\n")
	code, out, errs := f.zae(t, "portal", "mail", "set", "--host", "smtp.example.org")
	if code != exitcode.OK || *asked != 1 || !strings.Contains(errs, "token (not shown):") {
		t.Fatalf("a required secret is asked for: %d asked %d %q %q", code, *asked, out, errs)
	}
	if got := sent(); got != `{"host":"smtp.example.org","token":"`+token+`"}` {
		t.Errorf("an optional secret that is not given leaves the body: %s", got)
	}
	if !strings.Contains(out, "token") || !strings.Contains(out, "set") {
		t.Errorf("the plan names a secret as set: %q", out)
	}
	noSecret(t, token, out, errs)

	// Its flag given, bare, the optional one is asked for too. Its sentence
	// says "set" where it would name the secret.
	*asked = 0
	secretTyped(t, secret)
	person(t, "y\n")
	code, out, errs = f.zae(t, "portal", "mail", "set", "--password")
	if code != exitcode.OK || !strings.Contains(sent(), `"password":"`+secret+`"`) || !strings.Contains(out, "password: set") {
		t.Errorf("--password alone asks for it: %d %q %q", code, out, errs)
	}
	noSecret(t, secret, out, errs)

	// From a file, with the one line break an editor adds taken off; and
	// from stdin.
	dir := t.TempDir()
	file := filepath.Join(dir, "token")
	if err := os.WriteFile(file, []byte(token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	piped(t, secret+"\n")
	code, out, errs = f.zae(t, "portal", "mail", "set", "--token-file", file, "--password-stdin", "--yes")
	if got := sent(); code != exitcode.OK || got != `{"password":"`+secret+`","token":"`+token+`"}` {
		t.Errorf("a secret from a file and one from stdin: %d %s %q", code, got, errs)
	}
	noSecret(t, secret, out, errs)
	noSecret(t, token, out, errs)

	// Never from the command line: the value is not taken, and not said back.
	for name, args := range map[string][]string{
		"as the flag's value":        {"--token=" + token},
		"after the flag":             {"--token", token},
		"two ways for one secret":    {"--token", "--token-file", file},
		"stdin for two":              {"--token-stdin", "--password-stdin", "--yes"},
		"asked for with no terminal": {"--token", "--yes"},
	} {
		piped(t, token)
		code, out, errs := f.zae(t, "portal", append([]string{"mail", "set"}, args...)...)
		if code != exitcode.Usage {
			t.Errorf("%s: want exit 2, got %d %q", name, code, errs)
		}
		noSecret(t, token, out, errs)
		f.nothingSent(t)
	}
	// A value given with the flag is refused as such, and not taken for the
	// flag given bare.
	piped(t, "")
	if code, _, errs := f.zae(t, "portal", "mail", "set", "--token="+token, "--yes"); code != exitcode.Usage || !strings.Contains(errs, "is never taken from the command line") {
		t.Errorf("--token=value: want exit 2 and the line that says where a secret comes from, got %d %q", code, errs)
	}

	// What the service says back is the service's to word, and zae takes the
	// secret out of it.
	secretTyped(t, secret)
	piped(t, token)
	code, out, errs = f.zae(t, "portal", "mail", "set", "--host", "refuse", "--password-file", writeFile(t, secret), "--token-stdin", "--yes")
	if code != exitcode.Failed || !strings.Contains(errs, "cannot sign in with") {
		t.Errorf("the service's refusal is printed: %d %q", code, errs)
	}
	noSecret(t, secret, out, errs)
}

// writeFile writes content to a new file and returns its path.
func writeFile(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// R.C23: zae reaches a platform service's commands at its base on the
// instance's own origin, and only for a service the document marks platform;
// an addon's go through the portal's app proxy, under its proxy key. A
// command of the role none is sent without a bearer.
func TestRC23APlatformServiceIsCalledAtItsBase(t *testing.T) {
	t.Setenv(instance.TokenEnv, "the-bearer")
	f := instanceOf(t, document(
		platform("portal", "/api/portal", `{"name": "storage", "summary": "", "method": "GET", "path": "/storage"}`,
			`{"name": "setup state", "summary": "", "method": "GET", "path": "/setup/state", "role": "none"}`),
		`{"capabilityVersion": 2, "service": "requests", "kind": "addon", "proxyKey": "media-requests",
		  "commands": [{"name": "wanted", "summary": "", "method": "GET", "path": "/api/wanted", "role": "user"}]}`))
	f.fallback = func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{}`) }

	for _, args := range [][]string{{"portal", "storage"}, {"portal", "setup", "state"}, {"requests", "wanted"}} {
		if code, _, errs := f.zae(t, args[0], args[1:]...); code != exitcode.OK {
			t.Fatalf("zae %v: %d %q", args, code, errs)
		}
	}
	calls := f.only(t, "GET /api/portal/storage", "GET /api/portal/setup/state", "GET /api/portal/apps/media-requests/api/wanted")
	if calls[0].auth != "Bearer the-bearer" || calls[2].auth != "Bearer the-bearer" {
		t.Errorf("a command carries the caller's bearer: %q, %q", calls[0].auth, calls[2].auth)
	}
	if calls[1].auth != "" {
		t.Errorf("a command of the role none is sent without a bearer: %q", calls[1].auth)
	}
}

// echoes is a route that refuses with what it was sent in its answer, as a
// careless service does: in the error of a JSON answer, as a text, as the
// JSON it was sent, on one line, or with the line breaks a form sends, with
// padding before it so that the echo lies where a line is cut.
func echoes(how string, padding int) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sent, _ := io.ReadAll(r.Body)
		v, _ := parseJSON(sent)
		key, _ := at(v, "key").(string)
		pad := strings.Repeat("x", padding)
		w.WriteHeader(http.StatusBadRequest)
		switch how {
		case "in a JSON error":
			fmt.Fprintf(w, `{"error": %s}`, encode(pad+" invalid key: "+key))
		case "as a text":
			fmt.Fprint(w, pad+" invalid key: "+key)
		case "as the JSON it was sent":
			fmt.Fprintf(w, `{"pad": %q, "sent": %s}`, pad, sent)
		case "on one line":
			fmt.Fprint(w, pad+" invalid key: "+strings.Join(strings.Fields(key), " "))
		case "with the line breaks of a form":
			fmt.Fprint(w, pad+" invalid key: "+strings.ReplaceAll(key, "\n", "\r\n"))
		}
	}
}

// R.C23: a secret is taken out of what a service says back before the line
// is made one line and before it is cut to its length — whatever the secret
// holds: line breaks, as a key read from a file does, a tab, two spaces — and
// in each form a service may say it back in. Shortened first, a line would
// end in half a secret.
func TestRC23ASecretIsTakenOutOfARefusalBeforeTheLineIsShortened(t *testing.T) {
	for name, secret := range map[string]string{
		"a key of several lines": "line-one-of-the-key\nAAAABBBBCCCCDDDD\nEEEEFFFFGGGGHHHH\nlast-line-of-the-key",
		"two spaces":             "correct  horse  battery  staple",
		"a tab":                  "pass\tword-xyz-12345",
		"a quote and a slash":    `pa"ss\word<&>-67890`,
		"plain":                  "plain-secret-abcdef",
	} {
		// Every piece of the secret that would give it away.
		var pieces []string
		for _, piece := range strings.FieldsFunc(secret, func(r rune) bool { return r == '\n' || r == '\t' || r == ' ' }) {
			if len(piece) >= 6 {
				pieces = append(pieces, piece)
			}
		}
		for _, how := range []string{"in a JSON error", "as a text", "as the JSON it was sent", "on one line", "with the line breaks of a form"} {
			for _, padding := range []int{0, 150, 165, 180, 192, 199} {
				t.Run(fmt.Sprintf("%s, said back %s after %d", name, how, padding), func(t *testing.T) {
					t.Setenv(instance.TokenEnv, "the-bearer")
					f := instanceOf(t, document(addon("sample", `{"name": "set", "summary": "", "method": "POST", "path": "/api/set",
					  "params": [{"name": "key", "in": "body", "secret": true, "required": true}], "body": {"key": "{key}"}}`)))
					f.on("POST /api/portal/apps/sample/api/set", echoes(how, padding))
					code, out, errs := f.zae(t, "sample", "set", "--key-file", writeFile(t, secret))
					if code != exitcode.Failed || !strings.Contains(errs, "HTTP 400") {
						t.Fatalf("the refusal is printed: %d %q", code, errs)
					}
					for _, piece := range pieces {
						for n := len(piece); n >= 6; n-- {
							if strings.Contains(out+errs, piece[:n]) {
								t.Fatalf("%q of the secret is on the line: %q", piece[:n], errs)
							}
						}
					}
				})
			}
		}
	}
}

// R.C23: an answer that is no file is read whole, up to a bound that no list
// and no report comes near. Past it the command fails and says so: nothing
// is cut, and nothing of it is printed.
func TestRC23AnAnswerPastItsBoundIsAnErrorAndNotACut(t *testing.T) {
	was := maxAnswer
	maxAnswer = 64 << 10
	defer func() { maxAnswer = was }()
	f := instanceOf(t, document(addon("sample", `{"name": "big", "summary": "", "method": "GET", "path": "/api/big"}`)))
	size := int(maxAnswer)
	f.on("GET /api/portal/apps/sample/api/big", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"text": "`+strings.Repeat("a", size-len(`{"text": ""}`))+`"}`)
	})
	if code, out, errs := f.zae(t, "sample", "big", "--json"); code != exitcode.OK || len(out) < size-8 {
		t.Fatalf("an answer at the bound is printed whole: %d, %d bytes, %q", code, len(out), errs)
	}
	size++
	code, out, errs := f.zae(t, "sample", "big", "--json")
	if code != exitcode.Failed || out != "" || !strings.Contains(errs, "the answer is larger than") || !strings.Contains(errs, "none of it was printed") {
		t.Errorf("an answer past the bound: want exit 1, nothing printed and the line that names the bound, got %d, %d bytes, %q", code, len(out), errs)
	}
}

// R.C23: for a GraphQL operation the body holds its query, fixed in the
// descriptor, and its variables, filled as a body's values are; result is
// the path to the answer under data, and is the descriptor's own. A variable
// whose input is not given leaves the operation. A GraphQL error is the
// service's refusal.
func TestRC23AGraphQLOperation(t *testing.T) {
	f := instanceOf(t, document(platform("catalog", "/api/manage", `
	  {"name": "title", "summary": "one title", "method": "POST", "path": "/query",
	   "params": [{"name": "id", "in": "body", "required": true, "positional": true},
	              {"name": "kind", "in": "body", "values": {"movie": "MOVIE", "show": "SHOW"}},
	              {"name": "withFiles", "in": "body", "type": "bool"}],
	   "body": {"query": "query Title($id: ID!, $kind: Kind, $withFiles: Boolean) { title(id: $id, kind: $kind) { title year files @include(if: $withFiles) { path } } }",
	            "variables": {"id": "{id}", "kind": "{kind}", "withFiles": "{withFiles}"}, "result": "title"},
	   "output": {"lines": [{"text": "{title} ({year})"}]}}`)))
	var bodies []string
	refuse := false
	f.on("POST /api/manage/query", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		bodies = append(bodies, string(body))
		if refuse {
			fmt.Fprint(w, `{"data": null, "errors": [{"message": "only an admin reads a title", "extensions": {"code": "FORBIDDEN"}}]}`)
			return
		}
		fmt.Fprint(w, `{"data": {"title": {"title": "An Invented Title", "year": 2019}}}`)
	})
	code, out, errs := f.zae(t, "catalog", "title", "t-7", "--kind", "movie")
	if code != exitcode.OK || out != "An Invented Title (2019)\n" {
		t.Errorf("what is shown is what is at result under data: %d %q %q", code, out, errs)
	}
	want := `{"query":"query Title($id: ID!, $kind: Kind, $withFiles: Boolean) { title(id: $id, kind: $kind) { title year files @include(if: $withFiles) { path } } }","variables":{"id":"t-7","kind":"MOVIE"}}`
	if len(bodies) != 1 || bodies[0] != want {
		t.Errorf("the operation as it is sent:\n got %v\nwant %s", bodies, want)
	}
	// --json prints the service's answer as it came.
	if _, out, _ := f.zae(t, "catalog", "title", "t-7", "--json"); out != `{"data":{"title":{"title":"An Invented Title","year":2019}}}`+"\n" {
		t.Errorf("--json prints the answer as it came: %q", out)
	}
	refuse = true
	code, out, errs = f.zae(t, "catalog", "title", "t-7")
	if code != exitcode.Failed || !strings.Contains(errs, "only an admin reads a title") || out != "" {
		t.Errorf("a GraphQL error is the service's refusal, with its sentence: %d %q %q", code, out, errs)
	}
}

// R.C23: what this zae does not run yet of version 2 — a list that is paged,
// an answer that is a file, a stream to follow, a state to wait for — it
// says so of, with exit 6, and runs none of it: a paged list as a plain call
// would be cut where its service cuts it, and a file poured onto the
// terminal. A command that only may be followed or waited for runs.
func TestRC23ACommandBeyondWhatIsBuiltIsNotRunAsAPlainCall(t *testing.T) {
	f := instanceOf(t, document(addon("sample",
		`{"name": "paged", "summary": "", "method": "GET", "path": "/api/x", "page": {"size": "limit"}}`,
		`{"name": "file", "summary": "", "method": "GET", "path": "/api/x", "output": {"file": true}}`,
		`{"name": "stream", "summary": "", "method": "GET", "path": "/api/x", "output": {"follow": {"stream": "/api/events"}}}`,
		`{"name": "waits", "summary": "", "method": "POST", "path": "/api/x", "wait": {"read": {"path": "/api/state"}}}`)))
	f.fallback = func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{"ok": true}`) }
	for _, args := range [][]string{{"paged"}, {"paged", "--limit", "5"}, {"file"}, {"file", "--output", "x"}, {"stream", "--follow"}, {"waits", "--wait"}} {
		code, out, errs := f.zae(t, "sample", args...)
		want := "zae: this instance declares sample " + args[0] + " in a newer capability schema; update zae"
		if code != exitcode.ContractMismatch || strings.TrimSpace(errs) != want || out != "" {
			t.Errorf("zae sample %v: want exit 6 and %q, got %d %q %q", args, want, code, out, errs)
		}
	}
	f.nothingSent(t)
	for _, command := range []string{"stream", "waits"} {
		if code, _, errs := f.zae(t, "sample", command); code != exitcode.OK {
			t.Errorf("zae sample %s, without following or waiting, runs: %d %q", command, code, errs)
		}
	}
}
