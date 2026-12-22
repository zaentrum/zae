package setup

import (
	"strings"
	"testing"

	"github.com/zaentrum/zae/internal/exitcode"
	"github.com/zaentrum/zae/internal/idptest"
)

func TestARenewalWithNoAnswerIsNotForbidden(t *testing.T) {
	_, srv := newPortal(t, freshBox())
	idp := idptest.New(t)
	idp.SignIn(t, srv.URL)
	idp.ComesUp(t, srv.URL, idptest.NoAnswer, 1)
	code, out, errs := run(t, "--url", srv.URL)
	if code != exitcode.Undetermined || !strings.Contains(errs, "no answer from its identity provider") || strings.Contains(out+errs, "forbidden") {
		t.Errorf("want 4 and nothing refused, got %d %q", code, errs)
	}
}

func TestARefusedRenewalSaysToSignInAgain(t *testing.T) {
	_, srv := newPortal(t, freshBox())
	idp := idptest.New(t)
	idp.SignIn(t, srv.URL)
	idp.ComesUp(t, srv.URL, idptest.Refusal, 1)
	code, _, errs := run(t, "--url", srv.URL)
	if code != exitcode.Forbidden || !strings.Contains(errs, "session expired — run: zae login --url "+srv.URL) {
		t.Errorf("want 5 and sign in again, got %d %q", code, errs)
	}
}
