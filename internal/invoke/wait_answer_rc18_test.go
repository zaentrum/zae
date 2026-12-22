package invoke

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/zaentrum/zae/internal/exitcode"
)

// A wait whose output says how a backup ended only of the read that answers
// the request asked for, and where it stood of every other.
const askedBackup = `
  {"name": "backups", "summary": "the backups", "method": "GET", "path": "/backups",
   "output": {"lines": [{"text": "state: {state}"}]}},
  {"name": "backups now", "summary": "asks for a backup", "method": "POST", "path": "/backups",
   "output": {"lines": [{"text": "a backup was asked for"}]},
   "wait": {"read": {"path": "/backups"},
            "until": {"path": "request", "is": "{answer.request}"},
            "failed": {"path": "state", "is": ["failed"]},
            "output": {"sections": [
              {"when": {"path": "request", "not": ["{answer.request}", null]}, "lines": [
                {"text": "a backup runs", "when": {"path": "state", "is": ["running"]}},
                {"text": "the last backup failed: {failure.reason}", "when": {"path": "state", "is": ["failed"]}},
                {"text": "last backup: {last.name}", "when": {"path": "last", "set": true}}]},
              {"when": {"path": "request", "is": "{answer.request}"}, "lines": [
                {"text": "a backup was made: {last.name}, {last.bytes|bytes}", "when": {"path": "state", "is": ["ok"]}},
                {"text": "the backup failed: {failure.reason}", "when": {"path": "state", "is": ["failed"]}}]}]}}}`

// R.C18: a wait's output says how the run ended only of the read that answers
// the request asked for: {answer.<path>} is filled in the when of its
// sections as in until. Where the time is up, what an earlier run left is
// said as where it stood, and never as the end of the one asked for.
func TestRC18AWaitSaysHowItEndedOnlyOfTheRequestAskedFor(t *testing.T) {
	const (
		made   = `"last": {"name": "2026-11-15-1200", "bytes": 1400000000}`
		before = `"last": {"name": "2026-11-14-0000", "bytes": 1300000000}`
	)
	for name, c := range map[string]struct {
		read string
		code int
		out  string
	}{
		"an earlier good backup, then the time is up": {
			read: `{"request": "r1", "state": "ok", ` + before + `}`,
			code: exitcode.Undetermined,
			out:  "last backup: 2026-11-14-0000\n",
		},
		"an earlier failure, then the time is up": {
			read: `{"request": "r1", "state": "failed", "failure": {"reason": "the claim was full"}, ` + before + `}`,
			code: exitcode.Undetermined,
			out:  "the last backup failed: the claim was full\nlast backup: 2026-11-14-0000\n",
		},
		"the backup asked for was made": {
			read: `{"request": "r2", "state": "ok", ` + made + `}`,
			code: exitcode.OK,
			out:  "a backup was made: 2026-11-15-1200, 1.4 GB\n",
		},
		"the backup asked for failed": {
			read: `{"request": "r2", "state": "failed", "failure": {"reason": "the claim is full"}, ` + before + `}`,
			code: exitcode.Failed,
			out:  "the backup failed: the claim is full\n",
		},
	} {
		t.Run("R.C18 "+name, func(t *testing.T) {
			quickly(t)
			f := instanceOf(t, document(platform("portal", "/api/portal", askedBackup)))
			f.answers("POST /api/portal/backups", `{"request": "r2"}`)
			f.answers("GET /api/portal/backups", c.read)
			code, out, errs := f.zae(t, "portal", "backups", "now", "--wait", "--timeout", "80ms")
			if want := "a backup was asked for\n" + c.out; code != c.code || out != want {
				t.Errorf("want %d %q, got %d %q %q", c.code, want, code, out, errs)
			}
		})
	}
}

// R.C18: {answer.<path>} is filled in every when of what a wait prints: of a
// sentence, of a line of a label and a value, of a section within one, with
// is and with not, and where the wait borrows its output with as.
func TestRC18AnswerIsFilledInEveryWhenOfAWaitsOutput(t *testing.T) {
	const output = `"output": {
	  "lines": [
	    {"text": "sentence is", "when": {"path": "request", "is": "{answer.asked.value}"}},
	    {"text": "sentence not", "when": {"path": "request", "not": "{answer.asked.value}"}}],
	  "fields": [
	    {"label": "field is", "path": "request", "when": {"path": "request", "is": "{answer.asked.value}"}},
	    {"label": "field not", "path": "request", "when": {"path": "request", "not": "{answer.asked.value}"}}],
	  "sections": [
	    {"when": {"path": "request", "is": ["{answer.asked.value}"]}, "lines": [
	      {"text": "sentence of a section", "when": {"path": "request", "is": "{answer.asked.value}"}}]}]}`
	const commands = `
	  {"name": "shown", "summary": "", "method": "GET", "path": "/state", ` + output + `},
	  {"name": "own", "summary": "", "method": "POST", "path": "/go", "output": {"lines": [{"text": "asked"}]},
	   "wait": {"read": {"path": "/state"}, "until": {"path": "done", "is": true}, ` + output + `}},
	  {"name": "borrowed", "summary": "", "method": "POST", "path": "/go", "output": {"lines": [{"text": "asked"}]},
	   "wait": {"read": {"path": "/state"}, "until": {"path": "done", "is": true}, "as": "shown"}}`
	quickly(t)
	f := instanceOf(t, document(platform("portal", "/api/portal", commands)))
	f.on("POST /api/portal/go", func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{"asked": {"value": "r2"}}`) })
	f.answers("GET /api/portal/state", `{"done": true, "request": "r2"}`)
	const filled = "asked\nsentence is\nfield is  r2\n\nsentence of a section\n"
	for _, name := range []string{"own", "borrowed"} {
		code, out, errs := f.zae(t, "portal", name, "--wait")
		if code != exitcode.OK || out != filled {
			t.Errorf("%s: want %q, got %d %q %q", name, filled, code, out, errs)
		}
	}
	// Run by itself, the command whose output was borrowed has no call's
	// answer to fill in: its when is compared as it is written, as before.
	if _, out, _ := f.zae(t, "portal", "shown"); out != "sentence not\nfield not  r2\n" {
		t.Errorf("without a wait the text stands for itself: %q", out)
	}
}
