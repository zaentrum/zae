package platform

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestARefusalPrintsItsSentence(t *testing.T) {
	refused := func(body string) string {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
			io.WriteString(w, body)
		}))
		defer srv.Close()
		_, _, err := newClient(srv.URL).console(context.Background())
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
	// Nothing an instance says drives the terminal: as a sentence, as a case
	// and as plain text.
	for _, body := range []string{
		`{"error":"case_code","message":"a\u001b]0;owned\u0007b\rc"}`,
		`{"error":"a\u001b]0;owned\u0007b\rc"}`,
		"a\x1b]0;owned\x07b\rc",
	} {
		if msg := refused(body); !strings.HasSuffix(msg, ": a?]0;owned?b?c") {
			t.Errorf("control characters of %q are not taken out: %q", body, msg)
		}
	}
}
