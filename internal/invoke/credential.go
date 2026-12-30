package invoke

import (
	"regexp"
	"slices"
	"strings"
)

// A setting's value that is a credential.
//
// A command that stores a setting takes its value as an argument like any
// other: whether it is a secret goes by the setting's name, which a
// descriptor can't say of an input. So zae goes by the name itself, and by no
// service's list of names.

// credentialName is the name of a credential: a word of one anywhere in it,
// or "key" as its last part.
var credentialName = regexp.MustCompile(`(?i)secret|token|passw(or)?d|credential|api[._-]?key|(^|[._-])key$`)

// minCredential is the fewest bytes of a hidden value that is taken out of a
// text, a service's refusal among them. What zae writes of the input itself is
// "set" at any length.
const minCredential = 6

// hideCredential has zae show the input `value` as a secret's, "set", where
// the setting's name is a credential's. The name is the input `key`. A
// command without that input but with a plan has it in the plan's answer, as
// a member `key`; where that answer gives none, or can't be read, the name
// may be a credential's and the value is not shown either. What is sent is
// the value as it was typed.
func (r *run) hideCredential() {
	value := r.in.get("value")
	if value == nil || !value.given || value.p.Secret || value.file != nil {
		return
	}
	var names []string
	if key := r.in.get("key"); key != nil && key.given {
		names = key.texts
	} else if r.cmd.Confirm != nil && r.cmd.Confirm.Plan != nil {
		if names = keysOf(r.plan); len(names) == 0 {
			value.hidden = true
		}
	}
	if slices.ContainsFunc(names, func(name string) bool { return credentialName.MatchString(strings.TrimSpace(name)) }) {
		value.hidden = true
	}
	if value.hidden {
		value.shown = "set"
	}
}

// keysOf are the texts of every member `key` of an answer, however deep.
func keysOf(v any) []string {
	var out []string
	switch x := v.(type) {
	case *object:
		for _, name := range x.keys {
			if s, ok := x.vals[name].(string); ok && name == "key" {
				out = append(out, s)
				continue
			}
			out = append(out, keysOf(x.vals[name])...)
		}
	case []any:
		for _, e := range x {
			out = append(out, keysOf(e)...)
		}
	}
	return out
}
