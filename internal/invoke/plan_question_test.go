package invoke

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/zaentrum/zae/internal/exitcode"
	"github.com/zaentrum/zae/internal/instance"
)

// removeCommand is a removal whose question goes by what its plan answered,
// with confirm's members of the question as given.
func removeCommand(members string) string {
	return `{"name": "remove", "summary": "removes a thing", "method": "DELETE", "path": "/api/things/{id}", "role": "admin",
	  "params": [{"name": "id", "in": "path", "required": true, "positional": true},
	             {"name": "files", "in": "query", "type": "bool", "default": false},
	             {"name": "note", "in": "query"},
	             {"name": "apiKey", "in": "body", "secret": true}],
	  "confirm": {"plan": {"path": "/api/things/{id}/removal", "output": {"sections": [
	      {"lines": [{"text": "removes {title}"}, {"text": "line with files", "when": {"with": "files"}}]},
	      {"when": {"with": "files"}, "title": "goes with files", "fields": [{"label": "media files", "path": "files"}]},
	      {"when": {"path": "onlyCopies", "set": true, "with": "files"}, "title": "only copies", "items": "onlyCopies"},
	      {"fields": [{"label": "refused", "path": "refused", "when": {"path": "refused", "set": true}},
	                  {"label": "field with files", "path": "files", "when": {"with": "files"}}]}]}}` + members + `},
	  "output": {"refusal": "full", "lines": [{"text": "removed"}]}}`
}

const (
	planRoute   = "GET /api/portal/apps/sample/api/things/7/removal"
	removeRoute = "DELETE /api/portal/apps/sample/api/things/7"
	typedOnly   = `, "type": {"plan": "title"}, "typeWhen": "files", "typeIf": {"path": "onlyCopies", "set": true}`
	stops       = `, "stop": {"path": "refused", "set": true, "with": "files"}`
)

// planned is an instance whose removal's plan answers plan.
func planned(t *testing.T, command, plan string) *fake {
	t.Helper()
	t.Setenv(instance.TokenEnv, "the-bearer")
	f := instanceOf(t, document(addon("sample", command)))
	return f.answers(planRoute, plan).answers(removeRoute, `{}`)
}

// zae#36: a part of the plan, a section, a sentence or a field, is shown only
// where the input its when names is given, beside what the when asks of the
// answer.
func TestAPartOfAPlanIsShownOnlyWithItsInput(t *testing.T) {
	for _, c := range []struct {
		name, plan string
		args       []string
		want, not  []string
	}{
		{"without", `{"title": "One", "files": 3, "onlyCopies": ["One"]}`, nil,
			[]string{"removes One"}, []string{"line with files", "goes with files", "only copies", "field with files"}},
		{"given as false", `{"title": "One", "files": 3, "onlyCopies": ["One"]}`, []string{"--files=false"},
			[]string{"removes One"}, []string{"line with files", "goes with files", "only copies", "field with files"}},
		{"given", `{"title": "One", "files": 3, "onlyCopies": ["One"]}`, []string{"--files"},
			[]string{"removes One", "line with files", "goes with files", "only copies", "field with files"}, nil},
		{"given, and the answer doesn't hold it", `{"title": "One", "files": 3, "onlyCopies": []}`, []string{"--files"},
			[]string{"goes with files"}, []string{"only copies"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := planned(t, removeCommand(""), c.plan)
			code, out, errs := f.zae(t, "sample", append([]string{"remove", "7", "--yes"}, c.args...)...)
			if code != exitcode.OK {
				t.Fatalf("%d %q", code, errs)
			}
			for _, want := range c.want {
				if !strings.Contains(out, want) {
					t.Errorf("the plan shows %q:\n%s", want, out)
				}
			}
			for _, not := range c.not {
				if strings.Contains(out, not) {
					t.Errorf("the plan leaves out %q:\n%s", not, out)
				}
			}
		})
	}
}

// zae#36: with typeIf the value is typed only where the plan's answer names
// what can't be got back. An answer that doesn't say is no answer that says
// no: the value is typed then too.
func TestTheQuestionIsStrongerWhereThePlanSaysSo(t *testing.T) {
	const asksForValue, asksYes = "type One to go on:", "go on? [y/N]"
	for _, c := range []struct {
		name, plan string
		args       []string
		want       string
	}{
		{"an only copy goes", `{"title": "One", "onlyCopies": ["One"]}`, []string{"--files"}, asksForValue},
		{"none goes", `{"title": "One", "onlyCopies": []}`, []string{"--files"}, asksYes},
		{"the flag is not given", `{"title": "One", "onlyCopies": ["One"]}`, nil, asksYes},
		{"the answer lacks it", `{"title": "One"}`, []string{"--files"}, asksForValue},
		{"the answer holds null for it", `{"title": "One", "onlyCopies": null}`, []string{"--files"}, asksForValue},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := planned(t, removeCommand(typedOnly), c.plan)
			person(t, "y\n")
			code, out, _ := f.zae(t, "sample", append([]string{"remove", "7"}, c.args...)...)
			if !strings.Contains(out, c.want) {
				t.Fatalf("want %q:\n%s", c.want, out)
			}
			if c.want == asksYes {
				if code != exitcode.OK {
					t.Errorf("y goes on: %d", code)
				}
				f.only(t, planRoute, removeRoute)
				return
			}
			// y is no answer to the stronger question.
			if code != exitcode.Failed {
				t.Errorf("y doesn't go on: %d", code)
			}
			f.only(t, planRoute)
		})
	}
}

// zae#36: a typeIf with an input asks for the value only while that input is
// given, an answer that doesn't say included: without it nothing of what the
// value is typed for goes.
func TestATypeIfWithAnInputGoesByTheInputFirst(t *testing.T) {
	command := removeCommand(`, "type": {"plan": "title"}, "typeIf": {"path": "onlyCopies", "set": true, "with": "files"}`)
	for args, want := range map[string]string{"--files": "type One to go on:", "--files=false": "go on? [y/N]"} {
		f := planned(t, command, `{"title": "One"}`)
		person(t, "\n")
		if _, out, errs := f.zae(t, "sample", "remove", "7", args); !strings.Contains(out, want) {
			t.Errorf("%s: want %q: %q %q", args, want, out, errs)
		}
		f.only(t, planRoute)
	}
}

// zae#36: a plan can end the command. It is shown, nothing is asked and
// nothing sent, with --yes and with --json too; and its other answers ask as
// ever.
func TestAPlanCanEndTheCommand(t *testing.T) {
	const refused = `{"title": "One", "refused": "a folder \u001b[2Jis missing"}`
	for _, c := range []struct {
		name, plan string
		args       []string
		ends       bool
	}{
		{"asked", refused, []string{"--files"}, true},
		{"with --yes", refused, []string{"--files", "--yes"}, true},
		{"with --json", refused, []string{"--files", "--yes", "--json"}, true},
		{"for the flag alone", refused, nil, false},
		{"null", `{"title": "One", "refused": null}`, []string{"--files"}, false},
		{"not there", `{"title": "One"}`, []string{"--files"}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := planned(t, removeCommand(stops), c.plan)
			person(t, "y\n")
			code, out, errs := f.zae(t, "sample", append([]string{"remove", "7"}, c.args...)...)
			if !c.ends {
				if code != exitcode.OK || !strings.Contains(out, "go on? [y/N]") {
					t.Errorf("the question is asked: %d %q %q", code, out, errs)
				}
				f.only(t, planRoute, removeRoute)
				return
			}
			if code != exitcode.Failed || !strings.Contains(errs, "sample remove: its plan ends it, by refused; nothing was sent") {
				t.Errorf("want exit 1 and why: %d %q", code, errs)
			}
			if shown := out + errs; !strings.Contains(shown, "is missing") || strings.Contains(shown, "go on?") || strings.Contains(shown, "\x1b") {
				t.Errorf("the plan is shown, without a control character, and nothing asked: %q", shown)
			}
			f.only(t, planRoute)
		})
	}
}

// zae#36: a plan that can't be read never leads to a weaker question or to
// none. Where the question goes by the plan's answer, the command ends, with
// --yes too; where it doesn't, the plan is shown as it came, as before.
func TestAPlanThatCantBeReadEndsAQuestionThatGoesByIt(t *testing.T) {
	for name, members := range map[string]string{"typeIf": typedOnly, "stop": stops} {
		for _, answer := range []string{"", "not JSON", `["a list"]`, `null`, `"a text"`} {
			for _, yes := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s, %q, yes %v", name, answer, yes), func(t *testing.T) {
					f := planned(t, removeCommand(members), answer)
					person(t, "y\n")
					args := []string{"remove", "7"}
					if yes {
						args = append(args, "--yes")
					}
					code, out, errs := f.zae(t, "sample", args...)
					if code != exitcode.Failed || !strings.Contains(errs, "goes by what its plan answers, and that can't be read; nothing was sent") {
						t.Errorf("want exit 1 and why: %d %q", code, errs)
					}
					if strings.Contains(out, "to go on") || strings.Contains(out, "go on?") {
						t.Errorf("nothing is asked: %q", out)
					}
					f.only(t, planRoute)
				})
			}
		}
	}
	f := planned(t, removeCommand(""), "not JSON")
	person(t, "y\n")
	if code, out, _ := f.zae(t, "sample", "remove", "7"); code != exitcode.OK || !strings.Contains(out, "not JSON") {
		t.Errorf("a command that declares neither works as before: %d %q", code, out)
	}
}

// zae#36: a refusal is printed in full where the output declares it: on one
// line, without a secret or a control character. One that isn't the service's
// own sentence is cut as before, and so is every one where nothing declares
// it; and none is longer than zae's bound without saying so.
func TestARefusalIsPrintedInFullWhereDeclared(t *testing.T) {
	long := strings.Repeat("a thing that is left; ", 40)
	refusing := func(t *testing.T, command string, status int, body string) string {
		t.Helper()
		f := planned(t, command, `{"title": "One"}`)
		f.on(removeRoute, func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(status)
			fmt.Fprint(w, body)
		})
		person(t, "")
		secretTyped(t, "the-key")
		code, out, errs := f.zae(t, "sample", "remove", "7", "--yes", "--api-key")
		if code != exitcode.Failed {
			t.Errorf("a refusal ends with 1: %d", code)
		}
		noSecret(t, "the-key", out, errs)
		return errs
	}
	full := removeCommand("")
	sentence := `{"error": "removal_unfinished", "message": "` + long + `\u001b[2J\nthe-key, and the end"}`

	for _, status := range []int{http.StatusConflict, http.StatusNotFound, http.StatusInternalServerError} {
		errs := refusing(t, full, status, sentence)
		if !strings.Contains(errs, long) || !strings.Contains(errs, "set, and the end") || strings.Contains(errs, "\x1b") || strings.Count(errs, "\n") != 2 { // the secret's question, then the refusal
			t.Errorf("%d: the refusal is one line, in full: %q", status, errs)
		}
	}
	if errs := refusing(t, strings.Replace(full, `"refusal": "full", `, "", 1), http.StatusConflict, sentence); strings.Contains(errs, "the end") || !strings.Contains(errs, "…") {
		t.Errorf("not declared, it is cut as before: %q", errs)
	}
	if errs := refusing(t, full, http.StatusBadGateway, "<html>"+long+"the end"); strings.Contains(errs, "the end") {
		t.Errorf("a page is no sentence of the service's: %q", errs)
	}
	// The sign-in's bearer is no more printed than a secret input is, in full
	// or cut.
	for _, command := range []string{full, strings.Replace(full, `"refusal": "full", `, "", 1)} {
		if errs := refusing(t, command, http.StatusConflict, `{"message": "asked with Bearer the-bearer, refused"}`); !strings.Contains(errs, "asked with Bearer set, refused") {
			t.Errorf("the bearer is taken out of a refusal: %q", errs)
		}
	}
	if errs := refusing(t, full, http.StatusConflict, `{"message": "\u001b\u0007\u202e"}`); !strings.Contains(errs, "HTTP 409: (empty body)") {
		t.Errorf("a sentence of nothing but control characters says nothing: %q", errs)
	}
	errs := refusing(t, full, http.StatusConflict, `{"message": "`+strings.Repeat("x", maxRefusal+5)+`"}`)
	if !strings.Contains(errs, fmt.Sprintf("… (cut: the refusal is %d characters long)", maxRefusal+5)) || len(errs) > maxRefusal+200 {
		t.Errorf("one past the bound says so: %d bytes, %q", len(errs), errs[len(errs)-80:])
	}
}

// zae#36: a GraphQL error is a refusal, and printed in full the same way.
func TestAGraphQLErrorIsPrintedInFullWhereDeclared(t *testing.T) {
	long := strings.Repeat("an episode that is left; ", 40) + "the end"
	t.Setenv(instance.TokenEnv, "the-bearer")
	f := instanceOf(t, document(platform("catalog", "/api/manage", `{"name": "remove", "method": "POST", "path": "/query",
	  "body": {"query": "mutation { remove }", "result": "remove"}, "confirm": {}, "output": {"refusal": "full"}}`)))
	f.answers("POST /api/manage/query", `{"errors": [{"message": "`+long+`"}]}`)
	if code, _, errs := f.zae(t, "catalog", "remove", "--yes"); code != exitcode.Failed || !strings.Contains(errs, long) {
		t.Errorf("%d %q", code, errs)
	}
}

// zae#36: what is declared of a question and can't be held to stops the
// command. Left out, it would make the question a weaker one, or none.
func TestAQuestionThatCantBeHeldToIsNotAsked(t *testing.T) {
	plain := func(confirm, output string) string {
		return `{"name": "remove", "method": "DELETE", "path": "/api/things/{id}",
		  "params": [{"name": "id", "in": "path", "positional": true, "required": true}, {"name": "files", "in": "query", "type": "bool"}],
		  "confirm": ` + confirm + `, "output": ` + output + `},
		 {"name": "shows", "method": "GET", "path": "/api/x", "params": [{"name": "deep", "in": "query", "type": "bool"}],
		  "output": {"lines": [{"text": "x", "when": {"with": "deep"}}]}}`
	}
	for name, c := range map[string]struct{ command, why string }{
		"stop without a plan":        {plain(`{"stop": {"path": "refused", "set": true}}`, `{}`), "confirm.stop and no plan"},
		"stop without a path":        {plain(`{"plan": {"path": "/api/p"}, "stop": {"set": true}}`, `{}`), "confirm.stop without a path"},
		"stop without a condition":   {plain(`{"plan": {"path": "/api/p"}, "stop": {"path": "refused"}}`, `{}`), "confirm.stop without a path and one of"},
		"typeIf without a plan":      {plain(`{"type": {"input": "id"}, "typeIf": {"path": "x", "set": true}}`, `{}`), "confirm.typeIf and no plan"},
		"typeIf without a condition": {plain(`{"plan": {"path": "/api/p"}, "type": {"input": "id"}, "typeIf": {"path": "x"}}`, `{}`), "confirm.typeIf without a path and one of"},
		"typeIf without a type":      {plain(`{"plan": {"path": "/api/p"}, "typeIf": {"path": "x", "set": true}}`, `{}`), "confirm.typeIf and no type"},
		"typeWhen, no input":         {plain(`{"type": {"input": "id"}, "typeWhen": "file"}`, `{}`), "confirm.typeWhen file, which is no bool input"},
		"typeWhen, no bool":          {plain(`{"type": {"input": "id"}, "typeWhen": "id"}`, `{}`), "confirm.typeWhen id, which is no bool input"},
		"typeWhen, another case":     {plain(`{"type": {"input": "id"}, "typeWhen": "Files"}`, `{}`), "confirm.typeWhen Files, which is no bool input"},
		"with no input, in stop":     {plain(`{"plan": {"path": "/api/p"}, "stop": {"path": "x", "set": true, "with": "file"}}`, `{}`), "a when with file, which is no bool input"},
		"with no bool, in typeIf":    {plain(`{"plan": {"path": "/api/p"}, "type": {"input": "id"}, "typeIf": {"path": "x", "set": true, "with": "id"}}`, `{}`), "a when with id, which is no bool input"},
		"with no input, in the plan": {plain(`{"plan": {"path": "/api/p", "output": {"sections": [{"fields": [{"label": "a", "path": "a", "when": {"with": "file"}}]}]}}}`, `{}`), "a when with file"},
		"with no input, borrowed":    {plain(`{"plan": {"path": "/api/p", "as": "shows"}}`, `{}`), "a when with deep"},
		"with no input, in a line":   {plain(`{}`, `{"lines": [{"text": "x", "when": {"with": "file"}}]}`), "a when with file"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv(instance.TokenEnv, "the-bearer")
			f := instanceOf(t, document(addon("sample", c.command)))
			code, _, errs := f.zae(t, "sample", "remove", "7", "--yes")
			if code != exitcode.Failed || !strings.Contains(errs, "sample remove declares "+c.why) || !strings.Contains(errs, "nothing was sent") {
				t.Errorf("want exit 1 and %q, got %d %q", c.why, code, errs)
			}
			f.nothingSent(t)
		})
	}
	// One in a shape this zae doesn't know is of a newer schema.
	t.Setenv(instance.TokenEnv, "the-bearer")
	f := instanceOf(t, document(addon("sample", plain(`{"stop": "refused"}`, `{}`))))
	if code, _, errs := f.zae(t, "sample", "remove", "7", "--yes"); code != exitcode.ContractMismatch {
		t.Errorf("want exit 6: %d %q", code, errs)
	}
	f.nothingSent(t)
}
