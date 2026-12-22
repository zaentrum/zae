package debug

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zaentrum/zae/internal/creds"
	"github.com/zaentrum/zae/internal/exitcode"
)

// provider is the identity provider behind a stored session: it renews, until
// a test has it fail the next renewals in one way.
type provider struct {
	url string

	mu       sync.Mutex
	failures int
	how      string
	renewals int
}

// The ways a renewal gets no answer, and the one way it is refused.
const (
	noConnection   = "no connection"
	metadata503    = "503 from the metadata"
	token500       = "500 from the token endpoint"
	brokenOffToken = "an answer that breaks off"
	refusedGrant   = "invalid_grant"
)

func newProvider(t *testing.T) *provider {
	t.Helper()
	p := &provider{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.mu.Lock()
		defer p.mu.Unlock()
		token := r.URL.Path == "/token"
		how := ""
		if p.failures > 0 {
			how = p.how
		}
		switch {
		case how == noConnection:
			p.failures--
			panic(http.ErrAbortHandler)
		case how == metadata503 && !token:
			p.failures--
			http.Error(w, "Application is not available", http.StatusServiceUnavailable)
		case !token:
			writeJSON(w, map[string]string{"issuer": p.url,
				"device_authorization_endpoint": p.url + "/device", "token_endpoint": p.url + "/token"})
		case how == token500:
			p.failures--
			w.WriteHeader(http.StatusInternalServerError)
			fmt.Fprint(w, `{"error":"server_error"}`)
		case how == brokenOffToken:
			p.failures--
			w.Header().Set("Content-Length", "500")
			fmt.Fprint(w, `{"access_token":"`)
		case how == refusedGrant:
			p.failures--
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprint(w, `{"error":"invalid_grant","error_description":"Session not active"}`)
		default:
			p.renewals++
			_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "renewed", "refresh_token": "r", "expires_in": 3600})
		}
	}))
	t.Cleanup(srv.Close)
	p.url = srv.URL
	return p
}

// signedIn stores a session for base as zae login does, valid for an hour.
func signedIn(t *testing.T, p *provider, base string) {
	t.Helper()
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	storeSession(t, p, base, time.Now().Add(time.Hour))
}

func storeSession(t *testing.T, p *provider, base string, expiry time.Time) {
	if err := creds.Put(base, creds.Entry{Issuer: p.url, ClientID: "zae",
		AccessToken: "first", RefreshToken: "r", Expiry: expiry}); err != nil {
		t.Error(err)
	}
}

// comesUp puts the session up for renewal, and has the next n renewals fail.
func (p *provider) comesUp(t *testing.T, base, how string, n int) {
	p.mu.Lock()
	p.how, p.failures = how, n
	p.mu.Unlock()
	storeSession(t, p, base, time.Now().Add(-time.Minute))
}

var unanswered = []string{noConnection, metadata503, token500, brokenOffToken}

func TestEventsFollowGoesOnPastARenewalWithoutAnAnswer(t *testing.T) {
	for _, how := range unanswered {
		t.Run(how, func(t *testing.T) {
			p, srv := newPortal(t)
			idp := newProvider(t)
			signedIn(t, idp, srv.URL)
			p.onEvents = func(p *fakePortal, n int) {
				switch n {
				case 1:
					p.events = tapAnswer(busEvent(1, 1))
					idp.comesUp(t, srv.URL, how, 3)
				case 2:
					p.events = tapAnswer(busEvent(2, 2), busEvent(1, 1))
				default:
					interrupt()
				}
			}
			code, out, errs := run(t, "events", "--url", srv.URL, "--follow")
			if code != 130 {
				t.Fatalf("Ctrl-C ends the follow: want 130, got %d\n%s\n%s", code, out, errs)
			}
			if !strings.Contains(out, "item-2") {
				t.Errorf("the follow reads again once the renewal works:\n%s\n%s", out, errs)
			}
			if strings.Count(errs, "still following") != 1 || !strings.Contains(errs, "no answer from its identity provider") ||
				!strings.Contains(errs, "reading the event tap again") {
				t.Errorf("said once, and said when it reads again:\n%s", errs)
			}
			if strings.Contains(errs, "forbidden") || strings.Contains(errs, "session expired") || strings.Contains(errs, "zae login") {
				t.Errorf("nothing was refused:\n%s", errs)
			}
		})
	}
}

func TestLogsFollowGoesOnPastARenewalWithoutAnAnswer(t *testing.T) {
	for _, how := range unanswered {
		t.Run(how, func(t *testing.T) {
			p, srv := newPortal(t)
			exampleNamespace(p)
			idp := newProvider(t)
			signedIn(t, idp, srv.URL)
			k := "postgres-0/postgres"
			p.onList = func(p *fakePortal, n int) {
				switch n {
				case 1:
				case 2:
					// The reads of this round and the next listing fail.
					idp.comesUp(t, srv.URL, how, 3)
				case 3:
					p.logs[k] = append(p.logs[k], line(9, "after the outage"))
				default:
					interrupt()
				}
			}
			code, out, errs := run(t, "logs", "postgres", "--url", srv.URL, "--follow")
			if code != 130 {
				t.Fatalf("Ctrl-C ends the follow: want 130, got %d\n%s\n%s", code, out, errs)
			}
			if strings.Count(out, "after the outage") != 1 || strings.Count(out, "database system is ready") != 1 {
				t.Errorf("each line once, the one written meanwhile too:\n%s\n%s", out, errs)
			}
			if !strings.Contains(errs, "no answer from its identity provider") || !strings.Contains(errs, "reading "+k+" again") {
				t.Errorf("said, and said when it reads again:\n%s", errs)
			}
			if strings.Contains(errs, "forbidden") || strings.Contains(errs, "session expired") || strings.Contains(errs, "zae login") {
				t.Errorf("nothing was refused:\n%s", errs)
			}
		})
	}
}

func TestFollowsEndAtARefusedRenewal(t *testing.T) {
	for name, args := range map[string][]string{
		"events": {"events"},
		"logs":   {"logs", "postgres"},
	} {
		t.Run(name, func(t *testing.T) {
			p, srv := newPortal(t)
			exampleNamespace(p)
			idp := newProvider(t)
			signedIn(t, idp, srv.URL)
			p.onEvents = func(p *fakePortal, n int) { idp.comesUp(t, srv.URL, refusedGrant, 1000) }
			p.onList = func(p *fakePortal, n int) {
				if n == 2 {
					idp.comesUp(t, srv.URL, refusedGrant, 1000)
				}
			}
			code, out, errs := run(t, append(args, "--url", srv.URL, "--follow")...)
			if code != exitcode.Forbidden {
				t.Fatalf("an ended sign-in ends the follow with 5, got %d\n%s\n%s", code, out, errs)
			}
			if !strings.Contains(errs, "session expired — run: zae login --url "+srv.URL) {
				t.Errorf("it says to sign in again:\n%s", errs)
			}
		})
	}
}

// A command that reads once ends with 4 after a renewal without an answer:
// nothing was refused.
func TestAReadAfterARenewalWithoutAnAnswer(t *testing.T) {
	_, srv := newPortal(t)
	idp := newProvider(t)
	signedIn(t, idp, srv.URL)
	idp.comesUp(t, srv.URL, metadata503, 1)
	code, _, errs := run(t, "events", "--url", srv.URL)
	if code != exitcode.Undetermined || !strings.HasPrefix(errs, "zae: undetermined: ") || strings.Contains(errs, "forbidden") ||
		!strings.Contains(errs, "the session for "+srv.URL+" was not renewed, no answer from its identity provider") {
		t.Errorf("want 4 and what happened, got %d %q", code, errs)
	}
}
