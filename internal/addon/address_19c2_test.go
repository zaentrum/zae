package addon

import (
	"strings"
	"testing"

	"github.com/zaentrum/zae/internal/exitcode"
)

// What an addon that takes requests adds to the apps, as the portal's check
// lists it in chapter 19's words.
var (
	requestsFind = fakeAdd{key: "find", slot: "search.group", where: "a group in search", title: "not in the library",
		handed: []string{"the words people type in search", "who the person is"}}
	requestsLike = fakeAdd{key: "like", slot: "title.section", where: "a section on a title's page", title: "like this, not in the library",
		handed: []string{"the title a person has open", "who the person is"}}
	requestsTitle = fakeAdd{key: "title", slot: "detail", where: "a page for one thing", handed: []string{"who the person is"}}
)

// serveRequests makes the sample addon's address serve a manifest that adds
// these to the apps.
func serveRequests(f *fakeAddresses, adds ...fakeAdd) {
	m := f.serves["http://sample-addon"]
	m.adds = adds
	f.serves["http://sample-addon"] = m
}

// 19.C2, 19.4.3: zae addon add's plan lists each contribution — where it
// goes, its title, and what the addon is handed for it — in the Words, before
// the question; answering yes approves what it listed.
func TestRC19C2AddsPlanListsWhatTheAddonAddsAndAnsweringYesApprovesIt(t *testing.T) {
	f, srv := newAddresses(t)
	serveRequests(f, requestsFind, requestsLike, requestsTitle)
	code, out, errs := run(t, "y\n", true, "add", "http://sample-addon", "--url", srv.URL)
	if code != exitcode.OK {
		t.Fatalf("want 0, got %d\n%s\n%s", code, out, errs)
	}
	for _, re := range []string{
		`^  adds to the apps$`,
		`^    a group in search\s+not in the library\s+the words people type in search \x{00b7} who the person is$`,
		`^    a section on a title's page\s+like this, not in the library\s+the title a person has open \x{00b7} who the person is$`,
		`^    a page for one thing\s+-\s+who the person is$`,
	} {
		if !regexpLine(out, re) {
			t.Errorf("the plan lacks a line like %s:\n%s", re, out)
		}
	}
	if strings.Index(out, "adds to the apps") > strings.Index(out, "[y/N]") {
		t.Errorf("what it adds to the apps is shown before the question:\n%s", out)
	}
	if strings.Contains(out, "waits for your approval") {
		t.Errorf("answering yes approves it: nothing is said to wait:\n%s", out)
	}
	if b := f.body(post, 0); b["approveContributions"] != nil {
		t.Errorf("the check approves nothing: %v", b)
	}
	if b := f.body(post, 1); b["approveContributions"] != true {
		t.Errorf("answering yes approves what the plan listed: %v", b)
	}
}

// 19.C2: a scripted add, --yes, installs the addon and leaves what it adds to
// the apps waiting, and says so; with --approve-contributions it approves it,
// as the portal's approveContributions does.
func TestRC19C2AScriptedAddApprovesOnlyWithApproveContributions(t *testing.T) {
	f, srv := newAddresses(t)
	serveRequests(f, requestsFind, requestsLike)
	code, out, errs := run(t, "", false, "add", "http://sample-addon", "--url", srv.URL, "--yes")
	if code != exitcode.OK || f.installs != 1 {
		t.Fatalf("a scripted add installs: want 0, got %d\n%s\n%s", code, out, errs)
	}
	if b := f.body(post, 1); b["approveContributions"] != nil {
		t.Errorf("--yes alone approves nothing: %v", b)
	}
	if !regexpLine(out, `^    a group in search\s+not in the library\s+.+who the person is\s+waits for your approval$`) {
		t.Errorf("the plan says what will wait:\n%s", out)
	}
	after := out[strings.Index(out, "installed sample"):]
	for _, re := range []string{`^  waits for your approval$`, `^    a group in search\s+not in the library$`, `^    a section on a title's page\s+like this, not in the library$`} {
		if !regexpLine(after, re) {
			t.Errorf("after the install, it says what waits (%s):\n%s", re, after)
		}
	}

	f2, srv2 := newAddresses(t)
	serveRequests(f2, requestsFind, requestsLike)
	code, out, errs = run(t, "", false, "add", "http://sample-addon", "--url", srv2.URL, "--yes", "--approve-contributions")
	if code != exitcode.OK || f2.body(post, 1)["approveContributions"] != true {
		t.Fatalf("--yes --approve-contributions approves: %d %v\n%s", code, f2.bodies[post], errs)
	}
	if strings.Contains(out, "waits for your approval") {
		t.Errorf("approved, nothing waits:\n%s", out)
	}

	// An addon that adds nothing to the apps is installed as before.
	f3, srv3 := newAddresses(t)
	if code, _, _ := run(t, "y\n", true, "add", "http://sample-addon", "--url", srv3.URL); code != exitcode.OK || mustJSON(t, f3.body(post, 1)) != `{"proxyUrl":"http://sample-addon"}` {
		t.Errorf("nothing listed, nothing approved: %d %v", code, f3.bodies[post])
	}
}

// 19.C2: zae addon refresh approves nothing. Its plan says what will wait —
// what is new, moved or handed more — and what was approved stays; after it,
// zae says what waits.
func TestRC19C2ARefreshApprovesNothingAndSaysWhatWaits(t *testing.T) {
	f, srv := newAddresses(t)
	serveRequests(f, requestsFind)
	if code, out, errs := run(t, "y\n", true, "add", "http://sample-addon", "--url", srv.URL); code != exitcode.OK {
		t.Fatalf("add: %d\n%s\n%s", code, out, errs)
	}
	f.forget()
	serveRequests(f, requestsFind, requestsLike)
	code, out, errs := run(t, "y\n", true, "refresh", "sample", "--url", srv.URL)
	if code != exitcode.OK {
		t.Fatalf("refresh: %d\n%s\n%s", code, out, errs)
	}
	// The add's check and install were the first two calls.
	if b := f.body(post, 3); b["approveContributions"] != nil {
		t.Errorf("a refresh approves nothing, though it is answered yes: %v", b)
	}
	plan := out[:strings.Index(out, "[y/N]")]
	if !regexpLine(plan, `^    a section on a title's page\s+like this, not in the library\s+.+\s+waits for your approval$`) ||
		regexpLine(plan, `^    a group in search.*waits for your approval$`) {
		t.Errorf("the plan says that what is new will wait, and what was approved will not:\n%s", plan)
	}
	after := out[strings.Index(out, "refreshed sample"):]
	if !regexpLine(after, `^    a section on a title's page\s+like this, not in the library$`) || strings.Contains(after, "a group in search") {
		t.Errorf("after the refresh, it says what waits, and only that:\n%s", after)
	}
}

// 19.C2: a section of a schema the platform doesn't know is set aside, and
// the plan says so in the Words; --approve-contributions is for an addon's
// address, as a chart's plan holds no manifest.
func TestRC19C2ThePlanSaysWhatIsSetAsideAndAChartTakesNoApproval(t *testing.T) {
	f, srv := newAddresses(t)
	m := f.serves["http://sample-addon"]
	m.note = "This platform doesn't know what this addon adds to the apps: nothing is added."
	f.serves["http://sample-addon"] = m
	_, out, _ := run(t, "", false, "add", "http://sample-addon", "--url", srv.URL, "--dry-run")
	if !regexpLine(out, `^  adds to the apps  This platform doesn't know what this addon adds to the apps: nothing is added\.$`) {
		t.Errorf("the plan says the section was set aside:\n%s", out)
	}
	f.forget()
	code, _, errs := run(t, "", false, "add", "oci://ghcr.io/example/charts/example:1.2.0", "--approve-contributions", "--url", srv.URL, "--yes")
	if code != exitcode.Usage || !strings.Contains(errs, "a chart's plan holds no manifest") || len(f.calls) != 0 {
		t.Errorf("a chart with --approve-contributions: want 2 and no call, got %d %q %v", code, errs, f.calls)
	}
}

// 19.C2: answering yes approves what the plan listed, naming the manifest the
// check read; where the addon changed since, the portal refuses the install,
// and zae says so in its words, exits 1, and nothing is installed or approved.
func TestRC19C2AnApprovalNamesTheManifestThePlanListed(t *testing.T) {
	f, srv := newAddresses(t)
	serveRequests(f, requestsFind)
	code, out, errs := run(t, "y\n", true, "add", "http://sample-addon", "--url", srv.URL, "--dry-run", "--json")
	if code != exitcode.OK || !strings.Contains(out, `"manifestSha256":"`) {
		t.Fatalf("the check answers the hash of the manifest it read: %d %s %s", code, out, errs)
	}
	f.forget()
	if code, _, errs := run(t, "y\n", true, "add", "http://sample-addon", "--url", srv.URL); code != exitcode.OK {
		t.Fatalf("add: %d %s", code, errs)
	}
	check, install := f.body(post, 1), f.body(post, 2)
	if check["manifestSha256"] != nil || install["approveContributions"] != true || install["manifestSha256"] == "" || install["manifestSha256"] == nil {
		t.Fatalf("the install names the hash the check answered: check %v, install %v", check, install)
	}

	// The addon changes between the plan and the answer.
	f2, srv2 := newAddresses(t)
	serveRequests(f2, requestsFind)
	f2.afterCheck = func() { serveRequests(f2, requestsFind, requestsLike) }
	code, out, errs = run(t, "y\n", true, "add", "http://sample-addon", "--url", srv2.URL)
	if code != exitcode.Failed || !strings.Contains(errs, "the addon changed since the check") || f2.installs != 0 || f2.addons["sample"] != nil {
		t.Fatalf("an addon that changed since the plan: want 1 with the portal's words and nothing installed, got %d\n%s\n%s", code, out, errs)
	}
}

// 19.C2: the plan writes "admins only" beside a contribution only the admins
// are answered, so the role an admin approves is one they were shown; and so
// does the list of what waits.
func TestRC19C2ThePlanSaysWhatIsForTheAdminsOnly(t *testing.T) {
	f, srv := newAddresses(t)
	asked := fakeAdd{key: "asked", slot: "title.section", where: "a section on a title's page", title: "who asked", role: "admin",
		handed: []string{"the title a person has open", "who the person is"}}
	serveRequests(f, requestsFind, asked)
	code, out, errs := run(t, "", false, "add", "http://sample-addon", "--url", srv.URL, "--yes")
	if code != exitcode.OK {
		t.Fatalf("add: %d %s", code, errs)
	}
	plan := out[:strings.Index(out, "installed sample")]
	if !regexpLine(plan, `^    a section on a title's page\s+who asked\s+the title a person has open \x{00b7} who the person is\s+admins only\s+waits for your approval$`) ||
		regexpLine(plan, `^    a group in search.*admins only`) {
		t.Errorf("the plan says what is for the admins only, and only that:\n%s", plan)
	}
	after := out[strings.Index(out, "installed sample"):]
	if !regexpLine(after, `^    a section on a title's page\s+who asked\s+admins only$`) {
		t.Errorf("what waits says it too:\n%s", after)
	}
}
