package invoke

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"

	"github.com/zaentrum/zae/internal/term"
)

// The streams and the terminal are variables, so that a test reads what a run
// printed, answers its question, and proves that no secret is among any of
// it.
var (
	stdout io.Writer = os.Stdout
	stderr io.Writer = os.Stderr
	stdin  io.Reader = os.Stdin

	// stdinIsTerminal: a person can answer a question, and type a secret.
	stdinIsTerminal = func() bool { return term.Is(os.Stdin) }
	// stdoutIsTerminal: an answer that is a file is not poured onto it.
	stdoutIsTerminal = func() bool { return term.Is(os.Stdout) }
	// stderrIsTerminal: how much of a file is written is said there.
	stderrIsTerminal = func() bool { return term.Is(os.Stderr) }
)

// errInterrupted: Ctrl-C or SIGTERM ended the command.
var errInterrupted = errors.New("interrupted")

// notifySignals subscribes c to the signals that end a command. Tests
// substitute it to deliver one on cue.
var notifySignals = func(c chan<- os.Signal) (stop func()) {
	signal.Notify(c, os.Interrupt, syscall.SIGTERM)
	return func() { signal.Stop(c) }
}

// session is one command's lifetime: a context that ends on Ctrl-C or
// SIGTERM, so a question, a wait or a stream stops where it is.
type session struct {
	ctx    context.Context
	cancel context.CancelFunc
	mu     sync.Mutex
	sig    os.Signal
}

func newSession() *session {
	ctx, cancel := context.WithCancel(context.Background())
	s := &session{ctx: ctx, cancel: cancel}
	ch := make(chan os.Signal, 1)
	stop := notifySignals(ch)
	go func() {
		defer stop()
		select {
		case sig := <-ch:
			s.mu.Lock()
			s.sig = sig
			s.mu.Unlock()
			cancel()
		case <-ctx.Done():
		}
	}()
	return s
}

// close ends the session; every command defers it.
func (s *session) close() { s.cancel() }

// interrupted reports whether a signal ended the session.
func (s *session) interrupted() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sig != nil
}

// exitCode is the conventional status for the signal that ended the session,
// 128 plus its number: 130 for Ctrl-C, 143 for SIGTERM.
func (s *session) exitCode() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if sig, ok := s.sig.(syscall.Signal); ok {
		return 128 + int(sig)
	}
	return 130
}

// One buffered reader serves every line a command reads from stdin, so an
// answer typed ahead is not lost between two questions.
var (
	linesMu   sync.Mutex
	linesFrom io.Reader
	lines     *bufio.Reader
)

func lineReader() *bufio.Reader {
	linesMu.Lock()
	defer linesMu.Unlock()
	if lines == nil || linesFrom != stdin {
		linesFrom, lines = stdin, bufio.NewReader(stdin)
	}
	return lines
}

// readLine reads one line from stdin, or stops waiting for it when the
// session ends.
func (s *session) readLine() (string, error) {
	type result struct {
		line string
		err  error
	}
	done := make(chan result, 1)
	go func() {
		line, err := lineReader().ReadString('\n')
		done <- result{line, err}
	}()
	select {
	case r := <-done:
		if r.err != nil && r.line == "" {
			return "", r.err
		}
		return strings.TrimRight(r.line, "\r\n"), nil
	case <-s.ctx.Done():
		return "", errInterrupted
	}
}

// readSecret asks for one secret input on the terminal with echo turned off:
// "{name} (not shown):". Tests substitute it.
var readSecret = func(s *session, name string) (string, error) {
	restore, err := term.WithoutEcho(os.Stdin)
	if err != nil {
		return "", fmt.Errorf("zae cannot turn off echo on this terminal (%v)", err)
	}
	fmt.Fprintf(stderr, "%s (not shown): ", clean(name))
	line, err := s.readLine()
	restore()
	fmt.Fprintln(stderr)
	return line, err
}

// maxSecretBytes bounds a secret read from a file or from stdin.
const maxSecretBytes = 1 << 20

// trimOneLineBreak takes off the one line break an editor or `echo` adds.
func trimOneLineBreak(b []byte) string {
	switch {
	case bytes.HasSuffix(b, []byte("\r\n")):
		b = b[:len(b)-2]
	case bytes.HasSuffix(b, []byte("\n")):
		b = b[:len(b)-1]
	}
	return string(b)
}

// openFile opens a file a command line names: an input that is a file, a
// secret's file. A variable, so that a test proves no file was read.
var openFile = os.Open
