package plan

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/pgplex/pgschema/internal/diff"
	"github.com/pgplex/pgschema/ir"
	"github.com/pgplex/pgschema/testutil"
)

// TestGenerateColumnNotNullRewrite verifies the version-gated SET NOT NULL
// rewrite: PostgreSQL 18+ uses the native NOT NULL ... NOT VALID constraint,
// while older (or unknown) versions use the portable four-step CHECK
// constraint pattern. The pre-18 path matters here because integration golden
// files only run against the latest PostgreSQL version.
func TestGenerateColumnNotNullRewrite(t *testing.T) {
	tests := []struct {
		name               string
		targetMajorVersion int
		wantSQL            []string
		wantIsolated       []bool
	}{
		{
			name:               "pg18 native not null not valid",
			targetMajorVersion: 18,
			wantSQL: []string{
				`ALTER TABLE users ADD CONSTRAINT users_email_not_null NOT NULL email NOT VALID;`,
				`ALTER TABLE users VALIDATE CONSTRAINT users_email_not_null;`,
			},
			wantIsolated: []bool{false, true},
		},
		{
			name:               "pre-18 check constraint pattern",
			targetMajorVersion: 17,
			wantSQL: []string{
				`ALTER TABLE users ADD CONSTRAINT email_not_null CHECK (email IS NOT NULL) NOT VALID;`,
				`ALTER TABLE users VALIDATE CONSTRAINT email_not_null;`,
				`ALTER TABLE users ALTER COLUMN email SET NOT NULL;`,
				`ALTER TABLE users DROP CONSTRAINT email_not_null;`,
			},
			wantIsolated: []bool{false, true, false, false},
		},
		{
			name:               "unknown version falls back to portable pattern",
			targetMajorVersion: 0,
			wantSQL: []string{
				`ALTER TABLE users ADD CONSTRAINT email_not_null CHECK (email IS NOT NULL) NOT VALID;`,
				`ALTER TABLE users VALIDATE CONSTRAINT email_not_null;`,
				`ALTER TABLE users ALTER COLUMN email SET NOT NULL;`,
				`ALTER TABLE users DROP CONSTRAINT email_not_null;`,
			},
			wantIsolated: []bool{false, true, false, false},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			steps := generateColumnNotNullRewrite(nil, "public.users.email", tt.targetMajorVersion, nil)

			if len(steps) != len(tt.wantSQL) {
				t.Fatalf("got %d steps, want %d:\n%s", len(steps), len(tt.wantSQL), stepsSQL(steps))
			}
			for i, step := range steps {
				if step.SQL != tt.wantSQL[i] {
					t.Errorf("step %d SQL:\ngot  %q\nwant %q", i, step.SQL, tt.wantSQL[i])
				}
				if step.RequiresIsolation != tt.wantIsolated[i] {
					t.Errorf("step %d RequiresIsolation = %v, want %v (%s)", i, step.RequiresIsolation, tt.wantIsolated[i], step.SQL)
				}
				if !step.CanRunInTransaction {
					t.Errorf("step %d should be able to run in a transaction (%s)", i, step.SQL)
				}
			}
		})
	}
}

// TestGenerateColumnNotNullRewriteQuoting verifies identifiers requiring
// quoting (camelCase, non-public schema) are quoted in the PG18 native path.
func TestGenerateColumnNotNullRewriteQuoting(t *testing.T) {
	steps := generateColumnNotNullRewrite(nil, "tenant.Users.createdAt", 18, nil)

	if len(steps) != 2 {
		t.Fatalf("got %d steps, want 2:\n%s", len(steps), stepsSQL(steps))
	}
	wantAdd := `ALTER TABLE tenant."Users" ADD CONSTRAINT "Users_createdAt_not_null" NOT NULL "createdAt" NOT VALID;`
	if steps[0].SQL != wantAdd {
		t.Errorf("add step SQL:\ngot  %q\nwant %q", steps[0].SQL, wantAdd)
	}
	wantValidate := `ALTER TABLE tenant."Users" VALIDATE CONSTRAINT "Users_createdAt_not_null";`
	if steps[1].SQL != wantValidate {
		t.Errorf("validate step SQL:\ngot  %q\nwant %q", steps[1].SQL, wantValidate)
	}
}

func stepsSQL(steps []RewriteStep) string {
	var b strings.Builder
	for _, s := range steps {
		b.WriteString(s.SQL)
		b.WriteString("\n")
	}
	return b.String()
}

// irWithConstraintNames builds a minimal current-state IR whose public.users
// table already has the given constraint names.
func irWithConstraintNames(names ...string) *ir.IR {
	taken := make(map[string]bool, len(names))
	for _, n := range names {
		taken[n] = true
	}
	return &ir.IR{
		Schemas: map[string]*ir.Schema{
			"public": {
				Name: "public",
				Tables: map[string]*ir.Table{
					"users": {Schema: "public", Name: "users", AllConstraintNames: taken},
				},
			},
		},
	}
}

// TestGenerateColumnNotNullRewriteNameCollision verifies both rewrite paths
// pick a collision-free constraint name when the preferred name is already
// occupied on the table - typically by a leftover CHECK (col IS NOT NULL) from
// a manual online migration, which the inspector hides from the IR but which
// still makes ADD CONSTRAINT fail with SQLSTATE 42710 (greptile review on PR
// #566; same latent bug existed in the pre-18 path).
func TestGenerateColumnNotNullRewriteNameCollision(t *testing.T) {
	t.Run("pg18 native name occupied", func(t *testing.T) {
		currentIR := irWithConstraintNames("users_email_not_null")
		steps := generateColumnNotNullRewrite(nil, "public.users.email", 18, currentIR)

		wantAdd := `ALTER TABLE users ADD CONSTRAINT users_email_not_null1 NOT NULL email NOT VALID;`
		if len(steps) != 2 || steps[0].SQL != wantAdd {
			t.Fatalf("add step:\ngot  %q\nwant %q", steps[0].SQL, wantAdd)
		}
		wantValidate := `ALTER TABLE users VALIDATE CONSTRAINT users_email_not_null1;`
		if steps[1].SQL != wantValidate {
			t.Errorf("validate step:\ngot  %q\nwant %q", steps[1].SQL, wantValidate)
		}
	})

	t.Run("pg18 first suffix also occupied", func(t *testing.T) {
		currentIR := irWithConstraintNames("users_email_not_null", "users_email_not_null1")
		steps := generateColumnNotNullRewrite(nil, "public.users.email", 18, currentIR)

		wantAdd := `ALTER TABLE users ADD CONSTRAINT users_email_not_null2 NOT NULL email NOT VALID;`
		if len(steps) != 2 || steps[0].SQL != wantAdd {
			t.Fatalf("add step:\ngot  %q\nwant %q", steps[0].SQL, wantAdd)
		}
	})

	t.Run("pre-18 temp check name occupied", func(t *testing.T) {
		currentIR := irWithConstraintNames("email_not_null")
		steps := generateColumnNotNullRewrite(nil, "public.users.email", 17, currentIR)

		if len(steps) != 4 {
			t.Fatalf("got %d steps, want 4:\n%s", len(steps), stepsSQL(steps))
		}
		want := []string{
			`ALTER TABLE users ADD CONSTRAINT email_not_null1 CHECK (email IS NOT NULL) NOT VALID;`,
			`ALTER TABLE users VALIDATE CONSTRAINT email_not_null1;`,
			`ALTER TABLE users ALTER COLUMN email SET NOT NULL;`,
			`ALTER TABLE users DROP CONSTRAINT email_not_null1;`,
		}
		for i, w := range want {
			if steps[i].SQL != w {
				t.Errorf("step %d:\ngot  %q\nwant %q", i, steps[i].SQL, w)
			}
		}
	})

	t.Run("unoccupied name is used as-is", func(t *testing.T) {
		currentIR := irWithConstraintNames("some_other_constraint")
		steps := generateColumnNotNullRewrite(nil, "public.users.email", 18, currentIR)

		wantAdd := `ALTER TABLE users ADD CONSTRAINT users_email_not_null NOT NULL email NOT VALID;`
		if len(steps) != 2 || steps[0].SQL != wantAdd {
			t.Fatalf("add step:\ngot  %q\nwant %q", steps[0].SQL, wantAdd)
		}
	})
}

// TestPendingNotNullValidateIsolated verifies that a VALIDATE CONSTRAINT step
// emitted for a NOT NULL constraint that was added NOT VALID and never
// validated (issue #564) runs in its own execution group, like every other
// VALIDATE step, rather than being batched with surrounding DDL.
func TestPendingNotNullValidateIsolated(t *testing.T) {
	colDiff := &diff.ColumnDiff{
		Old: &ir.Column{Name: "phone", DataType: "text", IsNullable: false, InvalidNotNullConstraint: "users_phone_not_null"},
		New: &ir.Column{Name: "phone", DataType: "text", IsNullable: false},
	}
	validate := diff.Diff{
		Type:       diff.DiffTypeTableColumn,
		Operation:  diff.DiffOperationAlter,
		Path:       "public.users.phone",
		Source:     colDiff,
		Statements: []diff.SQLStatement{{SQL: "ALTER TABLE users VALIDATE CONSTRAINT users_phone_not_null;"}},
	}
	other := diff.Diff{
		Type:       diff.DiffTypeTableColumn,
		Operation:  diff.DiffOperationAlter,
		Path:       "public.users.email",
		Source:     &diff.ColumnDiff{Old: &ir.Column{Name: "email"}, New: &ir.Column{Name: "email"}},
		Statements: []diff.SQLStatement{{SQL: "ALTER TABLE users ALTER COLUMN email SET DEFAULT '';"}},
	}

	groups := groupDiffs([]diff.Diff{other, validate}, 18, nil)
	if len(groups) != 2 {
		t.Fatalf("got %d groups, want 2 (VALIDATE must be isolated): %+v", len(groups), groups)
	}
	if got := groups[1].Steps[0].SQL; got != validate.Statements[0].SQL {
		t.Errorf("isolated step SQL = %q, want %q", got, validate.Statements[0].SQL)
	}
}

// TestGenerateIndexWaitQuerySchemaQualified verifies the wait query for
// CREATE INDEX CONCURRENTLY is limited to the target schema (issue #641).
// Without the namespace filter, an invalid index of the same name in another
// schema makes apply hang forever because checkWaitStatus reads the first row.
func TestGenerateIndexWaitQuerySchemaQualified(t *testing.T) {
	sql := generateIndexWaitQueryWithName("tenant_b", "items_sku_idx")
	if !strings.Contains(sql, "c.relname = 'items_sku_idx'") {
		t.Fatalf("wait query missing index name filter:\n%s", sql)
	}
	if !strings.Contains(sql, "n.nspname = 'tenant_b'") {
		t.Fatalf("wait query missing schema qualification (issue #641):\n%s", sql)
	}
}

// TestGenerateIndexRewriteWaitIsSchemaQualified wires the schema through the
// concurrent rewrite path so apply waits on the right index.
func TestGenerateIndexRewriteWaitIsSchemaQualified(t *testing.T) {
	index := &ir.Index{
		Schema:  "tenant_b",
		Table:   "items",
		Name:    "items_sku_idx",
		Type:    ir.IndexTypeRegular,
		Method:  "btree",
		Columns: []*ir.IndexColumn{{Name: "sku"}},
	}
	steps := generateIndexRewrite(index)
	if len(steps) < 2 {
		t.Fatalf("expected concurrent create + wait steps, got %d", len(steps))
	}
	wait := steps[1].SQL
	if !strings.Contains(wait, "n.nspname = 'tenant_b'") {
		t.Fatalf("rewrite wait step not schema-qualified:\n%s", wait)
	}
	if steps[1].Directive == nil || steps[1].Directive.Type != DirectiveTypeWait {
		t.Fatalf("expected wait directive on step 1, got %#v", steps[1].Directive)
	}
}

// TestGenerateIndexWaitQueryEscapesNames verifies the wait query matches the
// exact (case-sensitive) schema name and escapes embedded single quotes,
// instead of relying on a '...'::regnamespace cast that case-folds unquoted
// names (issue #641).
func TestGenerateIndexWaitQueryEscapesNames(t *testing.T) {
	tests := []struct {
		name       string
		schema     string
		index      string
		wantSchema string
		wantIndex  string
	}{
		{"mixed case schema", "TenantB", "items_sku_idx", "n.nspname = 'TenantB'", "c.relname = 'items_sku_idx'"},
		{"apostrophe in schema", "o'brien", "items_sku_idx", "n.nspname = 'o''brien'", "c.relname = 'items_sku_idx'"},
		{"apostrophe in index", "public", "it's_idx", "n.nspname = 'public'", "c.relname = 'it''s_idx'"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sql := generateIndexWaitQueryWithName(tt.schema, tt.index)
			if !strings.Contains(sql, tt.wantSchema) {
				t.Errorf("wait query missing %q:\n%s", tt.wantSchema, sql)
			}
			if !strings.Contains(sql, tt.wantIndex) {
				t.Errorf("wait query missing %q:\n%s", tt.wantIndex, sql)
			}
			if strings.Contains(sql, "regnamespace") {
				t.Errorf("wait query must not cast to regnamespace:\n%s", sql)
			}
		})
	}
}

func TestIndexChangeRewriteUsesACandidateThatFits(t *testing.T) {
	name := strings.Repeat("i", 63) // PostgreSQL's identifier limit
	index := &ir.Index{
		Schema: "registry",
		Table:  "entries",
		Name:   name,
		Columns: []*ir.IndexColumn{
			{Name: "b"},
		},
		Type:   "btree",
		Method: "btree",
	}
	steps := generateIndexChangeRewriteFromIndex(index)
	if len(steps) == 0 {
		t.Fatal("no rewrite steps")
	}

	var created, renamed string
	for _, step := range steps {
		if strings.Contains(step.SQL, "CREATE INDEX CONCURRENTLY") {
			created = step.SQL
		}
		if strings.Contains(step.SQL, "ALTER INDEX") && strings.Contains(step.SQL, "RENAME") {
			renamed = step.SQL
		}
	}
	candidate := diff.OnlineIndexTempName(name)
	if !strings.Contains(created, candidate) {
		t.Errorf("create step does not name the candidate %q: %s", candidate, created)
	}
	if !strings.Contains(renamed, candidate) {
		t.Errorf("rename step does not name the candidate %q: %s", candidate, renamed)
	}
}

// identityColumn returns an integer identity column named id. A zero option
// is left unset, so PostgreSQL applies its default.
func identityColumn(start, increment, min, max int64) *ir.Column {
	opt := func(v int64) *int64 {
		if v == 0 {
			return nil
		}
		return &v
	}
	return &ir.Column{Name: "id", DataType: "integer", Identity: &ir.Identity{
		Generation: "ALWAYS", Start: opt(start), Increment: opt(increment), Minimum: opt(min), Maximum: opt(max),
	}}
}

func TestGenerateColumnIdentityRewrite(t *testing.T) {
	const add = "ALTER TABLE items ALTER COLUMN id ADD GENERATED ALWAYS AS IDENTITY"
	const sync = "SELECT setval(pg_get_serial_sequence('items', 'id'), "
	tests := []struct {
		name     string
		col      *ir.Column
		wantAdd  string
		wantSync string
	}{
		{
			"default ascending", identityColumn(0, 0, 0, 0),
			add + ";",
			sync + "MAX(id), true) FROM items HAVING MAX(id) >= 1;",
		},
		{
			"ascending with minvalue start and maxvalue", identityColumn(10, 2, 5, 100),
			add + " (START WITH 10 INCREMENT BY 2 MINVALUE 5 MAXVALUE 100);",
			sync + "MAX(id), true) FROM items WHERE id <= 100 HAVING MAX(id) >= 10;",
		},
		{
			"ascending with minvalue and start only", identityColumn(10, 0, 5, 0),
			add + " (START WITH 10 MINVALUE 5);",
			sync + "MAX(id), true) FROM items HAVING MAX(id) >= 10;",
		},
		{
			"default descending", identityColumn(0, -1, 0, 0),
			add + " (INCREMENT BY -1);",
			sync + "MIN(id), true) FROM items HAVING MIN(id) <= -1;",
		},
		{
			"descending with custom bounds and start", identityColumn(25, -5, -100, 50),
			add + " (START WITH 25 INCREMENT BY -5 MINVALUE -100 MAXVALUE 50);",
			sync + "MIN(id), true) FROM items WHERE id >= -100 HAVING MIN(id) <= 25;",
		},
		{
			"descending with maxvalue and start only", identityColumn(25, -1, 0, 50),
			add + " (START WITH 25 INCREMENT BY -1 MAXVALUE 50);",
			sync + "MIN(id), true) FROM items HAVING MIN(id) <= 25;",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			steps := generateColumnIdentityRewrite(&diff.ColumnDiff{New: tt.col}, "public.items.id")
			if len(steps) != 2 {
				t.Fatalf("got %d steps, want 2:\n%s", len(steps), stepsSQL(steps))
			}
			if steps[0].SQL != tt.wantAdd {
				t.Errorf("add step:\ngot  %q\nwant %q", steps[0].SQL, tt.wantAdd)
			}
			if steps[1].SQL != tt.wantSync {
				t.Errorf("sync step:\ngot  %q\nwant %q", steps[1].SQL, tt.wantSync)
			}
		})
	}
}

// TestGenerateColumnIdentityRewritePostgres runs the rewrite against existing
// rows and checks the next generated value.
func TestGenerateColumnIdentityRewritePostgres(t *testing.T) {
	conn, _, _, _, _, _ := testutil.ConnectToPostgres(t, sharedTestPostgres)
	defer conn.Close()
	ctx := context.Background()

	ascending := identityColumn(10, 0, 5, 100)
	ascendingBy2 := identityColumn(10, 2, 5, 100)
	descending := identityColumn(-10, -1, -100, 0)
	descendingBy5 := identityColumn(25, -5, -100, 50)

	tests := []struct {
		name        string
		col         *ir.Column
		existingIDs []int64
		wantNextID  int64
	}{
		{"empty table with minvalue and start", identityColumn(10, 0, 5, 0), nil, 10},
		{"empty table with default descending identity", identityColumn(0, -1, 0, 0), nil, -1},
		{"ascending rows below start keep the start", ascendingBy2, []int64{3}, 10},
		{"ascending rows above start advance by increment", ascendingBy2, []int64{10, 20}, 22},
		{"ascending rows above maxvalue keep the start", ascending, []int64{200}, 10},
		{"ascending rows above maxvalue are ignored", ascending, []int64{50, 200}, 51},
		{"descending rows above start keep the start", descendingBy5, []int64{40}, 25},
		{"descending rows at or below start advance downward", descendingBy5, []int64{25, 15}, 10},
		{"descending rows below minvalue keep the start", descending, []int64{-200}, -10},
		{"descending rows below minvalue are ignored", descending, []int64{-50, -200}, -51},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setup := "DROP SCHEMA IF EXISTS public CASCADE; CREATE SCHEMA public; CREATE TABLE items (id integer NOT NULL, label text);"
			for _, id := range tt.existingIDs {
				setup += fmt.Sprintf(" INSERT INTO items (id) VALUES (%d);", id)
			}
			if _, err := conn.ExecContext(ctx, setup); err != nil {
				t.Fatalf("setup: %v", err)
			}

			for _, step := range generateColumnIdentityRewrite(&diff.ColumnDiff{New: tt.col}, "public.items.id") {
				if _, err := conn.ExecContext(ctx, step.SQL); err != nil {
					t.Fatalf("execute %q: %v", step.SQL, err)
				}
			}

			var gotID int64
			if err := conn.QueryRowContext(ctx, "INSERT INTO items (label) VALUES ('next') RETURNING id;").Scan(&gotID); err != nil {
				t.Fatalf("insert after identity rewrite: %v", err)
			}
			if gotID != tt.wantNextID {
				t.Errorf("next generated id = %d, want %d", gotID, tt.wantNextID)
			}
		})
	}
}
