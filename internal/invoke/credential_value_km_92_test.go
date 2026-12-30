package invoke

import (
	"net/http"
	"strings"
	"testing"

	"github.com/zaentrum/zae/internal/exitcode"
	"github.com/zaentrum/zae/internal/instance"
)

// Two commands as a service declares them that stores settings by name: one
// takes the name, the other the id of a stored setting, whose name only the
// plan's answer holds. Neither declares the value a secret.
const (
	settingAdd = `{"name": "settings add", "summary": "stores a new setting", "method": "POST", "path": "/api/settings", "role": "admin",
	  "params": [{"name": "key", "in": "body", "required": true, "positional": true},
	             {"name": "value", "in": "body", "required": true, "positional": true}],
	  "body": {"key": "{key}", "value": "{value}"},
	  "confirm": {},
	  "output": {"refusal": "full", "lines": [{"text": "created {input.key} {input.value}"}]}}`
	settingSet = `{"name": "settings set", "summary": "changes a stored setting", "method": "PUT", "path": "/api/settings/{id}", "role": "admin",
	  "params": [{"name": "id", "in": "path", "required": true, "positional": true},
	             {"name": "value", "in": "body", "required": true, "positional": true}],
	  "body": {"value": "{value}"},
	  "confirm": {"plan": {"path": "/api/settings/{id}", "output": {"fields": [{"label": "key", "path": "setting.key"}]}}},
	  "output": {"refusal": "full", "lines": [{"text": "saved {input.value}"}]}}`

	addRoute     = "POST /api/portal/apps/sample/api/settings"
	settingRoute = "GET /api/portal/apps/sample/api/settings/7"
	setRoute     = "PUT /api/portal/apps/sample/api/settings/7"
)

const typedValue = "not-a-real-credential"

func settingsByName(t *testing.T) *fake {
	t.Helper()
	t.Setenv(instance.TokenEnv, "the-bearer")
	return instanceOf(t, document(addon("sample", settingAdd, settingSet)))
}

// zaentrum/katalog-manager#92: the value of a setting whose name is a
// credential's is in nothing zae writes, and is sent as it was typed.
func TestTheValueOfACredentialSettingIsNeverShown(t *testing.T) {
	refuses := func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"message": "refused: ` + typedValue + `"}`))
	}
	for _, key := range []string{"omdb.api_key", "fanart.client_key", " x.key ", "mail.password", "hook_TOKEN"} {
		for _, c := range []struct {
			name, plan string
			args       []string
		}{
			{"add", "", []string{"settings", "add", key, typedValue}},
			{"set", `{"setting": {"key": "` + key + `"}}`, []string{"settings", "set", "7", typedValue}},
		} {
			t.Run(c.name+" "+key, func(t *testing.T) {
				f := settingsByName(t).answers(addRoute, `{}`).answers(settingRoute, c.plan).answers(setRoute, `{}`)
				person(t, "y\n")
				code, out, errs := f.zae(t, "sample", c.args...)
				if code != exitcode.OK || !strings.Contains(out, "  value         set\n") {
					t.Errorf("want the value as set: %d %q %q", code, out, errs)
				}
				noSecret(t, typedValue, out, errs)
				got := f.got()
				if last := got[len(got)-1]; !strings.Contains(last.body, typedValue) {
					t.Errorf("the value is sent as typed: %q", last.body)
				}

				f = settingsByName(t).on(addRoute, refuses).answers(settingRoute, c.plan).on(setRoute, refuses)
				code, out, errs = f.zae(t, "sample", append(c.args, "--yes")...)
				if code != exitcode.Failed || !strings.Contains(errs, "refused: set") {
					t.Errorf("want the refusal without the value: %d %q", code, errs)
				}
				noSecret(t, typedValue, out, errs)
			})
		}
	}
}

// zaentrum/katalog-manager#92: where the name is in the plan's answer and
// that doesn't give one, it may be a credential's, and the value is not shown.
func TestAValueIsNotShownWhereThePlanNamesNoSetting(t *testing.T) {
	for _, plan := range []string{`{"setting": null}`, `not JSON`} {
		f := settingsByName(t).answers(settingRoute, plan).answers(setRoute, `{}`)
		person(t, "n\n")
		_, out, errs := f.zae(t, "sample", "settings", "set", "7", typedValue)
		if !strings.Contains(out, "  value         set\n") {
			t.Errorf("%s: want the value as set: %q %q", plan, out, errs)
		}
		noSecret(t, typedValue, out, errs)
	}
}

// zaentrum/katalog-manager#92: any other setting's value is shown as before.
func TestTheValueOfAnOrdinarySettingIsShown(t *testing.T) {
	for _, c := range []struct {
		args []string
		plan string
	}{
		{[]string{"settings", "add", "monkey.name", "plain"}, ""},
		{[]string{"settings", "set", "7", "plain"}, `{"setting": {"key": "keyboard.layout"}}`},
	} {
		f := settingsByName(t).answers(addRoute, `{}`).answers(settingRoute, c.plan).answers(setRoute, `{}`)
		person(t, "y\n")
		if code, out, errs := f.zae(t, "sample", c.args...); code != exitcode.OK || !strings.Contains(out, "  value         plain\n") {
			t.Errorf("%v: %d %q %q", c.args, code, out, errs)
		}
	}
}

// zaentrum/katalog-manager#92: a hidden value too short to be a credential is
// not taken out of what the service says, where it would be any letter or
// digit of it; the question hides it all the same.
func TestAShortValueIsNotTakenOutOfAServicesText(t *testing.T) {
	const said = "error 1 of 10 at line 1"
	refuses := func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"message": "` + said + `"}`))
	}
	for name, f := range map[string]func() *fake{
		"the plan": func() *fake { return settingsByName(t).on(settingRoute, refuses) },
		"the call": func() *fake {
			return settingsByName(t).answers(settingRoute, `{"setting": null}`).on(setRoute, refuses)
		},
	} {
		code, out, errs := f().zae(t, "sample", "settings", "set", "7", "1", "--yes")
		if code != exitcode.Failed || !strings.Contains(errs, said) {
			t.Errorf("%s: want the service's text as it said it: %d %q", name, code, errs)
		}
		if !strings.Contains(out, "  value         set\n") {
			t.Errorf("%s: want the value as set: %q", name, out)
		}
	}
}

// zaentrum/katalog-manager#92: with --json the question goes to stderr, and
// holds the value no more than it does on stdout.
func TestTheValueOfACredentialSettingIsNotShownWithJSON(t *testing.T) {
	for _, c := range []struct {
		plan string
		args []string
	}{
		{"", []string{"settings", "add", "omdb.api_key", typedValue}},
		{`{"setting": {"key": "omdb.api_key"}}`, []string{"settings", "set", "7", typedValue}},
	} {
		f := settingsByName(t).answers(addRoute, `{}`).answers(settingRoute, c.plan).answers(setRoute, `{}`)
		person(t, "y\n")
		code, out, errs := f.zae(t, "sample", append(c.args, "--json")...)
		if code != exitcode.OK || !strings.Contains(errs, "  value         set\n") {
			t.Errorf("%v: want the value as set: %d %q %q", c.args, code, out, errs)
		}
		noSecret(t, typedValue, out, errs)
	}
}
