package invoke

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/zaentrum/zae/internal/capability"
)

// A declared command's line: `zae <service> <words…> [arguments] [flags]`.
//
// zae's own flags are known before any command is: --url, --json, --yes,
// --limit, --all, --output, --force, --follow, --wait, --timeout and --help,
// and version 1's --arg, --query and --data. A command's inputs are flags of
// its own, named after them in kebab-case, and which of them takes a value
// only the command says. So the command's words come before the first flag
// that is not zae's own: by then zae knows which command it is reading.

// ownFlags are zae's own flags, as a line gave them.
type ownFlags struct {
	url     string
	json    bool
	yes     bool
	all     bool
	force   bool
	follow  bool
	wait    bool
	help    bool
	limit   int
	output  string
	timeout time.Duration
	arg     []string
	query   []string
	data    string
	// given names the flags a line gave, so that a flag given as nothing is
	// told from one left out.
	given map[string]bool
}

// given is one of a command's flags as a line gave it.
type flagGiven struct {
	// values are the values typed for it, one for each time it was given. A
	// bool holds "true" or "false".
	values []string
	// bare: it was given with no value, as a secret's flag is.
	bare bool
}

// commandLine is a line taken apart.
type commandLine struct {
	own ownFlags
	// args are the command's arguments: what follows its name and is no
	// flag.
	args []string
	// flags are the command's own flags by name, as typed: an input's, and
	// for a secret also <name>-file and <name>-stdin.
	flags map[string]*flagGiven
}

// usageError is a line zae cannot read. Its text never holds a value that
// was typed: what follows a secret's flag may be the secret.
type usageError struct{ msg string }

func (e *usageError) Error() string { return e.msg }

func usagef(format string, a ...any) *usageError {
	return &usageError{msg: fmt.Sprintf(format, cleaned(a)...)}
}

// ended is a line of zae's that ends a command, with the exit code that goes
// with it: one of the specification's own lines, written as it is.
type ended struct {
	line string
	code int
}

func (e *ended) Error() string { return e.line }

// findURL finds --url on a line before the line is read: which instance is
// asked decides which commands there are to read it by.
func findURL(args []string) string {
	for i, a := range args {
		if a == "--" {
			break
		}
		name, value, has := cutFlag(a)
		if name != "url" {
			continue
		}
		if has {
			return value
		}
		if i+1 < len(args) {
			return args[i+1]
		}
	}
	return ""
}

// cutFlag takes a flag apart: its name without the dashes, and the value
// after an = where it has one. name is "" for what is no flag: a word, a
// lone -, which names stdin.
func cutFlag(a string) (name, value string, hasValue bool) {
	if len(a) < 2 || a[0] != '-' {
		return "", "", false
	}
	a = strings.TrimPrefix(strings.TrimPrefix(a, "-"), "-")
	if a == "" || a[0] == '-' || a[0] == '=' {
		return "", "", false
	}
	name, value, hasValue = strings.Cut(a, "=")
	return name, value, hasValue
}

// flagKind is how one of a command's own flags is given.
type flagKind int

const (
	flagUnknown     flagKind = iota
	flagValue                // --name VALUE
	flagBool                 // --name, --name=false
	flagSecret               // --name alone: asked for
	flagSecretFile           // --name-file FILE
	flagSecretStdin          // --name-stdin
)

// kindOf finds the input a flag belongs to, and how it is given. An input
// zae fills itself, from --limit and --all, has no flag; nor has one that is
// an argument.
func kindOf(cmd *capability.Command, flag string) (*capability.Param, flagKind) {
	for i := range cmd.Params {
		p := &cmd.Params[i]
		if cmd.Paged(p.Name) || (p.Positional && !p.Secret) {
			continue
		}
		name := capability.FlagName(p.Name)
		switch {
		case p.Secret && flag == name:
			return p, flagSecret
		case p.Secret && flag == name+"-file":
			return p, flagSecretFile
		case p.Secret && flag == name+"-stdin":
			return p, flagSecretStdin
		case p.Secret:
		case flag == name && p.Type == "bool":
			return p, flagBool
		case flag == name:
			return p, flagValue
		}
	}
	return nil, flagUnknown
}

// parseLine reads a line. resolve is asked once, with the words that came
// before the first flag that is not zae's own, or with all of them: it
// answers the command they name and how many of them are its name. A nil
// command ends the reading: the caller says what is not offered.
func parseLine(args []string, resolve func(words []string) (*capability.Command, int)) (*commandLine, *capability.Command, error) {
	cl := &commandLine{flags: map[string]*flagGiven{}}
	cl.own.given = map[string]bool{}
	var (
		words    []string
		cmd      *capability.Command
		resolved bool
	)
	settle := func() {
		if resolved {
			return
		}
		resolved = true
		var n int
		if cmd, n = resolve(words); cmd != nil {
			cl.args = append(cl.args, words[n:]...)
		}
	}
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			// Everything after it is an argument, whatever it starts with.
			settle()
			cl.args = append(cl.args, args[i+1:]...)
			break
		}
		name, value, hasValue := cutFlag(a)
		if name == "h" {
			name = "help"
		}
		if name == "" {
			if resolved {
				cl.args = append(cl.args, a)
			} else {
				words = append(words, a)
			}
			continue
		}
		// next is the flag's value: after its =, or the word after it.
		next := func() (string, error) {
			if hasValue {
				return value, nil
			}
			if i+1 >= len(args) {
				return "", usagef("--%s needs a value", name)
			}
			i++
			return args[i], nil
		}
		if capability.OwnFlags[name] {
			if err := cl.own.set(name, value, hasValue, next); err != nil {
				return nil, nil, err
			}
			continue
		}
		settle()
		if cmd == nil {
			return cl, nil, nil
		}
		p, kind := kindOf(cmd, name)
		g := cl.flags[name]
		if g == nil {
			g = &flagGiven{}
			cl.flags[name] = g
		}
		switch kind {
		case flagUnknown:
			return nil, nil, usagef("%s takes no --%s; its inputs are listed by --help", cmd.Name, name)
		case flagBool:
			v := "true"
			if hasValue {
				b, err := strconv.ParseBool(value)
				if err != nil {
					return nil, nil, usagef("--%s is --%s for true and --%s=false for false", name, name, name)
				}
				v = strconv.FormatBool(b)
			}
			g.values = append(g.values, v)
		case flagSecret:
			if hasValue {
				// Not even the flag's own value is repeated: it is a secret.
				flag := capability.FlagName(p.Name)
				return nil, nil, usagef("--%s is a secret and is never taken from the command line: give --%s alone to be asked for it, --%s-file FILE, or --%s-stdin",
					flag, flag, flag, flag)
			}
			if err := afterSecret(args, i, cmd, p); err != nil {
				return nil, nil, err
			}
			g.bare = true
		case flagSecretStdin:
			if hasValue {
				return nil, nil, usagef("--%s takes no value: it reads the secret from stdin", name)
			}
			if err := afterSecret(args, i, cmd, p); err != nil {
				return nil, nil, err
			}
			g.bare = true
		default: // flagValue, flagSecretFile
			v, err := next()
			if err != nil {
				return nil, nil, err
			}
			g.values = append(g.values, v)
		}
	}
	settle()
	return cl, cmd, nil
}

// afterSecret holds what follows a secret's flag that takes no value — the
// flag alone, or its -stdin — at args[i]. Nothing typed there is the secret:
// taken for an argument it would be shown in the plan and sent as one, so
// what follows is a flag zae knows for the command, or the end of the line.
// Anything else is usage, and the line does not repeat it — not a word, not
// what comes after a --, which only makes an argument of whatever it is, and
// not a flag the command doesn't have, which is as likely a secret that
// starts with a dash.
func afterSecret(args []string, i int, cmd *capability.Command, p *capability.Param) error {
	if i+1 >= len(args) {
		return nil
	}
	if following, _, _ := cutFlag(args[i+1]); following != "" {
		if following == "h" {
			following = "help"
		}
		if _, kind := kindOf(cmd, following); capability.OwnFlags[following] || kind != flagUnknown {
			return nil
		}
	}
	given, _, _ := cutFlag(args[i])
	flag := capability.FlagName(p.Name)
	return usagef("--%s takes no value, and what follows it is no flag of %s, so it is neither taken nor sent: a secret is asked for, or read from --%s-file FILE or --%s-stdin. Put the command's arguments before --%s",
		given, cmd.Name, flag, flag, given)
}

// set takes one of zae's own flags.
func (o *ownFlags) set(name, value string, hasValue bool, next func() (string, error)) error {
	o.given[name] = true
	flagBool := func(into *bool) error {
		*into = true
		if hasValue {
			b, err := strconv.ParseBool(value)
			if err != nil {
				return usagef("--%s is --%s for true and --%s=false for false", name, name, name)
			}
			*into = b
		}
		return nil
	}
	switch name {
	case "json":
		return flagBool(&o.json)
	case "yes":
		return flagBool(&o.yes)
	case "all":
		return flagBool(&o.all)
	case "force":
		return flagBool(&o.force)
	case "follow":
		return flagBool(&o.follow)
	case "wait":
		return flagBool(&o.wait)
	case "help":
		return flagBool(&o.help)
	}
	v, err := next()
	if err != nil {
		return err
	}
	switch name {
	case "url":
		o.url = v
	case "output":
		o.output = v
	case "data":
		o.data = v
	case "arg":
		o.arg = append(o.arg, v)
	case "query":
		o.query = append(o.query, v)
	case "limit":
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			return usagef("--limit takes a number of rows, 1 or more")
		}
		o.limit = n
	case "timeout":
		d, err := time.ParseDuration(v)
		if err != nil || d <= 0 {
			return usagef("--timeout takes a length of time such as 90s or 10m")
		}
		o.timeout = d
	}
	return nil
}
