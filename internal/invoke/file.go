package invoke

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/zaentrum/zae/internal/capability"
	"github.com/zaentrum/zae/internal/exitcode"
)

// An answer that is a file.
//
// It goes to --output FILE, written to a name ending .part — the file's own
// name, a few letters that no other file's name has, and .part — and renamed
// once the answer ended whole: nothing of it is cut, and an answer that
// breaks off leaves nothing. A file that is there already is written over only with
// --force. Where --output names a folder, and on a terminal where it is left
// out, the file goes into that folder, or the current one, under the name
// the answer gives itself — a name zae takes only as a name: one that holds
// a /, a \ or a control character, or that starts with a dot, is refused,
// and so is an answer that names none. Without --output it goes to stdout
// where that is no terminal, and with --output - it goes to stdout anyway.

// destination is where an answer that is a file goes.
type destination struct {
	// path is the file, where the line names it.
	path string
	// dir is the folder the file goes into under the name the answer gives.
	dir string
	// stdout: the file is written to stdout.
	stdout bool
}

// destination works out where the file goes, from the line alone, and
// refuses a file that is there already before anything is sent. --output - is
// stdout, a terminal too.
func (r *run) destination() (*destination, error) {
	own := &r.cl.own
	if own.output == "-" {
		return &destination{stdout: true}, nil
	}
	if !own.given["output"] || own.output == "" {
		if stdoutIsTerminal() {
			return &destination{dir: "."}, nil
		}
		return &destination{stdout: true}, nil
	}
	if st, err := os.Stat(own.output); err == nil && st.IsDir() {
		return &destination{dir: own.output}, nil
	}
	if err := r.free(own.output); err != nil {
		return nil, err
	}
	return &destination{path: own.output}, nil
}

// free refuses a file that is there already, unless --force writes over it.
func (r *run) free(path string) error {
	if r.cl.own.force {
		return nil
	}
	if _, err := os.Lstat(path); err == nil {
		return &ended{line: fmt.Sprintf("%s is there already; --force writes over it", clean(path)), code: exitcode.Usage}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return usagef("%s: %v", path, err)
	}
	return nil
}

// fileName is the name an answer gives its file, as zae takes one: a name
// and nothing else. ok is false for a name zae doesn't write.
func fileName(header http.Header) (name string, ok bool) {
	_, params, err := mime.ParseMediaType(header.Get("Content-Disposition"))
	if err != nil {
		return "", false
	}
	name = params["filename"]
	if name == "" {
		return "", false
	}
	return name, safeName(name)
}

// safeName reports whether zae writes a file under a name that it did not
// read from --output: a name and nothing else.
func safeName(name string) bool {
	switch {
	case name == "", strings.HasPrefix(name, "."), strings.ContainsAny(name, `/\`), hasControl(name):
		return false
	}
	// What this system reads as more than a name in the folder: a drive, a
	// device.
	return filepath.IsLocal(name) && filepath.Base(name) == name
}

func hasControl(s string) bool {
	for _, r := range s {
		if unsafeRune(r) {
			return true
		}
	}
	return false
}

// idle ends a read that goes too long without a byte: for an answer that is
// a file, the command's timeout is how long it may go without one, so that a
// file of any length is written whole.
type idle struct {
	r       io.Reader
	timer   *time.Timer
	timeout time.Duration
	mu      sync.Mutex
	fired   bool
}

func newIdle(timeout time.Duration, cancel context.CancelFunc) *idle {
	i := &idle{timeout: timeout}
	i.timer = time.AfterFunc(timeout, func() {
		i.mu.Lock()
		i.fired = true
		i.mu.Unlock()
		cancel()
	})
	return i
}

func (i *idle) Read(p []byte) (int, error) {
	n, err := i.r.Read(p)
	if n > 0 {
		i.timer.Reset(i.timeout)
	}
	return n, err
}

func (i *idle) stop() { i.timer.Stop() }

// download runs a command whose answer is a file.
func (r *run) download(dest *destination) int {
	cl, err := r.ownCall(nil)
	if err != nil {
		return r.failed(err, nil)
	}
	// Each time the call is made it has a watch of its own.
	open := func() (*http.Response, *idle, context.CancelFunc, error) {
		ctx, cancel := context.WithCancel(r.s.ctx)
		watch := newIdle(r.c.timeout, cancel)
		resp, err := r.c.open(ctx, cl, "*/*")
		if err != nil && watch.timedOut() {
			err = &errNoAnswer{fmt.Errorf("no answer within %s", r.c.timeout)}
		}
		return resp, watch, cancel, err
	}
	resp, watch, cancel, err := open()
	if cl.again(r.s.ctx, err) {
		watch.stop()
		cancel()
		first := err
		if resp, watch, cancel, err = open(); silent(err) {
			err = first
		}
	}
	defer cancel()
	defer watch.stop()
	if err != nil {
		return r.failed(err, cl)
	}
	defer resp.Body.Close()
	watch.r = resp.Body

	if dest.stdout {
		written, err := io.Copy(stdout, watch)
		if err != nil || short(resp, written) {
			return r.brokeOff(written)
		}
		return exitcode.OK
	}

	path := dest.path
	if path == "" {
		name, ok := fileName(resp.Header)
		var code int
		if path, code = r.named(dest, name, ok); code != exitcode.OK {
			return code
		}
	}
	return r.save(path, watch, func(written int64) bool { return short(resp, written) })
}

// named is the file in the destination's folder under the name the command
// gives it, "" where it gives none. ok is false for a name zae doesn't write.
func (r *run) named(dest *destination, name string, ok bool) (path string, code int) {
	switch {
	case name == "":
		errf("%s names no file; --output names it", r.name())
		return "", exitcode.Usage
	case !ok:
		errf("%s names its file %s, which zae doesn't write; --output names the file", r.name(), name)
		return "", exitcode.Usage
	}
	path = filepath.Join(dest.dir, name)
	if err := r.free(path); err != nil {
		return "", fail(err)
	}
	return path, exitcode.OK
}

// save writes what src holds to path: to a file of its own beside it, which
// is renamed once src ended whole, so nothing is left half written. cutShort
// reports an end that came too soon.
func (r *run) save(path string, src io.Reader, cutShort func(written int64) bool) int {
	f, err := partFile(path)
	if err != nil {
		errf("usage: %s cannot be written: %v", path, err)
		return exitcode.Usage
	}
	part := f.Name()
	progress := &progress{w: f, show: stderrIsTerminal()}
	written, err := io.Copy(progress, src)
	progress.done()
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil || cutShort(written) {
		_ = os.Remove(part)
		if r.s.interrupted() {
			return r.s.exitCode()
		}
		return r.brokeOff(written)
	}
	if err := os.Rename(part, path); err != nil {
		_ = os.Remove(part)
		errf("%s could not be given its name: %v", path, err)
		return exitcode.Failed
	}
	outf("wrote %s, %s", path, bytesText(float64(written)))
	return exitcode.OK
}

// A file that is a member of the answer.
//
// Where output.file names a member, the answer is JSON and the text at that
// member is the file, under the name the command declares. The answer is read
// whole, so to maxAnswer at most, and nothing is written of one that is
// larger. It goes where any file goes. On a terminal, where --output - asks
// for it, its control characters are spaces, its lines and tabs kept.
func (r *run) memberFile(dest *destination) int {
	out := r.cmd.Output.File
	cl, err := r.ownCall(nil)
	if err != nil {
		return r.failed(err, nil)
	}
	ans, err := r.c.send(r.s.ctx, cl)
	if err != nil {
		return r.failed(err, cl)
	}
	text, ok := at(ans.value, out.Member).(string)
	if !ok {
		errf("failed: %s: the answer holds no text at %s; nothing was written", r.name(), out.Member)
		return exitcode.Failed
	}
	if dest.stdout {
		if stdoutIsTerminal() {
			text = forTerminal(text)
		}
		if _, err := io.WriteString(stdout, text); err != nil {
			errf("failed: %s: the file could not be written to stdout: %v", r.name(), err)
			return exitcode.Failed
		}
		return exitcode.OK
	}
	path := dest.path
	if path == "" {
		name, named := r.memberName(out.Name, ans.value)
		var code int
		if path, code = r.named(dest, name, named && safeName(name)); code != exitcode.OK {
			return code
		}
	}
	return r.save(path, strings.NewReader(text), func(int64) bool { return false })
}

// memberName is the name the command declares for its file, its values in
// their places: {<path>} of the answer, {input.<name>} as it was given. It is
// "" where one of them holds nothing.
func (r *run) memberName(template string, v any) (name string, whole bool) {
	whole = true
	name = capability.InSentence.ReplaceAllStringFunc(template, func(m string) string {
		path := strings.TrimSpace(capability.InSentence.FindStringSubmatch(m)[1])
		value := ""
		if input, ok := strings.CutPrefix(path, "input."); ok {
			if one := r.in.get(input); one != nil && one.given {
				value = one.shown
			}
		} else {
			switch x := at(v, path).(type) {
			case string:
				value = x
			case json.Number:
				value = x.String()
			}
		}
		whole = whole && value != ""
		return value
	})
	if !whole {
		return "", false
	}
	return name, true
}

// forTerminal is a text of several lines as a terminal may be given it.
func forTerminal(text string) string {
	return strings.Map(func(c rune) rune {
		if c != '\n' && c != '\t' && unsafeRune(c) {
			return ' '
		}
		return c
	}, strings.ReplaceAll(text, "\r\n", "\n"))
}

// partFile creates the file an answer is written to until it ended whole:
// beside the file it becomes, under a name of its own that ends .part and
// that no file has. So a file that is there under such a name — a person's
// own, or what another run of zae writes right now — is never opened, cut or
// deleted: zae deletes only the file it made.
func partFile(path string) (*os.File, error) {
	dir, base := filepath.Dir(path), filepath.Base(path)
	for try := 0; try < 100; try++ {
		var random [6]byte
		if _, err := rand.Read(random[:]); err != nil {
			return nil, err
		}
		name := filepath.Join(dir, base+"."+hex.EncodeToString(random[:])+".part")
		f, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o666)
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		return f, err
	}
	return nil, errors.New("no name is free for the file while it is written")
}

// timedOut reports whether the read was ended for going too long without a
// byte.
func (i *idle) timedOut() bool {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.fired
}

// short reports an answer that ended before the length it named.
func short(resp *http.Response, written int64) bool {
	return resp.ContentLength >= 0 && written != resp.ContentLength
}

// brokeOff says how much of a file had come when its answer broke off.
// Nothing of it was kept.
func (r *run) brokeOff(written int64) int {
	errf("the download broke off after %s; nothing was kept. Run the command again.", bytesText(float64(written)))
	return exitcode.Failed
}

// progress writes a file and says, on a terminal, how much it has written.
type progress struct {
	w       io.Writer
	show    bool
	written int64
	last    time.Time
	said    bool
}

func (p *progress) Write(b []byte) (int, error) {
	n, err := p.w.Write(b)
	p.written += int64(n)
	if p.show && time.Since(p.last) >= 500*time.Millisecond {
		p.last, p.said = time.Now(), true
		fmt.Fprintf(stderr, "\rwritten %s ", bytesText(float64(p.written)))
	}
	return n, err
}

// done ends the line that said how much was written.
func (p *progress) done() {
	if p.said {
		fmt.Fprint(stderr, "\r                    \r")
	}
}
