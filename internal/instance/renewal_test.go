package instance

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/zaentrum/zae/internal/creds"
	"github.com/zaentrum/zae/internal/oidc"
)

// expiredSession stores a session that has to be renewed at issuer.
func expiredSession(t *testing.T, issuer string) string {
	t.Helper()
	isolate(t)
	const base = "https://media.example.org"
	if err := creds.Put(base, creds.Entry{Issuer: issuer, ClientID: "zae",
		AccessToken: "stale", RefreshToken: "refresh-1", Expiry: time.Now().Add(-time.Minute)}); err != nil {
		t.Fatal(err)
	}
	return base
}

// unanswered checks that a renewal at issuer failed for want of an answer.
func unanswered(t *testing.T, issuer string) {
	t.Helper()
	base := expiredSession(t, issuer)
	_, err := Token(context.Background(), base)
	var none *oidc.NoAnswerError
	if !errors.As(err, &none) || errors.Is(err, ErrSessionExpired) {
		t.Fatalf("want no answer and a session not called expired, got %v", err)
	}
	if strings.Contains(err.Error(), "zae login") {
		t.Errorf("signing in again is no help: %q", err)
	}
	if e, _, _ := creds.Get(base); e.RefreshToken != "refresh-1" {
		t.Errorf("the session is kept: %+v", e)
	}
}

func TestARenewalThatTimesOutGotNoAnswer(t *testing.T) {
	was := renewTimeout
	renewTimeout = 50 * time.Millisecond
	t.Cleanup(func() { renewTimeout = was })
	for name, hangsAt := range map[string]string{"metadata": ".well-known", "token": "/token"} {
		t.Run(name, func(t *testing.T) {
			release := make(chan struct{})
			var srv *httptest.Server
			srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.Contains(r.URL.Path, hangsAt) {
					<-release
					return
				}
				fmt.Fprintf(w, `{"device_authorization_endpoint":%q,"token_endpoint":%q}`, srv.URL+"/device", srv.URL+"/token")
			}))
			// Last in, first out: the handler is let go before the server waits
			// for it.
			t.Cleanup(srv.Close)
			t.Cleanup(func() { close(release) })
			unanswered(t, srv.URL)
		})
	}
}

func TestARenewalWithNoServerGotNoAnswer(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	srv.Close()
	unanswered(t, srv.URL)
}

// Only a 5xx is the provider failing: any other status it answered with is an
// answer, and the renewal failed as it did before.
func TestARenewalAnsweredWithAnotherStatusIsExpired(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(srv.Close)
	base := expiredSession(t, srv.URL)
	if _, err := Token(context.Background(), base); !errors.Is(err, ErrSessionExpired) {
		t.Fatalf("want a session-expired error, got %v", err)
	}
}
