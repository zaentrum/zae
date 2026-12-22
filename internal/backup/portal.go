package backup

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/zaentrum/zae/internal/exitcode"
	"github.com/zaentrum/zae/internal/instance"
	"github.com/zaentrum/zae/internal/oidc"
)

const (
	backupsPath = "/api/portal/backups"
	lookPath    = backupsPath + "/look"
)

const adminNeed = "backups need the platform's admin role"

// notOffered is what a platform without the route is told.
const notOffered = "This platform does not offer this command yet. Update it."

// routerNotFound is the router's own 404: a portal-api older than the route.
const routerNotFound = "404 page not found"

// clusterUnanswered is the portal's refusal for a cluster that did not answer
// as expected: what was asked for may have been written all the same.
const clusterUnanswered = "cluster_unexpected_answer"

// backups is GET /api/portal/backups, as much of it as this command reads.
type backups struct {
	Available bool   `json:"available"`
	Reason    string `json:"reason"`
	// Platform is the name the platform is reached at, which a restore takes
	// as typed.
	Platform  string `json:"platform"`
	Version   string `json:"version"`
	Enabled   bool   `json:"enabled"`
	Schedule  string `json:"schedule"`
	Retention int    `json:"retention"`
	Claim     struct {
		Name      string `json:"name"`
		FreeBytes *int64 `json:"freeBytes"`
		Request   string `json:"request"`
	} `json:"claim"`
	State string `json:"state"`
	Last  *struct {
		Name string    `json:"name"`
		At   time.Time `json:"at"`
	} `json:"last"`
	Failure *struct {
		Reason string `json:"reason"`
	} `json:"failure"`
	Backups []set        `json:"backups"`
	Restore *lastRestore `json:"restore"`
}

type set struct {
	Name       string     `json:"name"`
	MadeAt     *time.Time `json:"madeAt"`
	Bytes      int64      `json:"bytes"`
	Version    string     `json:"version"`
	Whole      bool       `json:"whole"`
	Own        *bool      `json:"own"`
	Restorable string     `json:"restorable"`
}

type lastRestore struct {
	// Request is the set's name, "#" and a value of the request's own.
	Request    string     `json:"request"`
	Result     string     `json:"result"`
	Message    string     `json:"message"`
	Reason     string     `json:"reason"`
	FinishedAt *time.Time `json:"finishedAt"`
}

// answer is what came back to one request.
type answer struct {
	status int
	body   []byte
}

// refusal reads portal-api's refusal: a case, and its sentence.
func (a answer) refusal() (name, sentence string) {
	var j struct {
		Error   string `json:"error"`
		Message string `json:"message"`
	}
	if json.Unmarshal(a.body, &j) != nil {
		return "", ""
	}
	return j.Error, j.Message
}

// words is what the instance said, whole: a refusal's sentence before the name
// of its case, else the body.
func (a answer) words() string {
	name, sentence := a.refusal()
	switch {
	case sentence != "":
		return printable(sentence)
	case name != "":
		return printable(name)
	}
	s := strings.TrimSpace(string(a.body))
	if s == "" {
		return "(empty body)"
	}
	if len(s) > 600 {
		s = s[:600] + "…"
	}
	return printable(s)
}

// printable keeps what an instance sent from driving the terminal.
func printable(s string) string {
	return strings.Map(func(r rune) rune {
		if r != '\n' && (r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0)) {
			return '?'
		}
		return r
	}, s)
}

// client talks to one instance's portal with the caller's bearer.
type client struct {
	base string
	http *http.Client
}

func newClient(base string) *client {
	return &client{base: base, http: &http.Client{
		Timeout: 30 * time.Second,
		// A redirect from an admin API is a sign-in page or a wrong address,
		// never the answer.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

// send makes one request with the bearer given, "" for none. The error says
// that nothing answered.
func (c *client) send(ctx context.Context, method, path, token string, in any) (answer, error) {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return answer{}, err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, body)
	if err != nil {
		return answer{}, err
	}
	req.Header.Set("Accept", "application/json")
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return answer{}, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return answer{}, err
	}
	return answer{status: resp.StatusCode, body: raw}, nil
}

// bearer is the caller's, renewed where it has to be. A renewal the identity
// provider gave no answer to has refused nothing.
func (c *client) bearer(ctx context.Context) (string, int) {
	token, err := instance.Token(ctx, c.base)
	var none *oidc.NoAnswerError
	switch {
	case errors.As(err, &none):
		errf("undetermined: %v", err)
		return "", exitcode.Undetermined
	case err != nil:
		errf("forbidden: %v", err)
		return "", exitcode.Forbidden
	}
	return token, exitcode.OK
}

// call is send with the caller's bearer. sent says whether the request left
// zae: without a bearer it did not.
func (c *client) call(ctx context.Context, method, path string, in any) (a answer, sent bool, code int) {
	token, code := c.bearer(ctx)
	if code != exitcode.OK {
		return answer{}, false, code
	}
	a, err := c.send(ctx, method, path, token, in)
	if err != nil {
		errf("undetermined: no answer from %s (%v)", c.base, err)
		return a, true, exitcode.Undetermined
	}
	return a, true, exitcode.OK
}

// refused words an answer that is not the one asked for, and its exit code.
// asked is true for a request that changes something.
func (c *client) refused(what string, a answer, asked bool) int {
	name, _ := a.refusal()
	switch s := a.status; {
	case s == http.StatusUnauthorized || s == http.StatusForbidden:
		errf("forbidden: %s answered %d — %s", c.base, s, instance.ForbiddenHint(c.base, adminNeed))
		return exitcode.Forbidden
	case s == http.StatusNotFound && (name == "" || strings.TrimSpace(string(a.body)) == routerNotFound):
		errf("%s", notOffered)
		return exitcode.NotOffered
	case s >= 300 && s < 400:
		errf("failed: %s answered %d with a redirect — use the instance's final address as --url", c.base, s)
		return exitcode.Failed
	// A gateway between zae and the portal that got no answer says nothing
	// about what the portal did with the request.
	case asked && (name == clusterUnanswered || s == http.StatusBadGateway || s == http.StatusGatewayTimeout):
		errf("undetermined: %s: %s — it may have been asked for all the same", what, a.words())
		return exitcode.Undetermined
	case asked && name != "":
		errf("%s was refused: %s", what, a.words())
		return exitcode.Failed
	case asked && s >= 500:
		errf("undetermined: %s answered %d: %s — it may have been asked for all the same", c.base, s, a.words())
		return exitcode.Undetermined
	case s >= 500:
		errf("undetermined: %s answered %d: %s", c.base, s, a.words())
		return exitcode.Undetermined
	default:
		errf("failed: %s answered %d: %s", c.base, s, a.words())
		return exitcode.Failed
	}
}

// read is one reading of the backups of a platform that has them.
func (c *client) read(ctx context.Context) (*backups, int) {
	a, _, code := c.call(ctx, http.MethodGet, backupsPath, nil)
	if code != exitcode.OK {
		return nil, code
	}
	if a.status != http.StatusOK {
		return nil, c.refused("read the backups", a, false)
	}
	b, ok := parseBackups(a.body)
	if !ok {
		errf("undetermined: %s did not answer with the backups — does the address reach portal-api?", c.base)
		return nil, exitcode.Undetermined
	}
	if !b.Available {
		why := "This platform is not run by the operator, so its backups cannot be read from here."
		switch b.Reason {
		case "external-databases":
			why = "The databases run outside the platform. Back them up where they run."
		case "no-operator":
		default:
			why = "backups are not available: " + printable(b.Reason)
		}
		errf("%s", why)
		return nil, exitcode.Failed
	}
	return b, exitcode.OK
}

// parseBackups reads GET /backups. ok is false for anything else, a page with
// JSON in it included: only an answer that says whether backups are available
// is one.
func parseBackups(body []byte) (*backups, bool) {
	var said struct {
		Available *bool `json:"available"`
	}
	var b backups
	if json.Unmarshal(body, &said) != nil || said.Available == nil || json.Unmarshal(body, &b) != nil {
		return nil, false
	}
	return &b, true
}

// ask sends a request the portal answers with 202 and the request's value.
func (c *client) ask(ctx context.Context, what, path string, in any) (string, int) {
	a, sent, code := c.call(ctx, http.MethodPost, path, in)
	if sent && code == exitcode.Undetermined {
		errf("%s: it may have been asked for all the same", what)
	}
	if code != exitcode.OK {
		return "", code
	}
	if a.status != http.StatusAccepted {
		return "", c.refused(what, a, true)
	}
	var j struct {
		Request string `json:"request"`
	}
	if json.Unmarshal(a.body, &j) != nil || j.Request == "" {
		errf("undetermined: %s took the request and answered no value for it: %s", c.base, fmt.Sprintf("%.200q", a.body))
		return "", exitcode.Undetermined
	}
	return j.Request, exitcode.OK
}

func sleep(ctx context.Context, d time.Duration) bool {
	select {
	case <-time.After(d):
		return true
	case <-ctx.Done():
		return false
	}
}
