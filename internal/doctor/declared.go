package doctor

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"syscall"
	"unicode/utf8"

	"github.com/zaentrum/zae/internal/capability"
	"github.com/zaentrum/zae/internal/instance"
	"github.com/zaentrum/zae/internal/oidc"
)

// The declared checks: the checks the instance's services declare in their
// capability descriptors.
//
// The doctor runs them only with --sign-in, as the person it signed in as.
// Without a sign-in it says how many are declared and runs none: a check is
// a read at a service, and the portal lets nobody reach a service without a
// sign-in.
//
// A check is one read — at the service's base for a platform service, and
// through the app proxy for an addon — answered within the doctor's ten
// seconds, or failed with what happened instead and never with where: no
// answer in that time, the connection refused or closed, the answer broken
// off. A 2xx answer passes; one that is {"status": …, "detail": …}, its
// status ok, warn or fail, says which. A platform service's check counts as
// the doctor's own: one that fails fails the run, and with it the platform's
// verification after an update; so does a platform service the document
// names as not answered, whose checks could not run (R.C28). An addon's
// counts as a warning at most: no update of the platform is undone for an
// addon.

// mePath is the portal's answer to "who is this bearer".
const mePath = "/api/portal/me"

// declaredCount is what a run without a sign-in has for the declared checks:
// how many there are that --sign-in would run. A check that breaks the rules
// of whose descriptor it is, or whose service does, is never read and is not
// counted: the line does not promise checks that are not made. A platform
// service the document names as not answered (R.C28) has a line of its own
// before it, a warning: its checks would not run either. Nothing where none
// is declared and none is named so, or where the instance could not say.
func declaredCount(base *url.URL) []Result {
	doc, err := capability.Fetch(context.Background(), base.String())
	if err != nil {
		return nil
	}
	var out []Result
	n := 0
	for i := range doc.Services {
		svc := &doc.Services[i]
		if doc.NotAnswered(svc) {
			out = append(out, Result{Name: "declared checks", Status: Warn, Detail: text(svc.NotAnsweredCheckLine())})
			continue
		}
		if doc.ServiceRules(svc) != nil {
			continue
		}
		for j := range svc.Checks {
			if svc.CheckRules(&svc.Checks[j]) == nil {
				n++
			}
		}
	}
	if n > 0 {
		out = append(out, Result{Name: "declared checks", Status: Skip, Detail: fmt.Sprintf("%d declared checks: run them with --sign-in", n)})
	}
	return out
}

// text is s as the doctor prints it: what a descriptor or a check's answer
// says is text, and nothing a terminal acts on. Each control character and
// each bidirectional formatting character is a space.
func text(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r == utf8.RuneError,
			r < 0x20, r >= 0x7f && r <= 0x9f,
			r == 0x061c, r == 0x200e, r == 0x200f,
			r >= 0x202a && r <= 0x202e, r >= 0x2066 && r <= 0x2069:
			b.WriteByte(' ')
		default:
			b.WriteRune(r)
		}
	}
	return strings.Join(strings.Fields(b.String()), " ")
}

// declaredChecks runs every check the instance's services declare.
func (s *session) declaredChecks(ctx context.Context) []Result {
	doc, err := capability.Fetch(ctx, s.base.String())
	if err != nil {
		// Discovery has a line of its own among the outside-in checks; here
		// it is only why nothing ran.
		return nil
	}
	var out []Result
	admin, asked := false, false
	for i := range doc.Services {
		svc := &doc.Services[i]
		platform := doc.Platform(svc)
		// A platform service that did not answer fails the run, as one of
		// its checks that fails would: its checks could not run (R.C28).
		if doc.NotAnswered(svc) {
			out = append(out, Result{Name: "declared checks", Status: Fail, Detail: text(svc.NotAnsweredCheckLine())})
			continue
		}
		// An addon's failure is a warning at most.
		counted := func(r Result) Result {
			if !platform && r.Status == Fail {
				r.Status = Warn
			}
			return r
		}
		for j := range svc.Checks {
			check := &svc.Checks[j]
			name := text(svc.Service + ": " + check.Name)
			// The rules of whose descriptor it is hold for a check as for a
			// command: one that breaks them is not asked.
			rule := doc.ServiceRules(svc)
			if rule == nil {
				rule = svc.CheckRules(check)
			}
			if rule != nil {
				out = append(out, counted(Result{Name: name, Status: Fail, Detail: "not run — " + text(rule.Error())}))
				continue
			}
			switch check.Role {
			case "", "user", "none":
				// Anybody's who signs in.
			case "admin":
				if !asked {
					admin, asked = s.isAdmin(ctx), true
				}
				if !admin {
					out = append(out, Result{Name: name, Status: Skip, Detail: "skipped: admin only"})
					continue
				}
			default:
				out = append(out, Result{Name: name, Status: Skip, Detail: "skipped: " + text(check.Role) + " only"})
				continue
			}
			prefix := "/api/portal/apps/" + url.PathEscape(svc.Key())
			if platform {
				prefix = strings.TrimRight(svc.Base, "/")
			}
			out = append(out, counted(s.declared(ctx, name, prefix+check.Path, check.Role != "none")))
		}
	}
	return out
}

// isAdmin asks the instance whether it grants the bearer its admin role; a
// portal-api older than the answer is not asked twice, and the token is
// read instead.
func (s *session) isAdmin(ctx context.Context) bool {
	if a, err := s.get(ctx, mePath, "application/json", true, 1<<20); err == nil && a.status == http.StatusOK {
		var me struct {
			IsAdmin *bool `json:"isAdmin"`
		}
		if json.Unmarshal(a.body, &me) == nil && me.IsAdmin != nil {
			return *me.IsAdmin
		}
	}
	claims, ok := oidc.ParseClaims(s.token)
	return ok && claims.HasRole(instance.AdminRole)
}

// declared makes one declared check's read and says how it came out. A
// redirect is not followed: answered so, the check fails.
func (s *session) declared(ctx context.Context, name, path string, bearer bool) Result {
	a, err := s.get(ctx, path, "application/json", bearer, 1<<20)
	switch {
	case err != nil:
		return Result{Name: name, Status: Fail, Detail: noAnswer(err)}
	case a.status >= 300 && a.status < 400:
		return Result{Name: name, Status: Fail, Detail: fmt.Sprintf("answered with a redirect (HTTP %d), which zae doesn't follow", a.status)}
	case a.status == http.StatusUnauthorized || a.status == http.StatusForbidden:
		return Result{Name: name, Status: Fail, Detail: fmt.Sprintf("answered HTTP %d for a person who has its role", a.status),
			Fix: "the sign-in no longer reaches the service: compare the issuer and the audience it validates tokens against with the instance's " + configPath}
	case a.status < 200 || a.status >= 300:
		return Result{Name: name, Status: Fail, Detail: fmt.Sprintf("answered HTTP %d: %s", a.status, text(excerpt(a)))}
	}
	var said struct {
		Status string `json:"status"`
		Detail string `json:"detail"`
	}
	_ = json.Unmarshal(a.body, &said)
	detail := clip(text(said.Detail), 200)
	switch said.Status {
	case "warn":
		return Result{Name: name, Status: Warn, Detail: detail}
	case "fail":
		return Result{Name: name, Status: Fail, Detail: detail}
	case "ok":
		return Result{Name: name, Status: OK, Detail: detail}
	}
	return Result{Name: name, Status: OK, Detail: fmt.Sprintf("answered %d", a.status)}
}

// noAnswer says why a check got no answer: that none came within the
// doctor's time, or else what happened, and nothing but that. The failure's
// own text names where the request went — an address, a port, a host's name
// — and a check's line is read in a report and in a log: it names what
// happened in words of zae's own, or of the system's own for it, and never
// the place.
func noAnswer(err error) string {
	var timed interface{ Timeout() bool }
	if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &timed) && timed.Timeout()) {
		return "no answer within " + requestTimeout.String()
	}
	return "no answer: " + happened(err)
}

// happened is what became of a request that got no answer, by the kind of
// its failure: refused, closed, broken off, the name not found, TLS. What is
// none of these is "the request failed", and no more is said of it.
func happened(err error) string {
	var (
		errno   syscall.Errno
		dns     *net.DNSError
		host    x509.HostnameError
		unknown x509.UnknownAuthorityError
		invalid x509.CertificateInvalidError
		verify  *tls.CertificateVerificationError
		record  tls.RecordHeaderError
		alert   tls.AlertError
	)
	switch {
	case errors.Is(err, errOffInstance):
		return "the check points away from the instance"
	case errors.As(err, &dns):
		return "the instance's name was not found"
	case errors.As(err, &host), errors.As(err, &unknown), errors.As(err, &invalid),
		errors.As(err, &verify), errors.As(err, &record), errors.As(err, &alert):
		return "TLS failure"
	case errors.Is(err, errBrokeOff), errors.Is(err, io.ErrUnexpectedEOF):
		return "the answer broke off"
	case errors.Is(err, io.EOF), errors.Is(err, net.ErrClosed):
		return "the connection was closed before an answer"
	case errors.As(err, &errno):
		// The system's own word for it: connection refused, connection reset
		// by peer, no route to host.
		return text(errno.Error())
	}
	return "the request failed"
}
