// Package capability is zae's client for an instance's declared surface:
// fetching the discovery document, answering "does this instance offer
// <service> <command>?" with an outcome a script can act on, and holding what
// the document declares to the rules a descriptor has to keep (rules.go).
//
// The outcomes are deliberately three-valued. "Not offered" and "could not
// find out" are different facts with opposite consequences for a script, and
// collapsing them is the one mistake this package exists to make impossible.
package capability

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"
)

// Path is the aggregation endpoint every instance serves once its portal-api
// supports capability discovery. The binary compiles in no service names —
// what zae can do against an instance is exactly what this returns.
const Path = "/api/portal/cli/discovery"

// SchemaVersion is the newest version of the capability descriptor this
// binary knows. zae asks for it, and is answered with that one or an older
// one; an instance that answers a newer one is a contract mismatch, not a
// guess.
const SchemaVersion = 2

// Command is one declared command. Name, Summary, Method, Path and Role are
// version 1's: one call, with nothing but its path's placeholders to fill.
// The rest is what version 2 adds, and is empty for a command of version 1.
type Command struct {
	// Name is one to three words of lowercase letters, digits and hyphens:
	// "people add" is run as `zae <service> people add`.
	Name    string `json:"name"`
	Summary string `json:"summary"`
	Method  string `json:"method"`
	Path    string `json:"path"`
	// Role is user or admin; or none, for a route that takes no sign-in: zae
	// then sends no bearer.
	Role string `json:"role,omitempty"`

	Params []Param `json:"params,omitempty"`
	// Body is the request's body as JSON, with "{name}" where an input's
	// value goes and "{plan.<path>}" where a value of the plan's answer goes;
	// or a GraphQL operation: query, variables, result.
	Body    json.RawMessage `json:"body,omitempty"`
	Confirm *Confirm        `json:"confirm,omitempty"`
	Output  *Output         `json:"output,omitempty"`
	Page    *Page           `json:"page,omitempty"`
	Wait    *Wait           `json:"wait,omitempty"`
	// Timeout is how long one call may take; for an answer that is a file,
	// how long it may go without a byte.
	Timeout Duration `json:"timeout,omitempty"`
	// NeedsOption says whether the command is refused when a line gives
	// none of its options: true where it changes nothing without one,
	// false where it means something bare. Left out, zae goes by the call:
	// a PATCH that would hold nothing is refused, and every other command
	// runs. A zae older than it runs the command either way.
	NeedsOption *bool `json:"needsOption,omitempty"`
	// Key says that a second call with the same key is harmless (R.C31): zae
	// sends one in Idempotency-Key with the command's own call, and makes
	// that call once more where it got no answer at all.
	Key bool `json:"key,omitempty"`
	// Watch reads again until what the command watches has ended, and prints
	// each row once (members.go). A zae older than it leaves it out of
	// account: the command answers once, and takes no --follow.
	Watch *Watch `json:"watch,omitempty"`

	// Unreadable says why zae could not read what the command declares, ""
	// where it could. Such a command is named and never run: what it
	// declares is of a schema this zae does not know.
	Unreadable string `json:"-"`
}

// UnmarshalJSON reads a command. One that declares something this zae cannot
// read keeps its name and says so, in place of failing the whole document:
// one service's descriptor never takes every other service's commands away.
func (c *Command) UnmarshalJSON(b []byte) error {
	type plain Command
	var full plain
	err := json.Unmarshal(b, &full)
	if err == nil {
		*c = Command(full)
		return nil
	}
	var head struct {
		Name, Summary, Method, Path, Role json.RawMessage
	}
	_ = json.Unmarshal(b, &head)
	text := func(raw json.RawMessage) string {
		var s string
		_ = json.Unmarshal(raw, &s)
		return s
	}
	*c = Command{Name: text(head.Name), Summary: text(head.Summary), Method: text(head.Method), Path: text(head.Path), Role: text(head.Role),
		Unreadable: err.Error()}
	return nil
}

// Param is one input of a command.
type Param struct {
	Name     string `json:"name"`           // camelCase; its flag is in kebab-case
	In       string `json:"in,omitempty"`   // path | query | body
	Type     string `json:"type,omitempty"` // string | int | bool | list | file
	Required bool   `json:"required,omitempty"`
	Summary  string `json:"summary,omitempty"`
	// Values are the only values taken: a list of them, or a map from the
	// word typed to the value sent.
	Values *Values `json:"values,omitempty"`
	// Default is the value an input has where none is given. Never for a
	// file or a secret: nothing of a descriptor fills those.
	Default json.RawMessage `json:"default,omitempty"`
	// Positional is an argument in place of a flag, in the order declared.
	Positional bool `json:"positional,omitempty"`
	// Secret is a value that never goes on the command line.
	Secret bool `json:"secret,omitempty"`
	// Clear is the value that empties the input: given, null is sent, and
	// for a list [].
	Clear *string `json:"clear,omitempty"`
}

// Values are the values an input takes.
type Values struct {
	// Words are the words that may be typed, in the order declared.
	Words []string
	// Sent maps a word to the value sent for it; nil where the word itself
	// is sent.
	Sent map[string]json.RawMessage
}

// UnmarshalJSON reads a list of words, or a map from the word typed to the
// value sent, keeping the order the map is written in.
func (v *Values) UnmarshalJSON(b []byte) error {
	var words []string
	if json.Unmarshal(b, &words) == nil {
		v.Words, v.Sent = words, nil
		return nil
	}
	var sent map[string]json.RawMessage
	if err := json.Unmarshal(b, &sent); err != nil {
		return errors.New("values is a list of words, or a map from the word typed to the value sent")
	}
	v.Sent = sent
	v.Words = objectKeys(b)
	return nil
}

// MarshalJSON writes the values back as they were declared.
func (v Values) MarshalJSON() ([]byte, error) {
	if v.Sent == nil {
		return json.Marshal(v.Words)
	}
	return json.Marshal(v.Sent)
}

// objectKeys are the keys of a JSON object in the order it is written.
func objectKeys(b []byte) []string {
	dec := json.NewDecoder(strings.NewReader(string(b)))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return nil
	}
	var keys []string
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return keys
		}
		key, ok := tok.(string)
		if !ok {
			return keys
		}
		keys = append(keys, key)
		var skip json.RawMessage
		if dec.Decode(&skip) != nil {
			return keys
		}
	}
	return keys
}

// Read is a call that changes nothing, in plan, wait and a check: a path that
// is a GET at the service, its placeholders filled from the command's
// inputs, or a body that holds a GraphQL query.
type Read struct {
	Path string          `json:"path,omitempty"`
	Body json.RawMessage `json:"body,omitempty"`
	// Output is how the read's answer is shown; As names a command of the
	// same service whose output it borrows.
	Output *Output `json:"output,omitempty"`
	As     string  `json:"as,omitempty"`
}

// Confirm says that a command changes something, so zae shows its plan and
// asks.
type Confirm struct {
	// Plan is a read whose answer is shown as the plan.
	Plan *Read `json:"plan,omitempty"`
	// Type is what has to be typed to go on, for what can't be got back.
	Type *TypeToGoOn `json:"type,omitempty"`
	// TypeWhen is a bool input: the value is typed only while it is given.
	TypeWhen string `json:"typeWhen,omitempty"`
	// TypeIf narrows Type by the plan's answer: the value is typed only where
	// it holds, and where the answer holds nothing at its path. A zae older
	// than it asks for the value every time.
	TypeIf *When `json:"typeIf,omitempty"`
	// Stop ends the command where it holds for the plan's answer: the plan is
	// shown, and nothing is asked or sent, with --yes too. A zae older than it
	// asks and sends, so the service refuses the call itself as well.
	Stop *When `json:"stop,omitempty"`
	// Done says there is nothing to do where it holds for the plan's answer:
	// the plan is shown, nothing is asked or sent, with --yes too, and the
	// command ends with 0. It goes by is alone, holds only where the answer
	// has a value at its path, and stands beside no wait. A zae older than it
	// asks and sends, so the service answers such a call as one that changed
	// nothing.
	Done *When `json:"done,omitempty"`
	// Bind sends what the plan was about with the change, so that the service
	// refuses it (409) where the command's words stand for another by then. A
	// zae older than it sends the call without.
	Bind *Bind `json:"bind,omitempty"`
}

// Bind is an id of the plan's answer that goes with the command's own call:
// Plan the path to it, Query the parameter that carries it.
type Bind struct {
	Plan  string `json:"plan"`
	Query string `json:"query"`
}

// TypeToGoOn names the value that has to be typed: an input's, or one of the
// plan's answer.
type TypeToGoOn struct {
	Input string `json:"input,omitempty"`
	Plan  string `json:"plan,omitempty"`
}

// Output says how an answer is shown. It is one part — a table, fields or
// sentences — or sections, parts printed one after another.
type Output struct {
	// Items is the path to a table's rows; nil with Columns given, the answer
	// itself is the rows.
	Items   *string `json:"items,omitempty"`
	Columns Columns `json:"columns,omitempty"`
	Fields  []Field `json:"fields,omitempty"`
	Lines   []Line  `json:"lines,omitempty"`

	Sections []Section `json:"sections,omitempty"`
	// File: the command answers with a file to write (members.go).
	File FileOut `json:"file,omitempty"`
	// Follow is what --follow follows.
	Follow *Follow `json:"follow,omitempty"`
	// Refusal is RefusalFull where the service's sentence is printed in full
	// when it refuses the command, and not cut to a line's length. A command's
	// own output says it, and no section of one.
	Refusal string `json:"refusal,omitempty"`
}

// RefusalFull is the one value Output.Refusal has.
const RefusalFull = "full"

// Column is a table's column: a heading and a path in a row.
type Column struct {
	Heading string            `json:"heading"`
	Path    string            `json:"path"`
	Format  string            `json:"format,omitempty"`
	Values  map[string]string `json:"values,omitempty"`
	// Each is set where the columns are one sentence for each row, and no
	// column (members.go).
	Each *string `json:"-"`
}

// Field is a line of a label and a value.
type Field struct {
	Label  string            `json:"label"`
	Path   string            `json:"path"`
	Format string            `json:"format,omitempty"`
	Values map[string]string `json:"values,omitempty"`
	When   *When             `json:"when,omitempty"`
}

// Line is a sentence: its text, and where it is printed only sometimes, when.
// Values name, for a path, the words its values are written as.
type Line struct {
	Text   string                       `json:"text"`
	When   *When                        `json:"when,omitempty"`
	Values map[string]map[string]string `json:"values,omitempty"`
}

// Section is one part of several, with a title above it where it has one.
type Section struct {
	Title string `json:"title,omitempty"`
	When  *When  `json:"when,omitempty"`
	Output
}

// When holds a path and one of is, the values for which it holds; not, the
// values for which it doesn't; or set, true where the path holds a value
// that is not null, empty, 0 or false. With names a bool input that has to be
// given as well. A zae older than it goes by the rest of the when, so it
// shows a part of a plan it doesn't need to, and leaves none out.
type When struct {
	Path string    `json:"path"`
	Is   OneOrMany `json:"is,omitempty"`
	Not  OneOrMany `json:"not,omitempty"`
	Set  *bool     `json:"set,omitempty"`
	With string    `json:"with,omitempty"`
}

// Conditioned reports whether a when asks anything of an answer: it has one
// of is, not and set.
func (w *When) Conditioned() bool {
	return w != nil && (len(w.Is) > 0 || len(w.Not) > 0 || w.Set != nil)
}

// namesValues reports whether a when goes by is alone, with at least one value
// and none of them null.
func (w *When) namesValues() bool {
	null := func(v json.RawMessage) bool { return string(v) == "null" }
	return len(w.Is) > 0 && !slices.ContainsFunc(w.Is, null) && w.Not == nil && w.Set == nil
}

// OneOrMany is a list of values, or one value written without the list.
type OneOrMany []json.RawMessage

func (o *OneOrMany) UnmarshalJSON(b []byte) error {
	var many []json.RawMessage
	if json.Unmarshal(b, &many) == nil {
		*o = many
		return nil
	}
	*o = OneOrMany{json.RawMessage(append([]byte(nil), b...))}
	return nil
}

// Follow is what --follow follows: a path at the service that sends
// server-sent events, and the path, or paths, whose values together are a
// row's key in the command's own answer.
type Follow struct {
	Stream string    `json:"stream"`
	Key    OneOrPath `json:"key,omitempty"`
}

// OneOrPath is a list of paths, or one path written without the list.
type OneOrPath []string

func (o *OneOrPath) UnmarshalJSON(b []byte) error {
	var many []string
	if json.Unmarshal(b, &many) == nil {
		*o = many
		return nil
	}
	var one string
	if err := json.Unmarshal(b, &one); err != nil {
		return errors.New("key is a path, or a list of paths")
	}
	*o = OneOrPath{one}
	return nil
}

// Page says how a list is paged. The inputs it names are filled by zae, from
// --limit and --all, and take no flag of their own.
type Page struct {
	// Size is the input that carries how many; Default how many where
	// --limit says nothing, 50 where it names none; Max the most --limit
	// takes, 500 where it names none and never more.
	Size    string `json:"size,omitempty"`
	Default int    `json:"default,omitempty"`
	Max     int    `json:"max,omitempty"`
	// Offset or Cursor is the input that carries where the next page starts.
	Offset string `json:"offset,omitempty"`
	Cursor string `json:"cursor,omitempty"`
	// Next is the path to the next cursor in the answer; Total the path to
	// the count of all, where the service gives one.
	Next  string `json:"next,omitempty"`
	Total string `json:"total,omitempty"`
}

// Wait is what --wait follows once the call is answered.
type Wait struct {
	// Read is made every 5 seconds.
	Read *Read `json:"read,omitempty"`
	// Until is a path in the read's answer and the value that ends the wait,
	// which may be "{answer.<path>}", a value of the call's own answer.
	Until *When `json:"until,omitempty"`
	// Failed is a path and the values that end the wait as failed, read only
	// on the read where Until holds.
	Failed *When `json:"failed,omitempty"`
	// Output, or As, is what is printed of the read where the wait ends, or
	// its time is up. A when in it may name "{answer.<path>}" too.
	Output *Output `json:"output,omitempty"`
	As     string  `json:"as,omitempty"`
	// Limit is how long it waits where --timeout says nothing.
	Limit Duration `json:"limit,omitempty"`
}

// Duration is a length of time in a descriptor: a number of seconds, or a
// string such as "90s" or "10m".
type Duration time.Duration

func (d *Duration) UnmarshalJSON(b []byte) error {
	var seconds float64
	if json.Unmarshal(b, &seconds) == nil {
		*d = Duration(seconds * float64(time.Second))
		return nil
	}
	var text string
	if err := json.Unmarshal(b, &text); err != nil {
		return errors.New("a duration is a number of seconds, or a string such as \"90s\"")
	}
	parsed, err := time.ParseDuration(text)
	if err != nil {
		return errors.New("a duration is a number of seconds, or a string such as \"90s\"")
	}
	*d = Duration(parsed)
	return nil
}

func (d Duration) MarshalJSON() ([]byte, error) {
	return json.Marshal(time.Duration(d).Seconds())
}

// Check is one declared check: a read `zae doctor --sign-in` makes. Role is
// who may run it; one that names none is anybody's who signs in.
type Check struct {
	Name string `json:"name"`
	Path string `json:"path"`
	Role string `json:"role,omitempty"`
}

// Descriptor is one service of the document.
type Descriptor struct {
	// CapabilityVersion is the version the descriptor is of, as a document
	// of version 2 names it: 2, or 1. A document of version 1 names none.
	CapabilityVersion int    `json:"capabilityVersion,omitempty"`
	Service           string `json:"service"`
	// Kind is platform or addon, as portal-api writes it.
	Kind    string `json:"kind"`
	Version string `json:"version"`
	// ProxyKey is the app-registry key the portal proxies this service under
	// (/api/portal/apps/<key>/…). Optional; defaults to the service name.
	ProxyKey string `json:"proxyKey,omitempty"`
	// Base is a platform service's path on the instance's own origin, under
	// which its commands' paths lie. zae calls one only for a service the
	// document marks platform.
	Base     string    `json:"base,omitempty"`
	Commands []Command `json:"commands"`
	Checks   []Check   `json:"checks"`
	Topics   []string  `json:"topics"`
	// Answered is false where portal-api names a platform service it could
	// take no descriptor of (R.C28), and Why says why: "no answer", or "left
	// out" where its descriptor broke a rule. A service that answered carries
	// neither, as every service of a portal-api before R.C28 does.
	Answered *bool  `json:"answered,omitempty"`
	Why      string `json:"why,omitempty"`
}

// NotAnswered reports whether the document names the service as a platform
// service that did not answer (R.C28): its commands can't run now, and its
// checks did not run. Only a service the document marks platform is named
// so; a name the document holds twice is nobody's, and is answered as such
// (ServiceRules).
func (d *Document) NotAnswered(s *Descriptor) bool {
	if !d.Platform(s) || s.Answered == nil || *s.Answered {
		return false
	}
	twice := 0
	for i := range d.Services {
		if d.Services[i].Service == s.Service {
			twice++
		}
	}
	return twice == 1
}

// LeftOut reports whether a service named as not answered was left out by
// the platform for a rule its descriptor broke, rather than not read.
func (s *Descriptor) LeftOut() bool { return s.Why == "left out" }

// NotAnsweredLine is the line for a command of a service the document names
// as not answered, without the "zae: " every line of zae's starts with. What
// it names comes from the document, so whoever prints it writes control
// characters as spaces.
func (s *Descriptor) NotAnsweredLine() string {
	if s.LeftOut() {
		return fmt.Sprintf("the platform left %s's descriptor out, so its commands can't run; portal-api's log says why; nothing was sent", s.Service)
	}
	return fmt.Sprintf("%s did not answer the platform, so its commands can't run now; nothing was sent", s.Service)
}

// NotAnsweredCheckLine is the doctor's line for a service the document names
// as not answered: its declared checks did not run.
func (s *Descriptor) NotAnsweredCheckLine() string {
	if s.LeftOut() {
		return fmt.Sprintf("%s: its descriptor was left out, so its declared checks did not run", s.Service)
	}
	return fmt.Sprintf("%s: did not answer, so its declared checks did not run", s.Service)
}

// Auth is how a CLI signs in to this instance. zae cannot guess either half:
// a shared realm registers per-instance clients, and the issuer may live
// under a path prefix on the instance's own origin — so the instance says
// both. Absent on an instance that predates the field, or that has nothing to
// sign in to; `zae login` then needs --issuer and --client-id.
type Auth struct {
	Issuer   string `json:"issuer"`
	ClientID string `json:"clientId"`
}

// Usable reports whether the instance said enough to attempt a login.
func (a *Auth) Usable() bool { return a != nil && a.Issuer != "" && a.ClientID != "" }

// Document is the discovery document, in the version the instance answered.
type Document struct {
	CapabilityVersion int          `json:"capabilityVersion"`
	Auth              *Auth        `json:"auth,omitempty"`
	Services          []Descriptor `json:"services"`
	// Newer lists the commands the document leaves out because they need a
	// newer version of the descriptor than the document is of, each named as
	// `zae require` names one: portal.people.add.
	Newer []string `json:"newer,omitempty"`
}

// UnmarshalJSON reads the document service by service: one that is no
// service at all — its name no text, its commands no list — is left out, and
// the others stay.
func (d *Document) UnmarshalJSON(b []byte) error {
	var raw struct {
		CapabilityVersion int               `json:"capabilityVersion"`
		Auth              *Auth             `json:"auth"`
		Services          []json.RawMessage `json:"services"`
		Newer             []string          `json:"newer"`
	}
	if err := json.Unmarshal(b, &raw); err != nil {
		return err
	}
	*d = Document{CapabilityVersion: raw.CapabilityVersion, Auth: raw.Auth, Newer: raw.Newer, Services: []Descriptor{}}
	for _, one := range raw.Services {
		var s Descriptor
		if json.Unmarshal(one, &s) == nil && s.Service != "" {
			d.Services = append(d.Services, s)
		}
	}
	return nil
}

// Fetch errors are typed so callers can map them to exit codes without
// parsing strings.

// ErrUnsupported: the instance answered, but does not serve discovery — it
// predates the feature. zae cannot know what it offers.
var ErrUnsupported = errors.New("instance does not implement capability discovery")

// ErrUnreachable: no answer at all (connect, TLS, timeout). Also "cannot
// know" — and emphatically not "removed".
var ErrUnreachable = errors.New("capability discovery unreachable")

// ErrSchema: the instance speaks a newer schema major than this binary.
var ErrSchema = errors.New("capability schema newer than this zae")

// maxDocument bounds the discovery document. portal-api bounds each
// descriptor it puts into it — 256 KiB an addon's, 1 MiB a platform
// service's — so a document of a few of each stays far below this, and one
// that goes past it is no document zae reads.
const maxDocument = 8 << 20

// Fetch retrieves the discovery document from a public instance URL. It asks
// for the newest version zae knows; a portal-api that knows version 1 alone
// doesn't read the question and answers version 1, which is read as such.
//
// No redirect is followed: the document says where zae sends the admin's
// bearer, so it is the instance's own answer or none — not what another
// host, or the same one without TLS, serves in its name.
func Fetch(ctx context.Context, base string) (*Document, error) {
	client := &http.Client{Timeout: 10 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	target := fmt.Sprintf("%s%s?capabilityVersion=%d", strings.TrimRight(base, "/"), Path, SchemaVersion)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnreachable, err)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnreachable, err)
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == 200:
	case resp.StatusCode == 404 || resp.StatusCode == 401:
		return nil, ErrUnsupported
	case resp.StatusCode >= 300 && resp.StatusCode < 400:
		return nil, fmt.Errorf("%w: discovery answered with a redirect (%d) to %q, which zae doesn't follow — is that the instance's address?",
			ErrUnreachable, resp.StatusCode, resp.Header.Get("Location"))
	default:
		return nil, fmt.Errorf("%w: discovery answered %d", ErrUnreachable, resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxDocument+1))
	switch {
	case err != nil:
		return nil, fmt.Errorf("%w: the discovery document broke off: %v", ErrUnreachable, err)
	case len(raw) > maxDocument:
		return nil, fmt.Errorf("%w: the discovery document is larger than %d MiB", ErrUnreachable, maxDocument>>20)
	}
	var d Document
	if err := json.Unmarshal(raw, &d); err != nil {
		return nil, fmt.Errorf("%w: invalid discovery document: %v", ErrUnreachable, err)
	}
	if d.CapabilityVersion > SchemaVersion {
		return &d, fmt.Errorf("%w: instance speaks v%d, this zae speaks v%d", ErrSchema, d.CapabilityVersion, SchemaVersion)
	}
	d.settle()
	return &d, nil
}

// settle makes the document say of each service what it is, once: which
// version its descriptor is of, and nothing a descriptor of version 1 never
// declared.
//
// In a document of version 1 every service is of version 1, whatever it
// names: such a document comes from a portal-api that reads every descriptor
// as one of version 1. In a document of version 2 a service is of the version
// it names.
func (d *Document) settle() {
	if d.CapabilityVersion < 2 {
		d.Newer = nil
	}
	for i := range d.Services {
		s := &d.Services[i]
		if d.CapabilityVersion < 2 || s.CapabilityVersion != 2 {
			s.CapabilityVersion = 1
			for j, c := range s.Commands {
				s.Commands[j] = Command{Name: c.Name, Summary: c.Summary, Method: c.Method, Path: c.Path, Role: c.Role}
			}
			for j := range s.Checks {
				s.Checks[j].Role = ""
			}
		}
	}
}

// Platform reports whether zae calls the service at its base on the
// instance's own origin: only where the document is of version 2 and marks it
// platform. A document of version 1 reaches nothing but the app proxy, and
// what a service says of itself there was never checked by anyone.
func (d *Document) Platform(s *Descriptor) bool {
	return d.CapabilityVersion >= 2 && s.Kind == "platform"
}

// Lookup is the answer to "does this instance offer <service> <command>?".
type Lookup struct {
	Service *Descriptor // nil when the service is not declared
	Command *Command    // nil when the service is declared but not the command
	// Words is how many of the words given are the command's name; the rest
	// are its arguments.
	Words int
}

// Service finds a service by its name. Matching is exact — a CLI that
// fuzzy-matches would run a command the script did not name.
func (d *Document) Service(name string) *Descriptor {
	for i := range d.Services {
		if d.Services[i].Service == name {
			return &d.Services[i]
		}
	}
	return nil
}

// Find resolves a service and the words after it against the document: the
// service's commands are matched against the words, the longest name first,
// so `people add mia` runs "people add" with mia as its first argument, and
// `people` runs "people". Both nil means the service is absent; Service set
// and Command nil means the command is.
//
// A command of version 1 has a name of one word, and is matched by the first
// word alone.
func (d *Document) Find(service string, words ...string) Lookup {
	s := d.Service(service)
	if s == nil {
		return Lookup{}
	}
	most := len(words)
	if most > 3 {
		most = 3
	}
	if s.CapabilityVersion < 2 && most > 1 {
		most = 1
	}
	for n := most; n >= 1; n-- {
		name := strings.Join(words[:n], " ")
		for j := range s.Commands {
			if s.Commands[j].Name == name {
				return Lookup{Service: s, Command: &s.Commands[j], Words: n}
			}
		}
	}
	return Lookup{Service: s}
}

// FindDotted resolves a command as `zae require` names one, with dots
// between its words: portal.people.add, the first word the service.
func (d *Document) FindDotted(service, dotted string) Lookup {
	s := d.Service(service)
	if s == nil {
		return Lookup{}
	}
	// A command of version 1 may hold a dot in its one word: the name as it
	// is written is tried first.
	for _, name := range []string{dotted, strings.ReplaceAll(dotted, ".", " ")} {
		for j := range s.Commands {
			if s.Commands[j].Name == name {
				return Lookup{Service: s, Command: &s.Commands[j], Words: strings.Count(name, " ") + 1}
			}
		}
	}
	return Lookup{Service: s}
}

// NeedsNewer reports whether the document leaves the command out because it
// needs a newer version of the descriptor than this zae asked for: the words
// given, or the first of them, name one of its newer commands.
func (d *Document) NeedsNewer(service string, words ...string) (string, bool) {
	most := len(words)
	if most > 3 {
		most = 3
	}
	for n := most; n >= 1; n-- {
		dotted := service + "." + strings.Join(words[:n], ".")
		for _, name := range d.Newer {
			if name == dotted {
				return strings.Join(words[:n], " "), true
			}
		}
	}
	return "", false
}

// ServiceNames lists what the instance declares, sorted, for error messages
// that say what IS there rather than only what is not.
func (d *Document) ServiceNames() []string {
	out := make([]string, 0, len(d.Services))
	for _, s := range d.Services {
		out = append(out, s.Service)
	}
	sort.Strings(out)
	return out
}

// CommandNames lists a service's declared commands in declaration order —
// the order the service chose is usually the order that reads well.
func (s *Descriptor) CommandNames() []string {
	out := make([]string, 0, len(s.Commands))
	for _, c := range s.Commands {
		out = append(out, c.Name)
	}
	return out
}

// Command finds a command of the service by its whole name.
func (s *Descriptor) Command(name string) *Command {
	for j := range s.Commands {
		if s.Commands[j].Name == name {
			return &s.Commands[j]
		}
	}
	return nil
}

// Param finds an input of the command by its name.
func (c *Command) Param(name string) *Param {
	for i := range c.Params {
		if c.Params[i].Name == name {
			return &c.Params[i]
		}
	}
	return nil
}

// Paged reports whether zae fills the input itself, from --limit and --all.
func (c *Command) Paged(name string) bool {
	return c.Page != nil && name != "" && (name == c.Page.Size || name == c.Page.Offset || name == c.Page.Cursor)
}
