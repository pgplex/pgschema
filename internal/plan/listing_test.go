package plan

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pgplex/pgschema/internal/diff"
	"github.com/pgplex/pgschema/testutil"
)

// A plan read back from its JSON file prints what the plan printed when it
// was made. Every fixture holds both forms of one plan, so each is a case.
func TestHumanFromJSONMatchesFreshPlan(t *testing.T) {
	root := filepath.Join("..", "..", "testdata", "diff")
	cases := 0
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || d.Name() != "plan.json" {
			return err
		}
		dir := filepath.Dir(path)
		want, err := os.ReadFile(filepath.Join(dir, "plan.txt"))
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		name, _ := filepath.Rel(root, dir)
		name = filepath.ToSlash(name)
		cases++
		t.Run(name, func(t *testing.T) {
			// A fixture that needs an extension is written by hand and
			// cannot be generated here, so its two forms may not agree.
			testutil.ShouldSkipTest(t, name, testutil.LatestPostgresVersion)
			loaded, err := FromJSON(data)
			if err != nil {
				t.Fatalf("FromJSON: %v", err)
			}
			if got := loaded.HumanColored(false); got != string(want) {
				t.Errorf("plan read from plan.json prints differently from plan.txt\n--- plan.txt\n%s\n--- from plan.json\n%s", want, got)
			}
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if cases < 200 {
		t.Fatalf("found %d fixtures with plan.json and plan.txt, want at least 200", cases)
	}
}

// humanBothWays returns the listing of a fresh plan after checking that the
// plan prints the same once it has been through its JSON form.
func humanBothWays(t *testing.T, p *Plan) string {
	t.Helper()
	fresh := p.HumanColored(false)
	data, err := p.ToJSON()
	if err != nil {
		t.Fatalf("ToJSON: %v", err)
	}
	loaded, err := FromJSON([]byte(data))
	if err != nil {
		t.Fatalf("FromJSON: %v", err)
	}
	if got := loaded.HumanColored(false); got != fresh {
		t.Errorf("plan read from JSON prints differently\n--- fresh\n%s\n--- from JSON\n%s", fresh, got)
	}
	return fresh
}

// listingOf returns the lines between a section heading ("Tables:") and the
// blank line that ends the section.
func listingOf(t *testing.T, human, heading string) []string {
	t.Helper()
	_, rest, found := strings.Cut(human, "\n"+heading+"\n")
	if !found {
		t.Fatalf("no %q section in:\n%s", heading, human)
	}
	section, _, _ := strings.Cut(rest, "\n\n")
	return strings.Split(section, "\n")
}

func assertLines(t *testing.T, got, want []string) {
	t.Helper()
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("listing differs\n--- want\n%s\n--- got\n%s", strings.Join(want, "\n"), strings.Join(got, "\n"))
	}
}

func TestListing_RoleFlags(t *testing.T) {
	p := &Plan{Groups: []ExecutionGroup{{Steps: []Step{
		{Type: "role", Operation: "create", Path: "reporting", SQL: "CREATE ROLE reporting WITH LOGIN BYPASSRLS;"},
		{Type: "role", Operation: "alter", Path: "operator", SQL: "ALTER ROLE operator WITH SUPERUSER CREATEDB CREATEROLE INHERIT LOGIN REPLICATION BYPASSRLS;"},
		{Type: "role", Operation: "alter", Path: "retired", SQL: "ALTER ROLE retired WITH NOSUPERUSER NOCREATEDB NOCREATEROLE NOINHERIT NOLOGIN NOREPLICATION NOBYPASSRLS;"},
		{Type: "role", Operation: "create", Path: "plain", SQL: "CREATE ROLE plain;"},
		{Type: "role", Operation: "create", Path: `"user.SUPERUSER"`, SQL: `CREATE ROLE "user.SUPERUSER" /* LOGIN */ WITH CONNECTION LIMIT 5 PASSWORD 'BYPASSRLS';`},
		// The limit is the only attribute that is not a flag.
		{Type: "role", Operation: "alter", Path: "limited", SQL: "ALTER ROLE limited WITH CONNECTION LIMIT 12;"},
		{Type: "role", Operation: "alter", Path: "unlimited", SQL: "alter role unlimited with nologin connection /* 3 */ limit\n  -1;"},
		// Nothing but a number is ever printed from the statement.
		{Type: "role", Operation: "alter", Path: "edited", SQL: "ALTER ROLE edited WITH LOGIN CONNECTION LIMIT many;"},
		{Type: "role", Operation: "alter", Path: `"connection limit 9"`, SQL: `ALTER ROLE "connection limit 9" WITH LOGIN PASSWORD 'CONNECTION LIMIT 7';`},
	}}}}
	assertLines(t, listingOf(t, humanBothWays(t, p), "Roles:"), []string{
		"  ~ connection limit 9 (LOGIN)",
		"  ~ edited (LOGIN)",
		"  ~ limited (CONNECTION LIMIT 12)",
		"  ~ operator (SUPERUSER, CREATEDB, CREATEROLE, INHERIT, LOGIN, REPLICATION, BYPASSRLS)",
		"  + plain",
		"  + reporting (LOGIN, BYPASSRLS)",
		"  ~ retired (NOSUPERUSER, NOCREATEDB, NOCREATEROLE, NOINHERIT, NOLOGIN, NOREPLICATION, NOBYPASSRLS)",
		"  ~ unlimited (NOLOGIN, CONNECTION LIMIT -1)",
		"  + user.SUPERUSER (CONNECTION LIMIT 5)",
	})
}

func TestListing_SeparateRoleChanges(t *testing.T) {
	// An edited plan may contain two independent changes to the same role.
	p := &Plan{Groups: []ExecutionGroup{{Steps: []Step{
		{Type: "role", Operation: "alter", Path: "deploy", SQL: "ALTER ROLE deploy SUPERUSER;"},
		{Type: "role", Operation: "alter", Path: "deploy", SQL: "ALTER ROLE deploy NOSUPERUSER;"},
	}}}}
	assertLines(t, listingOf(t, humanBothWays(t, p), "Roles:"), []string{
		"  ~ deploy (SUPERUSER)",
		"  ~ deploy (NOSUPERUSER)",
	})
}

func TestListing_MembershipOptions(t *testing.T) {
	p := &Plan{Groups: []ExecutionGroup{{Steps: []Step{
		{Type: "role.membership", Operation: "create", Path: "reporting.job", SQL: "GRANT reporting TO job WITH ADMIN TRUE;"},
		{Type: "role.membership", Operation: "create", Path: `reporting."job.admin"`, SQL: `GRANT reporting TO "job.admin" /* WITH ADMIN TRUE */;`},
		{Type: "role.membership", Operation: "alter", Path: "team.job", SQL: "GRANT team TO job WITH INHERIT TRUE GRANTED BY alice;"},
	}}, {Steps: []Step{
		// Two grantors supply SET. Both reductions belong to the earlier change.
		{Type: "role.membership", Operation: "alter", Path: "team.job", Continuation: true, SQL: "GRANT team TO job WITH ADMIN FALSE, SET FALSE GRANTED BY alice;"},
		{Type: "role.membership", Operation: "alter", Path: "team.job", Continuation: true, SQL: "GRANT team TO job WITH SET FALSE GRANTED BY bob;"},
	}}}}
	human := humanBothWays(t, p)
	assertLines(t, listingOf(t, human, "Memberships:"), []string{
		"  + job in reporting (ADMIN TRUE)",
		"  + job.admin in reporting",
		"  ~ job in team (ADMIN FALSE, INHERIT TRUE, SET FALSE)",
	})
	if !strings.Contains(human, "  memberships: 2 to add, 1 to modify\n") {
		t.Errorf("expected one membership modification across groups, got:\n%s", human)
	}
}

func TestListing_MembershipAdminPostgres15(t *testing.T) {
	p := &Plan{Groups: []ExecutionGroup{{Steps: []Step{
		{Type: "role.membership", Operation: "alter", Path: "team.alice", SQL: "GRANT team TO alice WITH ADMIN OPTION;"},
		{Type: "role.membership", Operation: "alter", Path: "team.bob", SQL: "REVOKE ADMIN OPTION FOR team FROM bob;"},
	}}}}
	assertLines(t, listingOf(t, humanBothWays(t, p), "Memberships:"), []string{
		"  ~ alice in team (ADMIN TRUE)",
		"  ~ bob in team (ADMIN FALSE)",
	})
}

func TestListing_TableNameWithDot(t *testing.T) {
	oldIR := parseSQL(t, `CREATE TABLE "a.b" (id integer);`)
	newIR := parseSQL(t, `
		CREATE TABLE "a.b" (id integer, extra text);
		CREATE INDEX ab_extra_idx ON "a.b" (extra);
	`)
	human := humanBothWays(t, NewPlan(diff.GenerateMigration(oldIR, newIR, "public"), 18, nil))

	if !strings.Contains(human, "\n  tables: 1 to modify\n") {
		t.Errorf("want one table to modify, got:\n%s", human)
	}
	assertLines(t, listingOf(t, human, "Tables:"), []string{
		"  ~ a.b",
		"    + extra (column)",
		"    + ab_extra_idx (index)",
	})
}

// With a table a and a table "a.b", a change to "a.b" is listed under "a.b".
func TestListing_TableNameWithDotNextToItsPrefix(t *testing.T) {
	oldIR := parseSQL(t, `
		CREATE TABLE a (id integer);
		CREATE TABLE "a.b" (id integer);
	`)
	newIR := parseSQL(t, `
		CREATE TABLE a (id integer);
		CREATE TABLE "a.b" (id integer, extra text);
	`)
	human := humanBothWays(t, NewPlan(diff.GenerateMigration(oldIR, newIR, "public"), 18, nil))

	if !strings.Contains(human, "\n  tables: 1 to modify\n") {
		t.Errorf("want one table to modify, got:\n%s", human)
	}
	assertLines(t, listingOf(t, human, "Tables:"), []string{
		"  ~ a.b",
		"    + extra (column)",
	})
}

func TestListing_SchemaNameWithDot(t *testing.T) {
	const schema = "x.y"
	oldIR := testutil.ParseSQLToIR(t, sharedTestPostgres, `CREATE TABLE t (id integer);`, schema)
	newIR := testutil.ParseSQLToIR(t, sharedTestPostgres, `
		CREATE TABLE t (id integer, extra text);
		CREATE INDEX t_extra_idx ON t (extra);
	`, schema)
	human := humanBothWays(t, NewPlan(diff.GenerateMigration(oldIR, newIR, schema), 18, nil))

	if !strings.Contains(human, "\n  tables: 1 to modify\n") {
		t.Errorf("want one table to modify, got:\n%s", human)
	}
	assertLines(t, listingOf(t, human, "Tables:"), []string{
		"  ~ t",
		"    + extra (column)",
		"    + t_extra_idx (index)",
	})
}

func TestListing_NewObjectsWithDotInName(t *testing.T) {
	oldIR := parseSQL(t, ``)
	newIR := parseSQL(t, `
		CREATE TABLE "c.d" (id integer, "e.f" text);
		CREATE INDEX "c.d.idx" ON "c.d" ("e.f");
		CREATE VIEW "v.w" AS SELECT id FROM "c.d";
		CREATE SEQUENCE "s.t";
	`)
	human := humanBothWays(t, NewPlan(diff.GenerateMigration(oldIR, newIR, "public"), 18, nil))

	assertLines(t, listingOf(t, human, "Tables:"), []string{
		"  + c.d",
		"    + c.d.idx (index)",
	})
	assertLines(t, listingOf(t, human, "Views:"), []string{"  + v.w"})
	assertLines(t, listingOf(t, human, "Sequences:"), []string{"  + s.t"})
}

// A change that takes several statements is one line in the listing and one
// in the counts, also once the plan has been through its JSON form.
func TestListing_ChangeOfSeveralStatementsListedOnce(t *testing.T) {
	oldIR := parseSQL(t, ``)
	newIR := parseSQL(t, `
		CREATE SEQUENCE order_no;
		CREATE TABLE orders (no bigint DEFAULT nextval('order_no'));
		ALTER SEQUENCE order_no OWNED BY orders.no;
		CREATE FUNCTION f(a integer) RETURNS integer LANGUAGE sql AS 'SELECT a';
		CREATE FUNCTION f(a text) RETURNS text LANGUAGE sql AS 'SELECT a';
	`)
	human := humanBothWays(t, NewPlan(diff.GenerateMigration(oldIR, newIR, "public"), 18, nil))

	assertLines(t, listingOf(t, human, "Sequences:"), []string{"  + order_no"})
	assertLines(t, listingOf(t, human, "Functions:"), []string{"  + f", "  + f"})
	if !strings.Contains(human, "\n  sequences: 1 to add\n") || !strings.Contains(human, "\n  functions: 2 to add\n") {
		t.Errorf("want 1 sequence and 2 functions to add, got:\n%s", human)
	}
}

// The online rewrites take the table and the column from the path of the
// change, so a name with a dot gets the same rewrite as any other name.
func TestRewrite_NamesWithDot(t *testing.T) {
	plain := NewPlan(diff.GenerateMigration(
		parseSQL(t, `CREATE TABLE ab (id integer, no integer NOT NULL);`),
		parseSQL(t, `CREATE TABLE ab (id integer NOT NULL, no integer GENERATED ALWAYS AS IDENTITY);`),
		"public"), 18, nil).ToSQL(SQLFormatRaw)
	dotted := NewPlan(diff.GenerateMigration(
		parseSQL(t, `CREATE TABLE "a.b" (id integer, "n.o" integer NOT NULL);`),
		parseSQL(t, `CREATE TABLE "a.b" (id integer NOT NULL, "n.o" integer GENERATED ALWAYS AS IDENTITY);`),
		"public"), 18, nil).ToSQL(SQLFormatRaw)

	if !strings.Contains(plain, "NOT VALID") || !strings.Contains(plain, "setval") {
		t.Fatalf("the plan for plain names has no online rewrite to compare with:\n%s", plain)
	}
	undotted := strings.NewReplacer(`a.b`, `ab`, `n.o`, `no`, `"`, ``).Replace(dotted)
	if want := strings.ReplaceAll(plain, `"`, ``); undotted != want {
		t.Errorf("plan for names with a dot differs from the plan for plain names\n--- plain\n%s\n--- with dots, names replaced\n%s", want, undotted)
	}
}

// A plan file written before steps were marked still loads and lists its
// changes, one line for each step.
func TestListing_PlanFileWithoutMarkers(t *testing.T) {
	loaded, err := FromJSON([]byte(`{
		"version": "1.0.0",
		"pgschema_version": "1.0.0",
		"created_at": "1970-01-01T00:00:00Z",
		"groups": [{"steps": [
			{"sql": "CREATE SEQUENCE s;", "type": "sequence", "operation": "create", "path": "public.s"},
			{"sql": "ALTER TABLE t ADD COLUMN c text;", "type": "table.column", "operation": "create", "path": "public.t.c"},
			{"sql": "ALTER SEQUENCE s OWNED BY t.c;", "type": "sequence", "operation": "create", "path": "public.s"}
		]}]
	}`))
	if err != nil {
		t.Fatalf("FromJSON: %v", err)
	}
	human := loaded.HumanColored(false)
	assertLines(t, listingOf(t, human, "Sequences:"), []string{"  + s", "  + s"})
	assertLines(t, listingOf(t, human, "Tables:"), []string{"  ~ t", "    + c (column)"})
}

// An ownership step names the new owner, as a role step names its attributes.
func TestListing_Owners(t *testing.T) {
	p := &Plan{Groups: []ExecutionGroup{{Steps: []Step{
		{Type: "database.owner", Operation: "alter", Path: "app", SQL: "ALTER DATABASE app OWNER TO db_owner;"},
		{Type: "schema.owner", Operation: "alter", Path: "billing", SQL: `ALTER SCHEMA billing OWNER TO "App Owner";`},
		// A saved plan can be edited by hand.
		{Type: "schema.owner", Operation: "alter", Path: "edited", SQL: "alter schema edited /* to */ owner\n  to app_owner;"},
		{Type: "schema.owner", Operation: "alter", Path: "odd", SQL: "SELECT 1;"},
	}}}}
	human := humanBothWays(t, p)
	assertLines(t, listingOf(t, human, "Databases:"), []string{"  ~ app (OWNER TO db_owner)"})
	assertLines(t, listingOf(t, human, "Schemas:"), []string{
		"  ~ billing (OWNER TO App Owner)",
		"  ~ edited (OWNER TO app_owner)",
		"  ~ odd",
	})
}
