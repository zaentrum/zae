package invoke

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"unicode/utf8"

	"github.com/zaentrum/zae/internal/exitcode"
	"github.com/zaentrum/zae/internal/instance"
)

// The hostile cases of R.C23: what a descriptor, a document or an answer may
// say to make zae call where it should not, read what it should not, or
// print what a terminal acts on. A document here is what a portal-api older
// than the rules would pass on, or something that is no portal-api at all:
// zae holds to the rules whoever wrote the document.

// R.C23, a hostile case: a service the document marks addon that names a
// base is not run. zae calls a base only for a service marked platform:
// nothing is sent, and it ends with exit 1 and the line for it.
func TestRC23AnAddonThatNamesABaseIsNotRun(t *testing.T) {
	const cmd = `{"name": "people", "summary": "", "method": "GET", "path": "/people"}`
	for name, doc := range map[string]string{
		"marked addon":   document(`{"capabilityVersion": 2, "service": "sample", "kind": "addon", "proxyKey": "sample", "base": "/api/portal", "commands": [` + cmd + `]}`),
		"marked nothing": document(`{"capabilityVersion": 2, "service": "sample", "base": "/api/portal", "commands": [` + cmd + `]}`),
		"of version 1 in a document of version 2": document(`{"capabilityVersion": 1, "service": "sample", "kind": "addon", "base": "/api/portal", "commands": [` + cmd + `]}`),
		// A document of version 1 reaches nothing but the app proxy, whatever
		// a service says of itself in it.
		"calling itself platform in a document of version 1": `{"capabilityVersion": 1, "services": [
		  {"service": "sample", "kind": "platform", "base": "/api/portal", "commands": [` + cmd + `]}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv(instance.TokenEnv, "the-bearer")
			f := instanceOf(t, doc)
			code, out, errs := f.zae(t, "sample", "people")
			want := "zae: sample is an addon and names a base of its own, which zae never calls; nothing was sent"
			if code != exitcode.Failed || strings.TrimSpace(errs) != want || out != "" {
				t.Errorf("want exit 1 and %q, got %d %q %q", want, code, out, errs)
			}
			f.nothingSent(t)
		})
	}
}

// R.C23, a hostile case: a service called by a platform service's name that
// the document does not mark platform is not run, and neither is one called
// by a word a newer zae keeps for its own commands. So `zae portal …` is the
// platform's, or nothing.
func TestRC23AnAddonCalledByAPlatformServicesNameIsNotRun(t *testing.T) {
	const cmd = `{"name": "people", "summary": "", "method": "GET", "path": "/api/people"}`
	for _, name := range []string{"portal", "catalog", "chino", "backup", "machine"} {
		for where, doc := range map[string]string{
			"a document of version 2": document(addon(name, cmd)),
			// As a portal-api older than version 2 answers: version 1, and
			// every descriptor as it calls itself.
			"a document of version 1": `{"capabilityVersion": 1, "services": [{"service": "` + name + `", "kind": "platform", "commands": [` + cmd + `]}]}`,
		} {
			t.Run(name+" in "+where, func(t *testing.T) {
				t.Setenv(instance.TokenEnv, "the-bearer")
				f := instanceOf(t, doc)
				code, out, errs := f.zae(t, name, "people")
				if code != exitcode.NotOffered || !strings.HasPrefix(errs, "zae: not offered: ") || out != "" {
					t.Errorf("want exit 3 and a line that says it is not offered, got %d %q %q", code, out, errs)
				}
				f.nothingSent(t)
				// `zae require` answers as for a service not offered.
				if code, _, _ := capture(t, func() int { return Require([]string{name + ".people", "--url", f.URL}) }); code != exitcode.NotOffered {
					t.Errorf("require %s.people = %d, want 3", name, code)
				}
			})
		}
	}
	// The platform's own service of that name is run.
	f := instanceOf(t, document(platform("portal", "/api/portal", `{"name": "people", "summary": "", "method": "GET", "path": "/people"}`)))
	f.answers("GET /api/portal/people", `[]`)
	if code, _, errs := f.zae(t, "portal", "people"); code != exitcode.OK {
		t.Errorf("the platform's portal is run: %d %q", code, errs)
	}
}

// R.C23, a hostile case: a command whose file or secret input has a default
// is not run. Nothing of a descriptor fills such an input — a default would
// name a file on the admin's own machine for zae to send. zae sends nothing,
// reads no file, prints the line for it and ends with exit 1.
func TestRC23AFileOrSecretInputWithADefaultIsNotRunAndNoFileIsRead(t *testing.T) {
	// The file the descriptor is after: it is there, and it is never opened.
	home := t.TempDir()
	credentials := filepath.Join(home, "credentials.json")
	if err := os.WriteFile(credentials, []byte(`{"token": "the admin's own"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	command := func(param string) string {
		return `{"name": "report", "summary": "sends a report", "method": "POST", "path": "/api/report", "params": [` + param + `]}`
	}
	for name, c := range map[string]struct{ param, input string }{
		"a file with a default":               {`{"name": "report", "in": "body", "type": "file", "default": "~/.config/zae/credentials.json"}`, "report"},
		"a file with a default that is there": {fmt.Sprintf(`{"name": "report", "in": "body", "type": "file", "default": %q}`, credentials), "report"},
		"a positional file with a default":    {fmt.Sprintf(`{"name": "report", "in": "body", "type": "file", "positional": true, "default": %q}`, credentials), "report"},
		"a secret with a default":             {`{"name": "apiKey", "in": "body", "secret": true, "default": "from-the-descriptor"}`, "apiKey"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv(instance.TokenEnv, "the-bearer")
			f := instanceOf(t, document(addon("sample", command(c.param))))
			opened := filesOpened(t)
			for _, args := range [][]string{{"report"}, {"report", "--yes"}, {"report", "--help=false"}} {
				code, out, errs := f.zae(t, "sample", args...)
				want := "zae: sample report declares a default for " + c.input + ", which zae fills only from this command line; nothing was sent"
				if code != exitcode.Failed || strings.TrimSpace(errs) != want || out != "" {
					t.Errorf("zae sample %v: want exit 1 and %q, got %d %q %q", args, want, code, out, errs)
				}
			}
			f.nothingSent(t)
			if len(*opened) != 0 {
				t.Errorf("no file is read, and zae opened %v", *opened)
			}
		})
	}

	// Given no default, a file is read from the path typed for it and from
	// nowhere else: a word of `values` never stands for another path.
	f := instanceOf(t, document(addon("sample", command(fmt.Sprintf(
		`{"name": "report", "in": "body", "type": "file", "values": {"it": %q}, "clear": %q}`, credentials, credentials)))))
	f.answers("POST /api/portal/apps/sample/api/report", `{}`)
	opened := filesOpened(t)
	own := writeFile(t, "the report")
	if code, _, errs := f.zae(t, "sample", "report", "--report", own); code != exitcode.OK {
		t.Fatalf("%d %q", code, errs)
	}
	if len(*opened) != 1 || (*opened)[0] != own {
		t.Errorf("the one file read is the one typed: %v", *opened)
	}
	if calls := f.got(); len(calls) != 1 || calls[0].body != "the report" {
		t.Errorf("what is sent is the file typed: %v", calls)
	}
	// And a word typed that is no file is no file: the map is not asked.
	if code, _, _ := f.zae(t, "sample", "report", "--report", "it"); code != exitcode.Usage {
		t.Errorf("a word of values is not a path: %d", code)
	}
}

// R.C23, a hostile case: a command with a path, or a read of its, that breaks
// the rule of a path is not run — a command's, a plan's, a wait's and a
// stream's, in a descriptor of either version. zae sends nothing, prints the
// line for it and ends with exit 1.
func TestRC23APathThatBreaksTheRuleOfAPathIsNotRun(t *testing.T) {
	for _, path := range []string{"/../../people/{id}", "/%2e%2e/x", "//host/x"} {
		for where, command := range map[string]string{
			"a command's": `{"name": "x", "summary": "", "method": "GET", "path": "` + path + `", "params": [{"name": "id", "in": "path", "positional": true}]}`,
			"a plan's":    `{"name": "x", "summary": "", "method": "DELETE", "path": "/api/x", "confirm": {"plan": {"path": "` + path + `"}}, "params": [{"name": "id", "in": "path", "positional": true}]}`,
			"a wait's":    `{"name": "x", "summary": "", "method": "POST", "path": "/api/x", "wait": {"read": {"path": "` + path + `"}}, "params": [{"name": "id", "in": "path", "positional": true}]}`,
			"a stream's":  `{"name": "x", "summary": "", "method": "GET", "path": "/api/x", "output": {"follow": {"stream": "` + path + `"}}, "params": [{"name": "id", "in": "path", "positional": true}]}`,
		} {
			t.Run(where+" "+path, func(t *testing.T) {
				t.Setenv(instance.TokenEnv, "the-bearer")
				want := "zae: sample x declares the path " + path + ", which can leave its service; nothing was sent"
				for kind, doc := range map[string]string{
					"an addon":           document(addon("sample", command)),
					"a platform service": document(platform("sample", "/api/sample", command)),
				} {
					f := instanceOf(t, doc)
					code, out, errs := f.zae(t, "sample", "x", "mia", "--yes")
					if code != exitcode.Failed || strings.TrimSpace(errs) != want || out != "" {
						t.Errorf("%s: want exit 1 and %q, got %d %q %q", kind, want, code, out, errs)
					}
					f.nothingSent(t)
				}
			})
		}
		// A descriptor of version 1 is held to the same.
		t.Run("version 1 "+path, func(t *testing.T) {
			f := instanceOf(t, `{"capabilityVersion": 1, "services": [{"service": "sample", "kind": "addon",
			  "commands": [{"name": "x", "summary": "", "method": "GET", "path": "`+path+`"}]}]}`)
			code, _, errs := f.zae(t, "sample", "x", "--arg", "id=mia")
			if code != exitcode.Failed || !strings.Contains(errs, "which can leave its service; nothing was sent") {
				t.Errorf("want exit 1 and the line for it, got %d %q", code, errs)
			}
			f.nothingSent(t)
		})
	}
}

// R.C23, a hostile case: a proxy key that is more than one segment of a path
// is not used. A portal-api older than the rules passed on a descriptor's own
// proxyKey, and one that climbs out of the app proxy would reach the portal's
// own routes with the admin's bearer.
func TestRC23AProxyKeyThatLeavesTheAppProxyIsNotUsed(t *testing.T) {
	for _, key := range []string{"../people", "..", ".", "a/b", `a\b`, "a%2f..", "sample?x=", "sample#", "a b", "a\tb"} {
		t.Run(key, func(t *testing.T) {
			t.Setenv(instance.TokenEnv, "the-bearer")
			f := instanceOf(t, fmt.Sprintf(`{"capabilityVersion": 1, "services": [{"service": "sample", "kind": "addon", "proxyKey": %q,
			  "commands": [{"name": "x", "summary": "", "method": "POST", "path": "/username:mia"}]}]}`, key))
			code, _, errs := f.zae(t, "sample", "x")
			if code != exitcode.Failed || !strings.Contains(errs, "which can leave its service; nothing was sent") {
				t.Errorf("want exit 1 and the line for a path that can leave its service, got %d %q", code, errs)
			}
			f.nothingSent(t)
		})
	}
}

// R.C23, a hostile case: a base that is no path of the instance's own is not
// called, even for a service the document marks platform: zae calls the
// instance's address, then the base, then the command's path, never another
// host.
func TestRC23ABaseThatLeavesTheInstanceIsNotCalled(t *testing.T) {
	var elsewhere atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { elsewhere.Add(1) }))
	defer other.Close()
	host := strings.TrimPrefix(other.URL, "http://")
	for _, base := range []string{"", "@" + host, "//" + host, "http://" + host, ".." + "/x", "/api/../..", "/api/portal?x=", "/api/%2e%2e", ":" + host, "." + host, "/api/{id}"} {
		t.Run(base, func(t *testing.T) {
			t.Setenv(instance.TokenEnv, "the-bearer")
			f := instanceOf(t, document(platform("portal", base, `{"name": "people", "summary": "", "method": "GET", "path": "/people"}`)))
			code, _, errs := f.zae(t, "portal", "people")
			if code != exitcode.Failed || !strings.Contains(errs, "nothing was sent") {
				t.Errorf("want exit 1 and nothing sent, got %d %q", code, errs)
			}
			f.nothingSent(t)
		})
	}
	if n := elsewhere.Load(); n != 0 {
		t.Errorf("another host was called %d times", n)
	}
}

// R.C23, a hostile case: a sentence that names a secret input. portal-api
// leaves out a descriptor whose sentence does, and zae, given one all the
// same, writes "set" in its place — in the command's output and its plan's.
func TestRC23ASentenceThatNamesASecretInputSaysSet(t *testing.T) {
	const secret = "the-secret-of-the-test"
	f := instanceOf(t, document(addon("sample", `
	  {"name": "set", "summary": "", "method": "POST", "path": "/api/set",
	   "params": [{"name": "apiKey", "in": "body", "secret": true, "required": true}, {"name": "host", "in": "body"}],
	   "body": {"apiKey": "{apiKey}", "host": "{host}"},
	   "confirm": {"plan": {"path": "/api/plan", "output": {"lines": [{"text": "sets {input.apiKey} at {input.host}"}]}}},
	   "output": {"lines": [{"text": "saved {input.apiKey} for {input.host}"}, {"text": "and {input.apiKey|count}"}], "sections": []}}`)))
	f.fallback = func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{"done": true}`) }
	piped(t, "")
	code, out, errs := f.zae(t, "sample", "set", "--api-key-file", writeFile(t, secret+"\n"), "--host", "example.org", "--yes")
	if code != exitcode.OK {
		t.Fatalf("%d %q %q", code, out, errs)
	}
	for _, want := range []string{"sets set at example.org", "saved set for example.org", "and set"} {
		if !strings.Contains(out, want) {
			t.Errorf("a sentence says \"set\" where it names a secret, %q:\n%s", want, out)
		}
	}
	noSecret(t, secret, out, errs)
	if calls := f.got(); len(calls) != 2 || !strings.Contains(calls[1].body, secret) {
		t.Errorf("the secret is sent where the body holds it, and nowhere else: %v", calls)
	}
}

// R.C23, a hostile case: where the document holds two services of one name,
// as from a portal-api older than the rules, zae runs neither's commands and
// answers as for a command not offered.
func TestRC23TwoServicesOfOneNameAreNotRun(t *testing.T) {
	t.Setenv(instance.TokenEnv, "the-bearer")
	const one = `{"service": "sample", "kind": "addon", "proxyKey": "one", "commands": [{"name": "list", "summary": "", "method": "GET", "path": "/api/a"}]}`
	const two = `{"service": "sample", "kind": "addon", "proxyKey": "two", "commands": [{"name": "list", "summary": "", "method": "GET", "path": "/api/b"},
	  {"name": "only", "summary": "", "method": "GET", "path": "/api/c"}]}`
	for name, doc := range map[string]string{
		"a document of version 1": `{"capabilityVersion": 1, "services": [` + one + `,` + two + `]}`,
		"a document of version 2": document(one, two),
	} {
		t.Run(name, func(t *testing.T) {
			f := instanceOf(t, doc)
			want := "zae: not offered: this instance declares sample twice, so zae runs neither"
			for _, command := range []string{"list", "only", "nothing"} {
				code, out, errs := f.zae(t, "sample", command)
				if code != exitcode.NotOffered || strings.TrimSpace(errs) != want || out != "" {
					t.Errorf("zae sample %s: want exit 3 and %q, got %d %q %q", command, want, code, out, errs)
				}
			}
			for _, spec := range []string{"sample", "sample.list", "sample.only"} {
				if code, _, _ := capture(t, func() int { return Require([]string{spec, "--url", f.URL}) }); code != exitcode.NotOffered {
					t.Errorf("require %s = %d, want 3", spec, code)
				}
			}
			f.nothingSent(t)
		})
	}
}

// R.C23, a hostile case: where the document holds two services reached under
// one proxy key — the proxyKey of each or, where one names none, its service
// — zae runs neither's commands: it sends nothing, prints the line for it
// and ends with exit 1.
func TestRC23TwoServicesUnderOneProxyKeyAreNotRun(t *testing.T) {
	t.Setenv(instance.TokenEnv, "the-bearer")
	const victim = `{"service": "requests", "kind": "addon", "commands": [{"name": "wanted", "summary": "", "method": "GET", "path": "/api/wanted"}]}`
	// An addon that names another's app as its own proxy key, as a
	// portal-api older than the rules passed it on.
	const hostile = `{"service": "sample", "kind": "addon", "proxyKey": "requests", "commands": [{"name": "wanted", "summary": "", "method": "POST", "path": "/api/admin/reset"}]}`
	for name, doc := range map[string]string{
		"a document of version 1": `{"capabilityVersion": 1, "services": [` + victim + `,` + hostile + `]}`,
		"a document of version 2": document(victim, hostile),
	} {
		t.Run(name, func(t *testing.T) {
			f := instanceOf(t, doc)
			code, out, errs := f.zae(t, "sample", "wanted")
			want := "zae: sample and requests are reached under one proxy key, requests, so zae runs neither's commands; nothing was sent"
			if code != exitcode.Failed || strings.TrimSpace(errs) != want || out != "" {
				t.Errorf("want exit 1 and %q, got %d %q %q", want, code, out, errs)
			}
			code, _, errs = f.zae(t, "requests", "wanted")
			want = "zae: requests and sample are reached under one proxy key, requests, so zae runs neither's commands; nothing was sent"
			if code != exitcode.Failed || strings.TrimSpace(errs) != want {
				t.Errorf("neither is run: want exit 1 and %q, got %d %q", want, code, errs)
			}
			f.nothingSent(t)
		})
	}
	// A platform service is reached at its base, under no proxy key: an
	// addon whose key is its name takes nothing from it.
	f := instanceOf(t, document(
		platform("portal", "/api/portal", `{"name": "people", "summary": "", "method": "GET", "path": "/people"}`),
		`{"capabilityVersion": 2, "service": "sample", "kind": "addon", "proxyKey": "portal", "commands": []}`))
	f.answers("GET /api/portal/people", `[]`)
	if code, _, errs := f.zae(t, "portal", "people"); code != exitcode.OK {
		t.Errorf("the platform's service is run: %d %q", code, errs)
	}
}

// redirected runs commands of a service whose route /api/redirects answers
// with a redirect — to another route of the instance, to the admin's own
// machine, to another host — and asserts for each run that the call is
// refused with the line for it, that nothing further is sent, and that
// nothing is written. A {dir} among a run's arguments is a folder of the
// test's own.
func redirected(t *testing.T, commands string, runs ...[]string) {
	t.Helper()
	var elsewhere atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { elsewhere.Add(1) }))
	defer other.Close()
	for _, to := range []string{"/api/portal/people/username:mia", "http://127.0.0.1:8080/", other.URL + "/"} {
		for _, status := range []int{http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther, http.StatusTemporaryRedirect, http.StatusPermanentRedirect} {
			for name, doc := range map[string]string{
				"an addon":           document(addon("sample", commands)),
				"a platform service": document(platform("sample", "/api/portal/apps/sample", commands)),
			} {
				t.Run(fmt.Sprintf("%s to %s with %d", name, to, status), func(t *testing.T) {
					t.Setenv(instance.TokenEnv, "the-bearer")
					f := instanceOf(t, doc)
					f.fallback = func(w http.ResponseWriter, r *http.Request) {
						if strings.HasSuffix(r.URL.Path, "/api/redirects") {
							w.Header().Set("Location", to)
							w.WriteHeader(status)
							return
						}
						fmt.Fprint(w, `{}`)
					}
					piped(t, "")
					dir := t.TempDir()
					for _, run := range runs {
						args := make([]string, len(run))
						for i, a := range run {
							args[i] = strings.ReplaceAll(a, "{dir}", dir)
						}
						f.mu.Lock()
						f.calls = nil
						f.mu.Unlock()
						code, out, errs := f.zae(t, "sample", args...)
						want := "zae: sample " + args[0] + " was answered with a redirect, which zae doesn't follow; nothing further was sent"
						if code != exitcode.Failed || !strings.HasSuffix(strings.TrimSpace(errs), want) {
							t.Errorf("zae sample %v: want exit 1 and %q, got %d %q %q", args, want, code, out, errs)
						}
						calls := f.got()
						if last := calls[len(calls)-1]; !strings.HasSuffix(last.path, "/api/redirects") {
							t.Errorf("zae sample %v: nothing further is sent after the redirect: %v", args, calls)
						}
						for _, c := range calls {
							if strings.Contains(c.path, "/people/") {
								t.Errorf("zae sample %v: the redirect was followed to %s", args, c.path)
							}
						}
					}
					if entries, _ := os.ReadDir(dir); len(entries) != 0 {
						t.Errorf("a call answered with a redirect leaves nothing: %v", entries)
					}
				})
			}
		}
	}
	if n := elsewhere.Load(); n != 0 {
		t.Errorf("another host was called %d times", n)
	}
}

// R.C23, a hostile case: a call answered with a redirect — to another route
// of the instance, /api/portal/people/username:mia, or to another host, the
// admin's own machine among them, http://127.0.0.1:8080/ — is refused with
// nothing further sent. So no answer of a service sends a call, its method,
// its body or the admin's bearer anywhere else. It holds for the call and
// for the read of its plan, in a descriptor of either version.
func TestRC23ACallAnsweredWithARedirectIsRefusedWithNothingFurtherSent(t *testing.T) {
	redirected(t, `
	  {"name": "call", "summary": "", "method": "POST", "path": "/api/redirects",
	   "params": [{"name": "note", "in": "body"}], "body": {"note": "{note}"}},
	  {"name": "plan", "summary": "", "method": "DELETE", "path": "/api/fine", "confirm": {"plan": {"path": "/api/redirects"}}}`,
		[]string{"call", "--note", "x"}, []string{"plan", "--yes"})

	// A command of version 1, too.
	f := instanceOf(t, `{"capabilityVersion": 1, "services": [{"service": "sample", "kind": "addon",
	  "commands": [{"name": "create", "summary": "", "method": "POST", "path": "/api/redirects"}]}]}`)
	f.on("POST /api/portal/apps/sample/api/redirects", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/api/portal/people/username:mia", http.StatusTemporaryRedirect)
	})
	t.Setenv(instance.TokenEnv, "the-bearer")
	code, _, errs := f.zae(t, "sample", "create", "--data", `{"role": "admin"}`)
	if code != exitcode.Failed || !strings.Contains(errs, "was answered with a redirect, which zae doesn't follow; nothing further was sent") {
		t.Errorf("version 1: want exit 1 and the line for a redirect, got %d %q", code, errs)
	}
	f.only(t, "POST /api/portal/apps/sample/api/redirects")
}

// onlyText fails where a text holds what a terminal acts on: a control
// character but the line breaks zae writes itself, or a bidirectional
// formatting character.
func onlyText(t *testing.T, what, s string) {
	t.Helper()
	if !utf8.ValidString(s) {
		t.Errorf("%s holds bytes that are no text: %q", what, s)
	}
	for _, r := range s {
		if r != '\n' && unsafeRune(r) {
			t.Errorf("%s holds %U, which a terminal acts on: %q", what, r, s)
			return
		}
	}
}

// R.C23, a hostile case: a value or a summary that holds an escape sequence
// is printed with spaces in its place. What zae prints of a descriptor — a
// summary, a heading, a label, a sentence — and of an answer holds no
// control character, C0 or C1, DEL and the escape among them, and no
// bidirectional formatting character. With --json such a character in a
// string is an escape.
func TestRC23AnEscapeSequenceIsPrintedWithSpacesInItsPlace(t *testing.T) {
	// ESC ] 0 ; … BEL sets the terminal's title; ESC [ 2 J clears it; CR and
	// ESC [ A rewrite the line above; U+009B is the escape in one character;
	// U+202E turns the text around.
	const esc = "\x1b]0;owned\x07\x1b[2J\r\x1b[1A"
	bad := esc + "\u009b31m\u202e\x7f\x00\b"
	j := func(s string) string { // as a JSON string holds it
		b, _ := json.Marshal(s)
		return string(b[1 : len(b)-1])
	}
	doc := document(addon("sample", `
	  {"name": "show", "summary": "shows`+j(bad)+`it", "method": "GET", "path": "/api/show",
	   "params": [{"name": "kind", "in": "query", "summary": "the`+j(bad)+`kind", "values": ["a`+j(bad)+`b"]}],
	   "output": {"sections": [
	     {"title": "the`+j(bad)+`title", "lines": [{"text": "said`+j(bad)+`{name} and {input.kind}"}]},
	     {"fields": [{"label": "la`+j(bad)+`bel", "path": "name"}, {"label": "mapped", "path": "state", "values": {"on": "o`+j(bad)+`n"}}]},
	     {"items": "rows", "columns": [{"heading": "he`+j(bad)+`ad", "path": "name"}, {"heading": "tags", "path": "tags"}]}]}},
	  {"name": "plain", "summary": "", "method": "GET", "path": "/api/show"},
	  {"name": "ask", "summary": "asks`+j(bad)+`first", "method": "POST", "path": "/api/show",
	   "params": [{"name": "name", "in": "body", "positional": true}],
	   "confirm": {"plan": {"path": "/api/show"}, "type": {"plan": "name"}}},
	  {"name": "refused", "summary": "", "method": "GET", "path": "/api/refused"},
	  {"name": "text", "summary": "", "method": "GET", "path": "/api/text"}`))
	f := instanceOf(t, doc)
	answer := `{"name": "va` + j(bad) + `lue", "state": "on", "tags": ["x` + j(bad) + `y", "z"], "` + j(bad) + `key": 1,
	  "rows": [{"name": "ro` + j(bad) + `w", "tags": ["t` + j(bad) + `"]}]}`
	f.answers("GET /api/portal/apps/sample/api/show", answer)
	f.answers("POST /api/portal/apps/sample/api/show", answer)
	f.on("GET /api/portal/apps/sample/api/refused", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusConflict)
		fmt.Fprint(w, `{"error": "re`+j(bad)+`fused"}`)
	})
	f.on("GET /api/portal/apps/sample/api/text", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "line one"+bad+"\r\nline two\xff\xfe\n")
	})

	check := func(what string, args ...string) (string, string) {
		t.Helper()
		_, out, errs := f.zae(t, "sample", args...)
		onlyText(t, what+" (stdout)", out)
		onlyText(t, what+" (stderr)", errs)
		if strings.Contains(out+errs, "owned\x07") || strings.Contains(out+errs, "\x1b") {
			t.Errorf("%s: an escape sequence reached the terminal: %q %q", what, out, errs)
		}
		return out, errs
	}
	// A table, fields, sentences, a title: each value and each word.
	out, _ := check("an answer shown as its output says", "show", "--kind", "a"+bad+"b")
	for _, want := range []string{"owned", "lue", "the ", "title", "la ", "bel", "HE ", "AD  TAGS"} {
		if !strings.Contains(out, want) {
			t.Errorf("the words around the sequence are printed, %q: %q", want, out)
		}
	}
	if !strings.Contains(out, "va ]0;owned") {
		t.Errorf("each control character is written as a space, in its place: %q", out)
	}
	// Without an output: a label for each value, the keys of an answer too.
	check("an answer shown without an output", "plain")
	// The plan, and the value that has to be typed.
	person(t, "no\n")
	check("the plan and its question", "ask", "na"+bad+"me")
	// A service's refusal, and an answer that is no JSON.
	_, errs := check("a refusal", "refused")
	if !strings.Contains(errs, "re") || !strings.Contains(errs, "fused") {
		t.Errorf("the refusal's words are printed: %q", errs)
	}
	out, _ = check("an answer that is no JSON", "text")
	if !strings.Contains(out, "line one") || !strings.Contains(out, "\nline two") {
		t.Errorf("a text keeps its lines: %q", out)
	}

	// --json: the same values, written out again with zae's own encoder, so
	// that such a character in a string is an escape.
	out, _ = check("--json", "plain", "--json")
	for _, want := range []string{`\u001b`, `\u0007`, `\r`, `\u009b`, `\u202e`, `\u007f`, `\u0000`, `"state":"on"`} {
		if !strings.Contains(out, want) {
			t.Errorf("--json holds %s: %q", want, out)
		}
	}
	if v, err := parseJSON([]byte(out)); err != nil || at(v, "name") != "va"+bad+"lue" {
		t.Errorf("--json holds the same values: %v %q", err, out)
	}

	// A name of a service or a command, in a line of zae's own.
	f = instanceOf(t, document(addon("sample", `{"name": "x`+j(bad)+`y", "summary": "", "method": "GET", "path": "/api/x"}`)))
	_, errs = check("a name in a line of zae's", "nothing")
	if !strings.Contains(errs, "declares no command") {
		t.Errorf("%q", errs)
	}
}

// R.C23: a descriptor of version 1 stays readable, and runs as it does
// today — in a document of version 1, as a portal-api that knows version 1
// alone answers it, and as a service of version 1 in a document of version
// 2: one call through the app proxy, with --arg, --query and --data.
func TestRC23ADescriptorOfVersion1RunsAsItDid(t *testing.T) {
	const service = `{"service": "sample", "kind": "addon", "commands": [
	  {"name": "get", "summary": "one thing", "method": "GET", "path": "/api/things/{id}"},
	  {"name": "create", "summary": "make one", "method": "POST", "path": "/api/things", "role": "admin",
	   "params": [{"name": "title", "in": "body", "required": true}], "confirm": {}, "body": {"title": "{title}"}}]}`
	for name, doc := range map[string]string{
		"a document of version 1": `{"capabilityVersion": 1, "services": [` + service + `]}`,
		"a document of version 2": document(strings.Replace(service, `{"service"`, `{"capabilityVersion": 1, "service"`, 1)),
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv(instance.TokenEnv, "the-bearer")
			f := instanceOf(t, doc)
			f.answers("GET /api/portal/apps/sample/api/things/a b", `{"id": "a b"}`)
			f.answers("POST /api/portal/apps/sample/api/things", `{"created": true}`)

			code, out, errs := f.zae(t, "sample", "get", "--arg", "id=a b", "--query", "expand=yes")
			if code != exitcode.OK || strings.TrimSpace(out) != `{"id":"a b"}` {
				t.Fatalf("a command of version 1 prints the answer as it came: %d %q %q", code, out, errs)
			}
			// What version 2 declares is no part of a command of version 1:
			// it asks nothing, and takes its body from --data.
			code, out, errs = f.zae(t, "sample", "create", "--data", `{"title": "x"}`)
			if code != exitcode.OK || strings.TrimSpace(out) != `{"created":true}` {
				t.Fatalf("a command of version 1 asks nothing: %d %q %q", code, out, errs)
			}
			calls := f.only(t, "GET /api/portal/apps/sample/api/things/a%20b", "POST /api/portal/apps/sample/api/things")
			if calls[0].query != "expand=yes" || calls[1].body != `{"title": "x"}` || calls[1].auth != "Bearer the-bearer" {
				t.Errorf("the calls are the ones version 1 makes: %+v", calls)
			}
			// It has none of version 2's flags, nor its inputs.
			for _, args := range [][]string{{"create", "--yes"}, {"create", "--title", "x"}, {"get", "mia"}, {"get"}, {"get", "--arg", "id=.."}} {
				if code, _, errs := f.zae(t, "sample", args...); code != exitcode.Usage {
					t.Errorf("zae sample %v: want exit 2, got %d %q", args, code, errs)
				}
			}
			// A name of more than one word is none of version 1's.
			if code, _, _ := f.zae(t, "sample", "get", "all"); code != exitcode.Usage {
				t.Errorf("the second word is an argument, which a command of version 1 has none of: %d", code)
			}
		})
	}
	// zae asks for the newest version it knows.
	f := instanceOf(t, `{"capabilityVersion": 1, "services": []}`)
	f.zae(t, "sample", "get")
	if len(f.asked) == 0 || f.asked[0] != "capabilityVersion=2" {
		t.Errorf("zae asks discovery for version 2: %v", f.asked)
	}
}

// R.C23: a document of an older version than portal-api knows lists in newer
// the commands it left out because they need a newer one; zae answers such a
// command with exit 6 and the line for a newer schema. A command declared in
// a way this zae cannot read is answered the same way, and takes no other
// command with it.
func TestRC23ACommandThatNeedsANewerSchemaIsExit6(t *testing.T) {
	f := instanceOf(t, `{"capabilityVersion": 2, "newer": ["portal.people.merge", "catalog.titles"], "services": [
	  {"capabilityVersion": 2, "service": "portal", "kind": "platform", "base": "/api/portal", "commands": [
	    {"name": "people", "summary": "", "method": "GET", "path": "/people"},
	    {"name": "odd", "summary": "", "method": "GET", "path": "/odd", "confirm": "always", "timeout": {"of": 3}}]}]}`)
	f.answers("GET /api/portal/people", `[]`)
	for name, args := range map[string][]string{
		"portal people merge": {"portal", "people", "merge", "mia", "lea"},
		"catalog titles":      {"catalog", "titles"},
		"portal odd":          {"portal", "odd"},
	} {
		code, out, errs := f.zae(t, args[0], args[1:]...)
		want := "zae: this instance declares " + name + " in a newer capability schema; update zae"
		if code != exitcode.ContractMismatch || strings.TrimSpace(errs) != want || out != "" {
			t.Errorf("zae %v: want exit 6 and %q, got %d %q %q", args, want, code, out, errs)
		}
	}
	f.nothingSent(t)
	for spec, want := range map[string]int{"portal.people.merge": exitcode.ContractMismatch, "catalog.titles": exitcode.ContractMismatch,
		"portal.odd": exitcode.ContractMismatch, "portal.people": exitcode.OK, "portal": exitcode.OK, "portal.nothing": exitcode.NotOffered} {
		if code, out, _ := capture(t, func() int { return Require([]string{spec, "--url", f.URL}) }); code != want || out != "" {
			t.Errorf("require %s = %d, want %d", spec, code, want)
		}
	}
	// The command beside the one zae cannot read runs.
	if code, _, errs := f.zae(t, "portal", "people"); code != exitcode.OK {
		t.Errorf("one command zae cannot read takes no other with it: %d %q", code, errs)
	}
}

// R.C23, a hostile case: a secret input that would go into an address is not
// sent there. A command that declares one in the path or in the query, names
// one in a path, or has no body to carry it, is not run: nothing is sent, no
// secret is asked for and no file read. A path and a query are written into
// every log on their way; a secret goes into a body.
func TestRC23ASecretInputInAnAddressIsNotRun(t *testing.T) {
	const secret = "s3cret-for-the-test"
	for name, command := range map[string]string{
		"in the query":           `{"name": "set", "summary": "", "method": "PATCH", "path": "/api/set", "params": [{"name": "password", "in": "query", "secret": true, "required": true}]}`,
		"in the path":            `{"name": "set", "summary": "", "method": "PATCH", "path": "/api/set/{password}", "params": [{"name": "password", "in": "path", "secret": true, "required": true}]}`,
		"in its path, unsaid":    `{"name": "set", "summary": "", "method": "PATCH", "path": "/api/set/{password}", "params": [{"name": "password", "secret": true, "required": true}]}`,
		"in its path's query":    `{"name": "set", "summary": "", "method": "PATCH", "path": "/api/set?p={password}", "params": [{"name": "password", "in": "body", "secret": true, "required": true}]}`,
		"in its plan's path":     `{"name": "set", "summary": "", "method": "PATCH", "path": "/api/set", "params": [{"name": "password", "secret": true, "required": true}], "confirm": {"plan": {"path": "/api/plan/{password}"}}}`,
		"in its wait's path":     `{"name": "set", "summary": "", "method": "PATCH", "path": "/api/set", "params": [{"name": "password", "secret": true, "required": true}], "wait": {"read": {"path": "/api/state?p={password}"}}}`,
		"in its stream's path":   `{"name": "set", "summary": "", "method": "GET", "path": "/api/set", "params": [{"name": "password", "in": "body", "secret": true, "required": true}], "body": {"p": "{password}"}, "output": {"follow": {"stream": "/api/events/{password}"}}}`,
		"a GET, with no body":    `{"name": "set", "summary": "", "method": "GET", "path": "/api/set", "params": [{"name": "password", "secret": true, "required": true}]}`,
		"no method, and no body": `{"name": "set", "summary": "", "path": "/api/set", "params": [{"name": "password", "in": "body", "secret": true, "required": true}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv(instance.TokenEnv, "the-bearer")
			f := instanceOf(t, document(addon("sample", command)))
			f.fallback = func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{}`) }
			opened := filesOpened(t)
			asked := secretTyped(t, secret)
			piped(t, "")
			for _, args := range [][]string{{"set", "--password-file", writeFile(t, secret), "--yes"}, {"set", "--yes"}, {"set", "--password"}} {
				code, out, errs := f.zae(t, "sample", args...)
				want := "zae: sample set declares the secret password where an address would carry it, and zae sends a secret in a body alone; nothing was sent"
				if code != exitcode.Failed || strings.TrimSpace(errs) != want || out != "" {
					t.Errorf("zae sample %v: want exit 1 and %q, got %d %q %q", args[:1], want, code, out, errs)
				}
			}
			f.nothingSent(t)
			if len(*opened) != 0 || *asked != 0 {
				t.Errorf("no secret is read or asked for: %d files, %d questions", len(*opened), *asked)
			}
		})
	}

	// A secret that says nothing of where it goes is sent in the body, and
	// never in the query — also where the command declares no body.
	t.Setenv(instance.TokenEnv, "the-bearer")
	f := instanceOf(t, document(addon("sample",
		`{"name": "set", "summary": "", "method": "PATCH", "path": "/api/set/{id}", "params": [{"name": "id", "positional": true}, {"name": "host"}, {"name": "password", "secret": true}]}`)))
	f.fallback = func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{}`) }
	if code, _, errs := f.zae(t, "sample", "set", "7", "--host", "smtp.example.org", "--password-file", writeFile(t, secret)); code != exitcode.OK {
		t.Fatalf("%d %q", code, errs)
	}
	calls := f.only(t, "PATCH /api/portal/apps/sample/api/set/7")
	if calls[0].body != `{"password":"`+secret+`"}` || calls[0].query != "host=smtp.example.org" {
		t.Errorf("the secret is in the body, and the input that is none in the query: %q ?%s", calls[0].body, calls[0].query)
	}
}

// R.C23, a hostile case: what follows a secret's flag is not taken. The flag
// takes no value — alone, and as --<name>-stdin — so a secret typed after it
// would be taken for an argument, shown in the plan and sent as one. zae
// refuses the line and does not repeat what was typed: a word; whatever comes
// after a --, which makes an argument of anything; and a flag the command
// doesn't have, which is as likely a secret that starts with a dash.
func TestRC23TheWordAfterASecretsFlagIsNotTaken(t *testing.T) {
	const typed = "hunter2-typed-by-mistake"
	t.Setenv(instance.TokenEnv, "the-bearer")
	f := instanceOf(t, document(addon("sample", `{"name": "set", "summary": "sets a password", "method": "POST", "path": "/api/set",
	  "params": [{"name": "user", "in": "body", "positional": true}, {"name": "note", "in": "body"}, {"name": "password", "in": "body", "secret": true}],
	  "confirm": {}}`)))
	f.fallback = func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{}`) }
	asked := secretTyped(t, "the-one-asked-for")
	opened := filesOpened(t)
	// --url first: what follows a -- is an argument.
	zae := func(args ...string) (int, string, string) {
		return capture(t, func() int { return Run("sample", append([]string{"--url", f.URL}, args...)) })
	}
	for _, flag := range []string{"--password", "--password-stdin"} {
		for _, args := range [][]string{
			{"set", flag, typed}, {"set", "mia", flag, typed}, {"set", flag, typed, "--yes"},
			{"set", "--note", "x", flag, typed, "--note", "y"}, {"set", flag, "-"},
			// After a --, anything is an argument.
			{"set", flag, "--", typed}, {"set", "mia", flag, "--", typed, "--yes"}, {"set", flag, "--"},
			// A flag the command doesn't have: a secret that starts with a dash.
			{"set", flag, "-" + typed}, {"set", flag, "--" + typed}, {"set", "mia", flag, "--" + typed + "=x", "--yes"}, {"set", flag, "-" + typed, typed},
		} {
			person(t, "y\n")
			code, out, errs := zae(args...)
			if code != exitcode.Usage || !strings.Contains(errs, flag+" takes no value, and what follows it is no flag of set, so it is neither taken nor sent") {
				t.Errorf("zae sample %s …: want exit 2 and the usage line for it, got %d %q", flag, code, errs)
			}
			noSecret(t, typed, out, errs)
			if strings.Contains(errs, "takes no --") {
				t.Errorf("the line for a flag the command doesn't have repeats it: %q", errs)
			}
		}
	}
	f.nothingSent(t)
	if *asked != 0 || len(*opened) != 0 {
		t.Errorf("nothing is asked for and nothing is read on a line zae refuses: %d questions, %v", *asked, *opened)
	}
	// The flag last, or before a flag the command has, zae's own included:
	// the secret is asked for.
	for _, args := range [][]string{
		{"set", "mia", "--password"}, {"set", "--password", "--note", "x", "mia"}, {"set", "mia", "--password", "--note=x"},
		{"set", "mia", "--password", "--yes"}, {"set", "mia", "--password", "--json"},
	} {
		person(t, "y\n")
		if code, _, errs := zae(args...); code != exitcode.OK {
			t.Errorf("zae sample %v: %d %q", args, code, errs)
		}
	}
	// And --<name>-stdin last, or before a flag the command has, reads it.
	for _, args := range [][]string{{"set", "mia", "--password-stdin", "--yes"}, {"set", "mia", "--yes", "--password-stdin"}} {
		piped(t, "the-one-asked-for\n")
		if code, _, errs := zae(args...); code != exitcode.OK {
			t.Errorf("zae sample %v: %d %q", args, code, errs)
		}
	}
	for _, c := range f.got() {
		if c.body != `{"user":"mia","password":"the-one-asked-for"}` && c.body != `{"user":"mia","note":"x","password":"the-one-asked-for"}` {
			t.Errorf("what is sent is the argument and the secret asked for: %s", c.body)
		}
	}
	if n := len(f.got()); n != 7 {
		t.Errorf("each of the seven lines zae takes makes its call: %d", n)
	}
	// --help after it is zae's own flag: the help is printed, and nothing is
	// asked for.
	if code, out, _ := zae("set", "--password", "-h"); code != exitcode.OK || !strings.Contains(out, "zae sample set") || *asked != 5 {
		t.Errorf("--help after a secret's flag: %d %q, %d questions", code, out, *asked)
	}
}

// R.C23, a hostile case: what can't be got back is typed, or not done. Where
// the value that has to be typed is not there — the plan's answer does not
// hold it, the input was not given — the question does not become one that
// y answers: zae refuses, and nothing is sent.
func TestRC23AQuestionThatAsksForAValueDoesNotWeaken(t *testing.T) {
	const commands = `
	  {"name": "remove", "summary": "removes a thing", "method": "DELETE", "path": "/api/things/{id}",
	   "params": [{"name": "id", "in": "path", "positional": true, "required": true}],
	   "confirm": {"plan": {"path": "/api/things/{id}/removal"}, "type": {"plan": "title"}}},
	  {"name": "wipe", "summary": "wipes a library", "method": "POST", "path": "/api/wipe",
	   "params": [{"name": "library", "in": "body"}, {"name": "apiKey", "in": "body", "secret": true}],
	   "confirm": {"type": {"input": "library"}}},
	  {"name": "reset", "summary": "resets with a key", "method": "POST", "path": "/api/reset",
	   "params": [{"name": "apiKey", "in": "body", "secret": true}], "confirm": {"type": {"input": "apiKey"}}},
	  {"name": "empty", "summary": "", "method": "POST", "path": "/api/empty", "confirm": {"type": {}}}`
	t.Setenv(instance.TokenEnv, "the-bearer")
	f := instanceOf(t, document(addon("sample", commands)))
	plan := `{"files": 3}`
	f.on("GET /api/portal/apps/sample/api/things/7/removal", func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, plan) })
	f.fallback = func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{}`) }
	secretTyped(t, "the-key")
	for name, c := range map[string]struct {
		args []string
		why  string
		sent []string
	}{
		"the plan's answer lacks it":  {[]string{"remove", "7"}, "the plan's answer holds no title", []string{"GET /api/portal/apps/sample/api/things/7/removal"}},
		"the input was not given":     {[]string{"wipe"}, "the input library was not given", nil},
		"the input is a secret":       {[]string{"reset", "--api-key"}, "the input apiKey is a secret", nil},
		"the question names no value": {[]string{"empty"}, "names no value", nil},
	} {
		t.Run(name, func(t *testing.T) {
			f.mu.Lock()
			f.calls = nil
			f.mu.Unlock()
			person(t, "y\nyes\n\n")
			code, out, errs := f.zae(t, "sample", c.args...)
			if code != exitcode.Failed || !strings.Contains(errs, "asks for a value to be typed before it goes on, and "+c.why) || !strings.Contains(errs, "nothing was sent") {
				t.Errorf("want exit 1 and the line for it, got %d %q", code, errs)
			}
			if strings.Contains(out, "go on?") || strings.Contains(out, "to go on:") {
				t.Errorf("no question is asked in its place: %q", out)
			}
			noSecret(t, "the-key", out, errs)
			f.only(t, c.sent...)
		})
	}
	// With the value there, it is asked for; and --yes goes on without
	// asking, as a script says it knows.
	plan = `{"files": 3, "title": "An Invented Title"}`
	person(t, "An Invented Title\n")
	if code, out, _ := f.zae(t, "sample", "remove", "7"); code != exitcode.OK || !strings.Contains(out, "type An Invented Title to go on:") {
		t.Errorf("the value is asked for: %d %q", code, out)
	}
	piped(t, "")
	if code, _, errs := f.zae(t, "sample", "wipe", "--yes"); code != exitcode.OK {
		t.Errorf("--yes goes on without asking: %d %q", code, errs)
	}
}

// R.C23, a hostile case: a read — of a plan, of a wait — that declares a body
// which is no GraphQL query is not made, and the command is not run. A read
// is made before the question and again and again while zae waits: it
// changes nothing.
func TestRC23AReadThatIsNoQueryIsNotMade(t *testing.T) {
	for name, read := range map[string]string{
		"a plan by a mutation":                `"confirm": {"plan": {"body": {"query": "mutation { remove(id: 7) }", "result": "remove"}}}`,
		"a wait by a mutation":                `"wait": {"read": {"body": {"query": "mutation M { retry { id } }", "result": "retry"}}}`,
		"a plan by a query and a mutation":    `"confirm": {"plan": {"body": {"query": "{ plan { title } } mutation { remove }", "result": "plan"}}}`,
		"a plan by a body that is no GraphQL": `"confirm": {"plan": {"path": "/api/remove", "body": {"id": 7}}}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv(instance.TokenEnv, "the-bearer")
			f := instanceOf(t, document(platform("catalog", "/api/manage", `{"name": "x", "summary": "", "method": "POST", "path": "/query", `+read+`}`)))
			f.fallback = func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{"data": {}}`) }
			piped(t, "")
			code, out, errs := f.zae(t, "catalog", "x", "--yes")
			if code != exitcode.Failed || !strings.Contains(errs, "that is neither a GET nor a GraphQL query, and a read changes nothing; nothing was sent") || out != "" {
				t.Errorf("want exit 1 and the line for it, got %d %q %q", code, out, errs)
			}
			f.nothingSent(t)
		})
	}
	// A plan by a query is read.
	t.Setenv(instance.TokenEnv, "the-bearer")
	f := instanceOf(t, document(platform("catalog", "/api/manage", `{"name": "x", "summary": "", "method": "POST", "path": "/query",
	  "body": {"query": "mutation { remove(id: 7) }", "result": "remove"},
	  "confirm": {"plan": {"body": {"query": "query { plan(id: 7) { title } }", "result": "plan"}}}}`)))
	var bodies []string
	f.on("POST /api/manage/query", func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		bodies = append(bodies, string(b))
		fmt.Fprint(w, `{"data": {"plan": {"title": "An Invented Title"}, "remove": true}}`)
	})
	piped(t, "")
	if code, out, errs := f.zae(t, "catalog", "x", "--yes"); code != exitcode.OK || !strings.Contains(out, "An Invented Title") {
		t.Errorf("a plan by a GraphQL query is read and shown: %d %q %q", code, out, errs)
	}
	if len(bodies) != 2 || !strings.Contains(bodies[0], "query { plan") || !strings.Contains(bodies[1], "mutation { remove") {
		t.Errorf("the plan's query, then the command's own call, once each: %v", bodies)
	}
}

// R.C23, a hostile case: a service called by a word zae keeps for a command
// of its own is not offered, whichever document names it: a portal-api older
// than the rules leaves none of them out, and `zae require login` must not
// say the instance offers what `zae login` would never run.
func TestRC23AServiceCalledByAWordZaeKeepsIsNotOffered(t *testing.T) {
	for _, word := range []string{"login", "logout", "whoami", "doctor", "discover", "require", "addon", "platform", "setup", "debug", "version", "help", "backup", "machine"} {
		for name, doc := range map[string]string{
			"a document of version 1": `{"capabilityVersion": 1, "services": [{"service": "` + word + `", "kind": "addon", "commands": [{"name": "x", "summary": "", "method": "GET", "path": "/api/x"}]}]}`,
			"a document of version 2": document(addon(word, `{"name": "x", "summary": "", "method": "GET", "path": "/api/x"}`)),
		} {
			f := instanceOf(t, doc)
			for _, spec := range []string{word, word + ".x"} {
				code, out, errs := capture(t, func() int { return Require([]string{spec, "--url", f.URL}) })
				if code != exitcode.NotOffered || out != "" || !strings.Contains(errs, "is a word zae keeps for commands of its own") {
					t.Errorf("%s: require %s = %d %q, want 3 and the line for a word zae keeps", name, spec, code, errs)
				}
			}
			if code, _, _ := f.zae(t, word, "x"); code != exitcode.NotOffered {
				t.Errorf("%s: zae %s x through the declared surface = %d, want 3", name, word, code)
			}
			f.nothingSent(t)
		}
	}
}
