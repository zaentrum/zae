package invoke

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/zaentrum/zae/internal/exitcode"
	"github.com/zaentrum/zae/internal/instance"
)

// #14: a declared command answered 404 with the service's own sentence — the
// error it answers, saying what is missing — prints that sentence, cleaned as
// every text of an answer is, and ends with 1, as a refusal does. A 404 that
// says nothing — a router's own, a page, nothing at all — is the route the
// service doesn't serve: "is declared but … answered 404", as before.
func TestA404SaysTheServicesOwnSentence(t *testing.T) {
	const command = `{"name": "contributions on", "summary": "switches a contribution on", "method": "POST",
	  "path": "/api/contributions/{addon}/{key}/on", "role": "admin",
	  "params": [{"name": "addon", "in": "path", "required": true, "positional": true},
	             {"name": "key", "in": "path", "required": true, "positional": true}]}`
	const route = "POST /api/portal/apps/sample/api/contributions/requests/nope/on"
	said := map[string]struct {
		ctype, body, want string
	}{
		"a JSON error": {"application/json", `{"error": "addon \"requests\" adds no contribution \"nope\""}`,
			`failed: sample contributions on: HTTP 404: addon "requests" adds no contribution "nope"`},
		"a JSON message": {"application/json", `{"message": "no such key"}`, `failed: sample contributions on: HTTP 404: no such key`},
		"a text": {"text/plain; charset=utf-8", "addon \"requests\" adds no contribution \"nope\"\n",
			`failed: sample contributions on: HTTP 404: addon "requests" adds no contribution "nope"`},
		"a text of lines, with a control character": {"text/plain", "no such\nkey\x1b[31m here",
			`failed: sample contributions on: HTTP 404: no such key`},
	}
	for name, c := range said {
		t.Run(name, func(t *testing.T) {
			t.Setenv(instance.TokenEnv, "the-bearer")
			f := instanceOf(t, document(addon("sample", command)))
			f.on(route, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", c.ctype)
				w.WriteHeader(http.StatusNotFound)
				fmt.Fprint(w, c.body)
			})
			code, _, errs := f.zae(t, "sample", "contributions", "on", "requests", "nope")
			if code != exitcode.Failed || !strings.Contains(errs, c.want) || strings.Contains(errs, "is declared but") {
				t.Errorf("exit %d, %q; want 1 and %q", code, errs, c.want)
			}
			if strings.ContainsAny(errs[:len(errs)-1], "\n\x1b") {
				t.Errorf("the sentence is not one clean line: %q", errs)
			}
		})
	}
	silent := map[string]struct{ ctype, body string }{
		"a router's own":          {"text/plain; charset=utf-8", "404 page not found\n"},
		"nothing":                 {"", ""},
		"a page":                  {"text/html", "<html><body><h1>404 Not Found</h1></body></html>"},
		"JSON with no sentence":   {"application/json", `{"code": "not_found"}`},
		"a JSON error of nothing": {"application/json", `{"error": "  "}`},
	}
	for name, c := range silent {
		t.Run(name, func(t *testing.T) {
			t.Setenv(instance.TokenEnv, "the-bearer")
			f := instanceOf(t, document(addon("sample", command)))
			f.on(route, func(w http.ResponseWriter, r *http.Request) {
				if c.ctype != "" {
					w.Header().Set("Content-Type", c.ctype)
				}
				w.WriteHeader(http.StatusNotFound)
				fmt.Fprint(w, c.body)
			})
			code, _, errs := f.zae(t, "sample", "contributions", "on", "requests", "nope")
			if code != exitcode.Failed || !strings.Contains(errs, "failed: sample contributions on is declared but "+f.URL+" answered 404 at /api/portal/apps/sample/api/contributions/requests/nope/on") {
				t.Errorf("exit %d, %q; want 1 and the declared-but line", code, errs)
			}
		})
	}
	// A service's sentence doesn't hide a surface that changed: a command no
	// longer declared is exit 3, whatever the 404 said.
	t.Run("a command no longer declared", func(t *testing.T) {
		t.Setenv(instance.TokenEnv, "the-bearer")
		f := instanceOf(t, document(addon("sample", command)))
		f.on(route, func(w http.ResponseWriter, r *http.Request) {
			f.mu.Lock()
			f.doc = document(addon("sample"))
			f.mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"error": "no such app"}`)
		})
		code, _, errs := f.zae(t, "sample", "contributions", "on", "requests", "nope")
		if code != exitcode.NotOffered || !strings.Contains(errs, "no longer declares") {
			t.Errorf("exit %d, %q; want 3", code, errs)
		}
	})
}
