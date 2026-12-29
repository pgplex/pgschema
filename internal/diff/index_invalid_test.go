package diff

import (
	"strings"
	"testing"

	"github.com/pgplex/pgschema/ir"
)

// issue598Schema builds a schema with one table (or materialized view) holding
// a single index on entries(b) with the given validity.
func issue598Schema(materializedView bool, valid bool, column string) *ir.IR {
	index := &ir.Index{
		Schema:  "public",
		Table:   "entries",
		Name:    "entries_b_idx",
		Type:    ir.IndexTypeRegular,
		Method:  "btree",
		IsValid: valid,
		Columns: []*ir.IndexColumn{{Name: column, Position: 1}},
	}
	schema := &ir.Schema{
		Name:   "public",
		Tables: map[string]*ir.Table{},
		Views:  map[string]*ir.View{},
	}
	if materializedView {
		schema.Views["entries"] = &ir.View{
			Schema:       "public",
			Name:         "entries",
			Materialized: true,
			Definition:   " SELECT id, b FROM entries_src;",
			Indexes:      map[string]*ir.Index{index.Name: index},
		}
	} else {
		schema.Tables["entries"] = &ir.Table{
			Schema: "public",
			Name:   "entries",
			Type:   ir.TableTypeBase,
			Columns: []*ir.Column{
				{Name: "id", Position: 1, DataType: "integer", IsNullable: false},
				{Name: "b", Position: 2, DataType: "integer", IsNullable: true},
				{Name: "c", Position: 3, DataType: "integer", IsNullable: true},
			},
			Indexes: map[string]*ir.Index{index.Name: index},
		}
	}
	return &ir.IR{Schemas: map[string]*ir.Schema{"public": schema}}
}

// TestInvalidIndexIsRebuilt covers an index whose definition matches the
// desired state but that PostgreSQL left invalid, as a cancelled CREATE INDEX
// CONCURRENTLY does. It must be rebuilt, not treated as already present. (#598)
func TestInvalidIndexIsRebuilt(t *testing.T) {
	tests := []struct {
		name             string
		materializedView bool
		currentValid     bool
		currentColumn    string
		wantSQL          string
	}{
		{name: "invalid table index is rebuilt", currentValid: false, currentColumn: "b", wantSQL: "REINDEX INDEX CONCURRENTLY entries_b_idx;"},
		{name: "valid table index is left alone", currentValid: true, currentColumn: "b", wantSQL: ""},
		{name: "invalid materialized view index is rebuilt", materializedView: true, currentValid: false, currentColumn: "b", wantSQL: "REINDEX INDEX CONCURRENTLY entries_b_idx;"},
		{name: "valid materialized view index is left alone", materializedView: true, currentValid: true, currentColumn: "b", wantSQL: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			current := issue598Schema(tt.materializedView, tt.currentValid, tt.currentColumn)
			desired := issue598Schema(tt.materializedView, true, "b")
			sql := strings.TrimSpace(buildSQLFromSteps(GenerateMigration(current, desired, "public")))
			if sql != tt.wantSQL {
				t.Errorf("got:\n%s\nwant:\n%s", sql, tt.wantSQL)
			}
		})
	}
}
