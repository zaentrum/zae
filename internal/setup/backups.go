package setup

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/zaentrum/zae/internal/capability"
)

// The checklist ends with the question whether to start from a backup (R.C16).
// zae reads and prints: it restores nothing, asks nothing, and does not have
// the backups' claim read — `zae backup restore` does.

const backupsPath = "/api/portal/backups"

// claimBackups is GET /api/portal/backups, as much of it as the checklist
// reads.
type claimBackups struct {
	Available *bool       `json:"available"`
	Backups   []backupSet `json:"backups"`
}

type backupSet struct {
	Name   string     `json:"name"`
	MadeAt *time.Time `json:"madeAt"`
	Whole  bool       `json:"whole"`
}

// made is when a set was made: what the portal says, else what its name says.
func (s backupSet) made() (time.Time, bool) {
	if s.MadeAt != nil {
		return *s.MadeAt, true
	}
	t, err := time.Parse("2006-01-02T15-04-05Z", s.Name)
	return t, err == nil
}

// moveQuestion is the specification's line under the checklist's last step.
func moveQuestion(base string) string {
	return "moving from another machine? zae backup restore --url " + base +
		" lists the backups on its claim, and zae backup restore <name> --url " + base + " restores one"
}

// restoreOffer prints how many whole backups the platform lists and when the
// last was made, then the question. It prints nothing where the instance's
// discovery does not declare portal.backups, or could not be read: zae names
// no command the platform may not run. Nothing here fails the checklist.
func restoreOffer(ctx context.Context, c *client, w io.Writer) {
	doc, err := capability.Fetch(ctx, c.base)
	if err != nil || doc.Find("portal", "backups").Command == nil {
		return
	}
	var b claimBackups
	switch err := c.do(ctx, "read the backups", http.MethodGet, backupsPath, nil, &b); {
	case err != nil || b.Available == nil:
		row(w, "backups", stateWord("backups", stateUnknown))
	case *b.Available:
		n, last := 0, time.Time{}
		for _, s := range b.Backups {
			if !s.Whole {
				continue
			}
			n++
			if t, ok := s.made(); ok && t.After(last) {
				last = t
			}
		}
		row(w, "backups", strconv.Itoa(n))
		if !last.IsZero() {
			row(w, "last backup", stamp(last))
		}
	}
	fmt.Fprintf(w, "  %s\n", moveQuestion(c.base))
}
