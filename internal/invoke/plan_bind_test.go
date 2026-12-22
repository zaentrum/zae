package invoke

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/zaentrum/zae/internal/exitcode"
	"github.com/zaentrum/zae/internal/instance"
)

// clearCode is a command by username, with confirm's members beside its plan
// as given.
func clearCode(members string) string {
	return `{"name": "people clear-code", "summary": "clears a person's account code", "method": "DELETE",
	  "path": "/people/username:{username}/lock", "role": "admin",
	  "params": [{"name": "username", "in": "path", "required": true, "positional": true}, {"name": "note", "in": "query"}],
	  "confirm": {"plan": {"path": "/people/username:{username}", "output": {"lines": [{"text": "{displayName}'s code"}]}}` + members + `},
	  "output": {"lines": [{"text": "Code cleared"}]}}`
}

const (
	bindsAccount = `, "bind": {"plan": "id", "query": "ifAccount"}`
	personRoute  = "GET /api/portal/people/username:mia"
	lockRoute    = "DELETE /api/portal/people/username:mia/lock"
)

// accounts is a portal whose username mia stands for the account id: another
// one after the plan was read, where moved says so.
func accounts(t *testing.T, command, id, moved string) (f *fake, cleared *string) {
	t.Helper()
	t.Setenv(instance.TokenEnv, "the-bearer")
	f = instanceOf(t, document(platform("portal", "/api/portal", command)))
	cleared = new(string)
	f.on(personRoute, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"id": %q, "displayName": "Mia"}`, id)
		if moved != "" {
			id = moved
		}
	})
	f.on(lockRoute, func(w http.ResponseWriter, r *http.Request) {
		if asked := r.URL.Query(); asked.Has("ifAccount") && asked.Get("ifAccount") != id {
			w.WriteHeader(http.StatusConflict)
			fmt.Fprint(w, `{"error": "account_changed", "message": "The username stands for another account now. Nothing was changed."}`)
			return
		}
		*cleared = id
		fmt.Fprint(w, `{}`)
	})
	return f, cleared
}

// zae#37: the account the question named is the one that is changed. The id
// the plan answered goes with the change, and where the username stands for
// another account by then the service refuses it, asked or with --yes. A
// command that doesn't declare it works as before.
func TestAChangeIsBoundToWhatItsPlanWasAbout(t *testing.T) {
	for _, yes := range []bool{false, true} {
		run := func(t *testing.T, f *fake) (int, string, string) {
			person(t, "y\n")
			args := []string{"people", "clear-code", "mia", "--note", "a b"}
			if yes {
				args = append(args, "--yes")
			}
			return f.zae(t, "portal", args...)
		}
		t.Run(fmt.Sprintf("yes %v", yes), func(t *testing.T) {
			f, cleared := accounts(t, clearCode(bindsAccount), "a-1", "")
			code, _, errs := run(t, f)
			calls := f.only(t, personRoute, lockRoute)
			if code != exitcode.OK || *cleared != "a-1" || calls[1].query != "ifAccount=a-1&note=a+b" || strings.Contains(calls[0].query, "ifAccount") {
				t.Errorf("the id goes with the change alone: %d %q, %v, %q", code, errs, *cleared, calls[1].query)
			}

			f, cleared = accounts(t, clearCode(bindsAccount), "a-1", "b-2")
			code, _, errs = run(t, f)
			if code != exitcode.Failed || *cleared != "" || !strings.Contains(errs, "HTTP 409: The username stands for another account now.") {
				t.Errorf("another account by then is refused: %d %q, cleared %q", code, errs, *cleared)
			}

			f, cleared = accounts(t, clearCode(""), "a-1", "")
			code, _, errs = run(t, f)
			calls = f.only(t, personRoute, lockRoute)
			if code != exitcode.OK || *cleared != "a-1" || calls[1].query != "note=a+b" {
				t.Errorf("not declared, the call is as before: %d %q %q", code, errs, calls[1].query)
			}
		})
	}
}

// zae#37: an id is of one form, and sent as one parameter's value. Whatever
// else the plan's answer holds there ends the command, with --yes too, and
// what it held isn't printed.
func TestAnIDThatIsNoneEndsTheCommand(t *testing.T) {
	run := func(t *testing.T, answer string, args ...string) (*fake, int, string, string) {
		t.Setenv(instance.TokenEnv, "the-bearer")
		f := instanceOf(t, document(platform("portal", "/api/portal", clearCode(bindsAccount))))
		f.answers(personRoute, answer).answers(lockRoute, `{}`)
		person(t, "y\n")
		code, out, errs := f.zae(t, "portal", append([]string{"people", "clear-code", "mia"}, args...)...)
		return f, code, out, errs
	}
	for _, id := range []string{`null`, `1.5`, `1e5`, `1E400`, `-1`, `""`, `" "`, `true`, `["a-1"]`, `{"a": 1}`, `"a b"`, `"a&note=x"`, `"a#b"`, `"a/b"`, `"../x"`, `"a%2fb"`, `"a?b"`,
		`"a\r\nX-Other: 1"`, `"a\u001b[2J"`, `"a\n"`, `"\u202ea"`, `"é"`, `"` + strings.Repeat("a", 201) + `"`} {
		for _, args := range [][]string{nil, {"--yes"}} {
			f, code, out, errs := run(t, `{"displayName": "Mia", "id": `+id+`}`, args...)
			if code != exitcode.Failed || !strings.Contains(errs, "the plan's answer holds no id at id; nothing was sent") || strings.Contains(out, "go on?") || strings.ContainsAny(errs, "\x1b\r") {
				t.Errorf("%s %v: want exit 1 and nothing asked, got %d %q %q", id, args, code, out, errs)
			}
			f.only(t, personRoute)
		}
	}
	for _, answer := range []string{`{"displayName": "Mia"}`, ``, `not JSON`, `[]`, `null`} {
		f, code, out, errs := run(t, answer, "--yes")
		if code != exitcode.Failed || !strings.Contains(errs, "nothing was sent") {
			t.Errorf("%q: want exit 1, got %d %q %q", answer, code, out, errs)
		}
		f.only(t, personRoute)
	}
	for id, want := range map[string]string{
		`42`:                                     "42",
		`"0d3c5b1e-8a5f-4f0e-9d53-3b1f1a2c4d5e"`: "0d3c5b1e-8a5f-4f0e-9d53-3b1f1a2c4d5e",
		`"f:store:mia+x=y@example.org"`:          "f:store:mia+x=y@example.org",
	} {
		f, code, _, errs := run(t, `{"id": `+id+`}`, "--yes")
		calls := f.only(t, personRoute, lockRoute)
		got, err := url.ParseQuery(calls[1].query)
		if code != exitcode.OK || err != nil || len(got) != 1 || got.Get("ifAccount") != want {
			t.Errorf("%s: %d %q %q", id, code, errs, calls[1].query)
		}
	}
}

// zae#37: a bind that couldn't hold the call to its plan stops the command.
func TestABindThatDoesNotHoldIsNotRun(t *testing.T) {
	command := func(path, confirm string) string {
		return `{"name": "clear", "method": "DELETE", "path": "` + path + `", "confirm": ` + confirm + `,
		  "params": [{"name": "name", "in": "path", "required": true, "positional": true}, {"name": "ifNote", "in": "query"}]}`
	}
	const plan = `{"plan": {"path": "/x/{name}"}, "bind": `
	for name, c := range map[string]struct{ command, why string }{
		"no plan":                      {command("/x/{name}", `{"bind": {"plan": "id", "query": "ifAccount"}}`), "confirm.bind and no plan"},
		"no path in the answer":        {command("/x/{name}", plan+`{"query": "ifAccount"}}`), "confirm.bind without a path"},
		"no parameter":                 {command("/x/{name}", plan+`{"plan": "id"}}`), "confirm.bind without a query parameter"},
		"a parameter of another form":  {command("/x/{name}", plan+`{"plan": "id", "query": "a&b"}}`), "confirm.bind without a query parameter"},
		"an input's":                   {command("/x/{name}", plan+`{"plan": "id", "query": "IfNote"}}`), "which something else of it may carry"},
		"the path's query's":           {command("/x/{name}?a=1&if%41ccount=x", plan+`{"plan": "id", "query": "ifAccount"}}`), "which something else of it may carry"},
		"one the path's query's named": {command("/x?{name}=x", plan+`{"plan": "id", "query": "ifAccount"}}`), "which something else of it may carry"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv(instance.TokenEnv, "the-bearer")
			f := instanceOf(t, document(platform("portal", "/api/portal", c.command)))
			code, _, errs := f.zae(t, "portal", "clear", "mia", "--yes")
			if code != exitcode.Failed || !strings.Contains(errs, c.why) || !strings.Contains(errs, "nothing was sent") {
				t.Errorf("want exit 1 and %q, got %d %q", c.why, code, errs)
			}
			f.nothingSent(t)
		})
	}
}
