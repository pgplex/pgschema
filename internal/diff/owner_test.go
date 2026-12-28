package diff

import (
	"strings"
	"testing"

	"github.com/pgplex/pgschema/ir"
)

func ownerTestIR(schema *ir.Schema) *ir.IR {
	state := ir.NewIR()
	state.Schemas[schema.Name] = schema
	return state
}

func stepSQL(steps []Diff) []string {
	var statements []string
	for _, step := range steps {
		for _, statement := range step.Statements {
			statements = append(statements, step.Type.String()+"/"+step.Operation.String()+": "+statement.SQL)
		}
	}
	return statements
}

func TestAddOwnershipSteps(t *testing.T) {
	step := func(diffType DiffType, operation DiffOperation, source DiffSource, sql ...string) Diff {
		var statements []SQLStatement
		for _, statement := range sql {
			statements = append(statements, SQLStatement{SQL: statement, CanRunInTransaction: true})
		}
		return Diff{Statements: statements, Type: diffType, Operation: operation, Source: source}
	}

	kept := &ir.Table{Schema: "app", Name: "kept", Owner: "app_owner"}
	legacy := &ir.Table{Schema: "app", Name: "legacy", Owner: "deployer"}
	attached := &ir.Sequence{Schema: "app", Name: "legacy_id_seq", OwnedByTable: "legacy", OwnedByColumn: "id"}
	replaced := &ir.Function{Schema: "app", Name: "replaced", Owner: "app_owner"}
	recreated := &ir.Function{Schema: "app", Name: "recreated", Owner: "app_owner",
		Parameters: []*ir.Parameter{{Name: "n", DataType: "integer", Mode: "IN"}}}
	report := &ir.View{Schema: "app", Name: "report", Materialized: true, Owner: "app_owner"}
	added := &ir.Table{Schema: "app", Name: "Added"}
	positive := &ir.Type{Schema: "app", Name: "positive", Kind: ir.TypeKindDomain}

	oldSchema := &ir.Schema{
		Name: "app", Owner: "deployer", DatabaseOwner: "postgres",
		Tables:    map[string]*ir.Table{"kept": kept, "legacy": legacy},
		Sequences: map[string]*ir.Sequence{"legacy_id_seq": attached},
		Functions: map[string]*ir.Function{"replaced()": replaced, "recreated(integer)": recreated},
		Views:     map[string]*ir.View{"report": report},
	}
	newSchema := &ir.Schema{
		Name: "app", Owner: "app_owner",
		Tables:    map[string]*ir.Table{"kept": {Schema: "app", Name: "kept"}, "legacy": {Schema: "app", Name: "legacy"}, "Added": added},
		Sequences: map[string]*ir.Sequence{"legacy_id_seq": {Schema: "app", Name: "legacy_id_seq", OwnedByTable: "legacy", OwnedByColumn: "id"}},
		Functions: map[string]*ir.Function{"replaced()": {Schema: "app", Name: "replaced"}, "recreated(integer)": {Schema: "app", Name: "recreated", Parameters: recreated.Parameters}},
		Views:     map[string]*ir.View{"report": {Schema: "app", Name: "report", Materialized: true}},
		Types:     map[string]*ir.Type{"positive": positive},
	}

	plan := []Diff{
		step(DiffTypeMaterializedView, DiffOperationRecreate, report, "DROP MATERIALIZED VIEW report RESTRICT;"),
		step(DiffTypeFunction, DiffOperationDrop, recreated, "DROP FUNCTION IF EXISTS recreated(integer);"),
		step(DiffTypeDomain, DiffOperationCreate, positive, "CREATE DOMAIN positive AS integer;"),
		step(DiffTypeTable, DiffOperationCreate, added, `CREATE TABLE IF NOT EXISTS "Added" (id integer);`),
		step(DiffTypeTableComment, DiffOperationCreate, added, `COMMENT ON TABLE "Added" IS 'new';`),
		step(DiffTypeFunction, DiffOperationAlter, &functionDiff{Old: replaced, New: newSchema.Functions["replaced()"]}, "CREATE OR REPLACE FUNCTION replaced() RETURNS integer LANGUAGE sql AS $$ SELECT 1 $$;"),
		step(DiffTypeFunction, DiffOperationCreate, newSchema.Functions["recreated(integer)"], "CREATE OR REPLACE FUNCTION recreated(n integer) RETURNS bigint LANGUAGE sql AS $$ SELECT 1 $$;"),
		step(DiffTypeMaterializedView, DiffOperationCreate, newSchema.Views["report"], "CREATE MATERIALIZED VIEW IF NOT EXISTS report AS SELECT 1;"),
	}

	got := stepSQL(addOwnershipSteps(plan, ownerTestIR(oldSchema), ownerTestIR(newSchema), ownerScope{targetSchema: "app"}))
	want := []string{
		// The schema and the existing objects with another owner come first.
		// The attached sequence follows its table; kept, replaced and report
		// already have the owner.
		"schema.owner/alter: ALTER SCHEMA app OWNER TO app_owner;",
		"table.owner/alter: ALTER TABLE legacy OWNER TO app_owner;",
		"materialized_view/recreate: DROP MATERIALIZED VIEW report RESTRICT;",
		"function/drop: DROP FUNCTION IF EXISTS recreated(integer);",
		"domain/create: CREATE DOMAIN positive AS integer;",
		"domain.owner/create: ALTER DOMAIN positive OWNER TO app_owner;",
		`table/create: CREATE TABLE IF NOT EXISTS "Added" (id integer);`,
		`table.owner/create: ALTER TABLE "Added" OWNER TO app_owner;`,
		`table.comment/create: COMMENT ON TABLE "Added" IS 'new';`,
		// CREATE OR REPLACE over an existing function keeps its owner...
		"function/alter: CREATE OR REPLACE FUNCTION replaced() RETURNS integer LANGUAGE sql AS $$ SELECT 1 $$;",
		// ...but not after the function was dropped.
		"function/create: CREATE OR REPLACE FUNCTION recreated(n integer) RETURNS bigint LANGUAGE sql AS $$ SELECT 1 $$;",
		"function.owner/create: ALTER FUNCTION recreated(integer) OWNER TO app_owner;",
		"materialized_view/create: CREATE MATERIALIZED VIEW IF NOT EXISTS report AS SELECT 1;",
		"materialized_view.owner/create: ALTER MATERIALIZED VIEW report OWNER TO app_owner;",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("steps:\n%s\n\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}

	// Without a desired owner the plan is returned as it is.
	newSchema.Owner = ""
	if unmanaged := addOwnershipSteps(plan, ownerTestIR(oldSchema), ownerTestIR(newSchema), ownerScope{targetSchema: "app"}); len(unmanaged) != len(plan) {
		t.Errorf("unmanaged ownership added %d steps", len(unmanaged)-len(plan))
	}
}

// TestSchemaOwnerFollowsDatabase covers a schema owned by pg_database_owner,
// as public is in a new database: it belongs to whoever owns the database.
func TestSchemaOwnerFollowsDatabase(t *testing.T) {
	for _, tt := range []struct {
		name          string
		owner         string
		databaseOwner string
		want          int
	}{
		{name: "database owner is the desired owner", owner: "pg_database_owner", databaseOwner: "app_owner", want: 0},
		{name: "database owner is another role", owner: "pg_database_owner", databaseOwner: "postgres", want: 1},
		{name: "schema already has the owner", owner: "app_owner", databaseOwner: "postgres", want: 0},
		{name: "owners were not read", owner: "", databaseOwner: "", want: 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			oldSchema := &ir.Schema{Name: "public", Owner: tt.owner, DatabaseOwner: tt.databaseOwner}
			newSchema := &ir.Schema{Name: "public", Owner: "app_owner"}
			steps := addOwnershipSteps(nil, ownerTestIR(oldSchema), ownerTestIR(newSchema), ownerScope{targetSchema: "public"})
			if len(steps) != tt.want {
				t.Errorf("got %v, want %d step(s)", stepSQL(steps), tt.want)
			}
		})
	}
}

func TestOwnershipStepTypesRoundTrip(t *testing.T) {
	for diffType := DiffTypeSchemaOwner; diffType <= DiffTypeDomainOwner; diffType++ {
		name := diffType.String()
		if !strings.HasSuffix(name, ".owner") {
			t.Fatalf("type %d is named %q", diffType, name)
		}
		var parsed DiffType
		if err := parsed.UnmarshalJSON([]byte(`"` + name + `"`)); err != nil || parsed != diffType {
			t.Errorf("%q does not round-trip: %v, %v", name, parsed, err)
		}
	}
}

// TestReleasedSequenceOwner covers a sequence the plan releases from its table
// (OWNED BY NONE). While attached it has the table's owner and cannot be given
// another, so its ownership step follows the release, unless the table's own
// ownership step, which takes attached sequences along, comes first.
func TestReleasedSequenceOwner(t *testing.T) {
	for _, tt := range []struct {
		name      string
		keepTable bool
		tableOwns string
		want      []string
	}{
		{
			name: "table is dropped", tableOwns: "deployer",
			want: []string{
				"sequence/alter: ALTER SEQUENCE shared_seq OWNED BY NONE;",
				"sequence.owner/alter: ALTER SEQUENCE shared_seq OWNER TO app_owner;",
			},
		},
		{
			name: "table stays and changes owner first", tableOwns: "deployer", keepTable: true,
			want: []string{
				"table.owner/alter: ALTER TABLE doomed OWNER TO app_owner;",
				"sequence/alter: ALTER SEQUENCE shared_seq OWNED BY NONE;",
			},
		},
		{
			name: "table already has the owner", tableOwns: "app_owner",
			want: []string{"sequence/alter: ALTER SEQUENCE shared_seq OWNED BY NONE;"},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			table := &ir.Table{Schema: "app", Name: "doomed", Owner: tt.tableOwns}
			oldSchema := &ir.Schema{
				Name: "app", Owner: "app_owner",
				Tables:    map[string]*ir.Table{"doomed": table},
				Sequences: map[string]*ir.Sequence{"shared_seq": {Schema: "app", Name: "shared_seq", OwnedByTable: "doomed", OwnedByColumn: "id"}},
			}
			released := &ir.Sequence{Schema: "app", Name: "shared_seq"}
			newSchema := &ir.Schema{
				Name: "app", Owner: "app_owner",
				Tables:    map[string]*ir.Table{},
				Sequences: map[string]*ir.Sequence{"shared_seq": released},
			}
			if tt.keepTable {
				newSchema.Tables["doomed"] = &ir.Table{Schema: "app", Name: "doomed"}
			}
			plan := []Diff{{
				Statements: []SQLStatement{{SQL: "ALTER SEQUENCE shared_seq OWNED BY NONE;"}},
				Type:       DiffTypeSequence, Operation: DiffOperationAlter, Source: released,
			}}
			got := stepSQL(addOwnershipSteps(plan, ownerTestIR(oldSchema), ownerTestIR(newSchema), ownerScope{targetSchema: "app"}))
			if strings.Join(got, "\n") != strings.Join(tt.want, "\n") {
				t.Errorf("steps:\n%s\n\nwant:\n%s", strings.Join(got, "\n"), strings.Join(tt.want, "\n"))
			}
		})
	}
}

// TestRangeTypeOwnerBeforePostgres17 covers the multirange type of a range
// type: ALTER TYPE ... OWNER TO on the range reaches it from PostgreSQL 17, and
// before that it takes a statement of its own.
func TestRangeTypeOwnerBeforePostgres17(t *testing.T) {
	span := &ir.Type{Schema: "app", Name: "span", Kind: ir.TypeKindRange, MultirangeTypeName: "span_multirange", Owner: "deployer"}
	oldSchema := &ir.Schema{Name: "app", Owner: "app_owner", Types: map[string]*ir.Type{"span": span}}
	newSchema := &ir.Schema{Name: "app", Owner: "app_owner", Types: map[string]*ir.Type{
		"span": {Schema: "app", Name: "span", Kind: ir.TypeKindRange, MultirangeTypeName: "span_multirange"},
	}}
	for version, want := range map[int][]string{
		16: {"type.owner/alter: ALTER TYPE span OWNER TO app_owner;", "type.owner/alter: ALTER TYPE span_multirange OWNER TO app_owner;"},
		17: {"type.owner/alter: ALTER TYPE span OWNER TO app_owner;"},
		0:  {"type.owner/alter: ALTER TYPE span OWNER TO app_owner;"},
	} {
		got := stepSQL(addOwnershipSteps(nil, ownerTestIR(oldSchema), ownerTestIR(newSchema), ownerScope{targetSchema: "app", majorVersion: version}))
		if strings.Join(got, "\n") != strings.Join(want, "\n") {
			t.Errorf("PostgreSQL %d:\n%s\n\nwant:\n%s", version, strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
	}
}

// Before PostgreSQL 17 an ALTER TYPE on the range alone leaves the multirange
// with its old owner. It is then the only thing to change.
func TestMultirangeOwnerLeftBehind(t *testing.T) {
	oldSchema := &ir.Schema{Name: "app", Owner: "app_owner", Types: map[string]*ir.Type{
		"span": {Schema: "app", Name: "span", Kind: ir.TypeKindRange, MultirangeTypeName: "span_multirange", Owner: "app_owner", MultirangeOwner: "deployer"},
	}}
	newSchema := &ir.Schema{Name: "app", Owner: "app_owner", Types: map[string]*ir.Type{
		"span": {Schema: "app", Name: "span", Kind: ir.TypeKindRange, MultirangeTypeName: "span_multirange"},
	}}
	for version, want := range map[int][]string{
		16: {"type.owner/alter: ALTER TYPE span_multirange OWNER TO app_owner;"},
		// Later versions refuse the statement
		17: nil,
	} {
		got := stepSQL(addOwnershipSteps(nil, ownerTestIR(oldSchema), ownerTestIR(newSchema), ownerScope{targetSchema: "app", majorVersion: version}))
		if strings.Join(got, "\n") != strings.Join(want, "\n") {
			t.Errorf("PostgreSQL %d:\n%s\n\nwant:\n%s", version, strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
	}
}

// A routine or type that has the name of a built-in keeps its schema: the bare
// name would resolve to pg_catalog, and the statement would then be about the
// built-in (issue #790 for drops).
func TestOwnerOfShadowedNamesKeepsSchema(t *testing.T) {
	objects := func(owner string) *ir.Schema {
		return &ir.Schema{
			Name:  "app",
			Owner: "app_owner",
			Functions: map[string]*ir.Function{
				"lower(text)": {Schema: "app", Name: "lower", IdentityArguments: "text", Owner: owner},
				"other(text)": {Schema: "app", Name: "other", IdentityArguments: "text", Owner: owner},
			},
			Procedures: map[string]*ir.Procedure{
				"abs(integer)": {Schema: "app", Name: "abs", Owner: owner},
			},
			Aggregates: map[string]*ir.Aggregate{
				"sum(integer)": {Schema: "app", Name: "sum", Arguments: "integer", Owner: owner},
			},
			Types: map[string]*ir.Type{
				"text":   {Schema: "app", Name: "text", Kind: ir.TypeKindEnum, Owner: owner},
				"money":  {Schema: "app", Name: "money", Kind: ir.TypeKindDomain, Owner: owner},
				"status": {Schema: "app", Name: "status", Kind: ir.TypeKindEnum, Owner: owner},
			},
		}
	}
	scope := ownerScope{
		targetSchema:      "app",
		shadowedFunctions: map[string]bool{"lower": true, "abs": true, "sum": true},
		shadowedTypes:     map[string]bool{"text": true, "money": true},
	}
	got := stepSQL(addOwnershipSteps(nil, ownerTestIR(objects("deployer")), ownerTestIR(objects("")), scope))
	want := []string{
		"domain.owner/alter: ALTER DOMAIN app.money OWNER TO app_owner;",
		"type.owner/alter: ALTER TYPE status OWNER TO app_owner;",
		"type.owner/alter: ALTER TYPE app.text OWNER TO app_owner;",
		"function.owner/alter: ALTER FUNCTION app.lower(text) OWNER TO app_owner;",
		"function.owner/alter: ALTER FUNCTION other(text) OWNER TO app_owner;",
		"procedure.owner/alter: ALTER PROCEDURE app.abs() OWNER TO app_owner;",
		"aggregate.owner/alter: ALTER AGGREGATE app.sum(integer) OWNER TO app_owner;",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("got:\n%s\n\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestNewOwner(t *testing.T) {
	for _, role := range []string{"app_owner", "App Owner", `odd "quoted" name`, `"`, `a OWNER TO b`, `a" OWNER TO "b`, "user"} {
		sql := "ALTER TABLE \"x OWNER TO y\" OWNER TO " + ir.QuoteIdentifier(role) + ";"
		if got, ok := NewOwner(sql); !ok || got != role {
			t.Errorf("NewOwner(%s) = %q, %v, want %q", sql, got, ok, role)
		}
	}
	for _, sql := range []string{"", ";", `"`, "DROP TABLE x;", `ALTER TABLE "x";`} {
		if got, ok := NewOwner(sql); ok {
			t.Errorf("NewOwner(%s) = %q, want none", sql, got)
		}
	}
}

// The path of the schema's step is written like every other path, so a schema
// name with a dot in it is read back as one name.
func TestSchemaOwnerStepPath(t *testing.T) {
	for _, name := range []string{"app", "sales.eu", `odd"name`} {
		oldIR, newIR := ir.NewIR(), ir.NewIR()
		oldIR.Schemas[name] = &ir.Schema{Name: name, Owner: "deployer"}
		newIR.Schemas[name] = &ir.Schema{Name: name, Owner: "app_owner"}
		steps := GenerateMigration(oldIR, newIR, name)
		if len(steps) != 1 || steps[0].Type != DiffTypeSchemaOwner {
			t.Fatalf("%s: got steps %v, want one schema owner step", name, steps)
		}
		if got := SplitPath(steps[0].Path); len(got) != 1 || got[0] != name {
			t.Errorf("%s: path %s reads back as %q", name, steps[0].Path, got)
		}
	}
}
