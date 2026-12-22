// Package backup is `zae backup restore`: setting the platform's databases
// back to a backup.
//
// It is a STATIC command, and the only one for backups. A restore stops
// portal-api, which declares every other command and answers the CLI, and the
// identity provider, so the command has to go on while nothing answers, and to
// say afterwards whether its own sign-in went with the restore. Everything
// else about backups — the list, a backup now, the settings — is for the
// instance to declare.
package backup

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/zaentrum/zae/internal/exitcode"
	"github.com/zaentrum/zae/internal/instance"
	"github.com/zaentrum/zae/internal/term"
)

// Streams and clocks are variables so tests can drive the command.
var (
	stdout io.Writer = os.Stdout
	stderr io.Writer = os.Stderr
	stdin  io.Reader = os.Stdin
	// canAsk: stdin is a terminal a person can answer on.
	canAsk = func() bool { return term.Is(os.Stdin) }
	now    = time.Now
	// local is the time zone a date is written in.
	local = func() *time.Location { return time.Local }
	// restoreEvery paces the wait for a restore, readingEvery the wait for a
	// reading of the backups' claim.
	restoreEvery = 10 * time.Second
	readingEvery = 2 * time.Second
	// readingFor is how long a reading of the claim is waited for.
	readingFor = 2 * time.Minute
	// refusedFor is how long a bearer zae cannot renew is refused before it is
	// taken to be gone: a portal-api that has just started refuses every bearer
	// until it has reached its identity provider.
	refusedFor = 2 * time.Minute
)

const defaultTimeout = 30 * time.Minute

func usage(w io.Writer) {
	fmt.Fprint(w, `zae backup — restoring the platform from a backup

Usage:
  zae backup restore --url https://…
  zae backup restore <name> --url https://… [--any-version] [--yes] [--wait] [--timeout 30m]

A restore sets the databases back to a backup. Everything written since it was
made is lost. The library's files are not touched.

Without a name it has the backups' claim read, lists the backups on it and
restores nothing.

With a name it says what the restore does and asks for the platform's name to
be typed. --yes restores without asking, and a script without a terminal needs
it. --any-version restores a backup whose version cannot be compared with the
platform's; a backup of a newer release is never restored.

--wait follows the restore while the platform is down, for --timeout at most,
asking every 10 seconds, and prints how it ended.

Needs the platform's admin role: sign in with 'zae login --url …', or carry a
bearer in ZAE_TOKEN (which wins when it is set).
Exit codes: 0 done · 1 refused, failed, or the name typed was not the
platform's · 2 usage · 3 this platform does not offer it yet · 4 undetermined,
the time of --wait is up, or the sign-in went with the restore · 5 forbidden.
`)
}

func errf(format string, a ...any) { fmt.Fprintf(stderr, "zae: "+format+"\n", a...) }

func usageErr(format string, a ...any) int {
	errf("usage: "+format, a...)
	return exitcode.Usage
}

// Run executes `zae backup <command> [args]`.
func Run(args []string) int {
	if len(args) == 0 {
		usage(stderr)
		return exitcode.Usage
	}
	switch args[0] {
	case "restore":
		return restore(args[1:])
	case "help", "--help", "-h":
		usage(stdout)
		return exitcode.OK
	default:
		return usageErr("zae backup has no command %q — restore", args[0])
	}
}

// parse reads flags and positionals in any order. ok is false when parsing
// ended the command; code is then its exit status (0 for -h).
func parse(fs *flag.FlagSet, args []string) (pos []string, code int, ok bool) {
	for {
		if err := fs.Parse(args); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return nil, exitcode.OK, false
			}
			return nil, exitcode.Usage, false
		}
		rest := fs.Args()
		if len(rest) == 0 {
			return pos, exitcode.OK, true
		}
		if n := len(args) - len(rest); n > 0 && args[n-1] == "--" {
			return append(pos, rest...), exitcode.OK, true
		}
		pos = append(pos, rest[0])
		args = rest[1:]
	}
}

// options are what `zae backup restore` was given.
type options struct {
	base       string
	name       string
	anyVersion bool
	yes        bool
	wait       bool
	timeout    time.Duration
}

func restore(args []string) int {
	fs := flag.NewFlagSet("zae backup restore", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var o options
	rawURL := fs.String("url", "", "public URL of the instance (required)")
	fs.BoolVar(&o.anyVersion, "any-version", false, "restore a backup whose version cannot be compared with the platform's")
	fs.BoolVar(&o.yes, "yes", false, "restore without asking for the platform's name")
	fs.BoolVar(&o.wait, "wait", false, "follow the restore and print how it ended")
	fs.DurationVar(&o.timeout, "timeout", defaultTimeout, "how long --wait lasts")
	pos, code, ok := parse(fs, args)
	if !ok {
		return code
	}
	if len(pos) > 1 {
		return usageErr("zae backup restore <name> takes one backup's name")
	}
	if len(pos) == 1 {
		o.name = pos[0]
		if strings.TrimSpace(o.name) == "" || o.name == "." || o.name == ".." {
			return usageErr("zae backup restore <name>: %q is no backup's name", o.name)
		}
	}
	base, err := instance.Base(*rawURL)
	if err != nil {
		return usageErr("%v", err)
	}
	o.base = base
	if o.timeout <= 0 {
		return usageErr("--timeout must be positive")
	}
	c := newClient(base)
	if len(pos) == 0 {
		// A script whose variable for the name is empty must not end well.
		set := ""
		fs.Visit(func(f *flag.Flag) {
			if f.Name != "url" {
				set = f.Name
			}
		})
		if set != "" {
			return usageErr("--%s goes with a backup's name: zae backup restore <name> --url %s", set, base)
		}
		return c.list(context.Background())
	}
	if !o.yes && !canAsk() {
		return usageErr("stdin is not a terminal, so zae will not ask for the platform's name — add --yes")
	}
	return c.restore(context.Background(), o)
}
