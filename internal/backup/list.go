package backup

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/zaentrum/zae/internal/exitcode"
	"github.com/zaentrum/zae/internal/instance"
)

// list is `zae backup restore` without a name: it has the backups' claim read,
// waits for the reading and lists what the claim holds. It restores nothing.
func (c *client) list(ctx context.Context) int {
	// A read first: a platform that has no backups says so before anything is
	// asked of it.
	if _, code := c.read(ctx); code != exitcode.OK {
		return code
	}
	request, code := c.ask(ctx, "reading the backups' claim", lookPath, nil)
	if code != exitcode.OK {
		return code
	}
	start := now()
	for {
		// A reading that gets no answer is asked again.
		token, err := instance.Token(ctx, c.base)
		if err == nil {
			a, err := c.send(ctx, http.MethodGet, backupsPath, token, nil)
			switch {
			case err != nil || a.status >= 500:
			case a.status != http.StatusOK:
				return c.refused("read the backups", a, false)
			default:
				if b, ok := parseBackups(a.body); ok && b.Claim.Request == request {
					render(stdout, b)
					fmt.Fprintf(stdout, "restore one with zae backup restore <name> --url %s\n", c.base)
					return exitcode.OK
				}
			}
		}
		if now().Sub(start) >= readingFor {
			errf("undetermined: the backups' claim is still being read after %s", readingFor)
			return exitcode.Undetermined
		}
		if !sleep(ctx, readingEvery) {
			return exitcode.Undetermined
		}
	}
}

// render prints the summary and the table, the newest first.
func render(w io.Writer, b *backups) {
	head := []string{
		"backups of " + printable(b.Platform),
		printable(b.Schedule) + ", the cluster's time",
		fmt.Sprintf("the newest %d kept", b.Retention),
		"claim " + printable(b.Claim.Name),
	}
	if free := b.Claim.FreeBytes; free != nil {
		head[len(head)-1] += ", " + size(*free) + " free"
	}
	fmt.Fprintln(w, strings.Join(head, " · "))
	switch b.State {
	case "running":
		fmt.Fprintln(w, "a backup runs")
	case "failed":
		reason := ""
		if b.Failure != nil {
			reason = b.Failure.Reason
		}
		fmt.Fprintln(w, "the last backup failed: "+printable(reason))
	case "off":
		fmt.Fprintln(w, "backups are off")
	}
	switch {
	case b.Last != nil:
		fmt.Fprintf(w, "last backup: %s, %s ago\n", printable(b.Last.Name), age(now().Sub(b.Last.At)))
	case b.State != "off":
		fmt.Fprintln(w, "no backup yet: the first runs on the schedule")
	}
	if len(b.Backups) == 0 {
		return
	}
	sets := append([]set(nil), b.Backups...)
	// A set's name is when it was made, so the names order them.
	for i := 1; i < len(sets); i++ {
		for j := i; j > 0 && sets[j].Name > sets[j-1].Name; j-- {
			sets[j], sets[j-1] = sets[j-1], sets[j]
		}
	}
	t := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(t, "NAME\tMADE\tSIZE\tVERSION\tSTATE\tRESTORE")
	for _, s := range sets {
		state := "incomplete"
		if s.Whole {
			state = "whole"
		}
		made, version := "-", "-"
		if s.MadeAt != nil {
			made = date(*s.MadeAt)
		}
		if s.Version != "" {
			version = printable(s.Version)
		}
		fmt.Fprintf(t, "%s\t%s\t%s\t%s\t%s\t%s\n", printable(s.Name), made, size(s.Bytes), version, state,
			printable(strings.ReplaceAll(s.Restorable, "-", " ")))
	}
	t.Flush()
}

func date(t time.Time) string { return t.UTC().Format("2006-01-02 15:04 UTC") }

// size is written as the storage page writes it: decimal units, MB below
// 1 GB, then GB with one decimal and no trailing zero, and TB from 1,000 GB.
func size(n int64) string {
	one := func(v float64, unit string) string {
		return strings.TrimSuffix(strconv.FormatFloat(v, 'f', 1, 64), ".0") + " " + unit
	}
	switch {
	case n >= 1e12:
		return one(float64(n)/1e12, "TB")
	case n >= 1e9:
		return one(float64(n)/1e9, "GB")
	default:
		return strconv.FormatInt((n+5e5)/1e6, 10) + " MB"
	}
}

func age(d time.Duration) string {
	switch {
	case d < time.Minute:
		return "less than 1 min"
	case d < time.Hour:
		return fmt.Sprintf("%d min", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%d h", int(d.Hours()))
	}
	return fmt.Sprintf("%d days", int(d.Hours()/24))
}
