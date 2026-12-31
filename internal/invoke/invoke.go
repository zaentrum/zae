// Package invoke runs commands the INSTANCE declared: `zae <service> <words…>`.
//
// Nothing here knows any service. It resolves the service and the words
// against the instance's discovery document, renders the declared HTTP call,
// makes it with the caller's own credentials against the instance's own
// origin, and maps every way that can go wrong onto the exit-code contract in
// package exitcode — most importantly keeping "definitively not offered" (3)
// apart from "could not find out" (4), because a script must react to those
// in opposite ways.
//
// A command of version 1 of the descriptor is one call through the portal's
// app proxy, with --arg, --query and --data, as it always was. A command of
// version 2 declares its inputs, what it asks before it changes something,
// how its answer is shown and paged, files in and out, secrets, a stream to
// follow and a state to wait for (v2.go and the files beside it).
//
// What the document describes is a call zae makes with the admin's bearer.
// So whatever a descriptor says, three things hold for every command of
// either version: a call goes to the instance's own origin and to the
// service it is declared for; no redirect is followed; and what zae prints
// of a descriptor or an answer is text, and nothing a terminal acts on.
package invoke

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"

	"github.com/zaentrum/zae/internal/capability"
	"github.com/zaentrum/zae/internal/exitcode"
	"github.com/zaentrum/zae/internal/instance"
)

// Run executes `zae <service> <words…> [arguments] [flags]`: args is
// everything after the service.
func Run(service string, args []string) int {
	rawURL := findURL(args)
	if rawURL == "" {
		errf("usage: --url is required (the instance whose commands you are running)")
		return exitcode.Usage
	}
	base, err := instance.Base(rawURL)
	if err != nil {
		errf("usage: %v", err)
		return exitcode.Usage
	}

	doc, code := discover(base)
	if code != exitcode.OK {
		return code
	}
	svc := doc.Service(service)
	// A platform service that did not answer (R.C28): what it offers can't
	// be found out now, so whatever the line names of it is answered so, and
	// not as a command not offered. Nothing is sent.
	if svc != nil && doc.NotAnswered(svc) {
		errf("%s", svc.NotAnsweredLine())
		return exitcode.Undetermined
	}

	// The line is read by the command it names, so the command is found
	// while the line is read: among the service's commands, the longest name
	// first.
	var words []string
	cl, cmd, err := parseLine(args, func(w []string) (*capability.Command, int) {
		words = w
		if svc == nil {
			return nil, 0
		}
		lk := doc.Find(service, w...)
		// A command the document leaves out for a newer schema is the one
		// meant where its name is the longer one: `people merge` is not
		// `people` with merge as its argument.
		if name, newer := doc.NeedsNewer(service, w...); newer && strings.Count(name, " ")+1 > lk.Words {
			return nil, 0
		}
		return lk.Command, lk.Words
	})
	if err != nil {
		return fail(err)
	}

	if len(words) == 0 {
		errf("usage: zae %s <command> --url %s — 'zae discover --url %s' lists what this instance declares", service, base, base)
		return exitcode.Usage
	}
	if svc == nil || cmd == nil {
		return notOffered(doc, base, service, words)
	}
	// The rules that are the service's: whose descriptor it is.
	if rule := doc.ServiceRules(svc); rule != nil {
		return refuse(rule)
	}

	s := newSession()
	defer s.close()
	r := &run{s: s, base: base, doc: doc, svc: svc, cmd: cmd, cl: cl, words: words}
	if svc.CapabilityVersion < 2 {
		return r.version1()
	}
	return r.version2()
}

// refuse says which rule a service or a command breaks, and ends with the
// rule's exit code: not offered where the document holds a name twice or a
// name zae keeps, a newer schema where zae cannot read the declaration, and
// 1 for everything else. Nothing was sent.
func refuse(rule *capability.RuleError) int {
	errf("%s", rule.Error())
	switch rule.Rule {
	case capability.NameTwice, capability.KeptName:
		return exitcode.NotOffered
	case capability.NewerSchema:
		return exitcode.ContractMismatch
	}
	return exitcode.Failed
}

// fail says why a line could not be run, where the reason is the line's own.
func fail(err error) int {
	var usage *usageError
	var end *ended
	switch {
	case errors.As(err, &usage):
		errf("usage: %s", usage.msg)
		return exitcode.Usage
	case errors.As(err, &end):
		errf("%s", end.line)
		return end.code
	}
	errf("%v", err)
	return exitcode.Failed
}

// run is one command being run.
type run struct {
	s     *session
	base  string
	doc   *capability.Document
	svc   *capability.Descriptor
	cmd   *capability.Command
	cl    *commandLine
	words []string

	// For a command of version 2.
	in   *inputs
	c    *caller
	show *shower
	// plan is the plan's answer, which a body may send back.
	plan any
	// bound is the id of the plan's answer that goes with the command's call.
	bound string
}

// name is the command as a line of zae's names it.
func (r *run) name() string { return r.svc.Service + " " + r.cmd.Name }

// version1 runs a command of version 1: one call through the app proxy, as
// it always ran. Every {placeholder} of its path must be supplied with --arg;
// guessing one would mean running a command the script did not name.
func (r *run) version1() int {
	own := &r.cl.own
	for _, flag := range []string{"yes", "limit", "all", "output", "force", "follow", "wait", "timeout"} {
		if own.given[flag] {
			errf("usage: %s is declared in version 1 of the descriptor, which has no --%s: it takes --arg, --query and --data", r.name(), flag)
			return exitcode.Usage
		}
	}
	if len(r.cl.args) > 0 {
		errf("usage: %s takes no arguments: a value for its path is given with --arg name=value", r.name())
		return exitcode.Usage
	}
	if own.help {
		outf("zae %s --url … [--arg name=value] [--query name=value] [--data JSON]", r.name())
		if r.cmd.Summary != "" {
			outf("  %s", r.cmd.Summary)
		}
		return exitcode.OK
	}
	if rule := r.svc.CommandRules(r.cmd); rule != nil {
		return refuse(rule)
	}

	path, missing, empty := fillPath(r.cmd.Path, own.arg)
	switch {
	case len(missing) > 0:
		errf("usage: %s needs --arg for: %s", r.name(), strings.Join(missing, ", "))
		return exitcode.Usage
	case empty != "":
		errf("usage: %s cannot be empty, . or ..", empty)
		return exitcode.Usage
	}
	method := strings.ToUpper(r.cmd.Method)
	if own.given["data"] && own.data != "" && (method == http.MethodGet || method == http.MethodHead) {
		errf("usage: %s is a %s and takes no --data", r.name(), method)
		return exitcode.Usage
	}
	if len(own.query) > 0 {
		q := url.Values{}
		for _, kv := range own.query {
			k, v, _ := strings.Cut(kv, "=")
			q.Add(k, v)
		}
		sep := "?"
		if strings.Contains(path, "?") {
			sep = "&"
		}
		path += sep + q.Encode()
	}
	cl := &call{method: method, path: path}
	if own.data != "" {
		cl.body, cl.ctype = []byte(own.data), "application/json"
	}
	r.c = newCaller(targetOf(r.base, r.doc, r.svc), r.cmd)
	ans, err := r.c.send(r.s.ctx, cl)
	if err != nil {
		return r.failed(err, cl)
	}
	printAsItCame(stdout, ans.raw)
	return exitcode.OK
}

// failed says how a call went wrong, and ends with the contract's code for
// it. A line never holds a secret input's value: what a service says back is
// its own to word, and may repeat what it was sent.
func (r *run) failed(err error, cl *call) int {
	var (
		forbidden *errForbidden
		refused   *errRefused
		noAnswer  *errNoAnswer
		noSession *errNoSession
		usage     *usageError
		end       *ended
	)
	switch {
	case errors.Is(err, errInterrupted) || r.s.interrupted():
		return r.s.exitCode()
	case errors.As(err, &usage), errors.As(err, &end):
		return fail(err)
	case errors.Is(err, errRedirect):
		// No answer of a service sends a call, its method, its body or the
		// admin's bearer to another route of the instance or to another
		// host, the admin's own machine included.
		errf("%s was answered with a redirect, which zae doesn't follow; nothing further was sent", r.name())
		return exitcode.Failed
	case errors.As(err, &noSession):
		// zae has credentials for this instance and could not make them
		// usable — the command itself was never in doubt.
		code, word := instance.SessionFailure(noSession.err)
		errf("%s: %s: %v", word, r.name(), noSession.err)
		return code
	case errors.As(err, &forbidden):
		need := ""
		if r.cmd.Role != "" && r.cmd.Role != "none" {
			need = "the command declares role \"" + clean(r.cmd.Role) + "\""
		}
		errf("forbidden: %s is declared by %s but the instance answered %d — %s", r.name(), r.base, forbidden.status, instance.ForbiddenHint(r.base, need))
		return exitcode.Forbidden
	case errors.Is(err, errNotFound):
		// The instance's surface may have changed since discovery. Ask again
		// ONCE and reclassify: gone is exit 3; still declared but 404 is a real
		// server-side failure, exit 1. Never let a stale view read as an
		// inexplicable error.
		if fresh, code := discover(r.base); code == exitcode.OK {
			if again := fresh.Find(r.svc.Service, r.words...); again.Command == nil || again.Command.Name != r.cmd.Name {
				errf("not offered: %s no longer declares %s (it did when this run started; the instance's surface changed)", r.base, r.name())
				return exitcode.NotOffered
			}
		}
		// Still declared, and the service said what is missing: its
		// sentence, as a refusal's.
		var said *errNotFoundSaid
		if errors.As(err, &said) {
			errf("failed: %s: %s", r.name(), r.refusal(&said.refused))
			return exitcode.Failed
		}
		at := ""
		if cl != nil {
			if u, err := r.c.t.url(cl.path); err == nil {
				at = " at " + r.redact(u.Path)
			}
		}
		errf("failed: %s is declared but %s answered 404%s", r.name(), r.base, at)
		return exitcode.Failed
	case errors.As(err, &refused):
		if exit, worded := r.ownWords(refused.code, cl != nil && cl.key != ""); worded {
			return exit
		}
		errf("failed: %s: %s", r.name(), r.refusal(refused))
		return exitcode.Failed
	case errors.As(err, &noAnswer):
		errf("undetermined: %s could not be executed against %s: %s — not concluding anything about the command", r.name(), r.base, r.said(noAnswer.Error()))
		return exitcode.Undetermined
	}
	errf("failed: %s: %s", r.name(), r.said(err.Error()))
	return exitcode.Failed
}

// ownWords writes zae's own line for the refusals the specification words for
// it: a selection that changed since its plan, and those of a call's key
// (R.C31), for a call that had one. worded is false for every other code, whose
// refusal is shown as the service says it.
func (r *run) ownWords(code string, keyed bool) (exit int, worded bool) {
	switch {
	case code == "selection-changed":
		errf("refused: what %s would change is not what was shown; run it again", r.name())
		return exitcode.Failed, true
	case !keyed:
		return 0, false
	case code == "key-used":
		errf("refused: %s was run with this key and other inputs", r.name())
		return exitcode.Failed, true
	case code == "key-running":
		errf("%s still runs; nothing more was started", r.name())
		return exitcode.Undetermined, true
	case code == "key-broken-off":
		errf("failed: %s: the call with this key broke off; whether it was done is not known; nothing more was started", r.name())
		return exitcode.Undetermined, true
	}
	return 0, false
}

// said is what a service said, for one line of zae's — in this order: the
// secrets are taken out of it as it came; then it is made one line; then
// they are taken out of that, for a service that says a secret back with its
// line breaks as spaces; and only then is it cut to a line's length. Cut
// first, a line could end in half a secret, and no longer be told from it.
func (r *run) said(text string) string {
	if s := cut(r.oneLine(text)); s != "" {
		return s
	}
	return "(empty body)"
}

// oneLine is a text on one line, without a secret and without a control
// character.
func (r *run) oneLine(text string) string { return r.redact(flatten(r.redact(text))) }

// maxRefusal is the most characters zae prints of a refusal in full: far more
// than one that lists what is gone and what is left, and no flood.
const maxRefusal = 64 << 10

// refusal is a service's refusal on one line of zae's: cut to a line's
// length, or in full where the command's output declares it and what came
// back is the service's sentence. One longer than zae prints says so. Where
// the answer names the field it refuses, the option that fills it stands
// before the sentence.
func (r *run) refusal(e *errRefused) string {
	say := r.said
	if o := r.cmd.Output; e.worded && o != nil && o.Refusal == capability.RefusalFull {
		say = func(text string) string {
			s := []rune(r.oneLine(text))
			switch {
			case len(s) == 0:
				return r.said(text)
			case len(s) > maxRefusal:
				return fmt.Sprintf("%s… (cut: the refusal is %d characters long)", string(s[:maxRefusal]), len(s))
			}
			return string(s)
		}
	}
	if option := optionOf(r.cmd, e.field); e.worded && option != "" {
		return e.line(func(text string) string { return option + ": " + say(text) })
	}
	return e.line(say)
}

// redact takes every secret input's value, and the bearer of the sign-in, out
// of a text zae is about to write, in each form a service may say it back in.
func (r *run) redact(text string) string {
	var secrets []string
	if r.in != nil {
		secrets = r.in.secrets()
	}
	if r.c != nil {
		secrets = append(secrets, r.c.sent...)
	}
	for _, secret := range secrets {
		for _, form := range secretForms(secret) {
			text = strings.ReplaceAll(text, form, "set")
		}
	}
	return text
}

// secretForms are the forms a secret may come back in: as it is; on one
// line, its line breaks and tabs as spaces; as a JSON string holds it; and
// as an address holds it. The longest first, so that no form is left in
// halves by a shorter one.
func secretForms(secret string) []string {
	quoted := func(escapeHTML bool) string {
		var b bytes.Buffer
		enc := json.NewEncoder(&b)
		enc.SetEscapeHTML(escapeHTML)
		_ = enc.Encode(secret)
		return strings.Trim(strings.TrimSpace(b.String()), `"`)
	}
	forms := []string{
		secret, clean(secret), flatten(secret), strings.Join(strings.Fields(secret), " "),
		quoted(false), quoted(true), url.PathEscape(secret), url.QueryEscape(secret),
	}
	seen := map[string]bool{"": true}
	var out []string
	for _, f := range forms {
		if !seen[f] {
			seen[f] = true
			out = append(out, f)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return len(out[i]) > len(out[j]) })
	return out
}

// Require answers `zae require <service>[.<command>] --url U` with an exit
// code and nothing on stdout, so a script can assert its prerequisites before
// doing work rather than failing halfway through. A command is named with
// dots between its words, the first word the service: portal.people.add.
func Require(args []string) int {
	// The natural spelling is `zae require acquire.wanted --url …` — spec
	// first — so the spec is whatever is no flag, wherever it stands.
	spec, rawURL := "", ""
	for i := 0; i < len(args); i++ {
		name, value, has := cutFlag(args[i])
		switch {
		case name == "" && spec == "":
			spec = args[i]
		case name == "url" && has:
			rawURL = value
		case name == "url" && i+1 < len(args):
			i++
			rawURL = args[i]
		default:
			spec, rawURL = "", "" // more than one spec, or a flag require has not
			i = len(args)
		}
	}
	if spec == "" || rawURL == "" {
		errf("usage: zae require <service>[.<command>] --url https://…")
		return exitcode.Usage
	}
	service, command, _ := strings.Cut(spec, ".")
	base := strings.TrimRight(rawURL, "/")
	doc, code := discover(base)
	if code != exitcode.OK {
		return code
	}
	svc := doc.Service(service)
	words := []string{}
	if command != "" {
		words = strings.Split(command, ".")
	}
	if svc == nil {
		return notOffered(doc, base, service, words)
	}
	// A platform service that did not answer: whether it offers the command
	// can't be found out now (R.C28).
	if doc.NotAnswered(svc) {
		errf("%s", svc.NotAnsweredLine())
		return exitcode.Undetermined
	}
	// A service zae runs no command of is not offered, whatever it declares.
	if rule := doc.ServiceRules(svc); rule != nil {
		if code := refuse(rule); code != exitcode.Failed {
			return code
		}
		return exitcode.NotOffered
	}
	if command == "" {
		return exitcode.OK
	}
	lk := doc.FindDotted(service, command)
	if lk.Command == nil {
		return notOffered(doc, base, service, words)
	}
	if rule := svc.CommandRules(lk.Command); rule != nil {
		if code := refuse(rule); code != exitcode.Failed {
			return code
		}
		return exitcode.NotOffered
	}
	return exitcode.OK
}

// discover fetches and maps discovery failures onto the contract.
func discover(base string) (*capability.Document, int) {
	doc, err := capability.Fetch(context.Background(), base)
	switch {
	case err == nil:
		return doc, exitcode.OK
	case errors.Is(err, capability.ErrSchema):
		errf("contract mismatch: %v — upgrade zae", err)
		return nil, exitcode.ContractMismatch
	case errors.Is(err, capability.ErrUnsupported):
		errf("undetermined: %s does not implement capability discovery — zae cannot know what it offers (not concluding the command is gone)", base)
		return nil, exitcode.Undetermined
	default:
		// Print the whole error: the wrapped cause (dial refused, TLS, timeout) is
		// what a reader needs, and Unwrap would hand back only the sentinel.
		errf("undetermined: cannot reach capability discovery on %s (%v) — not concluding the command is gone", base, err)
		return nil, exitcode.Undetermined
	}
}

// notOffered answers a service or a command the document does not hold: exit
// 3, with a message that says what IS there — the difference between an
// error and a dead end. Where the document says the command needs a newer
// version of the descriptor than this zae asked for, it is exit 6 and the
// line for a newer schema.
func notOffered(doc *capability.Document, base, service string, words []string) int {
	if name, newer := doc.NeedsNewer(service, words...); newer {
		return refuse(&capability.RuleError{Rule: capability.NewerSchema, Service: service, Command: name})
	}
	svc := doc.Service(service)
	if svc == nil {
		errf("not offered: %s declares no service %q (%s). Try: zae discover --url %s", base, service, declared(doc), base)
		return exitcode.NotOffered
	}
	// A name the document holds twice is nobody's: zae says so, and not
	// which of the two lacks the command.
	if rule := doc.ServiceRules(svc); rule != nil && rule.Rule == capability.NameTwice {
		return refuse(rule)
	}
	command := strings.Join(words, " ")
	if len(words) > 0 && svc.CapabilityVersion < 2 {
		command = words[0]
	}
	errf("not offered: service %q on %s declares no command %q (it declares: %s)", service, base, command, strings.Join(svc.CommandNames(), ", "))
	return exitcode.NotOffered
}

func declared(doc *capability.Document) string {
	names := doc.ServiceNames()
	if len(names) == 0 {
		return "no services declare capabilities"
	}
	return "services declaring capabilities: " + strings.Join(names, ", ")
}

// fillPath substitutes {name} placeholders from --arg pairs. It reports the
// ones that were not supplied, and the first whose value is empty, . or ..:
// a placeholder is filled inside one segment, and never with one that
// climbs out of it.
func fillPath(path string, params []string) (out string, missing []string, empty string) {
	vals := map[string]string{}
	for _, kv := range params {
		k, v, _ := strings.Cut(kv, "=")
		vals[k] = v
	}
	out = placeholderRe.ReplaceAllStringFunc(path, func(m string) string {
		name := m[1 : len(m)-1]
		v, ok := vals[name]
		switch {
		case !ok:
			missing = append(missing, name)
			return m
		case (v == "" || v == "." || v == "..") && empty == "":
			empty = name
		}
		return url.PathEscape(v)
	})
	return out, missing, empty
}
