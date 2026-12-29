package dump

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/pgplex/pgschema/internal/diff"
	"github.com/pgplex/pgschema/ir"
	"github.com/stretchr/testify/require"
)

func dataTable(name string, columns []*ir.Column, key ...string) *ir.Table {
	pk := &ir.Constraint{Type: ir.ConstraintTypePrimaryKey}
	for i, name := range key {
		pk.Columns = append(pk.Columns, &ir.ConstraintColumn{Name: name, Position: i + 1})
	}
	return &ir.Table{Schema: "public", Name: name, DataManaged: true, Columns: columns,
		Constraints: map[string]*ir.Constraint{"pk": pk}}
}

func dataRow(values ...string) *ir.Row {
	row := &ir.Row{}
	for _, v := range values {
		row.Values = append(row.Values, &v)
	}
	return row
}

func dataIR(tables ...*ir.Table) *ir.IR {
	db := ir.NewIR()
	for _, table := range tables {
		db.GetOrCreateSchema(table.Schema).SetTable(table.Name, table)
	}
	return db
}

func TestDumpData(t *testing.T) {
	country := dataTable("country", []*ir.Column{{Name: "code", DataType: "text"}, {Name: "name", DataType: "text"}, {Name: "region", DataType: "text"}}, "code")
	country.Rows = []*ir.Row{dataRow("NZ", "New Zealand", "Oceania"), dataRow("CI", "Côte d'Ivoire", ""), dataRow("AU", "Australia", "Oceania")}
	country.Rows[1].Values[2] = nil
	empty := dataTable("empty", country.Columns, "code")
	f := NewDumpFormatter("19", "public", false, false)
	steps := f.DataSteps(dataIR(country, empty))
	require.Len(t, steps, 1)
	require.Equal(t, f.generateDumpHeader()+`--
-- Name: country; Type: TABLE DATA; Schema: -; Owner: -
--

INSERT INTO country (code, name, region) VALUES
    ('AU', 'Australia', 'Oceania'),
    ('CI', 'Côte d''Ivoire', NULL),
    ('NZ', 'New Zealand', 'Oceania');

`, f.FormatSingleFile(steps))
	require.Equal(t, "NZ", *country.Rows[0].Values[0], "keep the inspected row order for fingerprints")
	require.Empty(t, f.DataSteps(dataIR(empty)))
}

func TestDumpDataCompositeKey(t *testing.T) {
	table := dataTable("Item.Price", []*ir.Column{
		{Name: "select", DataType: "text"}, {Name: "id", DataType: "integer"}, {Name: "code", DataType: "text"},
	}, "code", "id")
	table.Rows = []*ir.Row{dataRow("a", "1", "é"), dataRow("b", "2", "z"), dataRow("c", "10", "z")}
	f := NewDumpFormatter("19", "public", true, true)
	steps := f.DataSteps(dataIR(table))
	require.Equal(t, f.generateDumpHeader()+`INSERT INTO public."Item.Price" ("select", id, code) VALUES
    ('c', 10, 'z'),
    ('b', 2, 'z'),
    ('a', 1, 'é');

`, f.FormatSingleFile(steps))
	dir := t.TempDir()
	require.NoError(t, f.FormatMultiFile(steps, filepath.Join(dir, "schema.sql")))
	data, err := os.ReadFile(filepath.Join(dir, "data", "item_price.sql"))
	require.NoError(t, err)
	require.NotContains(t, string(data), "-- Name:")
	require.Contains(t, string(data), `INSERT INTO public."Item.Price"`)
}

func TestDumpDataIdentity(t *testing.T) {
	table := dataTable("item", []*ir.Column{
		{Name: "id", DataType: "bigint", Identity: &ir.Identity{Generation: "ALWAYS"}},
		{Name: "label", DataType: "text"}, {Name: "derived", IsGenerated: true}, {Name: "ignored"},
	}, "id")
	table.IgnoredDataColumns = []string{"ignored"}
	table.Rows = []*ir.Row{dataRow("2", "a\r\nline"), dataRow("10", "b\\c'd")}
	f := NewDumpFormatter("19", "public", true, false)
	require.Equal(t, f.generateDumpHeader()+`INSERT INTO item (id, label) OVERRIDING SYSTEM VALUE VALUES
    (2, E'a\r\nline'),
    (10, E'b\\c''d');

`, f.FormatSingleFile(f.DataSteps(dataIR(table))))
}

func TestDumpDataFileCollision(t *testing.T) {
	a := dataTable("a b", []*ir.Column{{Name: "id", DataType: "integer"}}, "id")
	b := dataTable("a_b", a.Columns, "id")
	a.Rows, b.Rows = []*ir.Row{dataRow("1")}, []*ir.Row{dataRow("2")}
	f := NewDumpFormatter("19", "public", false, false)
	dir := t.TempDir()
	require.ErrorContains(t, f.FormatMultiFile(f.DataSteps(dataIR(a, b)), filepath.Join(dir, "schema.sql")), "a_b.sql")
	require.NoFileExists(t, filepath.Join(dir, "data", "a_b.sql"))
}

// The empty table has no data file, but its schema file would overwrite
// the table definition needed to load the other table's rows.
func TestDumpDataTableFileCollision(t *testing.T) {
	a := dataTable("a b", []*ir.Column{{Name: "id", DataType: "integer"}}, "id")
	b := dataTable("a_b", a.Columns, "id")
	a.Rows = []*ir.Row{dataRow("1")}
	db := dataIR(a, b)
	steps, err := diff.GenerateDump(db, "public", false)
	require.NoError(t, err)
	f := NewDumpFormatter("19", "public", false, false)
	dir := t.TempDir()
	err = f.FormatMultiFile(append(steps, f.DataSteps(db)...), filepath.Join(dir, "schema.sql"))
	require.ErrorContains(t, err, filepath.Join("tables", "a_b.sql"))
	require.NoFileExists(t, filepath.Join(dir, "tables", "a_b.sql"))
}
