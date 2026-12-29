package diff

import (
	"testing"

	"github.com/pgplex/pgschema/ir"
	"github.com/pgplex/pgschema/testutil"
	"github.com/stretchr/testify/require"
)

func TestFormatDataLiteral(t *testing.T) {
	null := "\x00"
	for _, tc := range []struct {
		dataType string
		value    string
		want     string
	}{
		{"text", null, "NULL"},
		{"text", "", "''"},
		{"text", "France", "'France'"},
		{"text", "it's", "'it''s'"},
		{"text", "Côte d'Ivoire", "'Côte d''Ivoire'"},
		{"text", "日本", "'日本'"},
		{"text", `C:\temp`, `E'C:\\temp'`},
		{"text", `it's a \'`, `E'it''s a \\'''`},
		{"text", "two\nlines", "'two\nlines'"},
		// A number in a text column is text.
		{"text", "42", "'42'"},
		{"varchar(10)", "42", "'42'"},
		{"integer", "42", "42"},
		{"integer", "-42", "-42"},
		{"smallint", "7", "7"},
		{"bigint", "-9223372036854775808", "-9223372036854775808"},
		{"numeric", "2.00", "2.00"},
		{"numeric(10,2)", "-0.50", "-0.50"},
		{"numeric", "NaN", "'NaN'"},
		{"numeric", "Infinity", "'Infinity'"},
		{"double precision", "1.5", "1.5"},
		{"double precision", "1e+15", "1e+15"},
		{"double precision", "NaN", "'NaN'"},
		{"double precision", "-Infinity", "'-Infinity'"},
		// Written bare, -0 is the integer 0 with a minus sign: plain zero.
		{"double precision", "-0", "'-0'"},
		{"real", "-0", "'-0'"},
		{"boolean", "true", "true"},
		{"boolean", "false", "false"},
		{"boolean", "t", "true"},
		{"boolean", "f", "false"},
		// Every other type is a string that PostgreSQL reads as the column type.
		{"integer[]", "{1,2}", "'{1,2}'"},
		{"text[]", `{a,"b c",NULL}`, `'{a,"b c",NULL}'`},
		{"text[]", `{"a\\b"}`, `E'{"a\\\\b"}'`},
		{"jsonb", `{"k": "it's"}`, `'{"k": "it''s"}'`},
		{"jsonb", `{"k": "a\"b"}`, `E'{"k": "a\\"b"}'`},
		{"bytea", `\xdead`, `E'\\xdead'`},
		{"timestamptz", "2024-06-01 10:30:00+00", "'2024-06-01 10:30:00+00'"},
		{"date", "2024-06-01", "'2024-06-01'"},
		{"uuid", "a0eebc99-9c0b-4ef8-bb6d-6bb9bd380a11", "'a0eebc99-9c0b-4ef8-bb6d-6bb9bd380a11'"},
		{"status", "active", "'active'"},
		{"public.status", "active", "'active'"},
		// A domain over integer is not known to be one.
		{"positive_int", "5", "'5'"},
		{"money", "$12.50", "'$12.50'"},
	} {
		column := &ir.Column{Name: "c", DataType: tc.dataType}
		var value *string
		if tc.value != null {
			value = &tc.value
		}
		if got := FormatDataLiteral(column, value); got != tc.want {
			t.Errorf("FormatDataLiteral(%s, %q) = %s, want %s", tc.dataType, tc.value, got, tc.want)
		}
	}
}

// The primary key, current columns and desired columns are in three different
// orders. A numeric-looking text key must stay quoted in the WHERE clause.
func TestRowSQL(t *testing.T) {
	s := rowSQL{
		name: getTableNameWithSchema("My Schema", "Item", "public"),
		columns: []*ir.Column{
			{Name: "Display Name", DataType: "text"},
			{Name: "select", DataType: "integer", Identity: &ir.Identity{Generation: "ALWAYS"}},
			{Name: "code", DataType: "text"},
			{Name: "flag", DataType: "boolean"},
		},
		pkIdx:     []int{2, 1},
		oldColIdx: map[string]int{"select": 0, "code": 1, "flag": 2, "Display Name": 3},
	}
	id, code, flag, label := "42", "007", "true", "Côte d'Ivoire"
	before := &ir.Row{Values: []*string{&id, &code, &flag, nil}}
	after := &ir.Row{Values: []*string{&label, &id, &code, &flag}}
	require.Equal(t, `INSERT INTO "My Schema"."Item" ("Display Name", "select", code, flag) OVERRIDING SYSTEM VALUE VALUES ('Côte d''Ivoire', 42, '007', true);`, s.insert(after))
	s.columns[1].Identity.Generation = "BY DEFAULT"
	require.Equal(t, `INSERT INTO "My Schema"."Item" ("Display Name", "select", code, flag) VALUES ('Côte d''Ivoire', 42, '007', true);`, s.insert(after))
	require.Equal(t, `UPDATE "My Schema"."Item" SET "Display Name" = 'Côte d''Ivoire' WHERE code = '007' AND "select" = 42;`, s.update(before, after, []int{0}))
	require.Equal(t, `DELETE FROM "My Schema"."Item" WHERE code = '007' AND "select" = 42;`, s.delete(before))
}

const literalRoundTripSchema = `
CREATE TYPE mood AS ENUM ('happy', 'it''s complicated', 'back\slash');
CREATE DOMAIN percent AS numeric(5,2) CHECK (VALUE BETWEEN 0 AND 100);
CREATE TYPE pair AS (label text, amount numeric);
CREATE TABLE literal (
    id integer PRIMARY KEY,
    t text,
    vc varchar(20),
    ch char(5),
    si smallint,
    bi bigint,
    num numeric,
    num2 numeric(10,2),
    r real,
    d double precision,
    b boolean,
    dt date,
    ts timestamp,
    tstz timestamptz,
    tm time,
    tmtz timetz,
    iv interval,
    u uuid,
    by bytea,
    j json,
    jb jsonb,
    ia integer[],
    ta text[],
    tsa timestamptz[],
    m mood,
    ma mood[],
    p percent,
    c pair,
    ip inet,
    rng int4range,
    tsr tstzrange,
    bits bit varying(8),
    x xml,
    pt point
);
`

// One INSERT for each row: in a VALUES list of several rows a literal takes its
// type from the other rows first, and '-0' would be read as numeric.
const literalRoundTripRows = `
INSERT INTO literal VALUES
    (1, 'plain', 'vc', 'ch', 1, 1, 1, 1.5, 1.5, 1.5, true,
     '2024-06-01', '2024-06-01 10:30:00', '2024-06-01 12:30:00+02', '10:30:00', '10:30:00+02', '1 year 2 mons 3 days 04:05:06',
     'a0eebc99-9c0b-4ef8-bb6d-6bb9bd380a11', '\x00ff', '{"k": 1}', '{"k": [1, 2]}',
     '{1,2,NULL}', '{a,"b c",NULL,"NULL"}', '{"2024-06-01 12:30:00+02"}',
     'happy', '{happy}', 12.5, '(a,1)', '10.0.0.1/8', '[1,5)', '[2024-01-01 00:00:00+00,2024-02-01 00:00:00+00)', B'101', '<a>1</a>', '(1,2)');
INSERT INTO literal VALUES
    (2, 'it''s', 'Côte d''Ivoire', '日本', -32768, -9223372036854775808, 'NaN', -0.50, '-0', '-0', false,
     '0001-01-01 BC', 'infinity', '-infinity', '23:59:59.999999', '00:00:00-12', '-1 year -2 mons +3 days -04:05:06',
     '00000000-0000-0000-0000-000000000000', '\x', '{"q": "it''s"}', '{"q": "a\"b\\c"}',
     '{}', '{"a\\b","it''s","x,y","{z}",""}', '{}',
     'it''s complicated', '{"it''s complicated","back\\slash"}', 0, '("a,b ""c"" \\d",)', '::1', 'empty', '(,)', B'', 'it''s <b/> text', '(-0,1e+300)');
INSERT INTO literal VALUES
    (3, 'C:\temp\x', E'tab\there', '', 32767, 9223372036854775807, 123456789012345678901234567890.123456789, 0, 'NaN', 'Infinity', NULL,
     '9999-12-31', '2024-02-29 23:59:59.999999', '1970-01-01 00:00:00+00', '00:00:00', '24:00:00+00', '-00:00:00.000001',
     NULL, '\x5c27', 'null', 'null',
     '{{1,2},{3,4}}', '{{a,b},{c,d}}', NULL,
     'back\slash', NULL, 100, '(,)', '192.168.0.1', '(,)', 'empty', B'11111111', '', '(0,0)');
INSERT INTO literal VALUES
    (4, '', NULL, NULL, 0, 0, 0, 0, 1e-45, 5e-324, NULL,
     NULL, NULL, NULL, NULL, NULL, '-1 day +02:03:04',
     NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL);
INSERT INTO literal VALUES
    (5, E'two\nlines; and a semicolon -- and a comment', '$1 $$ $tag$', NULL, NULL, NULL, 'Infinity', NULL, 3.4028235e+38, 1.7976931348623157e+308, NULL,
     NULL, NULL, NULL, NULL, NULL, '1 mon -1 days',
     NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL);
`

// Write inspected values back under different session settings, then compare
// the exact text and NULLs returned by a fresh inspection.
func TestDataLiterals_RoundTrip(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}
	testutil.ParseSQLToIR(t, sharedTestPostgres, literalRoundTripSchema+literalRoundTripRows, "public")
	db, _, _, _, _, _ := testutil.ConnectToPostgres(t, sharedTestPostgres)
	defer db.Close()
	ctx := t.Context()
	inspect := func() *ir.Table {
		t.Helper()
		inspector := ir.NewInspector(db, nil)
		inspector.DataConfig = &ir.DataConfig{Tables: []string{"literal"}}
		schema, err := inspector.BuildIR(ctx, "public")
		require.NoError(t, err)
		return schema.Schemas["public"].Tables["literal"]
	}
	table := inspect()
	require.Len(t, table.Rows, 5)
	s := rowSQL{name: "literal", columns: table.DataColumns(), pkIdx: []int{0}, oldColIdx: map[string]int{"id": 0}}
	var changed []int
	for i := 1; i < len(s.columns); i++ {
		changed = append(changed, i)
	}

	session, err := db.Conn(ctx)
	require.NoError(t, err)
	defer session.Close()
	exec := func(statement string) {
		t.Helper()
		_, err := session.ExecContext(ctx, statement)
		require.NoError(t, err, statement)
	}
	exec(`SET search_path TO public;
SET TimeZone = 'Asia/Kolkata';
SET DateStyle = 'SQL, DMY';
SET IntervalStyle = 'sql_standard';
SET bytea_output = 'escape';
SET extra_float_digits = 0;`)
	// PostgreSQL 19 only accepts on.
	version, err := testutil.GetMajorVersion(db)
	require.NoError(t, err)
	if version < 19 {
		exec("SET standard_conforming_strings = off")
	}

	writeRow := func(statement string) {
		t.Helper()
		result, err := session.ExecContext(ctx, statement)
		require.NoError(t, err, statement)
		count, err := result.RowsAffected()
		require.NoError(t, err)
		require.EqualValues(t, 1, count, statement)
	}

	// Move the values to different keys so that restoring each row exercises UPDATE.
	exec("UPDATE literal SET id = -id; UPDATE literal SET id = 6 + id;")
	shifted := inspect().Rows
	require.NotEqual(t, table.Rows, shifted)
	for i, row := range table.Rows {
		writeRow(s.update(shifted[i], row, changed))
	}
	require.Equal(t, table.Rows, inspect().Rows, "after UPDATE")
	for _, row := range table.Rows {
		writeRow(s.delete(row))
	}
	require.Empty(t, inspect().Rows, "after DELETE")
	for _, row := range table.Rows {
		writeRow(s.insert(row))
	}
	require.Equal(t, table.Rows, inspect().Rows, "after INSERT")
}
