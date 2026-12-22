package auth

import (
	"strings"
	"testing"

	"github.com/zaentrum/zae/internal/exitcode"
	"github.com/zaentrum/zae/internal/idptest"
)

func TestWhoamiAfterAFailedRenewal(t *testing.T) {
	const base = "http://127.0.0.1:1"
	for how, want := range map[string]struct {
		code int
		says string
	}{
		idptest.NoAnswer: {exitcode.Undetermined, "no answer from its identity provider"},
		idptest.Refusal:  {exitcode.Forbidden, "session expired — run: zae login --url " + base},
	} {
		idp := idptest.New(t)
		idp.SignIn(t, base)
		idp.ComesUp(t, base, how, 1)
		code, out, errs := run(t, func() int { return Whoami([]string{"--url", base}) })
		if code != want.code || !strings.Contains(errs, want.says) {
			t.Errorf("%s: want %d, got %d %q", how, want.code, code, errs)
		}
		if how == idptest.NoAnswer && strings.Contains(out+errs, "forbidden") {
			t.Errorf("nothing was refused: %q", errs)
		}
	}
}
