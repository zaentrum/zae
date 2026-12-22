package invoke

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/zaentrum/zae/internal/exitcode"
)

// clamped holds n titles, takes most rows at the most and answers instead
// where it is asked for none or for more.
func clamped(n, most, instead int) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var limit, offset int
		fmt.Sscan(r.URL.Query().Get("limit"), &limit)
		fmt.Sscan(r.URL.Query().Get("offset"), &offset)
		if limit <= 0 || limit > most {
			limit = instead
		}
		var items []string
		for i := offset; i < n && i < offset+limit; i++ {
			items = append(items, fmt.Sprintf(`{"title": "title %d"}`, i+1))
		}
		fmt.Fprintf(w, `{"items": [%s]}`, strings.Join(items, ","))
	}
}

// A service that takes no more than the max its command declares loses no row
// under --all: where one row more says whether the list goes on, that row is
// inside the max. A page without a size input is the service's own, and --all
// reads it as ever.
func TestAllLosesNoRowOfAServiceThatKeepsToItsMax(t *testing.T) {
	for _, c := range []struct {
		name, page string
		serve      http.HandlerFunc
		rows       int
	}{
		{"past the max it answers the max", `{"size": "limit", "offset": "offset", "default": 3, "max": 5}`, clamped(12, 5, 5), 12},
		{"past the max it answers less", `{"size": "limit", "offset": "offset", "default": 3, "max": 5}`, clamped(12, 5, 2), 12},
		{"the default is the max", `{"size": "limit", "offset": "offset", "default": 5, "max": 5}`, clamped(12, 5, 5), 12},
		{"a max of 500", `{"size": "limit", "offset": "offset", "max": 500}`, clamped(1200, 500, 50), 1200},
		{"no size input", `{"offset": "offset", "default": 9, "max": 25}`, clamped(25, 0, 10), 25},
	} {
		f := instanceOf(t, document(platform("catalog", "/api/manage", fmt.Sprintf(titles, c.page))))
		f.on("GET /api/manage/titles", c.serve)
		code, out, errs := f.zae(t, "catalog", "titles", "--all")
		if got := strings.Count(out, "\ntitle "); code != exitcode.OK || errs != "" || got != c.rows {
			t.Errorf("%s: exit %d, %d of %d rows, stderr %q", c.name, code, got, c.rows, errs)
		}
	}
}
