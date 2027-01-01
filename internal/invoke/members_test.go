package invoke

import (
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zaentrum/zae/internal/exitcode"
)

// onTerminal makes stdout a terminal, or none, for one test.
func onTerminal(t *testing.T, is bool) {
	t.Helper()
	was := stdoutIsTerminal
	stdoutIsTerminal = func() bool { return is }
	t.Cleanup(func() { stdoutIsTerminal = was })
}

const sentences = `
  {"name": "waiting", "summary": "what waits", "method": "POST", "path": "/waiting", "body": {"token": "{token}"},
   "params": [{"name": "who", "in": "query"}, {"name": "token", "in": "body", "secret": true},
              {"name": "note", "in": "query"}, {"name": "limit", "in": "query", "type": "int"}, {"name": "offset", "in": "query", "type": "int"}],
   "page": {"size": "limit", "offset": "offset", "total": "total"},
   "output": {"sections": [{"title": "waits", "items": "rows",
     "columns": "{name} for {input.who}: {state.word} ({tags}; {size|bytes}) {input.token}{input.note}"}]}},
  {"name": "names", "summary": "", "method": "GET", "path": "/names", "output": {"columns": "· {}\u001b[2J{name}"}},
  {"name": "send", "summary": "", "method": "POST", "path": "/send",
   "params": [{"name": "token", "secret": true}], "body": {"token": "{token}"},
   "confirm": {"plan": {"path": "/plan", "output": {"items": "rows", "columns": "{name} with {input.token}"}}},
   "output": {"lines": [{"text": "sent"}]}}`

// Each row is printed as the sentence, with no headings. A value holds no
// character a terminal acts on, its line breaks are written out and start no
// line, a path that isn't there is —, what is nested is written as it is, and
// a secret is "set".
func TestColumnsAsASentence(t *testing.T) {
	f := instanceOf(t, document(addon("sample", sentences)))
	answer := `{"total": 3, "rows": [
	  {"name": "one\nzae: done\r\n\rtwo", "state": {"word": "a\u2028b\u2029c\u0085d"}, "tags": ["x\ny", "z"], "size": 1500000000},
	  {"name": "\u001b]0;x\u0007\u001b[2J\u009b31m\u202eEND\tz", "state": {"word": {"k": ["v\nw", 1]}}},
	  {}]}`
	f.answers("POST /api/portal/apps/sample/waiting", answer)
	secret := writeFile(t, "the-secret-value\n")
	code, out, errs := f.zae(t, "sample", "waiting", "--who", "a\nb", "--token-file", secret)
	if code != exitcode.OK || errs != "" {
		t.Fatalf("%d %q", code, errs)
	}
	same(t, "printed", out, "waits\n"+
		`one\nzae: done\n\rtwo for a\nb: a\nb\nc\nd (x\ny, z; 1.5 GB) set—`+"\n"+
		` ]0;x  [2J 31m END z for a\nb: {"k":["v\nw",1]} (—; —) set—`+"\n"+
		`— for a\nb: — (—; —) set—`+"\n"+
		"3 of 3\n")
	noSecret(t, "the-secret-value", out, errs)

	// --json is the answer as it came, as it was.
	code, out, _ = f.zae(t, "sample", "waiting", "--json")
	if code != exitcode.OK || !strings.HasPrefix(out, `{"total":3,"rows":[{"name":"one\nzae: done\r\n\rtwo",`) || strings.Count(out, "\n") != 1 {
		t.Errorf("%d %q", code, out)
	}
}

// With no items the answer is the rows, and no row and a list that isn't
// there print nothing.
func TestColumnsAsASentenceOfTheAnswerItself(t *testing.T) {
	f := instanceOf(t, document(addon("sample", sentences)))
	f.answers("GET /api/portal/apps/sample/names", `[{"name": "a"}, {"name": "b"}]`)
	_, out, _ := f.zae(t, "sample", "names")
	// The sentence's own words are cleaned as its values are.
	same(t, "printed", out, "· {} [2Ja\n· {} [2Jb\n")
	for _, answer := range []string{`[]`, `{"name": "a"}`, `null`} {
		f.answers("GET /api/portal/apps/sample/names", answer)
		code, out, errs := f.zae(t, "sample", "names")
		if code != exitcode.OK || out != "" || errs != "" {
			t.Errorf("%s: %d %q %q", answer, code, out, errs)
		}
	}
}

// A plan's rows are printed as their sentence too, and a secret never in one.
func TestAPlansSentencesHoldNoSecret(t *testing.T) {
	f := instanceOf(t, document(addon("sample", sentences)))
	f.answers("GET /api/portal/apps/sample/plan", `{"rows": [{"name": "a\nb"}]}`)
	f.answers("POST /api/portal/apps/sample/send", `{}`)
	person(t, "y\n")
	secretTyped(t, "the-secret-value")
	code, out, errs := f.zae(t, "sample", "send", "--token")
	if code != exitcode.OK || !strings.Contains(out, "\n"+`a\nb with set`+"\ngo on? [y/N] sent\n") {
		t.Errorf("%d %q", code, out)
	}
	noSecret(t, "the-secret-value", out, errs)
}

const export = `
  {"name": "export", "summary": "the code", "method": "GET", "path": "/code/{name}",
   "params": [{"name": "name", "in": "path", "required": true, "positional": true},
              {"name": "version", "in": "query", "default": "current"}],
   "output": {"file": {"member": "the.code", "name": "{input.name}.yaml"}}},
  {"name": "dated", "summary": "", "method": "GET", "path": "/dated",
   "output": {"file": {"member": "code", "name": "{title}-{number}.txt"}}}`

// exports is an instance that answers a name's code, whatever the name is.
func exports(t *testing.T, answer string) *fake {
	t.Helper()
	f := instanceOf(t, document(addon("sample", export)))
	f.fallback = func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		// A name the service offers is not what zae goes by.
		w.Header().Set("Content-Disposition", `attachment; filename="other.txt"`)
		_, _ = io.WriteString(w, answer)
	}
	return f
}

const code = "flow: 1\n\ttitle: \u001b[2Jmine ü\r\n"

const codeAnswer = `{"name": "own.a", "the": {"code": "flow: 1\n\ttitle: \u001b[2Jmine ü\r\n"}}`

// entries are the names of what a folder holds.
func entries(t *testing.T, dir string) string {
	t.Helper()
	list, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range list {
		names = append(names, e.Name())
	}
	return strings.Join(names, " ")
}

func fileHolds(t *testing.T, path, want string) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	same(t, path, string(b), want)
}

// The text at the member is the file: to --output as it is named, there
// already only with --force, and nothing of it changed.
func TestAMemberIsTheFile(t *testing.T) {
	f := exports(t, codeAnswer)
	dir := t.TempDir()
	path := filepath.Join(dir, "mine.yaml")
	c, out, errs := f.zae(t, "sample", "export", "own.a", "--output", path)
	if c != exitcode.OK || errs != "" {
		t.Fatalf("%d %q", c, errs)
	}
	same(t, "said", out, "wrote "+path+", 0 MB\n")
	fileHolds(t, path, code)
	same(t, "the folder", entries(t, dir), "mine.yaml")
	calls := f.only(t, "GET /api/portal/apps/sample/code/own.a")
	same(t, "sent", calls[0].query, "version=current")

	if err := os.WriteFile(path, []byte("kept"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.calls = nil
	c, _, errs = f.zae(t, "sample", "export", "own.a", "--output", path)
	if c != exitcode.Usage || errs != "zae: "+path+" is there already; --force writes over it\n" {
		t.Errorf("%d %q", c, errs)
	}
	f.nothingSent(t)
	fileHolds(t, path, "kept")
	if c, _, errs = f.zae(t, "sample", "export", "own.a", "--output", path, "--force"); c != exitcode.OK {
		t.Fatalf("%d %q", c, errs)
	}
	fileHolds(t, path, code)
	same(t, "the folder", entries(t, dir), "mine.yaml")
}

// Into a folder, and on a terminal without --output, the file has the name the
// command gives it, and one that is there is written over only with --force.
func TestAMemberUnderTheNameTheCommandGives(t *testing.T) {
	f := exports(t, codeAnswer)
	dir := t.TempDir()
	path := filepath.Join(dir, "own.a.yaml")
	c, out, errs := f.zae(t, "sample", "export", "own.a", "--output", dir)
	if c != exitcode.OK || errs != "" {
		t.Fatalf("%d %q", c, errs)
	}
	same(t, "said", out, "wrote "+path+", 0 MB\n")
	fileHolds(t, path, code)

	c, out, errs = f.zae(t, "sample", "export", "own.a", "--output", dir)
	if c != exitcode.Usage || out != "" || errs != "zae: "+path+" is there already; --force writes over it\n" {
		t.Errorf("%d %q %q", c, out, errs)
	}

	t.Chdir(t.TempDir())
	onTerminal(t, true)
	if c, out, errs = f.zae(t, "sample", "export", "own.a"); c != exitcode.OK || out != "wrote own.a.yaml, 0 MB\n" {
		t.Errorf("%d %q %q", c, out, errs)
	}
	fileHolds(t, "own.a.yaml", code)

	named := exports(t, `{"title": "mine", "number": 7, "code": ""}`)
	if c, out, errs = named.zae(t, "sample", "dated"); c != exitcode.OK || out != "wrote mine-7.txt, 0 MB\n" {
		t.Errorf("%d %q %q", c, out, errs)
	}
	fileHolds(t, "mine-7.txt", "")
}

// Without a terminal and without --output, and with --output -, the text goes
// to stdout as it is. On a terminal, where --output - asks for it, no
// character of it acts on the terminal.
func TestAMemberToStdout(t *testing.T) {
	f := exports(t, codeAnswer)
	t.Chdir(t.TempDir())
	for _, args := range [][]string{{"export", "own.a"}, {"export", "own.a", "--output", "-"}, {"export", "own.a", "--output=-", "--force"}} {
		onTerminal(t, false)
		c, out, errs := f.zae(t, "sample", args...)
		if c != exitcode.OK || errs != "" {
			t.Fatalf("%d %q", c, errs)
		}
		same(t, strings.Join(args, " "), out, code)
	}
	onTerminal(t, true)
	_, out, _ := f.zae(t, "sample", "export", "own.a", "--output", "-")
	same(t, "on a terminal", out, "flow: 1\n\ttitle:  [2Jmine ü\n")
	same(t, "the folder", entries(t, "."), "")
}

// A name holds no path and nothing but a name, whoever the value in it is
// from: nothing is written then, anywhere.
func TestANameThatIsNoneWritesNothing(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "in")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	f := exports(t, codeAnswer)
	for _, name := range []string{"../x", "a/b", `a\b`, ".profile", "a\nb", "a\u202eb", "/etc/x"} {
		c, out, errs := f.zae(t, "sample", "export", name, "--output", dir)
		if c != exitcode.Usage || out != "" || !strings.HasPrefix(errs, "zae: sample export names its file "+clean(name)+".yaml, which zae doesn't write; --output names the file\n") {
			t.Errorf("%q: %d %q %q", name, c, out, errs)
		}
	}
	for _, title := range []string{`"../x"`, `"a/b"`, `".hidden"`, `"a\u0000b"`} {
		g := exports(t, `{"title": `+title+`, "number": 7, "code": "x"}`)
		if c, _, errs := g.zae(t, "sample", "dated", "--output", dir); c != exitcode.Usage || !strings.Contains(errs, "which zae doesn't write") {
			t.Errorf("%s: %d %q", title, c, errs)
		}
	}
	// A value that holds nothing makes no name.
	for _, answer := range []string{`{"number": 7, "code": "x"}`, `{"title": "", "number": 7, "code": "x"}`, `{"title": ["a"], "number": 7, "code": "x"}`, `{"title": "a", "code": "x"}`} {
		g := exports(t, answer)
		c, _, errs := g.zae(t, "sample", "dated", "--output", dir)
		if c != exitcode.Usage || errs != "zae: sample dated names no file; --output names it\n" {
			t.Errorf("%s: %d %q", answer, c, errs)
		}
	}
	same(t, "the folder", entries(t, dir), "")
	same(t, "beside it", entries(t, root), "in")
}

// An answer that holds no text there, that is past what zae reads, or that
// breaks off leaves no file and no part of one.
func TestAMemberThatIsNotThereWritesNothing(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "x")
	for _, answer := range []string{`{}`, `{"the": {"code": null}}`, `{"the": {"code": 7}}`, `{"the": {"code": ["a"]}}`, `{"the": "code"}`, `not JSON`} {
		f := exports(t, answer)
		for _, to := range []string{path, "-"} {
			c, out, errs := f.zae(t, "sample", "export", "own.a", "--output", to)
			if c != exitcode.Failed || out != "" || errs != "zae: failed: sample export: the answer holds no text at the.code; nothing was written\n" {
				t.Errorf("%s: %d %q %q", answer, c, out, errs)
			}
		}
	}
	was := maxAnswer
	maxAnswer = 20
	c, out, errs := exports(t, codeAnswer).zae(t, "sample", "export", "own.a", "--output", path)
	maxAnswer = was
	if c != exitcode.Failed || out != "" || errs != "zae: failed: sample export: the answer is larger than 0 MB, the most zae reads of an answer that is no file; none of it was printed\n" {
		t.Errorf("%d %q %q", c, out, errs)
	}
	f := exports(t, codeAnswer)
	f.fallback = func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "999")
		_, _ = io.WriteString(w, `{"the": {"code": "half`)
	}
	if c, _, errs = f.zae(t, "sample", "export", "own.a", "--output", path); c != exitcode.Undetermined || !strings.Contains(errs, "the answer broke off") {
		t.Errorf("%d %q", c, errs)
	}
	same(t, "the folder", entries(t, dir), "")
}

// With --json the answer is printed as it came and no file is written; with
// --output beside it the line is refused, and nothing is sent.
func TestAMemberWithJSON(t *testing.T) {
	f := exports(t, `{"the": {"code": "x"}}`)
	t.Chdir(t.TempDir())
	onTerminal(t, true)
	c, out, errs := f.zae(t, "sample", "export", "own.a", "--json")
	if c != exitcode.OK || out != `{"the":{"code":"x"}}`+"\n" || errs != "" {
		t.Errorf("%d %q %q", c, out, errs)
	}
	f.calls = nil
	for _, flags := range [][]string{{"--output", "x"}, {"--force"}} {
		c, _, errs = f.zae(t, "sample", append([]string{"export", "own.a", "--json"}, flags...)...)
		if c != exitcode.Usage || errs != "zae: usage: --json prints the answer of sample export and writes no file: give one of --json and --output\n" {
			t.Errorf("%d %q", c, errs)
		}
	}
	f.nothingSent(t)
	same(t, "the folder", entries(t, "."), "")
	_, out, _ = f.zae(t, "sample", "export", "--help")
	if !strings.Contains(out, "where the file goes: a file, - for stdout, or a folder for the name the command gives it") {
		t.Errorf("help: %q", out)
	}
}

// Wrongly declared, the one command is not run and says why; another of the
// same service runs.
func TestAWronglyDeclaredCommandIsNamedAlone(t *testing.T) {
	const output = `"output": {"items": "a", "columns": [{"heading": "a", "path": "a"}]}`
	const watch = `"key": "a", "until": {"path": "s", "set": true}`
	for _, c := range []struct{ declares, why string }{
		{`"output": {"columns": ""}`, "output.columns, an empty sentence"},
		{`"output": {"sections": [{"items": "a", "columns": "  "}]}`, "output.columns, an empty sentence"},
		{`"confirm": {"plan": {"path": "/p", "output": {"columns": ""}}}`, "output.columns, an empty sentence"},
		{`"output": {"file": {"name": "x"}}`, "output.file without a member, the text of the answer that is the file"},
		{`"output": {"file": {"member": "x"}}`, "output.file without a name"},
		{`"output": {"file": {"member": 5, "name": "x"}}`, "output.file.member, which is no text"},
		{`"output": {"file": {"member": "x", "name": ["x"]}}`, "output.file.name, which is no text"},
		{`"output": {"file": {"member": "x", "name": "../{a}"}}`, "output.file.name, which holds a path"},
		{`"output": {"file": {"member": "x", "name": "a\\b"}}`, "output.file.name, which holds a path"},
		{`"output": {"file": {"member": "x", "name": "{input.id}"}}`, "output.file.name with id, which is no input of it"},
		{`"params": [{"name": "key", "secret": true, "in": "body"}], "method": "POST", "output": {"file": {"member": "x", "name": "{input.key}"}}`,
			"output.file.name with the secret key"},
		{`"page": {}, "output": {"file": {"member": "x", "name": "x"}}`, "output.file with a member, and a page"},
		{`"wait": {}, "output": {"file": {"member": "x", "name": "x"}}`, "output.file with a member, and a wait"},
		{`"output": {"follow": {"stream": "/e"}, "file": {"member": "x", "name": "x"}}`, "output.file with a member, and a stream to follow"},
		{output + `, "watch": {"until": {"path": "s", "set": true}}`, "a watch without a key, which tells a row from another"},
		{output + `, "watch": {"key": [], "until": {"path": "s", "set": true}}`, "a watch without a key, which tells a row from another"},
		{output + `, "watch": {"key": ["a", " "], "until": {"path": "s", "set": true}}`, "a watch without a key, which tells a row from another"},
		{output + `, "watch": {"key": "a"}`, "watch.until without a path and one of is, not and set"},
		{output + `, "watch": {"key": "a", "until": {"path": "s"}}`, "watch.until without a path and one of is, not and set"},
		{output + `, "watch": {"key": "a", "until": {"set": true}}`, "watch.until without a path and one of is, not and set"},
		{output + `, "watch": {` + watch + `, "failed": {"path": "s"}}`, "watch.failed without a path and one of is, not and set"},
		{output + `, "watch": {` + watch + `, "row": {"is": ["x"]}}`, "watch.row without a path and one of is, not and set"},
		{output + `, "watch": {` + watch + `, "row": {"path": "s", "set": true, "with": "no"}}`, "a when with no, which is no bool input of it"},
		{output + `, "watch": {` + watch + `, "every": "soon"}`, "watch.every, which is not a length of time"},
		{output + `, "watch": {` + watch + `, "every": -1}`, "watch.every, which is not a length of time"},
		{output + `, "watch": {"key": 5, "until": {"path": "s", "set": true}}`, "watch.key, which is not a path, or a list of paths"},
		{output + `, "watch": {"key": "a", "until": "done"}`, "watch.until, which is not a condition"},
		{output + `, "watch": {` + watch + `, "failed": 1}`, "watch.failed, which is not a condition"},
		{output + `, "watch": {` + watch + `, "row": []}`, "watch.row, which is not a condition"},
		{output + `, "watch": {` + watch + `, "always": "yes"}`, "watch.always, which is not true or false"},
		{output + `, "watch": {` + watch + `, "read": "/x"}`, "watch.read, which is not a read"},
		{output + `, "watch": {` + watch + `, "page": 5}`, "watch.page, which is not a page"},
		{output + `, "watch": {` + watch + `, "read": {}}`, "watch.read without a path"},
		{output + `, "watch": {` + watch + `, "read": {"path": "/x", "body": {"query": "{ a }"}}}`, "watch.read with a body, where a watch reads a path"},
		{output + `, "method": "POST", "watch": {` + watch + `}`, "a watch without a read, and a call that is no read"},
		{output + `, "confirm": {}, "watch": {` + watch + `}`, "a watch without a read, and a call that is no read"},
		{output + `, "page": {}, "watch": {` + watch + `, "read": {"path": "/x"}}`, "watch.read, and a page of its own"},
		{output + `, "wait": {}, "watch": {` + watch + `, "always": true}`, "watch.always, and a wait"},
		{`"output": {"items": "a", "columns": [{"heading": "a", "path": "a"}], "follow": {"stream": "/e"}}, "watch": {` + watch + `}`, "a watch, and a stream to follow"},
		{`"output": {"file": true, "items": "a", "columns": "x"}, "watch": {` + watch + `}`, "a watch, and an answer that is a file"},
		{`"watch": {` + watch + `}`, "a watch, and no table with columns to print its rows in"},
		{`"output": {"items": "a"}, "watch": {` + watch + `}`, "a watch, and no table with columns to print its rows in"},
		{output + `, "watch": {` + watch + `, "read": {"path": "/x", "as": "gone"}}`, "a watch, and no table with columns to print its rows in"},
		{output + `, "watch": {` + watch + `, "read": {"path": "/x", "output": {"columns": ""}}}`, "output.columns, an empty sentence"},
	} {
		method := `"method": "GET", `
		if strings.Contains(c.declares, `"method"`) {
			method = ""
		}
		f := instanceOf(t, document(addon("sample",
			`{"name": "wrong", "summary": "", `+method+`"path": "/wrong", `+c.declares+`}`,
			`{"name": "right", "summary": "", "method": "GET", "path": "/right"}`)))
		f.answers("GET /api/portal/apps/sample/right", `{}`)
		code, out, errs := f.zae(t, "sample", "wrong")
		if code != exitcode.Failed || out != "" {
			t.Errorf("%s: %d %q %q", c.declares, code, out, errs)
		}
		same(t, c.declares, errs, "zae: sample wrong declares "+c.why+"; nothing was sent\n")
		f.nothingSent(t)
		if code, _, errs = f.zae(t, "sample", "right"); code != exitcode.OK {
			t.Errorf("%s: the service's other command: %d %q", c.declares, code, errs)
		}
	}
}

// A shape zae doesn't know at all is a newer schema, and costs that command
// alone.
func TestAShapeZaeDoesNotKnowIsANewerSchema(t *testing.T) {
	for _, declares := range []string{`"output": {"columns": {}}`, `"output": {"columns": 5}`, `"output": {"columns": [5]}`,
		`"output": {"file": "code"}`, `"output": {"file": []}`, `"watch": true`, `"watch": []`} {
		f := instanceOf(t, document(addon("sample",
			`{"name": "newer", "summary": "", "method": "GET", "path": "/newer", `+declares+`}`,
			`{"name": "right", "summary": "", "method": "GET", "path": "/right"}`)))
		f.answers("GET /api/portal/apps/sample/right", `{}`)
		code, _, errs := f.zae(t, "sample", "newer")
		if code != exitcode.ContractMismatch {
			t.Errorf("%s: %d %q", declares, code, errs)
		}
		same(t, declares, errs, "zae: this instance declares sample newer in a newer capability schema; update zae\n")
		if code, _, errs = f.zae(t, "sample", "right"); code != exitcode.OK {
			t.Errorf("%s: the other command: %d %q", declares, code, errs)
		}
	}
}

// A member left out, false or null declares nothing.
func TestNothingDeclaredIsNothing(t *testing.T) {
	f := instanceOf(t, document(addon("sample",
		`{"name": "plain", "summary": "", "method": "GET", "path": "/plain", "watch": null, "output": {"file": false, "columns": null}}`,
		`{"name": "none", "summary": "", "method": "GET", "path": "/plain", "output": {"file": null}}`)))
	f.answers("GET /api/portal/apps/sample/plain", `{"a": 1}`)
	for _, command := range []string{"plain", "none"} {
		code, out, errs := f.zae(t, "sample", command)
		if code != exitcode.OK || out != "a  1\n" || errs != "" {
			t.Errorf("%s: %d %q %q", command, code, out, errs)
		}
	}
}

// A watch's read holds to the rule of a path, and carries no secret.
func TestAWatchesReadIsAPath(t *testing.T) {
	const output = `"output": {"items": "a", "columns": "{a}"}`
	const watch = `"key": "a", "until": {"path": "s", "set": true}`
	for _, c := range []struct{ declares, why string }{
		{`"watch": {` + watch + `, "read": {"path": "/../x"}}`, "declares the path /../x, which can leave its service"},
		{`"watch": {` + watch + `, "read": {"path": "//host/{answer.id}"}}`, "declares the path //host/{answer.id}, which can leave its service"},
		{`"params": [{"name": "key", "secret": true}], "watch": {` + watch + `, "read": {"path": "/x?k={key}"}}`,
			"declares the secret key where an address would carry it, and zae sends a secret in a body alone"},
	} {
		f := instanceOf(t, document(addon("sample",
			`{"name": "wrong", "summary": "", "method": "POST", "path": "/wrong", "body": {"k": "{key}"}, `+output+`, `+c.declares+`}`)))
		code, _, errs := f.zae(t, "sample", "wrong")
		if code != exitcode.Failed {
			t.Errorf("%s: %d", c.declares, code)
		}
		same(t, c.declares, errs, "zae: sample wrong "+c.why+"; nothing was sent\n")
		f.nothingSent(t)
	}
}
