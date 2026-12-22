package invoke

import (
	"slices"
	"strings"

	"github.com/zaentrum/zae/internal/capability"
)

// optionOf is the option that fills a field a refusal names, "" where the
// command declares none, or more than one. A field is a member of the body the
// command declares, by its name or by the members that lead to it, with dots
// between them; or an input sent under its own name, in the query or in a body
// the command does not declare.
func optionOf(cmd *capability.Command, field string) string {
	if field == "" {
		return ""
	}
	var names []string
	member := false
	if len(cmd.Body) > 0 {
		body, err := parseJSON(cmd.Body)
		if err != nil {
			return ""
		}
		leaves(body, nil, func(path []string, v any) {
			if len(path) == 0 || path[len(path)-1] != field && strings.Join(path, ".") != field {
				return
			}
			member = true
			s, _ := v.(string)
			if m := wholePlaceholder.FindStringSubmatch(s); m != nil && !slices.Contains(names, m[1]) {
				names = append(names, m[1])
			}
		})
	}
	if !member {
		p := cmd.Param(field)
		if p == nil || inPath(cmd, p) {
			return ""
		}
		// With a body declared, only the query carries an input under
		// its own name.
		inBody := map[string]bool{}
		collectNames(cmd.Body, inBody)
		if len(cmd.Body) > 0 && (inBody[p.Name] || p.In == "body" || p.Secret || p.Type == "file") {
			return ""
		}
		names = []string{field}
	}
	if len(names) != 1 {
		return ""
	}
	p := cmd.Param(names[0])
	if p == nil || cmd.Paged(p.Name) {
		return ""
	}
	return optionName(p)
}
