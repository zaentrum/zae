// Package idptest is the identity provider behind a stored session, for the
// tests of the commands that send one: it renews, until a test has it give no
// answer or refuse.
package idptest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/zaentrum/zae/internal/creds"
	"github.com/zaentrum/zae/internal/instance"
)

// The ways a renewal fails.
const (
	// NoAnswer is a 503: nothing was refused.
	NoAnswer = "no answer"
	// Refusal is invalid_grant: the session ended.
	Refusal = "refusal"
)

// Provider is the identity provider.
type Provider struct {
	url string

	mu       sync.Mutex
	how      string
	failures int
}

// New starts a provider.
func New(t *testing.T) *Provider {
	t.Helper()
	p := &Provider{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.mu.Lock()
		defer p.mu.Unlock()
		how := ""
		if p.failures > 0 {
			how = p.how
		}
		token := r.URL.Path == "/token"
		switch {
		case how == NoAnswer:
			p.failures--
			http.Error(w, "Application is not available", http.StatusServiceUnavailable)
		case !token:
			_ = json.NewEncoder(w).Encode(map[string]string{"issuer": p.url,
				"device_authorization_endpoint": p.url + "/device", "token_endpoint": p.url + "/token"})
		case how == Refusal:
			p.failures--
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprint(w, `{"error":"invalid_grant","error_description":"Session not active"}`)
		default:
			fmt.Fprint(w, `{"access_token":"renewed","refresh_token":"r","expires_in":3600}`)
		}
	}))
	t.Cleanup(srv.Close)
	p.url = srv.URL
	return p
}

// SignIn stores a session for base as zae login does, valid for an hour, in a
// credentials file of the test's own.
func (p *Provider) SignIn(t *testing.T, base string) {
	t.Helper()
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv(instance.TokenEnv, "")
	p.store(t, base, time.Now().Add(time.Hour))
}

// ComesUp puts the session up for renewal, and has the next n requests of a
// renewal fail so.
func (p *Provider) ComesUp(t *testing.T, base, how string, n int) {
	p.mu.Lock()
	p.how, p.failures = how, n
	p.mu.Unlock()
	p.store(t, base, time.Now().Add(-time.Minute))
}

func (p *Provider) store(t *testing.T, base string, expiry time.Time) {
	if err := creds.Put(base, creds.Entry{Issuer: p.url, ClientID: "zae",
		AccessToken: "first", RefreshToken: "r", Expiry: expiry}); err != nil {
		t.Error(err)
	}
}
