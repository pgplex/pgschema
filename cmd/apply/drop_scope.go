package apply

import (
	"regexp"
	"strings"

	"github.com/pgplex/pgschema/internal/plan"
	"github.com/pgplex/pgschema/ir"
)

// A plan names the objects of its schema without the schema, and apply runs it
// with public behind the target schema on the search path. A DROP of an object
// that an earlier statement of the plan already removed, such as an index with
// its column or a sequence with the table that owns it, would then find the
// object of that name in public and drop it.
//
// qualifyDrops names the target schema in each DROP, so the object is dropped
// where the plan read it, or IF EXISTS skips it. The types of a routine's
// arguments are still found through the search path. The plan itself stays
// unqualified, and one plan can be applied to any tenant schema.
//
// Only a step the planner wrote, which carries the type of its object, is
// changed. A step added by hand runs as written: its DROP may mean a temporary
// table, which PostgreSQL finds ahead of the search path.
func qualifyDrops(groups []plan.ExecutionGroup, schema string) []plan.ExecutionGroup {
	if schema == "public" {
		return groups
	}
	target := ir.QuoteIdentifier(schema) + "."
	qualified := make([]plan.ExecutionGroup, len(groups))
	for i, group := range groups {
		qualified[i].Steps = make([]plan.Step, len(group.Steps))
		for j, step := range group.Steps {
			if at := droppedName(step.SQL); at >= 0 && step.Type != "" {
				step.SQL = step.SQL[:at] + target + step.SQL[at:]
			}
			qualified[i].Steps[j] = step
		}
	}
	return qualified
}

var (
	// dropStart ends where the name of the object starts or, with a second
	// group, the name of a trigger or a policy, which is found by its table.
	dropStart = regexp.MustCompile(`(?is)^\s*DROP\s+(?:` +
		`INDEX(?:\s+CONCURRENTLY)?|SEQUENCE|TABLE|VIEW|MATERIALIZED\s+VIEW|TYPE|DOMAIN|FUNCTION|PROCEDURE|AGGREGATE` +
		`|(TRIGGER|POLICY))\s+(?:IF\s+EXISTS\s+)?`)
	dropIdentifier = regexp.MustCompile(`^(?:"(?:[^"]|"")*"|[^\s";,.()]+)`)
	dropOn         = regexp.MustCompile(`(?i)^\s+ON\s+`)
)

// droppedName returns where the name starts that a DROP at the start of a
// step looks up through the search path, or -1: when the step is not such a
// DROP, or the name already has a schema.
func droppedName(sql string) int {
	m := dropStart.FindStringSubmatchIndex(sql)
	if m == nil {
		return -1
	}
	at := m[1]
	if m[2] >= 0 {
		name := dropIdentifier.FindString(sql[at:])
		on := dropOn.FindString(sql[at+len(name):])
		if name == "" || on == "" {
			return -1
		}
		at += len(name) + len(on)
	}
	name := dropIdentifier.FindString(sql[at:])
	if name == "" || strings.HasPrefix(strings.TrimSpace(sql[at+len(name):]), ".") {
		return -1
	}
	return at
}
