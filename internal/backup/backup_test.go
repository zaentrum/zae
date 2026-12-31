package backup

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zaentrum/zae/internal/capability"
	"github.com/zaentrum/zae/internal/creds"
	"github.com/zaentrum/zae/internal/exitcode"
	"github.com/zaentrum/zae/internal/instance"
)

const (
	platformName = "media.example.org"
	wholeSet     = "2026-12-20T00-00-00Z"
)

// reply is one answer of the fake portal; status 0 breaks the connection.
type reply struct {
	status int
	body   string
}

// fake is portal-api's backup routes and the identity provider beside them.
type fake struct {
	mu   sync.Mutex
	url  string
	view map[string]any
	// after are the answers to the GETs that follow a POST, the last one
	// repeated.
	after  []reply
	posted []string // "path body" of every POST
	gets   int
	// post answers a POST instead of 202.
	post *reply
	// route false is a portal-api without the routes.
	route bool
	// automations answers the list of automations, nil a portal-api without
	// the route; offers answers capability discovery. asked are the two, in
	// the order they were asked, each with the bearer it came with.
	automations *reply
	offers      reply
	asked       []string

	// refresh answers the issuer's token endpoint, discovery its metadata;
	// nil is an issuer that renews. The last of each list is repeated.
	refresh   []reply
	discovery []reply
	renewals  int
	// lifetime is how long a renewed access token lasts, in seconds; 0 is 300.
	lifetime int
}

func newFake(t *testing.T) *fake {
	f := &fake{route: true, view: map[string]any{
		"available": true, "platform": platformName, "version": "v0.6.0",
		"enabled": true, "schedule": "@daily", "retention": 7, "state": "ok",
		"claim": map[string]any{"name": "backups", "freeBytes": 12_300_000_000, "request": "old"},
		"last":  map[string]any{"name": wholeSet, "at": "2026-12-20T00:00:40Z"},
		"backups": []any{
			aSet("2026-12-19T00-00-00Z", "v0.7.0", true, true, "newer"),
			aSet(wholeSet, "v0.6.0", true, true, "yes"),
			aSet("2026-12-18T00-00-00Z", "", true, false, "not-comparable"),
			aSet("2026-12-17T00-00-00Z", "v0.6.0", false, true, "incomplete"),
		},
		"restore": map[string]any{"request": "earlier", "result": "Failed", "message": "an earlier one"},
	}}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	f.url = srv.URL

	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv(instance.TokenEnv, "")
	every, reading, readFor, refused := restoreEvery, readingEvery, readingFor, refusedFor
	restoreEvery, readingEvery = time.Millisecond, time.Millisecond
	zone, clock := local, now
	local = func() *time.Location { return time.UTC }
	t.Cleanup(func() {
		restoreEvery, readingEvery, readingFor, refusedFor = every, reading, readFor, refused
		local, now = zone, clock
	})
	return f
}

func aSet(name, version string, whole, own bool, restorable string) map[string]any {
	return map[string]any{"name": name, "madeAt": name[:10] + "T00:00:00Z", "bytes": 4_200_000,
		"version": version, "whole": whole, "own": own, "restorable": restorable}
}

// signIn stores a session whose access token lasts for d.
func (f *fake) signIn(t *testing.T, d time.Duration) {
	t.Helper()
	if err := creds.Put(f.url, creds.Entry{Issuer: f.url + "/realm", ClientID: "zae",
		AccessToken: "first", RefreshToken: "r", Expiry: time.Now().Add(d)}); err != nil {
		t.Fatal(err)
	}
}

func next(list *[]reply) reply {
	r := (*list)[0]
	if len(*list) > 1 {
		*list = (*list)[1:]
	}
	return r
}

func send(w http.ResponseWriter, r reply) {
	if r.status == 0 {
		panic(http.ErrAbortHandler)
	}
	w.WriteHeader(r.status)
	io.WriteString(w, r.body)
}

func (f *fake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case r.URL.Path == "/realm/.well-known/openid-configuration":
		if f.discovery != nil {
			if a := next(&f.discovery); a.status != 200 {
				send(w, a)
				return
			}
		}
		send(w, reply{200, `{"token_endpoint":"` + f.url + `/realm/token","device_authorization_endpoint":"` + f.url + `/realm/device"}`})
	case r.URL.Path == "/realm/token":
		f.renewals++
		if f.refresh != nil {
			if a := next(&f.refresh); a.status != 200 {
				send(w, a)
				return
			}
		}
		lifetime := 300
		if f.lifetime != 0 {
			lifetime = f.lifetime
		}
		send(w, reply{200, `{"access_token":"renewed","refresh_token":"r","expires_in":` + strconv.Itoa(lifetime) + `}`})
	case r.URL.Path == automationsPath && r.Method == http.MethodGet:
		f.asked = append(f.asked, "automations "+r.Header.Get("Authorization"))
		if f.automations == nil {
			http.NotFound(w, r)
			return
		}
		send(w, *f.automations)
	case r.URL.Path == capability.Path:
		f.asked = append(f.asked, "discovery")
		send(w, f.offers)
	case !f.route:
		http.NotFound(w, r)
	case r.Method == http.MethodGet && r.URL.Path == backupsPath:
		f.gets++
		if len(f.posted) > 0 && len(f.after) > 0 {
			send(w, next(&f.after))
			return
		}
		send(w, f.answer(nil))
	case r.Method == http.MethodPost:
		body, _ := io.ReadAll(r.Body)
		f.posted = append(f.posted, strings.TrimSpace(r.URL.Path+" "+string(body)))
		if f.post != nil {
			send(w, *f.post)
			return
		}
		send(w, reply{202, `{"request":"mine"}`})
	default:
		http.NotFound(w, r)
	}
}

// answer is the view with the changes given.
func (f *fake) answer(change map[string]any) reply {
	out := map[string]any{}
	for k, v := range f.view {
		out[k] = v
	}
	for k, v := range change {
		out[k] = v
	}
	b, err := json.Marshal(out)
	if err != nil {
		panic(err)
	}
	return reply{200, string(b)}
}

func (f *fake) restored(request, result, message string) reply {
	return f.answer(map[string]any{"restore": map[string]any{"request": request, "result": result, "message": message}})
}

var (
	broken   = reply{}
	gateway  = reply{503, "<html>Application is not available</html>"}
	noRoute  = reply{404, "404 page not found\n"}
	refusing = reply{401, "unauthorized\n"}
	page     = reply{200, "<html>maintenance</html>"}
)

// run runs zae backup against the fake, typing input at a terminal.
func (f *fake) run(input string, terminal bool, args ...string) (code int, out, errs string) {
	var o, e bytes.Buffer
	oldOut, oldErr, oldIn, oldAsk := stdout, stderr, stdin, canAsk
	stdout, stderr, stdin = &o, &e, strings.NewReader(input)
	canAsk = func() bool { return terminal }
	defer func() { stdout, stderr, stdin, canAsk = oldOut, oldErr, oldIn, oldAsk }()
	code = Run(append(args, "--url", f.url))
	return code, o.String(), e.String()
}

func want(t *testing.T, code, wantCode int, text string, parts ...string) {
	t.Helper()
	if code != wantCode {
		t.Errorf("exit %d, want %d\n%s", code, wantCode, text)
	}
	for _, p := range parts {
		if !strings.Contains(text, p) {
			t.Errorf("missing %q in\n%s", p, text)
		}
	}
}

func TestRestoreTypedNameIsFollowedWhileThePlatformIsAway(t *testing.T) {
	f := newFake(t)
	f.signIn(t, time.Hour)
	f.after = []reply{
		f.restored("earlier", "Failed", "an earlier one"),
		f.restored("mine", "Stopping", "restoring: stopping the database's clients"),
		broken, gateway, noRoute, page, {502, ""}, {200, `{"status":"UP"}`},
		f.restored("mine", "Running", "a job restores it"),
		f.restored("mine", "Succeeded", "restored"),
	}
	code, out, errs := f.run(platformName+"\n", true, "restore", wholeSet, "--wait")
	want(t, code, exitcode.OK, out+errs,
		"This restores "+wholeSet+" into "+platformName+". The platform goes down for a few minutes. Everything written since 20 December 2026, 00:00 is lost. The library's files are not set back.",
		"Type the platform's name to go on: ", "the restore was asked for", "restored from "+wholeSet)
	if n := strings.Count(out, downLine); n != 1 {
		t.Errorf("the line of a platform that is down was printed %d times", n)
	}
	if got := f.posted; len(got) != 1 || got[0] != backupsPath+"/"+wholeSet+`/restore {"anyVersion":false,"confirm":"`+platformName+`"}` {
		t.Errorf("posted %q", got)
	}
}

func TestNothingIsRestoredWithoutThePlatformsName(t *testing.T) {
	for _, typed := range []string{"", "\n", "media\n", "Media.example.org\n", " " + platformName + "\n", platformName + " \n", "yes\n"} {
		f := newFake(t)
		f.signIn(t, time.Hour)
		code, out, errs := f.run(typed, true, "restore", wholeSet)
		want(t, code, exitcode.Failed, out+errs, "nothing changed")
		if len(f.posted) != 0 {
			t.Errorf("typed %q: posted %q", typed, f.posted)
		}
	}
}

func TestAScriptRestoresWithYesAlone(t *testing.T) {
	f := newFake(t)
	f.signIn(t, time.Hour)
	code, out, errs := f.run("", false, "restore", wholeSet)
	want(t, code, exitcode.Usage, out+errs, "--yes")
	if f.gets != 0 || len(f.posted) != 0 {
		t.Errorf("something was sent: %d reads, %q", f.gets, f.posted)
	}
	code, out, errs = f.run("", false, "restore", wholeSet, "--yes")
	want(t, code, exitcode.OK, out+errs, "the restore was asked for")
	if len(f.posted) != 1 || !strings.Contains(f.posted[0], `"confirm":"`+platformName+`"`) {
		t.Errorf("posted %q", f.posted)
	}

	f = newFake(t)
	f.signIn(t, time.Hour)
	f.view["platform"] = ""
	code, out, errs = f.run("", false, "restore", wholeSet, "--yes")
	want(t, code, exitcode.Undetermined, out+errs, "platform's name")
	if len(f.posted) != 0 {
		t.Errorf("posted %q", f.posted)
	}
}

func TestAnEmptyNameRestoresNothingAndDoesNotEndWell(t *testing.T) {
	f := newFake(t)
	f.signIn(t, time.Hour)
	readingFor = 20 * time.Millisecond // a listing that starts anyway ends soon
	for _, args := range [][]string{
		{"restore", "", "--yes"}, {"restore", "  ", "--yes"}, {"restore", "..", "--yes"},
		{"restore", "--yes"}, {"restore", "--wait"}, {"restore", "--any-version"},
		{"restore", "a", "b"}, {"restore", wholeSet, "--setup-code"}, {"restore", wholeSet, "--timeout", "0s"},
		{"list"}, {},
	} {
		code, out, errs := f.run("", true, args...)
		if code != exitcode.Usage {
			t.Errorf("%q: exit %d\n%s%s", args, code, out, errs)
		}
	}
	if len(f.posted) != 0 {
		t.Errorf("posted %q", f.posted)
	}
}

func TestTheVersionRuleBeforeAsking(t *testing.T) {
	for name, words := range map[string]string{
		"2026-12-19T00-00-00Z": "This backup was made by v0.7.0, which is newer than this platform (v0.6.0). Update the platform first.",
		"2026-12-17T00-00-00Z": "This backup is incomplete.",
		"2026-12-18T00-00-00Z": "Its version cannot be compared with this platform's.",
	} {
		f := newFake(t)
		f.signIn(t, time.Hour)
		code, out, errs := f.run(platformName+"\n", true, "restore", name)
		want(t, code, exitcode.Failed, out+errs, "the restore was refused: "+words)
		if len(f.posted) != 0 {
			t.Errorf("%s: posted %q", name, f.posted)
		}
	}
	f := newFake(t)
	f.signIn(t, time.Hour)
	code, out, errs := f.run(platformName+"\n", true, "restore", "2026-12-18T00-00-00Z", "--any-version")
	want(t, code, exitcode.OK, out+errs, "Restore although its version is unknown.", "This backup is from another platform.")
	if len(f.posted) != 1 || !strings.Contains(f.posted[0], `"anyVersion":true`) {
		t.Errorf("posted %q", f.posted)
	}
}

func TestWhatThePlatformAnswersToTheRequest(t *testing.T) {
	long := "A restore already runs. " + strings.Repeat("It is a long sentence. ", 40) + "THE END."
	for _, c := range []struct {
		post reply
		code int
		text string
	}{
		{reply{409, `{"error":"restore_running","message":"` + long + `"}`}, exitcode.Failed, "the restore was refused: " + long},
		{reply{404, `{"error":"restore_backup_not_found","message":"The backups' claim does not hold it."}`}, exitcode.Failed, "does not hold it."},
		{reply{400, `{"error":"restore_name_mismatch","message":"The name typed is not the platform's."}`}, exitcode.Failed, "not the platform's"},
		{noRoute, exitcode.NotOffered, "This platform does not offer this command yet. Update it."},
		{reply{403, "forbidden"}, exitcode.Forbidden, "admin role"},
		{reply{502, `{"error":"cluster_unexpected_answer","message":"The cluster did not answer as expected."}`}, exitcode.Undetermined, "may have been asked for"},
		{gateway, exitcode.Undetermined, "may have been asked for"},
		{broken, exitcode.Undetermined, "may have been asked for"},
		{reply{202, `{}`}, exitcode.Undetermined, "no value"},
	} {
		f := newFake(t)
		f.signIn(t, time.Hour)
		f.post = &c.post
		code, out, errs := f.run("", false, "restore", wholeSet, "--yes", "--wait")
		want(t, code, c.code, out+errs, c.text)
		if c.code == exitcode.Undetermined && strings.Contains(errs, "refused") {
			t.Errorf("%d: said refused of what may have been asked for:\n%s", c.post.status, errs)
		}
		if strings.Contains(out, "the restore was asked for") {
			t.Errorf("%d: said it was asked for", c.post.status)
		}
	}
}

func TestAPlatformThatHasNoBackupsToRead(t *testing.T) {
	for _, args := range [][]string{{"restore"}, {"restore", wholeSet, "--yes"}} {
		f := newFake(t)
		f.signIn(t, time.Hour)
		f.route = false
		code, out, errs := f.run("", false, args...)
		want(t, code, exitcode.NotOffered, out+errs, "This platform does not offer this command yet. Update it.")

		f.route = true
		f.view = map[string]any{"available": false, "reason": "external-databases"}
		code, out, errs = f.run("", false, args...)
		want(t, code, exitcode.Failed, out+errs, "Back them up where they run.")
		if len(f.posted) != 0 {
			t.Errorf("posted %q", f.posted)
		}
	}
}

func TestHowAFollowedRestoreEnds(t *testing.T) {
	for _, c := range []struct {
		result, message string
		code            int
		text            string
	}{
		{"Refused", "refused: x has no SHA256SUMS; nothing was changed", exitcode.Failed, "the restore was refused: x has no SHA256SUMS; nothing was changed"},
		{"Failed", "a job failed. Restore again.", exitcode.Failed, "the restore failed: a job failed. Restore again."},
		{"Running", "a job restores it", exitcode.Undetermined, "has not ended after 30ms: a job restores it"},
	} {
		f := newFake(t)
		f.signIn(t, time.Hour)
		f.after = []reply{f.restored("mine", c.result, c.message)}
		code, out, errs := f.run("", false, "restore", wholeSet, "--yes", "--wait", "--timeout", "30ms")
		want(t, code, c.code, out+errs, c.text)
	}
}

// The identity provider is stopped too. What stands in its place answers
// anything, and none of it says the session is gone.
func TestAWaitOutlivesAnIdentityProviderThatIsAway(t *testing.T) {
	f := newFake(t)
	f.signIn(t, 30*time.Second) // inside the skew: every reading renews first
	f.discovery = []reply{{200, ""}, {200, ""}, {404, "404 page not found"}, gateway, broken, {200, ""}}
	f.refresh = []reply{{200, ""}, {200, ""}, {404, `{"error":"Realm does not exist"}`}, gateway, {200, ""}}
	f.after = []reply{broken, gateway, noRoute, gateway, noRoute, gateway, noRoute, f.restored("mine", "Succeeded", "")}
	code, out, errs := f.run("", false, "restore", wholeSet, "--yes", "--wait")
	want(t, code, exitcode.OK, out+errs, "restored from "+wholeSet)
}

func TestASignInThatWentWithTheRestore(t *testing.T) {
	invalid := reply{400, `{"error":"invalid_grant","error_description":"Session not active"}`}
	for name, d := range map[string]time.Duration{"the access token has run out": 30 * time.Second, "it has not": time.Hour} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			f.signIn(t, d)
			if d < time.Minute {
				f.refresh = []reply{{200, ""}, {200, ""}, invalid}
			} else {
				f.refresh = []reply{invalid}
			}
			f.after = []reply{gateway, gateway, refusing}
			code, out, errs := f.run("", false, "restore", wholeSet, "--yes", "--wait", "--timeout", "5s")
			want(t, code, exitcode.Undetermined, out+errs, signInGone)
		})
	}
	// The end is read with a token that has not run out yet.
	f := newFake(t)
	f.signIn(t, time.Hour)
	f.refresh = []reply{invalid}
	f.after = []reply{f.restored("mine", "Succeeded", "")}
	code, out, errs := f.run("", false, "restore", wholeSet, "--yes", "--wait")
	want(t, code, exitcode.Undetermined, out+errs, "restored from "+wholeSet,
		"The platform is back, and this sign-in is gone with the restore. Sign in again with zae login, then run zae backup restore to see how it went.")
}

// A portal-api that has just started refuses every bearer until it has
// reached its identity provider.
func TestARefusalOfAPlatformThatStartsIsNotTheSessionsEnd(t *testing.T) {
	f := newFake(t)
	f.signIn(t, time.Hour)
	refusedFor = time.Millisecond
	f.after = []reply{refusing, refusing, refusing, refusing, f.restored("mine", "Succeeded", "")}
	code, out, errs := f.run("", false, "restore", wholeSet, "--yes", "--wait")
	want(t, code, exitcode.OK, out+errs, "restored from "+wholeSet)
	if f.renewals == 0 {
		t.Error("the identity provider was never asked")
	}

	// A bearer zae cannot renew is waited with for a while.
	f = newFake(t)
	t.Setenv(instance.TokenEnv, "given")
	refusedFor = time.Minute
	f.after = []reply{refusing, refusing, f.restored("mine", "Succeeded", "")}
	code, out, errs = f.run("", false, "restore", wholeSet, "--yes", "--wait")
	want(t, code, exitcode.OK, out+errs, "restored from "+wholeSet)

	f = newFake(t)
	t.Setenv(instance.TokenEnv, "given")
	refusedFor = 20 * time.Millisecond
	f.after = []reply{refusing}
	code, out, errs = f.run("", false, "restore", wholeSet, "--yes", "--wait", "--timeout", "5s")
	want(t, code, exitcode.Undetermined, out+errs, signInGone)
}

func TestWithoutANameTheClaimIsReadAndListed(t *testing.T) {
	f := newFake(t)
	f.signIn(t, time.Hour)
	f.after = []reply{f.answer(nil), gateway, f.answer(map[string]any{
		"claim": map[string]any{"name": "backups", "freeBytes": 12_300_000_000, "request": "mine"}})}
	code, out, errs := f.run("", false, "restore")
	want(t, code, exitcode.OK, out+errs,
		"backups of "+platformName+" · @daily, the cluster's time · the newest 7 kept · claim backups, 12.3 GB free",
		"last backup: "+wholeSet+", ", "NAME", "MADE", "SIZE", "VERSION", "STATE", "RESTORE",
		"4 MB", "not comparable", "incomplete", "newer",
		"restore one with zae backup restore <name> --url "+f.url)
	if newest, older := strings.Index(out, "\n"+wholeSet), strings.Index(out, "\n2026-12-17"); newest < 0 || older < newest {
		t.Errorf("not newest first:\n%s", out)
	}
	if len(f.posted) != 1 || f.posted[0] != lookPath {
		t.Errorf("posted %q", f.posted)
	}

	f = newFake(t)
	f.signIn(t, time.Hour)
	readingFor = 20 * time.Millisecond
	f.after = []reply{f.answer(nil)}
	code, out, errs = f.run("", false, "restore")
	want(t, code, exitcode.Undetermined, out+errs, "still being read")
	if strings.Contains(out, "NAME") {
		t.Errorf("listed an older reading:\n%s", out)
	}
}

func TestSizes(t *testing.T) {
	for n, s := range map[int64]string{0: "0 MB", 4_200_000: "4 MB", 1_000_000_000: "1 GB", 12_340_000_000: "12.3 GB", 1_500_000_000_000: "1.5 TB"} {
		if got := size(n); got != s {
			t.Errorf("size(%d) = %q, want %q", n, got, s)
		}
	}
}
