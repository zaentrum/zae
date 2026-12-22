package invoke

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/zaentrum/zae/internal/exitcode"
)

// A list cut at the bound, of a page that names a total: the rows it has are
// printed with the count of all, the note goes to stderr, exit 1, and nothing
// says that --all lists them all.
func TestAListCutAtTheBoundSaysHowManyOfAllItHas(t *testing.T) {
	wasPages := allPages
	t.Cleanup(func() { allPages = wasPages })
	allPages = 2
	f := instanceOf(t, document(platform("catalog", "/api/manage",
		fmt.Sprintf(titles, `{"size": "limit", "offset": "offset", "total": "total", "default": 2}`))))
	f.on("GET /api/manage/titles", pages(7, true))
	code, out, errs := f.zae(t, "catalog", "titles", "--all")
	if code != exitcode.Failed || out != "TITLE\ntitle 1\ntitle 2\ntitle 3\ntitle 4\n4 of 7\n" ||
		!strings.Contains(errs, "what is printed is not the whole list") {
		t.Errorf("%d %q %q", code, out, errs)
	}
}

// A list cut at the bound is not followed: what it has is printed and the
// command ends.
func TestAListCutAtTheBoundIsNotFollowed(t *testing.T) {
	wasPages := allPages
	t.Cleanup(func() { allPages = wasPages })
	allPages = 1
	f := instanceOf(t, document(addon("sample", `
	  {"name": "list", "summary": "", "method": "GET", "path": "/api/list", "params": [{"name": "c", "in": "query"}],
	   "page": {"cursor": "c", "next": "next"},
	   "output": {"items": "rows", "columns": [{"heading": "n", "path": "n"}], "follow": {"stream": "/api/events", "key": "n"}}}`)))
	const events = "/api/portal/apps/sample/api/events"
	f.answers("GET /api/portal/apps/sample/api/list", `{"rows": [{"n": 1}], "next": "c1"}`)
	f.on("GET "+events, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNotFound) })
	code, out, errs := f.zae(t, "sample", "list", "--all", "--follow")
	if code != exitcode.Failed || out != "N\n1\n" || f.count("GET", events) != 0 {
		t.Errorf("%d %q %q, the stream asked %d times", code, out, errs, f.count("GET", events))
	}
}
