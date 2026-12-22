package invoke

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/zaentrum/zae/internal/exitcode"
	"github.com/zaentrum/zae/internal/instance"
)

// A refusal that names a field is shown with the option that fills it, by the
// body the command declares.
func TestARefusalThatNamesAFieldNamesItsOption(t *testing.T) {
	const command = `{"name": "set", "method": "PATCH", "path": "/settings/{key}", "role": "admin",
	  "params": [
	    {"name": "key", "in": "path", "required": true, "positional": true},
	    {"name": "fullPercent", "in": "body", "type": "int"},
	    {"name": "keep", "in": "body", "type": "int"},
	    {"name": "password", "in": "body", "secret": true},
	    {"name": "label", "in": "body", "positional": true},
	    {"name": "dry", "in": "query"},
	    {"name": "first", "in": "body"},
	    {"name": "second", "in": "body"},
	    {"name": "order", "in": "body"}
	  ],
	  "body": {"volumeFullPercent": "{fullPercent}", "input": {"retention": "{keep}"}, "password": "{password}",
	           "label": "{label}", "a": {"twice": "{first}"}, "b": {"twice": "{second}"}, "ord": "{order}",
	           "fixed": true}}`
	const members = `{"name": "set", "method": "PATCH", "path": "/settings/{key}", "role": "admin",
	  "params": [{"name": "key", "in": "path", "required": true, "positional": true}, {"name": "baseUrl", "in": "body"}]}`
	for name, c := range map[string]struct{ command, field, option string }{
		"a member":                 {command, "volumeFullPercent", "--full-percent"},
		"a nested member":          {command, "retention", "--keep"},
		"a nested member's path":   {command, "input.retention", "--keep"},
		"a secret":                 {command, "password", "--password"},
		"an argument":              {command, "label", "<label>"},
		"the query":                {command, "dry", "--dry"},
		"no body declared":         {members, "baseUrl", "--base-url"},
		"a field nothing sends":    {command, "other", ""},
		"an input's name, not its": {command, "order", ""},
		"a fixed member":           {command, "fixed", ""},
		"two inputs":               {command, "twice", ""},
		"a path's input":           {command, "key", ""},
		"no field":                 {command, "", ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv(instance.TokenEnv, "the-bearer")
			f := instanceOf(t, document(addon("sample", c.command)))
			f.on("PATCH /api/portal/apps/sample/settings/a", func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				fmt.Fprintf(w, `{"error": "invalid", "values": {"field": %q}, "message": "A number from 50 to 99."}`, c.field)
			})
			line := []string{"set", "a", "--base-url", "x"}
			if c.command == command {
				line = []string{"set", "a", "--keep", "1"}
			}
			code, _, errs := f.zae(t, "sample", line...)
			want := "failed: sample set: HTTP 400: A number from 50 to 99.\n"
			if c.option != "" {
				want = "failed: sample set: HTTP 400: " + c.option + ": A number from 50 to 99.\n"
			}
			if code != exitcode.Failed || !strings.HasSuffix(errs, want) {
				t.Errorf("exit %d, %q; want 1 and %q", code, errs, want)
			}
		})
	}
}

// The option stands before a refusal printed in full and before one a 404
// carries; and what came back without a sentence of the service's is printed
// as it was.
func TestTheOptionOfAFieldInEveryRefusal(t *testing.T) {
	const command = `{"name": "set", "method": "PATCH", "path": "/settings", "role": "admin",
	  "params": [{"name": "keep", "in": "body", "type": "int"}],
	  "body": {"retention": "{keep}"}, "output": {"refusal": "full"}}`
	const said = `{"values": {"field": "retention"}, "message": "Not kept."}`
	long := strings.Repeat("x", 300)
	for name, c := range map[string]struct {
		status     int
		body, want string
	}{
		"in full": {http.StatusConflict, `{"values": {"field": "retention"}, "message": "` + long + `"}`,
			"HTTP 409: --keep: " + long + "\n"},
		"on a 404":    {http.StatusNotFound, said, "HTTP 404: --keep: Not kept.\n"},
		"no sentence": {http.StatusBadRequest, `{"values": {"field": "retention"}}`, `HTTP 400: {"values": {"field": "retention"}}` + "\n"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv(instance.TokenEnv, "the-bearer")
			f := instanceOf(t, document(addon("sample", command)))
			f.on("PATCH /api/portal/apps/sample/settings", func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(c.status)
				fmt.Fprint(w, c.body)
			})
			code, _, errs := f.zae(t, "sample", "set", "--keep", "1")
			if code != exitcode.Failed || !strings.HasSuffix(errs, c.want) {
				t.Errorf("exit %d, %q; want 1 and %q", code, errs, c.want)
			}
		})
	}
}
