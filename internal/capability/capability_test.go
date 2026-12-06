package capability

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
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

// R.C23: the rule of a path, as portal-api holds it too.
func TestRC23TheRuleOfAPath(t *testing.T) {
	for _, p := range []string{
		"/api/things", "/api/things/{id}", "/api/things/{id}/parts/{part}", "/api/things?kind=movie&limit=5",
		"/query", "/", "/api/a.b/c", "/api/.hidden", "/api/things/{id}.json", "/api/a%20b", "/api/things?next=%2Fhome",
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
	} {
		if err := PathRule(p); err == nil {
			t.Errorf("%q breaks the rule of a path, and is taken", p)
		}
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
