package debug

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/zaentrum/zae/internal/exitcode"
	"github.com/zaentrum/zae/internal/idptest"
)

func TestARefusalPrintsItsSentence(t *testing.T) {
	refused := func(body string) string {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
			io.WriteString(w, body)
		}))
		defer srv.Close()
		_, err := newClient(srv.URL, time.Second).get(context.Background(), "list pods", podsPath, logLimit)
		if err == nil {
			t.Fatal("want a failure")
		}
		return err.Error()
	}
	if msg := refused(`{"error":"case_code","message":"The sentence of the refusal."}`); !strings.HasSuffix(msg, ": The sentence of the refusal.") || strings.Contains(msg, "case_code") {
		t.Errorf("want the sentence, got %q", msg)
	}
	if msg := refused(`{"error":"case_code"}`); !strings.HasSuffix(msg, ": case_code") {
		t.Errorf("without a sentence, the case: %q", msg)
	}
}

func TestARefusedRenewalSaysToSignInAgain(t *testing.T) {
	_, srv := newPortal(t)
	idp := idptest.New(t)
	idp.SignIn(t, srv.URL)
	idp.ComesUp(t, srv.URL, idptest.Refusal, 1)
	code, _, errs := run(t, "events", "--url", srv.URL)
	if code != exitcode.Forbidden || !strings.Contains(errs, "session expired — run: zae login --url "+srv.URL) {
		t.Errorf("want 5 and sign in again, got %d %q", code, errs)
	}
}
