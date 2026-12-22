package setup

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/zaentrum/zae/internal/capability"
	"github.com/zaentrum/zae/internal/exitcode"
)

// declaresBackups is a discovery document whose portal offers backups.
const declaresBackups = `{"capabilityVersion": 2, "newer": [], "services": [
  {"capabilityVersion": 2, "service": "portal", "kind": "platform", "base": "/api/portal",
   "commands": [{"name": "backups", "summary": "", "method": "GET", "path": "/backups"}]}]}`

// backupPortal is a set-up platform whose discovery answers discovery, and
// whose GET /backups answers backups with status.
func backupPortal(t *testing.T, discovery string, status int, backups string) (*fakePortal, *httptest.Server) {
	p, srv := newPortal(t, setUp())
	inner := srv.Config.Handler
	outer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case capability.Path:
			io.WriteString(w, discovery)
		case "/api/portal/backups":
			p.mu.Lock()
			p.calls = append(p.calls, r.Method+" "+r.URL.Path)
			p.mu.Unlock()
			w.WriteHeader(status)
			io.WriteString(w, backups)
		default:
			inner.ServeHTTP(w, r)
		}
	}))
	t.Cleanup(outer.Close)
	return p, outer
}

// ending is what follows the checklist's last step.
func ending(t *testing.T, out string) string {
	t.Helper()
	_, after, ok := strings.Cut(out, "\n  marked done  no — the launchpad shows this checklist to admins until it is\n")
	if !ok {
		t.Fatalf("no last step:\n%s", out)
	}
	_, after, _ = strings.Cut(after, "\n")
	return after
}

func question(base string) string {
	return "  moving from another machine? zae backup restore --url " + base +
		" lists the backups on its claim, and zae backup restore <name> --url " + base + " restores one\n"
}

// R.C16: under the last step, how many backups there are, when the last was
// made, and the line that names zae backup restore. Only whole sets count; a
// set without a time is dated by its name.
func TestRC16SetupEndsWithTheBackupsFound(t *testing.T) {
	p, srv := backupPortal(t, declaresBackups, http.StatusOK, `{"available": true, "backups": [
	  {"name": "2026-10-01T00-00-00Z", "madeAt": "2026-10-01T00:00:00Z", "whole": true},
	  {"name": "2026-10-03T00-00-00Z", "whole": true},
	  {"name": "2026-10-02T00-00-00Z", "madeAt": "2026-10-02T00:00:00Z", "whole": true},
	  {"name": "2026-10-04T00-00-00Z", "madeAt": "2026-10-04T00:00:00Z", "whole": false}]}`)
	want := "  backups      3\n  last backup  2026-10-03 00:00 UTC\n" + question(srv.URL)
	// Without a terminal and on one, the same: nothing is asked.
	for _, terminal := range []bool{false, true} {
		code, out, errs := runWith(t, "y\n", terminal, "--url", srv.URL)
		if code != exitcode.OK || errs != "" || ending(t, out) != want {
			t.Errorf("terminal %v: %d %q\n%s", terminal, code, errs, out)
		}
	}
	if w := p.writes(); len(w) != 0 {
		t.Errorf("zae setup restores nothing and writes nothing: %v", w)
	}
}

// R.C16: the portal lists its newest 30 sets and names no total, so where it
// lists that many the count is of at least as many.
func TestRC16SetupCountsAFullListAsAtLeast(t *testing.T) {
	for _, c := range []struct {
		listed, incomplete int
		want               string
	}{{29, 0, "29"}, {30, 0, "30+"}, {30, 1, "29+"}} {
		var sets []string
		for i := 0; i < c.listed; i++ {
			sets = append(sets, fmt.Sprintf(`{"name": "set %d", "madeAt": "2026-09-01T00:%02d:00Z", "whole": %t}`, i, i, i >= c.incomplete))
		}
		_, srv := backupPortal(t, declaresBackups, http.StatusOK, `{"available": true, "backups": [`+strings.Join(sets, ",")+`]}`)
		code, out, errs := run(t, "--url", srv.URL)
		if code != exitcode.OK || !strings.Contains(ending(t, out), "  backups      "+c.want+"\n") {
			t.Errorf("%d listed, %d incomplete: want %s, got %d %q\n%s", c.listed, c.incomplete, c.want, code, errs, out)
		}
	}
}

// R.C16: a platform that names its last backup and lists none, the claim not
// read yet, has an unknown number of them, not 0.
func TestRC16SetupDoesNotCountWhatIsNotListed(t *testing.T) {
	_, srv := backupPortal(t, declaresBackups, http.StatusOK,
		`{"available": true, "backups": [], "last": {"name": "2026-10-03T00-00-00Z", "at": "2026-10-03T00:00:00Z"}}`)
	code, out, errs := run(t, "--url", srv.URL)
	want := "  backups      unknown\n  last backup  2026-10-03 00:00 UTC\n" + question(srv.URL)
	if code != exitcode.OK || errs != "" || ending(t, out) != want {
		t.Errorf("%d %q\n%s", code, errs, out)
	}
}

// R.C16: where none is found, it says so and goes on.
func TestRC16SetupSaysWhereThereIsNoBackup(t *testing.T) {
	_, srv := backupPortal(t, declaresBackups, http.StatusOK, `{"available": true, "backups": []}`)
	code, out, errs := run(t, "--url", srv.URL)
	if code != exitcode.OK || errs != "" || ending(t, out) != "  backups      0\n"+question(srv.URL) {
		t.Errorf("%d %q\n%s", code, errs, out)
	}
}

// R.C16: backups that could not be read are unknown, and a platform that has
// none of its own gets no count; neither fails the checklist.
func TestRC16SetupGoesOnWhereTheBackupsCannotBeRead(t *testing.T) {
	for _, c := range []struct {
		name   string
		status int
		body   string
		want   string
	}{
		{"an error", http.StatusInternalServerError, "no", "  backups      unknown\n"},
		{"not the backups", http.StatusOK, `{}`, "  backups      unknown\n"},
		{"not the operator's", http.StatusOK, `{"available": false, "reason": "external-databases"}`, ""},
	} {
		_, srv := backupPortal(t, declaresBackups, c.status, c.body)
		code, out, errs := run(t, "--url", srv.URL)
		if code != exitcode.OK || errs != "" || ending(t, out) != c.want+question(srv.URL) {
			t.Errorf("%s: %d %q\n%s", c.name, code, errs, out)
		}
	}
}

// R.C16: the line is printed only where discovery declares portal.backups;
// --json is the portal's checklist and nothing else.
func TestRC16SetupNamesNoCommandThePlatformDoesNotDeclare(t *testing.T) {
	for name, discovery := range map[string]string{
		"no backups command": `{"capabilityVersion": 2, "newer": [], "services": []}`,
		"no discovery":       `not a document`,
	} {
		p, srv := backupPortal(t, discovery, http.StatusOK, `{"available": true, "backups": []}`)
		code, out, errs := run(t, "--url", srv.URL)
		if code != exitcode.OK || errs != "" || ending(t, out) != "" || p.called("GET /api/portal/backups") != 0 {
			t.Errorf("%s: %d %q\n%s", name, code, errs, out)
		}
	}
	p, srv := backupPortal(t, declaresBackups, http.StatusOK, `{"available": true, "backups": []}`)
	code, out, _ := run(t, "--url", srv.URL, "--json")
	if code != exitcode.OK || strings.Contains(out, "moving from") || p.called("GET /api/portal/backups") != 0 {
		t.Errorf("--json: %d\n%s", code, out)
	}
}
