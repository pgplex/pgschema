package diff

import (
	"strings"
	"testing"

	"github.com/pgplex/pgschema/ir"
)

// generatedColumnIR builds a one-table IR whose column "doubled" is
// GENERATED ALWAYS AS (expr) STORED, with a plain index on it.
func generatedColumnIR(expr string) *ir.IR {
	table := &ir.Table{
		Schema: "public",
		Name:   "metrics",
		Type:   ir.TableTypeBase,
		Columns: []*ir.Column{
			{Name: "a", Position: 1, DataType: "integer", IsNullable: false},
			{Name: "doubled", Position: 2, DataType: "integer", IsNullable: true,
				IsGenerated: true, GeneratedKind: "s", GeneratedExpr: &expr},
		},
		Constraints: map[string]*ir.Constraint{},
		Indexes: map[string]*ir.Index{
			"metrics_doubled_idx": {
				Schema: "public", Table: "metrics", Name: "metrics_doubled_idx",
				Type: ir.IndexTypeRegular, Method: "btree",
				Columns: []*ir.IndexColumn{{Name: "doubled", Position: 1, Direction: "ASC"}},
			},
		},
	}
	return &ir.IR{
		Schemas: map[string]*ir.Schema{
			"public": {Name: "public", Tables: map[string]*ir.Table{"metrics": table}},
		},
	}
}

func migrationSQL(diffs []Diff) string {
	var b strings.Builder
	for _, d := range diffs {
		for _, s := range d.Statements {
			b.WriteString(s.SQL)
			b.WriteString("\n")
		}
	}
	return b.String()
}

// A generated-column expression change uses SET EXPRESSION AS on PostgreSQL
// 17+ (and when the version is unknown), and re-creates the column together
// with its dependent index on older servers, where that clause does not
// exist (issue #591).
func TestGeneratedExpressionChange_VersionGate(t *testing.T) {
	oldIR := generatedColumnIR("(a * 3)")
	newIR := generatedColumnIR("(a * 2)")

	for _, version := range []int{0, 17, 18} {
		diffs, err := GenerateMigrationForTarget(oldIR, newIR, "public", version)
		if err != nil {
			t.Fatal(err)
		}
		got := migrationSQL(diffs)
		want := "ALTER TABLE metrics ALTER COLUMN doubled SET EXPRESSION AS ((a * 2));\n"
		if got != want {
			t.Errorf("version %d: got\n%s\nwant\n%s", version, got, want)
		}
	}

	for _, version := range []int{14, 16} {
		diffs, err := GenerateMigrationForTarget(oldIR, newIR, "public", version)
		if err != nil {
			t.Fatal(err)
		}
		got := migrationSQL(diffs)
		want := strings.Join([]string{
			"ALTER TABLE metrics DROP COLUMN doubled;",
			"ALTER TABLE metrics ADD COLUMN doubled integer GENERATED ALWAYS AS ((a * 2)) STORED;",
			"DROP INDEX IF EXISTS metrics_doubled_idx;",
			"CREATE INDEX IF NOT EXISTS metrics_doubled_idx ON metrics (doubled);",
			"",
		}, "\n")
		if got != want {
			t.Errorf("version %d: got\n%s\nwant\n%s", version, got, want)
		}
	}
}

func TestAddedPartitionGeneratedExpression_VersionGate(t *testing.T) {
	withPartition := func(expr string, hasGeneratedColumn bool) *ir.IR {
		schema := generatedColumnIR("(a * 2)")
		tables := schema.Schemas["public"].Tables
		parent := tables["metrics"]
		parent.IsPartitioned = true
		child := generatedColumnIR(expr).Schemas["public"].Tables["metrics"]
		child.Name = "metrics_low"
		child.PartitionOf = "metrics"
		child.PartitionBound = "FOR VALUES FROM (0) TO (100)"
		tables[child.Name] = child
		for _, table := range tables {
			table.Indexes = nil
			if !hasGeneratedColumn {
				table.Columns = table.Columns[:1]
			}
		}
		return schema
	}

	oldIR := withPartition("(a * 2)", false)
	newIR := withPartition("(a * 3)", true)
	if _, err := GenerateMigrationForTarget(oldIR, newIR, "public", 16); err == nil || !strings.Contains(err.Error(), "public.metrics_low.doubled") {
		t.Fatalf("expected a PostgreSQL 16 error for metrics_low.doubled, got %v", err)
	}
	diffs, err := GenerateMigrationForTarget(oldIR, newIR, "public", 17)
	if err != nil {
		t.Fatal(err)
	}
	want := "ALTER TABLE metrics ADD COLUMN doubled integer GENERATED ALWAYS AS ((a * 2)) STORED;\n" +
		"ALTER TABLE ONLY metrics_low ALTER COLUMN doubled SET EXPRESSION AS ((a * 3));\n"
	if got := migrationSQL(diffs); got != want {
		t.Errorf("PostgreSQL 17: got\n%s\nwant\n%s", got, want)
	}

	diffs, err = GenerateMigrationForTarget(oldIR, withPartition("(a * 2)", true), "public", 16)
	if err != nil {
		t.Fatal(err)
	}
	want = "ALTER TABLE metrics ADD COLUMN doubled integer GENERATED ALWAYS AS ((a * 2)) STORED;\n"
	if got := migrationSQL(diffs); got != want {
		t.Errorf("PostgreSQL 16 with the parent's expression: got\n%s\nwant\n%s", got, want)
	}
}
