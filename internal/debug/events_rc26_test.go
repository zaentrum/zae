package debug

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/zaentrum/zae/internal/exitcode"
)

// busEvent is one event of the tap's answer, the offset-th of its topic.
func busEvent(seq, offset int) string {
	return fmt.Sprintf(`{"seq":%d,"topic":"platform.item.added","partition":0,"offset":%d,"key":"k","time":"2026-10-03T12:00:%02dZ","type":"added","itemId":"item-%d","payload":"{}","size":2}`,
		seq, offset, offset, offset)
}

// tapAnswer is what the portal answers: newest first.
func tapAnswer(es ...string) string { return "[" + strings.Join(es, ",") + "]" }

// shippedInterval is eventsInterval as zae ships it, taken before any test
// has run a command and shortened it.
var shippedInterval = eventsInterval

func TestRC26TopicsPrintsEachTopicWithItsConsumers(t *testing.T) {
	p, srv := newPortal(t)
	p.topology = `{"available":true,"brokers":["kafka:9092"],"topics":[
	  {"topic":"platform.item.added","partitions":3,"consumers":["indexer","notifier"],"seen":12,"lastEvent":"2026-10-03T12:00:05Z"},
	  {"topic":"platform.item.removed","partitions":1,"consumers":null,"seen":0}
	],"groups":["indexer","notifier"]}`
	code, out, errs := run(t, "events", "--url", srv.URL, "--topics")
	want := "TOPIC                  PARTITIONS  CONSUMERS          SEEN  LAST\n" +
		"platform.item.added    3           indexer, notifier  12    2026-10-03T12:00:05Z\n" +
		"platform.item.removed  1           -                  0     -\n"
	if code != exitcode.OK || out != want {
		t.Fatalf("want 0 and\n%s\ngot %d\n%s\n%s", want, code, out, errs)
	}
	if p.called("GET "+eventsPath) != 0 {
		t.Errorf("the topics are the topology's alone: %v", p.calls)
	}

	code, out, errs = run(t, "events", "--url", srv.URL, "--topics", "--json")
	var topo Topology
	if code != exitcode.OK || json.Unmarshal([]byte(out), &topo) != nil || len(topo.Topics) != 2 {
		t.Fatalf("--topics --json: %d\n%s\n%s", code, out, errs)
	}

	p.topology = `{"available":false,"note":"Kafka introspection is unavailable (KAFKA_BROKERS unset)"}`
	code, _, errs = run(t, "events", "--url", srv.URL, "--topics")
	if code != exitcode.NotOffered || !strings.Contains(errs, "KAFKA_BROKERS unset") {
		t.Errorf("no bus: want 3 with the portal's note, got %d %q", code, errs)
	}

	p.topology = `{"available":true,"topics":null}`
	if code, out, _ = run(t, "events", "--url", srv.URL, "--topics"); code != exitcode.OK || out != "no topics — the bus has none yet\n" {
		t.Errorf("a bus without topics: %d %q", code, out)
	}
	p.topology = `{"available":true,"topics":null,"note":"metadata: dial tcp: i/o timeout"}`
	code, out, errs = run(t, "events", "--url", srv.URL, "--topics")
	if code != exitcode.Undetermined || out != "" || !strings.Contains(errs, "i/o timeout") {
		t.Errorf("topics the portal could not read are not none: %d %q %q", code, out, errs)
	}
}

func TestRC26FollowPrintsWhatItHasNotPrintedEveryFourSeconds(t *testing.T) {
	if shippedInterval != 4*time.Second {
		t.Fatalf("the tap is read again every 4 seconds, not %s", shippedInterval)
	}
	p, srv := newPortal(t)
	p.onEvents = func(p *fakePortal, n int) {
		switch n {
		case 1:
			p.events = tapAnswer(busEvent(2, 2), busEvent(1, 1))
		case 2: // nothing new
		case 3:
			p.status = http.StatusBadGateway // passes
		case 4:
			p.events = tapAnswer(busEvent(4, 4), busEvent(3, 3), busEvent(2, 2))
		case 5:
			// portal-api started again, or another replica answered: its own
			// seq, the same messages.
			p.events = tapAnswer(busEvent(1, 5), busEvent(9, 4), busEvent(8, 3))
		default:
			interrupt()
		}
	}
	code, out, errs := run(t, "events", "--url", srv.URL, "--follow", "--topic", "platform.item.added")
	if code != 130 {
		t.Fatalf("Ctrl-C: want 130, got %d\n%s\n%s", code, out, errs)
	}
	want := "TIME                  TOPIC                TYPE   ITEM    AT\n" +
		"2026-10-03T12:00:01Z  platform.item.added  added  item-1  p0·1\n" +
		"2026-10-03T12:00:02Z  platform.item.added  added  item-2  p0·2\n" +
		"2026-10-03T12:00:03Z  platform.item.added  added  item-3  p0·3\n" +
		"2026-10-03T12:00:04Z  platform.item.added  added  item-4  p0·4\n" +
		"2026-10-03T12:00:05Z  platform.item.added  added  item-5  p0·5\n"
	if out != want {
		t.Fatalf("each event once, oldest first:\n got:\n%s\nwant:\n%s", out, want)
	}
	if strings.Count(errs, "still following") != 1 {
		t.Errorf("a failure that passes is said once: %q", errs)
	}
	if n := p.called("GET " + eventsPath + "?topic=platform.item.added"); n < 5 {
		t.Errorf("every read is of the topic asked for: %v", p.calls)
	}
}

func TestRC26FollowStartsAtTheLimitAndPrintsJSONLines(t *testing.T) {
	p, srv := newPortal(t)
	p.onEvents = func(p *fakePortal, n int) {
		switch n {
		case 1:
			p.events = tapAnswer(busEvent(3, 3), busEvent(2, 2), busEvent(1, 1))
		case 2:
			p.events = tapAnswer(busEvent(4, 4), busEvent(3, 3), busEvent(2, 2), busEvent(1, 1))
		default:
			interrupt()
		}
	}
	code, out, errs := run(t, "events", "--url", srv.URL, "--follow", "--limit", "1", "--json")
	if code != 130 {
		t.Fatalf("want 130, got %d\n%s\n%s", code, out, errs)
	}
	var offsets []int64
	for _, l := range strings.Split(strings.TrimSpace(out), "\n") {
		var e Event
		if err := json.Unmarshal([]byte(l), &e); err != nil {
			t.Fatalf("one object a line: %v\n%s", err, out)
		}
		offsets = append(offsets, e.Offset)
	}
	if fmt.Sprint(offsets) != "[3 4]" {
		t.Errorf("the newest one, then what came after it, never what --limit left out: %v", offsets)
	}
}

func TestRC26FollowOfAnEmptyTapWaitsAndARefusalEndsIt(t *testing.T) {
	p, srv := newPortal(t)
	p.onEvents = func(p *fakePortal, n int) {
		if n == 3 {
			p.status = http.StatusForbidden
		}
	}
	code, out, errs := run(t, "events", "--url", srv.URL, "--follow")
	if code != exitcode.Forbidden || out != "" || strings.Count(errs, "no events yet") != 1 {
		t.Fatalf("want 5, waiting said once on stderr: %d %q %q", code, out, errs)
	}
}

func TestRC26UsageOfTopicsAndFollow(t *testing.T) {
	p, srv := newPortal(t)
	usageCases(t, p, map[string][]string{
		"topics and follow":  {"events", "--url", srv.URL, "--topics", "--follow"},
		"topics and a topic": {"events", "--url", srv.URL, "--topics", "--topic", "platform.item.added"},
		"topics and a limit": {"events", "--url", srv.URL, "--topics", "--limit", "5"},
		"topics and payload": {"events", "--url", srv.URL, "--topics", "--payload"},
	})
	if code, out, _ := run(t, "help"); code != exitcode.OK || !strings.Contains(out, "--topics") || !strings.Contains(out, "every 4 seconds") {
		t.Errorf("help names both:\n%s", out)
	}
}
