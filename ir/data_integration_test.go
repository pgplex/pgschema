package ir_test

import (
	"context"
	"testing"

	"github.com/pgplex/pgschema/ir"
	"github.com/stretchr/testify/require"
)

// validateData creates the objects in an empty database, inspects it with the
// [data] config and checks the listed tables.
func validateData(t *testing.T, statements string, config *ir.DataConfig) error {
	t.Helper()
	conn := dataDatabase(t)
	execSQL(t, conn, statements)
	schemaIR, err := inspectData(conn, "public", config)
	require.NoError(t, err)
	return ir.ValidateDataTables(schemaIR, "public", config)
}

// listed is the [data] config that lists the tables and ignores no column.
func listed(tables ...string) *ir.DataConfig {
	return &ir.DataConfig{Tables: tables}
}

const (
	partitionedSQL = `
CREATE TABLE event (id integer, region text, PRIMARY KEY (id, region)) PARTITION BY LIST (region);
CREATE TABLE event_eu PARTITION OF event FOR VALUES IN ('eu');
`
	inheritanceSQL = `
CREATE TABLE base (id integer PRIMARY KEY, name text);
CREATE TABLE child (extra text, PRIMARY KEY (id)) INHERITS (base);
`
	// account and team reference each other; member references team only.
	foreignKeyCycleSQL = `
CREATE TABLE account (id integer PRIMARY KEY, team_id integer);
CREATE TABLE team (id integer PRIMARY KEY, account_id integer REFERENCES account (id));
ALTER TABLE account ADD FOREIGN KEY (team_id) REFERENCES team (id);
CREATE TABLE member (id integer PRIMARY KEY, team_id integer REFERENCES team (id));
`
	// users has an updated_at column too, but is not listed.
	ignoreColumnsSQL = `
CREATE TABLE country (code text PRIMARY KEY, name text, updated_at timestamptz);
CREATE TABLE users (id integer PRIMARY KEY, updated_at timestamptz);
`
)

// supportedKeyTypes is how every primary key type error names what is allowed.
const supportedKeyTypes = "smallint, integer, bigint, text, varchar, char, uuid, boolean, date or an enum"

func TestValidateDataTables_Rejects(t *testing.T) {
	cases := []struct {
		name       string
		statements string
		config     *ir.DataConfig
		// want lists the texts the error must contain.
		want []string
		// notWant lists the texts of the errors that would mislead here.
		notWant []string
	}{
		{
			name:       "no primary key",
			statements: `CREATE TABLE feature_flag (name text UNIQUE NOT NULL, enabled boolean);`,
			config:     listed("feature_flag"),
			want:       []string{`table "feature_flag" has no primary key`},
		},
		{
			name:       "primary key column is generated",
			statements: `CREATE TABLE doubled (n integer NOT NULL, id integer GENERATED ALWAYS AS (n * 2) STORED PRIMARY KEY);`,
			config:     listed("doubled"),
			want:       []string{`table "doubled"`, `primary key column "id" is generated`},
		},
		{
			name:       "partitioned table",
			statements: partitionedSQL,
			config:     listed("event"),
			want:       []string{`table "event" is partitioned`},
		},
		{
			// The partition has no primary key of its own in the IR.
			name:       "partition",
			statements: partitionedSQL,
			config:     listed("event_eu"),
			want:       []string{`table "event_eu" is a partition`},
			notWant:    []string{"has no primary key"},
		},
		{
			name:       "partitioned table without a primary key",
			statements: `CREATE TABLE event (id integer, region text) PARTITION BY LIST (region);`,
			config:     listed("event"),
			want:       []string{`table "event" is partitioned`},
			notWant:    []string{"has no primary key"},
		},
		{
			name:       "INHERITS children",
			statements: inheritanceSQL,
			config:     listed("base"),
			want:       []string{`table "base" has INHERITS children`, `"child"`},
		},
		{
			name: "INHERITS children in another schema",
			statements: `
CREATE TABLE base (id integer PRIMARY KEY, name text);
CREATE SCHEMA tenant;
CREATE TABLE tenant.base () INHERITS (base);
`,
			config: listed("base"),
			want:   []string{`table "base" has INHERITS children`, `"tenant"."base"`},
		},
		{
			name:       "foreign key to itself",
			statements: `CREATE TABLE category (id integer PRIMARY KEY, parent_id integer REFERENCES category (id));`,
			config:     listed("category"),
			want:       []string{`table "category" has a foreign key to itself`},
		},
		{
			name:       "foreign key cycle between two tables",
			statements: foreignKeyCycleSQL,
			config:     listed("account", "team", "member"),
			want:       []string{"foreign key cycle", `"account" -> "team" -> "account"`},
		},
		{
			name: "foreign key cycle between three tables",
			statements: `
CREATE TABLE a (id integer PRIMARY KEY, c_id integer);
CREATE TABLE b (id integer PRIMARY KEY, a_id integer REFERENCES a (id));
CREATE TABLE c (id integer PRIMARY KEY, b_id integer REFERENCES b (id));
ALTER TABLE a ADD FOREIGN KEY (c_id) REFERENCES c (id);
`,
			config: listed("a", "b", "c"),
			want:   []string{"foreign key cycle", `"a" -> "c" -> "b" -> "a"`},
		},
		{
			name:       "ignore_columns names a primary key column",
			statements: ignoreColumnsSQL,
			config:     &ir.DataConfig{Tables: []string{"country"}, IgnoreColumns: []string{"code"}},
			want:       []string{`column "code" of table "country" is part of the primary key`},
		},
		{
			name:       "ignore_columns names a primary key column of one table",
			statements: ignoreColumnsSQL,
			config:     &ir.DataConfig{Tables: []string{"country"}, IgnoreColumns: []string{"country.code"}},
			want:       []string{`column "code" of table "country" is part of the primary key`},
		},
		{
			name:       "ignore_columns names a column that is in no listed table",
			statements: ignoreColumnsSQL,
			config:     &ir.DataConfig{Tables: []string{"country"}, IgnoreColumns: []string{"updated_at", "updated_att"}},
			want:       []string{`entry "updated_att" matches no column`},
		},
		{
			// users has the column, but users is not listed.
			name:       "ignore_columns names a table that is not listed",
			statements: ignoreColumnsSQL,
			config:     &ir.DataConfig{Tables: []string{"country"}, IgnoreColumns: []string{"users.updated_at"}},
			want:       []string{`entry "users.updated_at" matches no column`},
		},
		{
			name:       "ignore_columns names a column the listed table does not have",
			statements: ignoreColumnsSQL,
			config:     &ir.DataConfig{Tables: []string{"country"}, IgnoreColumns: []string{"country.id"}},
			want:       []string{`entry "country.id" matches no column`},
		},
		{
			// "!" excludes in tables, but not here.
			name:       "ignore_columns entry with an exclamation mark",
			statements: ignoreColumnsSQL,
			config:     &ir.DataConfig{Tables: []string{"country"}, IgnoreColumns: []string{"!updated_at"}},
			want:       []string{`entry "!updated_at" matches no column`},
		},
		{
			// "*" is a wildcard in tables, but not here.
			name:       "ignore_columns entry with a wildcard column",
			statements: ignoreColumnsSQL,
			config:     &ir.DataConfig{Tables: []string{"country"}, IgnoreColumns: []string{"updated_*"}},
			want:       []string{`entry "updated_*" matches no column`},
		},
		{
			name:       "ignore_columns entry with a wildcard table",
			statements: ignoreColumnsSQL,
			config:     &ir.DataConfig{Tables: []string{"country"}, IgnoreColumns: []string{"*.updated_at"}},
			want:       []string{`entry "*.updated_at" matches no column`},
		},
		{
			name:       "ignored column is NOT NULL without a default",
			statements: `CREATE TABLE country (code text PRIMARY KEY, created_by text NOT NULL);`,
			config:     &ir.DataConfig{Tables: []string{"country"}, IgnoreColumns: []string{"created_by"}},
			want:       []string{`column "created_by" of table "country"`, "must be nullable or have a default"},
		},
		{
			name:       "primary key column defaults to a function",
			statements: `CREATE TABLE token (id uuid PRIMARY KEY DEFAULT gen_random_uuid(), label text);`,
			config:     listed("token"),
			want:       []string{`table "token"`, `primary key column "id" has a default`, "gen_random_uuid()"},
		},
		{
			// Not a sequence and not an identity, so rejected like any other.
			name:       "primary key column defaults to a constant",
			statements: `CREATE TABLE setting (id text PRIMARY KEY DEFAULT 'main', value text);`,
			config:     listed("setting"),
			want:       []string{`primary key column "id" has a default`},
		},
		{
			name:       "primary key column is numeric",
			statements: `CREATE TABLE price (id numeric(10, 2) PRIMARY KEY);`,
			config:     listed("price"),
			want:       []string{`table "price"`, `primary key column "id" has type numeric`, supportedKeyTypes},
		},
		{
			name:       "primary key column is citext",
			statements: `CREATE EXTENSION citext; CREATE TABLE tag (id citext PRIMARY KEY);`,
			config:     listed("tag"),
			want:       []string{`primary key column "id" has type citext`, supportedKeyTypes},
		},
		{
			name:       "primary key column is timestamptz",
			statements: `CREATE TABLE release (id timestamptz PRIMARY KEY);`,
			config:     listed("release"),
			want:       []string{`primary key column "id" has type timestamptz`, supportedKeyTypes},
		},
		{
			name:       "primary key column is float8",
			statements: `CREATE TABLE threshold (id float8 PRIMARY KEY);`,
			config:     listed("threshold"),
			want:       []string{`primary key column "id" has type double precision`, supportedKeyTypes},
		},
		{
			name: "primary key column is a domain over integer",
			statements: `
CREATE DOMAIN positive_int AS integer CHECK (VALUE > 0);
CREATE TABLE tier (id positive_int PRIMARY KEY);
`,
			config: listed("tier"),
			want:   []string{`primary key column "id" has type public.positive_int`, supportedKeyTypes},
		},
		{
			// An enum of another schema is not in the IR, so it cannot be told
			// from any other type of that schema.
			name: "primary key column is an enum of another schema",
			statements: `
CREATE SCHEMA shared;
CREATE TYPE shared.status AS ENUM ('on', 'off');
CREATE TABLE switch (id shared.status PRIMARY KEY);
`,
			config: listed("switch"),
			want:   []string{`primary key column "id" has type shared.status`, supportedKeyTypes},
		},
		{
			// The one-byte internal type, not character(1).
			name:       `primary key column is "char"`,
			statements: `CREATE TABLE flag (id "char" PRIMARY KEY);`,
			config:     listed("flag"),
			want:       []string{`primary key column "id" has type "char"`, supportedKeyTypes},
		},
		{
			name:       "primary key column is an array",
			statements: `CREATE TABLE path (id text[] PRIMARY KEY);`,
			config:     listed("path"),
			want:       []string{`primary key column "id" has type text[]`, supportedKeyTypes},
		},
		{
			name: "one column of a composite primary key has an unsupported type",
			statements: `
CREATE TABLE rate (region text, valid_from timestamptz, PRIMARY KEY (region, valid_from));
`,
			config: listed("rate"),
			want:   []string{`primary key column "valid_from" has type timestamptz`},
		},
		{
			// A collation of the database, behaving like "C", but pgschema does
			// not look collations up.
			name: "primary key column has a collation",
			statements: `
CREATE COLLATION key_order (locale = 'C');
CREATE TABLE country (code text COLLATE key_order PRIMARY KEY);
`,
			config: listed("country"),
			want:   []string{`table "country"`, `primary key column "code" has collation public.key_order`, `"C"`, `"POSIX"`},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := validateData(t, tc.statements, tc.config)
			require.Error(t, err)
			for _, want := range tc.want {
				require.ErrorContains(t, err, want)
			}
			for _, notWant := range tc.notWant {
				require.NotContains(t, err.Error(), notWant)
			}
			require.ErrorContains(t, err, "[data]", "the error says which part of pgschema.toml it is about")
		})
	}
}

// The OID-alias types print a name that depends on the search_path and on the
// schema the object is in, so their text cannot be compared across databases.
func TestValidateDataTables_RejectsOIDAliasColumns(t *testing.T) {
	types := []string{
		"regclass", "regtype", "regproc", "regprocedure", "regoper", "regoperator",
		"regnamespace", "regrole", "regconfig", "regdictionary", "regcollation",
	}
	conn := dataDatabase(t)
	for _, typeName := range types {
		execSQL(t, conn, "CREATE TABLE ref_"+typeName+" (id integer PRIMARY KEY, target "+typeName+")")
		execSQL(t, conn, "CREATE TABLE refs_"+typeName+" (id integer PRIMARY KEY, target "+typeName+"[])")
	}
	for _, typeName := range types {
		for table, columnType := range map[string]string{
			"ref_" + typeName:  typeName,
			"refs_" + typeName: typeName + "[]",
		} {
			t.Run(columnType, func(t *testing.T) {
				config := listed(table)
				schemaIR, err := inspectData(conn, "public", config)
				require.NoError(t, err)
				err = ir.ValidateDataTables(schemaIR, "public", config)
				require.ErrorContains(t, err, `table "`+table+`"`)
				require.ErrorContains(t, err, `column "target" has type `+columnType)
				require.ErrorContains(t, err, "[data]")
			})
		}
	}
}

func TestValidateDataTables_Accepts(t *testing.T) {
	cases := []struct {
		name       string
		statements string
		config     *ir.DataConfig
	}{
		{
			name:       "a listed table that is an INHERITS child",
			statements: inheritanceSQL,
			config:     listed("child"),
		},
		{
			name: "serial keys",
			statements: `
CREATE TABLE small (id smallserial PRIMARY KEY);
CREATE TABLE medium (id serial PRIMARY KEY);
CREATE TABLE large (id bigserial PRIMARY KEY);
`,
			config: listed("small", "medium", "large"),
		},
		{
			// Not serial: the sequence is not owned by the column.
			name: "key that defaults to a shared sequence",
			statements: `
CREATE SEQUENCE shared_id;
CREATE TABLE first (id bigint PRIMARY KEY DEFAULT nextval('shared_id'));
CREATE TABLE second (id bigint PRIMARY KEY DEFAULT nextval('shared_id'));
`,
			config: listed("first", "second"),
		},
		{
			name: "identity keys",
			statements: `
CREATE TABLE always (id integer GENERATED ALWAYS AS IDENTITY PRIMARY KEY);
CREATE TABLE by_default (id bigint GENERATED BY DEFAULT AS IDENTITY PRIMARY KEY);
`,
			config: listed("always", "by_default"),
		},
		{
			name: "enum keys",
			statements: `
CREATE TYPE status AS ENUM ('active', 'retired');
CREATE TYPE "Odd.Status" AS ENUM ('on', 'off');
CREATE TABLE status_label (status status PRIMARY KEY, label text);
CREATE TABLE odd_label (status "Odd.Status" PRIMARY KEY, label text);
`,
			config: listed("status_label", "odd_label"),
		},
		{
			name: "every supported built-in key type",
			statements: `
CREATE TABLE key_smallint (id smallint PRIMARY KEY);
CREATE TABLE key_integer (id integer PRIMARY KEY);
CREATE TABLE key_bigint (id bigint PRIMARY KEY);
CREATE TABLE key_text (id text PRIMARY KEY);
CREATE TABLE key_varchar (id varchar PRIMARY KEY);
CREATE TABLE key_varchar_n (id varchar(10) PRIMARY KEY);
CREATE TABLE key_char (id char PRIMARY KEY);
CREATE TABLE key_char_n (id char(2) PRIMARY KEY);
CREATE TABLE key_uuid (id uuid PRIMARY KEY);
CREATE TABLE key_boolean (id boolean PRIMARY KEY);
CREATE TABLE key_date (id date PRIMARY KEY);
CREATE TABLE key_composite (code varchar(2), day date, PRIMARY KEY (code, day));
`,
			config: listed("key_*"),
		},
		{
			name: "key columns with the C and POSIX collations",
			statements: `
CREATE TABLE c_key (code text COLLATE "C" PRIMARY KEY);
CREATE TABLE posix_key (code varchar(3) COLLATE "POSIX" PRIMARY KEY);
`,
			config: listed("c_key", "posix_key"),
		},
		{
			// Only key columns are restricted in type and collation.
			name: "other columns of any type and collation",
			statements: `
CREATE COLLATION label_order (locale = 'C');
CREATE DOMAIN positive_int AS integer CHECK (VALUE > 0);
CREATE TABLE product (
    id integer PRIMARY KEY,
    label text COLLATE label_order,
    price numeric(10, 2),
    stock positive_int,
    released timestamptz,
    weight float8,
    tags text[],
    owner oid,
    token uuid DEFAULT gen_random_uuid()
);
`,
			config: listed("product"),
		},
		{
			name: "ignored columns that an INSERT can leave out",
			statements: `
CREATE TABLE country (
    code text PRIMARY KEY,
    updated_at timestamptz NOT NULL DEFAULT now(),
    note text,
    revision integer GENERATED ALWAYS AS IDENTITY,
    code_lower text GENERATED ALWAYS AS (lower(code)) STORED NOT NULL
);
`,
			config: &ir.DataConfig{
				Tables:        []string{"country"},
				IgnoreColumns: []string{"updated_at", "country.note", "revision", "code_lower"},
			},
		},
		{
			// pgschema reads neither an ignored nor a generated column.
			name: "OID-alias columns that are not read",
			statements: `
CREATE TABLE audit (
    id integer PRIMARY KEY,
    target regclass,
    target_type regtype GENERATED ALWAYS AS ('integer'::regtype) STORED
);
`,
			config: &ir.DataConfig{Tables: []string{"audit"}, IgnoreColumns: []string{"audit.target"}},
		},
		{
			name: "foreign keys between listed tables without a cycle",
			statements: `
CREATE TABLE region (id integer PRIMARY KEY);
CREATE TABLE country (id integer PRIMARY KEY, region_id integer REFERENCES region (id));
CREATE TABLE city (
    id integer PRIMARY KEY,
    country_id integer REFERENCES country (id),
    region_id integer REFERENCES region (id)
);
`,
			config: listed("region", "country", "city"),
		},
		{
			// The cycle goes through team, which is not listed.
			name:       "foreign key cycle through a table that is not listed",
			statements: foreignKeyCycleSQL,
			config:     listed("account", "member"),
		},
		{
			name: "tables that are not listed are not checked",
			statements: partitionedSQL + inheritanceSQL + `
CREATE TABLE category (id integer PRIMARY KEY, parent_id integer REFERENCES category (id));
CREATE TABLE token (id uuid PRIMARY KEY DEFAULT gen_random_uuid(), target regclass);
CREATE TABLE log (line text);
CREATE TABLE country (code text PRIMARY KEY, updated_at timestamptz);
`,
			config: &ir.DataConfig{Tables: []string{"*", "!event*", "!base", "!category", "!token", "!log"}, IgnoreColumns: []string{"updated_at"}},
		},
		{
			name:       "no config",
			statements: `CREATE TABLE log (line text);`,
			config:     nil,
		},
		{
			name:       "empty config",
			statements: `CREATE TABLE log (line text);`,
			config:     &ir.DataConfig{},
		},
		{
			name:       "tables that match nothing",
			statements: `CREATE TABLE log (line text);`,
			config:     listed("ref_*", "country"),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			require.NoError(t, validateData(t, tc.statements, tc.config))
		})
	}
}

// An ignore_columns entry must name a column of a listed table in the schema
// being checked, even when no table is listed there at all.
func TestValidateDataTables_IgnoreColumnsWithoutListedTable(t *testing.T) {
	statements := `CREATE TABLE log (line text, updated_at timestamptz);`
	for name, config := range map[string]*ir.DataConfig{
		"no tables entry":         {IgnoreColumns: []string{"updated_at"}},
		"tables match no table":   {Tables: []string{"ref_*"}, IgnoreColumns: []string{"updated_at"}},
		"schema is not in the IR": {Tables: []string{"log"}, IgnoreColumns: []string{"updated_at"}},
	} {
		t.Run(name, func(t *testing.T) {
			conn := dataDatabase(t)
			execSQL(t, conn, statements)
			schemaIR, err := inspectData(conn, "public", config)
			require.NoError(t, err)

			schema := "public"
			if name == "schema is not in the IR" {
				schema = "other"
			}
			err = ir.ValidateDataTables(schemaIR, schema, config)
			require.ErrorContains(t, err, `entry "updated_at" matches no column`)
		})
	}
}

// A table cannot be both listed under [data] and matched by [ignore]. The
// ignored table never reaches the IR, so inspection itself reports it.
func TestInspectData_ListedAndIgnored(t *testing.T) {
	conn := dataDatabase(t)
	execSQL(t, conn, countrySQL+`CREATE TABLE ref_color (id integer PRIMARY KEY);`)

	inspect := func(ignored []string, config *ir.DataConfig) (*ir.IR, error) {
		inspector := ir.NewInspector(conn, &ir.IgnoreConfig{Tables: ignored})
		inspector.DataConfig = config
		return inspector.BuildIR(context.Background(), "public")
	}

	for name, ignored := range map[string][]string{
		"ignored by name":    {"country"},
		"ignored by pattern": {"count*"},
	} {
		t.Run(name, func(t *testing.T) {
			schemaIR, err := inspect(ignored, listed("country"))
			require.ErrorContains(t, err, `table "country"`)
			require.ErrorContains(t, err, "cannot be both managed and ignored")
			require.ErrorContains(t, err, "[data]")
			require.ErrorContains(t, err, "[ignore]")
			require.Nil(t, schemaIR)
		})
	}

	// A pattern under [data] lists whatever is left after [ignore].
	t.Run("listed by pattern", func(t *testing.T) {
		config := listed("ref_*", "count*")
		schemaIR, err := inspect([]string{"country"}, config)
		require.NoError(t, err)
		require.NoError(t, ir.ValidateDataTables(schemaIR, "public", config))

		dbSchema, _ := schemaIR.GetSchema("public")
		require.NotContains(t, dbSchema.Tables, "country")
		require.True(t, dataTable(t, schemaIR, "public", "ref_color").DataManaged)
	})

	// Ignoring another table is no conflict.
	t.Run("another table ignored", func(t *testing.T) {
		schemaIR, err := inspect([]string{"ref_*"}, listed("country"))
		require.NoError(t, err)
		require.True(t, dataTable(t, schemaIR, "public", "country").DataManaged)
	})
}
