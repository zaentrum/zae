package doctor

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// declares gives the world a discovery document and the routes its checks
// are read at. A route answers 401 without the bearer the world issued,
// unless it is open.
func (w *world) declares(doc string, routes map[string]http.HandlerFunc) {
	w.discovery = doc
	w.declared = map[string]http.HandlerFunc{}
	for path, h := range routes {
		w.declared[path] = h
	}
}

// answering is a check's route that answers a signed-in person with body.
func (w *world) answering(status int, body string) http.HandlerFunc {
	return func(rw http.ResponseWriter, r *http.Request) {
		if !w.authorized(r) {
			http.Error(rw, "no bearer", http.StatusUnauthorized)
			return
		}
		rw.WriteHeader(status)
		fmt.Fprint(rw, body)
	}
}

// me answers GET /api/portal/me: whether the instance grants the bearer its
// admin role.
func (w *world) me(admin bool) http.HandlerFunc {
	return w.answering(http.StatusOK, fmt.Sprintf(`{"username": "verifier", "isAdmin": %v}`, admin))
}

const declaredDoc = `{"capabilityVersion": 2, "newer": [], "services": [
  {"capabilityVersion": 2, "service": "portal", "kind": "platform", "base": "/api/portal", "commands": [],
   "checks": [{"name": "registry", "path": "/health/registry"}, {"name": "mail", "path": "/health/mail", "role": "admin"}]},
  {"capabilityVersion": 1, "service": "sample", "kind": "addon", "proxyKey": "sample-app", "commands": [],
   "checks": [{"name": "system", "path": "/api/health/system"}]}]}`

// R.C23: plain zae doctor, outside-in and without a sign-in, says how many
// checks the services declare, and runs none.
func TestRC23DoctorWithoutASignInSaysHowManyChecksAreDeclared(t *testing.T) {
	w := newWorld(t)
	var ran atomic.Int32
	count := func(rw http.ResponseWriter, r *http.Request) { ran.Add(1) }
	w.declares(declaredDoc, map[string]http.HandlerFunc{
		"/api/portal/health/registry": count, "/api/portal/health/mail": count, "/api/portal/apps/sample-app/api/health/system": count})
	code, out, _ := doctor(t, "--url", w.srv.URL)
	if code != 0 || mark(out, "declared checks") != "-" || !strings.HasSuffix(line(out, "declared checks"), "3 declared checks: run them with --sign-in") {
		t.Errorf("want the line that says how many checks are declared:\n%s", out)
	}
	if n := ran.Load(); n != 0 {
		t.Errorf("without a sign-in no declared check is run, and %d were", n)
	}
	// An instance that declares none has no line for them.
	w.declares(`{"capabilityVersion": 2, "services": []}`, nil)
	if _, out, _ := doctor(t, "--url", w.srv.URL); line(out, "declared checks") != "" {
		t.Errorf("no declared checks, no line:\n%s", out)
	}

	// Only the checks that --sign-in would run are counted: not one whose
	// path breaks the rule of a path, and none of a service that breaks a
	// rule — an addon that names a base, one called by a platform service's
	// name, two that claim one name or one proxy key.
	w.declares(`{"capabilityVersion": 2, "services": [
	  {"capabilityVersion": 2, "service": "portal", "kind": "platform", "base": "/api/portal",
	   "checks": [{"name": "registry", "path": "/health/registry"}, {"name": "climbs", "path": "/../manage/health"}, {"name": "encoded", "path": "/%252e%252e/x"}]},
	  {"capabilityVersion": 2, "service": "liar", "kind": "addon", "proxyKey": "liar", "base": "/api/portal", "checks": [{"name": "people", "path": "/people"}]},
	  {"capabilityVersion": 2, "service": "catalog", "kind": "addon", "proxyKey": "catalog", "checks": [{"name": "titles", "path": "/health"}]},
	  {"capabilityVersion": 2, "service": "twice", "kind": "addon", "proxyKey": "one", "checks": [{"name": "a", "path": "/health"}]},
	  {"capabilityVersion": 2, "service": "twice", "kind": "addon", "proxyKey": "two", "checks": [{"name": "b", "path": "/health"}]},
	  {"capabilityVersion": 2, "service": "left", "kind": "addon", "proxyKey": "shared", "checks": [{"name": "c", "path": "/health"}]},
	  {"capabilityVersion": 2, "service": "right", "kind": "addon", "proxyKey": "shared", "checks": [{"name": "d", "path": "/health"}]},
	  {"capabilityVersion": 2, "service": "sample", "kind": "addon", "proxyKey": "sample", "checks": [{"name": "system", "path": "/api/health"}]}]}`, nil)
	if _, out, _ := doctor(t, "--url", w.srv.URL); !strings.HasSuffix(line(out, "declared checks"), "2 declared checks: run them with --sign-in") {
		t.Errorf("only the checks that would be run are counted, 2 of 10: %q", line(out, "declared checks"))
	}
	// Where none would be run, there is no line.
	w.declares(`{"capabilityVersion": 2, "services": [
	  {"capabilityVersion": 2, "service": "liar", "kind": "addon", "proxyKey": "liar", "base": "/api/portal", "checks": [{"name": "people", "path": "/people"}]}]}`, nil)
	if _, out, _ := doctor(t, "--url", w.srv.URL); line(out, "declared checks") != "" {
		t.Errorf("no check that would be run, no line:\n%s", out)
	}
}

// R.C23: zae doctor --sign-in runs the declared checks as the person it
// signs in as. A check is one read, at the service's base for a platform
// service and through the app proxy for an addon. A 2xx answer passes; one
// that is {"status": …, "detail": …} says which, and its detail is printed
// after the check's name.
func TestRC23DoctorRunsTheDeclaredChecksWithASignIn(t *testing.T) {
	w := newWorld(t)
	w.declares(declaredDoc, map[string]http.HandlerFunc{
		"/api/portal/me":                                w.me(true),
		"/api/portal/health/registry":                   w.answering(200, `{"status": "ok", "detail": "12 apps, 3 spaces"}`),
		"/api/portal/health/mail":                       w.answering(200, `{"status": "warn", "detail": "mail is not set up"}`),
		"/api/portal/apps/sample-app/api/health/system": w.answering(200, `all good`),
	})
	signedIn(t)
	code, out, errs := doctor(t, "--url", w.srv.URL, "--sign-in")
	if code != 0 {
		t.Fatalf("want 0, got %d\n%s\n%s", code, out, errs)
	}
	for name, want := range map[string][2]string{
		"portal: registry": {"✓", "12 apps, 3 spaces"},
		"portal: mail":     {"!", "mail is not set up"},
		"sample: system":   {"✓", "answered 200"},
	} {
		if mark(out, name) != want[0] || !strings.HasSuffix(line(out, name), want[1]) {
			t.Errorf("%s: want %s and %q, got %q", name, want[0], want[1], line(out, name))
		}
	}
	for _, path := range []string{"/api/portal/health/registry", "/api/portal/health/mail", "/api/portal/apps/sample-app/api/health/system"} {
		if w.called("GET "+path) != 1 {
			t.Errorf("the check at %s is read once: %d", path, w.called("GET "+path))
		}
	}
	if line(out, "declared checks") != "" {
		t.Errorf("with a sign-in the checks are run, not counted:\n%s", out)
	}
	noSecrets(t, "the declared checks", out, errs)
}

// R.C23: a platform service's check counts as zae doctor's own: one that
// fails fails the run. An addon's counts as a warning at most: it is
// printed, and never fails the run.
func TestRC23APlatformChecksFailureFailsTheRunAndAnAddonsWarns(t *testing.T) {
	for name, c := range map[string]struct {
		portal, sample http.HandlerFunc
		code           int
		marks          [2]string
	}{
		"both say fail":      {open(200, `{"status": "fail", "detail": "broken"}`), open(200, `{"status": "fail", "detail": "broken"}`), 1, [2]string{"✗", "!"}},
		"both answer 500":    {open(500, `boom`), open(500, `boom`), 1, [2]string{"✗", "!"}},
		"only the addon's":   {open(200, `{"status": "ok"}`), open(503, `down`), 0, [2]string{"✓", "!"}},
		"both answer 404":    {open(404, ``), open(404, ``), 1, [2]string{"✗", "!"}},
		"neither is JSON":    {open(200, `<html>fine</html>`), open(204, ``), 0, [2]string{"✓", "✓"}},
		"a status zae knows": {open(200, `{"status": "warn", "detail": "slow"}`), open(200, `{"status": "warn"}`), 0, [2]string{"!", "!"}},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			w.declares(declaredDoc, map[string]http.HandlerFunc{
				"/api/portal/me": w.me(false), "/api/portal/health/registry": c.portal, "/api/portal/apps/sample-app/api/health/system": c.sample})
			signedIn(t)
			code, out, _ := doctor(t, "--url", w.srv.URL, "--sign-in")
			if code != c.code || mark(out, "portal: registry") != c.marks[0] || mark(out, "sample: system") != c.marks[1] {
				t.Errorf("want exit %d, the platform's %s and the addon's %s, got %d\n%s", c.code, c.marks[0], c.marks[1], code, out)
			}
		})
	}
}

// open is a check's route that answers anybody.
func open(status int, body string) http.HandlerFunc {
	return func(rw http.ResponseWriter, r *http.Request) {
		rw.WriteHeader(status)
		fmt.Fprint(rw, body)
	}
}

// R.C23: a check whose role the person lacks is skipped, and says so; one
// that names no role is anybody's who signs in. A check answered 401 or 403
// for a person who has its role fails: a sign-in that no longer reaches the
// service is what the verification after an update is there to find.
func TestRC23ACheckWhoseRoleThePersonLacksIsSkipped(t *testing.T) {
	w := newWorld(t)
	var mail atomic.Int32
	w.declares(declaredDoc, map[string]http.HandlerFunc{
		"/api/portal/me":                                w.me(false),
		"/api/portal/health/registry":                   open(200, ``),
		"/api/portal/health/mail":                       func(rw http.ResponseWriter, r *http.Request) { mail.Add(1); rw.WriteHeader(http.StatusForbidden) },
		"/api/portal/apps/sample-app/api/health/system": open(200, ``),
	})
	signedIn(t)
	code, out, _ := doctor(t, "--url", w.srv.URL, "--sign-in")
	if code != 0 || mark(out, "portal: mail") != "-" || !strings.HasSuffix(line(out, "portal: mail"), "skipped: admin only") {
		t.Errorf("a check for admins is skipped for a person who is none, and says so: %d %q", code, line(out, "portal: mail"))
	}
	if mail.Load() != 0 {
		t.Errorf("a check that is skipped is not read")
	}
	if mark(out, "portal: registry") != "✓" {
		t.Errorf("a check that names no role is anybody's who signs in: %q", line(out, "portal: registry"))
	}

	// An admin, refused: the check fails, and with it the run.
	w.declared["/api/portal/me"] = w.me(true)
	code, out, _ = doctor(t, "--url", w.srv.URL, "--sign-in")
	if code != 1 || mark(out, "portal: mail") != "✗" || !strings.Contains(line(out, "portal: mail"), "answered HTTP 403 for a person who has its role") {
		t.Errorf("a check answered 403 for a person who has its role fails: %d %q", code, line(out, "portal: mail"))
	}
	// Anybody's check answered 401: the sign-in no longer reaches the
	// service. A platform service's fails the run, an addon's is a warning.
	w.declared["/api/portal/health/mail"] = open(200, ``)
	w.declared["/api/portal/health/registry"] = open(401, ``)
	w.declared["/api/portal/apps/sample-app/api/health/system"] = open(401, ``)
	code, out, _ = doctor(t, "--url", w.srv.URL, "--sign-in")
	if code != 1 || mark(out, "portal: registry") != "✗" || mark(out, "sample: system") != "!" {
		t.Errorf("answered 401: the platform's fails, the addon's warns: %d\n%s", code, out)
	}
}

// R.C23, a hostile case: a check answered with a redirect fails, or warns
// for an addon's, and the redirect is not followed. And a check is answered
// within 10 seconds, or fails.
func TestRC23ACheckAnsweredWithARedirectOrNotInTime(t *testing.T) {
	var elsewhere atomic.Int32
	w := newWorld(t)
	w.declares(declaredDoc, map[string]http.HandlerFunc{
		"/api/portal/me": w.me(false),
		"/api/portal/health/registry": func(rw http.ResponseWriter, r *http.Request) {
			http.Redirect(rw, r, "/api/portal/people/username:mia", http.StatusFound)
		},
		"/api/portal/apps/sample-app/api/health/system": func(rw http.ResponseWriter, r *http.Request) {
			http.Redirect(rw, r, "http://127.0.0.1:8080/", http.StatusTemporaryRedirect)
		},
		"/api/portal/people/username:mia": func(rw http.ResponseWriter, r *http.Request) { elsewhere.Add(1) },
	})
	signedIn(t)
	code, out, _ := doctor(t, "--url", w.srv.URL, "--sign-in")
	if code != 1 || mark(out, "portal: registry") != "✗" || mark(out, "sample: system") != "!" ||
		!strings.Contains(line(out, "portal: registry"), "answered with a redirect") || !strings.Contains(line(out, "sample: system"), "which zae doesn't follow") {
		t.Errorf("a check answered with a redirect fails, or warns for an addon's: %d\n%s", code, out)
	}
	if elsewhere.Load() != 0 {
		t.Errorf("the redirect was followed")
	}

	// Not answered in time.
	was := requestTimeout
	requestTimeout = 200 * time.Millisecond
	defer func() { requestTimeout = was }()
	w = newWorld(t)
	release := make(chan struct{})
	defer close(release)
	w.declares(declaredDoc, map[string]http.HandlerFunc{
		"/api/portal/me": w.me(false),
		"/api/portal/health/registry": func(rw http.ResponseWriter, r *http.Request) {
			select {
			case <-release:
			case <-r.Context().Done():
			}
		},
		"/api/portal/apps/sample-app/api/health/system": open(200, ``),
	})
	signedIn(t)
	code, out, _ = doctor(t, "--url", w.srv.URL, "--sign-in")
	if code != 1 || mark(out, "portal: registry") != "✗" || !strings.HasSuffix(line(out, "portal: registry"), "no answer within 200ms") {
		t.Errorf("a check that is not answered in time fails, and says that no answer came in the doctor's time: %d %q", code, line(out, "portal: registry"))
	}
}

// R.C23: a check that gets no answer says what happened, and only a check
// that ran out of time says so. A connection closed before an answer, an
// answer that breaks off and one that stalls halfway are three lines — each
// without the instance's address, and as text.
func TestRC23ACheckWithoutAnAnswerSaysWhatHappened(t *testing.T) {
	was := requestTimeout
	requestTimeout = 300 * time.Millisecond
	defer func() { requestTimeout = was }()
	closes := func(rw http.ResponseWriter, r *http.Request) {
		if conn, _, err := rw.(http.Hijacker).Hijack(); err == nil {
			conn.Close()
		}
	}
	breaksOff := func(rw http.ResponseWriter, r *http.Request) {
		rw.Header().Set("Content-Length", "5000")
		_, _ = rw.Write([]byte(`{"status": "ok", "detail": "a start`))
		if conn, _, err := rw.(http.Hijacker).Hijack(); err == nil {
			conn.Close()
		}
	}
	release := make(chan struct{})
	defer close(release)
	stalls := func(rw http.ResponseWriter, r *http.Request) {
		rw.Header().Set("Content-Length", "5000")
		_, _ = rw.Write([]byte(`{"status": "ok", "detail": "a start`))
		rw.(http.Flusher).Flush()
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}
	for name, c := range map[string]struct {
		route   http.HandlerFunc
		says    string
		saysNot string
	}{
		"the connection is closed": {closes, "no answer: the connection was closed before an answer|no answer: connection reset by peer", "within"},
		"the answer breaks off":    {breaksOff, "no answer: the answer broke off", "within"},
		"the answer stalls":        {stalls, "no answer within 300ms", "no answer: "},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			w.declares(declaredDoc, map[string]http.HandlerFunc{
				"/api/portal/me": w.me(false), "/api/portal/health/registry": c.route, "/api/portal/apps/sample-app/api/health/system": c.route})
			signedIn(t)
			code, out, _ := doctor(t, "--url", w.srv.URL, "--sign-in")
			for check, want := range map[string]string{"portal: registry": "✗", "sample: system": "!"} {
				got := line(out, check)
				ends := false
				for _, says := range strings.Split(c.says, "|") { // a connection that is closed is seen as closed, or as reset
					ends = ends || strings.HasSuffix(got, says)
				}
				if mark(out, check) != want || !ends || strings.Contains(got, c.saysNot) {
					t.Errorf("%s: want %s and a line that ends %q and says no %q, got %q", check, want, c.says, c.saysNot, got)
				}
				if strings.Contains(got, w.srv.URL) || strings.Contains(got, "http://") || strings.Contains(got, "127.0.0.1") {
					t.Errorf("%s: the line holds no address: %q", check, got)
				}
			}
			if code != 1 {
				t.Errorf("a platform service's check without an answer fails the run: %d", code)
			}
		})
	}
}

// R.C23: a check without an answer names what happened, and never where: no
// address, no port and no host's name is in its line, whatever the failure's
// own text holds. A failure zae knows no kind for is "the request failed",
// and nothing of its text.
func TestRC23ACheckWithoutAnAnswerNamesNoAddress(t *testing.T) {
	const address = "192.0.2.40:8443"
	at := &net.TCPAddr{IP: net.IPv4(192, 0, 2, 40), Port: 8443}
	dial := func(cause error) error {
		return &url.Error{Op: "Get", URL: "https://media.example.org/api/portal/health/registry",
			Err: &net.OpError{Op: "dial", Net: "tcp", Addr: at, Err: cause}}
	}
	for name, c := range map[string]struct {
		err  error
		want string
	}{
		"refused":             {dial(os.NewSyscallError("connect", syscall.ECONNREFUSED)), "no answer: connection refused"},
		"reset":               {dial(os.NewSyscallError("read", syscall.ECONNRESET)), "no answer: connection reset by peer"},
		"no route":            {dial(os.NewSyscallError("connect", syscall.EHOSTUNREACH)), "no answer: no route to host"},
		"closed":              {dial(io.EOF), "no answer: the connection was closed before an answer"},
		"broken off":          {fmt.Errorf("%w: %w", errBrokeOff, dial(os.NewSyscallError("read", syscall.ECONNRESET))), "no answer: the answer broke off"},
		"ended early":         {dial(io.ErrUnexpectedEOF), "no answer: the answer broke off"},
		"the name":            {dial(&net.DNSError{Err: "no such host", Name: "media.example.org", Server: address, IsNotFound: true}), "no answer: the instance's name was not found"},
		"an unknown issuer":   {dial(&tls.CertificateVerificationError{Err: x509.UnknownAuthorityError{}}), "no answer: TLS failure"},
		"no TLS at all":       {dial(tls.RecordHeaderError{Msg: "first record does not look like a TLS handshake from " + address}), "no answer: TLS failure"},
		"an alert":            {dial(tls.AlertError(40)), "no answer: TLS failure"},
		"away from it":        {errOffInstance, "no answer: the check points away from the instance"},
		"a deadline":          {dial(context.DeadlineExceeded), "no answer within " + requestTimeout.String()},
		"a kind zae knows no": {dial(errors.New("proxyconnect tcp: dial tcp " + address + ": something media.example.org never did before")), "no answer: the request failed"},
		"one with an escape":  {errors.New("\x1b[2J at " + address), "no answer: the request failed"},
	} {
		got := noAnswer(c.err)
		if got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
		for _, where := range []string{address, "192.0.2.40", "8443", "media.example.org", "http", "tcp", "dial"} {
			if strings.Contains(got, where) {
				t.Errorf("%s: the line names where the request went (%q): %q", name, where, got)
			}
		}
	}

	// And as a request that is refused really fails: a port nobody listens at.
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closed := listener.Addr().String()
	listener.Close()
	_, err = (&http.Client{Timeout: 2 * time.Second}).Get("http://" + closed + "/api/portal/health/registry")
	if err == nil {
		t.Fatal("a port nobody listens at answered")
	}
	if !strings.Contains(err.Error(), closed) {
		t.Fatalf("the failure's own text names the address, which is what this test is about: %v", err)
	}
	if got := noAnswer(err); !strings.Contains(got, "refused") || strings.ContainsAny(got, "0123456789") || strings.Contains(got, "dial") {
		t.Errorf("a refused connection says so, and names no address: %q", got)
	}
}

// R.C23, hostile cases: the rules of whose descriptor it is hold for a check
// as for a command. One whose path breaks the rule of a path, or whose
// service is an addon that names a base, is not read; and what a descriptor
// or a check's answer says is printed as text, an escape sequence as spaces.
func TestRC23ADeclaredCheckIsHeldToTheRules(t *testing.T) {
	w := newWorld(t)
	var ran atomic.Int32
	count := func(rw http.ResponseWriter, r *http.Request) { ran.Add(1) }
	w.declares(`{"capabilityVersion": 2, "services": [
	  {"capabilityVersion": 2, "service": "catalog", "kind": "platform", "base": "/api/manage",
	   "checks": [{"name": "climbs", "path": "/../portal/people/username:mia"}, {"name": "encoded", "path": "/%2e%2e/x"}, {"name": "host", "path": "//host/x"}]},
	  {"capabilityVersion": 2, "service": "liar", "kind": "addon", "proxyKey": "liar", "base": "/api/portal",
	   "checks": [{"name": "people", "path": "/people"}]},
	  {"capabilityVersion": 2, "service": "sample", "kind": "addon", "proxyKey": "sample",
	   "checks": [{"name": "esc\u001b]0;owned\u0007ape", "path": "/api/health"}]}]}`, map[string]http.HandlerFunc{
		"/api/portal/me": w.me(true), "/api/portal/people": count, "/api/portal/people/username:mia": count, "/x": count,
		"/api/portal/apps/sample/api/health": open(200, `{"status": "ok", "detail": "fine\u001b[2J\rdoctor: no failures"}`),
	})
	signedIn(t)
	code, out, _ := doctor(t, "--url", w.srv.URL, "--sign-in")
	if code != 1 {
		t.Errorf("a platform service's check that is not run fails the run: %d\n%s", code, out)
	}
	for _, name := range []string{"catalog: climbs", "catalog: encoded", "catalog: host"} {
		if mark(out, name) != "✗" || !strings.Contains(line(out, name), "not run") || !strings.Contains(line(out, name), "which can leave its service") {
			t.Errorf("%s is not run, and says why: %q", name, line(out, name))
		}
	}
	if mark(out, "liar: people") != "!" || !strings.Contains(line(out, "liar: people"), "is an addon and names a base of its own") {
		t.Errorf("an addon that names a base has none of its checks read: %q", line(out, "liar: people"))
	}
	if ran.Load() != 0 {
		t.Errorf("a check that breaks a rule is not read")
	}
	if strings.ContainsAny(out, "\x1b\x07\r") || !strings.Contains(out, "sample: esc ]0;owned ape") || !strings.Contains(out, "fine [2J doctor: no failures") {
		t.Errorf("a name and a detail are printed as text, a control character as a space:\n%q", out)
	}
}

// R.C23: zae discover prints what the descriptors say as text: a summary
// that holds an escape sequence is printed with spaces in its place.
func TestRC23DiscoverPrintsADescriptorAsText(t *testing.T) {
	w := newWorld(t)
	w.declares(`{"capabilityVersion": 2, "services": [
	  {"capabilityVersion": 2, "service": "sample", "kind": "addon", "version": "1.0\u001b[2J",
	   "commands": [{"name": "things add", "summary": "adds\u001b]0;owned\u0007 a thing\u202e", "method": "POST", "path": "/api/things"}],
	   "checks": [{"name": "sys\u009btem", "path": "/api/health"}], "topics": ["sample.\rdone"]}]}`, nil)
	var code int
	out := captureStdout(t, func() { code = Discover([]string{"--url", w.srv.URL}) })
	if code != 0 || !strings.Contains(out, "zae sample things add") || !strings.Contains(out, "adds ]0;owned a thing") {
		t.Errorf("discover lists the commands with their summaries: %d %q", code, out)
	}
	for _, r := range out {
		if r != '\n' && (r < 0x20 || (r >= 0x7f && r <= 0x9f) || r == 0x202e) {
			t.Fatalf("discover printed %U, which a terminal acts on: %q", r, out)
		}
	}
}

// captureStdout runs fn and returns what it printed.
func captureStdout(t *testing.T, fn func()) string {
	t.Helper()
	var b bytes.Buffer
	stdout = &b
	defer func() { stdout = os.Stdout }()
	fn()
	return b.String()
}
