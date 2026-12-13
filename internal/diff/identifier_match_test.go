package diff

import (
	"testing"

	"github.com/pgplex/pgschema/ir"
)

func TestContainsIdentifier(t *testing.T) {
	cases := []struct {
		text, ident string
		want        bool
	}{
		{"SELECT id FROM users", "users", true},
		{"SELECT id FROM public.users", "users", true},
		{"SELECT id FROM public.users", "public.users", true},
		{"SELECT id FROM other.public.users", "public.users", false},
		{`SELECT id FROM "Users"`, "Users", true},
		{`SELECT id FROM "a""b"`, `a"b`, true},
		{`SELECT id FROM "a"b"`, `a"b`, false},
		{`SELECT id FROM "my schema"."a""b"`, `my schema.a"b`, true},
		{"SELECT id FROM foobar", "foo", false},
		{`SELECT "a.b" FROM t`, "a.b", true}, // dotted name is one identifier when quoted
		{"SELECT a.b FROM t", "a.b", true},
		{"SELECT id FROM foo_bar", "foo", false},
		{"SELECT id FROM foo$bar", "foo", false},
		{"SELECT 'users' FROM t", "users", false},  // string literal
		{`SELECT "select" FROM t`, "select", true}, // reserved word is only ever quoted
		{"SELECT a FROM t", "select", false},       // ... so the keyword is not a match
		{`SELECT "Foo" FROM t`, "foo", false},      // quoted identifiers are case-sensitive
		{`SELECT "Foo" FROM t`, "Foo", true},
		{"SELECT foo FROM t", "Foo", false},
		{"SELECT FOO FROM t", "foo", true}, // bare spelling stays case-insensitive
		{"SELECT (row)::users FROM t", "users", true},
		{"", "users", false},
	}
	for _, c := range cases {
		if got := containsIdentifier(c.text, c.ident); got != c.want {
			t.Errorf("containsIdentifier(%q, %q) = %v, want %v", c.text, c.ident, got, c.want)
		}
	}
}

func TestViewDependsOnTable_QuotedNames(t *testing.T) {
	view := &ir.View{Schema: "public", Name: "v", Definition: ` SELECT c FROM "a""b";`}
	if !viewDependsOnTable(view, "public", `a"b`) {
		t.Errorf("expected view to depend on table a\"b")
	}
	qualified := &ir.View{Schema: "public", Name: "v", Definition: ` SELECT c FROM "my schema"."Orders";`}
	if !viewDependsOnTable(qualified, "my schema", "Orders") {
		t.Errorf("expected view to depend on \"my schema\".\"Orders\"")
	}
	if viewDependsOnTable(qualified, "my schema", "Order") {
		t.Errorf("did not expect a prefix match")
	}
}

func TestExprReferencesAnyColumn(t *testing.T) {
	cols := map[string]bool{"b": true, "my col": true, `a"b`: true}
	cases := []struct {
		expr string
		want bool
	}{
		{"(b + 1)", true},
		{"b", true},
		{"(t.b > 0)", true},
		{"(\"my col\" * 2)", true},
		{"(b > 10)", true},
		{"(bb + 1)", false},
		{"(a + 1)", false},
		{"b(a)", false},        // function call, not a column
		{"('b'::text)", false}, // string literal
		{`("a""b" + 1)`, true}, // embedded quote doubled by pg_get_expr
		{`("a"b" + 1)`, false},
		{"(b$x + 1)", false}, // $ is part of the identifier
		{"(x$b + 1)", false},
		{"((a)::b)", false},  // type cast, not a column
		{"(B + 1)", true},    // bare spelling is case-insensitive
		{`("B" + 1)`, false}, // a quoted "B" is a different column
		{"", false},
	}
	for _, c := range cases {
		if got := exprReferencesAnyColumn(c.expr, cols); got != c.want {
			t.Errorf("exprReferencesAnyColumn(%q) = %v, want %v", c.expr, got, c.want)
		}
	}
}

func TestReadsRelation(t *testing.T) {
	cases := []struct {
		text, name string
		want       bool
	}{
		{" SELECT amount AS total\n   FROM z_totals;", "z_totals", true},
		{" SELECT amount\n   FROM public.z_totals;", "z_totals", true},
		{" SELECT a.x\n   FROM t\n     JOIN z_totals a ON true;", "z_totals", true},
		{" SELECT x\n   FROM ONLY z_totals;", "z_totals", true},
		{" SELECT z_totals.amount, t.x\n   FROM t,\n    z_totals;", "z_totals", true},
		{" SELECT x\n   FROM \"Z Totals\";", "Z Totals", true},
		{" SELECT o.id, t.amount\n   FROM orders o,\n    z_totals t;", "z_totals", true},
		{" SELECT o.id\n   FROM orders o,\n    public.z_totals;", "z_totals", true},
		// An output alias or a column sharing the name is not a read.
		{" SELECT sum(amount) AS amount,\n    1 AS a_report\n   FROM orders;", "a_report", false},
		{" SELECT max(report) AS report\n   FROM orders;", "report", false},
		{" SELECT x\n   FROM z_totals_old;", "z_totals", false},
		{" SELECT 'FROM z_totals' AS label;", "z_totals", false},
	}
	for _, c := range cases {
		if got := readsRelation(c.text, "public", c.name); got != c.want {
			t.Errorf("readsRelation(%q, %q) = %v, want %v", c.text, c.name, got, c.want)
		}
	}
}

func TestStripStringLiterals(t *testing.T) {
	cases := []struct{ in, want string }{
		{`SELECT 'read_report(' AS label`, `SELECT '' AS label`},
		{`SELECT 'it''s' AS x`, `SELECT '' AS x`},
		// Apostrophes inside a quoted identifier are part of the name (#750).
		{`"a'b'c"()`, `"a'b'c"()`},
		{`SELECT "a'b"() AS x, 'lit' AS y`, `SELECT "a'b"() AS x, '' AS y`},
		{`SELECT 'say "hi"' AS "we""ird"`, `SELECT '' AS "we""ird"`},
	}
	for _, c := range cases {
		if got := stripStringLiterals(c.in); got != c.want {
			t.Errorf("stripStringLiterals(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}
