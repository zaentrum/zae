package backup

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/zaentrum/zae/internal/exitcode"
	"github.com/zaentrum/zae/internal/instance"
	"github.com/zaentrum/zae/internal/invoke"
	"github.com/zaentrum/zae/internal/oidc"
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
		var none *oidc.NoAnswerError
		switch {
		case err != nil && !errors.As(err, &none):
			// The session ended: no later reading gets through.
			errf("forbidden: %v", err)
			return exitcode.Forbidden
		case err == nil:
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
		fmt.Fprintf(w, "last backup: %s, %s ago\n", printable(b.Last.Name), invoke.AgeText(now().Sub(b.Last.At)))
	case b.State != "off":
		fmt.Fprintln(w, "no backup yet: the first runs on the schedule")
	}
	fmt.Fprintln(w, "the last restore: "+lastRestoreLine(b))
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

// lastRestoreLine is how the last restore ended, in the words of the backups
// page's "the last restore".
func lastRestoreLine(b *backups) string {
	r := b.Restore
	if r == nil {
		return "none"
	}
	name, _, _ := strings.Cut(r.Request, "#")
	from := "The restore from " + setDate(name)
	switch r.Result {
	case "Succeeded":
		line := "Restored from " + setDate(name)
		if r.FinishedAt != nil {
			line += ", on " + date(*r.FinishedAt)
		}
		return line + "."
	case "Refused":
		return from + " was refused: " + refusedBecause(b, name) + " Nothing was changed."
	case "Failed":
		return from + " failed: " + full(why(r)) + " Restore again."
	}
	return "restoring"
}

// refusedBecause is the page's sentence for the reason the last restore was
// refused. For a reason it has no words for, the operator's message says it.
func refusedBecause(b *backups, name string) string {
	switch b.Restore.Reason {
	case "NewerVersion":
		for _, s := range b.Backups {
			if s.Name == name && s.Version != "" {
				return "It was made by " + printable(s.Version) + ", which is newer than this platform (" + printable(b.Version) + ")."
			}
		}
	case "VersionNotComparable":
		return "Its version cannot be compared with this platform's."
	case "NoClaim":
		return "There is no backups' claim to restore from."
	case "NotOnClaim":
		return "The backups' claim does not hold it."
	case "ClaimUnreadable":
		return "The backups' claim could not be read."
	case "Refused":
		return "It did not pass the restore's check."
	}
	return full(strings.TrimSuffix(why(b.Restore), "; nothing was changed"))
}

// full ends a sentence that does not end itself.
func full(s string) string {
	if strings.HasSuffix(s, ".") {
		return s
	}
	return s + "."
}

// setDate is when a set was made, which its name says; a name that says no
// time stands for itself.
func setDate(name string) string {
	if t, err := time.Parse("2006-01-02T15-04-05Z", name); err == nil {
		return date(t)
	}
	return printable(name)
}

// date is a date as the specification writes one, in the machine's time zone.
func date(t time.Time) string { return t.In(local()).Format(invoke.DateLayout) }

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
