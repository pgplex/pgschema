package plan

import (
	"fmt"
	"testing"

	"github.com/pgplex/pgschema/internal/plan"
	"github.com/stretchr/testify/require"
)

func TestMovedRejectsUnsafeChanges(t *testing.T) {
	const t1 = "CREATE TABLE a(id int);"
	const t2 = "CREATE TABLE b(id int);"
	for _, tc := range []struct{ name, old, desired, move, config, want string }{
		{"both exist", t1 + t2, t2, "table a -> b", "", "both"},
		{"missing destination", t1, t1, "table a -> b", "", "still declared"},
		{"missing name", t1, t2, "table a -> c", "", "does not exist"},
		{"typo", t1, t2, "table aa -> b", "", "drop"},
		{"wrong kind", t1, t2, "view a -> b", "", "expected view"},
		{"other schema", t1, t2, "table other.a -> public.b", "", "invalid table path"},
		{"column across tables", t1 + t2, t1 + t2, "column a.id -> b.id", "", "between relations"},
		{"identity", "CREATE TABLE t(id bigint GENERATED ALWAYS AS IDENTITY);", "CREATE SEQUENCE b;", "sequence t_id_seq -> b", "", "unsafe"},
		{"range", "CREATE TYPE a AS RANGE (subtype=int4);", "CREATE TYPE b AS RANGE (subtype=int4);", "type a -> b", "", "unsafe"},
		{"multirange", "CREATE TYPE a AS RANGE (subtype=int4, multirange_type_name=multi);", "CREATE TYPE b AS ENUM('v');", "type multi -> b", "", "unsafe"},
		{"row type", t1, "CREATE TYPE b AS (id int);", "type a -> b", "", "expected type"},
		{"array", "CREATE TYPE a AS ENUM('v');", "CREATE TYPE b AS ENUM('v');", "type _a -> b", "", "unsafe"},
		{"partition", "CREATE TABLE a(id int) PARTITION BY LIST(id);", t2, "table a -> b", "", "unsafe"},
		{"inheritance", t1 + "CREATE TABLE child() INHERITS (a);", t2, "table a -> b", "", "unsafe"},
		{"extension member", t1 + "ALTER EXTENSION plpgsql ADD TABLE a;", t2, "table a -> b", "", "extension"},
		{"extension column", t1 + "ALTER EXTENSION plpgsql ADD TABLE a;", "CREATE TABLE a(n int);", "column a.id -> n", "", "extension"},
		{"constraint index", "CREATE TABLE t(id int PRIMARY KEY);", "CREATE TABLE t(id int CONSTRAINT b PRIMARY KEY);", "index t_pkey -> b", "", "unsafe"},
		{"backing index conflict", "CREATE TABLE t(id int CONSTRAINT a PRIMARY KEY);" + t2, "CREATE TABLE t(id int CONSTRAINT b PRIMARY KEY);", "constraint t.a -> b", "", "occupied"},
		{"implicit key", "CREATE TABLE a(id int PRIMARY KEY);", "CREATE TABLE b(id int PRIMARY KEY);", "table a -> b", "", "drop"},
		{"ignored source", t1, t2, "table a -> b", "[ignore]\ntables=['a']", "ignored"},
		{"ignored destination", t1, t2, "table a -> b", "[ignore]\ntables=['b']", "ignored"},
		{"ignored parent", t1, "CREATE TABLE a(n int);", "column a.id -> n", "[ignore]\ntables=['a']", "ignored"},
		{"ignored index", t1 + "CREATE INDEX idx ON a(id);", t1 + "CREATE INDEX renamed ON a(id);", "index idx -> renamed", "[ignore]\nindexes=['ren*']", "ignored"},
		{"ignored constraint index", "CREATE TABLE t(id int CONSTRAINT a PRIMARY KEY);", "CREATE TABLE t(id int CONSTRAINT b PRIMARY KEY);", "constraint t.a -> b", "[ignore]\nindexes=['a']", "ignored"},
		{"data table", "CREATE TABLE a(id int PRIMARY KEY);", "CREATE TABLE b(id int PRIMARY KEY);", "table a -> b", "[data]\ntables=['b']", "managed data"},
		{"invalid chain", t1, t2, "table a -> b\n-- pgschema:moved table b -> a", "", "cycle"},
		{"fork", t1, t2, "table a -> b\n-- pgschema:moved table a -> c", "", "ambiguous"},
		{"merge", t1, t2, "table a -> b\n-- pgschema:moved table c -> b", "", "ambiguous"},
		{"domain check", "CREATE DOMAIN a AS int CHECK (VALUE>0);", "CREATE DOMAIN b AS int CHECK (VALUE>0);", "domain a -> b", "", "redefine"},
		{"index replacement", t1 + "CREATE INDEX i ON a(id);", t1 + "CREATE INDEX j ON a((id+1));", "index i -> j", "", "redefine"},
		{"changed type", t1, "CREATE TABLE a(n text);", "column a.id -> n", "", "redefine"},
		{"ignored sequence owner", "CREATE TABLE a(id serial);", "CREATE TABLE a(id serial); ALTER SEQUENCE a_id_seq RENAME TO s;", "sequence a_id_seq -> s", "[ignore]\ntables=['a']", "managed"},
		{"different index owner", t1 + t2 + "CREATE INDEX i ON a(id);", t1 + t2 + "CREATE INDEX j ON b(id);", "index i -> j", "", "between relations"},
		{"composite to enum", "CREATE TYPE a AS (id int);", "CREATE TYPE b AS ENUM ('ok');", "type a -> b", "", "incompatible"},
		{"ignored view", "CREATE VIEW a AS SELECT 1 AS id;", "CREATE VIEW b AS SELECT 1 AS id;", "view a -> b", "[ignore]\nviews=['b']", "ignored"},
		{"ignored schema", t1, t2, "table a -> b", "[ignore]\nschemas=['public']", "ignored"},
		{"unsupported", t1, t2, "function a -> b", "", "unsupported"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, err := planWithDataConfig(t, tc.old, "-- pgschema:moved "+tc.move+"\n"+tc.desired, tc.config)
			require.ErrorContains(t, err, tc.want)
			require.Nil(t, p)
		})
	}
}

func TestMovedInternalTrigger(t *testing.T) {
	db := sharedTarget.NewDatabase(t)
	db.Exec(t, "CREATE TABLE p(id int PRIMARY KEY);CREATE TABLE c(id int REFERENCES p);")
	var name string
	require.NoError(t, db.Conn.QueryRow("SELECT tgname FROM pg_trigger WHERE tgrelid='c'::regclass AND tgisinternal LIMIT 1").Scan(&name))
	config := externalConfig(db, sharedPlanDB.NewDatabase(t), writeSchemaFile(t, fmt.Sprintf(`-- pgschema:moved trigger c."%s" -> renamed
CREATE TABLE c(id int);`, name)))
	_, err := generateDataPlan(t, config)
	require.ErrorContains(t, err, "internal")
}

func TestMovedQuoted(t *testing.T) {
	p, err := planSchemaWithDataConfig(t, "Sales Team", `CREATE TABLE "order.old" ("a""b" int);`, `
-- pgschema:moved table "Sales Team"."order.old" -> "new table"
-- pgschema:moved column "new table"."a""b" -> "select"
CREATE TABLE "new table" ("select" int);`, "")
	require.NoError(t, err)
	require.Equal(t, `ALTER TABLE "Sales Team"."order.old" RENAME COLUMN "a""b" TO "select";

ALTER TABLE "Sales Team"."order.old" RENAME TO "new table";
`, p.ToSQL(plan.SQLFormatRaw))
}

func TestMovedCompositeAndGenerated(t *testing.T) {
	p, err := planWithDataConfig(t, `
CREATE TYPE pair AS (a int, b int);
CREATE TABLE t (id int, vals pair[], twice int GENERATED ALWAYS AS (id*2) STORED);`, `
-- pgschema:moved type pair -> coords
-- pgschema:moved column t.id -> num
CREATE TYPE coords AS (a int,b int);
CREATE TABLE t (num int, vals coords[], twice int GENERATED ALWAYS AS (num*2) STORED);`, "")
	require.NoError(t, err)
	require.Equal(t, `ALTER TABLE public.t RENAME COLUMN id TO num;

ALTER TYPE public.pair RENAME TO coords;
`, p.ToSQL(plan.SQLFormatRaw))
}

func TestMovedReadOnlyTarget(t *testing.T) {
	target := sharedTarget.NewDatabase(t)
	scratch := sharedPlanDB.NewDatabase(t)
	target.Exec(t, `CREATE TABLE a(n int);
 GRANT SELECT(n) ON a TO PUBLIC;
 CREATE VIEW v AS SELECT n AS saved FROM a;`)
	target.SetDefault(t, "default_transaction_read_only=on")
	file := writeSchemaFile(t, `
-- pgschema:moved table a -> b
-- pgschema:moved column a.n -> b.m
CREATE TABLE b(m int);
GRANT SELECT(m) ON b TO PUBLIC;
CREATE VIEW v AS SELECT m AS saved FROM b;`)
	cfg := externalConfig(target, scratch, file)
	p := generateTestPlan(t, cfg)
	require.Equal(t, `ALTER TABLE public.a RENAME COLUMN n TO m;

ALTER TABLE public.a RENAME TO b;
`, p.ToSQL(plan.SQLFormatRaw))
	require.Equal(t, []string{"n"}, target.Columns(t, "public", "a"))
	require.Zero(t, scratch.Count(t, "SELECT count(*) FROM pg_namespace WHERE nspname LIKE 'pgschema_tmp_%'"))
}
