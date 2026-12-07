package invoke

import (
	"net/http"
	"testing"

	"github.com/zaentrum/zae/internal/exitcode"
	"github.com/zaentrum/zae/internal/instance"
)

// notAnswered is a platform service as a portal-api names one it could take
// no descriptor of (R.C28).
func notAnswered(name, why string) string {
	return `{"service": "` + name + `", "kind": "platform", "answered": false, "why": "` + why + `"}`
}

const (
	noAnswerLine = "zae: catalog did not answer the platform, so its commands can't run now; nothing was sent\n"
	leftOutLine  = "zae: the platform left catalog's descriptor out, so its commands can't run; portal-api's log says why; nothing was sent\n"
)

// R.C28: a command of a platform service the document names as not
// answered is answered with the line for it and exit 4, sending nothing —
// not as a command not offered — whatever the line names of it; with why
// "left out", the line for that. The other services' commands run as before.
func TestRC28ACommandOfAPlatformServiceThatDidNotAnswer(t *testing.T) {
	t.Setenv(instance.TokenEnv, "the-bearer")
	for why, want := range map[string]string{"no answer": noAnswerLine, "left out": leftOutLine} {
		t.Run(why, func(t *testing.T) {
			f := instanceOf(t, document(
				platform("portal", "/api/portal", `{"name": "storage", "summary": "", "method": "GET", "path": "/storage"}`),
				notAnswered("catalog", why)))
			for _, args := range [][]string{{"titles"}, {"titles", "--limit", "5", "--json"}, {"rework", "matching", "--yes"}, {}, {"--help"}} {
				code, out, errs := f.zae(t, "catalog", args...)
				if code != exitcode.Undetermined || errs != want || out != "" {
					t.Errorf("zae catalog %v: want exit 4 and the line %q, got %d %q %q", args, want, code, errs, out)
				}
			}
			f.nothingSent(t)
			f.on("GET /api/portal/storage", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`{}`)) })
			if code, _, errs := f.zae(t, "portal", "storage"); code != exitcode.OK {
				t.Errorf("the other services' commands run as before: %d %q", code, errs)
			}
		})
	}
}

// R.C28: zae require answers a platform service named as not answered, and
// a command of it, with its line and exit 4: whether it offers the command
// can't be found out now.
func TestRC28RequireAnswersAPlatformServiceThatDidNotAnswer(t *testing.T) {
	for why, want := range map[string]string{"no answer": noAnswerLine, "left out": leftOutLine} {
		f := instanceOf(t, document(platform("portal", "/api/portal"), notAnswered("catalog", why)))
		for _, spec := range []string{"catalog", "catalog.titles", "catalog.rework.matching"} {
			code, out, errs := capture(t, func() int { return Require([]string{spec, "--url", f.URL}) })
			if code != exitcode.Undetermined || out != "" || errs != want {
				t.Errorf("%s: zae require %s: want 4, no stdout and %q, got %d %q %q", why, spec, want, code, out, errs)
			}
		}
		if code, _, _ := capture(t, func() int { return Require([]string{"portal", "--url", f.URL}) }); code != exitcode.OK {
			t.Errorf("zae require portal: %d", code)
		}
		f.nothingSent(t)
	}
}

// R.C28: zae reads a portal-api of today, which names no answered key, as
// before: a platform service it names runs, one it leaves out is not
// offered. answered true is the same as none; and only a platform service is
// read as not answered — an addon that says so of itself is run as before.
func TestRC28ADocumentWithoutAnsweredIsReadAsBefore(t *testing.T) {
	t.Setenv(instance.TokenEnv, "the-bearer")
	titles := `{"name": "titles", "summary": "", "method": "GET", "path": "/titles"}`
	f := instanceOf(t, document(platform("catalog", "/api/manage", titles)))
	f.fallback = func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`[]`)) }
	if code, _, errs := f.zae(t, "catalog", "titles"); code != exitcode.OK {
		t.Errorf("a platform service without answered runs: %d %q", code, errs)
	}
	answered := instanceOf(t, document(`{"capabilityVersion": 2, "service": "catalog", "kind": "platform", "base": "/api/manage", "answered": true, "commands": [`+titles+`]}`))
	answered.fallback = f.fallback
	if code, _, errs := answered.zae(t, "catalog", "titles"); code != exitcode.OK {
		t.Errorf("answered true is answered: %d %q", code, errs)
	}
	absent := instanceOf(t, document(platform("portal", "/api/portal")))
	if code, _, _ := absent.zae(t, "catalog", "titles"); code != exitcode.NotOffered {
		t.Errorf("a service the document does not name is not offered, as before: %d", code)
	}
	if code, _, _ := capture(t, func() int { return Require([]string{"catalog", "--url", absent.URL}) }); code != exitcode.NotOffered {
		t.Errorf("zae require of a service the document does not name: %d", code)
	}
	claims := instanceOf(t, document(`{"capabilityVersion": 2, "service": "sample", "kind": "addon", "proxyKey": "sample", "answered": false, "why": "no answer",
	  "commands": [{"name": "things", "summary": "", "method": "GET", "path": "/api/things"}]}`))
	claims.fallback = f.fallback
	if code, _, errs := claims.zae(t, "sample", "things"); code != exitcode.OK {
		t.Errorf("an addon is never read as not answered: %d %q", code, errs)
	}
	// A name the document holds twice is nobody's, as before.
	twice := instanceOf(t, document(notAnswered("catalog", "no answer"), platform("catalog", "/api/manage", titles)))
	if code, _, _ := twice.zae(t, "catalog", "titles"); code != exitcode.NotOffered {
		t.Errorf("a name held twice is not offered: %d", code)
	}
}
