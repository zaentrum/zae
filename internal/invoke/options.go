package invoke

import (
	"net/http"
	"strings"

	"github.com/zaentrum/zae/internal/capability"
)

// A command's options are the inputs a line may leave out: not required, no
// part of the path, and not filled by zae from --limit and --all.

// inPath reports whether an input fills a placeholder of the command's path,
// or says that it does.
func inPath(cmd *capability.Command, p *capability.Param) bool {
	path, _, _ := strings.Cut(cmd.Path, "?")
	return p.In == "path" || p.In == "" && strings.Contains(path, "{"+p.Name+"}")
}

// optionName is an input as a line names it: its flag, or for an argument its
// place.
func optionName(p *capability.Param) string {
	name := clean(capability.FlagName(p.Name))
	if p.Positional && !p.Secret {
		return "<" + name + ">"
	}
	return "--" + name
}

// nothingToChange holds a command that changes something to having been given
// what to change: it answers with the usage line where the line gives none of
// the command's options, and nil where the command runs.
//
// The descriptor's needsOption says which commands those are. Where it says
// nothing, they are a PATCH whose call holds nothing without an option: the
// service would be sent an empty change. Every other command runs, as it did
// before the word.
//
// It goes by the line alone, so that nothing is read, asked or sent. A line
// that lacks a required input, or holds more arguments than the command
// takes, is left to readInputs, which says that.
func nothingToChange(cmd *capability.Command, cl *commandLine) error {
	declared := cmd.NeedsOption
	if declared != nil && !*declared {
		return nil
	}
	if declared == nil && !patchesOptionsAlone(cmd) {
		return nil
	}
	places, list := 0, false
	var options []string
	for i := range cmd.Params {
		p := &cmd.Params[i]
		if cmd.Paged(p.Name) {
			continue
		}
		flag := capability.FlagName(p.Name)
		given := cl.flags[flag] != nil
		switch {
		case p.Secret:
			given = given || cl.flags[flag+"-file"] != nil || cl.flags[flag+"-stdin"] != nil
		case p.Positional:
			given = places < len(cl.args)
			places++
			list = list || p.Type == "list"
		}
		hasDefault := len(p.Default) > 0 && string(p.Default) != "null" && !p.Secret && p.Type != "file"
		switch {
		case inPath(cmd, p) || p.Required:
			// A required secret is asked for, so it is never missing.
			if p.Required && !given && !hasDefault && !p.Secret {
				return nil
			}
			// What is always sent is something to change, where the
			// call alone is read.
			if declared == nil && !inPath(cmd, p) {
				return nil
			}
		case given, declared == nil && hasDefault:
			return nil
		default:
			options = append(options, optionName(p))
		}
	}
	if len(options) == 0 || len(cl.args) > places && !list {
		return nil
	}
	give := "give " + options[0]
	if len(options) > 1 {
		give = "give one of " + strings.Join(options, ", ")
	}
	return &usageError{msg: clean(cmd.Name) + " was given nothing to change: " + give}
}

// patchesOptionsAlone reports a PATCH whose call holds nothing but what its
// inputs and its plan give it: no fixed member of a body, and no query of its
// path's own.
func patchesOptionsAlone(cmd *capability.Command) bool {
	if !strings.EqualFold(cmd.Method, http.MethodPatch) || strings.Contains(cmd.Path, "?") {
		return false
	}
	if len(cmd.Body) == 0 {
		return true
	}
	body, err := parseJSON(cmd.Body)
	if err != nil {
		return false
	}
	alone := true
	leaves(body, nil, func(_ []string, v any) {
		s, _ := v.(string)
		m := wholePlaceholder.FindStringSubmatch(s)
		alone = alone && m != nil && (strings.HasPrefix(m[1], "plan.") || cmd.Param(m[1]) != nil)
	})
	return alone
}

// leaves walks a declared body: every value that is no object, with the
// members that lead to it. A list is one value where it holds nothing.
func leaves(v any, path []string, each func(path []string, v any)) {
	switch x := v.(type) {
	case *object:
		for _, k := range x.keys {
			leaves(x.vals[k], append(path, k), each)
		}
		return
	case []any:
		if len(x) > 0 {
			for _, e := range x {
				leaves(e, path, each)
			}
			return
		}
	}
	each(path, v)
}
