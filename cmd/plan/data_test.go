package plan

import (
	"bytes"
	"strings"
	"testing"

	"github.com/pgplex/pgschema/cmd/util"
	"github.com/pgplex/pgschema/internal/diff"
	"github.com/pgplex/pgschema/ir"
	"github.com/stretchr/testify/require"
)

func dataState() (*ir.IR, *ir.Table) {
	db := ir.NewIR()
	table := &ir.Table{
		Schema: "public", Name: "ref_item", DataManaged: true,
		Columns: []*ir.Column{{Name: "id", DataType: "integer"}},
		Constraints: map[string]*ir.Constraint{"pk": {
			Type: ir.ConstraintTypePrimaryKey, Columns: []*ir.ConstraintColumn{{Name: "id"}},
		}},
		Rows: []*ir.Row{{Values: []*string{new("1")}}},
	}
	db.CreateSchema("public").SetTable(table.Name, table)
	return db, table
}

func TestDataStateSelection(t *testing.T) {
	current, item := dataState()
	missing := ir.NewIR()
	check := func(current *ir.IR, names ...string) error {
		return validateDataState(current, missing, "public", &ir.DataConfig{Tables: names})
	}
	require.NoError(t, check(current))
	require.NoError(t, check(missing, "ref_*"))
	require.NoError(t, check(current, "ref_*", "!ref_item"))
	require.ErrorContains(t, check(missing, "ref_item"), "not in the schema files")
	require.ErrorContains(t, check(current, "ref_*"), `"!ref_item"`)

	// An ignored table may still have a placeholder for its triggers.
	item.IsExternal = true
	require.NoError(t, check(current, "ref_*"))
	require.NoError(t, validateDataState(missing, current, "public", &ir.DataConfig{Tables: []string{"*"}}))
}

func TestDataStateChanges(t *testing.T) {
	cfg := &ir.DataConfig{Tables: []string{"ref_*"}}
	current, old := dataState()
	desired, next := dataState()
	check := func() error { return validateDataState(current, desired, "public", cfg) }
	require.NoError(t, check())
	next.Rows = []*ir.Row{}
	require.ErrorContains(t, check(), "does not empty")
	next.Rows = old.Rows
	old.PartitionOf = "base"
	require.ErrorContains(t, check(), "partition of")
	old.PartitionOf = ""
	old.IsPartitioned = true
	require.ErrorContains(t, check(), "is partitioned")
	old.IsPartitioned = false
	old.AllInheritanceChildren = []ir.TableDependency{{Schema: "archive", Name: "child"}}
	require.ErrorContains(t, check(), `"archive"."child"`)
	old.AllInheritanceChildren = nil

	// A new writable column can be added nullable until the row changes run.
	added := &ir.Column{Name: "label", DataType: "text"}
	next.Columns = append(next.Columns, added)
	next.Rows = []*ir.Row{{Values: []*string{new("1"), new("one")}}}
	require.NoError(t, check())
	next.IgnoredDataColumns = []string{"label"}
	require.ErrorContains(t, check(), `column "label" as NOT NULL`)
	next.IgnoredDataColumns = nil
	added.IsInherited = true
	require.ErrorContains(t, check(), `column "label" as NOT NULL`)
	added.IsInherited = false

	// A domain can still prohibit NULL during the ADD COLUMN.
	schema := desired.Schemas["public"]
	schema.Types["required"] = &ir.Type{Kind: ir.TypeKindDomain, BaseType: "text", NotNull: true}
	schema.Types["wrapped"] = &ir.Type{Kind: ir.TypeKindDomain, BaseType: "public.required"}
	added.DataType = "public.wrapped"
	require.ErrorContains(t, check(), `column "label" as NOT NULL`)
	added.IsNullable = true
	require.ErrorContains(t, check(), `column "label" as NOT NULL`)
	added.DefaultValue = new("'fallback'")
	require.NoError(t, check())

	old.Columns[0].DataType = "bigint"
	require.ErrorContains(t, check(), "cannot change its type")
	old.Constraints["pk"].Columns[0].Name = "other"
	require.ErrorContains(t, check(), "primary key is (other)")
	old.Constraints = nil
	require.ErrorContains(t, check(), "has no primary key")
}

func TestDataForeignKeyActions(t *testing.T) {
	for _, rule := range []string{"CASCADE", "SET NULL", "SET DEFAULT"} {
		key := &ir.IncomingForeignKey{ReferencedColumns: []string{"region", "code"}, DeleteRule: rule, UpdateRule: rule}
		require.Equal(t, "ON DELETE "+rule, ForeignKeyAction(diff.DataChange{Deletes: true}, key))
		require.Equal(t, "ON UPDATE "+rule, ForeignKeyAction(diff.DataChange{UpdatedColumns: []string{"label", "code"}}, key))
		require.Empty(t, ForeignKeyAction(diff.DataChange{UpdatedColumns: []string{"label"}}, key))
		require.Empty(t, ForeignKeyAction(diff.DataChange{}, key))
	}

	current, item := dataState()
	desired, _ := dataState()
	fk := &ir.Constraint{
		Type: ir.ConstraintTypeForeignKey, Name: "ref_fk", ReferencedSchema: "public", ReferencedTable: "ref_item",
		ReferencedColumns: []*ir.ConstraintColumn{{Name: "id"}}, DeleteRule: "CASCADE", UpdateRule: "RESTRICT",
	}
	desired.Schemas["public"].SetTable("child", &ir.Table{
		Name: "child", Schema: "public", Constraints: map[string]*ir.Constraint{"ref_fk": fk},
	})
	check := func() error {
		return rejectForeignKeyActions([]diff.DataChange{{Table: "ref_item", Deletes: true}}, current, desired, "public")
	}
	require.ErrorContains(t, check(), `in the schema files foreign key "ref_fk"`)
	item.IncomingForeignKeys = desired.Schemas["public"].ForeignKeysTo("ref_item")
	require.ErrorContains(t, check(), "NO ACTION or RESTRICT")
	fk.DeleteRule = "SET NULL"
	require.ErrorContains(t, check(), "ON DELETE CASCADE (ON DELETE SET NULL in the schema files)")
	fk.DeleteRule = "NO ACTION"
	current.Schemas["public"].SetTable("child", &ir.Table{Name: "child", Schema: "public"})
	require.ErrorContains(t, check(), "Make the foreign key change")
	current.Schemas["public"].Tables["child"].IsExternal = true
	require.ErrorContains(t, check(), "NO ACTION or RESTRICT")
	item.IncomingForeignKeys[0].Schema = "other"
	require.ErrorContains(t, check(), `"other"."child"`)
	item.IncomingForeignKeys = nil
	require.NoError(t, check())
}

// A foreign key is the same one in both states by its name and its table, and
// every key is looked at: harmless ones before it do not hide it.
func TestDataForeignKeyActions_SameKey(t *testing.T) {
	key := func(schema, table, name, rule string) *ir.IncomingForeignKey {
		return &ir.IncomingForeignKey{Schema: schema, Table: table, Name: name, ReferencedTable: "ref_item", ReferencedColumns: []string{"id"}, DeleteRule: rule, UpdateRule: "NO ACTION"}
	}
	const (
		inBoth     = `foreign key "fk" of table "rate" references the table with ON DELETE CASCADE. PostgreSQL would then`
		inDatabase = "in the database "
		keyFirst   = "Make the foreign key change in a plan of its own first"
	)
	for name, tc := range map[string]struct {
		current []*ir.IncomingForeignKey
		// desired is the key of the schema files with the action.
		table, name string
		want        []string
	}{
		"same key":                   {[]*ir.IncomingForeignKey{key("public", "rate", "fk", "CASCADE")}, "rate", "fk", []string{", and " + inBoth}},
		"harmless key before it":     {[]*ir.IncomingForeignKey{key("public", "audit", "fk", "NO ACTION"), key("public", "rate", "fk", "CASCADE")}, "rate", "fk", []string{inBoth}},
		"only harmless keys":         {[]*ir.IncomingForeignKey{key("public", "audit", "fk", "NO ACTION")}, "rate", "fk", []string{"in the schema files foreign key", "add the foreign key or the action in the next plan"}},
		"another name":               {[]*ir.IncomingForeignKey{key("public", "rate", "old_fk", "CASCADE")}, "rate", "fk", []string{inDatabase + `foreign key "old_fk"`, keyFirst}},
		"another table":              {[]*ir.IncomingForeignKey{key("public", "audit", "fk", "CASCADE")}, "rate", "fk", []string{inDatabase + `foreign key "fk" of table "audit"`, keyFirst}},
		"same table in other schema": {[]*ir.IncomingForeignKey{key("app", "rate", "fk", "CASCADE")}, "rate", "fk", []string{inDatabase + `foreign key "fk" of table "app"."rate"`, "NO ACTION or RESTRICT"}},
	} {
		t.Run(name, func(t *testing.T) {
			current, item := dataState()
			desired, _ := dataState()
			item.IncomingForeignKeys = tc.current
			for _, table := range []string{"audit", "rate"} {
				current.Schemas["public"].SetTable(table, &ir.Table{Name: table, Schema: "public"})
			}
			constraint := func(name, rule string) *ir.Constraint {
				return &ir.Constraint{
					Type: ir.ConstraintTypeForeignKey, Name: name, ReferencedSchema: "public", ReferencedTable: "ref_item",
					ReferencedColumns: []*ir.ConstraintColumn{{Name: "id"}}, DeleteRule: rule, UpdateRule: "NO ACTION",
				}
			}
			desired.Schemas["public"].SetTable(tc.table, &ir.Table{Name: tc.table, Schema: "public", Constraints: map[string]*ir.Constraint{
				"a_harmless": constraint("a_harmless", "NO ACTION"), tc.name: constraint(tc.name, "CASCADE"),
			}})
			// A table whose row change sets nothing off comes first.
			changes := []diff.DataChange{{Table: "color", UpdatedColumns: []string{"name"}}, {Table: "ref_item", Deletes: true}}
			err := rejectForeignKeyActions(changes, current, desired, "public")
			for _, want := range tc.want {
				require.ErrorContains(t, err, want)
			}
		})
	}
}

func TestDataPlanDatabase(t *testing.T) {
	if testing.Short() {
		t.Skip("requires PostgreSQL")
	}
	ctx := t.Context()
	db, host, port, name, user, password := sharedPlanDB.CreateDatabase(t)
	_, err := db.ExecContext(ctx, `
		CREATE SCHEMA tmp_plan;
		SET search_path = tmp_plan;
		CREATE TABLE note (id serial PRIMARY KEY, body text);
		INSERT INTO note (body) VALUES (NULL), (current_schema());
		CREATE TABLE base (id int);
		CREATE TABLE "Odd Name" () INHERITS (base);
		INSERT INTO "Odd Name" VALUES (1);
		CREATE TABLE events (id int) PARTITION BY LIST(id);
		CREATE TABLE rest PARTITION OF events DEFAULT;
		INSERT INTO events VALUES (1);
	`)
	require.NoError(t, err)
	cfg := &ir.DataConfig{Tables: []string{"note"}}
	inspector := ir.NewInspector(db, nil)
	inspector.SetManagedSchema("public")
	inspector.DataConfig = cfg
	desired, err := inspector.BuildIR(ctx, "tmp_plan")
	require.NoError(t, err)
	require.ErrorContains(t, validateDataState(ir.NewIR(), desired, "tmp_plan", cfg), "took its primary key from a sequence")
	err = rejectRowsChangedByLoad(desired, "tmp_plan")
	require.ErrorContains(t, err, `column "body"`)
	require.ErrorContains(t, err, "primary key (2)")

	desired.Schemas["tmp_plan"].SetTable("ignored", &ir.Table{Name: "ignored", IsExternal: true})
	conn := &util.ConnectionConfig{Host: host, Port: port, Database: name, User: user, Password: password, SSLMode: "disable"}
	var warnings bytes.Buffer
	require.NoError(t, warnUnmanagedRows(ctx, &warnings, conn, desired, "tmp_plan", cfg))
	require.Equal(t, 2, strings.Count(warnings.String(), "Warning: "), warnings.String())
	require.Contains(t, warnings.String(), `"Odd Name"`)
	require.Contains(t, warnings.String(), `"events"`)
	require.Equal(t, ir.DataLoadSettings, dataLoadSettings(cfg))
	for _, off := range []*ir.DataConfig{nil, {}} {
		require.Empty(t, dataLoadSettings(off))
		require.NoError(t, warnUnmanagedRows(ctx, &warnings, nil, desired, "tmp_plan", off))
	}
}
