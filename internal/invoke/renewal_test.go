package invoke

import (
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/zaentrum/zae/internal/exitcode"
	"github.com/zaentrum/zae/internal/idptest"
)

func signedInTo(t *testing.T, commands string) (*fake, *idptest.Provider) {
	t.Helper()
	f := instanceOf(t, document(platform("catalog", "/api/manage", commands)))
	idp := idptest.New(t)
	idp.SignIn(t, f.URL)
	return f, idp
}

func TestACallAfterARenewalWithoutAnAnswerIsUndetermined(t *testing.T) {
	f, idp := signedInTo(t, activity)
	idp.ComesUp(t, f.URL, idptest.NoAnswer, 1)
	code, out, errs := f.zae(t, "catalog", "activity")
	if code != exitcode.Undetermined || !strings.HasPrefix(errs, "zae: undetermined: catalog activity: ") ||
		!strings.Contains(errs, "no answer from its identity provider") || strings.Contains(out+errs, "forbidden") {
		t.Errorf("want 4 and nothing refused, got %d %q", code, errs)
	}
	f.nothingSent(t)
}

func TestACallAfterARefusedRenewalSaysToSignInAgain(t *testing.T) {
	f, idp := signedInTo(t, activity)
	idp.ComesUp(t, f.URL, idptest.Refusal, 1)
	code, _, errs := f.zae(t, "catalog", "activity")
	if code != exitcode.Forbidden || !strings.Contains(errs, "session expired — run: zae login --url "+f.URL) {
		t.Errorf("want 5 and sign in again, got %d %q", code, errs)
	}
}

func TestAWaitGoesOnPastARenewalWithoutAnAnswer(t *testing.T) {
	quickly(t)
	f, idp := signedInTo(t, `{"name": "go", "summary": "starts a run", "method": "POST", "path": "/go",
	  "wait": {"read": {"path": "/state"}, "until": {"path": "state", "is": "ok"}}}`)
	f.answers("POST /api/manage/go", `{}`)
	var mu sync.Mutex
	reads := 0
	f.on("GET /api/manage/state", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if reads++; reads == 1 {
			idp.ComesUp(t, f.URL, idptest.NoAnswer, 2)
			fmt.Fprint(w, `{"state": "running"}`)
			return
		}
		fmt.Fprint(w, `{"state": "ok"}`)
	})
	code, out, errs := f.zae(t, "catalog", "go", "--yes", "--wait")
	if code != exitcode.OK || reads != 2 || strings.Contains(out+errs, "forbidden") {
		t.Errorf("want 0 after 2 reads, got %d after %d\n%s\n%s", code, reads, out, errs)
	}
}

// The renewal gets no answer as the call is made again for an event, and as
// a stream that broke is opened again.
func TestAFollowGoesOnPastARenewalWithoutAnAnswer(t *testing.T) {
	quickly(t)
	f, idp := signedInTo(t, activity)
	var mu sync.Mutex
	steps := `{"id": 1, "name": "analyse", "state": "done"}`
	f.on("GET /api/manage/steps", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		fmt.Fprintf(w, `{"steps": [%s]}`, steps)
	})
	s := f.stream("GET /api/manage/events")
	ctrlC := interrupts(t)
	run := f.start(t, "catalog", "activity", "--follow")
	<-s.connected
	run.prints(t, "analyse  done\n")

	idp.ComesUp(t, f.URL, idptest.NoAnswer, 1)
	s.events <- "data: while the provider is away\n\n"
	mu.Lock()
	steps = `{"id": 2, "name": "package", "state": "running"}, {"id": 1, "name": "analyse", "state": "done"}`
	mu.Unlock()
	s.events <- "data: again\n\n"
	run.prints(t, "package  running\n")

	idp.ComesUp(t, f.URL, idptest.NoAnswer, 2)
	s.breakNow <- struct{}{}
	select {
	case <-s.connected:
	case code := <-run.ended:
		t.Fatalf("the follow ended with %d: %s", code, run.errs.String())
	}

	ctrlC()
	if code := <-run.ended; code != 130 || strings.Contains(run.errs.String(), "forbidden") {
		t.Errorf("Ctrl-C ends the follow: %d %q", code, run.errs.String())
	}
}
