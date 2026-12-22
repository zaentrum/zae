// Command zae is the zaentrum CLI.
//
// The design splits the binary in two, and the split is the point:
//
//   - a STATIC core — the commands that must work when the platform cannot
//     speak for itself: preflight and outside-in diagnosis (doctor, which
//     with --sign-in also uses the platform the way a person does — the check
//     the platform runs on itself after every update), signing in (login),
//     adding addons (addon), reading the platform's logs (debug), working
//     through a fresh platform's first-run checklist (setup), restoring a
//     backup (backup). These ship
//     in the binary because a service can only extend the CLI once it is
//     running, and the moments you need doctor most are the moments nothing
//     is. An addon cannot declare the command that installs it.
//   - a DISCOVERED surface — every service and addon will declare commands,
//     checks and topics in a capability descriptor; the instance aggregates
//     them and zae renders them at runtime. Installing an addon extends the
//     CLI; removing it leaves no trace. Descriptors are data, never code: the
//     worst a descriptor can do is describe an HTTP call zae then makes with
//     the user's own token against the platform's own APIs.
//
// zae deliberately uses only the standard library. A handful of commands do
// not need a framework, and the discovered surface will not either — it
// renders from data.
package main

import (
	"fmt"
	"os"
	"strings"

	"github.com/zaentrum/zae/internal/addon"
	"github.com/zaentrum/zae/internal/auth"
	"github.com/zaentrum/zae/internal/backup"
	"github.com/zaentrum/zae/internal/debug"
	"github.com/zaentrum/zae/internal/doctor"
	"github.com/zaentrum/zae/internal/exitcode"
	"github.com/zaentrum/zae/internal/invoke"
	"github.com/zaentrum/zae/internal/platform"
	"github.com/zaentrum/zae/internal/setup"
)

// version is stamped by the release build (-ldflags "-X main.version=v…").
var version = "dev"

func usage() {
	fmt.Fprintf(os.Stderr, `zae — the zaentrum CLI

Usage:
  zae login --url https://your-instance.example    sign in (device flow, opens a browser)
  zae logout --url https://… | --all               end a session at its issuer, and forget it
  zae whoami --url https://…                       who the instance says zae's bearer is
  zae doctor --url https://your-instance.example   outside-in health of an instance
  zae doctor --url https://… --sign-in [--report FILE]
                                                   …then signed in as a person, read-only
                                                   (ZAE_DOCTOR_USER/ZAE_DOCTOR_PASSWORD, else your login)
  zae discover --url https://…                     show the instance's capability surface
  zae require <service>[.<command>] --url https://… assert the instance offers it (exit 0/3/4/6, silent)
  zae addon add <chart> --url https://… [flags]    plan an addon from a Helm chart, confirm, install
  zae addon add http://<service> --url https://…   check an addon by its address, confirm, add it
  zae addon list|status|upgrade|refresh|remove …   manage installed addons ('zae addon help')
  zae platform status --url https://…              the platform's version, update and workloads
  zae platform controller --url https://…          the operator's own controller, and what updates it
  zae platform update|restart|scale …              drive platform updates ('zae platform help')
  zae platform verify --url https://… [--wait]     ask the platform to verify itself now
  zae setup --url https://…                        the first-run checklist: each step, and what to do next
  zae setup metadata|scan|pipeline|done|reopen …   work through it ('zae setup help')
  zae debug logs <workload> --url https://… [--follow] [--since 10m]
                                                   a workload's container logs, redacted
  zae debug events|bundle …                        the event tap, the support bundle ('zae debug help')
  zae backup restore --url https://…               the backups on the platform's claim
  zae backup restore <name> --url https://… [--wait]
                                                   restore one, typing the platform's name ('zae backup help')
  zae <service> <command…> --url https://… [arguments] [flags]
                                                   a command the instance declares; --help lists its inputs
  zae version

Exit codes (stable, for scripts): 0 ran · 1 the instance returned an error ·
2 usage · 3 not offered by this instance · 4 undetermined (could not find out —
do NOT treat as removed) · 5 forbidden · 6 capability schema newer than zae.

The command surface grows at runtime: services and addons on the instance you
point zae at register their own commands and checks. 'zae discover' shows what
this instance offers; nothing addon-specific is compiled into this binary.

Credentials: 'zae login' stores a session per instance under ~/.config/zae;
ZAE_TOKEN, when set, is sent instead — for service accounts and CI.
`)
}

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	switch os.Args[1] {
	case "version", "--version", "-v":
		fmt.Println("zae", version)
	case "login":
		// Static, like doctor: signing in is what makes everything else
		// possible, so it cannot be a command an instance declares.
		os.Exit(auth.Login(os.Args[2:]))
	case "logout":
		os.Exit(auth.Logout(os.Args[2:]))
	case "whoami":
		os.Exit(auth.Whoami(os.Args[2:]))
	case "doctor":
		os.Exit(doctor.Run(os.Args[2:], version))
	case "discover":
		os.Exit(doctor.Discover(os.Args[2:]))
	case "require":
		os.Exit(invoke.Require(os.Args[2:]))
	case "addon":
		// Static, like doctor: installing is how an addon reaches the
		// instance, so no addon can declare it. `addon` is therefore not
		// available as a discovered service name.
		os.Exit(addon.Run(os.Args[2:]))
	case "platform":
		// Static for the same reason: the platform's own version is what
		// every declared command depends on, so it cannot be declared by one.
		os.Exit(platform.Run(os.Args[2:]))
	case "backup":
		// Static because a restore stops what declares every other command,
		// and has to be followed while nothing answers.
		os.Exit(backup.Run(os.Args[2:]))
	case "debug":
		// Static like doctor: a platform's logs are read when something is
		// wrong with it, which is when it may not be able to declare anything.
		os.Exit(debug.Run(os.Args[2:], version))
	case "setup":
		// Static like platform: first-run setup is what a platform needs
		// before anything is installed on it that could declare a command.
		os.Exit(setup.Run(os.Args[2:]))
	case "help", "--help", "-h":
		usage()
	default:
		// Anything else is `zae <service> <words…>`: resolved against the
		// instance, never against this binary. A miss is reported by the
		// instance's answer (exit 3/4), not as "unknown command" — that
		// wording, and a usage dump, belong to typos in the static surface.
		if len(os.Args) < 3 || strings.HasPrefix(os.Args[1], "-") {
			fmt.Fprintf(os.Stderr, "zae: usage: %q is not a built-in command; instance commands are `zae <service> <command> --url …`\n", os.Args[1])
			os.Exit(exitcode.Usage)
		}
		os.Exit(invoke.Run(os.Args[1], os.Args[2:]))
	}
}
