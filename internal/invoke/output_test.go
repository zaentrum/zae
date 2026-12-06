package invoke

import (
	"bytes"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zaentrum/zae/internal/exitcode"
)

// at2026 fixes the clock and the time zone for one test.
func at2026(t *testing.T) {
	t.Helper()
	wasNow, wasLocal := now, local
	now = func() time.Time { return time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC) }
	local = func() *time.Location { return time.FixedZone("test", 3600) }
	t.Cleanup(func() { now, local = wasNow, wasLocal })
}

const backups = `
  {"name": "backups", "summary": "the backups", "method": "GET", "path": "/backups",
   "output": {"sections": [
     {"lines": [
       {"text": "backups of {platform} · the newest {keep} kept · claim {claim}, {free|bytes} free"},
       {"text": "a backup runs", "when": {"path": "state", "is": ["running"]}},
       {"text": "the last backup failed: {failure.reason}", "when": {"path": "state", "is": "failed"}},
       {"text": "last backup: {last.name}, {last.at|age} ago", "when": {"path": "last", "set": true}},
       {"text": "no backup yet: the first runs on the schedule", "when": {"path": "last", "set": false}},
       {"text": "{count} set", "when": {"path": "count", "is": 1}},
       {"text": "{count|count} sets, made by {makers}", "when": {"path": "count", "not": [1]}},
       {"text": "mail is {mail}", "values": {"mail": {"true": "on", "false": "off", "null": "not set up"}}}]},
     {"title": "the sets", "items": "sets", "columns": [
       {"heading": "name", "path": "name"}, {"heading": "made", "path": "at", "format": "date"},
       {"heading": "size", "path": "bytes", "format": "bytes"}, {"heading": "version", "path": "version"},
       {"heading": "state", "path": "whole", "values": {"true": "whole", "false": "incomplete"}}]},
     {"title": "only where there is a failure", "when": {"path": "failure", "set": true},
      "fields": [{"label": "reason", "path": "failure.reason"}, {"label": "hidden", "path": "x", "when": {"path": "x", "set": true}}]}]}}`

// R.C23: an answer prints as its output says: a table with its headings in
// capitals, lines of a label and its value, sentences, each printed where
// its when holds; sections one after another, each with its title; values in
// their formats and in the words their values name.
func TestRC23AnAnswerIsShownAsItsOutputSays(t *testing.T) {
	at2026(t)
	f := instanceOf(t, document(platform("portal", "/api/portal", backups)))
	f.answers("GET /api/portal/backups", `{
	  "platform": "media", "keep": 7, "claim": "backups", "free": 12400000000, "state": "running",
	  "last": {"name": "2026-11-15-0000", "at": "2026-11-15T11:48:00Z"}, "count": 1204, "makers": ["the schedule", "mia"], "mail": null,
	  "sets": [
	    {"name": "2026-11-15-0000", "at": "2026-11-14T23:00:00Z", "bytes": 1400000000, "version": "0.6.5", "whole": true},
	    {"name": "2026-11-14-0000", "at": "2026-11-13T23:00:00Z", "bytes": 512000000, "version": null, "whole": false}]}`)
	code, out, errs := f.zae(t, "portal", "backups")
	if code != exitcode.OK {
		t.Fatalf("%d %q", code, errs)
	}
	want := `backups of media · the newest 7 kept · claim backups, 12.4 GB free
a backup runs
last backup: 2026-11-15-0000, 12 minutes ago
1,204 sets, made by the schedule, mia
mail is not set up

the sets
NAME             MADE                     SIZE    VERSION  STATE
2026-11-15-0000  15 November 2026, 00:00  1.4 GB  0.6.5    whole
2026-11-14-0000  14 November 2026, 00:00  512 MB  —        incomplete
`
	if out != want {
		t.Errorf("the answer as its output says:\n got:\n%s\nwant:\n%s", out, want)
	}

	// Another state: the other sentences, and the section that has a when.
	f.answers("GET /api/portal/backups", `{"platform": "media", "keep": 7, "claim": "backups", "free": 0, "state": "failed",
	  "failure": {"reason": "the claim is full"}, "count": 1, "mail": true, "sets": []}`)
	_, out, _ = f.zae(t, "portal", "backups")
	for _, want := range []string{"the last backup failed: the claim is full", "no backup yet: the first runs on the schedule", "1 set\n", "mail is on",
		"0 MB free", "only where there is a failure\nreason  the claim is full\n", "NAME  MADE  SIZE  VERSION  STATE\n"} {
		if !strings.Contains(out, want) {
			t.Errorf("want %q in:\n%s", want, out)
		}
	}
	for _, not := range []string{"a backup runs", "last backup:", "sets, made by", "hidden"} {
		if strings.Contains(out, not) {
			t.Errorf("a sentence or a field whose when doesn't hold is left out, %q:\n%s", not, out)
		}
	}

	// --json prints the service's answer as it came, whatever output says.
	_, out, _ = f.zae(t, "portal", "backups", "--json")
	if !strings.HasPrefix(out, `{"platform":"media","keep":7,`) || strings.Contains(out, "NAME") {
		t.Errorf("--json prints the answer as it came: %q", out)
	}
}

// R.C23: the formats. bytes: in decimal units, in MB below 1 GB, then in GB
// with one decimal and no trailing zero, and in TB from 1,000 GB. age: how
// long ago, in its largest whole unit. count: a comma between thousands.
func TestRC23TheFormats(t *testing.T) {
	for n, want := range map[float64]string{
		0: "0 MB", 400_000: "0 MB", 1_000_000: "1 MB", 512_000_000: "512 MB", 999_400_000: "999 MB", 999_600_000: "1 GB",
		1_000_000_000: "1 GB", 1_440_000_000: "1.4 GB", 1_460_000_000: "1.5 GB", 12_000_000_000: "12 GB", 12_040_000_000: "12 GB",
		999_900_000_000: "999.9 GB", 999_960_000_000: "1 TB", 1_000_000_000_000: "1 TB", 1_250_000_000_000: "1.3 TB", 24_000_000_000_000: "24 TB",
	} {
		if got := bytesText(n); got != want {
			t.Errorf("bytes %v = %q, want %q", n, got, want)
		}
	}
	for d, want := range map[time.Duration]string{
		0: "0 seconds", time.Second: "1 second", 45 * time.Second: "45 seconds", 59*time.Second + 900*time.Millisecond: "59 seconds",
		time.Minute: "1 minute", 12*time.Minute + 59*time.Second: "12 minutes", time.Hour: "1 hour", 3*time.Hour + 59*time.Minute: "3 hours",
		24 * time.Hour: "1 day", 2*24*time.Hour + 23*time.Hour: "2 days", 400 * 24 * time.Hour: "400 days", -time.Minute: "0 seconds",
	} {
		if got := ageText(d); got != want {
			t.Errorf("age %v = %q, want %q", d, got, want)
		}
	}
	for n, want := range map[float64]string{0: "0", 7: "7", 999: "999", 1000: "1,000", 1204: "1,204", 1234567: "1,234,567", -1204: "-1,204", 1.5: "1.5"} {
		if got := countText(n); got != want {
			t.Errorf("count %v = %q, want %q", n, got, want)
		}
	}
	at2026(t)
	v, _ := parseJSON([]byte(`{"n": 3, "list": ["a", "b"], "none": null, "obj": {"a": 1}, "at": "2026-11-14T23:00:00Z", "text": "as it comes", "big": 1e3, "one": 1.0}`))
	for _, c := range []struct{ path, format, want string }{
		{"list", "count", "2"}, {"list", "", "a, b"}, {"none", "", "—"}, {"none", "bytes", "—"}, {"obj", "", `{"a":1}`},
		{"at", "date", "15 November 2026, 00:00"}, {"at", "age", "13 hours"}, {"text", "date", "as it comes"}, {"text", "bytes", "as it comes"},
		{"n", "unknown", "3"}, {"big", "", "1e3"}, {"one", "", "1.0"}, {"nowhere.at.all", "", "—"},
	} {
		if got := cell(at(v, c.path), c.format, nil); got != c.want {
			t.Errorf("%s in the format %q = %q, want %q", c.path, c.format, got, c.want)
		}
	}
}

// R.C23: without an output, a list prints as a table, a column for each
// value of its first row, and one thing as lines of a label and its value —
// in the order the answer has them.
func TestRC23WithoutAnOutputAListIsATableAndOneThingIsLines(t *testing.T) {
	f := instanceOf(t, document(addon("sample",
		`{"name": "things", "summary": "", "method": "GET", "path": "/api/things"}`,
		`{"name": "thing", "summary": "", "method": "GET", "path": "/api/thing"}`)))
	f.answers("GET /api/portal/apps/sample/api/things", `[{"title": "one", "year": 2019, "tags": ["a", "b"]}, {"title": "two", "year": null, "more": true}]`)
	f.answers("GET /api/portal/apps/sample/api/thing", `{"zeta": "last by name, first as it came", "alpha": 2, "nested": {"a": 1}}`)
	if _, out, _ := f.zae(t, "sample", "things"); out != "TITLE  YEAR  TAGS\none    2019  a, b\ntwo    —     —\n" {
		t.Errorf("a list without an output is a table:\n%s", out)
	}
	if _, out, _ := f.zae(t, "sample", "thing"); out != "zeta    last by name, first as it came\nalpha   2\nnested  {\"a\":1}\n" {
		t.Errorf("one thing without an output is lines of a label and its value:\n%s", out)
	}
}

// R.C23: an answer is not cut. A command of either version prints what the
// service answered, whole, where it used to be cut at 4 MiB without a word.
func TestRC23AnAnswerIsNotCutAt4MiB(t *testing.T) {
	big := `{"text": "` + strings.Repeat("0123456789abcdef", 5<<20/16) + `", "end": true}`
	for name, doc := range map[string]string{
		"version 1": `{"capabilityVersion": 1, "services": [{"service": "sample", "kind": "addon",
		  "commands": [{"name": "big", "summary": "", "method": "GET", "path": "/api/big"}]}]}`,
		"version 2": document(addon("sample", `{"name": "big", "summary": "", "method": "GET", "path": "/api/big",
		  "output": {"lines": [{"text": "the end is {end}"}]}}`)),
	} {
		t.Run(name, func(t *testing.T) {
			f := instanceOf(t, doc)
			f.answers("GET /api/portal/apps/sample/api/big", big)
			code, out, errs := f.zae(t, "sample", "big", "--json")
			if code != exitcode.OK || strings.TrimSpace(out) != compact(big) {
				t.Errorf("the answer is printed whole: %d, %d bytes of %d, %q", code, len(out), len(big), errs)
			}
			if name == "version 2" {
				if _, out, _ := f.zae(t, "sample", "big"); out != "the end is true\n" {
					t.Errorf("what is past 4 MiB is read: %q", out)
				}
			}
		})
	}
}

func compact(s string) string {
	b, _ := safeJSON([]byte(s))
	return string(b)
}

// R.C23: an input that is a file is read from the path typed for it, or
// from stdin where that path is -. Where the command has no body it is sent
// as the body itself, with the media type its name's ending says; where it
// has one, "{name}" stands for the file's text. Before anything is sent zae
// prints the file's path and its size on a line of its own: in the question
// where the command asks, and on stderr where it doesn't, --yes included.
func TestRC23AnInputThatIsAFile(t *testing.T) {
	f := instanceOf(t, document(platform("catalog", "/api/manage", `
	  {"name": "poster set", "summary": "sets a title's poster", "method": "PUT", "path": "/titles/{id}/poster",
	   "params": [{"name": "id", "in": "path", "required": true, "positional": true},
	              {"name": "picture", "in": "body", "type": "file", "required": true, "positional": true}]},
	  {"name": "subtitles add", "summary": "adds a subtitle", "method": "POST", "path": "/titles/{id}/subtitles",
	   "params": [{"name": "id", "in": "path", "required": true, "positional": true},
	              {"name": "file", "in": "body", "type": "file", "required": true},
	              {"name": "language", "in": "body", "required": true}],
	   "body": {"language": "{language}", "text": "{file}"}, "confirm": {}}`)))
	f.fallback = func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{}`) }
	dir := t.TempDir()
	picture := filepath.Join(dir, "poster.png")
	if err := os.WriteFile(picture, bytes.Repeat([]byte{0x89, 'P', 'N', 'G'}, 600_000), 0o644); err != nil {
		t.Fatal(err)
	}
	subtitle := filepath.Join(dir, "en.srt")
	if err := os.WriteFile(subtitle, []byte("1\n00:00:01,000 --> 00:00:02,000\n“Hello.”\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// The body itself, with the media type its name's ending says; named on
	// stderr, as the command does not ask.
	code, out, errs := f.zae(t, "catalog", "poster", "set", "7", picture)
	if code != exitcode.OK || strings.TrimSpace(errs) != "sends "+picture+", 2 MB" {
		t.Errorf("the file is named on stderr before it is sent: %d %q %q", code, out, errs)
	}
	calls := f.only(t, "PUT /api/manage/titles/7/poster")
	if calls[0].ctype != "image/png" || len(calls[0].body) != 2_400_000 {
		t.Errorf("the file is the body itself: %s, %d bytes", calls[0].ctype, len(calls[0].body))
	}

	// Its text in a declared body; named in the question, where the command
	// asks.
	f.mu.Lock()
	f.calls = nil
	f.mu.Unlock()
	person(t, "y\n")
	code, out, errs = f.zae(t, "catalog", "subtitles", "add", "7", "--file", subtitle, "--language", "en")
	if code != exitcode.OK || !strings.Contains(out, "sends "+subtitle+", 0 MB\ngo on? [y/N]") || strings.Contains(errs, "sends") {
		t.Errorf("the file is named in the question: %d %q %q", code, out, errs)
	}
	calls = f.only(t, "POST /api/manage/titles/7/subtitles")
	if calls[0].body != `{"language":"en","text":"1\n00:00:01,000 --> 00:00:02,000\n“Hello.”\n"}` || calls[0].ctype != "application/json" {
		t.Errorf("the file's text is a string of the body: %s", calls[0].body)
	}
	// With --yes it does not ask, so the line is on stderr.
	f.mu.Lock()
	f.calls = nil
	f.mu.Unlock()
	piped(t, "")
	_, out, errs = f.zae(t, "catalog", "subtitles", "add", "7", "--file", subtitle, "--language", "en", "--yes")
	if !strings.Contains(errs, "sends "+subtitle+", 0 MB") || strings.Contains(out, "sends") {
		t.Errorf("--yes: the file is named on stderr: %q %q", out, errs)
	}

	// From stdin, where the path is -.
	f.mu.Lock()
	f.calls = nil
	f.mu.Unlock()
	piped(t, "from stdin")
	code, _, errs = f.zae(t, "catalog", "poster", "set", "7", "-")
	if code != exitcode.OK || !strings.Contains(errs, "sends stdin, 0 MB") {
		t.Errorf("a file from stdin: %d %q", code, errs)
	}
	if calls := f.got(); len(calls) != 1 || calls[0].body != "from stdin" || calls[0].ctype != "application/octet-stream" {
		t.Errorf("stdin is the body: %+v", calls)
	}

	// A file that is not there, a folder, a text that is none: usage, and
	// nothing is sent.
	f.mu.Lock()
	f.calls = nil
	f.mu.Unlock()
	for name, args := range map[string][]string{
		"a file that is not there": {"poster", "set", "7", filepath.Join(dir, "nothing.png")},
		"a folder":                 {"poster", "set", "7", dir},
		"a text that is none":      {"subtitles", "add", "7", "--file", picture, "--language", "en", "--yes"},
	} {
		if code, _, errs := f.zae(t, "catalog", args...); code != exitcode.Usage {
			t.Errorf("%s: want exit 2, got %d %q", name, code, errs)
		}
	}
	f.nothingSent(t)
}

// R.C23: a command's timeout is how long one call may take: 60 seconds where
// it says none, 10 minutes at most. A call that is not answered in time ends
// with exit 4: zae could not find out.
func TestRC23ACallThatTakesLongerThanItsTimeout(t *testing.T) {
	f := instanceOf(t, document(addon("sample",
		`{"name": "slow", "summary": "", "method": "POST", "path": "/api/slow", "timeout": 0.15}`,
		`{"name": "text", "summary": "", "method": "POST", "path": "/api/slow", "timeout": "150ms"}`)))
	release := make(chan struct{})
	defer close(release)
	f.on("POST /api/portal/apps/sample/api/slow", func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	})
	for _, command := range []string{"slow", "text"} {
		start := time.Now()
		code, out, errs := f.zae(t, "sample", command)
		if code != exitcode.Undetermined || !strings.Contains(errs, "no answer within 150ms") || out != "" {
			t.Errorf("%s: want exit 4 and the time it waited, got %d %q %q", command, code, out, errs)
		}
		if took := time.Since(start); took > 5*time.Second {
			t.Errorf("%s: the call was not ended at its timeout: %v", command, took)
		}
	}
	for d, want := range map[string]time.Duration{`0`: defaultTimeout, `45`: 45 * time.Second, `"5m"`: 5 * time.Minute, `3600`: maxTimeout, `"2h"`: maxTimeout} {
		f := instanceOf(t, document(addon("sample", `{"name": "x", "summary": "", "method": "GET", "path": "/api/x", "timeout": `+d+`}`)))
		doc, _ := discover(f.URL)
		svc := doc.Service("sample")
		if got := newCaller(targetOf(f.URL, doc, svc), svc.Command("x")).timeout; got != want {
			t.Errorf("a timeout of %s is %v, want %v", d, got, want)
		}
	}
}
