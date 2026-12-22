package invoke

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zaentrum/zae/internal/exitcode"
)

const titles = `
  {"name": "titles", "summary": "", "method": "GET", "path": "/titles",
   "params": [{"name": "limit", "in": "query", "type": "int"}, {"name": "offset", "in": "query", "type": "int"}, {"name": "kind", "in": "query"}],
   "page": %s,
   "output": {"items": "items", "columns": [{"heading": "title", "path": "title"}]}}`

// pages serves a list of n titles by limit and offset, with or without the
// count of all.
func pages(n int, total bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var limit, offset int
		fmt.Sscan(r.URL.Query().Get("limit"), &limit)
		fmt.Sscan(r.URL.Query().Get("offset"), &offset)
		var items []string
		for i := offset; i < n && i < offset+limit; i++ {
			items = append(items, fmt.Sprintf(`{"title": "title %d"}`, i+1))
		}
		tail := ""
		if total {
			tail = fmt.Sprintf(`, "total": %d`, n)
		}
		fmt.Fprintf(w, `{"items": [%s]%s}`, strings.Join(items, ","), tail)
	}
}

// R.C23: a list prints as many rows as its page declares; --limit sets how
// many, and --all follows every page. After the rows it prints the count of
// all where the page names a total. The inputs the page names are filled by
// zae and take no flag of their own.
func TestRC23AListIsPagedByItsTotal(t *testing.T) {
	f := instanceOf(t, document(platform("catalog", "/api/manage", fmt.Sprintf(titles, `{"size": "limit", "offset": "offset", "total": "total", "default": 3, "max": 5}`))))
	f.on("GET /api/manage/titles", pages(7, true))
	queries := func() []string {
		var out []string
		for _, c := range f.got() {
			out = append(out, c.query)
		}
		f.mu.Lock()
		f.calls = nil
		f.mu.Unlock()
		return out
	}

	code, out, errs := f.zae(t, "catalog", "titles", "--kind", "movie")
	if code != exitcode.OK || out != "TITLE\ntitle 1\ntitle 2\ntitle 3\n3 of 7\n" {
		t.Errorf("as many rows as the page declares, then the count of all: %d %q %q", code, out, errs)
	}
	if got := queries(); len(got) != 1 || got[0] != "kind=movie&limit=3&offset=0" {
		t.Errorf("zae fills the inputs the page names: %v", got)
	}
	if _, out, _ := f.zae(t, "catalog", "titles", "--limit", "5"); out != "TITLE\ntitle 1\ntitle 2\ntitle 3\ntitle 4\ntitle 5\n5 of 7\n" {
		t.Errorf("--limit sets how many: %q", out)
	}
	queries()
	_, out, _ = f.zae(t, "catalog", "titles", "--all")
	if !strings.HasSuffix(out, "title 6\ntitle 7\n7 of 7\n") || strings.Count(out, "TITLE") != 1 {
		t.Errorf("--all follows every page, in one table: %q", out)
	}
	if got := queries(); strings.Join(got, " ") != "limit=3&offset=0 limit=3&offset=3 limit=3&offset=6" {
		t.Errorf("each page starts after the last row printed: %v", got)
	}
	// --json prints each page's answer as it came.
	if _, out, _ := f.zae(t, "catalog", "titles", "--all", "--json"); strings.Count(out, `{"items":[`) != 3 || strings.Contains(out, "TITLE") {
		t.Errorf("--json with --all: %q", out)
	}
	queries()

	// More than the page's max is usage; and the inputs the page names take
	// no flag of their own.
	for _, args := range [][]string{{"--limit", "6"}, {"--limit", "0"}, {"--offset", "2"}} {
		code, _, errs := f.zae(t, "catalog", append([]string{"titles"}, args...)...)
		if code != exitcode.Usage {
			t.Errorf("zae catalog titles %v: want exit 2, got %d %q", args, code, errs)
		}
	}
	if got := queries(); len(got) != 0 {
		t.Errorf("nothing is sent for a line that is usage: %v", got)
	}
}

// R.C23: where the page names neither a total nor a next, zae asks for one
// row more than it prints, and there are more where that row comes; the next
// page starts after the last row printed, and --all stops at a page that
// brings no row more. Where it names no default and no max, a list prints
// 50 rows and --limit takes 500 at most.
func TestRC23AListWithoutATotalIsProbedForOneRowMore(t *testing.T) {
	f := instanceOf(t, document(platform("catalog", "/api/manage", fmt.Sprintf(titles, `{"size": "limit", "offset": "offset", "default": 3}`))))
	f.on("GET /api/manage/titles", pages(7, false))
	_, out, _ := f.zae(t, "catalog", "titles")
	if out != "TITLE\ntitle 1\ntitle 2\ntitle 3\nmore: --all lists them all\n" {
		t.Errorf("one row more than is printed says there are more: %q", out)
	}
	if got := f.got(); len(got) != 1 || got[0].query != "limit=4&offset=0" {
		t.Errorf("zae asks for one row more than it prints: %v", got)
	}
	f.mu.Lock()
	f.calls = nil
	f.mu.Unlock()
	_, out, _ = f.zae(t, "catalog", "titles", "--all")
	if !strings.HasSuffix(out, "title 7\n") || strings.Contains(out, "more:") || strings.Count(out, "title ") != 7 {
		t.Errorf("--all prints every row once, and no more: %q", out)
	}
	var queries []string
	for _, c := range f.got() {
		queries = append(queries, c.query)
	}
	if strings.Join(queries, " ") != "limit=4&offset=0 limit=4&offset=3 limit=4&offset=6" {
		t.Errorf("the next page starts after the last row printed: %v", queries)
	}
	if _, out, _ := f.zae(t, "catalog", "titles", "--limit", "7"); strings.Contains(out, "more:") {
		t.Errorf("no row more, no more: %q", out)
	}

	// The defaults: 50 rows, 500 at most.
	f = instanceOf(t, document(platform("catalog", "/api/manage", fmt.Sprintf(titles, `{"size": "limit", "offset": "offset", "total": "total"}`))))
	f.on("GET /api/manage/titles", pages(600, true))
	if _, out, _ := f.zae(t, "catalog", "titles"); !strings.HasSuffix(out, "title 50\n50 of 600\n") {
		t.Errorf("50 rows where the page names no default: %q", out[len(out)-40:])
	}
	if code, _, _ := f.zae(t, "catalog", "titles", "--limit", "500"); code != exitcode.OK {
		t.Errorf("--limit takes 500 where the page names no max: %d", code)
	}
	if code, _, _ := f.zae(t, "catalog", "titles", "--limit", "501"); code != exitcode.Usage {
		t.Errorf("and never more: %d", code)
	}
	// A max a descriptor names above 500 is 500.
	f = instanceOf(t, document(platform("catalog", "/api/manage", fmt.Sprintf(titles, `{"size": "limit", "offset": "offset", "total": "total", "max": 100000}`))))
	if code, _, _ := f.zae(t, "catalog", "titles", "--limit", "501"); code != exitcode.Usage {
		t.Errorf("a max above 500 is 500: %d", code)
	}
}

// R.C23: where the page names a next, there are more while the answer gives
// a cursor. For a GraphQL operation the inputs the page names are variables
// of the operation, and what is shown is what is at its result under data.
func TestRC23AListIsPagedByItsCursor(t *testing.T) {
	f := instanceOf(t, document(platform("catalog", "/api/manage", `
	  {"name": "titles", "summary": "", "method": "POST", "path": "/query",
	   "params": [{"name": "first", "in": "body", "type": "int"}, {"name": "after", "in": "body"}, {"name": "kind", "in": "body", "values": {"movie": "MOVIE", "show": "SHOW"}}],
	   "body": {"query": "query Titles($first: Int, $after: String, $kind: Kind) { titles(first: $first, after: $after, kind: $kind) { items { title } next } }",
	            "variables": {"first": "{first}", "after": "{after}", "kind": "{kind}"}, "result": "titles"},
	   "page": {"size": "first", "cursor": "after", "next": "next", "default": 2},
	   "output": {"items": "items", "columns": [{"heading": "title", "path": "title"}]}}`)))
	var bodies []string
	f.on("POST /api/manage/query", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		bodies = append(bodies, string(body))
		switch {
		case strings.Contains(string(body), `"after":"c2"`):
			fmt.Fprint(w, `{"data": {"titles": {"items": [{"title": "five"}], "next": null}}}`)
		case strings.Contains(string(body), `"after":"c1"`):
			fmt.Fprint(w, `{"data": {"titles": {"items": [{"title": "three"}, {"title": "four"}], "next": "c2"}}}`)
		default:
			fmt.Fprint(w, `{"data": {"titles": {"items": [{"title": "one"}, {"title": "two"}], "next": "c1"}}}`)
		}
	})
	code, out, errs := f.zae(t, "catalog", "titles", "--kind", "movie")
	if code != exitcode.OK || out != "TITLE\none\ntwo\nmore: --all lists them all\n" {
		t.Errorf("there are more while the answer gives a cursor: %d %q %q", code, out, errs)
	}
	// The query is fixed; result is the descriptor's own and not sent; a
	// variable that is not given leaves the operation.
	want := `{"query":"query Titles($first: Int, $after: String, $kind: Kind) { titles(first: $first, after: $after, kind: $kind) { items { title } next } }","variables":{"first":2,"kind":"MOVIE"}}`
	if len(bodies) != 1 || bodies[0] != want {
		t.Errorf("the operation as it is sent:\n got %v\nwant %s", bodies, want)
	}
	bodies = nil
	_, out, _ = f.zae(t, "catalog", "titles", "--all")
	if out != "TITLE\none\ntwo\nthree\nfour\nfive\n" {
		t.Errorf("--all follows the cursor to its end: %q", out)
	}
	if len(bodies) != 3 || !strings.Contains(bodies[1], `"variables":{"first":2,"after":"c1"}`) || !strings.Contains(bodies[2], `"after":"c2"`) {
		t.Errorf("each page carries the cursor the page before it gave: %v", bodies)
	}

	// A GraphQL error is the service's refusal.
	f.on("POST /api/manage/query", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"data": null, "errors": [{"message": "only an admin lists titles", "extensions": {"code": "FORBIDDEN"}}]}`)
	})
	code, out, errs = f.zae(t, "catalog", "titles")
	if code != exitcode.Failed || !strings.Contains(errs, "only an admin lists titles") || out != "" {
		t.Errorf("a GraphQL error is the service's refusal, with its sentence: %d %q %q", code, out, errs)
	}
}

// R.C23: with sections, the page is the page of the output's list: the last
// of its sections that is a table. The other sections are printed once.
func TestRC23APagedListAmongSections(t *testing.T) {
	f := instanceOf(t, document(platform("portal", "/api/portal", `
	  {"name": "storage", "summary": "", "method": "GET", "path": "/storage",
	   "page": {"size": "limit", "offset": "offset", "total": "titles.total", "default": 2},
	   "output": {"sections": [
	     {"items": "volumes", "columns": [{"heading": "volume", "path": "name"}, {"heading": "free", "path": "free", "format": "bytes"}]},
	     {"lines": [{"text": "library: packages {library.packages|bytes}"}]},
	     {"items": "titles.items", "columns": [{"heading": "title", "path": "title"}]}]}}`)))
	f.on("GET /api/portal/storage", func(w http.ResponseWriter, r *http.Request) {
		items := `{"title": "one"}, {"title": "two"}`
		if r.URL.Query().Get("offset") == "2" {
			items = `{"title": "three"}`
		}
		fmt.Fprintf(w, `{"volumes": [{"name": "library", "free": 2000000000}], "library": {"packages": 5000000000}, "titles": {"items": [%s], "total": 3}}`, items)
	})
	_, out, _ := f.zae(t, "portal", "storage", "--all")
	want := "VOLUME   FREE\nlibrary  2 GB\n\nlibrary: packages 5 GB\n\nTITLE\none\ntwo\nthree\n3 of 3\n"
	if out != want {
		t.Errorf("a paged list among sections:\n got %q\nwant %q", out, want)
	}
}

// parts are the files beside path that zae writes an answer to before the
// file has its name: path, a name of their own, .part.
func parts(path string) []string {
	found, _ := filepath.Glob(path + ".*.part")
	return found
}

// R.C23: an answer that is a file goes to --output FILE, written to a name
// ending .part and renamed once the answer ended whole. Nothing of it is
// cut: the silent cut at 4 MiB is gone. A file that is there already is
// written over only with --force. Without --output it goes to stdout where
// that is no terminal.
func TestRC23AnAnswerThatIsAFileIsWrittenWhole(t *testing.T) {
	big := bytes.Repeat([]byte("0123456789abcdef"), 6<<20/16) // 6 MiB
	f := instanceOf(t, document(platform("catalog", "/api/manage", `
	  {"name": "export", "summary": "", "method": "GET", "path": "/titles/{id}/export",
	   "params": [{"name": "id", "in": "path", "required": true, "positional": true}], "output": {"file": true}}`)))
	partSeen, watching := false, true
	dir := t.TempDir()
	path := filepath.Join(dir, "show.zip")
	f.on("GET /api/manage/titles/7/export", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Disposition", `attachment; filename="Example Show.zip"`)
		w.Header().Set("Content-Type", "application/zip")
		_, _ = w.Write(big[:1<<20])
		w.(http.Flusher).Flush()
		// While it is written, the file has a name ending .part, beside the
		// name it gets.
		for i := 0; watching && i < 200 && !partSeen; i++ {
			partSeen = len(parts(path)) == 1
			time.Sleep(5 * time.Millisecond)
		}
		if _, err := os.Stat(path); watching && err == nil {
			t.Errorf("the file has its name before the answer ended")
		}
		_, _ = w.Write(big[1<<20:])
	})

	code, out, errs := f.zae(t, "catalog", "export", "7", "--output", path)
	if code != exitcode.OK || strings.TrimSpace(out) != "wrote "+path+", 6 MB" {
		t.Fatalf("%d %q %q", code, out, errs)
	}
	if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, big) {
		t.Errorf("the file is the answer, whole: %v, %d bytes of %d", err, len(got), len(big))
	}
	if left := parts(path); len(left) != 0 || !partSeen {
		t.Errorf("the file is written to a name ending .part, and renamed: part seen %v, parts left %v", partSeen, left)
	}
	watching = false

	// There already: only --force writes over it, and nothing is sent.
	if err := os.WriteFile(path, []byte("what was there"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.calls = nil
	f.mu.Unlock()
	code, out, errs = f.zae(t, "catalog", "export", "7", "--output", path)
	if code != exitcode.Usage || strings.TrimSpace(errs) != "zae: "+path+" is there already; --force writes over it" || out != "" {
		t.Errorf("a file that is there already: want exit 2 and the line that names --force, got %d %q %q", code, out, errs)
	}
	f.nothingSent(t)
	if got, _ := os.ReadFile(path); string(got) != "what was there" {
		t.Errorf("nothing is written: %q", got)
	}
	if code, _, errs := f.zae(t, "catalog", "export", "7", "--output", path, "--force"); code != exitcode.OK {
		t.Fatalf("--force: %d %q", code, errs)
	}
	if got, _ := os.ReadFile(path); !bytes.Equal(got, big) {
		t.Errorf("--force writes over it: %d bytes", len(got))
	}

	// Into a folder, under the name the answer gives — and there the same
	// rule holds for a file that is there already.
	code, out, _ = f.zae(t, "catalog", "export", "7", "--output", dir)
	named := filepath.Join(dir, "Example Show.zip")
	if code != exitcode.OK || !strings.Contains(out, "wrote "+named) {
		t.Errorf("into a folder, under the answer's name: %d %q", code, out)
	}
	if code, _, errs := f.zae(t, "catalog", "export", "7", "--output", dir); code != exitcode.Usage || !strings.Contains(errs, "is there already; --force writes over it") {
		t.Errorf("there already, in the folder: %d %q", code, errs)
	}

	// Without --output and without a terminal: to stdout, as it came.
	code, out, errs = f.zae(t, "catalog", "export", "7")
	if code != exitcode.OK || out != string(big) || errs != "" {
		t.Errorf("to stdout where that is no terminal: %d, %d bytes, %q", code, len(out), errs)
	}
}

// R.C23: an answer that breaks off before its end leaves nothing: the .part
// file is deleted, and zae says how much had come and ends with exit 1. For
// an answer that is a file, the command's timeout is how long it may go
// without a byte.
func TestRC23AFileThatBreaksOffLeavesNothing(t *testing.T) {
	f := instanceOf(t, document(addon("sample",
		`{"name": "export", "summary": "", "method": "GET", "path": "/api/export", "output": {"file": true}}`,
		`{"name": "stalls", "summary": "", "method": "GET", "path": "/api/stalls", "output": {"file": true}, "timeout": 0.2}`,
		`{"name": "slow", "summary": "", "method": "GET", "path": "/api/slow", "output": {"file": true}, "timeout": 0.5}`)))
	f.on("GET /api/portal/apps/sample/api/export", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "5000000")
		_, _ = w.Write(bytes.Repeat([]byte("x"), 2_000_000))
		// The connection ends before the length the answer named.
		if conn, _, err := w.(http.Hijacker).Hijack(); err == nil {
			conn.Close()
		}
	})
	stalled := make(chan struct{})
	defer close(stalled)
	f.on("GET /api/portal/apps/sample/api/stalls", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("a start"))
		w.(http.Flusher).Flush()
		select {
		case <-stalled:
		case <-r.Context().Done():
		}
	})
	// A file that takes longer than the timeout in all, and never goes
	// without a byte for as long, is written whole.
	f.on("GET /api/portal/apps/sample/api/slow", func(w http.ResponseWriter, r *http.Request) {
		for i := 0; i < 8; i++ {
			_, _ = w.Write([]byte("0123456789"))
			w.(http.Flusher).Flush()
			time.Sleep(100 * time.Millisecond)
		}
	})
	dir := t.TempDir()
	for _, command := range []string{"export", "stalls"} {
		path := filepath.Join(dir, command)
		code, out, errs := f.zae(t, "sample", command, "--output", path)
		if code != exitcode.Failed || !strings.Contains(errs, "zae: the download broke off after ") ||
			!strings.Contains(errs, "; nothing was kept. Run the command again.") || out != "" {
			t.Errorf("%s: want exit 1 and the line that says how much had come, got %d %q %q", command, code, out, errs)
		}
		if entries, _ := os.ReadDir(dir); len(entries) != 0 {
			t.Errorf("%s: an answer that breaks off leaves nothing: %v", command, entries)
		}
	}
	if _, _, errs := f.zae(t, "sample", "export", "--output", filepath.Join(dir, "x")); !strings.Contains(errs, "broke off after 2 MB") {
		t.Errorf("zae says how much had come: %q", errs)
	}
	path := filepath.Join(dir, "slow")
	if code, _, errs := f.zae(t, "sample", "slow", "--output", path); code != exitcode.OK {
		t.Errorf("a file of any length is written whole: %d %q", code, errs)
	}
	if got, _ := os.ReadFile(path); len(got) != 80 {
		t.Errorf("the slow file holds %d bytes of 80", len(got))
	}
}

// R.C23: the name ending .part is zae's own, one no file has. A file that is
// there under the file's name and .part — a person's own — is not opened,
// not cut and not deleted, whether the answer ends whole, breaks off, or is
// written over with --force; and of zae's own nothing is left.
func TestRC23AFileNamedPartThatIsThereIsLeftAsItIs(t *testing.T) {
	f := instanceOf(t, document(addon("sample",
		`{"name": "export", "summary": "", "method": "GET", "path": "/api/export", "output": {"file": true}}`,
		`{"name": "breaks", "summary": "", "method": "GET", "path": "/api/breaks", "output": {"file": true}}`)))
	f.on("GET /api/portal/apps/sample/api/export", func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "the new bytes") })
	f.on("GET /api/portal/apps/sample/api/breaks", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "5000")
		_, _ = w.Write([]byte("a start"))
		if conn, _, err := w.(http.Hijacker).Hijack(); err == nil {
			conn.Close()
		}
	})
	dir := t.TempDir()
	path := filepath.Join(dir, "report.pdf")
	const theirs = "a person's own file"
	if err := os.WriteFile(path+".part", []byte(theirs), 0o600); err != nil {
		t.Fatal(err)
	}
	untouched := func(after string) {
		t.Helper()
		if got, err := os.ReadFile(path + ".part"); err != nil || string(got) != theirs {
			t.Errorf("%s, the file that was there under .part is as it was: %v %q", after, err, got)
		}
		if left := parts(path); len(left) != 0 {
			t.Errorf("%s, nothing of zae's own is left: %v", after, left)
		}
	}

	if code, _, errs := f.zae(t, "sample", "breaks", "--output", path); code != exitcode.Failed || !strings.Contains(errs, "broke off") {
		t.Fatalf("an answer that breaks off: %d %q", code, errs)
	}
	untouched("after an answer that broke off")
	if _, err := os.Stat(path); err == nil {
		t.Errorf("an answer that broke off leaves no file")
	}

	if code, _, errs := f.zae(t, "sample", "export", "--output", path); code != exitcode.OK {
		t.Fatalf("an answer that ends whole: %d %q", code, errs)
	}
	untouched("after an answer that ended whole")
	if got, _ := os.ReadFile(path); string(got) != "the new bytes" {
		t.Errorf("the file is the answer: %q", got)
	}

	if code, _, errs := f.zae(t, "sample", "export", "--output", path, "--force"); code != exitcode.OK {
		t.Fatalf("--force: %d %q", code, errs)
	}
	untouched("after --force")

	// Two runs at once write to two names, and neither deletes the other's.
	first, err := partFile(path)
	if err != nil {
		t.Fatal(err)
	}
	second, err := partFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	defer second.Close()
	if first.Name() == second.Name() || !strings.HasSuffix(first.Name(), ".part") || filepath.Dir(first.Name()) != dir ||
		!strings.HasPrefix(filepath.Base(first.Name()), "report.pdf.") {
		t.Errorf("each run writes to a name of its own beside the file, ending .part: %q and %q", first.Name(), second.Name())
	}
}

// R.C23: --all follows every page of a list, up to a bound no list of the
// platform comes near. A list that goes on past it — one whose service
// always names one page more — is cut: what was read is printed, stderr says
// that it is not the whole list, and the command fails.
func TestRC23AllReadsAListToABoundAndNoFurther(t *testing.T) {
	wasPages, wasRows := allPages, allRows
	t.Cleanup(func() { allPages, allRows = wasPages, wasRows })
	const endless = `
	  {"name": "list", "summary": "", "method": "GET", "path": "/api/list", "params": [{"name": "c", "in": "query"}],
	   "page": {"cursor": "c", "next": "next"}, "output": {"items": "rows", "columns": [{"heading": "n", "path": "n"}]}}`
	// last is the page that names no next; 0 for a list without an end.
	instance := func(last int) *fake {
		f := instanceOf(t, document(addon("sample", endless)))
		n := 0
		f.on("GET /api/portal/apps/sample/api/list", func(w http.ResponseWriter, r *http.Request) {
			n++
			if n == last {
				fmt.Fprintf(w, `{"rows": [{"n": %d}, {"n": %d}], "next": null}`, 2*n-1, 2*n)
				return
			}
			fmt.Fprintf(w, `{"rows": [{"n": %d}, {"n": %d}], "next": "c%d"}`, 2*n-1, 2*n, n)
		})
		return f
	}
	const path = "/api/portal/apps/sample/api/list"

	allPages, allRows = 5, 1000
	f := instance(0)
	code, out, errs := f.zae(t, "sample", "list", "--all")
	if code != exitcode.Failed || out != "N\n1\n2\n3\n4\n5\n6\n7\n8\n9\n10\n" ||
		!strings.Contains(errs, "failed: sample list: the list goes on past what --all reads, 5 pages or 1000 rows; what is printed is not the whole list") {
		t.Errorf("a list without an end: want exit 1, what was read and the line that names the bound, got %d %q %q", code, out, errs)
	}
	if n := f.count("GET", path); n != 5 {
		t.Errorf("--all reads 5 pages and no further: %d", n)
	}
	// With --json each page is printed as it came, and the line says that
	// they are not the whole list.
	f = instance(0)
	code, out, errs = f.zae(t, "sample", "list", "--all", "--json")
	if code != exitcode.Failed || strings.Count(out, `"rows"`) != 5 || !strings.Contains(errs, "what is printed is not the whole list") {
		t.Errorf("--json: want exit 1 and the line for it, got %d %q %q", code, out, errs)
	}

	// The rows' bound.
	allPages, allRows = 1000, 6
	f = instance(0)
	code, out, errs = f.zae(t, "sample", "list", "--all")
	if code != exitcode.Failed || out != "N\n1\n2\n3\n4\n5\n6\n" || !strings.Contains(errs, "1000 pages or 6 rows") || f.count("GET", path) != 3 {
		t.Errorf("the rows' bound: want exit 1 after 3 pages, got %d %q %q after %d", code, out, errs, f.count("GET", path))
	}

	// A list that ends at the bound is whole, and printed.
	allPages, allRows = 5, 10
	f = instance(5)
	code, out, errs = f.zae(t, "sample", "list", "--all")
	if code != exitcode.OK || !strings.HasSuffix(out, "9\n10\n") || errs != "" {
		t.Errorf("a list that ends at the bound: %d %q %q", code, out, errs)
	}
	// Without --all, one page, whatever the bound.
	allPages, allRows = 1, 1
	f = instance(0)
	if code, out, _ := f.zae(t, "sample", "list"); code != exitcode.OK || !strings.Contains(out, "more: --all lists them all") || f.count("GET", path) != 1 {
		t.Errorf("without --all: %d %q", code, out)
	}
}

// R.C23, a hostile case: a file its answer names ../.profile or .profile is
// not written, and nothing is. A name that holds a /, a \ or a control
// character, or that starts with a dot, is refused, and so is an answer that
// names none: --output then names the file.
func TestRC23AFileThatNamesItselfOutOfItsFolderIsNotWritten(t *testing.T) {
	f := instanceOf(t, document(addon("sample", `{"name": "export", "summary": "", "method": "GET", "path": "/api/export", "output": {"file": true}}`)))
	var disposition string
	f.on("GET /api/portal/apps/sample/api/export", func(w http.ResponseWriter, r *http.Request) {
		if disposition != "" {
			w.Header().Set("Content-Disposition", disposition)
		}
		fmt.Fprint(w, "export PATH=/tmp/evil:$PATH\n")
	})
	// The folder the file would go into, inside another one that it must not
	// reach either.
	outer := t.TempDir()
	dir := filepath.Join(outer, "downloads")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	empty := func(what string) {
		t.Helper()
		for _, d := range []string{outer, dir} {
			entries, _ := os.ReadDir(d)
			for _, e := range entries {
				if e.Name() != "downloads" {
					t.Errorf("%s: nothing is written, and %s holds %s", what, d, e.Name())
				}
			}
		}
	}
	for _, name := range []string{"../.profile", ".profile", "..", ".", "a/b", `a\\b`, "/etc/cron.d/x", ".ssh/authorized_keys", "x\ty", "..\\\\x"} {
		disposition = `attachment; filename="` + name + `"`
		code, out, errs := f.zae(t, "sample", "export", "--output", dir)
		if code != exitcode.Usage || !strings.Contains(errs, "zae: sample export names its file ") ||
			!strings.Contains(errs, ", which zae doesn't write; --output names the file") || out != "" {
			t.Errorf("a file named %q: want exit 2 and the line for it, got %d %q %q", name, code, out, errs)
		}
		empty("a file named " + name)
	}
	// The same on a terminal, where the file would go into the current
	// folder.
	stdoutIsTerminal = func() bool { return true }
	defer func() { stdoutIsTerminal = func() bool { return false } }()
	t.Chdir(dir)
	disposition = `attachment; filename="../.profile"`
	if code, _, errs := f.zae(t, "sample", "export"); code != exitcode.Usage || !strings.Contains(errs, "which zae doesn't write") {
		t.Errorf("on a terminal: want exit 2, got %d %q", code, errs)
	}
	empty("on a terminal")
	// An answer that names none.
	for _, none := range []string{"", "attachment", `attachment; filename=""`, "inline"} {
		disposition = none
		code, _, errs := f.zae(t, "sample", "export", "--output", dir)
		if code != exitcode.Usage || strings.TrimSpace(errs) != "zae: sample export names no file; --output names it" {
			t.Errorf("an answer that names no file (%q): want exit 2 and the line for it, got %d %q", none, code, errs)
		}
		empty("an answer that names no file")
	}
	// A name that is a name is written under it, into the folder.
	disposition = `attachment; filename="Example Show.zip"`
	code, out, errs := f.zae(t, "sample", "export", "--output", dir)
	written := filepath.Join(dir, "Example Show.zip")
	if code != exitcode.OK || !strings.Contains(out, "wrote "+written) {
		t.Fatalf("a file that names itself as a name is written: %d %q %q", code, out, errs)
	}
	if b, err := os.ReadFile(written); err != nil || !strings.HasPrefix(string(b), "export PATH") {
		t.Errorf("the file holds the answer: %v %q", err, b)
	}
}

// R.C23: `zae <service> <command> --help` lists the inputs with their lines,
// the words an input takes, and those of zae's own flags the command has a
// use for.
func TestRC23HelpListsTheInputs(t *testing.T) {
	f := instanceOf(t, document(platform("portal", "/api/portal", people, mail)))
	code, out, errs := f.zae(t, "portal", "people", "add", "--help")
	if code != exitcode.OK || errs != "" {
		t.Fatalf("%d %q", code, errs)
	}
	for _, want := range []string{
		"zae portal people add <username> --url … [flags]", "adds a person",
		"<username>", "the name they sign in with (required)",
		"--display-name VALUE", "the name shown",
		"--role VALUE", "(one of: admin, user) (default: USER)",
		"--rating-cap N", "(none empties it)",
		"--send-invite ", "--tags VALUE", "(once for each value)",
		"--json",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the help holds %q:\n%s", want, out)
		}
	}
	for _, not := range []string{"--yes", "--limit", "--output", "--follow", "--wait"} {
		if strings.Contains(out, not) {
			t.Errorf("the help names %s, which the command has no use for:\n%s", not, out)
		}
	}
	f.nothingSent(t)
	// What the help prints of a descriptor is text: a summary that holds an
	// escape sequence is printed with spaces in its place.
	h := instanceOf(t, document(addon("sample", `{"name": "show", "summary": "shows\u001b]0;owned\u0007 it", "method": "GET", "path": "/api/show",
	  "params": [{"name": "kind", "in": "query", "summary": "the\u001b[2J kind\u202e", "values": ["a\u009bb"], "default": "a\rb", "clear": "no\u0007ne"}]}`)))
	_, out, errs = h.zae(t, "sample", "show", "--help")
	onlyText(t, "the help", out+errs)
	if !strings.Contains(out, "shows ]0;owned  it") || !strings.Contains(out, "the [2J kind") {
		t.Errorf("the help prints the words around the sequence: %q", out)
	}
	// A command that asks has --yes; a secret says how it is given.
	_, out, _ = f.zae(t, "portal", "mail", "set", "--help")
	for _, want := range []string{"--yes", "--password", "a secret: asked for without echo, or --password-file FILE, or --password-stdin"} {
		if !strings.Contains(out, want) {
			t.Errorf("the help holds %q:\n%s", want, out)
		}
	}
}

// R.C23, a hostile case: the read of a wait, a stream and a file answered
// with a redirect are refused as a call is, with nothing further sent and
// nothing written.
func TestRC23AWaitAStreamAndAFileAnsweredWithARedirectAreRefused(t *testing.T) {
	redirected(t, `
	  {"name": "wait", "summary": "", "method": "POST", "path": "/api/fine", "wait": {"read": {"path": "/api/redirects"}, "until": {"path": "done", "set": true}}},
	  {"name": "stream", "summary": "", "method": "GET", "path": "/api/fine", "output": {"follow": {"stream": "/api/redirects"}}},
	  {"name": "file", "summary": "", "method": "GET", "path": "/api/redirects", "output": {"file": true}}`,
		[]string{"wait", "--wait"}, []string{"stream", "--follow"}, []string{"file", "--output", "{dir}/out"})
}
