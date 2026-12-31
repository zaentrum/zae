package invoke

import (
	"context"
	"crypto/rand"
	"encoding/hex"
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
// where that is no terminal.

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
// refuses a file that is there already before anything is sent.
func (r *run) destination() (*destination, error) {
	own := &r.cl.own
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
	switch {
	case name == "":
		return "", false
	case strings.HasPrefix(name, "."), strings.ContainsAny(name, `/\`), hasControl(name):
		return name, false
	case !filepath.IsLocal(name) || filepath.Base(name) != name:
		// What this system reads as more than a name in the folder: a
		// drive, a device.
		return name, false
	}
	return name, true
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
		switch {
		case name == "":
			errf("%s names no file; --output names it", r.name())
			return exitcode.Usage
		case !ok:
			errf("%s names its file %s, which zae doesn't write; --output names the file", r.name(), name)
			return exitcode.Usage
		}
		path = filepath.Join(dest.dir, name)
		if err := r.free(path); err != nil {
			return fail(err)
		}
	}

	f, err := partFile(path)
	if err != nil {
		errf("usage: %s cannot be written: %v", path, err)
		return exitcode.Usage
	}
	part := f.Name()
	progress := &progress{w: f, show: stderrIsTerminal()}
	written, err := io.Copy(progress, watch)
	progress.done()
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil || short(resp, written) {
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
