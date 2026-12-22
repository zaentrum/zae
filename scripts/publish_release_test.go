// The tests of publish-release.sh. They run the script with sh, jq and a gh of
// their own: this test binary under the name gh, which keeps its releases in a
// file and takes only the commands and flags the script is meant to use. What
// gh does without a flag, it does too: it lists the newest 30, makes a full
// release latest as it publishes it, and creates the tag a release lacks.
package scripts_test

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
)

type release struct {
	Tag    string            `json:"tag"`
	Draft  bool              `json:"draft"`
	Pre    bool              `json:"pre"`
	Latest bool              `json:"latest"`
	Title  string            `json:"title"`
	Notes  string            `json:"notes"`
	Assets map[string]string `json:"assets"`
}

type github struct {
	Tags     []string   `json:"tags"`
	Releases []*release `json:"releases"`
	// Fail names the command that fails; an upload that fails leaves two files.
	Fail string `json:"fail"`
	// Corrupt names a file an upload stores with other bytes.
	Corrupt string `json:"corrupt"`
	// Meanwhile is a release another run publishes during an upload.
	Meanwhile *release `json:"meanwhile"`
	Calls     []string `json:"calls"`
}

func (g *github) release(tag string) *release {
	for _, r := range g.Releases {
		if r.Tag == tag {
			return r
		}
	}
	return nil
}

// writes are the calls that change something.
func (g *github) writes() []string {
	var out []string
	for _, c := range g.Calls {
		verb := strings.Fields(c)[1]
		if verb != "list" && verb != "view" && verb != "download" {
			out = append(out, c)
		}
	}
	return out
}

func TestMain(m *testing.M) {
	if filepath.Base(os.Args[0]) == "gh" {
		if err := fakeGH(os.Getenv("FAKE_GH_STATE"), os.Args[1:]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func load(path string) (*github, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	g := &github{}
	return g, json.Unmarshal(b, g)
}

func save(path string, g *github) error {
	b, err := json.Marshal(g)
	if err != nil {
		return err
	}
	return os.WriteFile(path, b, 0o600)
}

func fakeGH(state string, args []string) error {
	g, err := load(state)
	if err != nil {
		return err
	}
	g.Calls = append(g.Calls, strings.Join(args, " "))
	err = g.run(args)
	if serr := save(state, g); serr != nil {
		return serr
	}
	return err
}

// valued says for every flag a command takes whether a value follows it.
var valued = map[string]map[string]bool{
	"list":     {"--limit": true, "--json": true, "--jq": true},
	"view":     {"--json": true, "--jq": true},
	"create":   {"--draft": false, "--verify-tag": false, "--title": true, "--notes-file": true, "--prerelease": false},
	"upload":   {"--clobber": false},
	"download": {"--dir": true},
	"edit":     {"--draft": false, "--prerelease": false, "--latest": false},
}

func (g *github) run(args []string) error {
	if len(args) < 2 || args[0] != "release" || valued[args[1]] == nil {
		return fmt.Errorf("fake gh: unknown command %q", args)
	}
	verb := args[1]
	flags, rest := map[string]string{}, []string{}
	for i := 2; i < len(args); i++ {
		if !strings.HasPrefix(args[i], "--") {
			rest = append(rest, args[i])
			continue
		}
		name, value, given := strings.Cut(args[i], "=")
		takes, known := valued[verb][name]
		if !known {
			return fmt.Errorf("fake gh: release %s has no flag %s", verb, name)
		}
		switch {
		case takes && !given:
			i++
			value = args[i]
		case !takes && !given:
			value = "true"
		}
		flags[name] = value
	}
	if g.Fail == verb && verb != "upload" {
		return fmt.Errorf("fake gh: HTTP 500")
	}
	// The second list of a run fails, the first does not.
	if g.Fail == "second list" && verb == "list" && g.called("list") > 1 {
		return fmt.Errorf("fake gh: HTTP 500")
	}

	if verb == "list" {
		limit := 30
		if v, ok := flags["--limit"]; ok {
			n, err := strconv.Atoi(v)
			if err != nil {
				return err
			}
			limit = n
		}
		// Releases are kept oldest first and listed newest first.
		list := []map[string]any{}
		for i := len(g.Releases) - 1; i >= 0 && len(list) < limit; i-- {
			r := g.Releases[i]
			list = append(list, map[string]any{"tagName": r.Tag, "isDraft": r.Draft, "isPrerelease": r.Pre})
		}
		return jq(list, flags["--jq"])
	}
	tag := rest[0]
	r := g.release(tag)
	if verb == "create" {
		if r != nil {
			return fmt.Errorf("fake gh: a release for %s exists", tag)
		}
		if !slices.Contains(g.Tags, tag) {
			if flags["--verify-tag"] == "true" {
				return fmt.Errorf("fake gh: tag %s does not exist", tag)
			}
			g.Tags = append(g.Tags, tag)
		}
		notes, err := os.ReadFile(flags["--notes-file"])
		if err != nil {
			return err
		}
		g.Releases = append(g.Releases, &release{
			Tag: tag, Draft: flags["--draft"] == "true", Pre: flags["--prerelease"] == "true",
			Title: flags["--title"], Notes: string(notes), Assets: map[string]string{},
		})
		return nil
	}
	if r == nil {
		return fmt.Errorf("fake gh: release not found")
	}
	switch verb {
	case "view":
		assets := []map[string]string{}
		for _, name := range sorted(r.Assets) {
			assets = append(assets, map[string]string{"name": name})
		}
		return jq(map[string]any{"assets": assets}, flags["--jq"])
	case "upload":
		for i, path := range rest[1:] {
			if g.Fail == "upload" && i == 2 {
				return fmt.Errorf("fake gh: HTTP 500")
			}
			b, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			name := filepath.Base(path)
			if _, there := r.Assets[name]; there && flags["--clobber"] != "true" {
				return fmt.Errorf("fake gh: ReleaseAsset.name already_exists")
			}
			if name == g.Corrupt {
				b = append(b, '!')
			}
			r.Assets[name] = string(b)
		}
		if g.Meanwhile != nil {
			g.Releases, g.Meanwhile = append(g.Releases, g.Meanwhile), nil
		}
	case "download":
		if len(r.Assets) == 0 {
			return fmt.Errorf("fake gh: no assets to download")
		}
		for name, content := range r.Assets {
			if err := os.WriteFile(filepath.Join(flags["--dir"], name), []byte(content), 0o600); err != nil {
				return err
			}
		}
	case "edit":
		published := r.Draft && flags["--draft"] == "false"
		if v, ok := flags["--draft"]; ok {
			r.Draft = v == "true"
		}
		if v, ok := flags["--prerelease"]; ok {
			r.Pre = v == "true"
		}
		latest, given := flags["--latest"]
		if latest == "true" || !given && published && !r.Pre {
			for _, other := range g.Releases {
				other.Latest = false
			}
			r.Latest = true
		} else if given {
			r.Latest = false
		}
	}
	return nil
}

// called counts the calls of a release command so far.
func (g *github) called(verb string) int {
	n := 0
	for _, c := range g.Calls {
		if strings.Fields(c)[1] == verb {
			n++
		}
	}
	return n
}

// jq prints what the script's expression makes of v, as gh's --jq does.
func jq(v any, expr string) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	cmd := exec.Command("jq", "-r", expr)
	cmd.Stdin = strings.NewReader(string(b))
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	return cmd.Run()
}

func sorted(m map[string]string) []string {
	out := []string{}
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// built is a dist/ as GoReleaser leaves it, each file's bytes made of build.
func built(t *testing.T, build string) (dir string, files map[string]string) {
	t.Helper()
	dir = t.TempDir()
	files = map[string]string{}
	sums := ""
	for _, name := range []string{
		"zae_1.0.0_darwin_arm64.tar.gz",
		"zae_1.0.0_linux_amd64.tar.gz",
		"zae_1.0.0_windows_amd64.zip",
	} {
		files[name] = build + " " + name
		sums += fmt.Sprintf("%x  %s\n", sha256.Sum256([]byte(files[name])), name)
	}
	files["checksums.txt"] = sums
	for name, content := range files {
		write(t, filepath.Join(dir, name), content)
	}
	write(t, filepath.Join(dir, "CHANGELOG.md"), "## Changelog\n* a change\n")
	return dir, files
}

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// publish runs the script against g, which holds what gh was left with after.
func publish(t *testing.T, g *github, tag, dir string) (string, error) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("publish-release.sh runs on the release's Linux runner")
	}
	if _, err := exec.LookPath("jq"); err != nil {
		t.Fatal("these tests need jq")
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	if err := os.Symlink(self, filepath.Join(bin, "gh")); err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(bin, "state.json")
	g.Calls = nil
	if err := save(state, g); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sh", "publish-release.sh", tag, dir)
	cmd.Env = append(os.Environ(), "FAKE_GH_STATE="+state,
		"PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	out, runErr := cmd.CombinedOutput()
	after, err := load(state)
	if err != nil {
		t.Fatal(err)
	}
	*g = *after
	return string(out), runErr
}

func public(tag string, assets map[string]string) *release {
	return &release{Tag: tag, Pre: strings.Contains(tag, "-"), Assets: assets}
}

func without(m map[string]string, name string) map[string]string {
	out := map[string]string{}
	for k, v := range m {
		if k != name {
			out[k] = v
		}
	}
	return out
}

func with(m map[string]string, name, content string) map[string]string {
	out := without(m, name)
	out[name] = content
	return out
}

func same(a, b map[string]string) bool {
	return fmt.Sprint(a) == fmt.Sprint(b)
}

func TestPublishesTheBuiltFiles(t *testing.T) {
	dir, files := built(t, "one")
	g := &github{Tags: []string{"v1.0.0"}}
	out, err := publish(t, g, "v1.0.0", dir)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	r := g.release("v1.0.0")
	if r == nil || r.Draft {
		t.Fatalf("want a public release, got %+v\n%s", r, out)
	}
	if !same(r.Assets, files) {
		t.Errorf("assets = %v, want %v", sorted(r.Assets), sorted(files))
	}
	if r.Title != "v1.0.0" || r.Notes != "## Changelog\n* a change\n" {
		t.Errorf("title %q, notes %q", r.Title, r.Notes)
	}
}

// The run that failed midway leaves nothing public, and the next run, whose
// build gives other bytes, finishes the release with its own.
func TestAFailedUploadIsFinishedByTheNextRun(t *testing.T) {
	first, _ := built(t, "one")
	g := &github{Tags: []string{"v1.0.0"}, Fail: "upload"}
	out, err := publish(t, g, "v1.0.0", first)
	if err == nil {
		t.Fatalf("the run passed:\n%s", out)
	}
	r := g.release("v1.0.0")
	if r == nil || !r.Draft || len(r.Assets) != 2 {
		t.Fatalf("want a draft holding two files, got %+v", r)
	}

	second, files := built(t, "two")
	g.Fail = ""
	out, err = publish(t, g, "v1.0.0", second)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	r = g.release("v1.0.0")
	if r.Draft || !same(r.Assets, files) {
		t.Fatalf("want the second build public, got %+v", r)
	}
	if len(g.Releases) != 1 {
		t.Errorf("%d releases", len(g.Releases))
	}
}

func TestAPublicReleaseWithTheSameFilesIsLeftAlone(t *testing.T) {
	for _, tag := range []string{"v1.0.0", "v1.0.0-rc.1"} {
		dir, files := built(t, "one")
		g := &github{Tags: []string{tag}, Releases: []*release{public(tag, files)}}
		out, err := publish(t, g, tag, dir)
		if err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		if w := g.writes(); len(w) != 0 {
			t.Errorf("%s: changed something: %q", tag, w)
		}
		if !strings.Contains(out, "nothing published") {
			t.Errorf("%s: %s", tag, out)
		}
	}
}

func TestAPublicReleaseThatDiffersStopsTheRun(t *testing.T) {
	const archive = "zae_1.0.0_linux_amd64.tar.gz"
	dir, files := built(t, "one")
	for _, c := range []struct {
		name string
		held map[string]string
		want string
	}{
		{"other bytes", with(files, archive, "another build"), archive + ": differs"},
		{"a file missing", without(files, archive), archive + ": not on the release"},
		{"no files", map[string]string{}, "checksums.txt: not on the release"},
		{"a file too many", with(files, "other.txt", "x"), "other.txt: not built by this run"},
	} {
		t.Run(c.name, func(t *testing.T) {
			g := &github{Tags: []string{"v1.0.0"}, Releases: []*release{public("v1.0.0", c.held)}}
			out, err := publish(t, g, "v1.0.0", dir)
			if err == nil {
				t.Fatalf("the run passed:\n%s", out)
			}
			if !strings.Contains(out, c.want) || !strings.Contains(out, "public already") {
				t.Errorf("want %q named, got:\n%s", c.want, out)
			}
			// "Re-run all jobs" replaced the attested files: the way on is
			// to finish the release as it stands.
			for _, say := range []string{
				"The public release stands", "this run changed nothing",
				"scripts/release.py finish v1.0.0 --no-wait", "zaentrum/zaentrum",
			} {
				if !strings.Contains(out, say) {
					t.Errorf("want %q said, got:\n%s", say, out)
				}
			}
			if strings.Contains(out, "re-run") {
				t.Errorf("advises a re-run:\n%s", out)
			}
			if w := g.writes(); len(w) != 0 {
				t.Errorf("changed something: %q", w)
			}
		})
	}
}

// A repository has more releases than gh lists unasked, and the one looked for
// can be the oldest.
func TestAReleaseBehindManyOthersIsFound(t *testing.T) {
	dir, files := built(t, "one")
	g := &github{Tags: []string{"v1.0.0"}, Releases: []*release{public("v1.0.0", files)}}
	for i := 1; i <= 30; i++ {
		g.Releases = append(g.Releases, public(fmt.Sprintf("v1.0.0-rc.%d", i), nil))
	}
	out, err := publish(t, g, "v1.0.0", dir)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if w := g.writes(); len(w) != 0 {
		t.Errorf("changed something: %q", w)
	}
}

func TestAMissingTagMakesNoRelease(t *testing.T) {
	dir, _ := built(t, "one")
	g := &github{}
	out, err := publish(t, g, "v1.0.0", dir)
	if err == nil {
		t.Fatalf("the run passed:\n%s", out)
	}
	if len(g.Releases) != 0 || len(g.Tags) != 0 {
		t.Errorf("made a release or a tag: %+v, tags %q", g.Releases, g.Tags)
	}
}

func TestADraftWithAnotherFileStopsTheRun(t *testing.T) {
	dir, _ := built(t, "one")
	draft := &release{Tag: "v1.0.0", Draft: true, Assets: map[string]string{"by-hand.txt": "x"}}
	g := &github{Tags: []string{"v1.0.0"}, Releases: []*release{draft}}
	out, err := publish(t, g, "v1.0.0", dir)
	if err == nil || !strings.Contains(out, "by-hand.txt") {
		t.Fatalf("%v\n%s", err, out)
	}
	if w := g.writes(); len(w) != 0 {
		t.Errorf("changed something: %q", w)
	}
}

func TestFilesThatDoNotReadBackStayADraft(t *testing.T) {
	dir, _ := built(t, "one")
	g := &github{Tags: []string{"v1.0.0"}, Corrupt: "zae_1.0.0_linux_amd64.tar.gz"}
	out, err := publish(t, g, "v1.0.0", dir)
	if err == nil || !strings.Contains(out, "stays a draft") {
		t.Fatalf("%v\n%s", err, out)
	}
	if r := g.release("v1.0.0"); r == nil || !r.Draft {
		t.Fatalf("want a draft, got %+v", r)
	}
}

// A GitHub that cannot be read is not a GitHub without the release.
func TestAFailedReadChangesNothing(t *testing.T) {
	dir, files := built(t, "one")
	for _, c := range []struct {
		fail     string
		releases []*release
	}{
		{"list", nil},
		{"view", []*release{public("v1.0.0", files)}},
		{"download", []*release{public("v1.0.0", files)}},
	} {
		g := &github{Tags: []string{"v1.0.0"}, Releases: c.releases, Fail: c.fail}
		out, err := publish(t, g, "v1.0.0", dir)
		if err == nil {
			t.Errorf("%s failed and the run passed:\n%s", c.fail, out)
		}
		if c.fail != "list" && !strings.Contains(out, "could not read the release") {
			t.Errorf("%s failed, and the reason is not named:\n%s", c.fail, out)
		}
		if w := g.writes(); len(w) != 0 {
			t.Errorf("%s failed: changed something: %q", c.fail, w)
		}
	}
}

func TestTwoReleasesForATagStopTheRun(t *testing.T) {
	dir, _ := built(t, "one")
	g := &github{Tags: []string{"v1.0.0"}, Releases: []*release{{Tag: "v1.0.0", Draft: true}, {Tag: "v1.0.0", Draft: true}}}
	out, err := publish(t, g, "v1.0.0", dir)
	if err == nil || !strings.Contains(out, "more than one release") {
		t.Fatalf("%v\n%s", err, out)
	}
	if w := g.writes(); len(w) != 0 {
		t.Errorf("changed something: %q", w)
	}
}

func TestNothingIsAskedOfGitHubForWrongInput(t *testing.T) {
	good, _ := built(t, "one")
	altered, _ := built(t, "one")
	write(t, filepath.Join(altered, "zae_1.0.0_linux_amd64.tar.gz"), "altered")
	noNotes, _ := built(t, "one")
	if err := os.Remove(filepath.Join(noNotes, "CHANGELOG.md")); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ name, tag, dir string }{
		{"a file that is not what checksums.txt says", "v1.0.0", altered},
		{"no release notes", "v1.0.0", noNotes},
		{"a branch", "main", good},
		{"a tag with a space", "v1.0.0 x", good},
	} {
		g := &github{Tags: []string{c.tag}}
		out, err := publish(t, g, c.tag, c.dir)
		if err == nil {
			t.Errorf("%s: the run passed:\n%s", c.name, out)
		}
		if len(g.Calls) != 0 {
			t.Errorf("%s: asked %q", c.name, g.Calls)
		}
	}
}

// The workflow publishes through the script alone, after both attestations.
func TestTheWorkflowPublishesAfterTheAttestations(t *testing.T) {
	b, err := os.ReadFile("../.github/workflows/release.yml")
	if err != nil {
		t.Fatal(err)
	}
	at := 0
	for _, step := range []string{
		"args: release --clean --skip=publish",
		"actions/attest-build-provenance@",
		"actions/attest-sbom@",
		"actions/upload-artifact@",
		"needs: build",
		"actions/download-artifact@",
		"sh scripts/publish-release.sh",
	} {
		i := strings.Index(string(b)[at:], step)
		if i < 0 {
			t.Fatalf("release.yml has no %q after the step before it", step)
		}
		at += i
	}
}
