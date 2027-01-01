package invoke

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/zaentrum/zae/internal/capability"
	"github.com/zaentrum/zae/internal/exitcode"
)

// Watching.
//
// A command's watch reads again until what it watches has ended, and prints
// each row of the reading's list once: with --follow, or always where the
// watch says so. A reading is the watch's own read, or the command's call
// again where that is a read. Only readings are made again, and none carries a
// key.
//
//   - A row is told from another by the values at the watch's key. It is
//     printed in the state of the first reading its `row` holds in, and not
//     again, however it changes after.
//   - A list holds its newest row first, as one that is followed does: the
//     rows of a reading are printed from the last of them to the first.
//   - The first reading reads every page. A later one reads pages until one
//     holds no row but those printed or waited for already, and until it has
//     met again each row that it still waits for. Where the list grew while it
//     was read, a row comes twice: it is printed once, where it stood last,
//     so that the order stays.
//   - Where `until` holds, every page is read once more before zae ends, so
//     that no row of the end is missed.
//
// A reading that gets no answer, and one answered as a service that is being
// restarted answers, is made again for watchPatience and no longer. Ctrl-C
// ends the watching, and sends nothing.

var (
	// watchEvery is how long zae waits between two readings where the watch
	// says nothing, and watchLeast and watchMost what it takes of one that
	// does.
	watchEvery = 5 * time.Second
	watchLeast = time.Second
	watchMost  = time.Minute
	// watchPatience is how long readings may fail, one after the other,
	// before the watching ends.
	watchPatience = 2 * time.Minute
	// watchNow is the clock of that, and watchSleep the wait between two
	// readings, false where the session ended: variables, so that a test
	// gives the time.
	watchNow   = time.Now
	watchSleep = (*run).pause
)

// watching reports whether the command stays and watches.
func (r *run) watching() bool {
	w := r.cmd.Watch
	return w != nil && (r.cl.own.follow || w.Always)
}

// watcher is one command being watched.
type watcher struct {
	r *run
	w *capability.Watch
	// out is how a reading is shown, and table the part of it whose rows are
	// watched.
	out, table *capability.Output
	// path is the watch's read with the command's answer in it, "" where the
	// command's own call is read again.
	path string
	page *capability.Page
	// n and size are the rows a page keeps and asks for; probe asks for one
	// more, to know whether there are more.
	n, size int
	probe   bool

	// printed are the rows printed, by key; pending those read and not yet
	// printed, as `row` didn't hold.
	printed, pending map[string]bool
	// head is what was printed above the rows; headed, that a row was; and
	// widths how wide each column has been.
	head   string
	headed bool
	widths []int

	until, failed *capability.When
	// called is set once the command's own call is answered.
	called bool
}

// reading is what one reading found: the first page's answer, the rows with
// the newest first, and whether every page was read.
type reading struct {
	first *answer
	rows  []any
	whole bool
}

// watch runs the command, and reads until what it watches has ended.
func (r *run) watch() int {
	w, own := r.cmd.Watch, &r.cl.own
	v := &watcher{r: r, w: w, out: r.svc.Reading(r.cmd), printed: map[string]bool{}, pending: map[string]bool{}}
	v.table = v.out.Table()
	v.page = w.Page
	if v.page == nil && w.Read == nil {
		v.page = r.cmd.Page
	}
	if v.page != nil {
		// A watch reads every row, so its pages are the largest there are.
		v.n, v.size, v.probe = r.pageSize(v.page, true)
	}

	if w.Read != nil {
		// Before the command's call is made: whether what comes after it can be.
		if err := v.readable(); err != nil {
			return r.failed(err, nil)
		}
		cl, err := r.ownCall(nil)
		if err != nil {
			return r.failed(err, nil)
		}
		ans, err := r.c.send(r.s.ctx, cl)
		if err != nil {
			if r.s.interrupted() {
				// The call may have arrived, and may not have.
				errf("undetermined: %s: interrupted; whether it was done is not known", r.name())
				return r.s.exitCode()
			}
			return r.failed(err, cl)
		}
		v.called = true
		v.conditions(ans.value)
		if own.json {
			printAsItCame(stdout, ans.raw)
		} else {
			v.head = v.render(r.cmd.Output, ans)
			fmt.Fprint(stdout, v.head)
		}
		path, missing := watchPath(w.Read.Path, ans.value)
		if missing != "" {
			errf("failed: %s watches what its answer names at %s, and the answer holds no id there; the call was made, and nothing is watched", r.name(), missing)
			return exitcode.Failed
		}
		v.path = path
	}

	every := time.Duration(w.Every)
	if every == 0 {
		every = watchEvery
	}
	every = max(watchLeast, min(every, watchMost))

	whole := true
	var failing time.Time // since when no reading succeeded
	for {
		got, cl, err := v.read(whole)
		switch {
		case r.s.interrupted():
			return v.interrupted()
		case err != nil && !v.called:
			// The command's own call, which nothing came before.
			return r.failed(err, cl)
		case err != nil && !watchPasses(err):
			code := r.failed(err, cl)
			v.ended()
			return code
		case err != nil:
			switch now := watchNow(); {
			case failing.IsZero():
				failing = now
				errf("%s: a reading failed: %s; reading again for up to %s", r.name(), v.why(err), AgeText(watchPatience))
			case now.Sub(failing) >= watchPatience:
				errf("undetermined: %s: no reading succeeded for %s: %s; watching ended, and nothing was stopped",
					r.name(), AgeText(watchPatience), v.why(err))
				return exitcode.Undetermined
			}
		default:
			failing = time.Time{}
			done := holds(v.until, got.first.value, r.in)
			if done && !got.whole {
				// The end is read whole before it ends.
				whole = true
				continue
			}
			v.print(got)
			if done {
				return v.end(got.first)
			}
			whole = false
		}
		if !watchSleep(r, every) || r.s.interrupted() {
			return v.interrupted()
		}
	}
}

// readable reports why no reading of the watch's read could be made: an input
// its path names and the line leaves out, or gives so that it can't stand in a
// path. The ids of the command's answer aren't there yet, so a 0 stands for
// each. The rest of the path is held to the rules before any command runs.
func (v *watcher) readable() error {
	var paged map[string]json.RawMessage
	if v.page != nil {
		paged = pageOf(v.page, v.size, 0, nil)
	}
	path := capability.AnswerValue.ReplaceAllString(v.w.Read.Path, "0")
	_, err := build(v.r.cmd, spec{method: "GET", path: path}, v.r.in, paged, nil)
	return err
}

// why is a reading's failure for a line of zae's: what a service said with
// the secrets and the bearer taken out before it is cut.
func (v *watcher) why(err error) string {
	var refused *errRefused
	if errors.As(err, &refused) {
		return refused.line(v.r.said)
	}
	return v.r.said(err.Error())
}

// conditions puts the command's own answer into what ends the watching.
func (v *watcher) conditions(answer any) {
	v.until, v.failed = ofAnswer(v.w.Until, answer), ofAnswer(v.w.Failed, answer)
}

// ended says that the watching is over, and what it watched is not.
func (v *watcher) ended() { errf("%s: watching ended; nothing was stopped", v.r.name()) }

// interrupted ends the watching for a signal.
func (v *watcher) interrupted() int {
	v.ended()
	return v.r.s.exitCode()
}

// call is one page of a reading.
func (v *watcher) call(paged map[string]json.RawMessage) (*call, error) {
	r := v.r
	switch {
	case v.path != "":
		return build(r.cmd, spec{method: "GET", path: v.path}, r.in, paged, nil)
	case !v.called:
		// The command's own call, with its key where it declares one.
		return r.ownCall(paged)
	}
	return build(r.cmd, r.spec(), r.in, paged, r.plan)
}

// rowID is what tells a row from another: the values at the key's paths, and
// where it holds none of them the row itself.
func rowID(key capability.OneOrPath, row any) string {
	values, some := make([]any, len(key)), false
	for i, path := range key {
		values[i] = at(row, path)
		some = some || values[i] != nil
	}
	if !some {
		return "row " + string(encode(row))
	}
	return "key " + string(encode(values))
}

// read reads the list: every page of it, or where whole is false the pages
// down to the rows that were read before.
func (v *watcher) read(whole bool) (*reading, *call, error) {
	r, page := v.r, v.page
	var (
		first  *answer
		rows   []any
		cursor json.RawMessage
		end    bool
	)
	seen := map[string]bool{}
	for pages := 1; ; pages++ {
		var paged map[string]json.RawMessage
		if page != nil {
			paged = pageOf(page, v.size, len(rows), cursor)
		}
		cl, err := v.call(paged)
		if err != nil {
			return nil, nil, err
		}
		ans, err := r.c.send(r.s.ctx, cl)
		if err != nil {
			return nil, cl, err
		}
		if !ans.json {
			return nil, cl, &errNoAnswer{errors.New("the answer is no JSON")}
		}
		if first == nil {
			first = ans
			if !v.called {
				v.called = true
				v.conditions(ans.value)
				if !r.cl.own.json {
					v.head = v.render(v.out, ans)
					fmt.Fprint(stdout, v.head)
				}
			}
		}
		got := rowsOf(v.table, ans.value)
		more := false
		if v.probe && len(got) > v.n {
			got, more = got[:v.n], true
		}
		news := false
		for _, row := range got {
			k := rowID(v.w.Key, row)
			news = news || !v.printed[k] && !v.pending[k]
			seen[k] = true
			rows = append(rows, row)
		}
		if page == nil {
			end = true
			break
		}
		before := cursor
		if page.Total != "" {
			count, ok := number(at(ans.value, page.Total))
			more = ok && float64(len(rows)) < count
		}
		if page.Next != "" && (page.Total == "" || page.Offset == "") {
			next := at(ans.value, page.Next)
			more, cursor = holdsValue(next), encode(next)
		}
		starts := page.Offset != "" || (page.Cursor != "" && string(cursor) != string(before))
		if !more || len(got) == 0 || !starts {
			end = true
			break
		}
		if !whole && !news && allIn(v.pending, seen) {
			break
		}
		if pages >= allPages || len(rows) >= allRows {
			return nil, cl, &ended{line: fmt.Sprintf("failed: %s: the list goes on past what zae reads, %d pages or %d rows", clean(r.name()), allPages, allRows), code: exitcode.Failed}
		}
	}

	out := &reading{first: first, rows: rows, whole: end}
	// A section that is left out has no rows to print.
	for i := range v.out.Sections {
		if sec := &v.out.Sections[i]; &sec.Output == v.table && !holds(sec.When, first.value, r.in) {
			out.rows = nil
		}
	}
	return out, nil, nil
}

// allIn reports whether every key of want is among have.
func allIn(want, have map[string]bool) bool {
	for k := range want {
		if !have[k] {
			return false
		}
	}
	return true
}

// print prints the rows of a reading that are to be printed now.
func (v *watcher) print(got *reading) {
	r := v.r
	var fresh []any
	here := map[string]bool{}
	for i := len(got.rows) - 1; i >= 0; i-- {
		row := got.rows[i]
		k := rowID(v.w.Key, row)
		here[k] = true
		switch {
		case v.printed[k]:
		case !holds(v.w.Row, row, r.in):
			v.pending[k] = true
		default:
			v.printed[k] = true
			delete(v.pending, k)
			fresh = append(fresh, row)
		}
	}
	if got.whole {
		// A row that left the list is not waited for.
		for k := range v.pending {
			if !here[k] {
				delete(v.pending, k)
			}
		}
	}
	switch {
	case len(fresh) == 0:
	case r.cl.own.json:
		for _, row := range fresh {
			printAsItCame(stdout, encode(row))
		}
	default:
		if !v.headed {
			if v.head != "" {
				fmt.Fprintln(stdout)
			}
			for i := range v.out.Sections {
				if sec := &v.out.Sections[i]; &sec.Output == v.table && sec.Title != "" {
					fmt.Fprintln(stdout, clean(sec.Title))
				}
			}
		}
		v.rows(fresh)
		v.headed = true
	}
}

// rows prints rows as the table's others, with the headings above the first. A
// column is as wide as its widest value so far, so that what comes later stays
// under its heading.
func (v *watcher) rows(fresh []any) {
	cols := v.table.Columns
	if _, sentence := cols.Sentence(); sentence {
		v.r.show.table(v.table, fresh, false)
		return
	}
	var lines [][]string
	if !v.headed {
		names := make([]string, len(cols))
		for i, c := range cols {
			names[i] = strings.ToUpper(clean(c.Heading))
		}
		lines = append(lines, names)
		v.widths = make([]int, len(cols))
	}
	for _, row := range fresh {
		cells := make([]string, len(cols))
		for i, c := range cols {
			cells[i] = cell(at(row, c.Path), c.Format, c.Values)
		}
		lines = append(lines, cells)
	}
	for _, line := range lines {
		for i, c := range line {
			v.widths[i] = max(v.widths[i], utf8.RuneCountInString(c))
		}
	}
	for _, line := range lines {
		var b strings.Builder
		for i, c := range line {
			b.WriteString(c)
			if i < len(line)-1 {
				b.WriteString(strings.Repeat(" ", v.widths[i]+2-utf8.RuneCountInString(c)))
			}
		}
		fmt.Fprintln(stdout, b.String())
	}
}

// end prints how it ended: with --json the answer that ended it, else what
// stands above the rows where that reads differently by now.
func (v *watcher) end(last *answer) int {
	r := v.r
	if r.cl.own.json {
		printAsItCame(stdout, last.raw)
	} else if head := v.render(v.out, last); head != "" && head != v.head {
		if v.head != "" || v.headed {
			fmt.Fprintln(stdout)
		}
		fmt.Fprint(stdout, head)
	}
	// Without is, not or set it holds for every answer.
	if v.failed.Conditioned() && holds(v.failed, last.value, r.in) {
		return exitcode.Failed
	}
	return exitcode.OK
}

// render is an answer as an output shows it, but for the table whose rows are
// watched.
func (v *watcher) render(o *capability.Output, ans *answer) string {
	if !ans.json {
		return ""
	}
	var b bytes.Buffer
	s := &shower{w: io.Writer(&b), in: v.r.in}
	switch {
	case !o.HasPart():
		s.plain(ans.value)
	default:
		if rest := withoutTable(o); rest.HasPart() {
			s.show(rest, ans.value)
		}
	}
	return b.String()
}

// withoutTable is an output without the table whose rows are watched.
func withoutTable(o *capability.Output) *capability.Output {
	out, table := *o, o.Table()
	if table == o {
		out.Items, out.Columns = nil, nil
		return &out
	}
	out.Sections = nil
	for i := range o.Sections {
		sec := o.Sections[i]
		if &o.Sections[i].Output == table {
			sec.Items, sec.Columns = nil, nil
			if !sec.Output.HasPart() {
				continue
			}
		}
		out.Sections = append(out.Sections, sec)
	}
	return &out
}

// watchPath is the path of a watch's read with the values of the command's own
// answer in it. A value is one a service gave, so it is taken only in the form
// of an id, as what a plan's answer binds a call to is. missing is the first
// path of the answer that holds none.
func watchPath(path string, answer any) (filled, missing string) {
	before, query, hasQuery := strings.Cut(path, "?")
	fill := func(part string, escape func(string) string) string {
		return capability.AnswerValue.ReplaceAllStringFunc(part, func(m string) string {
			name := capability.AnswerValue.FindStringSubmatch(m)[1]
			switch x := at(answer, name).(type) {
			case string:
				if boundID.MatchString(x) {
					return escape(x)
				}
			case json.Number:
				if boundNumber.MatchString(x.String()) {
					return escape(x.String())
				}
			}
			if missing == "" {
				missing = name
			}
			return m
		})
	}
	filled = fill(before, url.PathEscape)
	if hasQuery {
		filled += "?" + fill(query, url.QueryEscape)
	}
	return filled, missing
}

// watchPasses reports a reading's failure that the watching goes on after: no
// answer, and the answers of a service, or of what stands before it, while it
// is restarted. A 404 with the service's own sentence is no such answer: what
// is watched is gone.
func watchPasses(err error) bool {
	var (
		gone    *errNotFoundSaid
		refused *errRefused
	)
	switch {
	case passes(err):
		return true
	case errors.As(err, &gone):
		return false
	case errors.Is(err, errNotFound):
		return true
	case errors.As(err, &refused):
		s := refused.status
		return s >= 500 || s == http.StatusRequestTimeout || s == http.StatusTooManyRequests
	}
	return false
}
