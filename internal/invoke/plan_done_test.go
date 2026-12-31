package invoke

import (
	"fmt"
	"strings"
	"testing"

	"github.com/zaentrum/zae/internal/exitcode"
	"github.com/zaentrum/zae/internal/instance"
)

// clearing is a clearing whose plan says whether there is a code, with
// confirm's members beside its plan as given.
func clearing(members string) string {
	return `{"name": "people clear-code", "summary": "clears a person's account code", "method": "DELETE",
	  "path": "/people/username:{username}/lock", "role": "admin",
	  "params": [{"name": "username", "in": "path", "required": true, "positional": true}],
	  "confirm": {"plan": {"path": "/people/username:{username}", "output": {"lines": [
	      {"text": "opens without a code", "when": {"path": "lock.set", "is": [true]}},
	      {"text": "code: not set", "when": {"path": "lock.set", "is": [false]}},
	      {"text": "code: unknown", "when": {"path": "lock", "set": false}}]}}` + members + `},
	  "output": {"lines": [{"text": "code cleared"}]}}`
}

const doneWithoutCode = `, "done": {"path": "lock.set", "is": [false]}, "bind": {"plan": "id", "query": "ifAccount"}`

// portal#135: where confirm.done holds for the plan's answer there is nothing
// to do: the plan is shown, nothing is asked or sent, with --yes too, and the
// command ends with 0. An answer that doesn't say asks as before.
func TestNothingIsAskedWhereThereIsNothingToDo(t *testing.T) {
	for _, c := range []struct {
		name, plan string
		done       bool
		shows      string
	}{
		{"nothing to clear", `{"id": "a-1", "lock": {"set": false}}`, true, "code: not set"},
		// Nothing is sent, so the answer needs no id to bind.
		{"nothing to clear, no id", `{"lock": {"set": false}}`, true, "code: not set"},
		{"a code", `{"id": "a-1", "lock": {"set": true}}`, false, "opens without a code"},
		{"unknown", `{"id": "a-1", "lock": null}`, false, "code: unknown"},
	} {
		for _, args := range [][]string{nil, {"--yes"}, {"--json", "--yes"}} {
			t.Run(fmt.Sprintf("%s %v", c.name, args), func(t *testing.T) {
				t.Setenv(instance.TokenEnv, "the-bearer")
				f := instanceOf(t, document(platform("portal", "/api/portal", clearing(doneWithoutCode))))
				f.answers(personRoute, c.plan).answers(lockRoute, `{}`)
				person(t, "y\n")
				code, out, errs := f.zae(t, "portal", append([]string{"people", "clear-code", "mia"}, args...)...)
				if code != exitcode.OK {
					t.Fatalf("%d %q %q", code, out, errs)
				}
				all := out + errs
				if len(args) != 2 && strings.Count(all, c.shows) != 1 {
					t.Errorf("the state is said once:\n%s", all)
				}
				if !c.done {
					f.only(t, personRoute, lockRoute)
					return
				}
				f.only(t, personRoute)
				for _, not := range []string{"go on?", "code cleared", "nothing changed"} {
					if strings.Contains(all, not) {
						t.Errorf("says %q:\n%s", not, all)
					}
				}
			})
		}
	}
}

// portal#135: a plan that can't be read says nothing, and a done that can't be
// held to is not run.
func TestADoneIsNeverTakenFromNothing(t *testing.T) {
	for name, c := range map[string]struct{ command, plan, says string }{
		"a plan that is no object": {clearing(`, "done": {"path": "lock.set", "is": [false]}`), `[]`, "can't be read"},
		"no condition":             {clearing(`, "done": {"path": "lock.set"}`), `{}`, "confirm.done without"},
		"is null":                  {clearing(`, "done": {"path": "lock.set", "is": null}`), `{}`, "confirm.done without"},
		"is nothing":               {clearing(`, "done": {"path": "lock.set", "is": []}`), `{}`, "confirm.done without"},
		"null among the values":    {clearing(`, "done": {"path": "lock.set", "is": [false, null]}`), `{}`, "confirm.done without"},
		"not":                      {clearing(`, "done": {"path": "lock.set", "not": [true]}`), `{}`, "confirm.done without"},
		"set":                      {clearing(`, "done": {"path": "lock.set", "set": false}`), `{}`, "confirm.done without"},
		"set beside is":            {clearing(`, "done": {"path": "lock.set", "is": [false], "set": false}`), `{}`, "confirm.done without"},
		"no plan":                  {strings.Replace(clearing(""), `"confirm": {`, `"confirm": {"done": {"path": "lock.set", "is": [false]}}, "was": {`, 1), `{}`, "confirm.done and no plan"},
		"beside a wait": {strings.Replace(clearing(`, "done": {"path": "lock.set", "is": [false]}`), `"output": {"lines": [{"text": "code cleared"}]}`,
			`"wait": {"read": {"path": "/state"}, "until": {"path": "left", "is": [0]}}`, 1), `{"lock": {"set": false}}`, "confirm.done and a wait"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv(instance.TokenEnv, "the-bearer")
			f := instanceOf(t, document(platform("portal", "/api/portal", c.command)))
			f.answers(personRoute, c.plan).answers(lockRoute, `{}`)
			code, _, errs := f.zae(t, "portal", "people", "clear-code", "mia", "--yes")
			if code != exitcode.Failed || !strings.Contains(errs, c.says) {
				t.Errorf("%d %q", code, errs)
			}
			for _, call := range f.got() {
				if strings.HasPrefix(call.String(), "DELETE") {
					t.Errorf("sent %s", call)
				}
			}
		})
	}
}

// portal#135: an answer with no value where done looks never says there is
// nothing to do, whatever word the values hold.
func TestAMissingValueIsNeverDone(t *testing.T) {
	t.Setenv(instance.TokenEnv, "the-bearer")
	f := instanceOf(t, document(platform("portal", "/api/portal", clearing(`, "done": {"path": "lock.set", "is": ["null"]}`))))
	f.answers(personRoute, `{"lock": null}`).answers(lockRoute, `{}`)
	if code, _, errs := f.zae(t, "portal", "people", "clear-code", "mia", "--yes"); code != exitcode.OK {
		t.Fatalf("%d %q", code, errs)
	}
	f.only(t, personRoute, lockRoute)
}
