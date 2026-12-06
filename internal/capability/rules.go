package capability

import (
	"errors"
	"fmt"
	"net/url"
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
)

// RuleError is a rule broken, with what the line that says so names.
type RuleError struct {
	Rule    Broken
	Service string
	Other   string // SharedProxyKey: the other service
	Key     string // SharedProxyKey: the key both are reached under
	Command string
	Input   string // DefaultFilled: the input
	Path    string // LeavesService: the path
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
var platformNames = map[string]bool{"portal": true, "catalog": true}

// keptWords are words a zae newer than version 1 keeps for commands of its
// own. No declared service is run under one.
var keptWords = map[string]bool{"backup": true, "machine": true}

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
// command's, a read's in plan and wait, a stream's and a check's. It starts
// with /; it has no //, no . or .. segment, spelled out or percent-encoded,
// no \ and no encoded / or \; it names no scheme or host; it has no #
// fragment, no space and no control character. A query is allowed.
//
// It holds a path to the service it is declared for, whatever a proxy in
// front of the platform does with dot segments.
func PathRule(p string) error {
	switch {
	case !strings.HasPrefix(p, "/"):
		return errors.New("must start with '/'")
	case strings.Contains(p, "//"):
		return errors.New("must not contain '//'")
	case strings.Contains(p, "://"):
		return errors.New("must not carry a scheme")
	case hasControl(p) || strings.ContainsAny(p, "\\# "):
		return errors.New("must not contain spaces, fragments, backslashes or control characters")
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
	if err != nil {
		return errors.New("contains an invalid percent-escape")
	}
	for _, seg := range strings.Split(decoded, "/") {
		if seg == "." || seg == ".." {
			return errors.New("must not contain a '.' or '..' segment")
		}
	}
	if strings.Contains(decoded, "..") {
		return errors.New("must not contain '..'")
	}
	return nil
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
	for _, p := range c.Params {
		if (p.Type == "file" || p.Secret) && len(p.Default) > 0 && string(p.Default) != "null" {
			return &RuleError{Rule: DefaultFilled, Service: s.Service, Command: c.Name, Input: p.Name}
		}
	}
	if c.Confirm != nil && c.Confirm.Plan != nil && c.Confirm.Plan.Path != "" {
		if err := leaves(c.Confirm.Plan.Path); err != nil {
			return err
		}
	}
	if c.Wait != nil && c.Wait.Read != nil && c.Wait.Read.Path != "" {
		if err := leaves(c.Wait.Read.Path); err != nil {
			return err
		}
	}
	if c.Output != nil && c.Output.Follow != nil {
		if err := leaves(c.Output.Follow.Stream); err != nil {
			return err
		}
	}
	return nil
}

// CheckRules holds a declared check to the rule of a path.
func (s *Descriptor) CheckRules(c *Check) *RuleError {
	if PathRule(c.Path) != nil {
		return &RuleError{Rule: LeavesService, Service: s.Service, Command: c.Name, Path: c.Path}
	}
	return nil
}
