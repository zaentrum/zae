package invoke

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/zaentrum/zae/internal/exitcode"
)

// Each page of a list is a call of its own: with a key where the command
// declares one, and none where it doesn't.
func TestEachPageHasAKeyOfItsOwnOnlyWhereTheCommandDeclaresKey(t *testing.T) {
	for name, c := range map[string]struct {
		route string
		keyed bool
	}{
		"sweep":  {"GET /api/portal/sweep", true},
		"browse": {"GET /api/portal/browse", false},
	} {
		t.Run(name, func(t *testing.T) {
			f := keyed(t)
			f.on(c.route, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprintf(w, `{"items": [{"n": "row %s"}], "total": 2}`, r.URL.Query().Get("offset"))
			})
			code, out, errs := f.zae(t, "portal", name, "--all")
			if code != exitcode.OK || !strings.Contains(out, "row 0") || !strings.Contains(out, "row 1") {
				t.Fatalf("%d %q %q", code, out, errs)
			}
			keys := sentKeys(f.got(), "GET")
			if len(keys) != 2 {
				t.Fatalf("two pages: %q", keys)
			}
			if c.keyed && (keys[0] == "" || keys[1] == "" || keys[0] == keys[1]) {
				t.Errorf("a key for each page: %q", keys)
			}
			if !c.keyed && (keys[0] != "" || keys[1] != "") {
				t.Errorf("no key: %q", keys)
			}
		})
	}
}

// A file's call that got no answer in time is one that got no answer: where the
// command has a key it is made once more, and said as it is.
func TestADownloadThatGotNoAnswerInTimeIsMadeOnceMore(t *testing.T) {
	// hangs leaves the first n calls without an answer until zae gives up.
	hangs := func(n int) http.HandlerFunc {
		var mu sync.Mutex
		seen := 0
		return func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			seen++
			now := seen
			mu.Unlock()
			if now <= n {
				<-r.Context().Done()
				return
			}
			fmt.Fprint(w, "the file")
		}
	}
	f := keyed(t)
	f.on("POST /api/portal/drag", hangs(1))
	to := filepath.Join(t.TempDir(), "got")
	code, out, errs := f.zae(t, "portal", "drag", "--output", to)
	calls := f.only(t, "POST /api/portal/drag", "POST /api/portal/drag")
	if got, _ := os.ReadFile(to); code != exitcode.OK || string(got) != "the file" || calls[0].key == "" || calls[0].key != calls[1].key {
		t.Errorf("%d %q %q: %q, keys %q", code, out, errs, got, sentKeys(calls, "POST"))
	}

	f = keyed(t)
	f.on("POST /api/portal/drag", hangs(2))
	code, out, errs = f.zae(t, "portal", "drag", "--output", filepath.Join(t.TempDir(), "got"))
	f.only(t, "POST /api/portal/drag", "POST /api/portal/drag")
	if code != exitcode.Undetermined || !strings.Contains(errs, "no answer within 1s") {
		t.Errorf("twice at most, and said: %d %q %q", code, out, errs)
	}
}
