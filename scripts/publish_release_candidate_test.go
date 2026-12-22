// Candidates, and which release is the latest.
package scripts_test

import (
	"strings"
	"testing"
)

func TestCandidateIsAPreReleaseAndNeverLatest(t *testing.T) {
	dir, _ := built(t, "one")
	g := &github{Tags: []string{"v1.0.0-rc.1"}}
	out, err := publish(t, g, "v1.0.0-rc.1", dir)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if r := g.release("v1.0.0-rc.1"); r == nil || r.Draft || !r.Pre || r.Latest {
		t.Fatalf("want a public pre-release that is not latest, got %+v", r)
	}
}

func TestLatestStaysOnTheHighestRelease(t *testing.T) {
	for _, c := range []struct {
		name   string
		tag    string
		others []*release
		latest bool
	}{
		{"the first release", "v1.0.0", nil, true},
		{"an older tag run after a newer release", "v1.9.0",
			[]*release{public("v1.10.0", nil)}, false},
		{"a newer tag", "v1.10.0",
			[]*release{public("v1.9.0", nil)}, true},
		{"its own candidate published as a full release, as older runs did", "v1.0.0",
			[]*release{{Tag: "v1.0.0-rc.1"}}, true},
		{"a higher draft and a higher candidate", "v1.0.0",
			[]*release{{Tag: "v2.0.0", Draft: true}, public("v2.0.0-rc.1", nil)}, true},
		{"a higher release marked as a pre-release by hand", "v1.0.0",
			[]*release{{Tag: "v1.1.0", Pre: true}}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir, _ := built(t, "one")
			g := &github{Tags: []string{c.tag}, Releases: c.others}
			out, err := publish(t, g, c.tag, dir)
			if err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			if r := g.release(c.tag); r.Pre || r.Latest != c.latest {
				t.Errorf("pre-release %v, latest %v, want a full release, latest %v", r.Pre, r.Latest, c.latest)
			}
		})
	}
}

// Another tag's run can publish while this one uploads and reads back.
func TestANewerReleasePublishedMeanwhileKeepsLatest(t *testing.T) {
	dir, _ := built(t, "one")
	newer := public("v1.1.0", nil)
	newer.Latest = true
	g := &github{Tags: []string{"v1.0.0"}, Meanwhile: newer}
	out, err := publish(t, g, "v1.0.0", dir)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if r := g.release("v1.0.0"); r.Draft || r.Latest {
		t.Errorf("want v1.0.0 public and not latest, got %+v", r)
	}
	if !g.release("v1.1.0").Latest {
		t.Errorf("v1.1.0 is no longer latest")
	}
}

// Without the second list, latest cannot be told: the release is not published.
func TestAListThatFailsBeforePublishingLeavesADraft(t *testing.T) {
	dir, _ := built(t, "one")
	g := &github{Tags: []string{"v1.0.0"}, Fail: "second list"}
	out, err := publish(t, g, "v1.0.0", dir)
	if err == nil {
		t.Fatalf("the run passed:\n%s", out)
	}
	if r := g.release("v1.0.0"); r == nil || !r.Draft {
		t.Errorf("want a draft, got %+v", r)
	}
}

func TestACandidatePublishedAsAFullReleaseStopsTheRun(t *testing.T) {
	dir, files := built(t, "one")
	g := &github{Tags: []string{"v1.0.0-rc.1"}, Releases: []*release{{Tag: "v1.0.0-rc.1", Assets: files}}}
	out, err := publish(t, g, "v1.0.0-rc.1", dir)
	if err == nil || !strings.Contains(out, "not marked as a pre-release") {
		t.Fatalf("%v\n%s", err, out)
	}
	if w := g.writes(); len(w) != 0 {
		t.Errorf("changed something: %q", w)
	}
}
