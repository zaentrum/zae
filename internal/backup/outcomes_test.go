package backup

import (
	"encoding/base64"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/zaentrum/zae/internal/creds"
	"github.com/zaentrum/zae/internal/exitcode"
	"github.com/zaentrum/zae/internal/instance"
)

// expiredToken is a bearer whose own exp has passed.
func expiredToken() string {
	claims := fmt.Sprintf(`{"exp":%d}`, time.Now().Add(-time.Minute).Unix())
	return "h." + base64.RawURLEncoding.EncodeToString([]byte(claims)) + ".s"
}

func TestATokenThatExpiredIsNotASignInGoneWithTheRestore(t *testing.T) {
	for name, c := range map[string]struct {
		signIn func(t *testing.T, f *fake)
		text   string
	}{
		"ZAE_TOKEN": {func(t *testing.T, f *fake) { t.Setenv(instance.TokenEnv, expiredToken()) }, "the token in ZAE_TOKEN expired"},
		"a session that cannot be renewed": {func(t *testing.T, f *fake) {
			if err := creds.Put(f.url, creds.Entry{AccessToken: expiredToken(), Expiry: time.Now().Add(time.Hour)}); err != nil {
				t.Fatal(err)
			}
		}, "this sign-in's token expired"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			c.signIn(t, f)
			f.after = []reply{f.restored("mine", "Running", "a job restores it"), refusing}
			code, out, errs := f.run("", false, "restore", wholeSet, "--yes", "--wait", "--timeout", "5s")
			want(t, code, exitcode.Undetermined, out+errs, c.text, "the restore stood at: a job restores it")
			if strings.Contains(errs, "gone with the restore") {
				t.Errorf("said the sign-in went with the restore:\n%s", errs)
			}
		})
	}
}

func TestDatesAndAgesAsAnAnswerIsShown(t *testing.T) {
	f := newFake(t)
	f.signIn(t, time.Hour)
	local = func() *time.Location { return time.FixedZone("two", 2*60*60) }
	now = func() time.Time { return time.Date(2026, 12, 20, 3, 0, 40, 0, time.UTC) }
	f.view["claim"] = map[string]any{"name": "backups", "request": "mine"}
	code, out, errs := f.run("", false, "restore")
	want(t, code, exitcode.OK, out+errs, "last backup: "+wholeSet+", 3 hours ago", "20 December 2026, 02:00")

	code, out, errs = f.run("", false, "restore", wholeSet, "--yes")
	want(t, code, exitcode.OK, out+errs, "Everything written since 20 December 2026, 02:00 is lost.")
}

func TestAGatewaysAnswerToTheRequestIsNoRefusal(t *testing.T) {
	for _, post := range []reply{
		{502, `{"error":"bad_gateway","message":"the upstream broke off"}`},
		{504, `{"error":"gateway_timeout","message":"the upstream took too long"}`},
	} {
		f := newFake(t)
		f.signIn(t, time.Hour)
		f.post = &post
		code, out, errs := f.run("", false, "restore", wholeSet, "--yes")
		want(t, code, exitcode.Undetermined, out+errs, "may have been asked for")
		if strings.Contains(errs, "refused") {
			t.Errorf("%d: said refused:\n%s", post.status, errs)
		}
	}
}

func TestARenewalWithNoAnswerIsNotForbidden(t *testing.T) {
	for _, args := range [][]string{{"restore"}, {"restore", wholeSet, "--yes"}} {
		f := newFake(t)
		f.signIn(t, -time.Minute)
		f.refresh = []reply{gateway}
		code, out, errs := f.run("", false, args...)
		want(t, code, exitcode.Undetermined, out+errs, "no answer from its identity provider")
	}
	// It fails before the request: nothing was asked.
	f := newFake(t)
	f.signIn(t, -time.Minute)
	f.lifetime = 30
	f.refresh = []reply{{200, ""}, gateway}
	code, out, errs := f.run("", false, "restore", wholeSet, "--yes")
	want(t, code, exitcode.Undetermined, out+errs, "no answer from its identity provider")
	if strings.Contains(errs, "asked for") || len(f.posted) != 0 {
		t.Errorf("posted %q\n%s", f.posted, errs)
	}
}

func TestASessionThatEndsWhileTheClaimIsReadEndsTheListing(t *testing.T) {
	f := newFake(t)
	f.signIn(t, -time.Minute)
	f.lifetime = 30
	f.refresh = []reply{{200, ""}, {200, ""}, {400, `{"error":"invalid_grant"}`}}
	readingFor = 5 * time.Second
	code, out, errs := f.run("", false, "restore")
	want(t, code, exitcode.Forbidden, out+errs, "zae login")
}

func TestOnlyThePortalsOwnForbiddenEndsAWait(t *testing.T) {
	f := newFake(t)
	f.signIn(t, time.Hour)
	f.after = []reply{{403, "<html><h1>403 Forbidden</h1></html>"}, {403, ""}, f.restored("mine", "Succeeded", "")}
	code, out, errs := f.run("", false, "restore", wholeSet, "--yes", "--wait")
	want(t, code, exitcode.OK, out+errs, downLine, "restored from "+wholeSet)

	f = newFake(t)
	f.signIn(t, time.Hour)
	f.after = []reply{{403, "forbidden: requires the zaentrum-admin role\n"}}
	code, out, errs = f.run("", false, "restore", wholeSet, "--yes", "--wait", "--timeout", "5s")
	want(t, code, exitcode.Forbidden, out+errs)
}

func TestAnyVersionOfABackupThatIsNotListed(t *testing.T) {
	const unlisted, sentence = "2026-01-01T00-00-00Z", "Restore although its version is unknown."
	f := newFake(t)
	f.signIn(t, time.Hour)
	code, out, errs := f.run("", false, "restore", unlisted, "--yes", "--any-version")
	want(t, code, exitcode.OK, out+errs, sentence)

	code, out, errs = f.run("", false, "restore", unlisted, "--yes")
	want(t, code, exitcode.OK, out+errs)
	if strings.Contains(out, sentence) {
		t.Errorf("without --any-version:\n%s", out)
	}
}

func TestTheListSaysHowTheLastRestoreEnded(t *testing.T) {
	const from = "The restore from 19 December 2026, 00:00 "
	refused := func(reason, message string) map[string]any {
		return map[string]any{"request": "2026-12-19T00-00-00Z#1", "result": "Refused", "reason": reason, "message": message}
	}
	for line, restore := range map[string]any{
		"none": nil,
		"Restored from 19 December 2026, 00:00, on 20 December 2026, 05:00.": map[string]any{
			"request": "2026-12-19T00-00-00Z#1", "result": "Succeeded", "finishedAt": "2026-12-20T05:00:00Z"},
		from + "was refused: It was made by v0.7.0, which is newer than this platform (v0.6.0). Nothing was changed.": refused("NewerVersion", "refused: x"),
		from + "was refused: Its version cannot be compared with this platform's. Nothing was changed.":               refused("VersionNotComparable", "refused: x"),
		from + "was refused: There is no backups' claim to restore from. Nothing was changed.":                        refused("NoClaim", "refused: x"),
		from + "was refused: The backups' claim does not hold it. Nothing was changed.":                               refused("NotOnClaim", "refused: x"),
		from + "was refused: The backups' claim could not be read. Nothing was changed.":                              refused("ClaimUnreadable", "refused: x"),
		from + "was refused: It did not pass the restore's check. Nothing was changed.":                               refused("Refused", "refused: x"),
		from + "was refused: a case of a newer operator. Nothing was changed.":                                        refused("Another", "refused: a case of a newer operator; nothing was changed"),
		from + "failed: a job failed. Restore again.": map[string]any{
			"request": "2026-12-19T00-00-00Z#1", "result": "Failed", "message": "a job failed"},
		"restoring": map[string]any{"request": "2026-12-19T00-00-00Z#1", "result": "Running", "message": "a job restores it"},
	} {
		f := newFake(t)
		f.signIn(t, time.Hour)
		f.view["claim"] = map[string]any{"name": "backups", "request": "mine"}
		f.view["restore"] = restore
		code, out, errs := f.run("", false, "restore")
		want(t, code, exitcode.OK, out+errs, "the last restore: "+line+"\n")
	}
}
