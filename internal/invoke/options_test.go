package invoke

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/zaentrum/zae/internal/capability"
	"github.com/zaentrum/zae/internal/exitcode"
	"github.com/zaentrum/zae/internal/instance"
)

// settings changes what it is given: a PATCH whose body holds inputs alone,
// and beside them what the plan answered.
const settings = `{"name": "set", "summary": "changes what it is given", "method": "PATCH", "path": "/settings", "role": "admin",
  "params": [
    {"name": "fullPercent", "in": "body", "type": "int"},
    {"name": "keep", "in": "body", "type": "int"},
    {"name": "password", "in": "body", "type": "string", "secret": true}
  ],
  "body": {"volumeFullPercent": "{fullPercent}", "retention": "{keep}", "password": "{password}", "ifRole": "{plan.role}"},
  "confirm": {"plan": {"path": "/settings"}}}`

// runs holds one command to what it does with these words: refused with the
// usage line and nothing sent, or run, whatever it was answered.
func runs(t *testing.T, command string, refused bool, args ...string) string {
	t.Helper()
	t.Setenv(instance.TokenEnv, "the-bearer")
	f := instanceOf(t, document(addon("sample", command)))
	f.fallback = func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"role": "admin"}`)
	}
	code, _, errs := f.zae(t, "sample", args...)
	said := strings.Contains(errs, "was given nothing to change")
	switch {
	case refused:
		if code != exitcode.Usage || !said {
			t.Errorf("exit %d, %q; want 2 and that nothing was given to change", code, errs)
		}
		f.nothingSent(t)
	case code != exitcode.OK || said || len(f.got()) == 0:
		t.Errorf("exit %d, %q, sent %v; the command runs", code, errs, f.got())
	}
	return errs
}

// A PATCH given none of its options changes nothing: it is said, with the
// options, before anything is asked or sent.
func TestAChangeGivenNoOptionIsRefused(t *testing.T) {
	errs := runs(t, settings, true, "set", "--yes")
	want := "usage: sample set was given nothing to change: give one of --full-percent, --keep, --password"
	if !strings.Contains(errs, want) {
		t.Errorf("%q; want %q", errs, want)
	}
}

// Without --yes and without a terminal it is the same line, not the one that
// asks for --yes; and a person at a terminal is not asked.
func TestAChangeGivenNoOptionIsRefusedBeforeItAsks(t *testing.T) {
	t.Run("no terminal", func(t *testing.T) {
		piped(t, "")
		runs(t, settings, true, "set")
	})
	t.Run("terminal", func(t *testing.T) {
		person(t, "y\n")
		runs(t, settings, true, "set")
	})
}

// Any one option is something to change, a secret by each of its ways too.
func TestAChangeGivenAnOptionRuns(t *testing.T) {
	t.Run("a flag", func(t *testing.T) { runs(t, settings, false, "set", "--keep", "3", "--yes") })
	t.Run("a secret from stdin", func(t *testing.T) {
		piped(t, "hunter22\n")
		runs(t, settings, false, "set", "--password-stdin", "--yes")
	})
	t.Run("a secret from a file", func(t *testing.T) {
		runs(t, settings, false, "set", "--password-file", writeFile(t, "hunter22"), "--yes")
	})
	t.Run("a secret asked for", func(t *testing.T) {
		person(t, "")
		secretTyped(t, "hunter22")
		runs(t, settings, false, "set", "--password", "--yes")
	})
}

// What a descriptor says nothing about runs as it did: every other method,
// and a PATCH whose call holds something without an option.
func TestACommandThatSaysNothingRunsWithoutOptions(t *testing.T) {
	const optional = `"params": [{"name": "title", "in": "body", "type": "string"}]`
	for name, command := range map[string]string{
		"a POST":               `"method": "POST", "path": "/a", ` + optional + `, "body": {"title": "{title}"}`,
		"a PUT":                `"method": "PUT", "path": "/a", ` + optional + `, "body": {"title": "{title}"}`,
		"a DELETE":             `"method": "DELETE", "path": "/a", "params": [{"name": "files", "in": "query", "type": "bool"}]`,
		"no options at all":    `"method": "PATCH", "path": "/a", "body": {"enabled": true}`,
		"nothing declared":     `"method": "PATCH", "path": "/a"`,
		"bare, none declared":  `"method": "POST", "path": "/a", "needsOption": true`,
		"a fixed member":       `"method": "PATCH", "path": "/a", ` + optional + `, "body": {"title": "{title}", "locked": true}`,
		"a fixed nested one":   `"method": "PATCH", "path": "/a", ` + optional + `, "body": {"input": {"title": "{title}", "locked": true}}`,
		"a fixed list":         `"method": "PATCH", "path": "/a", ` + optional + `, "body": {"title": "{title}", "tags": []}`,
		"a text no input has":  `"method": "PATCH", "path": "/a", ` + optional + `, "body": {"title": "{title}", "as": "{other}"}`,
		"a query of its path":  `"method": "PATCH", "path": "/a?touch=1", ` + optional + `, "body": {"title": "{title}"}`,
		"a default":            `"method": "PATCH", "path": "/a", "params": [{"name": "title", "in": "body", "type": "string", "default": "x"}], "body": {"title": "{title}"}`,
		"a required input":     `"method": "PATCH", "path": "/a", "params": [{"name": "title", "in": "body", "type": "string", "required": true, "default": "x"}, {"name": "note", "in": "body", "type": "string"}], "body": {"title": "{title}", "note": "{note}"}`,
		"a version 2 read":     `"method": "GET", "path": "/a", "params": [{"name": "title", "in": "query", "type": "string"}]`,
		"declared to run bare": `"method": "PATCH", "path": "/a", "needsOption": false, ` + optional + `, "body": {"title": "{title}"}`,
	} {
		t.Run(name, func(t *testing.T) {
			runs(t, `{"name": "do", "role": "admin", `+command+`}`, false, "do")
		})
	}
}

// Where the body is not declared, or the change goes in the query, a PATCH
// without options changes nothing all the same.
func TestAChangeWithoutADeclaredBodyIsRefusedToo(t *testing.T) {
	for name, params := range map[string]string{
		"members": `[{"name": "title", "in": "body", "type": "string"}]`,
		"query":   `[{"name": "title", "in": "query", "type": "string"}]`,
	} {
		t.Run(name, func(t *testing.T) {
			runs(t, `{"name": "do", "method": "PATCH", "path": "/a", "role": "admin", "params": `+params+`}`, true, "do")
		})
	}
}

// needsOption declares it for a command whose call does not show it: here one
// whose body holds a fixed member, and a value the descriptor fills in.
func TestACommandDeclaredToNeedAnOptionIsRefusedWithout(t *testing.T) {
	const edit = `{"name": "edit", "method": "POST", "path": "/query", "role": "admin", "needsOption": true,
	  "params": [
	    {"name": "id", "in": "body", "required": true, "positional": true},
	    {"name": "title", "in": "body", "type": "string"},
	    {"name": "lang", "in": "body", "type": "string", "default": "en"},
	    {"name": "note", "in": "body", "type": "string", "positional": true}
	  ],
	  "body": {"id": "{id}", "title": "{title}", "lang": "{lang}", "note": "{note}", "locked": true}}`
	errs := runs(t, edit, true, "edit", "7")
	if want := "give one of --title, --lang, <note>"; !strings.Contains(errs, want) {
		t.Errorf("%q; want %q", errs, want)
	}
	runs(t, edit, false, "edit", "7", "--title", "x")
	runs(t, edit, false, "edit", "7", "a note")
}

// The words a list argument takes are no options, however many they are.
func TestAListArgumentIsNoOption(t *testing.T) {
	const tag = `{"name": "tag", "method": "POST", "path": "/a", "role": "admin", "needsOption": true,
	  "params": [{"name": "ids", "in": "body", "type": "list", "required": true, "positional": true}, {"name": "label", "in": "body"}],
	  "body": {"ids": "{ids}", "label": "{label}"}}`
	runs(t, tag, true, "tag", "1", "2", "3")
}

// A line that lacks something, or holds too much, is answered for that.
func TestALineThatIsWrongIsAnsweredForThatFirst(t *testing.T) {
	const set = `{"name": "set", "method": "PATCH", "path": "/a/{key}", "role": "admin",
	  "params": [{"name": "key", "in": "path", "required": true, "positional": true}, {"name": "title", "in": "body"}],
	  "body": {"title": "{title}"}}`
	const required = `{"name": "set", "method": "POST", "path": "/a", "role": "admin", "needsOption": true,
	  "params": [{"name": "kind", "in": "body", "required": true}, {"name": "title", "in": "body"}],
	  "body": {"kind": "{kind}", "title": "{title}"}}`
	for name, c := range map[string]struct {
		command, want string
		args          []string
	}{
		"no argument":      {set, "set needs <key>", []string{"set"}},
		"no required flag": {required, "set needs --kind", []string{"set"}},
		"too many":         {set, "and 1 more were given", []string{"set", "a", "b"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv(instance.TokenEnv, "the-bearer")
			f := instanceOf(t, document(addon("sample", c.command)))
			code, _, errs := f.zae(t, "sample", c.args...)
			if code != exitcode.Usage || !strings.Contains(errs, c.want) {
				t.Errorf("exit %d, %q; want 2 and %q", code, errs, c.want)
			}
			f.nothingSent(t)
		})
	}
}

// --help is help, whatever was given.
func TestHelpOfAChangeWithoutOptions(t *testing.T) {
	f := instanceOf(t, document(addon("sample", settings)))
	if code, out, errs := f.zae(t, "sample", "set", "--help"); code != exitcode.OK || !strings.Contains(out, "--full-percent") {
		t.Errorf("exit %d, %q, %q", code, out, errs)
	}
}

// needsOption is read off the descriptor, and left unsaid where it says
// nothing.
func TestNeedsOptionIsReadOffTheDescriptor(t *testing.T) {
	var c capability.Command
	if err := c.UnmarshalJSON([]byte(`{"name": "a"}`)); err != nil || c.NeedsOption != nil {
		t.Errorf("unsaid: %v, %v", c.NeedsOption, err)
	}
	if err := c.UnmarshalJSON([]byte(`{"name": "a", "needsOption": false}`)); err != nil || c.NeedsOption == nil || *c.NeedsOption {
		t.Errorf("false: %v, %v", c.NeedsOption, err)
	}
}
