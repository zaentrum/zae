package invoke

import (
	"encoding/json"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/zaentrum/zae/internal/capability"
)

// How an answer is shown.
//
// A command's output says how its answer is printed, and a plan's and a
// wait's read are printed the same way. So the words of a declared command
// are the descriptor's, and zae knows none of them: it knows a table, lines
// of a label and a value, sentences, and four formats.

// now is the clock, and local the time zone a date is written in: variables
// so that a test names both.
var (
	now   = time.Now
	local = func() *time.Location { return time.Local }
)

// shower prints answers for one run of a command.
type shower struct {
	w io.Writer
	// in are the command's inputs, which a sentence may name.
	in *inputs
	// rows are a table's rows where they are not the answer's own: a paged
	// list's, which holds the rows of every page read.
	rows map[*capability.Output][]any
}

// show prints an answer as its output says. Without one, a list prints as a
// table, a column for each value of its first row, and one thing as lines of
// a label and its value.
func (s *shower) show(o *capability.Output, v any) {
	if !o.HasPart() {
		s.plain(v)
		return
	}
	// One part, or sections; an output that holds both prints its own part
	// before them.
	first := true
	if o.Items != nil || len(o.Columns) > 0 || len(o.Fields) > 0 || len(o.Lines) > 0 {
		s.part(o, v)
		first = false
	}
	for i := range o.Sections {
		sec := &o.Sections[i]
		if !holds(sec.When, v, s.in) {
			continue
		}
		if !first {
			fmt.Fprintln(s.w)
		}
		first = false
		if sec.Title != "" {
			fmt.Fprintln(s.w, clean(sec.Title))
		}
		s.part(&sec.Output, v)
	}
}

// part prints one part: sentences, lines of a label and a value, a table.
func (s *shower) part(o *capability.Output, v any) {
	for i := range o.Lines {
		if line := &o.Lines[i]; holds(line.When, v, s.in) {
			fmt.Fprintln(s.w, s.sentence(line, v))
		}
	}
	if len(o.Fields) > 0 {
		tw := tabwriter.NewWriter(s.w, 0, 0, 2, ' ', 0)
		for i := range o.Fields {
			if f := &o.Fields[i]; holds(f.When, v, s.in) {
				fmt.Fprintf(tw, "%s\t%s\n", clean(f.Label), cell(at(v, f.Path), f.Format, f.Values))
			}
		}
		tw.Flush()
	}
	if o.Items != nil || len(o.Columns) > 0 {
		rows, paged := s.rows[o]
		if !paged {
			rows = rowsOf(o, v)
		}
		s.table(o, rows, true)
	}
}

// rowsOf are a table's rows: the list at the path its output names, or the
// answer itself where it names none.
func rowsOf(o *capability.Output, v any) []any {
	if o != nil && o.Items != nil {
		v = at(v, *o.Items)
	}
	rows, _ := v.([]any)
	return rows
}

// table prints rows under their headings, in capitals as in zae's other
// tables. Without declared columns there is a column for each value of the
// first row. Where the columns are a sentence, each row is printed as it, and
// there are no headings.
func (s *shower) table(o *capability.Output, rows []any, headings bool) {
	var cols capability.Columns
	if o != nil {
		cols = o.Columns
	}
	if text, ok := cols.Sentence(); ok {
		for _, row := range rows {
			fmt.Fprintln(s.w, clean(s.filled(text, row, nil, true)))
		}
		return
	}
	if len(cols) == 0 {
		if len(rows) == 0 {
			return
		}
		first, ok := rows[0].(*object)
		if !ok {
			for _, row := range rows {
				fmt.Fprintln(s.w, cell(row, "", nil))
			}
			return
		}
		for _, k := range first.keys {
			cols = append(cols, capability.Column{Heading: k, Path: k})
		}
	}
	tw := tabwriter.NewWriter(s.w, 0, 0, 2, ' ', 0)
	if headings {
		names := make([]string, len(cols))
		for i, c := range cols {
			names[i] = strings.ToUpper(clean(c.Heading))
		}
		fmt.Fprintln(tw, strings.Join(names, "\t"))
	}
	for _, row := range rows {
		cells := make([]string, len(cols))
		for i, c := range cols {
			cells[i] = cell(at(row, c.Path), c.Format, c.Values)
		}
		fmt.Fprintln(tw, strings.Join(cells, "\t"))
	}
	tw.Flush()
}

// plain prints an answer no output describes.
func (s *shower) plain(v any) {
	switch x := v.(type) {
	case []any:
		s.table(nil, x, true)
	case *object:
		tw := tabwriter.NewWriter(s.w, 0, 0, 2, ' ', 0)
		for _, k := range x.keys {
			fmt.Fprintf(tw, "%s\t%s\n", clean(k), cell(x.vals[k], "", nil))
		}
		tw.Flush()
	case nil:
	default:
		fmt.Fprintln(s.w, cell(v, "", nil))
	}
}

// lineBreaks writes each line break of a value as two characters, \n or \r:
// in a sentence that is printed for a row, a value that holds several lines is
// shown as that, and starts no line of its own.
var lineBreaks = strings.NewReplacer("\r\n", `\n`, "\n", `\n`, "\r", `\r`, "\u0085", `\n`, "\u2028", `\n`, "\u2029", `\n`)

// showingBreaks is a value with the line breaks of its texts written out.
func showingBreaks(v any) any {
	switch x := v.(type) {
	case string:
		return lineBreaks.Replace(x)
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = showingBreaks(e)
		}
		return out
	}
	return v
}

// sentence is a sentence with its values in their places.
func (s *shower) sentence(line *capability.Line, v any) string {
	return clean(s.filled(line.Text, v, line.Values, false))
}

// filled is a text with its values in their places: {<path>} and
// {<path>|<format>} of v, and {input.<name>}. With shownBreaks, a line break
// in a value is written out. Whoever prints it cleans it.
func (s *shower) filled(template string, v any, values map[string]map[string]string, shownBreaks bool) string {
	return capability.InSentence.ReplaceAllStringFunc(template, func(m string) string {
		parts := capability.InSentence.FindStringSubmatch(m)
		path, format := strings.TrimSpace(parts[1]), strings.TrimSpace(parts[2])
		if name, ok := strings.CutPrefix(path, "input."); ok {
			// An input's value as it was given — and a secret's never:
			// portal-api leaves out a descriptor whose sentence names one,
			// and zae, given one all the same, writes "set" in its place.
			var one *input
			if s.in != nil {
				one = s.in.get(name)
			}
			if one == nil || !one.given {
				return "—"
			}
			if shownBreaks {
				return lineBreaks.Replace(one.shown)
			}
			return one.shown
		}
		value := at(v, path)
		if shownBreaks {
			value = showingBreaks(value)
		}
		return cell(value, format, values[path])
	})
}

// holds reports whether a when holds for an answer and the inputs given. One
// that is not there always does.
func holds(w *capability.When, v any, in *inputs) bool {
	if w == nil {
		return true
	}
	if w.With != "" && !in.on(w.With) {
		return false
	}
	got := at(v, w.Path)
	among := func(values capability.OneOrMany) bool {
		for _, raw := range values {
			if rawWord(raw) == word(got) {
				return true
			}
		}
		return false
	}
	switch {
	case w.Set != nil:
		return holdsValue(got) == *w.Set
	case len(w.Is) > 0:
		return among(w.Is)
	case len(w.Not) > 0:
		return !among(w.Not)
	}
	return true
}

// cell is a value as it is printed: in the words its values name for it, or
// in its format, or as it comes — a list of strings joined by ", ", null as
// "—". What it returns holds no control character.
func cell(v any, format string, values map[string]string) string {
	if words, ok := values[word(v)]; ok {
		return clean(words)
	}
	switch format {
	case "bytes":
		if n, ok := number(v); ok {
			return bytesText(n)
		}
	case "age":
		if t, ok := moment(v); ok {
			return AgeText(now().Sub(t))
		}
	case "date":
		if t, ok := moment(v); ok {
			return t.In(local()).Format(DateLayout)
		}
	case "count":
		if list, ok := v.([]any); ok {
			return countText(float64(len(list)))
		}
		if n, ok := number(v); ok {
			return countText(n)
		}
	}
	switch x := v.(type) {
	case nil:
		return "—"
	case []any:
		parts := make([]string, len(x))
		for i, e := range x {
			parts[i] = clean(word(e))
		}
		return strings.Join(parts, ", ")
	}
	return clean(word(v))
}

func number(v any) (float64, bool) {
	n, ok := v.(json.Number)
	if !ok {
		return 0, false
	}
	f, err := n.Float64()
	return f, err == nil
}

// moment reads a time as an answer writes one.
func moment(v any) (time.Time, bool) {
	s, ok := v.(string)
	if !ok {
		return time.Time{}, false
	}
	t, err := time.Parse(time.RFC3339, strings.TrimSpace(s))
	return t, err == nil
}

// bytesText is a size in decimal units: in MB below 1 GB, then in GB with
// one decimal and no trailing zero, and in TB from 1,000 GB.
func bytesText(n float64) string {
	oneDecimal := func(f float64) string { return strconv.FormatFloat(math.Round(f*10)/10, 'f', -1, 64) }
	switch {
	case math.Round(n/1e6) < 1000:
		return strconv.FormatFloat(math.Round(n/1e6), 'f', 0, 64) + " MB"
	case math.Round(n/1e8)/10 < 1000:
		return oneDecimal(n/1e9) + " GB"
	}
	return oneDecimal(n/1e12) + " TB"
}

// DateLayout is a date as the specification writes one, "15 November 2026,
// 00:00", for a time in the time zone of the machine zae runs on.
const DateLayout = "2 January 2006, 15:04"

// AgeText is how long ago a time was, in its largest whole unit: 45 seconds,
// 12 minutes, 3 hours, 2 days. A count of one is written in the singular.
func AgeText(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	unit := func(n int64, one string) string {
		if n == 1 {
			return "1 " + one
		}
		return fmt.Sprintf("%d %ss", n, one)
	}
	switch {
	case d < time.Minute:
		return unit(int64(d/time.Second), "second")
	case d < time.Hour:
		return unit(int64(d/time.Minute), "minute")
	case d < 24*time.Hour:
		return unit(int64(d/time.Hour), "hour")
	}
	return unit(int64(d/(24*time.Hour)), "day")
}

// countText is a whole number with a comma between thousands: 1,204.
func countText(n float64) string {
	if n != math.Trunc(n) || math.Abs(n) >= 1e15 {
		return strconv.FormatFloat(n, 'f', -1, 64)
	}
	digits := strconv.FormatInt(int64(math.Abs(n)), 10)
	var b strings.Builder
	if n < 0 {
		b.WriteByte('-')
	}
	for i, d := range digits {
		if i > 0 && (len(digits)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(d)
	}
	return b.String()
}
