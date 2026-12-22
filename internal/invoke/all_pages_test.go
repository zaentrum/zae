package invoke

import (
	"fmt"
	"strings"
	"testing"

	"github.com/zaentrum/zae/internal/exitcode"
)

// queriesOf are the queries of the calls the instance got.
func queriesOf(f *fake) string {
	var out []string
	for _, c := range f.got() {
		out = append(out, c.query)
	}
	return strings.Join(out, " ")
}

// --all asks for the largest page the command declares, whatever says where
// the list ends; where the command declares none, and where --limit is given,
// the size is as without it.
func TestAllAsksForTheLargestPageDeclared(t *testing.T) {
	// The page names neither a total nor a next: zae asks for one row more
	// than the page holds.
	const largest = `{"size": "limit", "offset": "offset", "default": 2, "max": 4}`
	for _, c := range []struct {
		name, page string
		args       []string
		want       string
	}{
		{"by offset alone", largest, []string{"--all"}, "limit=4&offset=0 limit=4&offset=3 limit=4&offset=6"},
		{"--limit beside it", largest, []string{"--all", "--limit", "3"}, "limit=4&offset=0 limit=4&offset=3 limit=4&offset=6"},
		{"without --all", largest, nil, "limit=3&offset=0"},
		{"no largest page", `{"size": "limit", "offset": "offset", "default": 3}`, []string{"--all"},
			"limit=4&offset=0 limit=4&offset=3 limit=4&offset=6"},
		{"a max above 500", `{"size": "limit", "offset": "offset", "default": 3, "max": 100000}`, []string{"--all"}, "limit=501&offset=0"},
		{"by a total", `{"size": "limit", "offset": "offset", "total": "total", "default": 2, "max": 4}`, []string{"--all"},
			"limit=4&offset=0 limit=4&offset=4"},
	} {
		f := instanceOf(t, document(platform("catalog", "/api/manage", fmt.Sprintf(titles, c.page))))
		f.on("GET /api/manage/titles", pages(7, true))
		code, out, errs := f.zae(t, "catalog", append([]string{"titles"}, c.args...)...)
		if code != exitcode.OK || errs != "" || (c.args != nil && !strings.Contains(out, "title 7")) {
			t.Errorf("%s: %d %q %q", c.name, code, out, errs)
		}
		if got := queriesOf(f); got != c.want {
			t.Errorf("%s: want the calls %q, got %q", c.name, c.want, got)
		}
	}

	// A list paged by its cursor.
	f := instanceOf(t, document(platform("catalog", "/api/manage",
		fmt.Sprintf(titles, `{"size": "limit", "cursor": "after", "next": "next", "default": 2, "max": 9}`))))
	f.answers("GET /api/manage/titles", `{"items": [{"title": "one"}], "next": null}`)
	if code, _, errs := f.zae(t, "catalog", "titles", "--all"); code != exitcode.OK || queriesOf(f) != "limit=9" {
		t.Errorf("by a cursor: %d %q after %q", code, errs, queriesOf(f))
	}
}
