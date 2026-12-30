package invoke

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/zaentrum/zae/internal/capability"
)

// A command's inputs, as a line gave them.
//
// An input that is not given is left out of the call: its key leaves the
// body, its variable the operation and its parameter the query, so a command
// that changes what it is given changes nothing else. A default counts as
// given. Two kinds of input are filled by nothing but the command line, and
// never by the descriptor: a file, which is read only from the path typed for
// it, and a secret, which is typed without echo or read from a file or stdin
// and never printed.

// input is one input with its value.
type input struct {
	p     *capability.Param
	given bool
	// body is the value as JSON of its type, as a body holds it.
	body json.RawMessage
	// texts is the value as text, as a path's placeholder and the query hold
	// it: one text, or one for each value of a list.
	texts []string
	// shown is the value as it was given, for the plan and for a sentence
	// that names the input. A secret's is "set".
	shown string
	// hidden is a value zae shows as it shows a secret's, though the
	// descriptor declares none: a credential setting's (credential.go).
	hidden bool
	// file is the file a file input sends.
	file *fileInput
}

// fileInput is a file to send: the path typed for it, or stdin.
type fileInput struct {
	path string // as typed; stdinName for stdin
	size int64
	data []byte   // what was read already: stdin, or what is no regular file
	f    *os.File // a regular file, open, not read yet
}

const stdinName = "stdin"

// reader is the file's bytes, once.
func (f *fileInput) reader() io.Reader {
	if f.f != nil {
		return io.LimitReader(f.f, f.size)
	}
	return bytes.NewReader(f.data)
}

// text is the file's text, read as UTF-8.
func (f *fileInput) text() (string, error) {
	if f.f != nil {
		b, err := io.ReadAll(io.LimitReader(f.f, f.size))
		if err != nil {
			return "", err
		}
		f.data, f.f = b, nil
	}
	if !utf8.Valid(f.data) {
		return "", errors.New("is no text in UTF-8")
	}
	return string(f.data), nil
}

func (f *fileInput) close() {
	if f.f != nil {
		_ = f.f.Close()
	}
}

// inputs are a command's inputs by name.
type inputs struct {
	byName map[string]*input
	order  []*input
	// stdinTaken names what reads stdin: one thing at most can.
	stdinTaken string
}

func (in *inputs) get(name string) *input { return in.byName[name] }

// on reports whether a bool input is given, and as true.
func (in *inputs) on(name string) bool {
	if in == nil {
		return false
	}
	one := in.get(name)
	return one != nil && one.given && string(one.body) == "true"
}

func (in *inputs) close() {
	for _, i := range in.order {
		if i.file != nil {
			i.file.close()
		}
	}
}

// files are the inputs that send a file.
func (in *inputs) files() []*input {
	var out []*input
	for _, i := range in.order {
		if i.file != nil {
			out = append(out, i)
		}
	}
	return out
}

// readInputs gives each input of the command its value from the line. It
// reads the files and the secrets the line names and nothing else, and asks
// for a secret on the terminal where the line says so.
func readInputs(s *session, cmd *capability.Command, cl *commandLine) (*inputs, error) {
	in := &inputs{byName: map[string]*input{}}
	fail := func(err error) (*inputs, error) {
		in.close()
		return nil, err
	}

	// The arguments, in the order their inputs are declared. A list takes
	// every argument left.
	args := cl.args
	positional := map[string][]string{}
	places := 0
	for i := range cmd.Params {
		p := &cmd.Params[i]
		if !p.Positional || p.Secret || cmd.Paged(p.Name) {
			continue
		}
		places++
		switch {
		case len(args) == 0:
		case p.Type == "list":
			positional[p.Name], args = args, nil
		default:
			positional[p.Name], args = args[:1], args[1:]
		}
	}
	if len(args) > 0 {
		// What was given is not repeated: an argument after a secret's flag
		// may be the secret.
		return fail(usagef("%s takes %s, and %d more were given", cmd.Name, countOf(places, "argument", "arguments"), len(args)))
	}

	for i := range cmd.Params {
		p := &cmd.Params[i]
		if cmd.Paged(p.Name) {
			continue
		}
		one := &input{p: p}
		in.byName[p.Name] = one
		in.order = append(in.order, one)
		flag := capability.FlagName(p.Name)
		var err error
		switch {
		case p.Secret:
			err = in.readSecret(s, one, cl, flag)
		case p.Positional:
			err = in.take(one, positional[p.Name], "<"+flag+">")
		default:
			var typed []string
			if g := cl.flags[flag]; g != nil {
				typed = g.values
			}
			err = in.take(one, typed, "--"+flag)
		}
		if err != nil {
			return fail(err)
		}
		if p.Required && !one.given {
			name := "--" + flag
			if p.Positional && !p.Secret {
				name = "<" + flag + ">"
			}
			return fail(usagef("%s needs %s", cmd.Name, name))
		}
	}
	return in, nil
}

func countOf(n int, one, many string) string {
	switch n {
	case 0:
		return "no " + many
	case 1:
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}

// take gives an input the value typed for it, or where nothing was typed its
// default. name is the input as the line names it, for a usage line.
func (in *inputs) take(one *input, typed []string, name string) error {
	p := one.p
	if p.Type == "file" {
		// A file is read from the path typed for it, and from nowhere else:
		// no default, no word that stands for another path.
		if len(typed) == 0 {
			return nil
		}
		return in.openInput(one, typed[len(typed)-1], name)
	}
	if len(typed) == 0 {
		if len(p.Default) == 0 || string(p.Default) == "null" {
			return nil
		}
		v, err := parseJSON(p.Default)
		if err != nil {
			return nil
		}
		one.given, one.body = true, p.Default
		if list, ok := v.([]any); ok {
			for _, e := range list {
				one.texts = append(one.texts, word(e))
			}
		} else {
			one.texts = []string{word(v)}
		}
		one.shown = strings.Join(one.texts, ", ")
		return nil
	}

	one.given = true
	one.shown = strings.Join(typed, ", ")
	if p.Type != "list" {
		typed = typed[len(typed)-1:]
		one.shown = typed[0]
	}
	// The value that empties the input: null, and for a list [].
	if p.Clear != nil && len(typed) == 1 && typed[0] == *p.Clear {
		one.body, one.texts = json.RawMessage("null"), []string{""}
		if p.Type == "list" {
			one.body, one.texts = json.RawMessage("[]"), nil
		}
		return nil
	}
	// A list's flag given once and empty is the empty list.
	if p.Type == "list" && len(typed) == 1 && typed[0] == "" {
		one.body = json.RawMessage("[]")
		return nil
	}

	var sent []json.RawMessage
	for _, v := range typed {
		raw, text, err := sentFor(p, v, name)
		if err != nil {
			return err
		}
		sent = append(sent, raw)
		one.texts = append(one.texts, text)
	}
	if p.Type == "list" {
		one.body = encode(rawList(sent))
		return nil
	}
	one.body = sent[0]
	return nil
}

func rawList(sent []json.RawMessage) []any {
	out := make([]any, len(sent))
	for i, raw := range sent {
		out[i] = raw
	}
	return out
}

// sentFor is the value sent for one value typed: as JSON of the input's
// type, and as text. Where the input takes only some values, the word typed
// is one of them, and what is sent is what the descriptor maps it to.
func sentFor(p *capability.Param, typed, name string) (json.RawMessage, string, error) {
	if p.Values != nil {
		known := false
		for _, w := range p.Values.Words {
			known = known || w == typed
		}
		if !known {
			return nil, "", usagef("%s takes one of: %s", name, strings.Join(p.Values.Words, ", "))
		}
		if raw, ok := p.Values.Sent[typed]; ok {
			v, err := parseJSON(raw)
			if err != nil {
				return raw, string(raw), nil
			}
			return raw, word(v), nil
		}
	}
	switch p.Type {
	case "int":
		n, err := strconv.ParseInt(strings.TrimSpace(typed), 10, 64)
		if err != nil {
			return nil, "", usagef("%s takes a whole number", name)
		}
		text := strconv.FormatInt(n, 10)
		return json.RawMessage(text), text, nil
	case "bool":
		b, err := strconv.ParseBool(typed)
		if err != nil {
			return nil, "", usagef("%s takes true or false", name)
		}
		text := strconv.FormatBool(b)
		return json.RawMessage(text), text, nil
	}
	return encode(typed), typed, nil
}

// openInput opens the file typed for a file input and learns its size, so
// that what leaves the machine is named before it does.
func (in *inputs) openInput(one *input, path, name string) error {
	if path == "-" {
		if err := in.takeStdin(name); err != nil {
			return err
		}
		data, err := io.ReadAll(stdin)
		if err != nil {
			return usagef("%s -: stdin could not be read: %v", name, err)
		}
		one.given, one.shown = true, stdinName
		one.file = &fileInput{path: stdinName, size: int64(len(data)), data: data}
		return nil
	}
	f, err := openFile(path)
	if err != nil {
		return usagef("%s: %v", name, err)
	}
	st, err := f.Stat()
	switch {
	case err != nil:
		_ = f.Close()
		return usagef("%s: %v", name, err)
	case st.IsDir():
		_ = f.Close()
		return usagef("%s: %s is a folder, not a file", name, path)
	}
	one.given, one.shown = true, path
	if st.Mode().IsRegular() {
		one.file = &fileInput{path: path, size: st.Size(), f: f}
		return nil
	}
	// What is no regular file has no size to name until it is read.
	data, err := io.ReadAll(f)
	_ = f.Close()
	if err != nil {
		return usagef("%s: %s could not be read: %v", name, path, err)
	}
	one.file = &fileInput{path: path, size: int64(len(data)), data: data}
	return nil
}

// takeStdin notes that an input reads stdin. Stdin carries one thing.
func (in *inputs) takeStdin(name string) error {
	if in.stdinTaken != "" {
		return usagef("%s and %s both read stdin, which carries one of them", in.stdinTaken, name)
	}
	in.stdinTaken = name
	return nil
}

// readSecret gives a secret input its value: asked for on the terminal
// without echo, or read from a file, --<name>-file FILE, or from stdin,
// --<name>-stdin. It is never taken from the command line, and no line zae
// writes holds it.
//
// A required secret given neither way is asked for. An optional one is asked
// for only when its flag is given, bare; otherwise it is left out, so that
// what the service keeps stays.
func (in *inputs) readSecret(s *session, one *input, cl *commandLine, flag string) error {
	ask := cl.flags[flag] != nil && cl.flags[flag].bare
	fromStdin := cl.flags[flag+"-stdin"] != nil
	var files []string
	if g := cl.flags[flag+"-file"]; g != nil {
		files = g.values
	}
	ways := len(files)
	if ask {
		ways++
	}
	if fromStdin {
		ways++
	}
	var value string
	switch {
	case ways > 1:
		return usagef("--%s, --%s-file and --%s-stdin are three ways to give one secret: give one of them", flag, flag, flag)
	case len(files) == 1:
		f, err := openFile(files[0])
		if err != nil {
			return usagef("--%s-file: %v", flag, err)
		}
		b, err := io.ReadAll(io.LimitReader(f, maxSecretBytes+1))
		_ = f.Close()
		switch {
		case err != nil:
			return usagef("--%s-file: %s could not be read", flag, files[0])
		case len(b) > maxSecretBytes:
			return usagef("--%s-file: %s is larger than 1 MiB", flag, files[0])
		}
		value = trimOneLineBreak(b)
	case fromStdin:
		if err := in.takeStdin("--" + flag + "-stdin"); err != nil {
			return err
		}
		b, err := io.ReadAll(io.LimitReader(stdin, maxSecretBytes+1))
		switch {
		case err != nil:
			return usagef("--%s-stdin: stdin could not be read", flag)
		case len(b) > maxSecretBytes:
			return usagef("--%s-stdin: stdin holds more than 1 MiB", flag)
		}
		value = trimOneLineBreak(b)
	case ask || one.p.Required:
		if !stdinIsTerminal() {
			return usagef("--%s is a secret, and stdin is no terminal to ask for it on: give --%s-file FILE or --%s-stdin", flag, flag, flag)
		}
		typed, err := readSecret(s, one.p.Name)
		if err != nil {
			if errors.Is(err, errInterrupted) {
				return err
			}
			return usagef("--%s could not be read from the terminal: give --%s-file FILE or --%s-stdin", flag, flag, flag)
		}
		value = typed
	default:
		return nil
	}
	one.given, one.shown = true, "set"
	one.body, one.texts = encode(value), []string{value}
	return nil
}

// secrets are the values of the secret inputs that were given: what no line
// of zae's may hold.
func (in *inputs) secrets() []string {
	var out []string
	for _, one := range in.order {
		if !one.given {
			continue
		}
		if one.p.Secret && len(one.texts) == 1 && one.texts[0] != "" {
			out = append(out, one.texts[0])
		}
		// A value zae hides of its own may be any word: one too short to be a
		// credential is left in a text, or every "1" of it would read "set".
		if one.hidden {
			for _, text := range one.texts {
				if len(text) >= minCredential {
					out = append(out, text)
				}
			}
		}
	}
	return out
}
