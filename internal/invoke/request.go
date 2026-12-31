package invoke

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/zaentrum/zae/internal/capability"
	"github.com/zaentrum/zae/internal/exitcode"
	"github.com/zaentrum/zae/internal/instance"
)

// proxyPrefix is how an addon's paths are reached from OUTSIDE the cluster:
// the portal's app proxy forwards /api/portal/apps/<key>/<path> to the
// registered app. Descriptor paths are service-relative by contract.
const proxyPrefix = "/api/portal/apps/"

var placeholderRe = regexp.MustCompile(`\{([A-Za-z0-9_]+)\}`)

// wholePlaceholder is a string of a body that stands for a value: an
// input's, "{name}", or one of the plan's answer, "{plan.<path>}".
var wholePlaceholder = regexp.MustCompile(`^\{([A-Za-z0-9_]+(?:\.[A-Za-z0-9_.]+)?)\}$`)

const (
	// defaultTimeout is how long one call may take where the command names
	// no timeout; maxTimeout the most it may name.
	defaultTimeout = 60 * time.Second
	maxTimeout     = 10 * time.Minute
)

// target is where a service's calls go: the instance's own address, then the
// service's place on it, then a command's path — never another host.
type target struct {
	// base is the instance's address as --url gave it.
	base string
	// prefix is the service's place: a platform service's base, or the app
	// proxy and the service's key for an addon.
	prefix string
}

// targetOf is where zae reaches a service. ServiceRules has held the base and
// the key to their rules before this is asked.
func targetOf(base string, doc *capability.Document, svc *capability.Descriptor) target {
	if doc.Platform(svc) {
		return target{base: base, prefix: strings.TrimRight(svc.Base, "/")}
	}
	return target{base: base, prefix: proxyPrefix + url.PathEscape(svc.Key())}
}

// url is the address of a path of the service. The path comes from a
// descriptor and has been held to the rule of a path; all the same the
// address is checked once more where it is built: it is on the instance's own
// origin, or nothing is sent to it.
func (t target) url(path string) (*url.URL, error) {
	origin, err := url.Parse(t.base)
	if err != nil {
		return nil, err
	}
	u, err := url.Parse(t.base + t.prefix + path)
	if err != nil {
		return nil, err
	}
	if u.Scheme != origin.Scheme || u.Host != origin.Host {
		return nil, errors.New("the address leaves the instance")
	}
	return u, nil
}

// call is one request to a service, ready to send.
type call struct {
	method string
	path   string // service-relative, filled, with its query
	body   []byte
	// stream is a body that is sent as it is read: an input that is a file.
	stream io.Reader
	length int64
	ctype  string
	// result is, for a GraphQL operation, the path to the answer under data.
	result  string
	graphQL bool
	// key goes in Idempotency-Key, "" for a call without one: only a
	// command's own call has one, where the command declares key.
	key string
}

// refillable reports whether the call can be made again: everything but a
// file sent as the body, which is read once.
func (c *call) refillable() bool { return c.stream == nil }

// again reports whether the call is made once more after err: one with a key
// that got no answer at all — the connection refused or broken off, or none
// in time. The same bytes go with the same key, so the service does not do it
// twice. Never a call without a key, never a file sent as the body, and never
// after Ctrl-C, which ends ctx.
func (c *call) again(ctx context.Context, err error) bool {
	var noAnswer *errNoAnswer
	return c.key != "" && c.refillable() && ctx.Err() == nil && errors.As(err, &noAnswer)
}

// silent reports whether how the repeat failed tells nothing of the first
// call, which may have arrived: the repeat was not let in, not looked at, not
// sent, or failed without saying what became of the key. The first call's
// failure stands then: whether it was done is not known.
func silent(err error) bool {
	var (
		forbidden *errForbidden
		noSession *errNoSession
		said      *errNotFoundSaid
		refused   *errRefused
	)
	switch {
	case errors.As(err, &forbidden), errors.As(err, &noSession), errors.Is(err, errRedirect):
		return true
	case errors.As(err, &said):
		return false
	case errors.Is(err, errNotFound):
		return true
	case errors.As(err, &refused):
		switch refused.code {
		case "key-used", "key-running", "key-broken-off":
			return false
		}
		s := refused.status
		return s >= 500 || s == http.StatusRequestTimeout || s == http.StatusTooManyRequests
	}
	return false
}

// spec is what a descriptor declares of a call: a command's, or a read's.
type spec struct {
	method string
	path   string
	body   json.RawMessage
	// bind is the query parameter that carries what the plan was about, and
	// bound its value: "" where the command declares none, and for a read.
	bind, bound string
}

// boundID is the form of an id a bind sends: printable, without a space or a
// character an address gives a meaning of its own, and escaped all the same.
var boundID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:@=+-]{0,199}$`)

// boundNumber is the form of one that is a number: its digits, as a service
// could read 1e5 or 1.0 as another id than it is written.
var boundNumber = regexp.MustCompile(`^[0-9]{1,200}$`)

// build fills a declared call with the inputs.
//
//   - A path's placeholder {name} is filled with the input's value, escaped as
//     one segment of a path. A value that is empty, . or .. is refused, as
//     usage, before anything is sent.
//   - An input in the query is a parameter of its name; a list's value one
//     parameter each. What the plan was about is one too, where the command
//     binds its call to it.
//   - The body is the declared one, with "{name}" where an input's value goes
//     as JSON of its type and "{plan.<path>}" where a value of the plan's
//     answer goes. An input that is not given leaves it.
//
// paged are the inputs zae fills itself, from --limit and --all, each as
// JSON; plan is the plan's answer, nil where there is none.
func build(cmd *capability.Command, sp spec, in *inputs, paged map[string]json.RawMessage, plan any) (*call, error) {
	c := &call{method: strings.ToUpper(sp.method)}
	if c.method == "" {
		c.method = http.MethodGet
	}

	// Where each input goes. One that says nothing goes where it is named:
	// the path, else the body, else the query.
	bodyNames := map[string]bool{}
	if len(sp.body) > 0 {
		collectNames(sp.body, bodyNames)
	}
	inPath := map[string]bool{}
	for _, m := range placeholderRe.FindAllStringSubmatch(sp.path, -1) {
		inPath[m[1]] = true
	}
	where := func(p *capability.Param) string {
		switch {
		case p.In != "":
			return p.In
		case inPath[p.Name]:
			return "path"
		case bodyNames[p.Name], p.Type == "file", p.Secret:
			// A secret that says nothing goes into the body, and never
			// into the query: an address is written into every log.
			return "body"
		}
		return "query"
	}

	// The path.
	var bad error
	pathPart, queryPart, _ := strings.Cut(sp.path, "?")
	fillWith := func(escape func(string) string, segment bool) func(string) string {
		return func(m string) string {
			name := m[1 : len(m)-1]
			value := ""
			if raw, ok := paged[name]; ok {
				value = rawWord(raw)
			} else {
				one := in.get(name)
				if one == nil || !one.given || len(one.texts) != 1 {
					if bad == nil {
						bad = usagef("%s needs a value for %s", cmd.Name, name)
					}
					return m
				}
				value = one.texts[0]
			}
			if segment && (value == "" || value == "." || value == "..") {
				if bad == nil {
					bad = usagef("%s cannot be empty, . or ..", name)
				}
				return m
			}
			return escape(value)
		}
	}
	pathPart = placeholderRe.ReplaceAllStringFunc(pathPart, fillWith(url.PathEscape, true))
	queryPart = placeholderRe.ReplaceAllStringFunc(queryPart, fillWith(url.QueryEscape, false))
	if bad != nil {
		return nil, bad
	}

	// The query.
	query := url.Values{}
	for _, one := range in.order {
		if !one.given || where(one.p) != "query" || inPath[one.p.Name] {
			continue
		}
		if one.file != nil {
			return nil, usagef("%s is a file, and a file is sent in the body", one.p.Name)
		}
		if len(one.texts) == 0 {
			query.Add(one.p.Name, "")
		}
		for _, text := range one.texts {
			query.Add(one.p.Name, text)
		}
	}
	for name, raw := range paged {
		if p := cmd.Param(name); !inPath[name] && !bodyNames[name] && (p == nil || where(p) == "query") {
			query.Set(name, rawWord(raw))
		}
	}
	if sp.bind != "" {
		query.Set(sp.bind, sp.bound)
	}
	c.path = pathPart
	switch {
	case queryPart != "" && len(query) > 0:
		c.path += "?" + queryPart + "&" + query.Encode()
	case queryPart != "":
		c.path += "?" + queryPart
	case len(query) > 0:
		c.path += "?" + query.Encode()
	}

	// The body.
	switch {
	case len(sp.body) > 0:
		tmpl, err := parseJSON(sp.body)
		if err != nil {
			return nil, fmt.Errorf("the declared body is no JSON: %v", err)
		}
		if obj, ok := graphQL(tmpl); ok {
			c.graphQL = true
			c.result, _ = obj.vals["result"].(string)
			send := &object{vals: map[string]any{}}
			for _, k := range obj.keys {
				if k != "result" {
					send.keys = append(send.keys, k)
					send.vals[k] = obj.vals[k]
				}
			}
			tmpl = send
		}
		filled, keep, err := fill(cmd, tmpl, in, paged, plan)
		if err != nil {
			return nil, err
		}
		if keep {
			c.body, c.ctype = encode(filled), "application/json"
		}
	case sp.method != "" && bodyless(c.method):
	default:
		// No body is declared: an input that is a file is the body itself,
		// with the media type its name's ending says; any other inputs that
		// go into the body are its members.
		var members *object
		for _, one := range in.order {
			if !one.given || where(one.p) != "body" {
				continue
			}
			if one.file != nil {
				if c.stream != nil || members != nil {
					return nil, usagef("%s sends one file as its body, and nothing beside it", cmd.Name)
				}
				c.stream, c.length, c.ctype = one.file.reader(), one.file.size, mediaType(one.file.path)
				continue
			}
			if c.stream != nil {
				return nil, usagef("%s sends one file as its body, and nothing beside it", cmd.Name)
			}
			if members == nil {
				members = &object{vals: map[string]any{}}
			}
			members.keys = append(members.keys, one.p.Name)
			members.vals[one.p.Name] = one.body
		}
		if members != nil {
			c.body, c.ctype = encode(members), "application/json"
		}
	}
	return c, nil
}

// bodyless reports a method whose call carries no body of its inputs.
func bodyless(method string) bool {
	return method == http.MethodGet || method == http.MethodHead
}

// mediaType is the media type a file's name says, by its ending.
func mediaType(name string) string {
	if t := mime.TypeByExtension(strings.ToLower(filepath.Ext(name))); t != "" {
		return t
	}
	return "application/octet-stream"
}

// graphQL reports whether a declared body is a GraphQL operation: its query
// fixed in the descriptor, and beside it nothing but its variables and the
// path to its result.
func graphQL(tmpl any) (*object, bool) {
	obj, ok := tmpl.(*object)
	if !ok {
		return nil, false
	}
	query, ok := obj.vals["query"].(string)
	if !ok || query == "" || wholePlaceholder.MatchString(query) {
		return nil, false
	}
	for _, k := range obj.keys {
		if k != "query" && k != "variables" && k != "result" {
			return nil, false
		}
	}
	return obj, true
}

// collectNames finds the inputs a declared body names.
func collectNames(body json.RawMessage, into map[string]bool) {
	v, err := parseJSON(body)
	if err != nil {
		return
	}
	var walk func(any)
	walk = func(v any) {
		switch x := v.(type) {
		case string:
			if m := wholePlaceholder.FindStringSubmatch(x); m != nil {
				into[m[1]] = true
			}
		case []any:
			for _, e := range x {
				walk(e)
			}
		case *object:
			for _, k := range x.keys {
				walk(x.vals[k])
			}
		}
	}
	walk(v)
}

// fill puts the values into a declared body. keep is false where the value
// itself stands for an input that was not given: it leaves what holds it.
func fill(cmd *capability.Command, v any, in *inputs, paged map[string]json.RawMessage, plan any) (out any, keep bool, err error) {
	switch x := v.(type) {
	case string:
		m := wholePlaceholder.FindStringSubmatch(x)
		if m == nil {
			return x, true, nil
		}
		name := m[1]
		if rest, ok := strings.CutPrefix(name, "plan."); ok {
			// A value of the plan's answer, as the question showed it.
			return at(plan, rest), true, nil
		}
		if raw, ok := paged[name]; ok {
			return raw, true, nil
		}
		if cmd.Paged(name) {
			// An input zae fills itself, and has nothing for: a cursor,
			// before the first page gave one.
			return nil, false, nil
		}
		one := in.get(name)
		switch {
		case one == nil:
			return x, true, nil // no input of that name: the text is the text
		case !one.given:
			return nil, false, nil
		case one.file != nil:
			// A file in a declared body is its text, as a string.
			text, err := one.file.text()
			if err != nil {
				return nil, false, usagef("%s %v", one.file.path, err)
			}
			return text, true, nil
		}
		return one.body, true, nil
	case []any:
		list := make([]any, 0, len(x))
		for _, e := range x {
			f, keep, err := fill(cmd, e, in, paged, plan)
			if err != nil {
				return nil, false, err
			}
			if keep {
				list = append(list, f)
			}
		}
		return list, true, nil
	case *object:
		obj := &object{vals: map[string]any{}}
		for _, k := range x.keys {
			f, keep, err := fill(cmd, x.vals[k], in, paged, plan)
			if err != nil {
				return nil, false, err
			}
			if keep {
				obj.keys = append(obj.keys, k)
				obj.vals[k] = f
			}
		}
		return obj, true, nil
	}
	return v, true, nil
}

// answer is what a service said to a call.
type answer struct {
	status int
	header http.Header
	raw    []byte
	// value is the answer as the command shows it: the JSON it holds, and
	// for a GraphQL operation what is at its result under data. nil where
	// the answer is no JSON.
	value any
	json  bool
}

// Outcomes of a call that is not answered with what it asked for. Each is
// one line and one exit code of the contract, which the runner writes.
var (
	// errRedirect: the service answered 3xx. zae follows no redirect: no
	// answer of a service sends a call, its body or the admin's bearer to
	// another route of the instance, or to another host.
	errRedirect = errors.New("answered with a redirect")
	// errNotFound: 404. The instance's surface may have changed.
	errNotFound = errors.New("answered 404")
)

// errNotFoundSaid: 404 with the service's own sentence — what it says is
// missing, such as a key it doesn't have — and not a route's 404, which says
// nothing. It is errNotFound, so the surface is asked again all the same.
type errNotFoundSaid struct{ refused errRefused }

func (e *errNotFoundSaid) Error() string        { return e.refused.Error() }
func (e *errNotFoundSaid) Is(target error) bool { return target == errNotFound }

// sentenceFields are where a JSON refusal holds its words, the first one
// that says something counting. message is before error: an answer that
// holds both names its case in error, a code, and says it in message
// (ADR-0023).
var sentenceFields = []string{"message", "error", "detail"}

// notFoundSentence is the sentence a 404 carries, if it carries one: the
// message, the error or the detail of a JSON answer, or a text — never a
// page, nothing at all, or a router's own "404 page not found", which is
// what a route the service doesn't serve answers.
func notFoundSentence(raw []byte, contentType string) (string, bool) {
	if v, err := parseJSON(raw); err == nil {
		for _, name := range sentenceFields {
			if s, ok := at(v, name).(string); ok && strings.TrimSpace(s) != "" {
				return s, true
			}
		}
		return "", false
	}
	said := strings.TrimSpace(string(raw))
	media, _, _ := strings.Cut(strings.ToLower(contentType), ";")
	switch {
	case said == "", said == "404 page not found":
		return "", false
	case strings.TrimSpace(media) == "text/html", strings.HasPrefix(said, "<"):
		return "", false
	}
	return string(raw), true
}

// errForbidden: 401 or 403.
type errForbidden struct{ status int }

func (e *errForbidden) Error() string { return fmt.Sprintf("the instance answered %d", e.status) }

// errRefused: the service refused, with its sentence. said is what it said
// as it said it: whoever prints it takes the secrets out of it first, and
// only then makes one line of it (run.said).
type errRefused struct {
	status int
	said   string
	// worded: said is a sentence the service's JSON answer holds, and not
	// whatever else came back, such as the page of a proxy before it.
	worded bool
	// field is the field the answer says it refuses, "" where it names
	// none.
	field string
	// code is the code the answer names its case with, "" where it names
	// none.
	code string
}

// refusedAnswer is the refusal an answer holds: its sentence, and the field it
// names at values.field.
func refusedAnswer(status int, said string, raw []byte) errRefused {
	_, worded := sentence(raw)
	e := errRefused{status: status, said: said, worded: worded}
	if v, err := parseJSON(raw); err == nil {
		e.field, _ = at(v, "values.field").(string)
		e.code = codeOf(v)
	}
	return e
}

// codeOf is the code a refusal names its case with (ADR-0023): its code, the
// extensions.code of the first of its errors, or else its error.
func codeOf(v any) string {
	if s, ok := at(v, "code").(string); ok && s != "" {
		return s
	}
	if errs, ok := at(v, "errors").([]any); ok && len(errs) > 0 {
		if s, ok := at(errs[0], "extensions.code").(string); ok && s != "" {
			return s
		}
	}
	s, _ := at(v, "error").(string)
	return s
}

func (e *errRefused) Error() string {
	return e.line(func(s string) string { return excerpt([]byte(s)) })
}

// line is the refusal on one line, its sentence as say gives it.
func (e *errRefused) line(say func(string) string) string {
	if e.status == 0 {
		return say(e.said)
	}
	return fmt.Sprintf("HTTP %d: %s", e.status, say(e.said))
}

// errNoAnswer: no answer at all, or none in time.
type errNoAnswer struct{ err error }

func (e *errNoAnswer) Error() string { return e.err.Error() }

// errNoSession: zae has credentials for the instance and could not make
// them usable.
type errNoSession struct{ err error }

func (e *errNoSession) Error() string { return e.err.Error() }

// passes reports a failure that a wait and a follow go on after: a call that
// got no answer, or a renewal of the sign-in that got none.
func passes(err error) bool {
	var (
		noAnswer  *errNoAnswer
		noSession *errNoSession
	)
	if errors.As(err, &noSession) {
		code, _ := instance.SessionFailure(noSession.err)
		return code == exitcode.Undetermined
	}
	return errors.As(err, &noAnswer)
}

// caller makes a service's calls.
type caller struct {
	t target
	// bearer: the calls carry the caller's sign-in. False for a command of
	// the role none, whose route takes no sign-in.
	bearer bool
	// sent are the bearers its calls carried, for whoever prints what a
	// service said back: more than one where the sign-in was renewed.
	sent []string
	// timeout is how long one call may take.
	timeout time.Duration
	client  *http.Client
}

// noRedirect answers a redirect with the redirect itself.
func noRedirect(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

func newCaller(t target, cmd *capability.Command) *caller {
	timeout := time.Duration(cmd.Timeout)
	switch {
	case timeout <= 0:
		timeout = defaultTimeout
	case timeout > maxTimeout:
		timeout = maxTimeout
	}
	return &caller{t: t, bearer: cmd.Role != "none", timeout: timeout,
		// The time a call may take is the context's, so that a file and a
		// stream are not cut by a clock that counts from their first byte.
		client: &http.Client{CheckRedirect: noRedirect}}
}

// request builds the HTTP request for a call.
func (c *caller) request(ctx context.Context, cl *call, accept string) (*http.Request, error) {
	u, err := c.t.url(cl.path)
	if err != nil {
		return nil, err
	}
	var body io.Reader
	switch {
	case cl.stream != nil:
		body = cl.stream
	case cl.body != nil:
		body = bytes.NewReader(cl.body)
	}
	req, err := http.NewRequestWithContext(ctx, cl.method, u.String(), body)
	if err != nil {
		return nil, err
	}
	if cl.stream != nil {
		req.ContentLength = cl.length
	}
	req.Header.Set("Accept", accept)
	if cl.ctype != "" {
		req.Header.Set("Content-Type", cl.ctype)
	}
	if cl.key != "" {
		// Not in the canonical form: Go's transport takes a request that
		// holds Idempotency-Key for one it may send again by itself, and how
		// often a call is made is zae's to say (again).
		req.Header["idempotency-key"] = []string{cl.key}
	}
	if c.bearer {
		if err := instance.Authorize(ctx, req, c.t.base); err != nil {
			return nil, &errNoSession{err}
		}
		if tok := strings.TrimPrefix(req.Header.Get("Authorization"), "Bearer "); tok != "" && !slices.Contains(c.sent, tok) {
			c.sent = append(c.sent, tok)
		}
	}
	return req, nil
}

// maxAnswer is the most zae reads of an answer that is no file: far more
// than a list or a report is, and a bound all the same, so that a service
// cannot fill the machine's memory. An answer past it is not cut: the
// command fails, and says so. A variable, so that a test is small.
var maxAnswer int64 = 64 << 20

// send makes a call and reads its answer whole: nothing of it is cut. A call
// with a key that got no answer at all is made once more (again). An answer
// that began and broke off is an answer: the call is not made again.
func (c *caller) send(ctx context.Context, cl *call) (*answer, error) {
	ans, began, err := c.once(ctx, cl)
	if !began && cl.again(ctx, err) {
		first := err
		if ans, _, err = c.once(ctx, cl); silent(err) {
			return nil, first
		}
	}
	return ans, err
}

// once makes a call one time. began says that an answer came, whole or not.
func (c *caller) once(ctx context.Context, cl *call) (ans *answer, began bool, err error) {
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	resp, err := c.open(ctx, cl, "application/json")
	if err != nil {
		return nil, false, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswer+1))
	switch {
	case err != nil:
		return nil, true, &errNoAnswer{fmt.Errorf("the answer broke off: %v", plainErr(err))}
	case int64(len(raw)) > maxAnswer:
		return nil, true, &errRefused{said: fmt.Sprintf("the answer is larger than %s, the most zae reads of an answer that is no file; none of it was printed", bytesText(float64(maxAnswer)))}
	}
	ans, err = readAnswer(resp, raw, cl)
	return ans, true, err
}

// open makes a call and hands back the response once its status says it is
// the answer: 2xx. Every other status is one of the outcomes above, with the
// body read and closed.
func (c *caller) open(ctx context.Context, cl *call, accept string) (*http.Response, error) {
	req, err := c.request(ctx, cl, accept)
	if err != nil {
		var ns *errNoSession
		if errors.As(err, &ns) {
			return nil, err
		}
		return nil, &errRefused{said: "zae does not send this call: " + err.Error()}
	}
	resp, err := c.client.Do(req)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, &errNoAnswer{fmt.Errorf("no answer within %s", c.timeout)}
		}
		return nil, &errNoAnswer{plainErr(err)}
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return resp, nil
	}
	defer resp.Body.Close()
	switch s := resp.StatusCode; {
	case s >= 300 && s < 400:
		return nil, errRedirect
	case s == http.StatusUnauthorized || s == http.StatusForbidden:
		return nil, &errForbidden{status: s}
	case s == http.StatusNotFound:
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		if said, ok := notFoundSentence(raw, resp.Header.Get("Content-Type")); ok {
			return nil, &errNotFoundSaid{refused: refusedAnswer(s, said, raw)}
		}
		return nil, errNotFound
	}
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	said, _ := sentence(raw)
	refused := refusedAnswer(resp.StatusCode, said, raw)
	return nil, &refused
}

// readAnswer reads a 2xx answer's body as the command shows it.
func readAnswer(resp *http.Response, raw []byte, cl *call) (*answer, error) {
	a := &answer{status: resp.StatusCode, header: resp.Header, raw: raw}
	v, err := parseJSON(raw)
	if err != nil {
		if cl.graphQL {
			return nil, &errRefused{said: "the answer is no GraphQL answer: " + string(raw)}
		}
		return a, nil
	}
	a.value, a.json = v, true
	if !cl.graphQL {
		return a, nil
	}
	// A GraphQL error is the service's refusal.
	if errs, ok := at(v, "errors").([]any); ok && len(errs) > 0 {
		said, _ := at(errs[0], "message").(string)
		worded := said != ""
		if !worded {
			said = string(encode(errs[0]))
		}
		return nil, &errRefused{said: said, worded: worded, code: codeOf(v)}
	}
	a.value = at(at(v, "data"), cl.result)
	return a, nil
}

// sentence is a service's refusal in its own words: the message or the error
// its answer holds, or else what it said — as it said it, neither shortened
// nor cleaned yet. worded is true for the former.
func sentence(raw []byte) (said string, worded bool) {
	if v, err := parseJSON(raw); err == nil {
		for _, name := range sentenceFields {
			if s, ok := at(v, name).(string); ok && strings.TrimSpace(s) != "" {
				return s, true
			}
		}
	}
	return string(raw), false
}

// plainErr is a failed request's cause without its address. Go names the
// whole URL in such an error, and a URL may hold an input's value — a secret
// one too, where a descriptor puts it into the path or the query.
func plainErr(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Err
	}
	return err
}
