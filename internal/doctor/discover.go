package doctor

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"strings"

	"github.com/zaentrum/zae/internal/capability"
)

// checkDiscovery reports whether the dynamic surface exists. Its absence on an
// older instance is reported as the roadmap item it is — doctor describing the
// dynamic system's own absence honestly.
func checkDiscovery(base fmt.Stringer) Result {
	doc, err := capability.Fetch(context.Background(), base.String())
	switch {
	case err == nil:
		// A platform service the document names as not answered declares
		// nothing now (R.C28): it has a line of its own, and is not counted.
		n := 0
		for i := range doc.Services {
			if !doc.NotAnswered(&doc.Services[i]) {
				n++
			}
		}
		return Result{Name: "capability discovery", Status: OK,
			Detail: fmt.Sprintf("%d service(s) declare capabilities (schema v%d)", n, doc.CapabilityVersion)}
	case errors.Is(err, capability.ErrSchema):
		return Result{Name: "capability discovery", Status: Warn, Detail: err.Error(), Fix: "upgrade zae"}
	case errors.Is(err, capability.ErrUnsupported):
		return Result{Name: "capability discovery", Status: Skip,
			Detail: "not implemented by this instance yet — zae runs with its static core only"}
	default:
		return Result{Name: "capability discovery", Status: Skip, Detail: err.Error()}
	}
}

// Discover prints the instance's declared capability surface.
func Discover(args []string) int {
	fs := flag.NewFlagSet("discover", flag.ExitOnError)
	rawURL := fs.String("url", "", "public URL of the instance (required)")
	_ = fs.Parse(args)
	if *rawURL == "" {
		fmt.Fprintln(stderr, "discover: --url is required")
		return 2
	}
	doc, err := capability.Fetch(context.Background(), *rawURL)
	if errors.Is(err, capability.ErrUnsupported) {
		fmt.Fprintln(stdout, "this instance does not implement capability discovery yet")
		fmt.Fprintln(stdout, "zae's static core (doctor) still works against it.")
		return 0
	}
	if err != nil && doc == nil {
		fmt.Fprintln(stderr, "discover:", err)
		return 1
	}
	if err != nil { // schema newer than us: show what we can, say so
		fmt.Fprintln(stderr, "discover: warning:", err)
	}
	fmt.Fprintf(stdout, "capability schema v%d · %d service(s)\n\n", doc.CapabilityVersion, len(doc.Services))
	for _, s := range doc.Services {
		// What a descriptor says is text, and nothing a terminal acts on.
		if s.Version != "" {
			fmt.Fprintf(stdout, "%s (%s %s)\n", text(s.Service), text(s.Kind), text(s.Version))
		} else {
			fmt.Fprintf(stdout, "%s (%s)\n", text(s.Service), text(s.Kind))
		}
		// A platform service that did not answer (R.C28) is named, with
		// nothing it declares.
		if doc.NotAnswered(&s) {
			if s.LeftOut() {
				fmt.Fprintln(stdout, "  the platform left its descriptor out, so its commands can't run; portal-api's log says why")
			} else {
				fmt.Fprintln(stdout, "  did not answer the platform, so its commands can't run now")
			}
			fmt.Fprintln(stdout)
			continue
		}
		for _, c := range s.Commands {
			fmt.Fprintf(stdout, "  zae %s %-18s %s\n", text(s.Service), text(c.Name), text(c.Summary))
		}
		for _, c := range s.Checks {
			fmt.Fprintf(stdout, "  check: %s\n", text(c.Name))
		}
		if len(s.Topics) > 0 {
			fmt.Fprintf(stdout, "  topics: %s\n", text(strings.Join(s.Topics, ", ")))
		}
		fmt.Fprintln(stdout)
	}
	return 0
}
