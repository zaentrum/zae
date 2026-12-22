package addon

import (
	"strings"
	"testing"

	"github.com/zaentrum/zae/internal/exitcode"
	"github.com/zaentrum/zae/internal/idptest"
)

func TestARenewalWithNoAnswerIsNotForbidden(t *testing.T) {
	_, srv := newPortal(t)
	idp := idptest.New(t)
	idp.SignIn(t, srv.URL)
	idp.ComesUp(t, srv.URL, idptest.NoAnswer, 1)
	code, out, errs := run(t, "", false, "list", "--url", srv.URL)
	if code != exitcode.Undetermined || !strings.Contains(errs, "no answer from its identity provider") || strings.Contains(out+errs, "forbidden") {
		t.Errorf("want 4 and nothing refused, got %d %q", code, errs)
	}
}

func TestARefusedRenewalSaysToSignInAgain(t *testing.T) {
	_, srv := newPortal(t)
	idp := idptest.New(t)
	idp.SignIn(t, srv.URL)
	idp.ComesUp(t, srv.URL, idptest.Refusal, 1)
	code, _, errs := run(t, "", false, "list", "--url", srv.URL)
	if code != exitcode.Forbidden || !strings.Contains(errs, "session expired — run: zae login --url "+srv.URL) {
		t.Errorf("want 5 and sign in again, got %d %q", code, errs)
	}
}

// Both waits of an add, for the plan and for Ready, go on.
func TestWaitsGoOnPastARenewalWithoutAnAnswer(t *testing.T) {
	for name, wanted := range map[string]func(*fakeAddon) bool{
		"for the plan": func(f *fakeAddon) bool { return f.suspend },
		"for Ready":    func(f *fakeAddon) bool { return !f.suspend },
	} {
		t.Run(name, func(t *testing.T) {
			p, srv := newPortal(t)
			p.stepsToPlan, p.stepsToReady = 3, 3
			idp := idptest.New(t)
			idp.SignIn(t, srv.URL)
			failed := false
			p.onGet = func(f *fakeAddon, n int) {
				if !failed && wanted(f) {
					failed = true
					idp.ComesUp(t, srv.URL, idptest.NoAnswer, 3)
				}
			}
			code, out, errs := run(t, "", false, "add", "oci://ghcr.io/example/charts/example:1.2.0", "--url", srv.URL,
				"--set-secret", "database.password=x", "--yes", "--wait")
			if code != exitcode.OK || !failed || !strings.Contains(out, "is Ready and registered") {
				t.Errorf("want 0, got %d\n%s\n%s", code, out, errs)
			}
		})
	}
}
