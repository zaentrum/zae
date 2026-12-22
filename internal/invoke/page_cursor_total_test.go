package invoke

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/zaentrum/zae/internal/exitcode"
)

// A page may name both a total and a next cursor: --all follows the cursor,
// and the closing line counts what is printed of the total.
func TestAllFollowsTheCursorOfAPageWithATotal(t *testing.T) {
	f := instanceOf(t, document(platform("catalog", "/api/manage",
		fmt.Sprintf(titles, `{"size": "limit", "cursor": "after", "next": "next", "total": "total", "default": 2}`))))
	f.on("GET /api/manage/titles", func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("after") {
		case "":
			fmt.Fprint(w, `{"items": [{"title": "one"}, {"title": "two"}], "next": "c1", "total": 3}`)
		default:
			fmt.Fprint(w, `{"items": [{"title": "three"}], "next": null, "total": 3}`)
		}
	})

	code, out, errs := f.zae(t, "catalog", "titles")
	if code != exitcode.OK || out != "TITLE\none\ntwo\n2 of 3\n" {
		t.Errorf("one page: %d %q %q", code, out, errs)
	}
	before := len(f.got())
	code, out, errs = f.zae(t, "catalog", "titles", "--all")
	if code != exitcode.OK || out != "TITLE\none\ntwo\nthree\n3 of 3\n" {
		t.Errorf("--all: %d %q %q", code, out, errs)
	}
	if calls := f.got()[before:]; len(calls) != 2 || calls[1].query != "after=c1&limit=2" {
		t.Errorf("the second page carries the cursor: %v", calls)
	}
}

// The cursor says where the list ends, whatever the total counts: no call is
// made for a next page that has no cursor.
func TestAllStopsWhereTheCursorEndsBeforeTheTotal(t *testing.T) {
	f := instanceOf(t, document(platform("catalog", "/api/manage",
		fmt.Sprintf(titles, `{"size": "limit", "cursor": "after", "next": "next", "total": "total", "default": 2}`))))
	f.answers("GET /api/manage/titles", `{"items": [{"title": "one"}], "next": null, "total": 9}`)
	code, out, errs := f.zae(t, "catalog", "titles", "--all")
	if code != exitcode.OK || out != "TITLE\none\n1 of 9\n" || len(f.got()) != 1 {
		t.Errorf("--all: %d %q %q after %d calls", code, out, errs, len(f.got()))
	}
}
