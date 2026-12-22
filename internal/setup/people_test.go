package setup

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/zaentrum/zae/internal/capability"
	"github.com/zaentrum/zae/internal/exitcode"
)

// declaresPeopleAdd is a discovery document whose portal adds a person from a
// terminal (P.C17).
const declaresPeopleAdd = `{"capabilityVersion": 2, "newer": [], "services": [
  {"capabilityVersion": 2, "service": "portal", "kind": "platform", "base": "/api/portal",
   "commands": [{"name": "people add", "summary": "", "method": "POST", "path": "/people"}]}]}`

// declaresNoPeople is a platform from before P.C17.
const declaresNoPeople = `{"capabilityVersion": 2, "newer": [], "services": [
  {"capabilityVersion": 2, "service": "portal", "kind": "platform", "base": "/api/portal",
   "commands": [{"name": "backups", "summary": "", "method": "GET", "path": "/backups"}]}]}`

// peoplePortal is a set-up platform whose checklist says people of where
// accounts are made, and whose discovery answers discovery, or 404 when it is
// "". It answers what the checklist said, byte for byte.
func peoplePortal(t *testing.T, people, discovery string) (string, *httptest.Server) {
	t.Helper()
	b, err := json.Marshal(setUp())
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	doc["people"] = json.RawMessage(people)
	answer, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	p, srv := newPortal(t, setUp())
	p.answer = string(answer)
	inner := srv.Config.Handler
	outer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == capability.Path && discovery != "" {
			io.WriteString(w, discovery)
			return
		}
		inner.ServeHTTP(w, r)
	}))
	t.Cleanup(outer.Close)
	return p.answer, outer
}

// peopleLines are the people step's lines of the checklist.
func peopleLines(t *testing.T, out string) string {
	t.Helper()
	_, after, ok := strings.Cut(out, "\n  people ")
	if !ok {
		t.Fatalf("no people step:\n%s", out)
	}
	step, _, ok := strings.Cut(after, "\n  marked done")
	if !ok {
		t.Fatalf("no step after people:\n%s", out)
	}
	return "  people " + step + "\n"
}

// I.C23: zae setup says where people get their accounts, by the identity
// mode, and names the command that adds one only where the platform declares
// it.
func TestIC23SetupSaysWherePeopleGetTheirAccounts(t *testing.T) {
	const (
		head    = "  people       manual — "
		under   = "               "
		bundled = head + "everyone who uses the server gets an account of their own on the people page, and a child a rating cap; they choose their password with an invite link\n"
		outside = head + "people sign in with your identity provider: add them and give them roles there\n"
	)
	for _, c := range []struct {
		name, people, discovery, want string
	}{
		{"bundled", `{"state": "info", "mode": "bundled"}`, declaresPeopleAdd,
			bundled + under + "next: zae portal people add <username> --url {url}\n"},
		{"bundled, a platform without the command", `{"state": "info", "mode": "bundled"}`, declaresNoPeople, bundled},
		{"bundled, no discovery", `{"state": "info", "mode": "bundled"}`, "", bundled},
		{"external", `{"state": "info", "mode": "external", "manageUrl": "https://sso.example.org/admin/household/console/"}`, declaresPeopleAdd,
			outside + under + "open: https://sso.example.org/admin/household/console/\n"},
		{"external, no address", `{"state": "info", "mode": "external"}`, declaresPeopleAdd, outside},
		{"unavailable", `{"state": "info", "mode": "unavailable", "note": "The People page is not set up: it needs Secret zaentrum-people.\u001b[2J"}`, declaresPeopleAdd,
			head + "The People page is not set up: it needs Secret zaentrum-people.?[2J\n"},
		// A portal-api that names no mode: what zae said before.
		{"no mode", `{"state": "info"}`, declaresPeopleAdd,
			head + "accounts for the people who use this server are made in the identity provider's admin console; nothing here checks them\n" +
				under + "read: " + docs + "#the-admin-console\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			answer, srv := peoplePortal(t, c.people, c.discovery)
			code, out, errs := run(t, "--url", srv.URL)
			if code != exitcode.OK || errs != "" {
				t.Fatalf("want 0, got %d %q\n%s", code, errs, out)
			}
			want := strings.ReplaceAll(c.want, "{url}", srv.URL)
			if got := peopleLines(t, out); got != want {
				t.Errorf("want\n%s\ngot\n%s", want, got)
			}
			// --json is the portal's own document, as it was.
			code, out, errs = run(t, "--url", srv.URL, "--json")
			if code != exitcode.OK || errs != "" || out != answer+"\n" {
				t.Errorf("--json: %d %q\n%s", code, errs, out)
			}
		})
	}
}
