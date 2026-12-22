package invoke

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/zaentrum/zae/internal/exitcode"
	"github.com/zaentrum/zae/internal/instance"
)

// R.C24: a refusal that names its case holds the code in error and the
// sentence in message (ADR-0023). zae prints the sentence - for a test mail,
// what the mail server answered - and, where an answer holds only one of the
// two, that one, as before.
func TestRC24ARefusalPrintsItsSentenceNotItsCode(t *testing.T) {
	const command = `{"name": "test", "summary": "sends the test mail", "method": "POST",
	  "path": "/api/mail/test", "role": "admin",
	  "params": [{"name": "address", "in": "body", "required": true, "positional": true}],
	  "body": {"to": "{address}"}}`
	const both = `{"error": "mail_refused", "values": {"code": 550}, "message": "The mail server refused the mail: 550 no such user."}`
	cases := map[string]struct {
		status     int
		body, want string
	}{
		"both":                 {http.StatusBadGateway, both, "HTTP 502: The mail server refused the mail: 550 no such user."},
		"both, on a 404":       {http.StatusNotFound, both, "HTTP 404: The mail server refused the mail: 550 no such user."},
		"error alone":          {http.StatusBadGateway, `{"error": "no such server"}`, "HTTP 502: no such server"},
		"message alone":        {http.StatusBadGateway, `{"message": "no such server"}`, "HTTP 502: no such server"},
		"a message of nothing": {http.StatusBadGateway, `{"error": "mail_refused", "message": " "}`, "HTTP 502: mail_refused"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Setenv(instance.TokenEnv, "the-bearer")
			f := instanceOf(t, document(addon("sample", command)))
			f.on("POST /api/portal/apps/sample/api/mail/test", func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(c.status)
				fmt.Fprint(w, c.body)
			})
			code, _, errs := f.zae(t, "sample", "test", "ada@example.org")
			if code != exitcode.Failed || !strings.Contains(errs, c.want) || (name == "both" && strings.Contains(errs, "mail_refused")) {
				t.Errorf("exit %d, %q; want 1 and %q", code, errs, c.want)
			}
		})
	}
}
