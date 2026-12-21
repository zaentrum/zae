package debug

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/zaentrum/zae/internal/exitcode"
	"github.com/zaentrum/zae/internal/instance"
	"github.com/zaentrum/zae/internal/redact"
)

// maxEvents is how many events the portal's tap keeps.
const maxEvents = 500

// Topology is GET /api/portal/debug/kafka/topology, as much of it as zae
// reads: whether the portal has a bus to read at all, and its topics.
type Topology struct {
	Available bool     `json:"available"`
	Brokers   []string `json:"brokers"`
	Topics    []struct {
		Topic      string   `json:"topic"`
		Partitions int      `json:"partitions"`
		Consumers  []string `json:"consumers"` // consumer groups bound to it now
		Seen       int      `json:"seen"`      // events the tap read since portal-api started
		LastEvent  string   `json:"lastEvent"` // when the newest of them came, "" for none
	} `json:"topics"`
	Note string `json:"note"`
}

func (t *Topology) topics() []string {
	out := make([]string, 0, len(t.Topics))
	for _, x := range t.Topics {
		out = append(out, x.Topic)
	}
	return out
}

// Event is one message the portal's tap read off the bus. Payload is the
// message as the portal keeps it: compacted, redacted and capped.
type Event struct {
	Seq       uint64    `json:"seq"`
	Topic     string    `json:"topic"`
	Partition int       `json:"partition"`
	Offset    int64     `json:"offset"`
	Key       string    `json:"key"`
	Time      time.Time `json:"time"`
	Type      string    `json:"type"`
	ItemID    string    `json:"itemId"`
	Payload   string    `json:"payload"`
	Size      int       `json:"size"`
}

// events prints what the portal's event tap has read from the bus.
func events(args []string) int {
	s := newSession()
	defer s.close()

	fs := flagSet("events")
	rawURL := fs.String("url", "", "public URL of the instance (required)")
	topic := fs.String("topic", "", "only this topic, by its full name")
	limit := fs.Int("limit", 0, "the newest N events, 1 to 500 (default: every one the tap keeps)")
	payload := fs.Bool("payload", false, "print each event's payload under it")
	asJSON := fs.Bool("json", false, "print the portal's answer as JSON, newest first, redacted again; with --follow one event a line, oldest first")
	topics := fs.Bool("topics", false, "print the bus's topics with their consumers, not its events")
	follow := fs.Bool("follow", false, "read the tap again every 4 seconds and print what is new, until Ctrl-C")
	pos, code, ok := parse(fs, args)
	if !ok {
		return code
	}
	if len(pos) != 0 {
		return usageErr("zae debug events --url https://… takes no arguments — a topic is --topic NAME")
	}
	base, err := instance.Base(*rawURL)
	if err != nil {
		return usageErr("%v", err)
	}
	if setFlags(fs)["limit"] && (*limit < 1 || *limit > maxEvents) {
		return usageErr("--limit is 1 to %d — the tap keeps no more", maxEvents)
	}
	if *payload && *asJSON {
		return usageErr("--json carries every payload already; --payload is for the table")
	}

	if set := setFlags(fs); *topics && (*follow || *payload || set["topic"] || set["limit"]) {
		return usageErr("--topics lists the bus's topics, not its events — it takes --url and --json alone")
	}

	c := newClient(base, 30*time.Second)
	topo, raw, err := topology(s.ctx, c)
	if err != nil {
		return failOr(s, err)
	}
	if !topo.Available {
		// The events list answers [] either way; only the topology tells an
		// empty bus from no bus at all.
		errf("not offered: %s has no event bus to read: %s", base, dash(topo.Note))
		return exitcode.NotOffered
	}
	if *topics {
		return printTopics(base, topo, raw, *asJSON)
	}
	if t := strings.TrimSpace(*topic); t != "" && !contains(topo.topics(), t) {
		errf("not offered: the bus of %s has no topic %q — its topics: %s", base, t, dash(strings.Join(topo.topics(), ", ")))
		return exitcode.NotOffered
	}

	q := url.Values{}
	if t := strings.TrimSpace(*topic); t != "" {
		q.Set("topic", t)
	}
	// A follow reads all the tap keeps and prints the newest --limit of the
	// first answer: what that leaves out is not new to a later read.
	if *limit > 0 && !*follow {
		q.Set("limit", strconv.Itoa(*limit))
	}
	path := eventsPath
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	if *follow {
		return followEvents(s, c, path, strings.TrimSpace(*topic), *limit, *payload, *asJSON)
	}
	raw, err = c.get(s.ctx, "read the event tap", path, logLimit)
	if err != nil {
		return failOr(s, err)
	}
	if *asJSON {
		out, err := redact.JSON(raw, "")
		if err != nil {
			errf("undetermined: read the event tap: %s answered with something that is not JSON (%v)", base, err)
			return exitcode.Undetermined
		}
		fmt.Fprintln(stdout, string(out))
		return exitcode.OK
	}
	var evs []Event
	if err := json.Unmarshal(raw, &evs); err != nil {
		errf("undetermined: read the event tap: %s answered with JSON that is not a list of events (%v)", base, err)
		return exitcode.Undetermined
	}
	if len(evs) == 0 {
		where := "the bus"
		if *topic != "" {
			where = *topic
		}
		fmt.Fprintf(stdout, "no events — the tap has read nothing from %s since portal-api started; it reads what passes from then on, never a topic's history\n", where)
		return exitcode.OK
	}
	renderEvents(evs, *payload)
	return exitcode.OK
}

// printTopics prints the bus's topics with their consumers, as the events
// page shows them, or with --json the portal's topology.
func printTopics(base string, topo *Topology, raw []byte, asJSON bool) int {
	// A portal-api that could not read the bus's metadata names no topic and
	// says why: that is not a bus without topics.
	if len(topo.Topics) == 0 && topo.Note != "" {
		errf("undetermined: read the bus topology: %s could not list the topics: %s", base, printable(redact.Secrets(topo.Note)))
		return exitcode.Undetermined
	}
	if asJSON {
		out, err := redact.JSON(raw, "")
		if err != nil {
			errf("undetermined: read the bus topology: %s answered with something that is not JSON (%v)", base, err)
			return exitcode.Undetermined
		}
		fmt.Fprintln(stdout, string(out))
		return exitcode.OK
	}
	if len(topo.Topics) == 0 {
		fmt.Fprintln(stdout, "no topics — the bus has none yet")
		return exitcode.OK
	}
	rows := [][]string{{"TOPIC", "PARTITIONS", "CONSUMERS", "SEEN", "LAST"}}
	for _, t := range topo.Topics {
		consumers := make([]string, 0, len(t.Consumers))
		for _, c := range t.Consumers {
			consumers = append(consumers, printable(redact.Secrets(c)))
		}
		rows = append(rows, []string{dash(printable(t.Topic)), strconv.Itoa(t.Partitions),
			dash(strings.Join(consumers, ", ")), strconv.Itoa(t.Seen), dash(printable(t.LastEvent))})
	}
	widths := make([]int, len(rows[0]))
	widen(widths, rows)
	for _, r := range rows {
		printRow(widths, r)
	}
	return exitcode.OK
}

// eventsInterval paces events --follow, as the page's live tail is paced.
var eventsInterval = 4 * time.Second

// maxPrinted is how many printed events a follow remembers: many times what
// the tap keeps, so that none it can still answer is forgotten.
const maxPrinted = 20 * maxEvents

// eventID tells one message of the bus from another. Not by seq: that counts
// one portal-api process's reads, and starts again with it.
type eventID struct {
	topic     string
	partition int
	offset    int64
	at        int64
}

// printed is the events a follow has seen, the oldest forgotten first.
type printed struct {
	ids   map[eventID]bool
	order []eventID
}

// add reports whether the event is new, and remembers it.
func (p *printed) add(e Event) bool {
	id := eventID{e.Topic, e.Partition, e.Offset, e.Time.UnixNano()}
	if p.ids[id] {
		return false
	}
	p.ids[id] = true
	p.order = append(p.order, id)
	if len(p.order) > maxPrinted {
		delete(p.ids, p.order[0])
		p.order = p.order[1:]
	}
	return true
}

// readEvents reads the tap once: the events, newest first, and each as the
// portal wrote it.
func readEvents(ctx context.Context, c *client, path string) ([]Event, []json.RawMessage, error) {
	raw, err := c.get(ctx, "read the event tap", path, logLimit)
	if err != nil {
		return nil, nil, err
	}
	var all []json.RawMessage
	var evs []Event
	err = json.Unmarshal(raw, &all)
	if err == nil {
		err = json.Unmarshal(raw, &evs)
	}
	if err != nil {
		return nil, nil, &apiError{code: exitcode.Undetermined,
			msg: fmt.Sprintf("undetermined: read the event tap: %s answered with JSON that is not a list of events (%v)", c.base, err)}
	}
	return evs, all, nil
}

// followEvents reads the tap every eventsInterval until Ctrl-C and prints the
// events it has not printed, oldest first. The first read ends the command
// when it fails; a later failure that may pass is said once.
func followEvents(s *session, c *client, path, topic string, limit int, payload, asJSON bool) int {
	seen := &printed{ids: map[eventID]bool{}}
	table := &eventTable{payload: payload}
	trouble := ""
	for first := true; ; first = false {
		if !first && !s.sleep(eventsInterval) {
			return s.exitCode()
		}
		evs, raws, err := readEvents(s.ctx, c, path)
		switch {
		case s.interrupted():
			return s.exitCode()
		case err != nil && (first || stopsAFollow(err)):
			return fail(err)
		case err != nil:
			if ae, ok := asAPIError(err); ok && ae.msg != trouble {
				trouble = ae.msg
				note("%s — still following, trying again", passing(ae.msg))
			}
			continue
		}
		if trouble != "" {
			trouble = ""
			note("reading the event tap again")
		}
		var fresh []int // indexes into evs, newest first
		for i := len(evs) - 1; i >= 0; i-- {
			if seen.add(evs[i]) {
				fresh = append([]int{i}, fresh...)
			}
		}
		if first {
			if limit > 0 && len(fresh) > limit {
				fresh = fresh[:limit]
			}
			if len(fresh) == 0 {
				where := "the bus"
				if topic != "" {
					where = topic
				}
				note("no events yet — the tap has read nothing from %s since portal-api started; waiting", where)
			}
		}
		if len(fresh) == 0 {
			continue
		}
		if asJSON {
			for i := len(fresh) - 1; i >= 0; i-- {
				out, err := redact.JSON(raws[fresh[i]], "")
				if err != nil {
					return fail(err)
				}
				fmt.Fprintln(stdout, string(out))
			}
			continue
		}
		batch := make([]Event, len(fresh))
		for n, i := range fresh {
			batch[n] = evs[i]
		}
		table.print(batch)
	}
}

// topology reads whether there is a bus, and its topics; the portal's answer
// with them.
func topology(ctx context.Context, c *client) (*Topology, []byte, error) {
	raw, err := c.get(ctx, "read the bus topology", topologyPath, logLimit)
	if err != nil {
		return nil, nil, err
	}
	var t Topology
	if err := json.Unmarshal(raw, &t); err != nil {
		return nil, nil, &apiError{code: exitcode.Undetermined,
			msg: fmt.Sprintf("undetermined: read the bus topology: %s answered with JSON that is not the event console's (%v) — does the address reach portal-api?", c.base, err)}
	}
	return &t, raw, nil
}

// renderEvents prints the events of one answer of the tap.
func renderEvents(evs []Event, payload bool) {
	(&eventTable{payload: payload}).print(evs)
}

// eventTable is the events' table: its header once, and columns that only
// grow, so that what a follow adds later stays under it.
type eventTable struct {
	payload bool
	widths  []int
}

// print prints the events oldest first, as a terminal reads a log: the
// newest line next to the prompt. The portal sends them newest first. A
// payload goes under its row, outside the columns — it is as wide as it is,
// and the columns stay aligned across the rows between.
func (t *eventTable) print(evs []Event) {
	var rows [][]string
	var payloads []string
	header := t.widths == nil
	if header {
		rows, payloads = [][]string{{"TIME", "TOPIC", "TYPE", "ITEM", "AT"}}, []string{""}
		t.widths = make([]int, len(rows[0]))
	}
	for i := len(evs) - 1; i >= 0; i-- {
		e := evs[i]
		at := "-"
		if !e.Time.IsZero() {
			at = e.Time.UTC().Format("2006-01-02T15:04:05Z")
		}
		rows = append(rows, []string{at, dash(printable(e.Topic)), dash(printable(redact.Secrets(e.Type))),
			dash(printable(redact.Secrets(e.ItemID))), fmt.Sprintf("p%d·%d", e.Partition, e.Offset)})
		payloads = append(payloads, printable(redact.Secrets(e.Payload)))
	}
	widen(t.widths, rows)
	for n, r := range rows {
		printRow(t.widths, r)
		if t.payload && !(header && n == 0) {
			fmt.Fprintf(stdout, "    %s\n", dash(payloads[n]))
		}
	}
}

// widen makes each column as wide as its widest cell.
func widen(widths []int, rows [][]string) {
	for _, r := range rows {
		for i, cell := range r {
			widths[i] = max(widths[i], utf8.RuneCountInString(cell))
		}
	}
}

// printRow prints one row in columns of those widths, unpadded at its end.
func printRow(widths []int, r []string) {
	var b strings.Builder
	for i, cell := range r {
		b.WriteString(cell)
		if i < len(r)-1 {
			b.WriteString(strings.Repeat(" ", widths[i]-utf8.RuneCountInString(cell)+2))
		}
	}
	fmt.Fprintln(stdout, b.String())
}
