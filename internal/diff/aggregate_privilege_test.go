package diff

import (
	"testing"

	"github.com/pgplex/pgschema/ir"
)

// A privilege on an aggregate and the aggregate itself are read with a
// different search_path. They must still lead to the same key.
func TestPrivilegeRoutineKey(t *testing.T) {
	tests := []struct {
		objectName string // as GetPrivilegesForSchema names the aggregate
		aggregate  ir.Aggregate
		want       string
	}{
		{"total(integer)", ir.Aggregate{Name: "total", ArgumentTypes: "integer"}, "total(integer)"},
		{"count_all()", ir.Aggregate{Name: "count_all"}, "count_all()"},
		{`"Order Total"(integer)`, ir.Aggregate{Name: "Order Total", ArgumentTypes: "integer"}, "Order Total(integer)"},
		{`"say ""hi"""(text)`, ir.Aggregate{Name: `say "hi"`, ArgumentTypes: "text"}, `say "hi"(text)`},
		{`"odd(name"(integer)`, ir.Aggregate{Name: "odd(name", ArgumentTypes: "integer"}, "odd(name(integer)"},
		// The privilege qualifies a type of another schema. The aggregate
		// does not when that schema is on the session's search_path.
		{"kind_count(shared.kind, double precision)", ir.Aggregate{Name: "kind_count", ArgumentTypes: "kind, double precision"}, "kind_count(kind, double precision)"},
		{`pick("My Schema"."My.Type"[], shared.kind[])`, ir.Aggregate{Name: "pick", ArgumentTypes: `"My.Type"[], shared.kind[]`}, `pick("My.Type"[], kind[])`},
	}
	for _, tt := range tests {
		if got := privilegeRoutineKey(tt.objectName); got != tt.want {
			t.Errorf("privilegeRoutineKey(%q) = %q, want %q", tt.objectName, got, tt.want)
		}
		if got := aggregatePrivilegeKey(&tt.aggregate); got != tt.want {
			t.Errorf("aggregatePrivilegeKey(%s(%s)) = %q, want %q", tt.aggregate.Name, tt.aggregate.ArgumentTypes, got, tt.want)
		}
	}
}
