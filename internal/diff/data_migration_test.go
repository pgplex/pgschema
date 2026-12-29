package diff

import (
	"encoding/json"
	"testing"

	"github.com/pgplex/pgschema/ir"
	"github.com/pgplex/pgschema/testutil"
	"github.com/stretchr/testify/require"
)

func TestGenerateMigration_ReportsRowsItCannotCompare(t *testing.T) {
	desired := dataTestTable("country", textColumns("code", "name"), []string{"code"}, []string{"FR", "France"})
	current := dataTestTable("country", textColumns("code", "name"), []string{"code"})
	current.Rows = nil

	_, err := GenerateMigrationForTarget(dataTestIR(current), dataTestIR(desired), "public", 0)
	require.ErrorContains(t, err, `table "country": the rows in the database were not read`)

	require.PanicsWithError(t, err.Error(), func() {
		GenerateMigration(dataTestIR(current), dataTestIR(desired), "public")
	})
}

func TestDataMigrationCycle(t *testing.T) {
	items := func(a, b string) *ir.IR {
		table := dataTestTable("item", textColumns("id", "code"), []string{"id"},
			[]string{"1", a}, []string{"2", b})
		table.Constraints["uk"] = &ir.Constraint{Type: ir.ConstraintTypeUnique, Columns: constraintColumns("code")}
		return dataTestIR(table)
	}
	steps, err := GenerateMigrationForTarget(items("A", "B"), items("B", "A"), "public", 0)
	require.ErrorContains(t, err, "dependencies form a cycle")
	require.Empty(t, steps)
}

func dataTestIR(tables ...*ir.Table) *ir.IR {
	schemaIR := ir.NewIR()
	for _, table := range tables {
		schemaIR.GetOrCreateSchema(table.Schema).SetTable(table.Name, table)
	}
	return schemaIR
}

// Dump writes data separately from the schema export.
func TestGenerateDump_HasNoRowStatements(t *testing.T) {
	country := dataTestTable("country", textColumns("code", "name"), []string{"code"}, []string{"FR", "France"})
	diffs, err := GenerateDump(dataTestIR(country), "public", false)
	require.NoError(t, err)
	for _, step := range diffs {
		require.NotEqual(t, DiffTypeTableData, step.Type)
	}
}

// DataChanges says, for each table with a row change, what a foreign key that
// references the table can react to: that a row is deleted, and which columns
// an UPDATE can change. A generated column is computed again with every
// UPDATE of its row, so it counts once the table has any update, in whichever
// state the column is generated.
func TestDataChanges(t *testing.T) {
	generated := func(name string) *ir.Column {
		expression := "lower(name)"
		return &ir.Column{Name: name, DataType: "text", IsNullable: true, IsGenerated: true, GeneratedExpr: &expression}
	}
	withSlug := func(slug string, rows ...[]string) *ir.Table {
		return dataTestTable("country", append(textColumns("code", "name", "region"), generated(slug)), []string{"code"}, rows...)
	}
	table := func(name string, rows ...[]string) *ir.Table {
		return dataTestTable(name, textColumns("code", "name", "region"), []string{"code"}, rows...)
	}

	current := dataTestIR(
		withSlug("old_slug", []string{"AU", "Australia", "Oceania"}, []string{"NZ", "New Zealand", "Oceania"}, []string{"FJ", "Fiji", "Oceania"}),
		table("city", []string{"SYD", "Sydney", "NSW"}),
		table("color", []string{"r", "red", "warm"}, []string{"b", "blue", "cold"}),
		table("unit", []string{"m", "metre", "SI"}, []string{"ft", "foot", "imperial"}),
		table("same", []string{"a", "A", "x"}),
		withSlugNamed("shape", []string{"sq", "square", "flat"}, []string{"cu", "cube", "solid"}),
	)
	desired := dataTestIR(
		// AU and FJ are updated, NZ is deleted, FR is inserted.
		withSlug("slug", []string{"AU", "Commonwealth of Australia", "Oceania"}, []string{"FJ", "Fiji", "Pacific"}, []string{"FR", "France", "Europe"}),
		table("city", []string{"SYD", "Sydney", "NSW"}, []string{"MEL", "Melbourne", "VIC"}),
		// One row is updated, in two columns.
		table("color", []string{"r", "crimson", "hot"}, []string{"b", "blue", "cold"}),
		table("unit", []string{"m", "metre", "SI"}),
		table("same", []string{"a", "A", "x"}),
		withSlugNamed("shape", []string{"sq", "square", "flat"}),
		// A table without rows to manage has no row change.
		func() *ir.Table {
			added := table("added")
			added.DataManaged, added.Rows = false, nil
			return added
		}(),
	)

	diffs, err := GenerateMigrationForTarget(current, desired, "public", 0)
	require.NoError(t, err)
	want := func(name string, deletes bool, updates ...string) DataChange {
		table, _ := current.Schemas["public"].GetTable(name)
		var columns []string
		for _, column := range table.DataColumns() {
			columns = append(columns, column.Name)
		}
		return DataChange{Table: name, KeyCount: 1, Columns: columns, Digest: ir.RowDigest(table.Rows, nil), Deletes: deletes, UpdatedColumns: updates}
	}
	require.Equal(t, []DataChange{
		want("city", false),
		want("color", false, "name", "region"),
		want("country", true, "name", "old_slug", "region", "slug"),
		// A delete is not an update: the generated column stays out.
		want("shape", true),
		want("unit", true),
	}, DataChanges(diffs))

	// Diff JSON keeps the step type, but the plan must save guards separately.
	encoded, err := json.Marshal(diffs)
	require.NoError(t, err)
	require.Contains(t, string(encoded), `"table.data"`)
	var decoded []Diff
	require.NoError(t, json.Unmarshal(encoded, &decoded))
	require.Empty(t, DataChanges(decoded))
	for i := range decoded {
		require.Equal(t, diffs[i].Type, decoded[i].Type)
		require.Nil(t, RowChangeOf(decoded[i]))
	}
}

// A row change says which row of which table it is, and an UPDATE what it does
// to each column it sets: the literal the database has and the one written.
// The old literal is that of the column as the database has it, and there is
// none where no value was read.
func TestRowChangeOf(t *testing.T) {
	currentColumns := textColumns("code", "name", "rank", "slug")
	currentColumns[2].DataType = "integer"
	currentColumns[3].IsGenerated = true
	current := dataTestTable("country", currentColumns, []string{"code"},
		[]string{"FR", "France", "7"},
		[]string{"US", "\x00", "\x00"},
		[]string{"XX", "Nowhere", "0"},
	)
	// rank is retyped, slug is no longer generated, and region is new.
	desired := dataTestTable("country", textColumns("code", "name", "rank", "slug", "region"), []string{"code"},
		[]string{"FR", "France", "7", "fr", "Europe"},
		[]string{"US", "USA", "\x00", "us", "\x00"},
		[]string{"a.b", "Dotted", "1", "ab", "\x00"},
	)

	diffs, err := GenerateMigrationForTarget(dataTestIR(current), dataTestIR(desired), "public", 0)
	require.NoError(t, err)
	literal := func(text string) *string { return &text }
	rows := map[string]*RowChange{}
	for _, d := range diffs {
		row := RowChangeOf(d)
		require.Equal(t, d.Type == DiffTypeTableData, row != nil, d.Path)
		if row != nil {
			rows[d.Statements[0].SQL] = row
		}
	}
	require.Equal(t, map[string]*RowChange{
		"INSERT INTO country (code, name, rank, slug, region) VALUES ('a.b', 'Dotted', '1', 'ab', NULL);": {Schema: "public", Table: "country", Key: "a.b"},
		"UPDATE country SET rank = '7', slug = 'fr', region = 'Europe' WHERE code = 'FR';": {Schema: "public", Table: "country", Key: "FR", Changes: []ColumnChange{
			{Column: "rank", Old: literal("7"), New: "'7'"},
			{Column: "slug", New: "'fr'"},
			{Column: "region", New: "'Europe'"},
		}},
		"UPDATE country SET name = 'USA', rank = NULL, slug = 'us' WHERE code = 'US';": {Schema: "public", Table: "country", Key: "US", Changes: []ColumnChange{
			{Column: "name", Old: literal("NULL"), New: "'USA'"},
			{Column: "rank", Old: literal("NULL"), New: "NULL"},
			{Column: "slug", New: "'us'"},
		}},
		"DELETE FROM country WHERE code = 'XX';": {Schema: "public", Table: "country", Key: "XX"},
	}, rows)

	// A diff read from a plan file has no source to tell from.
	require.Nil(t, RowChangeOf(Diff{Type: DiffTypeTableData, Path: "public.country.FR"}))
}

// The old value of a column is the one the database has under that name,
// wherever the column is in a row of the database: the two states need not
// have their columns in the same order, the database can have a column that
// the schema files dropped, and the key need not come first.
func TestRowChangeOf_ColumnsInAnotherOrder(t *testing.T) {
	current := dataTestTable("country", textColumns("name", "gone", "rank", "code"), []string{"code"},
		[]string{"New Zealand", "GONE", "10", "NZ"},
	)
	desired := dataTestTable("country", textColumns("code", "rank", "name"), []string{"code"},
		[]string{"NZ", "20", "Aotearoa"},
	)

	diffs, err := diffTableData(map[string]*ir.Table{"public.country": current}, map[string]*ir.Table{"public.country": desired}, dataTypes{}, "public")
	require.NoError(t, err)
	steps, err := generateDataSQL(diffs, ir.NewIR(), "public", false)
	require.NoError(t, err)
	require.Len(t, steps, 1)
	require.Equal(t, "UPDATE country SET rank = '20', name = 'Aotearoa' WHERE code = 'NZ';", steps[0].Statements[0].SQL)

	literal := func(text string) *string { return &text }
	require.Equal(t, &RowChange{Schema: "public", Table: "country", Key: "NZ", Changes: []ColumnChange{
		{Column: "rank", Old: literal("'10'"), New: "'20'"},
		{Column: "name", Old: literal("'New Zealand'"), New: "'Aotearoa'"},
	}}, RowChangeOf(steps[0]))
}

// withSlugNamed is a table of the given name with a generated column, slug.
func withSlugNamed(name string, rows ...[]string) *ir.Table {
	expression := "lower(name)"
	columns := append(textColumns("code", "name", "region"), &ir.Column{Name: "slug", DataType: "text", IsNullable: true, IsGenerated: true, GeneratedExpr: &expression})
	return dataTestTable(name, columns, []string{"code"}, rows...)
}

// Plan the full migration, including the ALTERs around a backfill. Reinspect
// after executing the SQL so both the resulting types and values must match.
func TestDataMigrationRoundTrip(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}
	const ddl = `
CREATE DOMAIN amount AS numeric;
CREATE DOMAIN balance AS amount;
CREATE TABLE price (id integer PRIMARY KEY, code balance UNIQUE);
CREATE TABLE item (id integer PRIMARY KEY, raw text, code text GENERATED ALWAYS AS (lower(raw)) STORED UNIQUE);
CREATE TABLE config (id integer PRIMARY KEY, code text, active boolean);
CREATE UNIQUE INDEX only_active ON config(code) WHERE active;`

	db, _, _, _, _, _ := testutil.ConnectToPostgres(t, sharedTestPostgres)
	defer db.Close()
	ctx := t.Context()
	inspect := func() *ir.IR {
		t.Helper()
		inspector := ir.NewInspector(db, nil)
		inspector.DataConfig = &ir.DataConfig{Tables: []string{"price", "item", "config", "rate"}}
		schema, err := inspector.BuildIR(ctx, "public")
		require.NoError(t, err)
		require.NoError(t, ir.ValidateDataTables(schema, "public", inspector.DataConfig))
		return schema
	}
	testutil.ParseSQLToIR(t, sharedTestPostgres, ddl+`
CREATE TABLE rate (id integer PRIMARY KEY, val numeric(6,2) NOT NULL);
INSERT INTO rate VALUES (1,1.25);
INSERT INTO price VALUES (2,2.0);
INSERT INTO item VALUES (2,'abc');
INSERT INTO config VALUES (1,'A',true),(2,'A',false);`, "public")
	desired := inspect()
	testutil.ParseSQLToIR(t, sharedTestPostgres, ddl+`
CREATE TABLE rate (id integer PRIMARY KEY, val numeric(6,1));
INSERT INTO rate VALUES (1,12345.6),(2,NULL);
INSERT INTO price VALUES (1,2.00);
INSERT INTO item VALUES (1,'ABC');
INSERT INTO config VALUES (1,'A',false),(2,'A',true);`, "public")

	steps, err := GenerateMigrationForTarget(inspect(), desired, "public", 0)
	require.NoError(t, err)
	require.Len(t, DataChanges(steps), 4)
	_, err = db.ExecContext(ctx, buildSQLFromSteps(steps))
	require.NoError(t, err, buildSQLFromSteps(steps))
	next, err := GenerateMigrationForTarget(inspect(), desired, "public", 0)
	require.NoError(t, err)
	require.Empty(t, next, buildSQLFromSteps(next))
}
