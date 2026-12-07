package doctor

import (
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
)

// notAnsweredDoc is declaredDoc with the catalog named as a platform service
// that did not answer (R.C28), for why.
func notAnsweredDoc(why string) string {
	return strings.Replace(declaredDoc, `"services": [`,
		`"services": [{"service": "catalog", "kind": "platform", "answered": false, "why": "`+why+`"},`, 1)
}

// R.C28: where the document names a platform service as not answered, zae
// doctor --sign-in prints its line and fails the run, as for a platform
// service's check that fails: its checks could not run. So the verification
// after an update never passes without the checks of a platform service
// that is down. The checks of the other services run as before.
func TestRC28DoctorWithASignInFailsForAPlatformServiceThatDidNotAnswer(t *testing.T) {
	for why, want := range map[string]string{
		"no answer": "catalog: did not answer, so its declared checks did not run",
		"left out":  "catalog: its descriptor was left out, so its declared checks did not run",
	} {
		t.Run(why, func(t *testing.T) {
			w := newWorld(t)
			w.declares(notAnsweredDoc(why), map[string]http.HandlerFunc{
				"/api/portal/me":                                w.me(true),
				"/api/portal/health/registry":                   w.answering(200, `{"status": "ok"}`),
				"/api/portal/health/mail":                       w.answering(200, `{"status": "ok"}`),
				"/api/portal/apps/sample-app/api/health/system": w.answering(200, `{"status": "ok"}`),
			})
			signedIn(t)
			code, out, _ := doctor(t, "--url", w.srv.URL, "--sign-in")
			if code != 1 || mark(out, "declared checks") != "✗" || !strings.HasSuffix(line(out, "declared checks"), want) {
				t.Errorf("want exit 1 and ✗ %q, got %d\n%s", want, code, out)
			}
			for _, name := range []string{"portal: registry", "portal: mail", "sample: system"} {
				if mark(out, name) != "✓" {
					t.Errorf("the other checks run: %q", line(out, name))
				}
			}
		})
	}

	// A portal-api of today names no answered key, and leaves a platform
	// service that did not answer out: the run passes, as before.
	w := newWorld(t)
	w.declares(declaredDoc, map[string]http.HandlerFunc{
		"/api/portal/me":                                w.me(true),
		"/api/portal/health/registry":                   w.answering(200, `{"status": "ok"}`),
		"/api/portal/health/mail":                       w.answering(200, `{"status": "ok"}`),
		"/api/portal/apps/sample-app/api/health/system": w.answering(200, `{"status": "ok"}`),
	})
	signedIn(t)
	if code, out, _ := doctor(t, "--url", w.srv.URL, "--sign-in"); code != 0 || line(out, "declared checks") != "" {
		t.Errorf("a document without answered is read as before: %d\n%s", code, out)
	}
}

// R.C28: plain zae doctor, without a sign-in, prints the line too, and runs
// no check: a warning, as it runs none of the others either.
func TestRC28PlainDoctorSaysAPlatformServiceDidNotAnswer(t *testing.T) {
	w := newWorld(t)
	var ran atomic.Int32
	count := func(rw http.ResponseWriter, r *http.Request) { ran.Add(1) }
	w.declares(notAnsweredDoc("no answer"), map[string]http.HandlerFunc{
		"/api/portal/health/registry": count, "/api/portal/health/mail": count, "/api/portal/apps/sample-app/api/health/system": count})
	code, out, _ := doctor(t, "--url", w.srv.URL)
	if code != 0 || !strings.Contains(out, "! declared checks") || !strings.Contains(out, "catalog: did not answer, so its declared checks did not run") {
		t.Errorf("want the line, as a warning, and exit 0:\n%s", out)
	}
	if !strings.Contains(out, "3 declared checks: run them with --sign-in") {
		t.Errorf("the others' checks are counted as before:\n%s", out)
	}
	if n := ran.Load(); n != 0 {
		t.Errorf("without a sign-in no check is run, and %d were", n)
	}
}

// R.C28: zae discover names a platform service that did not answer, and
// says so, with nothing it declares.
func TestRC28DiscoverNamesAPlatformServiceThatDidNotAnswer(t *testing.T) {
	w := newWorld(t)
	for why, want := range map[string]string{
		"no answer": "catalog (platform)\n  did not answer the platform, so its commands can't run now\n",
		"left out":  "catalog (platform)\n  the platform left its descriptor out, so its commands can't run; portal-api's log says why\n",
	} {
		w.declares(notAnsweredDoc(why), nil)
		var code int
		out := captureStdout(t, func() { code = Discover([]string{"--url", w.srv.URL}) })
		if code != 0 || !strings.Contains(out, want) || !strings.Contains(out, "check: registry") {
			t.Errorf("%s: discover names it and says so: %d %q", why, code, out)
		}
	}
}

// R.C28: the doctor's line of capability discovery counts the services that
// declare capabilities: not a platform service the document names as not
// answered, which declares nothing now and has a line of its own.
func TestRC28DiscoveryCountsNoServiceNamedAsNotAnswered(t *testing.T) {
	w := newWorld(t)
	base, err := url.Parse(w.srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	for doc, want := range map[string]string{
		notAnsweredDoc("no answer"): "2 service(s) declare capabilities (schema v2)",
		notAnsweredDoc("left out"):  "2 service(s) declare capabilities (schema v2)",
		declaredDoc:                 "2 service(s) declare capabilities (schema v2)",
	} {
		w.declares(doc, nil)
		if r := checkDiscovery(base); r.Status != OK || r.Detail != want {
			t.Errorf("want %q, got %v %q", want, r.Status, r.Detail)
		}
	}
}
