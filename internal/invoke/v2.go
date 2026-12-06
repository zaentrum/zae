package invoke

import (
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/zaentrum/zae/internal/capability"
	"github.com/zaentrum/zae/internal/exitcode"
)

// version2 runs a command of version 2 of the descriptor.
//
// The order is the order of what may go wrong, cheapest first, so that the
// later a failure the less there is to undo — and so that nothing is read,
// asked or sent for a command zae will not run:
//
//  1. the command is held to the rules of whose descriptor it is;
//  2. the line is held to the command: its flags, its inputs;
//  3. a command that asks, with no terminal to ask on and no --yes, ends
//     here, before a secret or a file is read;
//  4. the inputs are read: the files and secrets the line names;
//  5. the plan is read and shown, and the question asked;
//  6. the call is made, and its answer shown as the command declares.
func (r *run) version2() int {
	own := &r.cl.own
	if own.help {
		r.help()
		return exitcode.OK
	}
	if rule := r.svc.CommandRules(r.cmd); rule != nil {
		return refuse(rule)
	}
	if r.beyond() {
		return refuse(&capability.RuleError{Rule: capability.NewerSchema, Service: r.svc.Service, Command: r.cmd.Name})
	}
	if err := r.ownFlagsFit(); err != nil {
		return fail(err)
	}
	asks := r.cmd.Confirm != nil && !own.yes
	if asks && !stdinIsTerminal() {
		errf("usage: stdin is not a terminal, so zae will not ask before %s — add --yes", r.doing())
		return exitcode.Usage
	}

	in, err := readInputs(r.s, r.cmd, r.cl)
	if err != nil {
		if errors.Is(err, errInterrupted) {
			return r.s.exitCode()
		}
		return fail(err)
	}
	defer in.close()
	r.in = in
	r.c = newCaller(targetOf(r.base, r.doc, r.svc), r.cmd)
	r.show = &shower{w: stdout, in: in}

	if r.cmd.Confirm != nil {
		if code, goOn := r.confirm(asks); !goOn {
			return code
		}
	} else {
		// What leaves the machine is named every time, where no question
		// names it.
		for _, one := range in.files() {
			fmt.Fprintf(stderr, "sends %s, %s\n", clean(one.file.path), bytesText(float64(one.file.size)))
		}
	}

	cl, err := build(r.cmd, r.spec(), in, nil, r.plan)
	if err != nil {
		return r.failed(err, nil)
	}
	ans, err := r.c.send(r.s.ctx, cl)
	if err != nil {
		return r.failed(err, cl)
	}
	r.print(r.cmd.Output, ans)
	return exitcode.OK
}

// beyond reports a command that needs more of version 2 than is built yet:
// a list that is paged, an answer that is a file, a stream to follow, a state
// to wait for. Run as a plain call, a paged list would be cut where its
// service cuts it and a file poured onto the terminal, so zae says the
// command is declared in more of the schema than it knows, and runs none of
// it. A command that only may be followed or waited for runs, without that.
func (r *run) beyond() bool {
	c, own := r.cmd, &r.cl.own
	return c.Page != nil || (c.Output != nil && c.Output.File) ||
		(own.follow && c.Output != nil && c.Output.Follow != nil) || (own.wait && c.Wait != nil)
}

// help prints what a command is and does, in its descriptor's own words.
func (r *run) help() {
	outf("zae %s --url … [arguments] [flags]", r.name())
	if s := strings.TrimSpace(r.cmd.Summary); s != "" {
		outf("  %s", s)
	}
}

// spec is the command's own call, as it is declared.
func (r *run) spec() spec {
	return spec{method: r.cmd.Method, path: r.cmd.Path, body: r.cmd.Body}
}

// doing is what the command does, in its descriptor's own words.
func (r *run) doing() string {
	if s := strings.TrimSpace(r.cmd.Summary); s != "" {
		return s
	}
	return "running " + r.name()
}

// ownFlagsFit holds zae's own flags to the command: each is taken only where
// the command declares what it is for.
func (r *run) ownFlagsFit() error {
	own, cmd := &r.cl.own, r.cmd
	for _, flag := range []string{"arg", "query", "data"} {
		if own.given[flag] {
			return usagef("%s takes its inputs as flags and arguments of its own, listed by --help; --%s is for a command of version 1", r.name(), flag)
		}
	}
	file := cmd.Output != nil && cmd.Output.File
	follows := cmd.Output != nil && cmd.Output.Follow != nil
	switch {
	case (own.given["limit"] || own.given["all"]) && cmd.Page == nil:
		return usagef("%s is no paged list, and takes neither --limit nor --all", r.name())
	case (own.given["output"] || own.given["force"]) && !file:
		return usagef("%s answers with no file, and takes neither --output nor --force", r.name())
	case own.follow && !follows:
		return usagef("%s has nothing to follow, and takes no --follow", r.name())
	case own.wait && cmd.Wait == nil:
		return usagef("%s has nothing to wait for, and takes no --wait", r.name())
	case own.given["timeout"] && !own.wait:
		return usagef("--timeout says how long --wait waits, and goes with it")
	case own.follow && own.wait:
		return usagef("--follow and --wait are two ways to stay: give one of them")
	}
	return nil
}

// print prints an answer: as it came with --json, else as an output says.
func (r *run) print(o *capability.Output, ans *answer) {
	switch {
	case r.cl.own.json:
		printAsItCame(stdout, ans.raw)
	case !ans.json:
		printAsItCame(stdout, ans.raw)
	default:
		r.show.show(o, ans.value)
	}
}

// outputOf is how a read's answer is shown: with an output of its own, or
// with the output of the command of the same service that as names. nil
// where it has neither: such an answer prints as fields, a label for each
// value at its top.
func (r *run) outputOf(own *capability.Output, as string) *capability.Output {
	if hasPart(own) {
		return own
	}
	if as != "" {
		if c := r.svc.Command(as); c != nil {
			return c.Output
		}
	}
	return nil
}

// read makes a read — a plan's, a wait's — with the command's inputs: a GET
// at its path, or its GraphQL query posted where the command's own is.
func (r *run) read(rd *capability.Read) (*answer, *call, error) {
	sp := spec{method: "GET", path: rd.Path}
	if len(rd.Body) > 0 {
		sp.method, sp.body = "POST", rd.Body
		if sp.path == "" {
			sp.path = r.cmd.Path
		}
	}
	cl, err := build(r.cmd, sp, r.in, nil, nil)
	if err != nil {
		return nil, nil, err
	}
	ans, err := r.c.send(r.s.ctx, cl)
	return ans, cl, err
}

// confirm shows a command's plan and asks: the instance, what the command
// does, each input with its value, a secret as "set", a file with its size,
// and the answer of its plan; then "go on? [y/N]", or for what can't be got
// back the value that has to be typed. --yes goes on without asking.
//
// goOn is false where the command ends here, with code.
func (r *run) confirm(asks bool) (code int, goOn bool) {
	own, confirm := &r.cl.own, r.cmd.Confirm
	// With --json, stdout is the service's answers and nothing else: the
	// plan's own lines and the question go to stderr.
	var w io.Writer = stdout
	if own.json {
		w = stderr
	}
	fmt.Fprintf(w, "%s — %s\n", clean(r.base), clean(r.name()))
	if s := strings.TrimSpace(r.cmd.Summary); s != "" {
		fmt.Fprintf(w, "  %s\n", clean(s))
	}
	for _, one := range r.in.order {
		if one.given && one.file == nil {
			fmt.Fprintf(w, "  %-13s %s\n", clean(capability.FlagName(one.p.Name)), clean(one.shown))
		}
	}
	// What leaves the machine is named on a line of its own: in the question
	// where the command asks, and on stderr where it doesn't.
	for _, one := range r.in.files() {
		to := w
		if !asks {
			to = stderr
		}
		fmt.Fprintf(to, "sends %s, %s\n", clean(one.file.path), bytesText(float64(one.file.size)))
	}
	if confirm.Plan != nil {
		ans, cl, err := r.read(confirm.Plan)
		if err != nil {
			return r.failed(err, cl), false
		}
		r.plan = ans.value
		r.print(r.outputOf(confirm.Plan.Output, confirm.Plan.As), ans)
	}
	if !asks {
		return exitcode.OK, true
	}

	// What has to be typed: an input's value, or one of the plan's answer —
	// with typeWhen only while that input is given.
	want := ""
	if t := confirm.Type; t != nil && r.typed(confirm.TypeWhen) {
		missing := "names no value"
		switch {
		case t.Input != "":
			missing = "the input " + t.Input + " was not given"
			if one := r.in.get(t.Input); one != nil && one.given && !one.p.Secret && one.file == nil {
				want = clean(one.shown)
			} else if one != nil && one.p.Secret {
				missing = "the input " + t.Input + " is a secret, which is never shown"
			}
		case t.Plan != "":
			missing = "the plan's answer holds no " + t.Plan
			if v := at(r.plan, t.Plan); v != nil {
				want = clean(word(v))
			}
		}
		// What can't be got back is typed, or not done: where there is no
		// value to type, the question does not become one that y answers.
		if want = strings.TrimSpace(want); want == "" {
			errf("%s asks for a value to be typed before it goes on, and %s; nothing was sent", r.name(), missing)
			return exitcode.Failed, false
		}
	}
	if want != "" {
		fmt.Fprintf(w, "type %s to go on: ", want)
	} else {
		fmt.Fprint(w, "go on? [y/N] ")
	}
	line, err := r.s.readLine()
	if errors.Is(err, errInterrupted) {
		fmt.Fprintln(w)
		return r.s.exitCode(), false
	}
	// Anything but the value, or y or yes, is no — an empty line and a
	// closed stdin included — so a stray Enter never changes anything.
	line = strings.TrimSpace(line)
	yes := err == nil && (line == want && want != "" || want == "" && (strings.EqualFold(line, "y") || strings.EqualFold(line, "yes")))
	if err != nil {
		fmt.Fprintln(w)
	}
	if !yes {
		fmt.Fprintln(w, "nothing changed")
		return exitcode.Failed, false
	}
	return exitcode.OK, true
}

// typed reports whether the value has to be typed: always where typeWhen
// names no input, and else only while that bool input is given.
func (r *run) typed(typeWhen string) bool {
	if typeWhen == "" {
		return true
	}
	one := r.in.get(typeWhen)
	return one != nil && one.given && string(one.body) == "true"
}
