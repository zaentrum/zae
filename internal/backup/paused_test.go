package backup

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zaentrum/zae/internal/exitcode"
)

// offering is a discovery document whose portal declares these commands.
func offering(names ...string) reply {
	var commands []string
	for _, name := range names {
		commands = append(commands, `{"name":"`+name+`","method":"POST","path":"/automations","role":"admin"}`)
	}
	return reply{200, `{"capabilityVersion":2,"newer":[],"services":[{"capabilityVersion":2,"service":"portal","kind":"platform","base":"/api/portal","commands":[` +
		strings.Join(commands, ",") + `]}]}`}
}

const resumeLine = "automations paused: 2; to resume: zae portal automations resume-restored"

// restored runs a restore to its successful end against a portal whose list of
// automations answers list, nil for one without the route.
func restored(t *testing.T, list *reply, offers reply) (f *fake, out, errs string) {
	t.Helper()
	f = newFake(t)
	f.signIn(t, time.Hour)
	f.after = []reply{f.restored("mine", "Succeeded", "")}
	f.automations, f.offers = list, offers
	code, out, errs := f.run("", false, "restore", wholeSet, "--yes", "--wait")
	want(t, code, exitcode.OK, out+errs, "restored from "+wholeSet)
	return f, out, errs
}

// R.C40: a restore pauses the automations it finds, and the terminal says how
// many and how they go on.
func TestARestoreSaysWhatItPaused(t *testing.T) {
	offers := offering("automations", "automations resume-restored")
	f, out, errs := restored(t, &reply{200, `{"pausedByRestore":2,"automations":[]}`}, offers)
	if !strings.HasSuffix(out, "restored from "+wholeSet+"\n"+resumeLine+"\n") || errs != "" {
		t.Errorf("the line stands after the restore's end: %q %q", out, errs)
	}
	if !slices.Equal(f.asked, []string{"automations Bearer renewed", "discovery"}) {
		t.Errorf("the list is read once, with the sign-in: %q", f.asked)
	}
}

func TestARestoreSaysNothingOfAutomationsWhereThereIsNothingToSay(t *testing.T) {
	offers := offering("automations", "automations resume-restored")
	for name, c := range map[string]struct {
		list   *reply
		offers reply
	}{
		"a portal-api without automations": {nil, offers},
		"none paused":                      {&reply{200, `{"pausedByRestore":0}`}, offers},
		"a list without the number":        {&reply{200, `{"automations":[]}`}, offers},
		"a portal that offers no resume":   {&reply{200, `{"pausedByRestore":2}`}, offering("automations", "automations pause")},
		"a portal of version 1":            {&reply{200, `{"pausedByRestore":2}`}, reply{200, `{"capabilityVersion":1,"services":[]}`}},
	} {
		t.Run(name, func(t *testing.T) {
			_, out, errs := restored(t, c.list, c.offers)
			if strings.Contains(out+errs, "paused") || strings.Contains(out, "resume") {
				t.Errorf("nothing is said: %q %q", out, errs)
			}
		})
	}
}

// A number that can't be read is not taken for none, and the restore that
// ended well stays ended well.
func TestARestoreThatCannotReadWhatItPausedSaysSo(t *testing.T) {
	offers := offering("automations", "automations resume-restored")
	for name, list := range map[string]reply{
		"an error":      {500, `{"error":"x"}`},
		"no answer":     broken,
		"a page":        page,
		"not signed in": {401, "unauthorized\n"},
		"not allowed":   {403, "forbidden\n"},
	} {
		t.Run(name, func(t *testing.T) {
			_, out, errs := restored(t, &list, offers)
			if errs != "zae: automations paused: not known\n" || strings.Contains(out, "resume") {
				t.Errorf("that it is not known is said: %q %q", out, errs)
			}
		})
	}
	// The number is known where only discovery is not.
	_, out, errs := restored(t, &reply{200, `{"pausedByRestore":2}`}, gateway)
	if errs != "zae: automations paused: 2\n" || strings.Contains(out, "resume") {
		t.Errorf("the number is said, and no command: %q %q", out, errs)
	}
}

// Only a restore that went through is asked about, with a sign-in that is
// still there.
func TestOnlyARestoreThatWentThroughIsAskedWhatItPaused(t *testing.T) {
	for name, set := range map[string]func(f *fake){
		"refused": func(f *fake) { f.after = []reply{f.restored("mine", "Refused", "no")} },
		"failed":  func(f *fake) { f.after = []reply{f.restored("mine", "Failed", "no")} },
		"the sign-in is gone": func(f *fake) {
			f.refresh = []reply{{400, `{"error":"invalid_grant","error_description":"Session not active"}`}}
			f.after = []reply{f.restored("mine", "Succeeded", "")}
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			f.signIn(t, time.Hour)
			set(f)
			f.automations, f.offers = &reply{200, `{"pausedByRestore":2}`}, offering("automations resume-restored")
			code, out, errs := f.run("", false, "restore", wholeSet, "--yes", "--wait")
			if code == exitcode.OK || len(f.asked) != 0 || strings.Contains(out, "resume") {
				t.Errorf("nothing is asked: %d %q %q %q", code, out, errs, f.asked)
			}
		})
	}
}
