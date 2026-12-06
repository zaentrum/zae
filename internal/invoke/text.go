package invoke

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"unicode/utf8"
)

// Text, and nothing else.
//
// What zae prints of a descriptor — a summary, a heading, a label, a
// sentence — and of an answer holds no control character: a terminal acts on
// those. An escape sequence sets its colours, its title or its clipboard, a
// carriage return or a cursor movement rewrites the plan and the question
// above it, and a bidirectional formatting character shows a text in another
// order than it is. So each one is written as a space, and no service says
// more on the admin's terminal than its words.

// unsafeRune reports a character a terminal acts on: C0, DEL and C1 control
// characters, and the bidirectional formatting characters.
func unsafeRune(r rune) bool {
	switch {
	case r < 0x20, r >= 0x7f && r <= 0x9f:
		return true
	case r == 0x061c, r == 0x200e, r == 0x200f:
		return true
	case r >= 0x202a && r <= 0x202e, r >= 0x2066 && r <= 0x2069:
		return true
	}
	return false
}

// clean is s as zae prints it: each control character and each bidirectional
// formatting character a space, each byte that is no text U+FFFD.
func clean(s string) string {
	safe := true
	for i := 0; i < len(s) && safe; {
		r, size := utf8.DecodeRuneInString(s[i:])
		safe = !(unsafeRune(r) || (r == utf8.RuneError && size == 1))
		i += size
	}
	if safe {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		switch {
		case r == utf8.RuneError && size == 1:
			b.WriteRune(utf8.RuneError)
		case unsafeRune(r):
			b.WriteByte(' ')
		default:
			b.WriteString(s[i : i+size])
		}
		i += size
	}
	return b.String()
}

// cleanLines is a text of several lines as zae prints it: its line breaks
// stay line breaks, and everything else is held to clean. For an answer that
// is no JSON, which has no values to print one by one.
func cleanLines(s string) string {
	lines := strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
	for i, line := range lines {
		lines[i] = clean(line)
	}
	return strings.Join(lines, "\n")
}

// cleaned are the arguments of a line with every text among them cleaned, so
// that a line zae writes never carries what a descriptor or an answer hid in
// a name.
func cleaned(a []any) []any {
	out := make([]any, len(a))
	for i, v := range a {
		switch x := v.(type) {
		case string:
			out[i] = clean(x)
		case error:
			out[i] = clean(x.Error())
		case fmt.Stringer:
			out[i] = clean(x.String())
		default:
			out[i] = v
		}
	}
	return out
}

// errf writes one of zae's own lines to stderr.
func errf(format string, a ...any) { fmt.Fprintf(stderr, "zae: "+format+"\n", cleaned(a)...) }

// outf writes a line of a command's result to stdout.
func outf(format string, a ...any) { fmt.Fprintf(stdout, format+"\n", cleaned(a)...) }

// safeJSON is a JSON document written out again, the same values in the same
// order: without the space between them, and with every character a terminal
// acts on as an escape, \u001b. ok is false where raw is no JSON.
//
// A raw control character below U+0020 is no JSON inside a string, so one
// that reaches here is between values, where it is dropped as space. What is
// left to escape are the ones JSON lets a string hold as they are: DEL, the
// C1 controls and the bidirectional formatting characters.
func safeJSON(raw []byte) ([]byte, bool) {
	var buf bytes.Buffer
	if err := json.Compact(&buf, raw); err != nil || buf.Len() == 0 {
		return nil, false
	}
	src := buf.Bytes()
	out := make([]byte, 0, len(src))
	for i := 0; i < len(src); {
		r, size := utf8.DecodeRune(src[i:])
		switch {
		case r == utf8.RuneError && size == 1:
			out = append(out, `�`...)
		case unsafeRune(r):
			out = append(out, fmt.Sprintf(`\u%04x`, r)...)
		default:
			out = append(out, src[i:i+size]...)
		}
		i += size
	}
	return out, true
}

// printAsItCame prints a service's answer as it came: JSON written out again
// with zae's own encoder, and anything else as its text.
func printAsItCame(w io.Writer, raw []byte) {
	if doc, ok := safeJSON(raw); ok {
		fmt.Fprintf(w, "%s\n", doc)
		return
	}
	text := strings.TrimRight(cleanLines(string(raw)), "\n")
	if text != "" {
		fmt.Fprintln(w, text)
	}
}

// flatten is a text on one line: its control characters spaces, each run of
// space one.
func flatten(s string) string { return strings.Join(strings.Fields(clean(s)), " ") }

// cut is a line as long as one of zae's lines may be.
func cut(s string) string {
	if r := []rune(s); len(r) > 200 {
		return string(r[:200]) + "…"
	}
	return s
}

// excerpt is what a service said, for one line of zae's.
func excerpt(b []byte) string {
	if s := cut(flatten(string(b))); s != "" {
		return s
	}
	return "(empty body)"
}
