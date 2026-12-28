package ir_test

import (
	"context"
	"database/sql"
	"fmt"
	"testing"

	"github.com/pgplex/pgschema/ir"
	"github.com/pgplex/pgschema/testutil"
	"github.com/stretchr/testify/require"
)

// dataPostgres is the server shared by the row and foreign key tests. It starts on
// first use, so the unit tests of the package do not pay for it.
var dataPostgres testutil.SharedPostgres

func TestMain(m *testing.M) {
	defer dataPostgres.Stop()
	m.Run()
}

// dataDatabase creates an empty database on the shared server.
func dataDatabase(t *testing.T) *sql.DB {
	t.Helper()
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}
	conn, _, _, _, _, _ := dataPostgres.CreateDatabase(t)
	return conn
}

func execSQL(t *testing.T, conn *sql.DB, statement string) {
	t.Helper()
	_, err := conn.Exec(statement)
	require.NoError(t, err)
}

// inspectData inspects a schema with the given [data] config.
func inspectData(conn *sql.DB, schema string, config *ir.DataConfig) (*ir.IR, error) {
	inspector := ir.NewInspector(conn, nil)
	inspector.DataConfig = config
	return inspector.BuildIR(context.Background(), schema)
}

func dataTable(t *testing.T, schemaIR *ir.IR, schema, name string) *ir.Table {
	t.Helper()
	dbSchema, ok := schemaIR.GetSchema(schema)
	require.True(t, ok, "schema %q not in IR", schema)
	table, ok := dbSchema.GetTable(name)
	require.True(t, ok, "table %q not in IR", name)
	return table
}

// rowText renders rows for comparison: SQL NULL as nil, anything else as its
// text, so that NULL and the empty string stay distinguishable.
func rowText(rows []*ir.Row) [][]any {
	result := make([][]any, len(rows))
	for i, row := range rows {
		result[i] = make([]any, len(row.Values))
		for j, value := range row.Values {
			if value != nil {
				result[i][j] = *value
			}
		}
	}
	return result
}

func dataColumnNames(table *ir.Table) []string {
	var names []string
	for _, column := range table.DataColumns() {
		names = append(names, column.Name)
	}
	return names
}

const countrySQL = `
CREATE TABLE country (
    code text PRIMARY KEY,
    name text NOT NULL,
    note text,
    payload jsonb,
    name_upper text GENERATED ALWAYS AS (upper(name)) STORED,
    updated_at timestamptz DEFAULT now()
);
INSERT INTO country (code, name, note, payload) VALUES
    ('US', 'United States', NULL, '{"b":1,   "a":[1,2]}'),
    ('FR', 'France', '', NULL),
    ('DE', 'Germany', 'Schengen', '{"eu":true}');
`

func TestInspectData_Rows(t *testing.T) {
	conn := dataDatabase(t)
	execSQL(t, conn, countrySQL)

	schemaIR, err := inspectData(conn, "public", &ir.DataConfig{
		Tables:        []string{"country"},
		IgnoreColumns: []string{"updated_at"},
	})
	require.NoError(t, err)

	country := dataTable(t, schemaIR, "public", "country")
	require.True(t, country.DataManaged)
	require.Equal(t, []string{"updated_at"}, country.IgnoredDataColumns)
	// No generated column and no ignored column.
	require.Equal(t, []string{"code", "name", "note", "payload"}, dataColumnNames(country))

	// Rows were inserted as US, FR, DE and come back in primary key order.
	// FR has an empty note, US a NULL one; jsonb is in its canonical text.
	require.Equal(t, [][]any{
		{"DE", "Germany", "Schengen", `{"eu": true}`},
		{"FR", "France", "", nil},
		{"US", "United States", nil, `{"a": [1, 2], "b": 1}`},
	}, rowText(country.Rows))

	france := country.Rows[1]
	require.NotNil(t, france.Values[2], "an empty string must not read as NULL")
	require.Nil(t, france.Values[3])
}

func TestInspectData_CompositePrimaryKey(t *testing.T) {
	conn := dataDatabase(t)
	// The key order (b, a) differs from the column order (a, b).
	execSQL(t, conn, `
CREATE TABLE tax_rate (a integer, b integer, label text, PRIMARY KEY (b, a));
INSERT INTO tax_rate (a, b, label) VALUES
    (1, 2, 'a1 b2'),
    (2, 1, 'a2 b1'),
    (1, 1, 'a1 b1'),
    (10, 1, 'a10 b1');
`)

	schemaIR, err := inspectData(conn, "public", &ir.DataConfig{Tables: []string{"tax_rate"}})
	require.NoError(t, err)

	taxRate := dataTable(t, schemaIR, "public", "tax_rate")
	require.Equal(t, []string{"b", "a"}, taxRate.PrimaryKeyColumns())
	require.Equal(t, []string{"a", "b", "label"}, dataColumnNames(taxRate))
	// Ordered by b, then a, as integers: 10 sorts after 2.
	require.Equal(t, [][]any{
		{"1", "1", "a1 b1"},
		{"2", "1", "a2 b1"},
		{"10", "1", "a10 b1"},
		{"1", "2", "a1 b2"},
	}, rowText(taxRate.Rows))
}

func TestInspectData_InheritedRows(t *testing.T) {
	conn := dataDatabase(t)
	execSQL(t, conn, `
CREATE TABLE parent (id integer PRIMARY KEY, label text);
CREATE TABLE child (PRIMARY KEY (id)) INHERITS (parent);
INSERT INTO parent VALUES (1, 'parent');
INSERT INTO child VALUES (1, 'child');
`)

	for _, cfg := range []*ir.DataConfig{listed("parent"), listed("parent", "child")} {
		db, err := inspectData(conn, "public", cfg)
		require.NoError(t, err)
		require.Equal(t, [][]any{{"1", "parent"}}, rowText(dataTable(t, db, "public", "parent").Rows))
		child := dataTable(t, db, "public", "child")
		if cfg.IsDataTable("child") {
			require.Equal(t, [][]any{{"1", "child"}}, rowText(child.Rows))
		} else {
			require.Nil(t, child.Rows)
		}
	}
}

func TestInspectData_UnlistedTable(t *testing.T) {
	conn := dataDatabase(t)
	execSQL(t, conn, countrySQL+`
CREATE TABLE users (id integer PRIMARY KEY, updated_at timestamptz);
INSERT INTO users VALUES (1, now()), (2, now());
`)

	schemaIR, err := inspectData(conn, "public", &ir.DataConfig{
		Tables:        []string{"country"},
		IgnoreColumns: []string{"updated_at"},
	})
	require.NoError(t, err)

	users := dataTable(t, schemaIR, "public", "users")
	require.False(t, users.DataManaged)
	require.Nil(t, users.IgnoredDataColumns)
	require.Nil(t, users.Rows)
	require.Len(t, dataTable(t, schemaIR, "public", "country").Rows, 3)
}

func TestInspectData_NoPrimaryKey(t *testing.T) {
	conn := dataDatabase(t)
	execSQL(t, conn, `
CREATE TABLE feature_flag (name text UNIQUE NOT NULL, enabled boolean, updated_at timestamptz);
INSERT INTO feature_flag VALUES ('beta', true, now());
`)

	schemaIR, err := inspectData(conn, "public", &ir.DataConfig{
		Tables:        []string{"feature_flag"},
		IgnoreColumns: []string{"feature_flag.enabled", "country.updated_at"},
	})
	require.NoError(t, err)

	flag := dataTable(t, schemaIR, "public", "feature_flag")
	require.True(t, flag.DataManaged)
	require.Equal(t, []string{"enabled"}, flag.IgnoredDataColumns)
	require.Nil(t, flag.Rows, "there is no key to order the rows by, so they are not read")
}

func TestInspectData_GlobAndViews(t *testing.T) {
	conn := dataDatabase(t)
	execSQL(t, conn, `
CREATE TABLE ref_color (id integer PRIMARY KEY, name text);
INSERT INTO ref_color VALUES (2, 'green'), (1, 'red');
CREATE TABLE ref_empty (id integer PRIMARY KEY);
CREATE VIEW ref_view AS SELECT id FROM ref_color;
CREATE MATERIALIZED VIEW ref_matview AS SELECT id FROM ref_color;
`)

	schemaIR, err := inspectData(conn, "public", &ir.DataConfig{Tables: []string{"ref_*"}})
	require.NoError(t, err)

	require.Equal(t, [][]any{{"1", "red"}, {"2", "green"}}, rowText(dataTable(t, schemaIR, "public", "ref_color").Rows))

	empty := dataTable(t, schemaIR, "public", "ref_empty")
	require.True(t, empty.DataManaged)
	require.NotNil(t, empty.Rows, "a listed table that was read has rows, even if none")
	require.Empty(t, empty.Rows)

	dbSchema, _ := schemaIR.GetSchema("public")
	require.NotContains(t, dbSchema.Tables, "ref_view")
	require.NotContains(t, dbSchema.Tables, "ref_matview")
}

// Lookup tables often name the key column after the table. The key still
// orders the rows by its own type.
func TestInspectData_KeyColumnNamedAfterTable(t *testing.T) {
	conn := dataDatabase(t)
	execSQL(t, conn, `
CREATE TABLE priority (priority integer PRIMARY KEY, label text);
INSERT INTO priority VALUES (10, 'high'), (2, 'low');
`)

	schemaIR, err := inspectData(conn, "public", &ir.DataConfig{Tables: []string{"priority"}})
	require.NoError(t, err)
	require.Equal(t, [][]any{{"2", "low"}, {"10", "high"}}, rowText(dataTable(t, schemaIR, "public", "priority").Rows))
}

// Rows come from the schema being inspected, whatever the search_path, and
// identifiers that need quoting are quoted.
func TestInspectData_OtherSchema(t *testing.T) {
	conn := dataDatabase(t)
	execSQL(t, conn, `
CREATE TABLE "Order" ("select" integer PRIMARY KEY, "Display Name" text);
INSERT INTO "Order" VALUES (1, 'public row');
CREATE SCHEMA "Tenant-1";
CREATE TABLE "Tenant-1"."Order" ("select" integer PRIMARY KEY, "Display Name" text);
INSERT INTO "Tenant-1"."Order" VALUES (7, 'tenant row');
`)

	schemaIR, err := inspectData(conn, "Tenant-1", &ir.DataConfig{Tables: []string{"Order"}})
	require.NoError(t, err)
	require.Equal(t, [][]any{{"7", "tenant row"}}, rowText(dataTable(t, schemaIR, "Tenant-1", "Order").Rows))
}

// A table whose every column is generated or ignored still has its rows
// counted: each row has no values.
func TestInspectData_NoDataColumns(t *testing.T) {
	conn := dataDatabase(t)
	execSQL(t, conn, `
CREATE TABLE marker (id integer PRIMARY KEY);
INSERT INTO marker VALUES (1), (2);
`)

	schemaIR, err := inspectData(conn, "public", &ir.DataConfig{
		Tables:        []string{"marker"},
		IgnoreColumns: []string{"id"},
	})
	require.NoError(t, err)

	marker := dataTable(t, schemaIR, "public", "marker")
	require.Empty(t, marker.DataColumns())
	require.Equal(t, [][]any{{}, {}}, rowText(marker.Rows))
}

func TestInspectData_RowLimit(t *testing.T) {
	conn := dataDatabase(t)
	require.Equal(t, 10000, ir.MaxDataRows)
	execSQL(t, conn, `
CREATE TABLE country (id integer PRIMARY KEY, name text);
INSERT INTO country SELECT n, 'row ' || n FROM generate_series(1, 10001) AS n;
CREATE TABLE users (id integer PRIMARY KEY);
INSERT INTO users SELECT generate_series(1, 10001);
`)
	config := &ir.DataConfig{Tables: []string{"country"}}

	// One row over the limit. The unlisted table of the same size is no problem.
	_, err := inspectData(conn, "public", config)
	require.ErrorContains(t, err, `table "country" has more than 10000 rows`)
	require.ErrorContains(t, err, "[data]")

	// Exactly at the limit.
	execSQL(t, conn, `DELETE FROM country WHERE id = 5000`)
	schemaIR, err := inspectData(conn, "public", config)
	require.NoError(t, err)
	rows := dataTable(t, schemaIR, "public", "country").Rows
	require.Len(t, rows, 10000)
	require.Equal(t, []any{"1", "row 1"}, rowText(rows[:1])[0])
	require.Equal(t, []any{"10001", "row 10001"}, rowText(rows[9999:])[0])
}

// Values are text in one pinned format, whatever the database or the session
// is set to, and reading them leaves the session as it was.
func TestInspectData_TextIsIndependentOfSession(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}
	admin, host, port, dbname, user, password := dataPostgres.CreateDatabase(t)
	execSQL(t, admin, `
CREATE TABLE sample (
    id integer PRIMARY KEY,
    at timestamptz,
    day date,
    span interval,
    raw bytea,
    ratio float8
);
INSERT INTO sample VALUES (
    1,
    '2024-03-10 12:00:00+09',
    '2024-03-10',
    '1 year 2 months 3 days 04:05:06',
    '\xdeadbeef',
    0.1::float8 + 0.2::float8
);
-- Through numeric: reading a money literal depends on lc_monetary as well.
CREATE TABLE price (id integer PRIMARY KEY, amount money);
INSERT INTO price VALUES (1, 1234.56::numeric::money);
`)
	settings := []string{
		"DateStyle = 'German, DMY'",
		"IntervalStyle = 'iso_8601'",
		"bytea_output = 'escape'",
		"TimeZone = 'Asia/Tokyo'",
		"extra_float_digits = 0",
	}
	// Which locales exist depends on the machine.
	monetaryLocale := nonCMonetaryLocale(t, admin)
	if monetaryLocale == "" {
		t.Log("Skipping the lc_monetary part: no locale on this machine prints money differently from C")
	} else {
		t.Logf("lc_monetary = %s", monetaryLocale)
		settings = append(settings, "lc_monetary = '"+monetaryLocale+"'")
	}
	for _, setting := range settings {
		execSQL(t, admin, "ALTER DATABASE "+dbname+" SET "+setting)
	}

	// A new connection picks up the database defaults. One connection only, so
	// that the checks below see the session the rows were read on.
	reconnected, err := sql.Open("pgx", fmt.Sprintf("postgres://%s:%s@%s:%d/%s?sslmode=disable", user, password, host, port, dbname))
	require.NoError(t, err)
	defer reconnected.Close()
	reconnected.SetMaxOpenConns(1)

	sessionText := func() []any {
		t.Helper()
		var at, day, span, raw, ratio string
		require.NoError(t, reconnected.QueryRow(
			"SELECT at::text, day::text, span::text, raw::text, ratio::text FROM sample").Scan(&at, &day, &span, &raw, &ratio))
		return []any{at, day, span, raw, ratio}
	}
	sessionMoney := func() string {
		t.Helper()
		var amount string
		require.NoError(t, reconnected.QueryRow("SELECT amount::text FROM price").Scan(&amount))
		return amount
	}
	// The database defaults really are in effect for this session.
	moneyBefore := sessionMoney()
	if monetaryLocale != "" {
		require.NotEqual(t, moneyInC, moneyBefore)
	}
	before := sessionText()
	require.Equal(t, []any{
		"10.03.2024 12:00:00 JST",
		"10.03.2024",
		"P1Y2M3DT4H5M6S",
		`\336\255\276\357`,
		"0.3",
	}, before)

	schemaIR, err := inspectData(reconnected, "public", &ir.DataConfig{Tables: []string{"sample", "price"}})
	require.NoError(t, err)
	require.Equal(t, [][]any{{"1", moneyInC}}, rowText(dataTable(t, schemaIR, "public", "price").Rows))
	require.Equal(t, [][]any{{
		"1",
		"2024-03-10 03:00:00+00",
		"2024-03-10",
		"1 year 2 mons 3 days 04:05:06",
		`\xdeadbeef`,
		"0.30000000000000004",
	}}, rowText(dataTable(t, schemaIR, "public", "sample").Rows))

	// The pinned settings did not leak into the pooled connection.
	require.Equal(t, before, sessionText())
	require.Equal(t, moneyBefore, sessionMoney())
}

// moneyInC is 1234.56 as money under lc_monetary = 'C'.
const moneyInC = "$1,234.56"

// nonCMonetaryLocale returns a locale of the server's machine under which
// money is not printed as it is under C, or "" when there is none.
func nonCMonetaryLocale(t *testing.T, conn *sql.DB) string {
	t.Helper()
	for _, locale := range []string{"de_DE.UTF-8", "fr_FR.UTF-8", "de_DE.utf8", "fr_FR.utf8", "de_DE", "fr_FR", "ja_JP.UTF-8", "en_GB.UTF-8"} {
		tx, err := conn.Begin()
		require.NoError(t, err)
		var amount string
		_, err = tx.Exec("SET LOCAL lc_monetary = '" + locale + "'")
		if err == nil {
			err = tx.QueryRow("SELECT 1234.56::numeric::money::text").Scan(&amount)
		}
		require.NoError(t, tx.Rollback())
		if err == nil && amount != moneyInC {
			return locale
		}
	}
	return ""
}

// A session can inherit a non-UTF-8 client encoding from the database.
// Table selection, query construction and row values all need UTF-8.
func TestInspectData_ClientEncoding(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}
	admin, host, port, _, user, password := dataPostgres.CreateDatabase(t)
	// Use a UTF-8 database so PostgreSQL converts text for a LATIN1 client.
	const dbname = "data_utf8"
	execSQL(t, admin, "CREATE DATABASE "+dbname+" ENCODING 'UTF8' TEMPLATE template0")
	dsn := fmt.Sprintf("postgres://%s:%s@%s:%d/%s?sslmode=disable", user, password, host, port, dbname)

	// The second value has no equivalent in LATIN1 at all.
	setup, err := sql.Open("pgx", dsn)
	require.NoError(t, err)
	execSQL(t, setup, `
CREATE TABLE label (id integer PRIMARY KEY, "café" text);
INSERT INTO label VALUES (1, 'café'), (2, '日本');
CREATE TABLE "région" (id integer PRIMARY KEY);
INSERT INTO "région" VALUES (3);
`)
	execSQL(t, setup, "ALTER DATABASE "+dbname+" SET client_encoding = 'LATIN1'")
	require.NoError(t, setup.Close())

	reconnected, err := sql.Open("pgx", dsn)
	require.NoError(t, err)
	defer reconnected.Close()
	reconnected.SetMaxOpenConns(1)

	clientEncoding := func() string {
		t.Helper()
		var encoding string
		require.NoError(t, reconnected.QueryRow("SHOW client_encoding").Scan(&encoding))
		return encoding
	}
	require.Equal(t, "LATIN1", clientEncoding())

	schemaIR, err := inspectData(reconnected, "public", listed("label", "région"))
	require.NoError(t, err)
	label := dataTable(t, schemaIR, "public", "label")
	require.Equal(t, []string{"id", "café"}, dataColumnNames(label))
	require.Equal(t, [][]any{{"1", "café"}, {"2", "日本"}}, rowText(label.Rows))
	require.Equal(t, [][]any{{"3"}}, rowText(dataTable(t, schemaIR, "public", "région").Rows))
	require.Equal(t, "LATIN1", clientEncoding())

	_, err = inspectData(reconnected, "missing", listed("label"))
	require.Error(t, err)
	require.Equal(t, "LATIN1", clientEncoding())

	// A larger pool must not let a catalog query escape to a LATIN1 session.
	reconnected.SetMaxOpenConns(4)
	schemaIR, err = inspectData(reconnected, "public", listed("région"))
	require.NoError(t, err)
	require.Equal(t, [][]any{{"3"}}, rowText(dataTable(t, schemaIR, "public", "région").Rows))
}

// Values are cast to pg_catalog.text by name. A type called text that comes
// first on the search_path must not change what is read.
func TestInspectData_TextTypeShadowed(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}
	admin, host, port, dbname, user, password := dataPostgres.CreateDatabase(t)
	execSQL(t, admin, `
CREATE DOMAIN public.text AS varchar(3);
CREATE TABLE country (code integer PRIMARY KEY, name pg_catalog.text);
INSERT INTO country VALUES (1, 'Germany');
`)
	execSQL(t, admin, "ALTER DATABASE "+dbname+" SET search_path = public, pg_catalog")

	reconnected, err := sql.Open("pgx", fmt.Sprintf("postgres://%s:%s@%s:%d/%s?sslmode=disable", user, password, host, port, dbname))
	require.NoError(t, err)
	defer reconnected.Close()

	// On this session a plain cast to text goes through the domain.
	var shadowed string
	require.NoError(t, reconnected.QueryRow("SELECT name::text FROM country").Scan(&shadowed))
	require.Equal(t, "Ger", shadowed)

	schemaIR, err := inspectData(reconnected, "public", &ir.DataConfig{Tables: []string{"country"}})
	require.NoError(t, err)
	require.Equal(t, [][]any{{"1", "Germany"}}, rowText(dataTable(t, schemaIR, "public", "country").Rows))
}

// Row-level security is off while rows are read, as in pg_dump: a role that
// the policies of a table apply to gets an error, not the rows it may see.
func TestInspectData_RowLevelSecurity(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}
	admin, host, port, dbname, _, _ := dataPostgres.CreateDatabase(t)
	execSQL(t, admin, `
CREATE TABLE secret (id integer PRIMARY KEY, visible boolean NOT NULL);
INSERT INTO secret VALUES (1, true), (2, false), (3, true);
ALTER TABLE secret ENABLE ROW LEVEL SECURITY;
CREATE POLICY only_visible ON secret FOR SELECT USING (visible);
CREATE ROLE data_reader LOGIN PASSWORD 'data_reader_password';
GRANT USAGE ON SCHEMA public TO data_reader;
GRANT SELECT ON secret TO data_reader;
`)

	reader, err := sql.Open("pgx", fmt.Sprintf("postgres://data_reader:data_reader_password@%s:%d/%s?sslmode=disable", host, port, dbname))
	require.NoError(t, err)
	defer reader.Close()

	// The policy applies to this role: it sees two of the three rows.
	var visible int
	require.NoError(t, reader.QueryRow("SELECT count(*) FROM secret").Scan(&visible))
	require.Equal(t, 2, visible)

	schemaIR, err := inspectData(reader, "public", &ir.DataConfig{Tables: []string{"secret"}})
	require.ErrorContains(t, err, `query would be affected by row-level security policy for table "secret"`)
	require.Nil(t, schemaIR, "a partial set of rows must not be returned")
}

// Without a [data] config, inspection returns tables as it always did.
func TestInspectData_NoConfig(t *testing.T) {
	conn := dataDatabase(t)
	execSQL(t, conn, countrySQL)

	for name, config := range map[string]*ir.DataConfig{
		"nil config":       nil,
		"empty config":     {},
		"matches no table": {Tables: []string{"ref_*"}, IgnoreColumns: []string{"updated_at"}},
	} {
		t.Run(name, func(t *testing.T) {
			schemaIR, err := inspectData(conn, "public", config)
			require.NoError(t, err)
			country := dataTable(t, schemaIR, "public", "country")
			require.False(t, country.DataManaged)
			require.Nil(t, country.IgnoredDataColumns)
			require.Nil(t, country.Rows)
		})
	}
}

// keySequenceSQL creates tables whose key can come from a sequence. It runs
// with the schema it is loaded into as search_path.
const keySequenceSQL = `
CREATE TABLE drawn_serial (id serial PRIMARY KEY, name text);
INSERT INTO drawn_serial (name) VALUES ('a');
CREATE TABLE drawn_identity (id integer GENERATED BY DEFAULT AS IDENTITY PRIMARY KEY, name text);
INSERT INTO drawn_identity (name) VALUES ('a');
CREATE TABLE "Drawn Always" ("Id" integer GENERATED ALWAYS AS IDENTITY PRIMARY KEY, name text);
INSERT INTO "Drawn Always" (name) VALUES ('a');
CREATE TABLE drawn_composite (kind text, id serial, PRIMARY KEY (kind, id));
INSERT INTO drawn_composite (kind) VALUES ('a');
CREATE TABLE given_serial (id serial PRIMARY KEY, name text);
INSERT INTO given_serial VALUES (1, 'a');
CREATE TABLE given_always (id integer GENERATED ALWAYS AS IDENTITY PRIMARY KEY, name text);
INSERT INTO given_always OVERRIDING SYSTEM VALUE VALUES (1, 'a');
CREATE TABLE empty_serial (id serial PRIMARY KEY, name text);
CREATE TABLE no_sequence (code text PRIMARY KEY, sort_order serial);
INSERT INTO no_sequence (code) VALUES ('a');
`

// In a plan database every sequence is new, so one that has handed out a
// value shows that an INSERT of the schema files left the key to it. The plan
// database is the one inspected in a schema that stands in for another.
func TestInspectData_KeyFromSequence(t *testing.T) {
	conn := dataDatabase(t)
	execSQL(t, conn, `CREATE SCHEMA "plan tmp"; SET search_path = "plan tmp"; `+keySequenceSQL)
	config := &ir.DataConfig{Tables: []string{"*"}}

	inspector := ir.NewInspector(conn, nil)
	inspector.DataConfig = config
	inspector.SetManagedSchema("public")
	schemaIR, err := inspector.BuildIR(t.Context(), "plan tmp")
	require.NoError(t, err)

	for table, want := range map[string]bool{
		"drawn_serial":    true,
		"drawn_identity":  true,
		"Drawn Always":    true,
		"drawn_composite": true,
		"given_serial":    false,
		"given_always":    false,
		"empty_serial":    false,
		"no_sequence":     false,
	} {
		require.Equal(t, want, dataTable(t, schemaIR, "plan tmp", table).KeyFromSequence, "table %q", table)
	}

	// Inspected as itself, as a target database is, the schema tells nothing:
	// there the sequences have been in use for as long as the application has.
	schemaIR, err = inspectData(conn, "plan tmp", config)
	require.NoError(t, err)
	for name, table := range schemaIR.Schemas["plan tmp"].Tables {
		require.False(t, table.KeyFromSequence, "table %q", name)
		require.NotNil(t, table.Rows, "table %q", name)
	}
}

// Reading the rows of a target database needs SELECT on the tables and
// nothing on their sequences: before PostgreSQL 17, asking a sequence for its
// last value without a privilege on it is an error.
func TestInspectData_ColumnAndSequencePrivileges(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}
	admin, host, port, dbname, _, _ := dataPostgres.CreateDatabase(t)
	execSQL(t, admin, `
CREATE TABLE color (id serial PRIMARY KEY, name text);
INSERT INTO color (name) VALUES ('red');
CREATE ROLE row_reader LOGIN PASSWORD 'row_reader_password';
GRANT USAGE ON SCHEMA public TO row_reader;
GRANT SELECT ON color TO row_reader;
CREATE TABLE partial (id integer PRIMARY KEY, note text);
GRANT SELECT (id) ON partial TO row_reader;
`)
	reader, err := sql.Open("pgx", fmt.Sprintf("postgres://row_reader:row_reader_password@%s:%d/%s?sslmode=disable", host, port, dbname))
	require.NoError(t, err)
	defer reader.Close()

	schemaIR, err := inspectData(reader, "public", &ir.DataConfig{Tables: []string{"color"}})
	require.NoError(t, err)
	color := dataTable(t, schemaIR, "public", "color")
	require.Equal(t, [][]any{{"1", "red"}}, rowText(color.Rows))
	require.False(t, color.KeyFromSequence)

	// information_schema.columns hides the non-key column from this reader.
	// A partial projection must fail before the caller can use it as a full row.
	schemaIR, err = inspectData(reader, "public", listed("partial"))
	require.ErrorContains(t, err, "1 of its 2 columns")
	require.Nil(t, schemaIR)
}

func TestInspectData_CustomKeyCast(t *testing.T) {
	conn := dataDatabase(t)
	execSQL(t, conn, `
CREATE TYPE mood AS ENUM ('red', 'blue');
CREATE FUNCTION mood_label(mood) RETURNS text LANGUAGE sql IMMUTABLE AS $$ SELECT 'label' $$;
CREATE TABLE color (id mood PRIMARY KEY);
INSERT INTO color VALUES ('red'), ('blue');
CREATE CAST (mood AS text) WITH FUNCTION mood_label(mood);
`)
	// The function maps both keys to the same text.
	_, err := inspectData(conn, "public", listed("color"))
	require.ErrorContains(t, err, "user-defined cast")

	execSQL(t, conn, `DROP CAST (mood AS text); CREATE CAST (mood AS text) WITH INOUT;`)
	schemaIR, err := inspectData(conn, "public", listed("color"))
	require.NoError(t, err)
	require.Equal(t, [][]any{{"red"}, {"blue"}}, rowText(dataTable(t, schemaIR, "public", "color").Rows))
}

// The foreign keys that reference a listed table with an action that changes
// rows are read from the catalog of a target database, so they are found
// wherever the referencing table is: in another schema, or left out of the IR
// by [ignore]. A foreign key of a partitioned table is one key, though the
// catalog has a row for each partition too.
func TestInspectData_IncomingForeignKeys(t *testing.T) {
	conn := dataDatabase(t)
	execSQL(t, conn, incomingForeignKeysSQL)
	inspect := func(managed string) *ir.IR {
		inspector := ir.NewInspector(conn, &ir.IgnoreConfig{Tables: []string{"ignored"}})
		inspector.DataConfig = listed("country", "color")
		if managed != "" {
			inspector.SetManagedSchema(managed)
		}
		schemaIR, err := inspector.BuildIR(context.Background(), "My Schema")
		require.NoError(t, err)
		return schemaIR
	}

	schemaIR := inspect("")
	require.NotContains(t, schemaIR.Schemas["My Schema"].Tables, "ignored")
	require.Equal(t, []*ir.IncomingForeignKey{
		{Name: "city_country", Schema: "My Schema", Table: "city", ReferencedTable: "country", ReferencedColumns: []string{"code", "id"}, DeleteRule: "RESTRICT", UpdateRule: "SET DEFAULT"},
		{Name: "ignored_country", Schema: "My Schema", Table: "ignored", ReferencedTable: "country", ReferencedColumns: []string{"code"}, DeleteRule: "SET NULL", UpdateRule: "CASCADE"},
		{Name: "visit_country", Schema: "My Schema", Table: "visit", ReferencedTable: "country", ReferencedColumns: []string{"id"}, DeleteRule: "CASCADE", UpdateRule: "NO ACTION"},
	}, dataTable(t, schemaIR, "My Schema", "country").IncomingForeignKeys)
	require.Equal(t, []*ir.IncomingForeignKey{
		{Name: "users_color", Schema: "other", Table: "users", ReferencedTable: "color", ReferencedColumns: []string{"id"}, DeleteRule: "SET DEFAULT", UpdateRule: "NO ACTION"},
	}, dataTable(t, schemaIR, "My Schema", "color").IncomingForeignKeys)
	require.Empty(t, dataTable(t, schemaIR, "My Schema", "unlisted").IncomingForeignKeys)

	// A plan database holds the schema files, and their foreign keys are in
	// the IR: the catalog is not asked.
	schemaIR = inspect("public")
	for name, table := range schemaIR.Schemas["My Schema"].Tables {
		require.Empty(t, table.IncomingForeignKeys, "table %q", name)
	}
}

// An action that this code does not know stops the inspection: read as one
// that leaves rows alone, it would let a row change through that sets it off.
// No PostgreSQL has such an action today, so the catalog row is written here.
func TestInspectData_UnknownForeignKeyAction(t *testing.T) {
	conn := dataDatabase(t)
	execSQL(t, conn, `
CREATE TABLE country (id integer PRIMARY KEY);
CREATE TABLE visit (country_id integer CONSTRAINT visit_country REFERENCES country ON DELETE CASCADE);
UPDATE pg_catalog.pg_constraint SET confupdtype = 'x' WHERE conname = 'visit_country';
`)
	_, err := inspectData(conn, "public", listed("country"))
	require.ErrorContains(t, err, `foreign key "visit_country" of table "public"."visit", which references table "country": unknown foreign key action "x"`)
}

// listed is the [data] config that lists the tables and ignores no column.
func listed(tables ...string) *ir.DataConfig {
	return &ir.DataConfig{Tables: tables}
}

// inspectIgnoring inspects the public schema with [ignore] and [data] configs.
func inspectIgnoring(conn *sql.DB, ignore *ir.IgnoreConfig, config *ir.DataConfig) (*ir.IR, error) {
	inspector := ir.NewInspector(conn, ignore)
	inspector.DataConfig = config
	return inspector.BuildIR(context.Background(), "public")
}

// A pattern under [data] lists whatever [ignore] leaves. That a table listed
// by name is not ignored as well is checked when pgschema.toml is loaded.
func TestInspectData_IgnoredTableIsNotListed(t *testing.T) {
	conn := dataDatabase(t)
	execSQL(t, conn, countrySQL+`CREATE TABLE ref_color (id integer PRIMARY KEY);`)

	config := listed("ref_*", "count*")
	schemaIR, err := inspectIgnoring(conn, &ir.IgnoreConfig{Tables: []string{"country"}}, config)
	require.NoError(t, err)

	dbSchema, _ := schemaIR.GetSchema("public")
	require.NotContains(t, dbSchema.Tables, "country")
	require.True(t, dataTable(t, schemaIR, "public", "ref_color").DataManaged)
}

// [ignore] constraints must not hide a foreign key of or to a table listed
// under [data]: the checks for self-references and cycles would not see it,
// and neither would the ordering of row changes.
func TestInspectData_IgnoredForeignKey(t *testing.T) {
	conn := dataDatabase(t)
	execSQL(t, conn, `
CREATE TABLE category (id integer PRIMARY KEY, parent_id integer REFERENCES category (id));
CREATE TABLE country (
    code text PRIMARY KEY,
    name text UNIQUE,
    CONSTRAINT country_code_check CHECK (code <> ''),
    CONSTRAINT country_code_name_key UNIQUE (code, name)
);
CREATE TABLE city (
    id integer PRIMARY KEY,
    country_code text,
    country_name text,
    CONSTRAINT city_country_fkey FOREIGN KEY (country_code, country_name) REFERENCES country (code, name)
);
CREATE TABLE users (id integer PRIMARY KEY);
CREATE TABLE session (id integer PRIMARY KEY, user_id integer REFERENCES users (id));
CREATE SCHEMA tenant;
CREATE TABLE tenant.country (code text PRIMARY KEY);
CREATE TABLE visit (id integer PRIMARY KEY, country_code text REFERENCES tenant.country (code));
CREATE TABLE tmp_country (code text PRIMARY KEY, parent text REFERENCES tmp_country (code));
CREATE TABLE event (id integer, country_code text REFERENCES country (code)) PARTITION BY RANGE (id);
CREATE TABLE event_low PARTITION OF event FOR VALUES FROM (0) TO (100);
`)

	rejected := []struct {
		name    string
		ignore  *ir.IgnoreConfig
		config  *ir.DataConfig
		message string
	}{
		{
			name:    "foreign key of a listed table to itself",
			ignore:  &ir.IgnoreConfig{Constraints: []string{"category_parent_id_fkey"}},
			config:  listed("category"),
			message: `foreign key "category_parent_id_fkey" on table "category" cannot be ignored: table "category" is listed under [data] tables`,
		},
		{
			name:    "both matched by patterns",
			ignore:  &ir.IgnoreConfig{Constraints: []string{"*_fkey"}},
			config:  listed("cat*"),
			message: `foreign key "category_parent_id_fkey" on table "category" cannot be ignored: table "category" is listed under [data] tables`,
		},
		{
			name:    "foreign key of a listed table to another table",
			ignore:  &ir.IgnoreConfig{Constraints: []string{"city_country_fkey"}},
			config:  listed("city"),
			message: `foreign key "city_country_fkey" on table "city" cannot be ignored: table "city" is listed under [data] tables`,
		},
		{
			name:    "foreign key of another table to a listed table",
			ignore:  &ir.IgnoreConfig{Constraints: []string{"city_country_fkey"}},
			config:  listed("country"),
			message: `foreign key "city_country_fkey" on table "city" cannot be ignored: table "country" is listed under [data] tables`,
		},
		{
			// The partitions hold copies of the foreign key under its name.
			name:    "foreign key of a partitioned table to a listed table",
			ignore:  &ir.IgnoreConfig{Constraints: []string{"event_country_code_fkey"}},
			config:  listed("country"),
			message: `foreign key "event_country_code_fkey" on table "event" cannot be ignored: table "country" is listed under [data] tables`,
		},
	}
	for _, tc := range rejected {
		t.Run(tc.name, func(t *testing.T) {
			schemaIR, err := inspectIgnoring(conn, tc.ignore, tc.config)
			require.ErrorContains(t, err, tc.message)
			require.ErrorContains(t, err, "[ignore] constraints")
			require.Nil(t, schemaIR)
		})
	}

	accepted := []struct {
		name   string
		ignore *ir.IgnoreConfig
		config *ir.DataConfig
	}{
		{
			name:   "foreign key between tables that are not listed",
			ignore: &ir.IgnoreConfig{Constraints: []string{"session_user_id_fkey"}},
			config: listed("country", "city"),
		},
		{
			name:   "other constraints of a listed table",
			ignore: &ir.IgnoreConfig{Constraints: []string{"country_code_check", "country_name_key"}},
			config: listed("country", "city"),
		},
		{
			// visit references tenant.country, not the listed country.
			name:   "foreign key to a table of the same name in another schema",
			ignore: &ir.IgnoreConfig{Constraints: []string{"visit_country_code_fkey"}},
			config: listed("country"),
		},
		{
			// The pattern does not list tmp_country: [ignore] takes it out.
			name:   "foreign key of an ignored table that a pattern would list",
			ignore: &ir.IgnoreConfig{Tables: []string{"tmp_*"}, Constraints: []string{"tmp_*"}},
			config: listed("*", "!category", "!event*"),
		},
		{
			name:   "no [data] config",
			ignore: &ir.IgnoreConfig{Constraints: []string{"*_fkey"}},
			config: nil,
		},
	}
	for _, tc := range accepted {
		t.Run(tc.name, func(t *testing.T) {
			schemaIR, err := inspectIgnoring(conn, tc.ignore, tc.config)
			require.NoError(t, err)
			require.NotNil(t, schemaIR)
		})
	}
}
