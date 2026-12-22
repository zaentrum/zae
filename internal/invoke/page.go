package invoke

import (
	"encoding/json"
	"strconv"

	"github.com/zaentrum/zae/internal/capability"
	"github.com/zaentrum/zae/internal/exitcode"
)

// Pages.
//
// A list prints as many rows as its page declares; --limit sets how many,
// and --all follows every page — without --limit in pages of the page's max,
// where it names one and a size input. After the rows zae prints the count of
// all where the page names a total, or that there are more:
//
//   - where the page names a total, there are more while fewer rows are
//     printed than it counts;
//   - where it names a next, there are more while the answer gives a cursor,
//     also beside a total, which then only says how many there are in all
//     (unless the page starts by offset: the total decides then);
//   - where it names neither, zae asks for one row more than it prints, and
//     there are more where that row comes. The next page starts after the
//     last row printed, and --all stops at a page that brings no row more.
//     --all asks for no more than the max, and prints one row less.
//
// --all makes the command's call once for each page, so it is taken only for
// a command whose call is a read (ownFlagsFit), and it reads allPages pages
// or allRows rows at most.

const (
	// pageDefault is how many rows a list prints where its page names no
	// default; pageMost the most --limit takes, where it names no max and
	// never more.
	pageDefault = 50
	pageMost    = 500
)

// allPages and allRows are the most --all reads: a list of the platform is
// far below either, and a service that always names one page more does not
// keep zae reading, and holding what it read, without an end. A list that
// goes on past them is cut: what zae read is printed, stderr says that it is
// not the whole list, and the command fails. Variables, so that a test is
// small.
var (
	allPages = 1000
	allRows  = 100000
)

// pageMax is the most --limit takes for a page.
func pageMax(p *capability.Page) int {
	if p.Max > 0 && p.Max < pageMost {
		return p.Max
	}
	return pageMost
}

// pagedPart is the part of an output whose table is the paged list: the
// output itself, or among its sections the last that is a table. nil where
// there is no output: the answer itself is the list.
func pagedPart(o *capability.Output) *capability.Output {
	if o == nil {
		return nil
	}
	for i := len(o.Sections) - 1; i >= 0; i-- {
		if sec := &o.Sections[i].Output; sec.Items != nil || len(sec.Columns) > 0 {
			return sec
		}
	}
	return o
}

// pageOf are the inputs zae fills for one page: how many, and where it
// starts.
func pageOf(p *capability.Page, size, printed int, cursor json.RawMessage) map[string]json.RawMessage {
	paged := map[string]json.RawMessage{}
	if p.Size != "" {
		paged[p.Size] = json.RawMessage(strconv.Itoa(size))
	}
	if p.Offset != "" {
		paged[p.Offset] = json.RawMessage(strconv.Itoa(printed))
	}
	if p.Cursor != "" && cursor != nil {
		paged[p.Cursor] = cursor
	}
	return paged
}

// list runs a command whose answer is a paged list.
func (r *run) list() int {
	page, own := r.cmd.Page, &r.cl.own
	most := pageMax(page)
	if own.given["limit"] && own.limit > most {
		return fail(usagef("--limit takes %d at most for %s", most, r.name()))
	}
	n := page.Default
	if n <= 0 {
		n = pageDefault
	}
	// Without a total and without a cursor, one row more than is printed
	// says whether there are more.
	probe := page.Total == "" && page.Next == ""
	// --all in the largest pages the command declares: the fewest calls. Only
	// where the page has a size input to ask with; and the row more is asked
	// for inside the max, as a service that takes no more would answer a page
	// that looks like the last.
	if own.all && page.Size != "" && page.Max > 1 {
		n = most
		if probe && n+1 > page.Max {
			n = page.Max - 1
		}
	}
	if own.given["limit"] {
		n = own.limit
	}
	if n > most {
		n = most
	}
	size := n
	if probe {
		size++
	}
	part := pagedPart(r.cmd.Output)

	var (
		first  *answer
		rows   []any
		cursor json.RawMessage
		total  any
		more   bool
		cut    bool
	)
	for pages := 1; ; pages++ {
		cl, err := build(r.cmd, r.spec(), r.in, pageOf(page, size, len(rows), cursor), r.plan)
		if err != nil {
			return r.failed(err, nil)
		}
		ans, err := r.c.send(r.s.ctx, cl)
		if err != nil {
			return r.failed(err, cl)
		}
		if first == nil {
			first = ans
		}
		if own.json || !ans.json {
			printAsItCame(stdout, ans.raw)
		}
		got := rowsOf(part, ans.value)
		more = false
		if probe && len(got) > n {
			got, more = got[:n], true
		}
		rows = append(rows, got...)
		before := cursor
		if page.Total != "" {
			total = at(ans.value, page.Total)
			count, ok := number(total)
			more = ok && float64(len(rows)) < count
		}
		// A page with a cursor is followed by it, a total beside it or not.
		if page.Next != "" && (page.Total == "" || page.Offset == "") {
			next := at(ans.value, page.Next)
			more, cursor = holdsValue(next), encode(next)
		}
		// --all follows every page: until none is left, a page brings no
		// row more, or nothing says where the next one starts.
		starts := page.Offset != "" || (page.Cursor != "" && string(cursor) != string(before))
		if !own.all || !more || len(got) == 0 || !starts {
			break
		}
		if cut = pages >= allPages || len(rows) >= allRows; cut {
			break
		}
	}

	if !own.json && first.json {
		if part == nil {
			r.show.table(nil, rows, true)
		} else {
			r.show.rows = map[*capability.Output][]any{part: rows}
			r.show.show(r.cmd.Output, first.value)
		}
		switch {
		case page.Total != "" && total != nil:
			outf("%d of %s", len(rows), word(total))
		case more && !cut:
			outf("more: --all lists them all")
		}
	}
	// After the rows, so that it is the last thing read.
	if cut {
		errf("failed: %s: the list goes on past what --all reads, %d pages or %d rows; what is printed is not the whole list. Narrow the list with its inputs",
			r.name(), allPages, allRows)
		return exitcode.Failed
	}
	if own.follow {
		return r.follow(part, rows)
	}
	return exitcode.OK
}
