package addon

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestARefusalPrintsItsSentence(t *testing.T) {
	refusing := func(body string) string {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
			io.WriteString(w, body)
		}))
		t.Cleanup(srv.Close)
		return srv.URL
	}
	_, _, errs := run(t, "", false, "list", "--url", refusing(`{"error":"case_code","message":"The sentence of the refusal."}`))
	if !strings.Contains(errs, "The sentence of the refusal.") || strings.Contains(errs, "case_code") {
		t.Errorf("want the sentence, got %q", errs)
	}
	if _, _, errs = run(t, "", false, "list", "--url", refusing(`{"error":"case_code"}`)); !strings.HasSuffix(errs, ": case_code\n") {
		t.Errorf("without a sentence, the case: %q", errs)
	}
}
