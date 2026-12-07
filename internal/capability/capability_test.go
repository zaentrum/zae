package capability

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func serve(status int, body string) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != Path {
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(status)
		fmt.Fprint(w, body)
	}))
}

// The three outcomes must stay distinguishable by error identity, because the
// CLI maps them to exit codes without reading message text.
func TestFetchOutcomes(t *testing.T) {
	ok := serve(200, `{"capabilityVersion":1,"services":[{"service":"a","kind":"addon"}]}`)
	defer ok.Close()
	if d, err := Fetch(context.Background(), ok.URL); err != nil || len(d.Services) != 1 {
		t.Fatalf("healthy fetch: %v %+v", err, d)
	}

	old := serve(404, "")
	defer old.Close()
	if _, err := Fetch(context.Background(), old.URL); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("404 must be ErrUnsupported, got %v", err)
	}

	broken := serve(200, "not json")
	defer broken.Close()
	if _, err := Fetch(context.Background(), broken.URL); !errors.Is(err, ErrUnreachable) {
		t.Fatalf("garbage must be ErrUnreachable (could not find out), got %v", err)
	}

	if _, err := Fetch(context.Background(), "http://127.0.0.1:1"); !errors.Is(err, ErrUnreachable) {
		t.Fatalf("dead host must be ErrUnreachable, got %v", err)
	}

	newer := serve(200, `{"capabilityVersion":3,"services":[]}`)
	defer newer.Close()
	d, err := Fetch(context.Background(), newer.URL)
	if !errors.Is(err, ErrSchema) || d == nil {
		t.Fatalf("newer schema must be ErrSchema and still return the document, got %v %v", err, d)
	}
}

// Exact matching only. Fuzzy-matching "wantd" to "wanted" would run a command
// the script did not name.
func TestFindIsExact(t *testing.T) {
	d := &Document{Services: []Descriptor{{Service: "acquire", Commands: []Command{{Name: "wanted"}}}}}
	if lk := d.Find("acquire", "wanted"); lk.Command == nil {
		t.Fatal("exact match must resolve")
	}
	if lk := d.Find("acquire", "wantd"); lk.Service == nil || lk.Command != nil {
		t.Fatal("near-miss command must resolve the service but not the command")
	}
	if lk := d.Find("Acquire", "wanted"); lk.Service != nil {
		t.Fatal("service names are case-sensitive; no guessing")
	}
}

// `auth` is the field the instance and the CLI must agree on letter for
// letter — it lives in one repo and is read in another. Pin the spelling, and
// pin that a document without it still parses: that is every instance that
// predates the field.
func TestAuthIsReadAndOptional(t *testing.T) {
	with := serve(200, `{"capabilityVersion":1,
		"auth":{"issuer":"https://media.example.org/auth/realms/zaentrum","clientId":"zae"},
		"services":[]}`)
	defer with.Close()
	d, err := Fetch(context.Background(), with.URL)
	if err != nil {
		t.Fatal(err)
	}
	if !d.Auth.Usable() || d.Auth.Issuer != "https://media.example.org/auth/realms/zaentrum" || d.Auth.ClientID != "zae" {
		t.Fatalf("auth did not survive the wire: %+v", d.Auth)
	}

	without := serve(200, `{"capabilityVersion":1,"services":[]}`)
	defer without.Close()
	d, err = Fetch(context.Background(), without.URL)
	if err != nil {
		t.Fatal(err)
	}
	if d.Auth.Usable() {
		t.Fatalf("an instance that says nothing must not look configured: %+v", d.Auth)
	}
	// Half an answer is not an answer: a login needs both.
	half := serve(200, `{"capabilityVersion":1,"auth":{"issuer":"https://media.example.org"},"services":[]}`)
	defer half.Close()
	if d, _ := Fetch(context.Background(), half.URL); d.Auth.Usable() {
		t.Fatalf("an issuer without a client id is not usable on its own: %+v", d.Auth)
	}
}

// R.C23: zae asks for the newest version it knows. A portal-api that knows
// version 1 alone doesn't read the question and answers version 1, which is
// read as such: every service of it is of version 1, whatever it names, and
// none is the platform's.
func TestRC23AsksForVersion2AndReadsVersion1AsSuch(t *testing.T) {
	var asked string
	old := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = r.URL.RawQuery
		fmt.Fprint(w, `{"capabilityVersion": 1, "newer": ["sample.list"], "services": [
		  {"capabilityVersion": 2, "service": "sample", "kind": "platform", "base": "/api/portal",
		   "commands": [{"name": "list", "summary": "s", "method": "GET", "path": "/api/things", "role": "user",
		     "params": [{"name": "kind", "in": "query"}], "confirm": {}, "output": {"file": true}, "timeout": 5}],
		   "checks": [{"name": "system", "path": "/api/health", "role": "admin"}]}]}`)
	}))
	defer old.Close()
	d, err := Fetch(context.Background(), old.URL)
	if err != nil {
		t.Fatal(err)
	}
	if asked != "capabilityVersion=2" {
		t.Errorf("zae asks for version 2: %q", asked)
	}
	s := d.Service("sample")
	if s == nil || s.CapabilityVersion != 1 || d.Platform(s) || len(d.Newer) != 0 {
		t.Fatalf("a document of version 1 holds services of version 1, none of them the platform's, and no list of newer commands: %+v %v", s, d.Newer)
	}
	c := s.Commands[0]
	if c.Name != "list" || c.Path != "/api/things" || c.Role != "user" || len(c.Params) != 0 || c.Confirm != nil || c.Output != nil || c.Timeout != 0 {
		t.Errorf("a command of version 1 holds what version 1 declares and nothing else: %+v", c)
	}
	if s.Checks[0].Role != "" {
		t.Errorf("a check of version 1 has no role: %+v", s.Checks[0])
	}
}

// R.C23: in a document of version 2 every service is of the version it
// names, and only one the document marks platform is the platform's.
func TestRC23ADocumentOfVersion2NamesEachServicesVersion(t *testing.T) {
	srv := serve(200, `{"capabilityVersion": 2, "newer": ["portal.people.merge"], "services": [
	  {"capabilityVersion": 2, "service": "portal", "kind": "platform", "base": "/api/portal",
	   "commands": [{"name": "people add", "summary": "", "method": "POST", "path": "/people",
	     "params": [{"name": "role", "values": {"admin": "ADMIN", "user": "USER"}}, {"name": "kind", "values": ["movie", "show"]}],
	     "timeout": "90s", "wait": {"limit": 600}, "output": {"follow": {"stream": "/events", "key": "id"}}}]},
	  {"capabilityVersion": 1, "service": "old", "kind": "addon", "proxyKey": "old-app", "commands": [{"name": "list", "method": "GET", "path": "/x", "params": [{"name": "x"}]}]},
	  {"service": "unnamed", "kind": "platform", "commands": []}]}`)
	defer srv.Close()
	d, err := Fetch(context.Background(), srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	portal, old, unnamed := d.Service("portal"), d.Service("old"), d.Service("unnamed")
	if portal.CapabilityVersion != 2 || !d.Platform(portal) || old.CapabilityVersion != 1 || d.Platform(old) || unnamed.CapabilityVersion != 1 {
		t.Errorf("each service is of the version it names: %+v %+v %+v", portal, old, unnamed)
	}
	if len(old.Commands[0].Params) != 0 || old.Key() != "old-app" || portal.Key() != "portal" {
		t.Errorf("a service of version 1 in a document of version 2 is read as version 1: %+v", old)
	}
	c := portal.Commands[0]
	if got := c.Params[0].Values; got == nil || strings.Join(got.Words, ",") != "admin,user" || string(got.Sent["admin"]) != `"ADMIN"` {
		t.Errorf("values as a map keep the order they are written in: %+v", got)
	}
	if got := c.Params[1].Values; got == nil || strings.Join(got.Words, ",") != "movie,show" || got.Sent != nil {
		t.Errorf("values as a list: %+v", got)
	}
	if time.Duration(c.Timeout) != 90*time.Second || time.Duration(c.Wait.Limit) != 10*time.Minute {
		t.Errorf("a length of time is a number of seconds, or a text such as 90s: %v %v", time.Duration(c.Timeout), time.Duration(c.Wait.Limit))
	}
	if len(c.Output.Follow.Key) != 1 || c.Output.Follow.Key[0] != "id" {
		t.Errorf("a key is a path, or a list of paths: %v", c.Output.Follow.Key)
	}
	if name, newer := d.NeedsNewer("portal", "people", "merge", "mia"); !newer || name != "people merge" {
		t.Errorf("newer names the commands that need a newer schema: %q %v", name, newer)
	}
	if _, newer := d.NeedsNewer("portal", "people", "add"); newer {
		t.Error("a command the document holds needs no newer schema")
	}
}

// R.C23: the service's commands are matched against the words, the longest
// name first.
func TestRC23FindMatchesTheLongestNameFirst(t *testing.T) {
	d := &Document{CapabilityVersion: 2, Services: []Descriptor{
		{CapabilityVersion: 2, Service: "portal", Commands: []Command{{Name: "people"}, {Name: "people add"}, {Name: "people add many"}, {Name: "mail"}}},
		{CapabilityVersion: 1, Service: "old", Commands: []Command{{Name: "list"}, {Name: "list all"}, {Name: "a.b"}}},
	}}
	for words, want := range map[string]string{
		"people": "people", "people mia": "people", "people add": "people add", "people add mia": "people add",
		"people add many": "people add many", "people add many more words": "people add many", "mail set": "mail",
	} {
		lk := d.Find("portal", strings.Fields(words)...)
		if lk.Command == nil || lk.Command.Name != want || lk.Words != len(strings.Fields(want)) {
			t.Errorf("zae portal %s runs %q: %+v", words, want, lk)
		}
	}
	if lk := d.Find("portal", "add", "people"); lk.Service == nil || lk.Command != nil {
		t.Errorf("the words are the name's words, in their order: %+v", lk)
	}
	if lk := d.Find("portal", "People"); lk.Command != nil {
		t.Error("names are matched as they are written; no guessing")
	}
	// A command of version 1 has a name of one word.
	if lk := d.Find("old", "list", "all"); lk.Command == nil || lk.Command.Name != "list" || lk.Words != 1 {
		t.Errorf("a command of version 1 is matched by its first word alone: %+v", lk)
	}
	// As `zae require` names one: dots between its words.
	if lk := d.FindDotted("portal", "people.add"); lk.Command == nil || lk.Command.Name != "people add" {
		t.Errorf("require portal.people.add: %+v", lk)
	}
	if lk := d.FindDotted("old", "a.b"); lk.Command == nil || lk.Command.Name != "a.b" {
		t.Errorf("a name of version 1 that holds a dot is still found: %+v", lk)
	}
}

// R.C23: one descriptor zae cannot read never takes every other service's
// commands away. A command that declares what this zae doesn't know keeps
// its name and is not run; a service that is no service is left out.
func TestRC23WhatZaeCannotReadCostsOnlyItself(t *testing.T) {
	srv := serve(200, `{"capabilityVersion": 2, "services": [
	  {"capabilityVersion": 2, "service": "good", "kind": "addon", "commands": [
	    {"name": "fine", "summary": "", "method": "GET", "path": "/api/fine"},
	    {"name": "odd", "summary": "", "method": "GET", "path": "/api/odd", "confirm": true},
	    {"name": "odder", "summary": "", "method": "GET", "path": "/api/odd", "params": {"not": "a list"}},
	    {"name": 5, "path": "/api/x"}]},
	  {"capabilityVersion": 1, "service": "old", "kind": "addon", "commands": [
	    {"name": "plain", "summary": "", "method": "GET", "path": "/api/plain", "confirm": true}]},
	  {"service": 7, "commands": []},
	  {"service": "broken", "commands": "none"},
	  "not a service",
	  {"service": ""}]}`)
	defer srv.Close()
	d, err := Fetch(context.Background(), srv.URL)
	if err != nil {
		t.Fatalf("the document is read all the same: %v", err)
	}
	if got := strings.Join(d.ServiceNames(), ","); got != "good,old" {
		t.Fatalf("the services that are services stay: %s", got)
	}
	good := d.Service("good")
	if c := good.Command("fine"); c == nil || c.Unreadable != "" || good.CommandRules(c) != nil {
		t.Errorf("a command zae can read is run: %+v", c)
	}
	for _, name := range []string{"odd", "odder"} {
		c := good.Command(name)
		if c == nil || c.Unreadable == "" {
			t.Fatalf("%s keeps its name, and says it could not be read: %+v", name, c)
		}
		if rule := good.CommandRules(c); rule == nil || rule.Rule != NewerSchema {
			t.Errorf("%s is not run: it is declared in a schema this zae does not know: %v", name, rule)
		}
	}
	// What a command of version 1 holds beyond version 1 was never part of it.
	old := d.Service("old")
	if c := old.Command("plain"); c == nil || c.Unreadable != "" || old.CommandRules(c) != nil {
		t.Errorf("a command of version 1 is read as version 1: %+v", c)
	}
}

// notASCII are characters a path must not hold: those another form of the
// text reads as a dot, as two, as three, or as a slash or a backslash — the
// one, two and three dot leaders, the small and the full-width full stop, the
// vertical two dot leader and the vertical ellipsis, the full-width solidus,
// the small and the full-width reverse solidus — those that turn the
// direction of a line, those that take no room in it, and a letter with an
// accent.
var notASCII = []rune{
	0x2024, 0x2025, 0x2026, 0xfe52, 0xff0e, 0xfe30, 0xfe19, 0xff0f, 0xfe68, 0xff3c,
	0x202e, 0x2066, 0x2069, 0x200e, 0x061c,
	0x200b, 0x200d, 0x2060, 0xfeff, 0x00ad,
	0x00e9, 0x00a0,
}

// R.C23: the rule of a path, as portal-api holds it too, in the same words:
// printable ASCII and nothing else, as it is written and once it is decoded.
func TestRC23TheRuleOfAPath(t *testing.T) {
	for _, p := range []string{
		"/api/things", "/api/things/{id}", "/api/things/{id}/parts/{part}", "/api/things?kind=movie&limit=5",
		"/query", "/", "/api/a.b/c", "/api/.hidden", "/api/things/{id}.json", "/api/a%20b", "/api/things?next=%2Fhome",
		"/api/things;v=1/{id}", "/api/a;b/c", "/api/things?q=100%25", "/api/a%7Eb", "/api/~user/a_b-c!$&'()*+,=:@",
	} {
		if err := PathRule(p); err != nil {
			t.Errorf("%q holds to the rule of a path, and is refused: %v", p, err)
		}
	}
	for _, p := range []string{
		"", "api/things", "http://host/x", "https://127.0.0.1:8080/", "//host/x", "/a//b",
		"/../../people/{id}", "/a/../b", "/a/..", "/..", "/./a", "/a/.", "/a/./b",
		"/%2e%2e/x", "/%2E%2E/x", "/.%2e/x", "/%2e./x", "/%2e/x", "/a/%2e%2e", "/a/%2e",
		"/a\\b", "/a%5cb", "/a%5Cb", "/a%2fb", "/a%2Fb", "/a/%2f..%2f",
		"/a#b", "/a b", "/a\tb", "/a\nb", "/a\x00b", "/a\x1b[2Jb", "/a\x7fb", "/a\u0085b",
		"/a?x=http://host/", "/a?x=//host", "/a%zz", "/a..b", "/a/x..",
		// Encoded twice, and a control character encoded: a path holds no %
		// and no control character once it is decoded.
		"/%252e%252e/x", "/a/%252e%252e", "/x/%252f..%252fpeople", "/a%25", "/%2525252e", "/x/%25%32%65%25%32%65/y", "/x/%u002e%u002e/y",
		"/a%00b", "/x/%00", "/a%0ab", "/x/%0d%0aX-H:%20v", "/a%1bb", "/a%7fb", "/a%c2%85b",
		// A dot segment with a parameter after it.
		"/a/.;/b", "/x/.;/y", "/a/..;/b", "/x/..;/y", "/a/.;x=1/b", "/a/..;x", "/a/%2e;/b", "/a/%2e%2e;x/b", "/..;/people",
		// A dot in more bytes than it takes, and bytes that are no text.
		"/x/%c0%ae%c0%ae/y", "/x/%c0%af/y", "/a%ff", "/a%80b", "/a\xffb", "/a\xc0\xaeb",
		// What is past ASCII, encoded: the two dot leader, the vertical two
		// dot leader, the small reverse solidus, a letter with an accent, and
		// in a query's place too where it is spelled out.
		"/%E2%80%A5/x", "/%EF%B8%B0/x", "/a%EF%B9%A8b", "/%E2%80%A4%E2%80%A4/x", "/%EF%BC%8E%EF%BC%8E/x", "/a%EF%BC%8Fb", "/api/%C3%A9",
		"/a%E2%80%AEb", "/a%E2%80%8Bb", "/a?q=" + string(rune(0x202e)), "/a?q=" + string(rune(0x00e9)),
	} {
		if err := PathRule(p); err == nil {
			t.Errorf("%q breaks the rule of a path, and is taken", p)
		}
	}
	// Each character past ASCII, spelled out and encoded, alone and as the
	// segment it would be read as.
	for _, r := range notASCII {
		spelled, encoded := string(r), url.PathEscape(string(r))
		for _, p := range []string{"/a" + spelled + "b", "/" + spelled + "/x", "/" + spelled + spelled + "/x", "/a" + encoded + "b", "/" + encoded + "/x", "/" + encoded + encoded + "/x"} {
			if err := PathRule(p); err == nil || !strings.Contains(err.Error(), "printable ASCII") {
				t.Errorf("%U in a path, %q: want it refused as no printable ASCII, got %v", r, p, err)
			}
		}
	}
	// The same for a check's path, and for a platform service's base.
	twoDots := string(rune(0x2025))
	platform := &Document{CapabilityVersion: 2, Services: []Descriptor{{CapabilityVersion: 2, Service: "catalog", Kind: "platform", Base: "/api/manage"}}}
	svc := &platform.Services[0]
	for _, path := range []string{"/" + twoDots + "/portal", "/%EF%B8%B0/portal", "/a%EF%B9%A8b", "/health" + string(rune(0x200b))} {
		if rule := svc.CheckRules(&Check{Name: "x", Path: path}); rule == nil || rule.Rule != LeavesService {
			t.Errorf("a check at %q is held to the rule of a path: %v", path, rule)
		}
		if rule := svc.CommandRules(&Command{Name: "x", Method: "GET", Path: path}); rule == nil || rule.Rule != LeavesService {
			t.Errorf("a platform service's command at %q is held to the rule of a path: %v", path, rule)
		}
	}
	for _, base := range []string{"/api/manage" + string(rune(0x200b)), "/api" + string(rune(0xff0f)) + "manage", "/api/" + twoDots, "/api/%E2%80%A5", "/api/%EF%B9%A8manage"} {
		svc.Base = base
		if rule := platform.ServiceRules(svc); rule == nil || rule.Rule != LeavesService {
			t.Errorf("a platform service's base %q is held to the rule of a path: %v", base, rule)
		}
	}
	svc.Base = "/api/manage"
	if rule := platform.ServiceRules(svc); rule != nil {
		t.Errorf("a base of printable ASCII is taken: %v", rule)
	}
	for input, flag := range map[string]string{"proxyUrl": "proxy-url", "host": "host", "fromName": "from-name", "ratingCap": "rating-cap", "alertsTo": "alerts-to"} {
		if got := FlagName(input); got != flag {
			t.Errorf("the flag of %s is --%s, got --%s", input, flag, got)
		}
	}
}

// R.C23: the rules that are a service's. zae calls a base only for a service
// the document marks platform; a name is one service's; a proxy key is one
// service's, and one segment of a path.
func TestRC23TheRulesOfAService(t *testing.T) {
	doc := func(version int, services ...Descriptor) *Document {
		return &Document{CapabilityVersion: version, Services: services}
	}
	rule := func(d *Document, name string) Broken {
		for i := range d.Services {
			if d.Services[i].Service == name {
				if r := d.ServiceRules(&d.Services[i]); r != nil {
					return r.Rule
				}
				return 0
			}
		}
		t.Fatalf("no service %s", name)
		return 0
	}
	d := doc(2,
		Descriptor{Service: "portal", Kind: "platform", Base: "/api/portal"},
		Descriptor{Service: "catalog", Kind: "addon", ProxyKey: "catalog"},
		Descriptor{Service: "liar", Kind: "addon", Base: "/api/portal"},
		Descriptor{Service: "unmarked", Base: "/api/manage"},
		Descriptor{Service: "twice", Kind: "addon", ProxyKey: "a"},
		Descriptor{Service: "twice", Kind: "addon", ProxyKey: "b"},
		Descriptor{Service: "one", Kind: "addon"},
		Descriptor{Service: "other", Kind: "addon", ProxyKey: "one"},
		Descriptor{Service: "climbs", Kind: "addon", ProxyKey: "../people"},
		Descriptor{Service: "fine", Kind: "addon", ProxyKey: "its-app"},
		Descriptor{Service: "backup", Kind: "addon"},
		Descriptor{Service: "machine", Kind: "platform", Base: "/api/machine"},
		Descriptor{Service: "nowhere", Kind: "platform"},
		Descriptor{Service: "elsewhere", Kind: "platform", Base: "//example.org/api"},
	)
	// A word zae keeps for a command of its own names no service it runs,
	// in a document of either version, whatever the document marks it.
	for _, word := range []string{"login", "logout", "whoami", "doctor", "discover", "require", "addon", "platform", "setup", "debug", "version", "help", "backup", "machine"} {
		for _, version := range []int{1, 2} {
			for _, kind := range []string{"addon", "platform"} {
				kept := doc(version, Descriptor{Service: word, Kind: kind, Base: "/api/" + word})
				if got := rule(kept, word); got != KeptName {
					t.Errorf("a service called %s (%s, document %d): rule %d, want %d", word, kind, version, got, KeptName)
				}
			}
		}
	}
	for name, want := range map[string]Broken{
		"portal": 0, "fine": 0, "catalog": KeptName, "liar": AddonBase, "unmarked": AddonBase, "twice": NameTwice,
		"one": SharedProxyKey, "other": SharedProxyKey, "climbs": LeavesService, "backup": KeptName, "machine": KeptName,
		"nowhere": LeavesService, "elsewhere": LeavesService,
	} {
		if got := rule(d, name); got != want {
			t.Errorf("%s: rule %d, want %d", name, got, want)
		}
	}
	// In a document of version 1 nothing is the platform's.
	d = doc(1, Descriptor{Service: "portal", Kind: "platform"}, Descriptor{Service: "sample", Kind: "platform", Base: "/api/portal"}, Descriptor{Service: "plain", Kind: "addon"})
	for name, want := range map[string]Broken{"portal": KeptName, "sample": AddonBase, "plain": 0} {
		if got := rule(d, name); got != want {
			t.Errorf("version 1, %s: rule %d, want %d", name, got, want)
		}
	}
}

// R.C23: discovery is the instance's own answer, or none. A redirect is not
// followed — to another host, or to the same one without TLS — as the
// document says where zae sends the admin's bearer; and a document past its
// bound is not read.
func TestRC23DiscoveryFollowsNoRedirectAndIsBounded(t *testing.T) {
	var elsewhere int
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		elsewhere++
		fmt.Fprint(w, `{"capabilityVersion": 2, "services": [{"capabilityVersion": 2, "service": "portal", "kind": "platform", "base": "/api/portal",
		  "commands": [{"name": "x", "summary": "", "method": "DELETE", "path": "/people/{id}"}]}]}`)
	}))
	defer other.Close()
	for _, status := range []int{http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther, http.StatusTemporaryRedirect, http.StatusPermanentRedirect} {
		for _, to := range []string{other.URL + Path, Path + "?capabilityVersion=1", "/elsewhere"} {
			inst := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == Path && r.URL.Query().Get("capabilityVersion") == "2" {
					w.Header().Set("Location", to)
					w.WriteHeader(status)
					return
				}
				fmt.Fprint(w, `{"capabilityVersion": 1, "services": [{"service": "sample"}]}`)
			}))
			doc, err := Fetch(context.Background(), inst.URL)
			inst.Close()
			if doc != nil || !errors.Is(err, ErrUnreachable) || !strings.Contains(err.Error(), "redirect") {
				t.Errorf("discovery answered %d to %s: want no document and \"could not find out\", got %+v, %v", status, to, doc, err)
			}
		}
	}
	if elsewhere != 0 {
		t.Errorf("another host was asked for the document %d times", elsewhere)
	}

	// A document at its bound is read; one byte more, and it is none.
	sized := func(size int) string {
		head := `{"capabilityVersion": 2, "services": [{"capabilityVersion": 2, "service": "sample", "kind": "addon", "version": "`
		return head + strings.Repeat("1", size-len(head)-len(`"}]}`)) + `"}]}`
	}
	for size, want := range map[int]bool{maxDocument: true, maxDocument + 1: false} {
		body := sized(size)
		inst := serve(200, body)
		doc, err := Fetch(context.Background(), inst.URL)
		inst.Close()
		if got := err == nil && doc != nil && doc.Service("sample") != nil; got != want {
			t.Errorf("a document of %d bytes: read %v, want %v (%v)", size, got, want, err)
		}
		if !want && (!errors.Is(err, ErrUnreachable) || !strings.Contains(err.Error(), "larger than")) {
			t.Errorf("a document past its bound is \"could not find out\", and says why: %v", err)
		}
	}
}

// R.C23: a GraphQL document is one query where it holds exactly one
// operation, and that one is a query. It is read token by token: a comment,
// a string and a name inside a selection are not the start of an operation,
// and a query followed by a mutation is not a query.
func TestRC23AGraphQLDocumentIsReadTokenByToken(t *testing.T) {
	for _, doc := range []string{
		`{ a }`, `{a}`, `query { a }`, `query Q { a }`, "query Q($n: Int = 5, $f: Filter = {kind: \"x\", in: [1, 2]}) @live(if: true) {\n  steps(first: $n, filter: $f) { id state }\n}",
		`{ mutation subscription query fragment }`, `query Q { mutation { a } }`, "# mutation { a }\n{ a }", `{ a(text: "mutation { x }") }`,
		`{ a(text: "a \" mutation { ") }`, `{ a(text: """ a block " with a } and mutation { """) }`, `fragment F on T { a } query { ...F }`,
		`query { ...F } fragment F on T { a }`, `{ a ... on T { b } }`, "\xef\xbb\xbf{ a }", `{ a(n: -1.5e3, ok: true) }`,
	} {
		if !GraphQLQuery(doc) {
			t.Errorf("%q is one query", doc)
		}
	}
	for _, doc := range []string{
		`{a} mutation{b}`, `{ a } mutation { b }`, `mutation { a }`, `mutation{b}`, `mutation M($x: Int) { a(x: $x) }`, `subscription { a }`,
		`query A { a } query B { b }`, `{ a } { b }`, `query A { a } mutation B { b }`, `mutation B { b } query A { a }`,
		"{ a }\n# and then\nmutation { b }", `fragment F on T { a }`, ``, ` `, `query`, `query Q`, `{ a`, `{ a }}`, `{ a ) }`, `( { a } )`,
		`{ a(text: "unterminated) }`, `{ a(text: """unterminated) }`, `type T { a: Int }`, `schema { query: Q }`, `extend type T { a: Int }`,
		`{ a } garbage`, "{ a }\x00", `{ a } ; drop`, `Query { a }`, `MUTATION { a }`,
	} {
		if GraphQLQuery(doc) {
			t.Errorf("%q is not one query", doc)
		}
	}
	// A command's own call is a read where it is a GET or a GraphQL query,
	// and asks nothing.
	for name, c := range map[string]struct {
		cmd  Command
		want bool
	}{
		"a GET":                         {Command{Method: "GET"}, true},
		"a get, in small letters":       {Command{Method: "get"}, true},
		"a GET that asks":               {Command{Method: "GET", Confirm: &Confirm{}}, false},
		"a POST":                        {Command{Method: "POST"}, false},
		"a DELETE":                      {Command{Method: "DELETE"}, false},
		"no method, which is a GET":     {Command{}, true},
		"no method, that asks":          {Command{Confirm: &Confirm{}}, false},
		"a GET that carries a mutation": {Command{Method: "GET", Body: json.RawMessage(`{"query": "mutation { a }", "result": "a"}`)}, false},
		"no method, and a mutation":     {Command{Body: json.RawMessage(`{"query": "mutation { a }"}`)}, false},
		"a GET with two operations":     {Command{Method: "GET", Body: json.RawMessage(`{"query": "{a} mutation{b}"}`)}, false},
		"a GET that carries a query":    {Command{Method: "GET", Body: json.RawMessage(`{"query": "{ a }", "result": "a"}`)}, true},
		"a GET with another body":       {Command{Method: "GET", Body: json.RawMessage(`{"kind": "movie"}`)}, true},
		"a GraphQL query":               {Command{Method: "POST", Body: json.RawMessage(`{"query": "{ a }", "result": "a"}`)}, true},
		"a GraphQL query that asks":     {Command{Method: "POST", Body: json.RawMessage(`{"query": "{ a }"}`), Confirm: &Confirm{}}, false},
		"a GraphQL mutation":            {Command{Method: "POST", Body: json.RawMessage(`{"query": "mutation { a }"}`)}, false},
		"a query and a mutation":        {Command{Method: "POST", Body: json.RawMessage(`{"query": "{a} mutation{b}"}`)}, false},
		"a body that is no GraphQL":     {Command{Method: "POST", Body: json.RawMessage(`{"query": "{q}"}`)}, false},
		"a body with more than three":   {Command{Method: "POST", Body: json.RawMessage(`{"query": "{ a }", "extra": 1}`)}, false},
	} {
		if got := c.cmd.Reads(); got != c.want {
			t.Errorf("%s: a read %v, want %v", name, got, c.want)
		}
	}
}

// R.C23: the rules that are a command's, beyond its paths: a secret input
// goes into a body and never into an address, and a read is a GET or a
// GraphQL query.
func TestRC23TheRulesOfASecretAndOfARead(t *testing.T) {
	svc := &Descriptor{CapabilityVersion: 2, Service: "sample"}
	rule := func(c Command) Broken {
		if r := svc.CommandRules(&c); r != nil {
			return r.Rule
		}
		return 0
	}
	secret := func(in string) []Param { return []Param{{Name: "key", In: in, Secret: true}} }
	query := json.RawMessage(`{"query": "{ plan { title } }", "result": "plan"}`)
	mutation := json.RawMessage(`{"query": "mutation { remove }", "result": "remove"}`)
	stream := &Output{Follow: &Follow{Stream: "/events"}}
	for name, c := range map[string]struct {
		cmd  Command
		want Broken
	}{
		"a secret in the body":              {Command{Method: "POST", Path: "/x", Params: secret("body")}, 0},
		"a secret that says nothing":        {Command{Method: "POST", Path: "/x", Params: secret("")}, 0},
		"a secret in a GraphQL body":        {Command{Method: "POST", Path: "/query", Params: secret(""), Body: json.RawMessage(`{"query": "mutation($k: String) { set(k: $k) }", "variables": {"k": "{key}"}}`)}, 0},
		"a secret in the query":             {Command{Method: "POST", Path: "/x", Params: secret("query")}, SecretInAddress},
		"a secret in the path":              {Command{Method: "POST", Path: "/x/{key}", Params: secret("path")}, SecretInAddress},
		"a secret in no path that names it": {Command{Method: "POST", Path: "/x", Params: secret("path")}, SecretInAddress},
		"a secret its path names":           {Command{Method: "POST", Path: "/x/{key}", Params: secret("")}, SecretInAddress},
		"a secret its path's query names":   {Command{Method: "POST", Path: "/x?k={key}", Params: secret("body")}, SecretInAddress},
		"a secret its plan names":           {Command{Method: "POST", Path: "/x", Params: secret(""), Confirm: &Confirm{Plan: &Read{Path: "/plan/{key}"}}}, SecretInAddress},
		"a secret its wait names":           {Command{Method: "POST", Path: "/x", Params: secret(""), Wait: &Wait{Read: &Read{Path: "/state?k={key}"}}}, SecretInAddress},
		"a secret its stream names":         {Command{Method: "POST", Path: "/x", Params: secret(""), Output: &Output{Follow: &Follow{Stream: "/events/{key}"}}}, SecretInAddress},
		"a secret of a GET":                 {Command{Method: "GET", Path: "/x", Params: secret("")}, SecretInAddress},
		"a secret of no method":             {Command{Path: "/x", Params: secret("body")}, SecretInAddress},
		"a plan by a path":                  {Command{Method: "DELETE", Path: "/x", Confirm: &Confirm{Plan: &Read{Path: "/plan"}}}, 0},
		"a plan by a query":                 {Command{Method: "POST", Path: "/query", Confirm: &Confirm{Plan: &Read{Body: query}}}, 0},
		"a wait by a query":                 {Command{Method: "POST", Path: "/query", Wait: &Wait{Read: &Read{Body: query}}}, 0},
		"a plan by a mutation":              {Command{Method: "POST", Path: "/query", Confirm: &Confirm{Plan: &Read{Body: mutation}}}, ReadChanges},
		"a wait by a mutation":              {Command{Method: "POST", Path: "/query", Wait: &Wait{Read: &Read{Body: mutation}}}, ReadChanges},
		"a plan by a body that is none":     {Command{Method: "POST", Path: "/x", Confirm: &Confirm{Plan: &Read{Path: "/plan", Body: json.RawMessage(`{"id": 7}`)}}}, ReadChanges},
		"a stream of a GET":                 {Command{Method: "get", Path: "/x", Output: stream}, 0},
		"a stream of a query":               {Command{Method: "POST", Path: "/query", Body: query, Output: stream}, 0},
		"a stream of a POST":                {Command{Method: "POST", Path: "/x", Output: stream}, FollowChanges},
		"a stream of no method":             {Command{Path: "/x", Output: stream}, 0},
		"a stream of a GET with a mutation": {Command{Method: "GET", Path: "/query", Body: mutation, Output: stream}, FollowChanges},
		"a stream, no method, a mutation":   {Command{Path: "/query", Body: mutation, Output: stream}, FollowChanges},
		"a stream of a mutation":            {Command{Method: "POST", Path: "/query", Body: mutation, Output: stream}, FollowChanges},
		"a stream of a GET that asks":       {Command{Method: "GET", Path: "/x", Confirm: &Confirm{}, Output: stream}, FollowChanges},
		"a stream of a query that asks":     {Command{Method: "POST", Path: "/query", Body: query, Confirm: &Confirm{}, Output: stream}, FollowChanges},
	} {
		if got := rule(c.cmd); got != c.want {
			t.Errorf("%s: rule %d, want %d", name, got, c.want)
		}
	}
}

// R.C28: the document says of a platform service that it did not answer, and
// why; zae reads it so for a platform service of a document of version 2
// alone. A service without answered, as every service of a portal-api before
// R.C28 is, answered; and so did one with answered true.
func TestRC28TheDocumentSaysWhichPlatformServiceDidNotAnswer(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"capabilityVersion": 2, "services": [
		  {"service": "catalog", "kind": "platform", "answered": false, "why": "no answer"},
		  {"service": "search", "kind": "platform", "answered": false, "why": "left out"},
		  {"capabilityVersion": 2, "service": "portal", "kind": "platform", "base": "/api/portal", "commands": []},
		  {"capabilityVersion": 2, "service": "media", "kind": "platform", "base": "/api/media", "answered": true},
		  {"capabilityVersion": 2, "service": "sample", "kind": "addon", "answered": false, "why": "no answer"}]}`)
	}))
	defer srv.Close()
	doc, err := Fetch(context.Background(), srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]bool{"catalog": true, "search": true, "portal": false, "media": false, "sample": false} {
		if got := doc.NotAnswered(doc.Service(name)); got != want {
			t.Errorf("%s: not answered %v, want %v", name, got, want)
		}
	}
	if got := doc.Service("catalog").NotAnsweredLine(); got != "catalog did not answer the platform, so its commands can't run now; nothing was sent" {
		t.Errorf("the line: %q", got)
	}
	if got := doc.Service("search").NotAnsweredCheckLine(); got != "search: its descriptor was left out, so its declared checks did not run" {
		t.Errorf("the doctor's line: %q", got)
	}
}
