package invoke

import (
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/zaentrum/zae/internal/capability"
	"github.com/zaentrum/zae/internal/exitcode"
	"github.com/zaentrum/zae/internal/instance"
)

// testdata/portal_automations.json is what portal-api's discovery says of its
// automations commands.
func portalAutomations(t *testing.T) (f *fake, doc string) {
	t.Helper()
	b, err := os.ReadFile("testdata/portal_automations.json")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(instance.TokenEnv, "the-bearer")
	return instanceOf(t, string(b)), string(b)
}

// Every command of it is read by this zae and breaks no rule, and the four
// that change a run or an automation's state say key.
func TestPortalsAutomationsCommandsAreReadable(t *testing.T) {
	_, raw := portalAutomations(t)
	var doc capability.Document
	if err := json.Unmarshal([]byte(raw), &doc); err != nil {
		t.Fatal(err)
	}
	svc := doc.Service("portal")
	var keyed []string
	for i := range svc.Commands {
		c := &svc.Commands[i]
		if c.Unreadable != "" {
			t.Errorf("%s: unreadable: %s", c.Name, c.Unreadable)
		}
		if rule := svc.CommandRules(c); rule != nil {
			t.Errorf("%s: %v", c.Name, rule)
		}
		if c.Key {
			keyed = append(keyed, c.Name)
		}
	}
	slices.Sort(keyed)
	if want := []string{"automations pause", "automations resume", "automations start", "automations stop"}; !slices.Equal(keyed, want) {
		t.Errorf("commands with a key: %v", keyed)
	}
}

// hostile is a text of a service that tries to drive the terminal, with a
// mark that says where it came from.
func hostile(mark string) string {
	return mark + "\x1b]0;x\x07\x1b[2J\r\u009b31m\u202eEND" + mark
}

// R.C40: what the reading commands print of titles, notices and texts holds
// no character a terminal acts on.
func TestTheReadingCommandsPrintNoControlCharacters(t *testing.T) {
	type m = map[string]any
	h := hostile
	row := m{"name": h("Aname"), "title": h("Atitle"), "text": m{"from": h("Afrom"), "version": h("Aversion"), "newer": h("Anewer"), "draft": h("Adraft"),
		"state": h("Astate"), "fault": h("Afault"), "pausedBy": h("Apaused"), "lastRun": h("Alast"), "began": h("Abegan")}}
	for _, c := range []struct {
		args   []string
		route  string
		answer m
		marks  []string
	}{
		{[]string{"automations"}, "GET /api/portal/automations",
			m{"enabled": true, "timeZone": h("Azone"), "factsAway": []string{h("Aaway")}, "automations": []m{row},
				"leftOut": []m{{"name": h("Bname"), "text": m{"from": h("Bfrom"), "why": h("Bwhy")}}}},
			[]string{"Azone", "Aaway", "Aname", "Atitle", "Afrom", "Aversion", "Anewer", "Adraft", "Astate", "Afault", "Apaused", "Alast", "Abegan", "Bname", "Bfrom", "Bwhy"}},
		{[]string{"automations", "show", "own.a"}, "GET /api/portal/automations/own.a",
			m{"name": "own.a", "title": h("Atitle"), "approvedBy": h("Aby"),
				"text": m{"from": h("Afrom"), "state": h("Astate"), "points": h("Apoints"), "sends": h("Asends"), "pausedBy": h("Apaused"),
					"newer": h("Anewer"), "draft": h("Adraft"), "fault": h("Afault"),
					"parameters": []m{{"label": h("Alabel"), "value": h("Avalue"), "default": h("Adefault")}},
					"commands":   []m{{"action": h("Aaction"), "service": h("Aservice"), "changes": h("Achanges"), "offered": h("Aoffered")}}},
				"versions": []m{{"number": 1, "by": h("Bby"), "note": h("Bnote"), "at": h("Bat")}}},
			[]string{"Atitle", "Aby", "Afrom", "Astate", "Apoints", "Asends", "Apaused", "Anewer", "Adraft", "Afault", "Alabel", "Avalue", "Adefault", "Aaction", "Aservice", "Achanges", "Aoffered", "Bby", "Bnote", "Bat"}},
		{[]string{"automations", "versions", "own.a"}, "GET /api/portal/automations/own.a/versions",
			m{"total": 1, "versions": []m{{"number": 1, "by": h("Aby"), "release": h("Arelease"), "note": h("Anote"), "text": m{"runs": h("Aruns")}}}},
			[]string{"Aby", "Arelease", "Anote", "Aruns"}},
		{[]string{"automations", "notices"}, "GET /api/portal/automation-notices",
			m{"notices": []m{{"id": h("Aid"), "automation": h("Aauto"), "title": h("Atitle"), "showsLine": h("Ashows"), "run": h("Arun"), "seen": false}},
				"questions": []m{{"automation": h("Bauto"), "title": h("Btitle"), "showsLine": h("Bshows"), "run": h("Brun")}}},
			[]string{"Aid", "Aauto", "Atitle", "Ashows", "Arun", "Bauto", "Btitle", "Bshows", "Brun"}},
	} {
		t.Run(strings.Join(c.args[:min(2, len(c.args))], " "), func(t *testing.T) {
			f, _ := portalAutomations(t)
			body, err := json.Marshal(c.answer)
			if err != nil {
				t.Fatal(err)
			}
			f.answers(c.route, string(body))
			code, out, errs := f.zae(t, "portal", c.args...)
			if code != exitcode.OK {
				t.Fatalf("%d %q %q", code, out, errs)
			}
			if bad := strings.IndexFunc(out+errs, func(r rune) bool { return r != '\n' && unsafeRune(r) }); bad >= 0 {
				t.Errorf("a character the terminal acts on is printed: %q", out+errs)
			}
			for _, mark := range c.marks {
				if !strings.Contains(out, "END"+mark) {
					t.Errorf("%s is not printed: %q", mark, out)
				}
			}
		})
	}
}
