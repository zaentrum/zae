package backup

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/zaentrum/zae/internal/capability"
	"github.com/zaentrum/zae/internal/creds"
	"github.com/zaentrum/zae/internal/exitcode"
	"github.com/zaentrum/zae/internal/instance"
	"github.com/zaentrum/zae/internal/oidc"
)

// signInGone is what a person is told whose session was written after the
// backup was made.
const signInGone = "The platform is back, and this sign-in is gone with the restore. Sign in again with zae login, then run zae backup restore to see how it went."

const downLine = "the platform is down while it restores…"

// restore asks for the backup named to be restored.
func (c *client) restore(ctx context.Context, o options) int {
	b, code := c.read(ctx)
	if code != exitcode.OK {
		return code
	}
	// Nothing is restored into a platform whose name is not known: --yes
	// sends that name.
	if strings.TrimSpace(b.Platform) == "" {
		errf("undetermined: %s does not say the platform's name, so nothing was asked for", c.base)
		return exitcode.Undetermined
	}

	// A backup the platform does not list may still be on the claim, where
	// the list was cut short: the platform decides about that one.
	var listed *set
	for i := range b.Backups {
		if b.Backups[i].Name == o.name {
			listed = &b.Backups[i]
		}
	}
	var notice []string
	since := setDate(o.name)
	// A backup that is not listed has no version zae knows.
	const unknownVersion = "Restore although its version is unknown."
	if listed == nil && o.anyVersion {
		notice = append(notice, unknownVersion)
	}
	if listed != nil {
		if listed.MadeAt != nil {
			since = date(*listed.MadeAt)
		}
		switch listed.Restorable {
		case "newer":
			errf("the restore was refused: This backup was made by %s, which is newer than this platform (%s). Update the platform first.",
				printable(listed.Version), printable(b.Version))
			return exitcode.Failed
		case "incomplete":
			errf("the restore was refused: This backup is incomplete.")
			return exitcode.Failed
		case "not-comparable":
			question := unknownVersion
			if listed.Version != "" {
				question = "Restore although its version, " + printable(listed.Version) + ", cannot be compared with this platform's."
			}
			if !o.anyVersion {
				errf("the restore was refused: Its version cannot be compared with this platform's.")
				errf("--any-version: %s", question)
				return exitcode.Failed
			}
			notice = append(notice, question)
		}
		if listed.Own != nil && !*listed.Own {
			notice = append(notice, "This backup is from another platform. Afterwards, sign in with an account of that platform.")
		}
	}

	fmt.Fprintf(stdout, "This restores %s into %s. The platform goes down for a few minutes. Everything written since %s is lost. The library's files are not set back.\n",
		printable(o.name), printable(b.Platform), printable(since))
	fmt.Fprintln(stdout, "Whoever signed in after this backup was made signs in again.")
	for _, line := range notice {
		fmt.Fprintln(stdout, line)
	}

	confirm := b.Platform
	if !o.yes {
		fmt.Fprint(stdout, "Type the platform's name to go on: ")
		line, err := bufio.NewReader(stdin).ReadString('\n')
		if err != nil {
			fmt.Fprintln(stdout)
		}
		confirm = strings.TrimRight(line, "\r\n")
		if confirm != b.Platform {
			if confirm != "" {
				fmt.Fprintln(stdout, "The name typed is not the platform's.")
			}
			fmt.Fprintln(stdout, "nothing changed")
			return exitcode.Failed
		}
	}

	request, code := c.ask(ctx, "the restore", backupsPath+"/"+url.PathEscape(o.name)+"/restore",
		map[string]any{"confirm": confirm, "anyVersion": o.anyVersion})
	if code != exitcode.OK {
		return code
	}
	fmt.Fprintln(stdout, "the restore was asked for")
	if !o.wait {
		return exitcode.OK
	}
	return c.follow(ctx, o, request)
}

// follow waits for the restore that was asked for to end. The platform is
// down for most of that: portal-api and the identity provider are stopped, and
// whatever stands in front of them answers in their place. No answer, and no
// error of such a kind, ends the wait; only the request's own result does, a
// sign-in that is gone, or the time.
func (c *client) follow(ctx context.Context, o options, request string) int {
	start := now()
	var (
		saidDown bool
		// gone: the identity provider refused to renew the session.
		gone bool
		// refusedSince is when portal-api began to refuse a bearer zae
		// cannot renew, zero while it does not.
		refusedSince time.Time
		stood        = "the restore has not started"
		// restoreStood is what the platform last said of this restore.
		restoreStood = stood
	)
	down := func() {
		if !saidDown {
			saidDown = true
			fmt.Fprintln(stdout, downLine)
		}
	}
	for {
		// The bearer may be impossible to get while the identity provider is
		// down. The platform is asked all the same: its answer says whether it
		// is back.
		token, terr := instance.Token(ctx, c.base)
		if instance.Refused(terr) {
			gone = true
		}
		a, err := c.send(ctx, http.MethodGet, backupsPath, token, nil)
		switch {
		case err == nil && a.status == http.StatusOK:
			refusedSince = time.Time{}
			b, ok := parseBackups(a.body)
			if !ok || !b.Available {
				// Somebody's page in the platform's place.
				down()
				stood = "the platform does not answer"
				break
			}
			r := b.Restore
			if r == nil || r.Request != request {
				break
			}
			switch r.Result {
			case "Succeeded":
				fmt.Fprintf(stdout, "restored from %s\n", printable(o.name))
				code := c.afterwards(ctx, exitcode.OK)
				if code == exitcode.OK {
					c.paused(ctx)
				}
				return code
			case "Refused":
				errf("the restore was refused: %s", why(r))
				return exitcode.Failed
			case "Failed":
				errf("the restore failed: %s", why(r))
				return c.afterwards(ctx, exitcode.Failed)
			}
			down()
			stood = why(r)
			restoreStood = stood
		case err == nil && a.status == http.StatusUnauthorized:
			// A token that ran out by its own word says nothing about the
			// restore, and the platform may never have been away.
			if which := expiredBearer(c.base, token); which != "" {
				errf("undetermined: %s expired; the restore stood at: %s", which, restoreStood)
				return exitcode.Undetermined
			}
			// A portal-api that has just started refuses every bearer until it
			// has reached its identity provider: only that provider can say
			// that the session is gone.
			if !gone {
				switch rerr := instance.Renew(ctx, c.base); {
				case instance.Refused(rerr):
					gone = true
				case errors.Is(rerr, instance.ErrNoRenewal):
					if refusedSince.IsZero() {
						refusedSince = now()
					}
					gone = now().Sub(refusedSince) >= refusedFor
				default:
					refusedSince = time.Time{}
				}
			}
			if gone {
				errf("%s", signInGone)
				return exitcode.Undetermined
			}
			stood = "the platform refuses the sign-in"
		// Only the portal's own refusal is one: a 403 of anything else comes
		// from what stands in its place while it is away.
		case err == nil && a.status == http.StatusForbidden && strings.HasPrefix(strings.TrimSpace(string(a.body)), "forbidden:"):
			return c.refused("read the backups", a, false)
		default:
			refusedSince = time.Time{}
			down()
			stood = "the platform does not answer"
		}
		if now().Sub(start) >= o.timeout {
			errf("undetermined: the restore has not ended after %s: %s", o.timeout, stood)
			return exitcode.Undetermined
		}
		if !sleep(ctx, restoreEvery) {
			return exitcode.Undetermined
		}
	}
}

// paused says how many automations the restore that just ended paused, and
// the command that resumes them, where the platform offers it (R.C40). Nothing
// is said of a platform without automations or without that command, or where
// the restore paused none; where the number can't be read, that is said.
func (c *client) paused(ctx context.Context) {
	token, err := instance.Token(ctx, c.base)
	var a answer
	if err == nil {
		a, err = c.send(ctx, http.MethodGet, automationsPath, token, nil)
	}
	if err == nil && a.status == http.StatusNotFound {
		return
	}
	var list struct {
		PausedByRestore *int `json:"pausedByRestore"`
	}
	if err != nil || a.status != http.StatusOK || json.Unmarshal(a.body, &list) != nil {
		errf("automations paused: not known")
		return
	}
	if list.PausedByRestore == nil || *list.PausedByRestore <= 0 {
		return
	}
	doc, err := capability.Fetch(ctx, c.base)
	if err != nil {
		errf("automations paused: %d", *list.PausedByRestore)
		return
	}
	// The longest name the service declares is found: the list command
	// answers for these words too, where the one that resumes is not there.
	if found := doc.Find("portal", "automations", "resume-restored"); found.Words == 2 {
		fmt.Fprintf(stdout, "automations paused: %d; to resume: zae portal automations resume-restored\n", *list.PausedByRestore)
	}
}

// afterwards says whether the session went with a restore whose end was read
// with a bearer that had not run out yet.
func (c *client) afterwards(ctx context.Context, code int) int {
	if !instance.Refused(instance.Renew(ctx, c.base)) {
		return code
	}
	errf("%s", signInGone)
	if code == exitcode.OK {
		return exitcode.Undetermined
	}
	return code
}

// why is the restore's message, whole. A refusal's opens with "refused: ",
// which what zae writes before it has said.
func why(r *lastRestore) string {
	if r.Message == "" {
		return printable(r.Reason)
	}
	if r.Result == "Refused" {
		return printable(strings.TrimPrefix(r.Message, "refused: "))
	}
	return printable(r.Message)
}

// expiredBearer names the bearer whose own exp has passed, "" where it has not
// or does not say. Without a token to send, the stored session's is meant: one
// that can be renewed is not this.
func expiredBearer(base, sent string) string {
	which, token := "the token in "+instance.TokenEnv, sent
	if strings.TrimSpace(os.Getenv(instance.TokenEnv)) == "" {
		e, ok, err := creds.Get(base)
		if err != nil || !ok || e.RefreshToken != "" {
			return ""
		}
		which, token = "this sign-in's token", e.AccessToken
	}
	claims, ok := oidc.ParseClaims(token)
	if !ok || claims.Expiry.IsZero() || now().Before(claims.Expiry) {
		return ""
	}
	return which
}
