package platform

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zaentrum/zae/internal/creds"
	"github.com/zaentrum/zae/internal/exitcode"
	"github.com/zaentrum/zae/internal/instance"
)

// fakePortal is the portal's operator console in miniature. It answers the
// same shapes portal-api answers — including refusing a body field it does
// not know, which is how these tests prove zae never sends one — and it
// advances the world on every read, so a wait has something to converge to.
type fakePortal struct {
	mu     sync.Mutex
	calls  []string
	bodies map[string][]string
	auth   []string

	available bool
	op        Operator
	workloads []Workload
	listError string

	token string // required bearer, "" for none

	// legacy is a portal-api from before the exact wait: every write answers
	// 204 with nothing, and the console reports no generations. zae has to
	// keep working against it, and has to say that its wait is weaker.
	legacy bool
	// noTotal is the half-way portal: generations, but no total pod count.
	noTotal bool
	// stamps counts the restart stamps written, so each is a new one.
	stamps int

	reads       int
	onGet       func(p *fakePortal, n int)
	onWrite     func(p *fakePortal)
	beforeApply func(p *fakePortal)

	// verificationRaw, when set, is sent as operator.verification exactly as
	// written — `{"enabled":true,"result":null}` is not what encoding a
	// Verification produces.
	verificationRaw string
	// verifyStatus and verifyBody answer POST …/verify instead of the
	// portal's 202, for the refusals.
	verifyStatus int
	verifyBody   string
	verifies     int
	onVerify     func(p *fakePortal, token string)
}

func newPortal(t *testing.T) (*fakePortal, *httptest.Server) {
	p := &fakePortal{
		bodies:    map[string][]string{},
		available: true,
		op: Operator{Present: true, Name: "zaentrum", Channel: "stable", Version: "1.4.0",
			UpdateMode: "manual", Hostname: "media.example.org", Phase: "Ready",
			CurrentVersion: "1.4.0", AvailableUpdate: "1.5.0", Generation: 7, ObservedGeneration: 7,
			Controller: exampleController()},
		workloads: exampleWorkloads(),
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+operatorPath, p.get)
	mux.HandleFunc("PATCH "+operatorPath, p.patch)
	mux.HandleFunc("POST "+applyPath, p.applyUpdate)
	mux.HandleFunc("POST "+operatorPath+"/instances/{name}/scale", p.scale)
	mux.HandleFunc("POST "+operatorPath+"/instances/{name}/restart", p.restart)
	mux.HandleFunc("POST "+verifyPath, p.verify)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		p.mu.Lock()
		defer p.mu.Unlock()
		key := r.Method + " " + r.URL.Path
		p.calls = append(p.calls, key)
		p.bodies[key] = append(p.bodies[key], string(body))
		p.auth = append(p.auth, r.Header.Get("Authorization"))
		if p.token != "" && r.Header.Get("Authorization") != "Bearer "+p.token {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		mux.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	return p, srv
}

// exampleWorkloads is what the portal lists, in the order it lists them: by
// name, with nothing grouped. Grouping them is zae's job.
func exampleWorkloads() []Workload {
	return []Workload{
		{Name: "chino-api", Image: "ghcr.io/example/chino-api:1.4.0", DesiredReplicas: 2, Replicas: pods(2),
			ReadyReplicas: 2, UpdatedReplicas: 2, AvailableReplicas: 2, Phase: PhaseReady,
			OperatorManaged: true, Group: GroupPlatform,
			Generation: 3, ObservedGeneration: 3, RestartedAt: "2026-09-20T08:00:00Z"},
		{Name: "example-worker", Image: "ghcr.io/example/worker:2.0.0", DesiredReplicas: 1, Replicas: pods(1),
			ReadyReplicas: 1, UpdatedReplicas: 1, AvailableReplicas: 1, Phase: PhaseReady,
			Group: GroupAddon, Addon: "example", Generation: 1, ObservedGeneration: 1},
		{Name: "katalog-api", Image: "ghcr.io/example/katalog-api@sha256:" + strings.Repeat("a", 64),
			DesiredReplicas: 1, Replicas: pods(1), ReadyReplicas: 0, UpdatedReplicas: 1, Phase: PhaseDegraded,
			OperatorManaged: true, Group: GroupPlatform, Reason: "ImagePullBackOff",
			Generation: 2, ObservedGeneration: 2},
		{Name: "leftover", Image: "ghcr.io/example/leftover", DesiredReplicas: 1, Replicas: pods(1),
			ReadyReplicas: 1, UpdatedReplicas: 1, AvailableReplicas: 1, Phase: PhaseReady, Group: GroupOther,
			Generation: 1, ObservedGeneration: 1},
		{Name: "postgres", Image: "postgres:16", DesiredReplicas: 1, Replicas: pods(1), ReadyReplicas: 1,
			UpdatedReplicas: 1, AvailableReplicas: 1, Phase: PhaseReady, OperatorManaged: true,
			Group: GroupPlatform, Protected: true, Generation: 1, ObservedGeneration: 1},
	}
}

func pods(n int) *int { return &n }

// exampleController is what an operator reports about itself: installed by a
// subscription, with a newer build already found on the channel — the state
// that has to end in "go and approve it there", never in a flag.
func exampleController() *Controller {
	return &Controller{
		Image: "ghcr.io/example/operator:v0.4.1", Version: "v0.4.1", Source: SourceOLM,
		AvailableUpdate: "v0.5.0", ObservedAt: "2026-09-22T08:00:00Z",
	}
}

func (p *fakePortal) get(w http.ResponseWriter, r *http.Request) {
	p.reads++
	if p.onGet != nil {
		p.onGet(p, p.reads)
	}
	if !p.available {
		writeJSON(w, map[string]any{"available": false, "instances": []any{},
			"operator": map[string]any{"present": false, "note": noManagement + " (not running in a cluster)"}})
		return
	}
	op := p.strip(p.op)
	if p.verificationRaw != "" && !p.legacy {
		op["verification"] = json.RawMessage(p.verificationRaw)
	}
	out := map[string]any{"available": true, "operator": op, "instances": p.instances()}
	if p.listError != "" {
		out["error"] = p.listError
		out["instances"] = []any{}
	}
	writeJSON(w, out)
}

// instances renders the workload list the way this portal serves it — a legacy
// one has never heard of the rollout fields and sends none.
func (p *fakePortal) instances() []any {
	out := make([]any, 0, len(p.workloads))
	for _, wl := range p.workloads {
		out = append(out, p.strip(wl))
	}
	return out
}

// strip round-trips a DTO through JSON and, for a legacy portal, removes the
// fields it never had. Absent is not the same as zero on the wire, and zae's
// fallback has to be driven by what a real old portal sends.
func (p *fakePortal) strip(v any) map[string]any {
	raw, _ := json.Marshal(v)
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	if p.legacy {
		// The controller is newer than the rollout fields, so a portal that
		// has never heard of those has certainly never heard of it.
		for _, k := range []string{"generation", "observedGeneration", "restartedAt", "replicas", "controller", "verification"} {
			delete(m, k)
		}
	}
	if p.noTotal {
		// The portal that reports generations but not the total pod count:
		// the one zae itself shipped first, and the one the live restart was
		// still declared finished against.
		delete(m, "replicas")
	}
	return m
}

// answer writes what a write produced, or nothing at all when this portal
// predates saying so.
func (p *fakePortal) answer(w http.ResponseWriter, v any) {
	if p.legacy {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	writeJSON(w, v)
}

func (p *fakePortal) patch(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Version    *string `json:"version"`
		Channel    *string `json:"channel"`
		UpdateMode *string `json:"updateMode"`
	}
	if !decode(w, r, &body) {
		return
	}
	if body.Version == nil && body.Channel == nil && body.UpdateMode == nil {
		http.Error(w, "nothing to change", http.StatusBadRequest)
		return
	}
	if body.Version != nil {
		p.op.Version = *body.Version
	}
	if body.Channel != nil {
		p.op.Channel = *body.Channel
	}
	if body.UpdateMode != nil {
		p.op.UpdateMode = *body.UpdateMode
	}
	p.op.Generation++
	p.wrote()
	p.answer(w, updated{Version: p.op.Version, Generation: p.op.Generation})
}

func (p *fakePortal) applyUpdate(w http.ResponseWriter, r *http.Request) {
	// beforeApply is somebody else moving the shelf between the read zae based
	// its question on and the write that answers it.
	if p.beforeApply != nil {
		p.beforeApply(p)
	}
	// The body is optional, and a legacy portal ignores it entirely.
	var body struct {
		Version string `json:"version"`
	}
	if !decodeOptional(w, r, &body) {
		return
	}
	switch {
	case p.op.AvailableUpdate == "":
		http.Error(w, "no update available", http.StatusBadRequest)
		return
	case !p.legacy && body.Version != "" && body.Version != p.op.AvailableUpdate:
		http.Error(w, fmt.Sprintf("the available update changed: %s is on the %s channel now, not %s",
			p.op.AvailableUpdate, p.op.Channel, body.Version), http.StatusConflict)
		return
	}
	p.op.Version = p.op.AvailableUpdate
	p.op.Generation++
	p.wrote()
	p.answer(w, updated{Version: p.op.Version, Generation: p.op.Generation})
}

func (p *fakePortal) scale(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Replicas int `json:"replicas"`
	}
	if !decode(w, r, &body) {
		return
	}
	wl := p.workload(r.PathValue("name"))
	switch {
	case wl == nil:
		http.Error(w, fmt.Sprintf("no such workload: %s", r.PathValue("name")), http.StatusNotFound)
	case wl.Protected:
		http.Error(w, fmt.Sprintf("%q is a protected (stateful) service and cannot be scaled from here",
			wl.Name), http.StatusBadRequest)
	case body.Replicas < 0 || body.Replicas > 20:
		http.Error(w, "replicas must be between 0 and 20", http.StatusBadRequest)
	default:
		// The count asked for moves; the pods do not, yet.
		wl.DesiredReplicas = body.Replicas
		wl.Phase = PhaseProgressing
		wl.Generation++
		p.wrote()
		p.answer(w, write{Name: wl.Name, Generation: wl.Generation, RestartedAt: wl.RestartedAt})
	}
}

// restart models the cluster exactly as it behaves, which is the whole reason
// this work exists: the write stamps the pod template and bumps the
// generation, and NOTHING about the replica counters changes. For the next
// several seconds they describe the pods from before the restart — ready,
// updated, available, all of it true of the wrong pods.
func (p *fakePortal) restart(w http.ResponseWriter, r *http.Request) {
	wl := p.workload(r.PathValue("name"))
	switch {
	case wl == nil:
		http.Error(w, fmt.Sprintf("no such workload: %s", r.PathValue("name")), http.StatusNotFound)
	case wl.Protected:
		http.Error(w, fmt.Sprintf("%q is a protected (stateful) service and cannot be restarted from here",
			wl.Name), http.StatusBadRequest)
	default:
		p.stamps++
		wl.Generation++
		wl.RestartedAt = fmt.Sprintf("2026-09-21T10:0%d:00Z", p.stamps)
		p.wrote()
		p.answer(w, write{Name: wl.Name, Generation: wl.Generation, RestartedAt: wl.RestartedAt})
	}
}

// verify is the portal's POST …/verify: a fresh request token on the
// resource — or, when one is already waiting, that one, so two askers start
// one run.
func (p *fakePortal) verify(w http.ResponseWriter, r *http.Request) {
	p.verifies++
	if p.verifyStatus != 0 {
		http.Error(w, p.verifyBody, p.verifyStatus)
		return
	}
	if p.op.Verification == nil {
		p.op.Verification = &Verification{Enabled: ptr(true)}
	}
	token := p.op.Verification.PendingRequest
	if token == "" {
		token = fmt.Sprintf("req-%d", p.verifies)
		p.op.Verification.PendingRequest = token
	}
	if p.onVerify != nil {
		p.onVerify(p, token)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusAccepted)
	_ = json.NewEncoder(w).Encode(map[string]string{"request": token})
}

func ptr[T any](v T) *T { return &v }

func (p *fakePortal) workload(name string) *Workload {
	for i := range p.workloads {
		if p.workloads[i].Name == name {
			return &p.workloads[i]
		}
	}
	return nil
}

func (p *fakePortal) wrote() {
	if p.onWrite != nil {
		p.onWrite(p)
	}
}

// ready brings every workload to its desired replica count and marks the
// cluster as having acted on the spec it has, as a rollout that finished
// would.
func (p *fakePortal) ready() {
	p.readyCounters()
	for i := range p.workloads {
		p.workloads[i].ObservedGeneration = p.workloads[i].Generation
	}
}

// readyCounters makes every counter say ready while leaving the generations
// where they are — the state a rollout that has not started yet reports,
// because those counters are about the pods from before it.
func (p *fakePortal) readyCounters() {
	for i := range p.workloads {
		w := &p.workloads[i]
		w.ReadyReplicas, w.UpdatedReplicas, w.AvailableReplicas = w.DesiredReplicas, w.DesiredReplicas, w.DesiredReplicas
		w.Replicas = pods(w.DesiredReplicas)
		w.Phase, w.Reason = PhaseReady, ""
		if w.DesiredReplicas == 0 {
			w.Phase = PhaseStopped
		}
	}
}

// surge is the live failure, reproduced: the rollout has created the new pod
// and the old one is still serving, so the TOTAL is one more than was asked
// for while every other counter reads exactly right.
func (p *fakePortal) surge(name string) {
	w := p.workload(name)
	w.ObservedGeneration = w.Generation
	w.Replicas = pods(w.DesiredReplicas + 1)
	w.UpdatedReplicas, w.ReadyReplicas, w.AvailableReplicas = w.DesiredReplicas, w.DesiredReplicas, w.DesiredReplicas
	w.Phase, w.Reason = PhaseReady, ""
}

func (p *fakePortal) called(key string) int {
	n := 0
	for _, c := range p.calls {
		if c == key {
			n++
		}
	}
	return n
}

// body decodes the n-th request body sent to key.
func (p *fakePortal) body(t *testing.T, key string, n int) map[string]any {
	t.Helper()
	bodies := p.bodies[key]
	if n >= len(bodies) {
		t.Fatalf("no request %d to %s (%d sent)", n, key, len(bodies))
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(bodies[n]), &m); err != nil {
		t.Fatalf("%s body %d is not JSON: %v (%q)", key, n, err, bodies[n])
	}
	return m
}

// decode mirrors portal-api's own decoder, unknown fields refused and all.
func decode(w http.ResponseWriter, r *http.Request, dst any) bool {
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		http.Error(w, "invalid json: "+err.Error(), http.StatusBadRequest)
		return false
	}
	return true
}

// decodeOptional mirrors the decoder for a body a caller may leave out.
func decodeOptional(w http.ResponseWriter, r *http.Request, dst any) bool {
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil && !errors.Is(err, io.EOF) {
		http.Error(w, "invalid json: "+err.Error(), http.StatusBadRequest)
		return false
	}
	return true
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(v)
}

// Credentials are ambient: a stored session, or a ZAE_TOKEN in the shell
// running `go test`, would change what these tests see. Point the credentials
// file at a directory that starts empty and cannot be the developer's own.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "zae-platform-test-config-")
	if err != nil {
		panic(err)
	}
	os.Setenv("XDG_CONFIG_HOME", dir)
	os.Unsetenv(instance.TokenEnv)
	code := m.Run()
	os.RemoveAll(dir) // os.Exit skips defers
	os.Exit(code)
}

// run executes `zae platform …` with stdin input and a terminal, or not.
func run(t *testing.T, input string, terminal bool, args ...string) (code int, out, errs string) {
	t.Helper()
	var ob, eb bytes.Buffer
	stdout, stderr, stdin = &ob, &eb, strings.NewReader(input)
	canAsk = func() bool { return terminal }
	pollInterval = time.Millisecond
	defer func() {
		stdout, stderr, stdin = os.Stdout, os.Stderr, os.Stdin
		canAsk, pollInterval = stdinIsTerminal, 2*time.Second
	}()
	return Run(args), ob.String(), eb.String()
}

func regexpLine(out, re string) bool { return regexp.MustCompile("(?m)" + re).MatchString(out) }

func TestStatusRendersThePlatformAndItsWorkloads(t *testing.T) {
	p, srv := newPortal(t)
	p.token = "admin-bearer"
	t.Setenv(instance.TokenEnv, "admin-bearer")

	code, out, errs := run(t, "", false, "status", "--url", srv.URL)
	if code != exitcode.OK {
		t.Fatalf("want 0, got %d\n%s\n%s", code, out, errs)
	}
	for _, s := range []string{
		"version      1.4.0 — pinned",
		"channel      stable",
		"update mode  manual — an update is applied when someone asks for it",
		"phase        Ready",
		"running      1.4.0",
		"1.5.0 available — apply it with: zae platform update --apply --url " + srv.URL,
		"host         media.example.org",
		"NAME", "GROUP", "IMAGE", "READY", "PHASE", "REASON",
		// The section that replaced "Not covered here": what is in charge,
		// and the one path that changes it.
		"the operator's controller",
		"version      v0.4.1",
		"image        ghcr.io/example/operator:v0.4.1",
		"installed    OLM — a subscription the cluster manages",
		"update       v0.5.0 available",
		"observed     2026-09-22T08:00:00Z",
		"Updated outside the platform: approve the update in its OLM subscription.",
	} {
		if !strings.Contains(out, s) {
			t.Errorf("status lacks %q:\n%s", s, out)
		}
	}
	// The tag, and the head of a digest where there is no tag.
	if !regexpLine(out, `chino-api\s+platform\s+1\.4\.0\s+2/2\s+ready`) {
		t.Errorf("chino-api row:\n%s", out)
	}
	if !regexpLine(out, `katalog-api\s+platform\s+sha256:a{12}\s+0/1\s+degraded\s+ImagePullBackOff`) {
		t.Errorf("katalog-api row (short digest, reason):\n%s", out)
	}
	if !regexpLine(out, `example-worker\s+addon:example\s+2\.0\.0\s+1/1`) {
		t.Errorf("addon row:\n%s", out)
	}
	if !regexpLine(out, `leftover\s+other\s+latest\s+1/1`) {
		t.Errorf("unclaimed row, image with no tag:\n%s", out)
	}
	// Platform first, addons after, unclaimed last — whatever order the
	// portal listed them in.
	order := []string{"chino-api", "katalog-api", "postgres", "example-worker", "leftover"}
	at := -1
	for _, name := range order {
		i := strings.Index(out, "\n"+name)
		if i <= at {
			t.Fatalf("%s is out of order (platform, addon, unclaimed):\n%s", name, out)
		}
		at = i
	}
	if p.called("GET "+operatorPath) != 1 {
		t.Fatalf("status must read the console once: %v", p.calls)
	}
}

// A portal that manages no workloads at all — not running in a cluster —
// exits 3, in the portal's own words.
func TestStatusWithoutAnOperatorConsole(t *testing.T) {
	p, srv := newPortal(t)
	p.available = false
	code, out, errs := run(t, "", false, "status", "--url", srv.URL)
	if code != exitcode.NotOffered {
		t.Errorf("want 3, got %d\n%s\n%s", code, out, errs)
	}
	if !strings.Contains(errs, "not offered:") || !strings.Contains(errs, noManagement) {
		t.Errorf("the note must be printed, got %q", errs)
	}
	if strings.Contains(out, "NAME") {
		t.Errorf("no table without a console:\n%s", out)
	}

	// --json still prints the portal's document, and still exits 3.
	code, out, _ = run(t, "", false, "status", "--url", srv.URL, "--json")
	if code != exitcode.NotOffered {
		t.Errorf("--json: want 3, got %d", code)
	}
	var doc map[string]any
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Errorf("--json: not JSON: %v (%q)", err, out)
	}
}

// directMode is a portal in a cluster with no operator resource: it lists
// the namespace's Deployments, and restarts and scales them itself.
func directMode(p *fakePortal) {
	p.op = Operator{Present: false, Note: "no operator detected — managing deployments directly"}
	for i := range p.workloads {
		p.workloads[i].OperatorManaged = false
		if p.workloads[i].Group == GroupPlatform {
			p.workloads[i].Group = GroupOther
		}
	}
}

// Direct mode is the console all the same — the portal acts on the
// Deployments themselves — so status shows the workloads, and restart and
// scale go through. Only what the operator's resource holds is missing.
func TestDirectMode(t *testing.T) {
	p, srv := newPortal(t)
	directMode(p)
	code, out, errs := run(t, "", false, "status", "--url", srv.URL)
	if code != exitcode.OK {
		t.Fatalf("status in direct mode: want 0, got %d\n%s\n%s", code, out, errs)
	}
	for _, s := range []string{
		srv.URL + " — the platform · direct mode",
		"operator     none — no operator detected — managing deployments directly",
		"restart and scale act on the Deployments directly",
		"NAME", "chino-api",
	} {
		if !strings.Contains(out, s) {
			t.Errorf("status lacks %q:\n%s", s, out)
		}
	}
	for _, s := range []string{"version ", "verified", "the operator's controller"} {
		if strings.Contains(out, s) {
			t.Errorf("there is no operator to report %q of:\n%s", s, out)
		}
	}
	if code, out, _ := run(t, "", false, "status", "--url", srv.URL, "--json"); code != exitcode.OK || !strings.Contains(out, `"present":false`) {
		t.Errorf("--json in direct mode: want 0 and the portal's document, got %d %q", code, out)
	}

	if code, out, errs := run(t, "", false, "restart", "chino-api", "--url", srv.URL, "--yes"); code != exitcode.OK || p.called("POST "+operatorPath+"/instances/chino-api/restart") != 1 {
		t.Fatalf("restart in direct mode: want 0 and one restart, got %d\n%s\n%s", code, out, errs)
	}
	if code, out, errs := run(t, "", false, "scale", "chino-api", "3", "--url", srv.URL, "--yes"); code != exitcode.OK || p.called("POST "+operatorPath+"/instances/chino-api/scale") != 1 {
		t.Fatalf("scale in direct mode: want 0 and one scale, got %d\n%s\n%s", code, out, errs)
	}
	// A wait follows the Deployment as it would with an operator.
	restarted := 0
	p.onWrite = func(p *fakePortal) { restarted = p.reads }
	p.onGet = func(p *fakePortal, n int) {
		if restarted > 0 && n > restarted+1 {
			p.ready()
		}
	}
	if code, out, errs := run(t, "", false, "restart", "chino-api", "--url", srv.URL, "--yes", "--wait", "--timeout", "10s"); code != exitcode.OK || !strings.Contains(out, "chino-api is ready") {
		t.Fatalf("restart --wait in direct mode: want 0, got %d\n%s\n%s", code, out, errs)
	}

	writes := len(p.calls)
	for _, args := range [][]string{
		{"update", "--url", srv.URL, "--mode", "auto", "--yes"},
		{"verify", "--url", srv.URL, "--yes"},
		{"controller", "--url", srv.URL},
	} {
		code, _, errs := run(t, "", false, args...)
		if code != exitcode.NotOffered || !strings.Contains(errs, "direct mode") {
			t.Errorf("%v in direct mode: want 3 naming direct mode, got %d %q", args, code, errs)
		}
	}
	for _, c := range p.calls[writes:] {
		if !strings.HasPrefix(c, "GET ") {
			t.Fatalf("nothing is written without an operator to write to: %v", p.calls[writes:])
		}
	}
}

// --json is the portal's own document: a script reads the API's shape, not
// zae's rendering of it.
func TestStatusJSONIsThePortalsOwnDocument(t *testing.T) {
	_, srv := newPortal(t)
	code, out, errs := run(t, "", false, "status", "--url", srv.URL, "--json")
	if code != exitcode.OK {
		t.Fatalf("want 0, got %d %s", code, errs)
	}
	var got Console
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("--json is not the console document: %v\n%s", err, out)
	}
	if !got.Available || !got.Operator.Present || got.Operator.AvailableUpdate != "1.5.0" {
		t.Errorf("--json lost fields: %+v", got.Operator)
	}
	if len(got.Instances) != 5 || got.Instances[0].Name != "chino-api" || !got.Instances[0].OperatorManaged {
		t.Errorf("--json lost the workloads: %+v", got.Instances)
	}
	if !got.Instances[4].Protected {
		t.Errorf("--json lost `protected`: %+v", got.Instances[4])
	}
	// --json carries the same controller fields the rendering does, so a
	// script watching for a newer controller reads them from here.
	c := got.Operator.Controller
	if c == nil || c.Version != "v0.4.1" || c.Source != SourceOLM || c.AvailableUpdate != "v0.5.0" ||
		c.Image != "ghcr.io/example/operator:v0.4.1" || c.ObservedAt == "" {
		t.Errorf("--json lost the controller: %+v", c)
	}
	// Nothing of the rendering leaks into the machine-readable form.
	for _, s := range []string{"NAME", "Updated outside the platform", "— pinned"} {
		if strings.Contains(out, s) {
			t.Errorf("--json carries rendered text %q:\n%s", s, out)
		}
	}
}

// Each install source sends a reader to a DIFFERENT place, which is the only
// reason the operator reports the source at all. Naming the wrong one is worse
// than naming none: it sends an administrator to a subscription that does not
// exist, or to a manifest that did not install this cluster.
func TestStatusNamesTheUpgradePathForEverySource(t *testing.T) {
	cases := []struct {
		name       string
		controller *Controller
		installed  string
		path       string
	}{
		{"olm", &Controller{Version: "v0.4.1", Image: "ghcr.io/example/operator:v0.4.1", Source: SourceOLM},
			"installed    OLM — a subscription the cluster manages",
			"Updated outside the platform: approve the update in its OLM subscription."},
		{"manifest", &Controller{Version: "v0.4.1", Image: "ghcr.io/example/operator:v0.4.1", Source: SourceManifest},
			"installed    its install manifest",
			"Updated outside the platform: apply the pinned install manifest, usually through the deployment repository that holds it."},
		{"appliance", &Controller{Version: "v0.4.1", Image: "ghcr.io/example/operator:v0.4.1", Source: SourceAppliance},
			"installed    the appliance",
			"Updated outside the platform: update the appliance — its own update carries the controller."},
		{"unknown", &Controller{Version: "v0.4.1", Image: "ghcr.io/example/operator:v0.4.1", Source: SourceUnknown},
			"installed    not reported",
			"Updated outside the platform: update it where it was installed from — an OLM subscription, the install manifest, or the appliance."},
		// A source this zae has not heard of is shown, not erased: not knowing
		// the word is not the same as the word being untrue.
		{"a source zae does not know", &Controller{Version: "v0.4.1", Image: "ghcr.io/example/operator:v0.4.1", Source: "helm"},
			"installed    helm",
			"Updated outside the platform: update it where it was installed from (helm)."},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p, srv := newPortal(t)
			p.op.Controller = c.controller
			code, out, errs := run(t, "", false, "status", "--url", srv.URL)
			if code != exitcode.OK {
				t.Fatalf("want 0, got %d\n%s\n%s", code, out, errs)
			}
			for _, want := range []string{"the operator's controller", "version      v0.4.1", c.installed, c.path} {
				if !strings.Contains(out, want) {
					t.Errorf("status lacks %q:\n%s", want, out)
				}
			}
			// A status is a read, whatever it says about the controller.
			for _, call := range p.calls {
				if !strings.HasPrefix(call, "GET ") {
					t.Errorf("status wrote something: %v", p.calls)
				}
			}
		})
	}
}

// What the controller reports about updates is information, never a step: an
// update on the channel is named, and what applies it is the line after it.
//
// Two different facts arrive in that one field, and they cannot share a
// sentence. A version is a point you are on or are not on. A channel tag is a
// name that outlives every image it points at — live, an install running
// :sha-19ea431 against a channel serving :latest read "latest available",
// which looks like a version number and names nothing to compare against.
func TestStatusControllerUpdateLine(t *testing.T) {
	cases := map[string]struct {
		version, update string
		want            string
	}{
		"something newer":              {"v0.4.1", "v0.5.0", "update       v0.5.0 available"},
		"a bare semver":                {"1.4.0", "1.5.0", "update       1.5.0 available"},
		"a pre-release":                {"1.4.0", "2.0.0-rc1", "update       2.0.0-rc1 available"},
		"the channel offers what runs": {"v0.4.1", "v0.4.1", "update       v0.4.1 — already running"},
		// The live case: pinned to a commit image, following a moving tag.
		"a moving channel tag":       {"sha-19ea431", "latest", `update       the "latest" channel now serves a different image`},
		"any other moving tag":       {"sha-19ea431", "edge", `update       the "edge" channel now serves a different image`},
		"a channel tag named stable": {"sha-19ea431", "stable", `update       the "stable" channel now serves a different image`},
		// Not "none offered": an operator installed from a manifest may never
		// look, and claiming a check that did not run is a lie about a fact.
		"nothing reported": {"v0.4.1", "", "update       none reported"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			p, srv := newPortal(t)
			p.op.Controller = &Controller{Version: c.version, Image: "ghcr.io/example/operator:" + c.version,
				Source: SourceOLM, AvailableUpdate: c.update}
			_, out, _ := run(t, "", false, "status", "--url", srv.URL)
			if !strings.Contains(out, c.want) {
				t.Errorf("status lacks %q:\n%s", c.want, out)
			}
			if strings.Contains(out, "zae platform controller update") {
				t.Errorf("zae must not offer a command that updates the controller:\n%s", out)
			}
			// A moving tag must never be rendered as a version, whichever
			// branch produced the line.
			if !versionLike(c.update) && c.update != "" && strings.Contains(out, c.update+" available") {
				t.Errorf("%q is a channel tag and must not read as a version:\n%s", c.update, out)
			}
		})
	}
}

// The rule that separates the two wordings, on its own. `v` and a digit is the
// release convention; dotted numbers are a release too; everything else is a
// name that outlives the images it points at.
func TestVersionLike(t *testing.T) {
	versions := []string{"v0.5.0", "v1", "V2.0.0", "1.5.0", "1.5", "2.0.0-rc1", "1.4.0+build.7"}
	moving := []string{"latest", "stable", "edge", "main", "nightly", "sha-19ea431", "1", "v", "", "  ",
		"release-1.5", "latest.1"}
	for _, v := range versions {
		if !versionLike(v) {
			t.Errorf("versionLike(%q) = false, want true", v)
		}
	}
	for _, m := range moving {
		if versionLike(m) {
			t.Errorf("versionLike(%q) = true, want false", m)
		}
	}
}

// An operator older than the field reports nothing. Silence would read as
// "there is no controller", so the status says what it cannot say — and where
// the thing it cannot see is updated, which has not changed.
func TestStatusWhenTheOperatorReportsNoController(t *testing.T) {
	for name, prepare := range map[string]func(p *fakePortal){
		"no controller at all":      func(p *fakePortal) { p.op.Controller = nil },
		"a controller with nothing": func(p *fakePortal) { p.op.Controller = &Controller{} },
		"a portal that predates it": func(p *fakePortal) { p.legacy = true },
	} {
		t.Run(name, func(t *testing.T) {
			p, srv := newPortal(t)
			prepare(p)
			code, out, errs := run(t, "", false, "status", "--url", srv.URL)
			if code != exitcode.OK {
				t.Fatalf("a status is still a status: %d\n%s\n%s", code, out, errs)
			}
			for _, want := range []string{
				"the operator's controller",
				"not reported by this operator, so zae cannot say what version is in charge",
				"Updated outside the platform: update it where it was installed from",
			} {
				if !strings.Contains(out, want) {
					t.Errorf("status lacks %q:\n%s", want, out)
				}
			}
			// Nothing invented to fill the gap.
			if strings.Contains(out, "installed    ") || strings.Contains(out, "version      unknown") {
				t.Errorf("an unreported controller must not render fields:\n%s", out)
			}
		})
	}
}

// The focused view is the same section on its own, for a script.
func TestControllerCommand(t *testing.T) {
	p, srv := newPortal(t)
	code, out, errs := run(t, "", false, "controller", "--url", srv.URL)
	if code != exitcode.OK {
		t.Fatalf("want 0, got %d\n%s\n%s", code, out, errs)
	}
	for _, want := range []string{
		srv.URL + " — the operator's controller",
		"version      v0.4.1",
		"image        ghcr.io/example/operator:v0.4.1",
		"installed    OLM — a subscription the cluster manages",
		"update       v0.5.0 available",
		"Updated outside the platform: approve the update in its OLM subscription.",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("controller lacks %q:\n%s", want, out)
		}
	}
	// It is a read: the workload table belongs to status, and no write exists.
	if strings.Contains(out, "NAME") {
		t.Errorf("the focused view prints only the controller:\n%s", out)
	}
	if p.called("GET "+operatorPath) != 1 || len(p.calls) != 1 {
		t.Errorf("controller reads once and writes nothing: %v", p.calls)
	}
}

// --json is the portal's own sub-document, and always an object: a script
// addresses .version the same way against an instance that reports nothing.
func TestControllerJSONIsThePortalsOwnDocument(t *testing.T) {
	_, srv := newPortal(t)
	code, out, errs := run(t, "", false, "controller", "--url", srv.URL, "--json")
	if code != exitcode.OK {
		t.Fatalf("want 0, got %d %s", code, errs)
	}
	var got Controller
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("--json is not the controller document: %v\n%s", err, out)
	}
	if got.Version != "v0.4.1" || got.Source != SourceOLM || got.AvailableUpdate != "v0.5.0" ||
		got.Image != "ghcr.io/example/operator:v0.4.1" || got.ObservedAt == "" {
		t.Errorf("--json lost fields: %+v", got)
	}
	for _, s := range []string{"installed", "Updated outside the platform"} {
		if strings.Contains(out, s) {
			t.Errorf("--json carries rendered text %q:\n%s", s, out)
		}
	}

	// An instance that reports no controller: still an object, and exit 3 —
	// not offered BY THIS INSTANCE is a state a script can branch on.
	p2, srv2 := newPortal(t)
	p2.op.Controller = nil
	code, out, errs = run(t, "", false, "controller", "--url", srv2.URL, "--json")
	if code != exitcode.NotOffered {
		t.Fatalf("want 3, got %d\n%s\n%s", code, out, errs)
	}
	var empty map[string]any
	if err := json.Unmarshal([]byte(out), &empty); err != nil || len(empty) != 0 {
		t.Errorf("--json must stay an object: %v (%q)", err, out)
	}
	if !strings.Contains(errs, "does not report the operator's controller") {
		t.Errorf("the reason must be said: %q", errs)
	}
}

// Typing an upgrade is the likeliest mistake here, so the refusal answers the
// question behind it instead of "unknown argument".
func TestControllerTakesNoArgumentsAndSaysWhereTheUpgradeHappens(t *testing.T) {
	p, srv := newPortal(t)
	for _, args := range [][]string{
		{"controller", "update", "--url", srv.URL},
		{"controller", "--url", srv.URL, "upgrade"},
	} {
		code, out, errs := run(t, "", true, args...)
		if code != exitcode.Usage {
			t.Errorf("%v: want 2, got %d\n%s\n%s", args, code, out, errs)
		}
		for _, want := range []string{"nothing in zae updates it", "OLM subscription", "install manifest", "appliance"} {
			if !strings.Contains(errs, want) {
				t.Errorf("%v: the refusal lacks %q: %q", args, want, errs)
			}
		}
	}
	if len(p.calls) != 0 {
		t.Errorf("a usage error must reach no instance: %v", p.calls)
	}
	// And the command list says the same thing.
	if _, out, _ := run(t, "", false, "help"); !strings.Contains(out, "zae platform controller --url") ||
		!strings.Contains(out, "There is no command that updates it") {
		t.Errorf("the help must offer controller and refuse to update it:\n%s", out)
	}
}

// An instance with no console to drive cannot answer this either, and says so
// the same way status does — in the portal's own words.
func TestControllerWithoutAnOperatorConsole(t *testing.T) {
	p, srv := newPortal(t)
	p.op = Operator{Present: false, Note: "no operator detected — managing deployments directly"}
	code, out, errs := run(t, "", false, "controller", "--url", srv.URL)
	if code != exitcode.NotOffered {
		t.Fatalf("want 3, got %d\n%s\n%s", code, out, errs)
	}
	if !strings.Contains(errs, "no operator detected") {
		t.Errorf("the portal's own note must be printed: %q", errs)
	}
	if strings.Contains(out, "version") {
		t.Errorf("nothing to report, nothing rendered:\n%s", out)
	}
}

func TestUpdateVersionChannelAndMode(t *testing.T) {
	p, srv := newPortal(t)
	code, out, errs := run(t, "", false, "update", "--url", srv.URL,
		"--version", "1.6.0", "--channel", "edge", "--mode", "auto", "--yes")
	if code != exitcode.OK {
		t.Fatalf("want 0, got %d\n%s\n%s", code, out, errs)
	}
	want := map[string]any{"version": "1.6.0", "channel": "edge", "updateMode": "auto"}
	if got := p.body(t, "PATCH "+operatorPath, 0); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("PATCH body:\n got %v\nwant %v", got, want)
	}
	if p.called("POST "+applyPath) != 0 {
		t.Fatalf("no --apply, so apply-update must not be called: %v", p.calls)
	}
	for _, s := range []string{"version      1.4.0 → 1.6.0", "channel      stable → edge", "update mode  manual → auto"} {
		if !strings.Contains(out, s) {
			t.Errorf("the change summary lacks %q:\n%s", s, out)
		}
	}
}

// --version "" takes the pin off; not passing --version at all leaves it
// alone. The difference has to survive to the request body.
func TestUpdateCanTakeThePinOff(t *testing.T) {
	p, srv := newPortal(t)
	code, out, errs := run(t, "", false, "update", "--url", srv.URL, "--version", "", "--yes")
	if code != exitcode.OK {
		t.Fatalf("want 0, got %d\n%s\n%s", code, out, errs)
	}
	body := p.body(t, "PATCH "+operatorPath, 0)
	if v, ok := body["version"]; !ok || v != "" {
		t.Fatalf("--version \"\" must be sent as an empty version: %v", body)
	}
	if len(body) != 1 {
		t.Fatalf("only what was asked for is sent: %v", body)
	}
	if !strings.Contains(out, "1.4.0 → latest") {
		t.Errorf("taking the pin off is `latest`:\n%s", out)
	}
}

func TestUpdateApply(t *testing.T) {
	p, srv := newPortal(t)
	code, out, errs := run(t, "", false, "update", "--url", srv.URL, "--apply", "--yes")
	if code != exitcode.OK {
		t.Fatalf("want 0, got %d\n%s\n%s", code, out, errs)
	}
	if p.called("POST "+applyPath) != 1 || p.called("PATCH "+operatorPath) != 0 {
		t.Fatalf("--apply alone posts apply-update and patches nothing: %v", p.calls)
	}
	if !strings.Contains(out, "version      1.4.0 → 1.5.0") {
		t.Errorf("--apply must name the version it pins:\n%s", out)
	}
	if !strings.Contains(out, "rolls") {
		t.Errorf("a version change rolls the workloads the operator manages:\n%s", out)
	}

	// Nothing discovered: say so before writing, not after a 400.
	p2, srv2 := newPortal(t)
	p2.op.AvailableUpdate = ""
	code, _, errs = run(t, "", false, "update", "--url", srv2.URL, "--apply", "--yes")
	if code != exitcode.Failed || !strings.Contains(errs, "no update to apply") {
		t.Fatalf("no update: want 1, got %d %q", code, errs)
	}
	if p2.called("POST "+applyPath) != 0 {
		t.Fatalf("nothing to apply must not be posted: %v", p2.calls)
	}
}

// --mode auto with --apply is not a contradiction: what the operator does by
// itself from now on, and what it is pinned to now, are different questions.
func TestUpdateApplyWithModeIsAllowed(t *testing.T) {
	p, srv := newPortal(t)
	code, out, errs := run(t, "", false, "update", "--url", srv.URL, "--apply", "--mode", "auto", "--yes")
	if code != exitcode.OK {
		t.Fatalf("want 0, got %d\n%s\n%s", code, out, errs)
	}
	if body := p.body(t, "PATCH "+operatorPath, 0); len(body) != 1 || body["updateMode"] != "auto" {
		t.Fatalf("the patch carries only the mode: %v", body)
	}
	if p.called("POST "+applyPath) != 1 {
		t.Fatalf("the update is still applied: %v", p.calls)
	}
}

func TestUpdateRefusesContradictions(t *testing.T) {
	p, srv := newPortal(t)
	for name, args := range map[string][]string{
		"nothing asked":     {"update", "--url", srv.URL, "--yes"},
		"apply and version": {"update", "--url", srv.URL, "--apply", "--version", "1.6.0", "--yes"},
		"apply and channel": {"update", "--url", srv.URL, "--apply", "--channel", "edge", "--yes"},
		"unknown mode":      {"update", "--url", srv.URL, "--mode", "sometimes", "--yes"},
		"empty channel":     {"update", "--url", srv.URL, "--channel", "  ", "--yes"},
		"no url":            {"update", "--version", "1.6.0", "--yes"},
		"a positional":      {"update", "everything", "--url", srv.URL, "--version", "1.6.0", "--yes"},
		"zero timeout":      {"update", "--url", srv.URL, "--apply", "--yes", "--wait", "--timeout", "0"},
	} {
		code, _, errs := run(t, "", false, args...)
		if code != exitcode.Usage {
			t.Errorf("%s: want 2, got %d %q", name, code, errs)
		}
	}
	if len(p.calls) != 0 {
		t.Fatalf("a contradiction must not reach the portal: %v", p.calls)
	}
}

// zae asks only a person. Without a terminal on stdin the invocation needs
// --yes, and fails as usage before anything is written.
func TestUpdateWillNotAskWithoutATerminal(t *testing.T) {
	p, srv := newPortal(t)
	code, _, errs := run(t, "y\n", false, "update", "--url", srv.URL, "--apply")
	if code != exitcode.Usage || !strings.Contains(errs, "stdin is not a terminal") {
		t.Fatalf("want 2 saying so, got %d %q", code, errs)
	}
	if len(p.calls) != 0 {
		t.Fatalf("nothing may be read or written first: %v", p.calls)
	}

	// With a terminal, the question is asked — and a no changes nothing.
	code, out, _ := run(t, "n\n", true, "update", "--url", srv.URL, "--apply")
	if code != exitcode.Failed || !strings.Contains(out, "nothing changed") {
		t.Fatalf("declined: want 1, got %d\n%s", code, out)
	}
	if !strings.Contains(out, "apply this to "+srv.URL+"? [y/N]") {
		t.Errorf("the question must name the instance:\n%s", out)
	}
	if p.called("POST "+applyPath) != 0 {
		t.Fatalf("a declined update must not be applied: %v", p.calls)
	}

	// And a yes goes through, after the summary.
	code, out, _ = run(t, "y\n", true, "update", "--url", srv.URL, "--apply")
	if code != exitcode.OK || p.called("POST "+applyPath) != 1 {
		t.Fatalf("confirmed: want 0 and one apply, got %d %v\n%s", code, p.calls, out)
	}
	if strings.Index(out, "version      1.4.0 → 1.5.0") > strings.Index(out, "apply this to") {
		t.Errorf("what changes must be printed before the question:\n%s", out)
	}
}

func TestUpdateWaitsUntilTheVersionIsRunningAndEverythingIsReady(t *testing.T) {
	p, srv := newPortal(t)
	// The operator needs three reads to report the new version, and the
	// rollout another two after that.
	after := 0
	p.onWrite = func(p *fakePortal) { after = p.reads }
	p.onGet = func(p *fakePortal, n int) {
		if after == 0 {
			return
		}
		switch {
		case n >= after+5:
			p.op.Phase, p.op.CurrentVersion, p.op.AvailableUpdate = "Ready", "1.5.0", ""
			p.op.ObservedGeneration = p.op.Generation
			p.ready()
		case n >= after+3:
			// The version is reported, and every workload reads ready — but the
			// operator has not reconciled this write yet. Before generations,
			// this is where a wait declared victory.
			p.op.Phase, p.op.CurrentVersion = "Reconciling", "1.5.0"
			p.readyCounters()
		default:
			p.op.Phase = "Reconciling"
		}
	}
	code, out, errs := run(t, "", false, "update", "--url", srv.URL, "--apply", "--yes", "--wait", "--timeout", "10s")
	if code != exitcode.OK {
		t.Fatalf("want 0, got %d\n%s\n%s", code, out, errs)
	}
	for _, s := range []string{
		"waiting for the platform to report 1.5.0",
		"the platform reports 1.5.0, and every workload the operator manages is ready",
	} {
		if !strings.Contains(out, s) {
			t.Errorf("the wait lacks %q:\n%s", s, out)
		}
	}
	if !strings.Contains(out, "katalog-api 0/1 degraded: ImagePullBackOff") {
		t.Errorf("progress must name what is not ready yet:\n%s", out)
	}
	// Sparingly: a line per change of state, not per poll.
	if lines := strings.Count(out, "\n  "); lines > 6 {
		t.Errorf("%d progress lines is not sparing:\n%s", lines, out)
	}
}

func TestUpdateWaitTimesOut(t *testing.T) {
	p, srv := newPortal(t)
	p.onWrite = func(p *fakePortal) { p.op.Phase, p.op.CurrentVersion = "Reconciling", "1.4.0" }
	code, out, errs := run(t, "", false, "update", "--url", srv.URL, "--apply", "--yes", "--wait", "--timeout", "40ms")
	if code != exitcode.Failed {
		t.Fatalf("want 1, got %d\n%s\n%s", code, out, errs)
	}
	for _, s := range []string{"still waiting for", "1.5.0", "katalog-api 0/1 degraded: ImagePullBackOff"} {
		if !strings.Contains(errs, s) {
			t.Errorf("the timeout must say what was not ready, lacks %q: %q", s, errs)
		}
	}
}

func TestRestartAndScale(t *testing.T) {
	p, srv := newPortal(t)
	code, out, errs := run(t, "", true, "restart", "chino-api", "--url", srv.URL, "--yes")
	if code != exitcode.OK {
		t.Fatalf("restart: want 0, got %d\n%s\n%s", code, out, errs)
	}
	if p.called("POST "+operatorPath+"/instances/chino-api/restart") != 1 {
		t.Fatalf("restart was not posted once: %v", p.calls)
	}
	if !strings.Contains(out, "chino-api — platform · 1.4.0 · 2/2 ready") {
		t.Errorf("the workload must be described first:\n%s", out)
	}

	// scale sends exactly the body the portal decodes — it refuses any other.
	code, out, errs = run(t, "", true, "scale", "chino-api", "3", "--url", srv.URL, "--yes")
	if code != exitcode.OK {
		t.Fatalf("scale: want 0, got %d\n%s\n%s", code, out, errs)
	}
	if body := p.body(t, "POST "+operatorPath+"/instances/chino-api/scale", 0); len(body) != 1 || body["replicas"] != float64(3) {
		t.Fatalf("scale body: %v", body)
	}

	// The question names both counts, and a no scales nothing.
	p2, srv2 := newPortal(t)
	code, out, _ = run(t, "n\n", true, "scale", "chino-api", "5", "--url", srv2.URL)
	if code != exitcode.Failed || !strings.Contains(out, "scale chino-api from 2 to 5 on "+srv2.URL+"? [y/N]") {
		t.Fatalf("declined scale: want 1 with the question, got %d\n%s", code, out)
	}
	if p2.called("POST "+operatorPath+"/instances/chino-api/scale") != 0 {
		t.Fatalf("a declined scale must not be posted: %v", p2.calls)
	}
}

// The platform owns the rule and its wording. zae sends the call and reports
// the refusal it gets, rather than inventing a policy of its own.
func TestProtectedWorkloadIsRefusedByThePlatform(t *testing.T) {
	for action, refusal := range map[string]string{
		"restart": `"postgres" is a protected (stateful) service and cannot be restarted from here`,
		"scale":   `"postgres" is a protected (stateful) service and cannot be scaled from here`,
	} {
		_, srv := newPortal(t)
		args := []string{action, "postgres", "--url", srv.URL, "--yes"}
		if action == "scale" {
			args = []string{action, "postgres", "2", "--url", srv.URL, "--yes"}
		}
		code, out, errs := run(t, "", true, args...)
		if code != exitcode.Failed {
			t.Errorf("%s protected: want 1, got %d %q", action, code, errs)
		}
		if !strings.Contains(errs, refusal) {
			t.Errorf("%s protected: the platform's own reason must be printed, got %q", action, errs)
		}
		if !strings.Contains(out, "protected by the platform") {
			t.Errorf("%s protected: the workload line must say so:\n%s", action, out)
		}
		// It is refused, so there is nothing to confirm — and asking anyway,
		// on a terminal, without --yes, still ends in the platform's reason.
		code, out, errs = run(t, "", true, args[:len(args)-1]...)
		if code != exitcode.Failed || strings.Contains(out, "[y/N]") {
			t.Errorf("%s protected: no question for a call that changes nothing: %d\n%s\n%s", action, code, out, errs)
		}
	}
}

func TestUnknownWorkloadIsNotOffered(t *testing.T) {
	p, srv := newPortal(t)
	for _, args := range [][]string{
		{"restart", "nosuch", "--url", srv.URL, "--yes"},
		{"scale", "nosuch", "2", "--url", srv.URL, "--yes"},
	} {
		code, _, errs := run(t, "", false, args...)
		if code != exitcode.NotOffered {
			t.Errorf("%v: want 3, got %d %q", args, code, errs)
		}
		if !strings.Contains(errs, `runs no workload named "nosuch"`) {
			t.Errorf("%v: %q", args, errs)
		}
	}
	if n := p.called("POST " + operatorPath + "/instances/nosuch/restart"); n != 0 {
		t.Fatalf("an unknown workload must not be written to: %v", p.calls)
	}
}

func TestScaleWaitsForTheReplicaCount(t *testing.T) {
	p, srv := newPortal(t)
	p.onGet = func(p *fakePortal, n int) {
		if p.called("POST "+operatorPath+"/instances/chino-api/scale") > 0 && n > 3 {
			p.ready()
		}
	}
	code, out, errs := run(t, "", false, "scale", "chino-api", "4", "--url", srv.URL, "--yes", "--wait", "--timeout", "10s")
	if code != exitcode.OK {
		t.Fatalf("want 0, got %d\n%s\n%s", code, out, errs)
	}
	if !strings.Contains(out, "chino-api runs 4") {
		t.Errorf("the wait must end by saying so:\n%s", out)
	}

	// And a restart waits for the workload to come back.
	p2, srv2 := newPortal(t)
	restarted := 0
	p2.onWrite = func(p *fakePortal) { restarted = p.reads }
	p2.onGet = func(p *fakePortal, n int) {
		if restarted > 0 && n > restarted+2 {
			p.ready()
		}
	}
	code, out, errs = run(t, "", false, "restart", "chino-api", "--url", srv2.URL, "--yes", "--wait", "--timeout", "10s")
	if code != exitcode.OK || !strings.Contains(out, "chino-api is ready") {
		t.Fatalf("restart --wait: want 0, got %d\n%s\n%s", code, out, errs)
	}
	if !strings.Contains(out, "the cluster has not acted on this change yet") {
		t.Errorf("the wait must show the rollout it waited through:\n%s", out)
	}
}

// The live failure, in a test: a restart is asked for, the cluster has not
// acted on it yet, and every replica counter says ready — of the pod from
// before the restart. The wait must not believe them.
func TestRestartWaitsForTheNewRolloutAndNotForTheOldPods(t *testing.T) {
	p, srv := newPortal(t)
	restarted, done := 0, 0
	p.onWrite = func(p *fakePortal) {
		// Exactly what the cluster does: the spec moved, the counters did not.
		restarted = p.reads
	}
	p.onGet = func(p *fakePortal, n int) {
		if restarted > 0 && n >= restarted+3 {
			done = n
			p.ready()
		}
	}
	code, out, errs := run(t, "", false, "restart", "chino-api", "--url", srv.URL, "--yes", "--wait", "--timeout", "10s")
	if code != exitcode.OK {
		t.Fatalf("want 0, got %d\n%s\n%s", code, out, errs)
	}
	if !strings.Contains(out, "the cluster has not acted on this change yet") {
		t.Fatalf("the wait must refuse the pods from before the restart:\n%s", out)
	}
	if done == 0 || p.reads < done {
		t.Fatalf("the wait ended before the rollout was observed (reads=%d, rollout at %d)", p.reads, done)
	}
	// And it was not the old stamp it settled on.
	if wl := p.workload("chino-api"); wl.RestartedAt == "2026-09-20T08:00:00Z" {
		t.Errorf("the restart stamp must have moved: %q", wl.RestartedAt)
	}
	// Nothing about a readiness-gate-only wait is said, because this one is not.
	if strings.Contains(out, "readiness gate") {
		t.Errorf("an exact wait must not warn about a weaker one:\n%s", out)
	}
}

// The live sequence, exactly as it was measured on the demo: one replica, so
// the rollout surges — the new pod is created first, and while it starts up
// the cluster reports updated 1, ready 1, available 1 and observedGeneration
// caught up. Every one of those is the right number about the wrong pod. Only
// the total says so: 2 during the surge, 1 when the old pod is gone.
func TestRestartDoesNotFinishWhileTheOldPodIsStillThere(t *testing.T) {
	p, srv := newPortal(t)
	surging, finished := 0, 0
	p.onWrite = func(p *fakePortal) { surging = p.reads }
	p.onGet = func(p *fakePortal, n int) {
		switch {
		case surging == 0:
		case n >= surging+5:
			// The old pod is gone: one pod, from the new revision, available.
			finished = n
			p.ready()
		default:
			p.surge("chino-api")
		}
	}
	code, out, errs := run(t, "", false, "restart", "chino-api", "--url", srv.URL, "--yes", "--wait", "--timeout", "10s")
	if code != exitcode.OK {
		t.Fatalf("want 0, got %d\n%s\n%s", code, out, errs)
	}
	if finished == 0 || p.reads < finished {
		t.Fatalf("the wait ended during the surge (reads=%d, old pod gone at %d)\n%s", p.reads, finished, out)
	}
	if !strings.Contains(out, "the older ones are still there") {
		t.Fatalf("the wait must say what it is waiting for:\n%s", out)
	}
	// And it must have taken more than one look: a gate that passed on the
	// first reading is the bug, whatever it printed afterwards.
	if lines := strings.Count(out, "\n  "); lines < 2 {
		t.Errorf("the wait went through one state only:\n%s", out)
	}
}

// Ready and updated at the size asked for, with an old pod still running, is
// the exact state that used to pass. It must not, and it must be told apart
// from the states that legitimately do.
func TestSettledRules(t *testing.T) {
	base := func() Workload {
		return Workload{Name: "w", DesiredReplicas: 1, Replicas: pods(1), UpdatedReplicas: 1,
			ReadyReplicas: 1, AvailableReplicas: 1, Phase: PhaseReady, Generation: 5, ObservedGeneration: 5}
	}
	with := func(f func(*Workload)) Workload { w := base(); f(&w); return w }
	for name, tc := range map[string]struct {
		w    Workload
		want bool
	}{
		"rolled out":              {base(), true},
		"mid-surge, old pod left": {with(func(w *Workload) { w.Replicas = pods(2) }), false},
		"new pod not created yet": {with(func(w *Workload) { w.UpdatedReplicas, w.Replicas = 0, pods(1) }), false},
		"new pod not available":   {with(func(w *Workload) { w.AvailableReplicas = 0 }), false},
		"spec not acted on":       {with(func(w *Workload) { w.ObservedGeneration = 4 }), false},
		"stopped at zero":         {Workload{Name: "w", Replicas: pods(0), Phase: PhaseStopped, Generation: 2, ObservedGeneration: 2}, true},
		// Without the total, the same surge cannot be seen — which is why zae
		// says so rather than calling that wait exact.
		"surge is invisible without the total": {with(func(w *Workload) { w.Replicas = nil }), true},
		"degraded is never settled":            {with(func(w *Workload) { w.Phase = PhaseDegraded }), false},
	} {
		if got := tc.w.settled(); got != tc.want {
			t.Errorf("%s: settled() = %v, want %v (%s)", name, got, tc.want, tc.w.pending())
		}
	}
}

// A portal that reports generations but not the total pod count — the one zae
// shipped first — still works, and says which half it is missing.
func TestWaitNamesTheTotalItCannotSee(t *testing.T) {
	p, srv := newPortal(t)
	p.noTotal = true
	restarted := 0
	p.onWrite = func(p *fakePortal) { restarted = p.reads }
	p.onGet = func(p *fakePortal, n int) {
		if restarted > 0 && n > restarted+1 {
			p.ready()
		}
	}
	code, out, errs := run(t, "", false, "restart", "chino-api", "--url", srv.URL, "--yes", "--wait", "--timeout", "10s")
	if code != exitcode.OK {
		t.Fatalf("want 0, got %d\n%s\n%s", code, out, errs)
	}
	if !strings.Contains(out, "no total replica count") || !strings.Contains(out, "readiness gate") {
		t.Fatalf("the note must name the field it cannot see:\n%s", out)
	}
	if strings.Contains(out, "no rollout generation") {
		t.Errorf("this portal does report generations:\n%s", out)
	}
}

// Against a portal-api that predates the rollout fields, zae still works —
// and says, once, that its wait is the weaker one. Silently falling back is
// the thing that made the original bug invisible.
func TestWaitFallsBackAndSaysSoOnAnOlderPortal(t *testing.T) {
	p, srv := newPortal(t)
	p.legacy = true

	code, out, errs := run(t, "", false, "restart", "chino-api", "--url", srv.URL, "--yes", "--wait", "--timeout", "10s")
	if code != exitcode.OK {
		t.Fatalf("want 0, got %d\n%s\n%s", code, out, errs)
	}
	if !strings.Contains(out, "readiness gate") || !strings.Contains(out, "predates the exact wait") {
		t.Fatalf("zae must say the wait is weaker here:\n%s", out)
	}
	if n := strings.Count(out, "readiness gate"); n != 1 {
		t.Errorf("said %d times, want once:\n%s", n, out)
	}
	// The write still happened, and an update still works the same way.
	if p.called("POST "+operatorPath+"/instances/chino-api/restart") != 1 {
		t.Fatalf("the restart must still be sent: %v", p.calls)
	}
	p2, srv2 := newPortal(t)
	p2.legacy = true
	p2.onGet = func(p *fakePortal, n int) {
		if p.called("POST "+applyPath) > 0 {
			p.op.CurrentVersion, p.op.Phase = "1.5.0", "Ready"
			p.ready()
		}
	}
	code, out, errs = run(t, "", false, "update", "--url", srv2.URL, "--apply", "--yes", "--wait", "--timeout", "10s")
	if code != exitcode.OK || !strings.Contains(out, "readiness gate") {
		t.Fatalf("update against an older portal: want 0 with the note, got %d\n%s\n%s", code, out, errs)
	}
}

// --apply names the update it decided on, so the platform can refuse one that
// moved underneath rather than rolling to a version nobody chose.
func TestApplySendsTheVersionItDecidedOn(t *testing.T) {
	p, srv := newPortal(t)
	code, out, errs := run(t, "", false, "update", "--url", srv.URL, "--apply", "--yes")
	if code != exitcode.OK {
		t.Fatalf("want 0, got %d\n%s\n%s", code, out, errs)
	}
	body := p.body(t, "POST "+applyPath, 0)
	if body["version"] != "1.5.0" {
		t.Fatalf("--apply must name the update it read: %v", body)
	}

	// It moved between the read zae based its question on and the write that
	// answers it: the platform refuses, and zae reports that refusal with what
	// to do about it.
	p2, srv2 := newPortal(t)
	p2.beforeApply = func(p *fakePortal) { p.op.AvailableUpdate = "2.0.0-rc1" }
	code, out, errs = run(t, "", false, "update", "--url", srv2.URL, "--apply", "--yes")
	if code != exitcode.Failed {
		t.Fatalf("a moved update: want 1, got %d\n%s\n%s", code, out, errs)
	}
	for _, s := range []string{"2.0.0-rc1", "look again with: zae platform status"} {
		if !strings.Contains(errs, s) {
			t.Errorf("the refusal must carry %q: %q", s, errs)
		}
	}
	if p2.op.Version != "1.4.0" {
		t.Errorf("a refused apply must change nothing: %q", p2.op.Version)
	}
}

func TestScaleWaitTimesOut(t *testing.T) {
	_, srv := newPortal(t)
	code, out, errs := run(t, "", false, "scale", "chino-api", "4", "--url", srv.URL, "--yes", "--wait", "--timeout", "40ms")
	if code != exitcode.Failed {
		t.Fatalf("want 1, got %d\n%s\n%s", code, out, errs)
	}
	if !strings.Contains(errs, "still waiting for chino-api to run 4") {
		t.Errorf("the timeout must name what it waited for: %q", errs)
	}
}

func TestForbiddenUnreachableAndOldPortals(t *testing.T) {
	p, srv := newPortal(t)
	p.token = "the-admin-bearer"
	t.Setenv(instance.TokenEnv, "")
	code, _, errs := run(t, "", false, "status", "--url", srv.URL)
	if code != exitcode.Forbidden || !strings.Contains(errs, "supply a bearer via "+instance.TokenEnv) {
		t.Fatalf("no bearer: want 5 naming %s, got %d %q", instance.TokenEnv, code, errs)
	}
	// A write is refused the same way, and never reported as "not offered".
	code, _, errs = run(t, "", false, "restart", "chino-api", "--url", srv.URL, "--yes")
	if code != exitcode.Forbidden {
		t.Fatalf("refused write: want 5, got %d %q", code, errs)
	}

	code, _, errs = run(t, "", false, "status", "--url", "http://127.0.0.1:1")
	if code != exitcode.Undetermined || !strings.Contains(errs, "not concluding") {
		t.Fatalf("unreachable: want 4, got %d %q", code, errs)
	}

	old := httptest.NewServer(http.NotFoundHandler())
	defer old.Close()
	code, _, errs = run(t, "", false, "status", "--url", old.URL)
	if code != exitcode.NotOffered || !strings.Contains(errs, "does not serve "+operatorPath) {
		t.Fatalf("a portal without the console: want 3, got %d %q", code, errs)
	}
}

// The bearer comes from the session `zae login` stored for this instance —
// not from the developer's own credentials file, which these tests never read.
func TestTheBearerComesFromTheStoredSession(t *testing.T) {
	p, srv := newPortal(t)
	p.token = "stored-session-bearer"
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv(instance.TokenEnv, "")
	if err := creds.Put(srv.URL, creds.Entry{Issuer: "https://issuer.example.org", ClientID: "zae",
		AccessToken: "stored-session-bearer", RefreshToken: "r", Expiry: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	code, out, errs := run(t, "", false, "status", "--url", srv.URL)
	if code != exitcode.OK {
		t.Fatalf("want 0, got %d\n%s\n%s", code, out, errs)
	}
	if len(p.auth) == 0 || p.auth[0] != "Bearer stored-session-bearer" {
		t.Fatalf("the stored session must be sent: %q", p.auth)
	}
	// And the token is never printed.
	if strings.Contains(out+errs, "stored-session-bearer") {
		t.Fatalf("the bearer was printed:\n%s\n%s", out, errs)
	}
}

// An identity provider that gives no answer to a renewal has refused nothing:
// zae could not find out.
func TestARenewalWithNoAnswerIsNotForbidden(t *testing.T) {
	_, srv := newPortal(t)
	issuer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "down", http.StatusServiceUnavailable)
	}))
	t.Cleanup(issuer.Close)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv(instance.TokenEnv, "")
	if err := creds.Put(srv.URL, creds.Entry{Issuer: issuer.URL, ClientID: "zae",
		AccessToken: "old", RefreshToken: "r", Expiry: time.Now().Add(-time.Hour)}); err != nil {
		t.Fatal(err)
	}
	code, _, errs := run(t, "", false, "status", "--url", srv.URL)
	if code != exitcode.Undetermined || !strings.Contains(errs, "no answer from its identity provider") {
		t.Fatalf("want 4, got %d %q", code, errs)
	}
}

func TestUsageErrors(t *testing.T) {
	p, srv := newPortal(t)
	for name, args := range map[string][]string{
		"no command":          {},
		"unknown command":     {"upgrade"},
		"status with a name":  {"status", "chino-api", "--url", srv.URL},
		"restart without one": {"restart", "--url", srv.URL, "--yes"},
		"restart two":         {"restart", "a", "b", "--url", srv.URL, "--yes"},
		"scale without count": {"scale", "chino-api", "--url", srv.URL, "--yes"},
		"scale not a number":  {"scale", "chino-api", "many", "--url", srv.URL, "--yes"},
		"scale no url":        {"scale", "chino-api", "2", "--yes"},
		"not an address":      {"status", "--url", "media.example.org"},
	} {
		code, _, errs := run(t, "", false, args...)
		if code != exitcode.Usage {
			t.Errorf("%s: want 2, got %d %q", name, code, errs)
		}
	}
	if len(p.calls) != 0 {
		t.Fatalf("usage errors must not reach the portal: %v", p.calls)
	}
}

// Flags and positionals in any order, and `help` on stdout.
func TestArgumentOrderAndHelp(t *testing.T) {
	p, srv := newPortal(t)
	code, _, errs := run(t, "", true, "scale", "--url", srv.URL, "chino-api", "--yes", "3")
	if code != exitcode.OK {
		t.Fatalf("flags before positionals: want 0, got %d %q", code, errs)
	}
	if body := p.body(t, "POST "+operatorPath+"/instances/chino-api/scale", 0); body["replicas"] != float64(3) {
		t.Fatalf("scale body: %v", body)
	}
	code, out, _ := run(t, "", false, "help")
	if code != exitcode.OK || !strings.Contains(out, "zae platform status") {
		t.Fatalf("help: want 0 on stdout, got %d\n%s", code, out)
	}
}

func TestImageTag(t *testing.T) {
	for image, want := range map[string]string{
		"ghcr.io/example/api:1.4.0":                             "1.4.0",
		"ghcr.io/example/api":                                   "latest",
		"ghcr.io/example/api@sha256:" + strings.Repeat("b", 64): "sha256:bbbbbbbbbbbb",
		"registry.example.org:5000/example/api":                 "latest",
		"registry.example.org:5000/example/api:2.0":             "2.0",
		"": "-",
	} {
		if got := imageTag(image); got != want {
			t.Errorf("imageTag(%q) = %q, want %q", image, got, want)
		}
	}
}

// A portal that reached the operator but not the workloads still renders, and
// says which half is missing rather than showing an empty platform.
func TestWorkloadListMissing(t *testing.T) {
	p, srv := newPortal(t)
	p.listError = "cannot list deployments: etcdserver: request timed out"
	code, out, errs := run(t, "", false, "status", "--url", srv.URL)
	if code != exitcode.OK {
		t.Fatalf("want 0, got %d %q", code, errs)
	}
	if !strings.Contains(out, "could not list them: cannot list deployments") {
		t.Errorf("the missing list must be named:\n%s", out)
	}
}

// What the resource leaves unset is shown as what the operator does — the
// console's "manual" and "stable" — and said to be the default, never "-".
func TestStatusShowsTheEffectiveDefaults(t *testing.T) {
	p, srv := newPortal(t)
	p.op.UpdateMode, p.op.Channel, p.op.AvailableUpdate, p.op.Version = "", "", "", ""
	code, out, errs := run(t, "", false, "status", "--url", srv.URL)
	if code != exitcode.OK {
		t.Fatalf("want 0, got %d %s", code, errs)
	}
	for _, s := range []string{
		"update mode  manual — an update is applied when someone asks for it (the default: the resource sets none)",
		"channel      stable (the default: the resource sets none)",
		"version      latest — nothing pinned; the operator follows the stable channel",
		"update       none offered on the stable channel",
	} {
		if !strings.Contains(out, s) {
			t.Errorf("status lacks %q:\n%s", s, out)
		}
	}
	if regexpLine(out, `^  (update mode|channel)\s+-$`) {
		t.Errorf("an unset field reads as a dash:\n%s", out)
	}
	// And an update starts from those values.
	code, out, _ = run(t, "", false, "update", "--url", srv.URL, "--mode", "auto", "--channel", "edge", "--yes")
	if code != exitcode.OK || !strings.Contains(out, "update mode  manual → auto") || !strings.Contains(out, "channel      stable → edge") {
		t.Fatalf("the change starts from the effective values: %d\n%s", code, out)
	}
}
