package capability

import (
	"bytes"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strings"
)

// Three members that say how an answer is shown, written and watched.
//
// output.columns as a text is a sentence that is printed for each row.
// output.file as an object names the text member of the answer that is the
// file. commands[].watch reads again until what the command watches has
// ended, and prints each row once.
//
// The first two change the shape of a member zae knows, so that a zae older
// than them says "update zae" and prints no wrong answer. Inside a shape zae
// knows, what is declared wrongly is kept and named: the one command is not
// run, and its line says why. A shape zae doesn't know is a newer schema, as
// everywhere else.

// Columns are a table's columns, or one sentence that is printed for each of
// its rows, with no headings.
type Columns []Column

// UnmarshalJSON reads a list of columns, or a sentence.
func (c *Columns) UnmarshalJSON(b []byte) error {
	switch t := bytes.TrimSpace(b); {
	case string(t) == "null":
		*c = nil
		return nil
	case len(t) > 0 && t[0] == '"':
		var text string
		if err := json.Unmarshal(t, &text); err != nil {
			return err
		}
		*c = Columns{{Each: &text}}
		return nil
	case len(t) > 0 && t[0] == '[':
		var list []Column
		if err := json.Unmarshal(t, &list); err != nil {
			return err
		}
		*c = list
		return nil
	}
	return errors.New("columns is a list of columns, or a sentence for each row")
}

// Sentence is the sentence each row is printed as, where the columns are one.
func (c Columns) Sentence() (string, bool) {
	if len(c) == 1 && c[0].Each != nil {
		return *c[0].Each, true
	}
	return "", false
}

// FileOut is output.file: true where the answer itself is the file, or the
// member of a JSON answer whose text is the file, and the file's name.
type FileOut struct {
	// Whole: the answer is the file.
	Whole bool
	// Member is the path to the text that is the file; Name the file's name,
	// with {<path>} of the answer and {input.<name>} in it.
	Member string
	Name   string

	object bool
	wrong  string
}

// Set reports whether the command answers with a file.
func (f FileOut) Set() bool { return f.Whole || f.object }

// OfMember reports whether the file is a text member of the answer.
func (f FileOut) OfMember() bool { return f.object }

// UnmarshalJSON reads true, false, or {member, name}.
func (f *FileOut) UnmarshalJSON(b []byte) error {
	var whole bool
	if json.Unmarshal(b, &whole) == nil {
		*f = FileOut{Whole: whole}
		return nil
	}
	var members map[string]json.RawMessage
	if err := json.Unmarshal(b, &members); err != nil {
		return errors.New("file is true, or the member of the answer that is the file")
	}
	*f = FileOut{object: true}
	for _, one := range []struct {
		name string
		into *string
	}{{"member", &f.Member}, {"name", &f.Name}} {
		if raw, ok := members[one.name]; ok && json.Unmarshal(raw, one.into) != nil && f.wrong == "" {
			f.wrong = "output.file." + one.name + ", which is no text"
		}
	}
	return nil
}

// Watch reads again until what a command watches has ended, and prints each
// row of the reading's list once.
type Watch struct {
	// Read is what is read again: a path at the service, in which
	// {answer.<path>} is a value of the command's own answer. nil: the
	// command's own call, which is a read then.
	Read *Read
	// Every is how long zae waits between two readings.
	Every Duration
	// Key is the path, or paths, whose values together tell a row from
	// another.
	Key OneOrPath
	// Row holds for the rows that are printed, each in the state of the first
	// reading it holds in. nil: every row, as it is first read.
	Row *When
	// Until ends the watching where it holds for a reading's answer; Failed,
	// read on that same reading, ends it as failed.
	Until  *When
	Failed *When
	// Always: the command watches without --follow.
	Always bool
	// Page says how a reading is paged. nil: as the command's own page says,
	// where the command's own call is read again.
	Page *Page

	wrong string
}

// UnmarshalJSON reads a watch member by member, and keeps the name of the
// first one that is not what it has to be.
func (w *Watch) UnmarshalJSON(b []byte) error {
	var members map[string]json.RawMessage
	if err := json.Unmarshal(b, &members); err != nil {
		return errors.New("watch is an object")
	}
	*w = Watch{}
	for _, one := range []struct {
		name, is string
		into     any
	}{
		{"read", "a read", &w.Read},
		{"every", "a length of time", &w.Every},
		{"key", "a path, or a list of paths", &w.Key},
		{"row", "a condition", &w.Row},
		{"until", "a condition", &w.Until},
		{"failed", "a condition", &w.Failed},
		{"always", "true or false", &w.Always},
		{"page", "a page", &w.Page},
	} {
		if raw, ok := members[one.name]; ok && json.Unmarshal(raw, one.into) != nil && w.wrong == "" {
			w.wrong = "watch." + one.name + ", which is not " + one.is
		}
	}
	return nil
}

// HasPart reports whether an output says anything about how to print.
func (o *Output) HasPart() bool {
	return o != nil && (o.Items != nil || len(o.Columns) > 0 || len(o.Fields) > 0 || len(o.Lines) > 0 || len(o.Sections) > 0)
}

// Table is the part of an output whose table is the list that is paged,
// followed and watched: the output itself, or among its sections the last
// that is a table. nil where there is no output.
func (o *Output) Table() *Output {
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

// Reading is how a reading of a command's watch is shown: as the watch's read
// says, with an output of its own or as another command's, else as the
// command itself.
func (s *Descriptor) Reading(c *Command) *Output {
	if w := c.Watch; w != nil && w.Read != nil {
		if w.Read.Output.HasPart() {
			return w.Read.Output
		}
		if w.Read.As != "" {
			if other := s.Command(w.Read.As); other != nil {
				return other.Output
			}
			return nil
		}
	}
	return c.Output
}

// AnswerValue is a place in the path of a watch's read where a value of the
// command's own answer goes: {answer.<path>}.
var AnswerValue = regexp.MustCompile(`\{answer\.([A-Za-z0-9_]+(?:\.[A-Za-z0-9_]+)*)\}`)

// InSentence is a place in a sentence's text, or in a file's name, where a
// value goes: {<path>}, {<path>|<format>} or {input.<name>}.
var InSentence = regexp.MustCompile(`\{([^{}|]+)(?:\|([^{}]*))?\}`)

// emptySentence reports a table, anywhere in an output, whose sentence for
// each row says nothing.
func (o *Output) emptySentence() bool {
	if o == nil {
		return false
	}
	if text, ok := o.Columns.Sentence(); ok && strings.TrimSpace(text) == "" {
		return true
	}
	return slices.ContainsFunc(o.Sections, func(sec Section) bool { return sec.Output.emptySentence() })
}

// misdeclared is what a command declares of its output or its watch that is
// wrong, after "declares": "" for nothing.
func (s *Descriptor) misdeclared(c *Command) string {
	shown := []*Output{c.Output}
	if p := c.plan(); p != nil {
		shown = append(shown, p.Output)
	}
	if w := c.Wait; w != nil {
		shown = append(shown, w.Output)
	}
	if w := c.Watch; w != nil && w.Read != nil {
		shown = append(shown, w.Read.Output)
	}
	if slices.ContainsFunc(shown, (*Output).emptySentence) {
		return "output.columns, an empty sentence"
	}
	if detail := c.wrongFile(); detail != "" {
		return detail
	}
	return s.wrongWatch(c)
}

// wrongFile is what is wrong with a file that is a member of the answer.
func (c *Command) wrongFile() string {
	if c.Output == nil {
		return ""
	}
	f := c.Output.File
	switch {
	case f.wrong != "":
		return f.wrong
	case !f.OfMember():
		return ""
	case strings.TrimSpace(f.Member) == "":
		return "output.file without a member, the text of the answer that is the file"
	case strings.TrimSpace(f.Name) == "":
		return "output.file without a name"
	case strings.ContainsAny(InSentence.ReplaceAllString(f.Name, ""), `/\`):
		return "output.file.name, which holds a path"
	case c.Page != nil:
		return "output.file with a member, and a page"
	case c.Wait != nil:
		return "output.file with a member, and a wait"
	case c.Output.Follow != nil:
		return "output.file with a member, and a stream to follow"
	}
	for _, m := range InSentence.FindAllStringSubmatch(f.Name, -1) {
		name, ofInput := strings.CutPrefix(strings.TrimSpace(m[1]), "input.")
		if !ofInput {
			continue
		}
		switch p := c.Param(name); {
		case p == nil:
			return "output.file.name with " + name + ", which is no input of it"
		case p.Secret:
			return "output.file.name with the secret " + name
		}
	}
	return ""
}

// wrongWatch is what is wrong with a command's watch.
func (s *Descriptor) wrongWatch(c *Command) string {
	w := c.Watch
	if w == nil {
		return ""
	}
	condition := func(w *When) bool { return strings.TrimSpace(w.Path) != "" && w.Conditioned() }
	switch {
	case w.wrong != "":
		return w.wrong
	case w.Read != nil && len(w.Read.Body) > 0 && string(w.Read.Body) != "null":
		return "watch.read with a body, where a watch reads a path"
	case w.Read != nil && w.Read.Path == "":
		return "watch.read without a path"
	case w.Read == nil && !c.Reads():
		return "a watch without a read, and a call that is no read"
	case w.Read != nil && c.Page != nil:
		return "watch.read, and a page of its own"
	case w.Every < 0:
		return "watch.every, which is not a length of time"
	case len(w.Key) == 0 || slices.ContainsFunc(w.Key, func(p string) bool { return strings.TrimSpace(p) == "" }):
		return "a watch without a key, which tells a row from another"
	case w.Until == nil || !condition(w.Until):
		return "watch.until without a path and one of is, not and set"
	case w.Failed != nil && !condition(w.Failed):
		return "watch.failed without a path and one of is, not and set"
	case w.Row != nil && !condition(w.Row):
		return "watch.row without a path and one of is, not and set"
	case c.Output != nil && c.Output.File.Set():
		return "a watch, and an answer that is a file"
	case c.Output != nil && c.Output.Follow != nil:
		return "a watch, and a stream to follow"
	case w.Always && c.Wait != nil:
		return "watch.always, and a wait"
	}
	if table := s.Reading(c).Table(); table == nil || len(table.Columns) == 0 {
		return "a watch, and no table with columns to print its rows in"
	}
	return ""
}
