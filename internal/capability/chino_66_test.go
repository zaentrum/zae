package capability

import "testing"

// chino is a platform service's name (zaentrum/chino-api#66), held as portal
// and catalog are: zae runs the platform's chino at its base, /api, and no
// addon of that name, in a document of either version.
func Test66ChinoIsAPlatformServicesName(t *testing.T) {
	for _, c := range []struct {
		name     string
		document int
		service  Descriptor
		want     Broken
	}{
		{"the platform's", 2, Descriptor{Service: "chino", Kind: "platform", Base: "/api"}, 0},
		{"an addon's", 2, Descriptor{Service: "chino", Kind: "addon"}, KeptName},
		{"one nobody marked", 2, Descriptor{Service: "chino"}, KeptName},
		{"one in a document of version 1", 1, Descriptor{Service: "chino", Kind: "platform"}, KeptName},
	} {
		d := &Document{CapabilityVersion: c.document, Services: []Descriptor{c.service}}
		got := Broken(0)
		if rule := d.ServiceRules(&d.Services[0]); rule != nil {
			got = rule.Rule
		}
		if got != c.want {
			t.Errorf("%s: rule %d, want %d", c.name, got, c.want)
		}
	}
}
