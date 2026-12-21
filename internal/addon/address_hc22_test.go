package addon

import (
	"testing"

	"github.com/zaentrum/zae/internal/exitcode"
)

// chartSample makes the sample addon one installed from a chart: the chart API
// answers for it, and the addons list has its row.
func chartSample(f *fakeAddresses) *recorded {
	a := f.sample("1.2.0")
	a.chart = "oci://ghcr.io/example/charts/sample"
	f.chartDoc = `{"name":"sample","phase":"Ready","registered":true,` +
		`"chart":{"ref":"oci://ghcr.io/example/charts/sample","version":"1.0.0"},` +
		`"lastAppliedChart":{"ref":"oci://ghcr.io/example/charts/sample","version":"1.0.0"}}`
	return a
}

func TestHC22StatusOfAChartAddonShowsItsSetup(t *testing.T) {
	f, srv := newAddresses(t)
	f.token = "admin-bearer"
	t.Setenv("ZAE_TOKEN", "admin-bearer")
	a := chartSample(f)
	a.setup = map[string]any{"path": "/api/setup", "sections": []any{
		map[string]any{"key": "storage", "title": "Storage", "required": true, "description": "where files go"},
		map[string]any{"key": "mail", "title": "Mail", "required": false},
	}}
	f.setups["sample"] = `{"state":"needs-setup","sections":[{"key":"storage","state":"needs-setup","summary":"no bucket set"}]}`
	code, out, errs := run(t, "", false, "status", "sample", "--url", srv.URL)
	if code != exitcode.OK {
		t.Fatalf("want 0, got %d\n%s\n%s", code, out, errs)
	}
	for _, re := range []string{
		`^sample — Ready$`,
		`^  registered  yes$`,
		`^  setup       needs-setup$`,
		`^    Storage\s+required\s+needs-setup\s+no bucket set$`,
		`^    Mail\s+optional\s+unknown$`,
	} {
		if !regexpLine(out, re) {
			t.Errorf("status lacks a line matching %s:\n%s", re, out)
		}
	}
	if f.called("GET "+addonsPath+"/sample") != 1 || f.called("GET /api/portal/apps/sample/api/setup") != 1 {
		t.Errorf("the sections are the addon's row's, the state the addon's, through the proxy: %v", f.calls)
	}

	// It does not answer: unknown, and still a status.
	delete(f.setups, "sample")
	code, out, _ = run(t, "", false, "status", "sample", "--url", srv.URL)
	if code != exitcode.OK || !regexpLine(out, `^  setup       unknown — the addon did not answer its setup check at /api/setup$`) ||
		!regexpLine(out, `^    Storage\s+required\s+where files go$`) {
		t.Errorf("a setup that did not answer: %d\n%s", code, out)
	}

	// It declares none, and nothing is asked of it.
	a.setup = nil
	f.calls = nil
	code, out, _ = run(t, "", false, "status", "sample", "--url", srv.URL)
	if code != exitcode.OK || !regexpLine(out, `^  setup       none declared$`) {
		t.Errorf("no setup: %d\n%s", code, out)
	}
	if f.called("GET /api/portal/apps/sample/api/setup") != 0 {
		t.Errorf("nothing to ask: %v", f.calls)
	}
}

// An addon the portal has not registered yet has no manifest read: zae does
// not say it declares no setup.
func TestHC22AChartAddonNotRegisteredYetClaimsNothingOfItsSetup(t *testing.T) {
	f, srv := newAddresses(t)
	a := chartSample(f)
	a.unregistered = true
	f.chartDoc = `{"name":"sample","phase":"Installing","registered":false}`
	code, out, errs := run(t, "", false, "status", "sample", "--url", srv.URL)
	if code != exitcode.OK || regexpLine(out, `^  setup .*`) {
		t.Errorf("want 0 and no setup line: %d\n%s\n%s", code, out, errs)
	}
}

// The portal's row cannot be read: the chart addon's status stands, and its
// setup is unknown, not absent.
func TestHC22ARowThatCannotBeReadLeavesTheSetupUnknown(t *testing.T) {
	f, srv := newAddresses(t)
	chartSample(f)
	f.rowFails = true
	code, out, errs := run(t, "", false, "status", "sample", "--url", srv.URL)
	if code != exitcode.OK || !regexpLine(out, `^sample — Ready$`) ||
		!regexpLine(out, `^  setup       unknown — the portal did not answer for the addon's setup sections$`) {
		t.Errorf("want the status with an unknown setup: %d\n%s\n%s", code, out, errs)
	}
}
