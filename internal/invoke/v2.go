package invoke

import (
	"crypto/rand"
	"encoding/json"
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
//  2. the line is held to the command: its flags, its inputs, and for a
//     change that at least one option was given (options.go);
//  3. a command that asks, with no terminal to ask on and no --yes, ends
//     here, before a secret or a file is read;
//  4. the inputs are read: the files and secrets the line names;
//  5. the plan is read and shown, and the question asked;
//  6. the call is made, and its answer shown, paged, written, followed or
//     waited for, as the command declares.
func (r *run) version2() int {
	own := &r.cl.own
	if own.help {
		r.help()
		return exitcode.OK
	}
	if rule := r.svc.CommandRules(r.cmd); rule != nil {
		return refuse(rule)
	}
	if err := r.ownFlagsFit(); err != nil {
		return fail(err)
	}
	if err := nothingToChange(r.cmd, r.cl); err != nil {
		// Named with its service, as every other line about a command.
		return fail(usagef("%s %s", r.svc.Service, err.Error()))
	}
	asks := r.cmd.Confirm != nil && !own.yes
	if asks && !stdinIsTerminal() {
		errf("usage: stdin is not a terminal, so zae will not ask before zae %s — add --yes", r.name())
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

	// A file that is there already is written over only with --force: said
	// before anything is sent, where the line names the file.
	var dest *destination
	// With --json, what a file is a member of is printed as it came, and no
	// file is written.
	if file := r.fileOut(); file.Set() && !(file.OfMember() && own.json) {
		if dest, err = r.destination(); err != nil {
			return fail(err)
		}
	}

	if r.cmd.Confirm != nil {
		if code, goOn := r.confirm(asks); !goOn {
			return code
		}
	} else {
		r.hideCredential()
		// What leaves the machine is named every time, where no question
		// names it.
		for _, one := range in.files() {
			fmt.Fprintf(stderr, "sends %s, %s\n", clean(one.file.path), bytesText(float64(one.file.size)))
		}
	}

	switch {
	case dest != nil && r.fileOut().OfMember():
		return r.memberFile(dest)
	case dest != nil:
		return r.download(dest)
	case r.watching():
		return r.watch()
	case r.cmd.Page != nil:
		return r.list()
	}
	cl, err := r.ownCall(nil)
	if err != nil {
		return r.failed(err, nil)
	}
	ans, err := r.c.send(r.s.ctx, cl)
	if err != nil {
		return r.failed(err, cl)
	}
	if own.wait {
		return r.waitFor(ans)
	}
	r.print(r.cmd.Output, ans)
	if own.follow {
		part := r.cmd.Output.Table()
		return r.follow(part, rowsOf(part, ans.value))
	}
	return exitcode.OK
}

// ownCall is the command's own call: the one that does what the command is
// for, not a read of its plan or of its wait. Where the command declares key,
// each one gets a key of its own, so a page asked for is a call of its own.
func (r *run) ownCall(paged map[string]json.RawMessage) (*call, error) {
	cl, err := build(r.cmd, r.spec(), r.in, paged, r.plan)
	if err == nil && r.cmd.Key {
		cl.key = rand.Text()
	}
	return cl, err
}

// spec is the command's own call, as it is declared, with what its plan was
// about where it is bound to that.
func (r *run) spec() spec {
	sp := spec{method: r.cmd.Method, path: r.cmd.Path, body: r.cmd.Body}
	if r.cmd.Confirm != nil && r.cmd.Confirm.Bind != nil {
		sp.bind, sp.bound = r.cmd.Confirm.Bind.Query, r.bound
	}
	return sp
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
	out := r.fileOut()
	file := out.Set()
	follows := cmd.Output != nil && cmd.Output.Follow != nil || cmd.Watch != nil
	switch {
	case (own.given["limit"] || own.given["all"]) && cmd.Page == nil:
		return usagef("%s is no paged list, and takes neither --limit nor --all", r.name())
	case own.given["limit"] && r.watching():
		// There --limit would be no more than the size of a page.
		return usagef("%s watches every row of its list, and takes no --limit", r.name())
	case own.all && !cmd.Reads():
		// --all makes the command's call once for each page. Only a read
		// is made again: a GET or a GraphQL query, and no question before it.
		return usagef("%s is a list whose call is no read, and zae makes a call again only where it reads: it takes no --all. --limit sets how many rows its one call lists", r.name())
	case (own.given["output"] || own.given["force"]) && !file:
		return usagef("%s answers with no file, and takes neither --output nor --force", r.name())
	case (own.given["output"] || own.given["force"]) && out.OfMember() && own.json:
		return usagef("--json prints the answer of %s and writes no file: give one of --json and --output", r.name())
	case own.follow && !follows:
		return usagef("%s has nothing to follow, and takes no --follow", r.name())
	case own.wait && cmd.Wait == nil:
		return usagef("%s has nothing to wait for, and takes no --wait", r.name())
	case own.given["timeout"] && !own.wait:
		return usagef("--timeout says how long --wait waits, and goes with it")
	case own.follow && own.wait:
		return usagef("--follow and --wait are two ways to stay: give one of them")
	case own.wait && cmd.Page != nil:
		return usagef("%s is a paged list, and has nothing to wait for", r.name())
	}
	return nil
}

// fileOut is what the command declares of a file it answers with.
func (r *run) fileOut() capability.FileOut {
	if r.cmd.Output == nil {
		return capability.FileOut{}
	}
	return r.cmd.Output.File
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
	if own.HasPart() {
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
// Where the command's question goes by what the plan answered (stop, done, typeIf,
// bind),
// a plan that can't be read ends the command, with --yes too: it is never
// taken for one that says nothing.
//
// goOn is false where the command ends here, with code: with 0 where the plan
// says there is nothing to do.
func (r *run) confirm(asks bool) (code int, goOn bool) {
	own, confirm := &r.cl.own, r.cmd.Confirm
	// With --json, stdout is the service's answers and nothing else: the
	// plan's own lines and the question go to stderr.
	var w io.Writer = stdout
	if own.json {
		w = stderr
	}
	// The plan is read before a line is written, as it may name the setting
	// whose value was typed (credential.go).
	var (
		ans *answer
		cl  *call
		err error
	)
	if confirm.Plan != nil {
		if ans, cl, err = r.read(confirm.Plan); err == nil {
			r.plan = ans.value
		}
	}
	r.hideCredential()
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
		if err != nil {
			return r.failed(err, cl), false
		}
		r.print(r.outputOf(confirm.Plan.Output, confirm.Plan.As), ans)
		if !r.planAllows() {
			return exitcode.Failed, false
		}
		if r.nothingToDo() {
			return exitcode.OK, false
		}
	}
	if !asks {
		return exitcode.OK, true
	}

	// What has to be typed: an input's value, or one of the plan's answer —
	// with typeWhen only while that input is given, and with typeIf only where
	// the plan's answer doesn't rule it out.
	want := ""
	if t := confirm.Type; t != nil && r.typed(confirm.TypeWhen) && r.typedIf(confirm.TypeIf) {
		missing := "names no value"
		switch {
		case t.Input != "":
			missing = "the input " + t.Input + " was not given"
			if one := r.in.get(t.Input); one != nil && one.given && !one.p.Secret && !one.hidden && one.file == nil {
				want = clean(one.shown)
			} else if one != nil && (one.p.Secret || one.hidden) {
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
	return r.in.on(typeWhen)
}

// typedIf reports whether the value has to be typed by the plan's answer:
// where typeIf holds, and where the answer holds nothing at its path, as then
// nothing says that the weaker question will do.
func (r *run) typedIf(w *capability.When) bool {
	switch {
	case w == nil:
		return true
	case w.With != "" && !r.in.on(w.With):
		return false
	}
	return at(r.plan, w.Path) == nil || holds(w, r.plan, r.in)
}

// nothingToDo reports whether the plan's answer says there is nothing to do.
func (r *run) nothingToDo() bool {
	done := r.cmd.Confirm.Done
	// An answer with no value at the path never says so.
	return done != nil && at(r.plan, done.Path) != nil && holds(done, r.plan, r.in)
}

// planAllows holds the command to its plan's answer, once it is shown, and
// says why where the command ends there. Nothing was sent then.
func (r *run) planAllows() bool {
	confirm := r.cmd.Confirm
	if confirm.Stop == nil && confirm.Done == nil && confirm.TypeIf == nil && confirm.Bind == nil {
		return true
	}
	if _, ok := r.plan.(*object); !ok {
		errf("failed: %s goes by what its plan answers, and that can't be read; nothing was sent", r.name())
		return false
	}
	if confirm.Stop != nil && holds(confirm.Stop, r.plan, r.in) {
		errf("failed: %s: its plan ends it, by %s; nothing was sent", r.name(), confirm.Stop.Path)
		return false
	}
	// Where there is nothing to do nothing is sent, so no id is needed.
	if b := confirm.Bind; b != nil && !r.nothingToDo() {
		// Without it the change would go to whatever the words of the line
		// stand for by then.
		ok := false
		switch id := at(r.plan, b.Plan).(type) {
		case string:
			r.bound, ok = id, boundID.MatchString(id)
		case json.Number:
			r.bound, ok = id.String(), boundNumber.MatchString(id.String())
		}
		if !ok {
			errf("failed: %s sends what its plan was about with the change, and the plan's answer holds no id at %s; nothing was sent", r.name(), b.Plan)
			return false
		}
	}
	return true
}
