package ir

import (
	"context"
	"reflect"
	"testing"
)

// dataTables decides which tables are read without touching the database, so
// an inspector whose config selects nothing to read issues no query for rows.
func TestInspector_DataTables(t *testing.T) {
	newIR := func() *IR {
		schema := NewIR()
		dbSchema := schema.getOrCreateSchema("public")
		dbSchema.Tables["country"] = &Table{
			Schema: "public",
			Name:   "country",
			Columns: []*Column{
				{Name: "code", Position: 1},
				{Name: "name", Position: 2},
				{Name: "updated_at", Position: 3},
				{Name: "synced_at", Position: 4},
			},
			Constraints: primaryKey(&ConstraintColumn{Name: "code", Position: 1}),
		}
		dbSchema.Tables["audit_log"] = &Table{
			Schema: "public",
			Name:   "audit_log",
			Columns: []*Column{
				{Name: "message", Position: 1},
				{Name: "updated_at", Position: 2},
			},
			Constraints: map[string]*Constraint{},
		}
		dbSchema.Tables["users"] = &Table{
			Schema:      "public",
			Name:        "users",
			Columns:     []*Column{{Name: "id", Position: 1}, {Name: "updated_at", Position: 2}},
			Constraints: primaryKey(&ConstraintColumn{Name: "id", Position: 1}),
		}
		return schema
	}
	names := func(tables []*Table) []string {
		var result []string
		for _, table := range tables {
			result = append(result, table.Name)
		}
		return result
	}

	t.Run("nil config", func(t *testing.T) {
		schema := newIR()
		inspector := &Inspector{}
		if got := inspector.dataTables(schema, "public"); len(got) != 0 {
			t.Errorf("dataTables() = %v, want none", names(got))
		}
		for name, table := range schema.Schemas["public"].Tables {
			if table.DataManaged || table.IgnoredDataColumns != nil {
				t.Errorf("table %q was marked without a config", name)
			}
		}
	})

	t.Run("config matches no table", func(t *testing.T) {
		schema := newIR()
		inspector := &Inspector{DataConfig: &DataConfig{Tables: []string{"ref_*"}, IgnoreColumns: []string{"updated_at"}}}
		if got := inspector.dataTables(schema, "public"); len(got) != 0 {
			t.Errorf("dataTables() = %v, want none", names(got))
		}
		for name, table := range schema.Schemas["public"].Tables {
			if table.DataManaged || table.IgnoredDataColumns != nil {
				t.Errorf("table %q was marked though it is not listed", name)
			}
		}
	})

	t.Run("schema not inspected", func(t *testing.T) {
		inspector := &Inspector{DataConfig: &DataConfig{Tables: []string{"*"}}}
		if got := inspector.dataTables(newIR(), "other"); len(got) != 0 {
			t.Errorf("dataTables() = %v, want none", names(got))
		}
	})

	t.Run("listed tables", func(t *testing.T) {
		schema := newIR()
		inspector := &Inspector{DataConfig: &DataConfig{
			Tables:        []string{"country", "audit_log"},
			IgnoreColumns: []string{"updated_at", "country.synced_at", "audit_log.synced_at", "missing"},
		}}
		got := names(inspector.dataTables(schema, "public"))
		if want := []string{"country"}; !reflect.DeepEqual(got, want) {
			t.Errorf("dataTables() = %v, want %v (only tables with a primary key are read)", got, want)
		}

		tables := schema.Schemas["public"].Tables
		country := tables["country"]
		if !country.DataManaged {
			t.Error("country is not DataManaged")
		}
		if want := []string{"updated_at", "synced_at"}; !reflect.DeepEqual(country.IgnoredDataColumns, want) {
			t.Errorf("country.IgnoredDataColumns = %v, want %v", country.IgnoredDataColumns, want)
		}

		auditLog := tables["audit_log"]
		if !auditLog.DataManaged {
			t.Error("audit_log has no primary key but is listed, so it must be DataManaged")
		}
		if want := []string{"updated_at"}; !reflect.DeepEqual(auditLog.IgnoredDataColumns, want) {
			t.Errorf("audit_log.IgnoredDataColumns = %v, want %v", auditLog.IgnoredDataColumns, want)
		}

		users := tables["users"]
		if users.DataManaged || users.IgnoredDataColumns != nil {
			t.Errorf("users is not listed but got DataManaged=%v IgnoredDataColumns=%v", users.DataManaged, users.IgnoredDataColumns)
		}
	})

	t.Run("tables are read in name order", func(t *testing.T) {
		inspector := &Inspector{DataConfig: &DataConfig{Tables: []string{"*"}}}
		got := names(inspector.dataTables(newIR(), "public"))
		if want := []string{"country", "users"}; !reflect.DeepEqual(got, want) {
			t.Errorf("dataTables() = %v, want %v", got, want)
		}
	})
}

// With nothing to read, loading rows must not reach the database: this
// inspector has no connection at all.
func TestInspector_LoadDataRowsWithoutTables(t *testing.T) {
	schema := NewIR()
	dbSchema := schema.getOrCreateSchema("public")
	dbSchema.Tables["audit_log"] = &Table{
		Schema:      "public",
		Name:        "audit_log",
		Columns:     []*Column{{Name: "message", Position: 1}},
		Constraints: map[string]*Constraint{},
	}

	for name, config := range map[string]*DataConfig{
		"nil config":             nil,
		"matches no table":       {Tables: []string{"country"}},
		"only a keyless table":   {Tables: []string{"audit_log"}},
		"empty list of patterns": {},
	} {
		t.Run(name, func(t *testing.T) {
			inspector := &Inspector{DataConfig: config}
			if err := inspector.loadDataRows(context.Background(), schema, "public"); err != nil {
				t.Errorf("loadDataRows() error = %v", err)
			}
			if rows := dbSchema.Tables["audit_log"].Rows; rows != nil {
				t.Errorf("Rows = %v, want nil", rows)
			}
		})
	}
}
