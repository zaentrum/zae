package invoke

import (
	"fmt"
	"strings"
	"text/tabwriter"

	"github.com/zaentrum/zae/internal/capability"
)

// help prints `zae <service> <command> --help`: the command's inputs with
// their lines, and those of zae's own flags the command has a use for. Every
// word of it but zae's own is the descriptor's, and printed as text.
func (r *run) help() {
	cmd := r.cmd
	usage := "zae " + clean(r.name())
	var args, flags [][2]string
	for i := range cmd.Params {
		p := &cmd.Params[i]
		if cmd.Paged(p.Name) {
			continue
		}
		name := clean(capability.FlagName(p.Name))
		line := clean(p.Summary)
		note := func(s string) {
			if line != "" {
				line += " "
			}
			line += "(" + s + ")"
		}
		if p.Values != nil && p.Type != "file" && !p.Secret {
			words := make([]string, len(p.Values.Words))
			for i, w := range p.Values.Words {
				words[i] = clean(w)
			}
			note("one of: " + strings.Join(words, ", "))
		}
		if p.Clear != nil && p.Type != "file" && !p.Secret {
			note(clean(*p.Clear) + " empties it")
		}
		if len(p.Default) > 0 && p.Type != "file" && !p.Secret {
			if v, err := parseJSON(p.Default); err == nil && v != nil {
				note("default: " + cell(v, "", nil))
			}
		}
		if p.Required {
			note("required")
		}
		switch {
		case p.Secret:
			note("a secret: asked for without echo, or --" + name + "-file FILE, or --" + name + "-stdin")
			flags = append(flags, [2]string{"--" + name, line})
		case p.Positional:
			arg := "<" + name + ">"
			if p.Type == "list" {
				arg += "…"
			}
			if !p.Required {
				arg = "[" + arg + "]"
			}
			usage += " " + arg
			if p.Type == "file" {
				note("a file, or - for stdin")
			}
			args = append(args, [2]string{"<" + name + ">", line})
		case p.Type == "bool":
			flags = append(flags, [2]string{"--" + name, line})
		case p.Type == "list":
			note("once for each value")
			flags = append(flags, [2]string{"--" + name + " VALUE", line})
		case p.Type == "file":
			note("a file, or - for stdin")
			flags = append(flags, [2]string{"--" + name + " FILE", line})
		case p.Type == "int":
			flags = append(flags, [2]string{"--" + name + " N", line})
		default:
			flags = append(flags, [2]string{"--" + name + " VALUE", line})
		}
	}

	own := [][2]string{{"--url URL", "the instance whose command this is (required)"}}
	if cmd.Confirm != nil {
		own = append(own, [2]string{"--yes", "go on without asking"})
	}
	if cmd.Page != nil {
		if cmd.Watch == nil || !cmd.Watch.Always {
			own = append(own, [2]string{"--limit N", fmt.Sprintf("how many rows, %d at most", pageMax(cmd.Page))})
		}
		if cmd.Reads() {
			// --all makes the call once for each page: taken where it reads.
			own = append(own, [2]string{"--all", "every page"})
		}
	}
	if file := r.fileOut(); file.Set() {
		named := "the answer gives it"
		if file.OfMember() {
			named = "the command gives it"
		}
		own = append(own,
			[2]string{"--output FILE", "where the file goes: a file, - for stdout, or a folder for the name " + named},
			[2]string{"--force", "write over a file that is there already"})
	}
	if cmd.Output != nil && cmd.Output.Follow != nil && cmd.Reads() {
		own = append(own, [2]string{"--follow", "stay, and print what is new until Ctrl-C"})
	}
	if cmd.Watch != nil && !cmd.Watch.Always {
		own = append(own, [2]string{"--follow", "stay, and print each row once until it ends or Ctrl-C"})
	}
	if cmd.Wait != nil {
		own = append(own,
			[2]string{"--wait", "stay until it is done, and print how it ended"},
			[2]string{"--timeout DURATION", "how long --wait waits, such as 90s or 10m"})
	}
	own = append(own, [2]string{"--json", "print the service's answer as it came"})

	fmt.Fprintf(stdout, "%s --url … [flags]\n", usage)
	if s := strings.TrimSpace(cmd.Summary); s != "" {
		fmt.Fprintf(stdout, "  %s\n", clean(s))
	}
	tw := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	list := func(title string, rows [][2]string) {
		if len(rows) == 0 {
			return
		}
		fmt.Fprintf(tw, "\n%s\n", title)
		for _, row := range rows {
			fmt.Fprintf(tw, "  %s\t%s\n", row[0], row[1])
		}
	}
	list("arguments:", args)
	list("flags:", flags)
	list("zae's own flags:", own)
	tw.Flush()
}
