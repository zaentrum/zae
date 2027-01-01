package capability

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"unicode"
)

// The rules of whose descriptor it is, as zae holds them.
//
// portal-api holds every descriptor to these before it writes the document,
// and leaves out one that breaks them. zae holds to the same all the same: it
// may meet a portal-api older than the rules, or one that is not portal-api
// at all, and what the document describes is a call zae makes with the
// admin's own bearer. So a command that breaks a rule is not run: zae sends
// nothing, reads no file, and says which rule.

// Broken is the rule a service or a command breaks.
type Broken int

const (
	// NameTwice: the document holds two services of one name. zae runs
	// neither's commands, and answers as for a command not offered.
	NameTwice Broken = iota + 1
	// KeptName: the service is called by a platform service's name without
	// being the platform's, or by a word zae keeps for its own commands.
	KeptName
	// AddonBase: a service the document does not mark platform names a base.
	AddonBase
	// SharedProxyKey: two services are reached under one proxy key.
	SharedProxyKey
	// LeavesService: a path, a base or a proxy key can leave the service it
	// is declared for.
	LeavesService
	// DefaultFilled: a file or a secret input has a default.
	DefaultFilled
	// NewerSchema: the command is declared in a way this zae cannot read.
	NewerSchema
	// SecretInAddress: a secret input would go into a path or a query — or
	// has no body to go into.
	SecretInAddress
	// ReadChanges: a read — of a plan, of a wait — declares a body that is
	// no GraphQL query. A read changes nothing.
	ReadChanges
	// FollowChanges: the command declares a stream to follow, and its own
	// call is no read. What is followed is called again.
	FollowChanges
	// QuestionUnclear: what the command declares of its question can't be
	// held to: a condition on a plan it has not, or on an input it has not.
	// Read as if it weren't there, it would be a weaker question, or none.
	QuestionUnclear
	// Misdeclared: what the command declares of its output or its watch is
	// wrong (members.go).
	Misdeclared
)

// RuleError is a rule broken, with what the line that says so names.
type RuleError struct {
	Rule    Broken
	Service string
	Other   string // SharedProxyKey: the other service
	Key     string // SharedProxyKey: the key both are reached under
	Command string
	Input   string // DefaultFilled, SecretInAddress: the input
	Path    string // LeavesService: the path
	Read    string // ReadChanges: whose read it is, plan or wait
	Detail  string // QuestionUnclear, Misdeclared: what is declared, after "declares"
}

// Error is the line of the specification's words for the rule, without the
// "zae: " every line of zae's starts with. What it names comes from the
// document, so whoever prints it writes control characters as spaces.
func (e *RuleError) Error() string {
	switch e.Rule {
	case NameTwice:
		return fmt.Sprintf("not offered: this instance declares %s twice, so zae runs neither", e.Service)
	case KeptName:
		if platformNames[e.Service] {
			return fmt.Sprintf("not offered: this instance declares %s as an addon's, and zae runs %s only as the platform's own", e.Service, e.Service)
		}
		return fmt.Sprintf("not offered: %s is a word zae keeps for commands of its own, so zae runs no declared service of that name", e.Service)
	case AddonBase:
		return fmt.Sprintf("%s is an addon and names a base of its own, which zae never calls; nothing was sent", e.Service)
	case SharedProxyKey:
		return fmt.Sprintf("%s and %s are reached under one proxy key, %s, so zae runs neither's commands; nothing was sent", e.Service, e.Other, e.Key)
	case LeavesService:
		return fmt.Sprintf("%s declares the path %s, which can leave its service; nothing was sent", e.subject(), e.Path)
	case DefaultFilled:
		return fmt.Sprintf("%s declares a default for %s, which zae fills only from this command line; nothing was sent", e.subject(), e.Input)
	case NewerSchema:
		return fmt.Sprintf("this instance declares %s in a newer capability schema; update zae", e.subject())
	case SecretInAddress:
		return fmt.Sprintf("%s declares the secret %s where an address would carry it, and zae sends a secret in a body alone; nothing was sent", e.subject(), e.Input)
	case ReadChanges:
		return fmt.Sprintf("%s declares a read for its %s that is neither a GET nor a GraphQL query, and a read changes nothing; nothing was sent", e.subject(), e.Read)
	case FollowChanges:
		return fmt.Sprintf("%s declares a stream to follow and is no read: its call is neither a GET nor a GraphQL query, or it asks first. What is followed is called again, so it changes nothing; nothing was sent", e.subject())
	case QuestionUnclear, Misdeclared:
		return fmt.Sprintf("%s declares %s; nothing was sent", e.subject(), e.Detail)
	}
	return "the descriptor breaks a rule"
}

func (e *RuleError) subject() string {
	if e.Command == "" {
		return e.Service
	}
	return e.Service + " " + e.Command
}

// platformNames are the names of the platform's own services. A service so
// called is run only where the document marks it platform.
var platformNames = map[string]bool{"portal": true, "catalog": true, "chino": true}

// keptWords are the words zae keeps for commands of its own: those a zae of
// version 1 keeps, and those only a newer one does. No declared service is
// run under one, whichever document names it — a portal-api older than the
// rules leaves none of them out.
var keptWords = map[string]bool{
	"login": true, "logout": true, "whoami": true, "doctor": true, "discover": true, "require": true,
	"addon": true, "platform": true, "setup": true, "debug": true, "version": true, "help": true,
	"backup": true, "machine": true,
}

// OwnFlags are zae's own flags for a declared command. No input that takes a
// flag has one of their names, nor one that ends in -file or -stdin.
var OwnFlags = map[string]bool{
	"url": true, "json": true, "yes": true, "limit": true, "all": true, "output": true, "force": true,
	"follow": true, "wait": true, "timeout": true, "help": true,
	"arg": true, "query": true, "data": true,
}

// FlagName is an input's flag: its name in kebab-case, --proxy-url for
// proxyUrl.
func FlagName(input string) string {
	var b strings.Builder
	for i, r := range input {
		if unicode.IsUpper(r) {
			if i > 0 {
				b.WriteByte('-')
			}
			r = unicode.ToLower(r)
		}
		b.WriteRune(r)
	}
	return b.String()
}

// PathRule is the rule of a path, for every path a descriptor declares: a
// command's, a read's in plan and wait, a stream's and a check's, and for a
// platform service's base. It starts with /; it has no //, no . or ..
// segment, spelled out or percent-encoded, no \ and no encoded / or \; it
// names no scheme or host; it has no # fragment, no space and no control
// character. A query is allowed.
//
// It holds a path to the service it is declared for, whatever a proxy in
// front of the platform does with dot segments.
//
// A path is printable ASCII and nothing else, as it is written and once it is
// decoded. So nothing in it is a dot or a slash only to whoever reads it in
// another form of the text — the two dot leader, the small reverse solidus,
// a full-width full stop, a dot in more bytes than it takes — nothing in it
// turns the direction of a line or takes no room in it, and no control
// character is in it, spelled out or encoded.
//
// What a proxy may read as a dot segment is refused in every spelling of it:
// spelled out, percent-encoded, encoded twice — a path holds no % once it is
// decoded — and with a parameter after it, /a/.;x/b, which some servers take
// off before they resolve the segment. portal-api holds every descriptor to
// the same rule, in the same words.
func PathRule(p string) error {
	switch {
	case !strings.HasPrefix(p, "/"):
		return errors.New("must start with '/'")
	case strings.Contains(p, "//"):
		return errors.New("must not contain '//'")
	case strings.Contains(p, "://"):
		return errors.New("must not carry a scheme")
	case strings.ContainsAny(p, "\\# "):
		return errors.New("must not contain spaces, fragments or backslashes")
	case !printableASCII(p):
		return errors.New("must hold printable ASCII only")
	}
	path := p
	if i := strings.IndexByte(path, '?'); i >= 0 {
		path = path[:i]
	}
	lower := strings.ToLower(path)
	if strings.Contains(lower, "%2f") || strings.Contains(lower, "%5c") {
		return errors.New("must not contain an encoded '/' or '\\'")
	}
	decoded, err := url.PathUnescape(path)
	switch {
	case err != nil:
		return errors.New("contains an invalid percent-escape")
	case strings.Contains(decoded, "%"):
		return errors.New("must not contain an encoded '%'")
	case !printableASCII(decoded):
		return errors.New("must hold printable ASCII only once it is decoded")
	case strings.Contains(decoded, ".."):
		return errors.New("must not contain '..'")
	}
	for _, seg := range strings.Split(decoded, "/") {
		if name, _, _ := strings.Cut(seg, ";"); name == "." || name == ".." {
			return errors.New("must not contain a '.' or '..' segment")
		}
	}
	return nil
}

// printableASCII reports whether s holds nothing but the characters from the
// space to the tilde: no control character, and no byte past ASCII.
func printableASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] > 0x7e {
			return false
		}
	}
	return true
}

// hasControl reports a control character: C0, DEL or C1.
func hasControl(s string) bool {
	for _, r := range s {
		if r < 0x20 || (r >= 0x7f && r <= 0x9f) {
			return true
		}
	}
	return false
}

// OneSegment reports whether s can stand as one segment of a path as it is:
// a proxy key, which zae puts between the app proxy's address and a
// command's path. It is not empty, . or .., and holds nothing a proxy could
// read as the end of the segment.
func OneSegment(s string) bool {
	return s != "" && s != "." && s != ".." && !hasControl(s) && !strings.ContainsAny(s, "/\\%?#; ")
}

// Key is the key a service is reached under through the portal's app proxy:
// its proxyKey, or where it names none its service.
func (s *Descriptor) Key() string {
	if s.ProxyKey != "" {
		return s.ProxyKey
	}
	return s.Service
}

// ServiceRules holds a service of the document to the rules that are the
// service's: nil where zae runs its commands.
func (d *Document) ServiceRules(s *Descriptor) *RuleError {
	platform := d.Platform(s)
	twice := 0
	for i := range d.Services {
		if d.Services[i].Service == s.Service {
			twice++
		}
	}
	switch {
	case twice > 1:
		return &RuleError{Rule: NameTwice, Service: s.Service}
	case keptWords[s.Service] || (platformNames[s.Service] && !platform):
		return &RuleError{Rule: KeptName, Service: s.Service}
	case platform:
		// A platform service is called at its base on the instance's own
		// origin: the base is a path of its own, and nothing more.
		if PathRule(s.Base) != nil || strings.ContainsAny(s.Base, "?{}") {
			return &RuleError{Rule: LeavesService, Service: s.Service, Path: s.Base}
		}
		return nil
	case s.Base != "":
		return &RuleError{Rule: AddonBase, Service: s.Service}
	}
	// An addon is reached under its proxy key, and under no other's.
	key := s.Key()
	for i := range d.Services {
		o := &d.Services[i]
		if o != s && !d.Platform(o) && o.Key() == key {
			return &RuleError{Rule: SharedProxyKey, Service: s.Service, Other: o.Service, Key: key}
		}
	}
	if !OneSegment(key) {
		return &RuleError{Rule: LeavesService, Service: s.Service, Path: key}
	}
	return nil
}

// CommandRules holds a command to the rules that are a command's: nil where
// zae runs it.
func (s *Descriptor) CommandRules(c *Command) *RuleError {
	if c.Unreadable != "" && s.CapabilityVersion >= 2 {
		return &RuleError{Rule: NewerSchema, Service: s.Service, Command: c.Name}
	}
	leaves := func(p string) *RuleError {
		if PathRule(p) != nil {
			return &RuleError{Rule: LeavesService, Service: s.Service, Command: c.Name, Path: p}
		}
		return nil
	}
	if err := leaves(c.Path); err != nil {
		return err
	}
	// Every path the command declares.
	paths := []string{c.Path}
	if c.Confirm != nil && c.Confirm.Plan != nil {
		paths = append(paths, c.Confirm.Plan.Path)
	}
	if c.Wait != nil && c.Wait.Read != nil {
		paths = append(paths, c.Wait.Read.Path)
	}
	if c.Output != nil && c.Output.Follow != nil {
		paths = append(paths, c.Output.Follow.Stream)
	}
	if w := c.Watch; w != nil && w.Read != nil {
		paths = append(paths, w.Read.Path)
		if w.Read.Path != "" {
			if err := leaves(w.Read.Path); err != nil {
				return err
			}
		}
	}
	for _, p := range c.Params {
		if (p.Type == "file" || p.Secret) && len(p.Default) > 0 && string(p.Default) != "null" {
			return &RuleError{Rule: DefaultFilled, Service: s.Service, Command: c.Name, Input: p.Name}
		}
		if p.Secret && c.secretInAddress(&p, paths) {
			return &RuleError{Rule: SecretInAddress, Service: s.Service, Command: c.Name, Input: p.Name}
		}
	}
	for _, read := range []struct {
		what string
		r    *Read
	}{{"plan", c.plan()}, {"wait", c.waitRead()}} {
		if read.r == nil {
			continue
		}
		if read.r.Path != "" {
			if err := leaves(read.r.Path); err != nil {
				return err
			}
		}
		// A read is a GET at its path, or a body that holds a GraphQL
		// query: it is made before the question, and again and again while
		// zae waits.
		if body := read.r.Body; len(body) > 0 && string(body) != "null" {
			if _, query := GraphQLBody(body); !query {
				return &RuleError{Rule: ReadChanges, Service: s.Service, Command: c.Name, Read: read.what}
			}
		}
	}
	if c.Output != nil && c.Output.Follow != nil {
		if err := leaves(c.Output.Follow.Stream); err != nil {
			return err
		}
		// What is followed is called again — at each event, and each time
		// its stream is opened again — so it changes nothing: a GET or a
		// GraphQL query, and no question before it. The command is not run
		// at all, with --follow or without: portal-api leaves such a
		// descriptor out, and one that comes through it all the same is not
		// one whose words zae goes by.
		if !c.Reads() {
			return &RuleError{Rule: FollowChanges, Service: s.Service, Command: c.Name}
		}
	}
	if detail := s.unclear(c); detail != "" {
		return &RuleError{Rule: QuestionUnclear, Service: s.Service, Command: c.Name, Detail: detail}
	}
	if detail := s.misdeclared(c); detail != "" {
		return &RuleError{Rule: Misdeclared, Service: s.Service, Command: c.Name, Detail: detail}
	}
	return nil
}

// unclear is what a command declares of its question, or of what is shown
// with an input, that can't be held to: "" for nothing.
func (s *Descriptor) unclear(c *Command) string {
	var whens []*When
	if q := c.Confirm; q != nil {
		// An input it hasn't is never given, and the value never typed.
		if q.TypeWhen != "" {
			if p := c.Param(q.TypeWhen); p == nil || p.Type != "bool" {
				return "confirm.typeWhen " + q.TypeWhen + ", which is no bool input of it"
			}
		}
		for _, one := range []struct {
			name string
			w    *When
		}{{"stop", q.Stop}, {"done", q.Done}, {"typeIf", q.TypeIf}} {
			switch {
			case one.w == nil:
				continue
			case q.Plan == nil:
				return "confirm." + one.name + " and no plan it could go by"
			case strings.TrimSpace(one.w.Path) == "" || !one.w.Conditioned():
				return "confirm." + one.name + " without a path and one of is, not and set"
			}
			whens = append(whens, one.w)
		}
		// Where done holds nothing is sent and the command ends well, so it
		// names the values that say so: with not or set, an answer that
		// doesn't say would be one of them.
		if d := q.Done; d != nil {
			if !d.namesValues() {
				return "confirm.done without is, the values that say there is nothing to do, none of them null, and no not or set"
			}
			// What --wait waits for was never begun.
			if c.Wait != nil {
				return "confirm.done and a wait, for what would never have begun"
			}
		}
		if q.TypeIf != nil && q.Type == nil {
			return "confirm.typeIf and no type, the value to be typed"
		}
		if q.Bind != nil {
			if detail := c.unboundBy(q.Bind); detail != "" {
				return detail
			}
		}
	}
	// What is printed of the command, its own or borrowed with as.
	borrowed := func(o *Output, as string) {
		if other := s.Command(as); as != "" && other != nil {
			whens = append(whens, other.Output.whens()...)
		}
		whens = append(whens, o.whens()...)
	}
	borrowed(c.Output, "")
	if p := c.plan(); p != nil {
		borrowed(p.Output, p.As)
	}
	if w := c.Wait; w != nil {
		whens = append(whens, w.Until, w.Failed)
		borrowed(w.Output, w.As)
	}
	if w := c.Watch; w != nil {
		whens = append(whens, w.Row, w.Until, w.Failed)
		if w.Read != nil {
			borrowed(w.Read.Output, w.Read.As)
		}
	}
	for _, w := range whens {
		if w == nil || w.With == "" {
			continue
		}
		if p := c.Param(w.With); p == nil || p.Type != "bool" {
			return "a when with " + w.With + ", which is no bool input of it"
		}
	}
	return ""
}

// bindName is the form of the parameter a bind names.
var bindName = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9]{0,63}$`)

// unboundBy is why a bind doesn't hold the call to its plan: "" where it
// does. Its parameter is its own: with an input of that name, or a query of
// the path that has it, the service would be given two, and could go by the
// other.
func (c *Command) unboundBy(b *Bind) string {
	switch {
	case c.Confirm.Plan == nil:
		return "confirm.bind and no plan whose answer it could send"
	case strings.TrimSpace(b.Plan) == "":
		return "confirm.bind without a path in the plan's answer"
	case !bindName.MatchString(b.Query):
		return "confirm.bind without a query parameter of letters and digits"
	}
	taken := false
	for i := range c.Params {
		taken = taken || strings.EqualFold(c.Params[i].Name, b.Query)
	}
	if p := c.Page; p != nil {
		for _, name := range []string{p.Size, p.Offset, p.Cursor} {
			taken = taken || strings.EqualFold(name, b.Query)
		}
	}
	_, query, _ := strings.Cut(c.Path, "?")
	for _, pair := range strings.FieldsFunc(query, func(r rune) bool { return r == '&' || r == ';' }) {
		name, _, _ := strings.Cut(pair, "=")
		plain, err := url.QueryUnescape(name)
		// A name an input fills may be any.
		taken = taken || err != nil || strings.Contains(plain, "{") || strings.EqualFold(plain, b.Query)
	}
	if taken {
		return "confirm.bind with the query parameter " + b.Query + ", which something else of it may carry"
	}
	return ""
}

// whens are every when of an output, its sections' included.
func (o *Output) whens() []*When {
	if o == nil {
		return nil
	}
	var out []*When
	for i := range o.Lines {
		out = append(out, o.Lines[i].When)
	}
	for i := range o.Fields {
		out = append(out, o.Fields[i].When)
	}
	for i := range o.Sections {
		out = append(append(out, o.Sections[i].When), o.Sections[i].Output.whens()...)
	}
	return out
}

func (c *Command) plan() *Read {
	if c.Confirm == nil {
		return nil
	}
	return c.Confirm.Plan
}

func (c *Command) waitRead() *Read {
	if c.Wait == nil {
		return nil
	}
	return c.Wait.Read
}

// secretInAddress reports whether a secret input would leave a body: it is
// declared in the path or in the query, a declared path names it, or the
// command's call carries no body at all — a GET without a declared body —
// so that the only place left for it would be the address. A path and a
// query are written into every log on their way; a secret goes into a body.
func (c *Command) secretInAddress(p *Param, paths []string) bool {
	if p.In == "path" || p.In == "query" {
		return true
	}
	for _, path := range paths {
		if strings.Contains(path, "{"+p.Name+"}") {
			return true
		}
	}
	method := strings.ToUpper(c.Method)
	return len(c.Body) == 0 && (method == "" || method == "GET" || method == "HEAD")
}

// GraphQLBody reports whether a declared body is a GraphQL operation — its
// query fixed in the descriptor, and beside it nothing but its variables and
// the path to its result — and whether that operation is a query, which
// changes nothing.
func GraphQLBody(raw json.RawMessage) (operation, query bool) {
	var obj map[string]json.RawMessage
	if json.Unmarshal(raw, &obj) != nil {
		return false, false
	}
	var text string
	if json.Unmarshal(obj["query"], &text) != nil || text == "" || wholePlaceholder(text) {
		return false, false
	}
	for k := range obj {
		if k != "query" && k != "variables" && k != "result" {
			return false, false
		}
	}
	return true, GraphQLQuery(text)
}

// wholePlaceholder reports a string that stands for a value, "{name}".
func wholePlaceholder(s string) bool {
	if len(s) < 3 || s[0] != '{' || s[len(s)-1] != '}' {
		return false
	}
	for _, r := range s[1 : len(s)-1] {
		if !(r == '_' || r == '.' || (r >= '0' && r <= '9') || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z')) {
			return false
		}
	}
	return true
}

// Reads reports whether the command's own call is a read: a GET, or a
// GraphQL query, and no question before it. Only such a call is made again —
// at each event of a stream that is followed, for each page of a list.
//
// Where its body is a GraphQL operation, the operation says which it is,
// whatever the method: a GET that carries a mutation is no read, as a server
// that takes the operation takes it by any method. A command that names no
// method is a GET, as it is called as one.
func (c *Command) Reads() bool {
	if c.Confirm != nil {
		return false
	}
	if operation, query := GraphQLBody(c.Body); operation {
		return query
	}
	return c.Method == "" || strings.EqualFold(c.Method, "GET")
}

// GraphQLQuery reports whether a GraphQL document is one query and nothing
// that changes anything: it holds exactly one operation, and that one is a
// query — the keyword `query`, or the shorthand `{ … }`. Fragments beside it
// are fine. A document with a mutation or a subscription, with two
// operations — which of them runs is the request's to say, not the
// document's — or one that cannot be read to its end, is none.
//
// The document is read token by token, as a GraphQL server reads it: a
// comment, a string and a name inside a selection are not mistaken for the
// start of an operation, and `{a} mutation{b}` is not one query. portal-api
// reads a document the same way.
func GraphQLQuery(doc string) bool {
	queries, others, ok := graphQLOperations(doc)
	return ok && queries == 1 && others == 0
}

// byteOrderMark is U+FEFF as UTF-8, which GraphQL ignores between tokens.
const byteOrderMark = "\xef\xbb\xbf"

// graphQLOperations counts a document's operations: its queries, and its
// mutations and subscriptions. ok is false for a document that is no
// executable GraphQL.
func graphQLOperations(doc string) (queries, others int, ok bool) {
	var open []byte // the brackets that are open, innermost last
	header := false // inside an operation's or a fragment's head, before its selection
	for i := 0; i < len(doc); {
		c := doc[i]
		switch {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == ',':
			i++
		case strings.HasPrefix(doc[i:], byteOrderMark):
			i += len(byteOrderMark)
		case c == '#':
			for i < len(doc) && doc[i] != '\n' && doc[i] != '\r' {
				i++
			}
		case strings.HasPrefix(doc[i:], `"""`):
			end := i + 3
			for {
				j := strings.Index(doc[end:], `"""`)
				if j < 0 {
					return 0, 0, false
				}
				end += j + 3
				if doc[end-4] != '\\' {
					break
				}
			}
			i = end
		case c == '"':
			i++
			for ; ; i++ {
				if i >= len(doc) || doc[i] == '\n' || doc[i] == '\r' {
					return 0, 0, false
				}
				if doc[i] == '\\' {
					i++
					continue
				}
				if doc[i] == '"' {
					i++
					break
				}
			}
		case c == '{' || c == '(' || c == '[':
			if c == '{' && len(open) == 0 {
				// A selection set at the top: of the definition whose head
				// this ends, or of a query in the shorthand.
				if !header {
					queries++
				}
				header = false
			}
			open = append(open, c)
			i++
		case c == '}' || c == ')' || c == ']':
			want := map[byte]byte{'}': '{', ')': '(', ']': '['}[c]
			if len(open) == 0 || open[len(open)-1] != want {
				return 0, 0, false
			}
			open = open[:len(open)-1]
			i++
		case c == '_' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z'):
			j := i
			for j < len(doc) && (doc[j] == '_' || (doc[j] >= 'a' && doc[j] <= 'z') || (doc[j] >= 'A' && doc[j] <= 'Z') || (doc[j] >= '0' && doc[j] <= '9')) {
				j++
			}
			if len(open) == 0 && !header {
				switch doc[i:j] {
				case "query":
					queries++
				case "mutation", "subscription":
					others++
				case "fragment":
				default:
					return 0, 0, false // a type system definition, or no GraphQL
				}
				header = true
			}
			i = j
		case strings.ContainsRune("!$&:=@|.-+", rune(c)) || (c >= '0' && c <= '9'):
			i++
		default:
			return 0, 0, false
		}
	}
	return queries, others, len(open) == 0 && !header
}

// CheckRules holds a declared check to the rule of a path.
func (s *Descriptor) CheckRules(c *Check) *RuleError {
	if PathRule(c.Path) != nil {
		return &RuleError{Rule: LeavesService, Service: s.Service, Command: c.Name, Path: c.Path}
	}
	return nil
}
