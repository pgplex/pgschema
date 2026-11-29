package diff

import (
	"strings"
	"testing"

	"github.com/pgplex/pgschema/ir"
)

// These tests cover the `dump --qualify-schema` behavior at the SQL-builder level:
// when qualifySchema is true, structural entity names are schema-qualified, even for
// the target schema; when false (the default), the standard "smart qualification"
// omits the target-schema prefix. For type references whose schema the IR preserves
// (columns, domain base types, composite attributes, aggregate state types — #493),
// forced qualification keeps the schema and the default strips it. Function/procedure
// parameter and return types still arrive from the inspector without schema identity
// (it strips them during signature parsing), so for those the flag cannot invent a
// schema and the reference stays bare. The false cases double as the byte-identical
// default-output guardrail for each builder.

func TestQualifySchema_ForeignKeyReference(t *testing.T) {
	fk := &ir.Constraint{
		Name: "fk_user",
		Type: ir.ConstraintTypeForeignKey,
		Columns: []*ir.ConstraintColumn{
			{Name: "user_id", Position: 1},
		},
		ReferencedSchema: "public",
		ReferencedTable:  "users",
		ReferencedColumns: []*ir.ConstraintColumn{
			{Name: "id", Position: 1},
		},
		IsValid: true,
	}

	// Default: the target-schema prefix is omitted on the referenced table.
	if got, want := generateConstraintSQL(fk, "public", false),
		`CONSTRAINT fk_user FOREIGN KEY (user_id) REFERENCES users (id)`; got != want {
		t.Errorf("default: got %q, want %q", got, want)
	}
	// Forced qualification: the referenced table keeps its schema prefix.
	if got, want := generateConstraintSQL(fk, "public", true),
		`CONSTRAINT fk_user FOREIGN KEY (user_id) REFERENCES public.users (id)`; got != want {
		t.Errorf("qualified: got %q, want %q", got, want)
	}
}

func TestQualifySchema_TableAndColumnType(t *testing.T) {
	table := &ir.Table{
		Schema: "public",
		Name:   "account",
		Columns: []*ir.Column{
			{Name: "id", Position: 1, DataType: "integer", IsNullable: false},
			// Post-#493 the inspector preserves the schema of same-schema
			// user-defined type references, so the IR stores them qualified
			// (e.g. public.user_kind). The render seam strips the target-schema
			// prefix in default mode and keeps it under forced qualification.
			{Name: "kind", Position: 2, DataType: "public.user_kind", IsNullable: true},
		},
	}
	empty := map[string]bool{}

	statements, _, _ := generateTableSQL(table, "public", false, empty, empty, empty, nil, nil)
	def := statements[0]
	if !strings.Contains(def, "CREATE TABLE IF NOT EXISTS account (") {
		t.Errorf("default should use the bare table name: %q", def)
	}
	if strings.Contains(def, "public.account") || strings.Contains(def, "public.user_kind") {
		t.Errorf("default should not qualify the target schema: %q", def)
	}
	if !strings.Contains(def, "kind user_kind") {
		t.Errorf("default should strip the target-schema prefix from the type ref: %q", def)
	}

	statements, _, _ = generateTableSQL(table, "public", true, empty, empty, empty, nil, nil)
	qualified := statements[0]
	if !strings.Contains(qualified, "CREATE TABLE IF NOT EXISTS public.account (") {
		t.Errorf("forced qualification should qualify the table name: %q", qualified)
	}
	// #493: forced qualification keeps the schema the IR now carries on the
	// same-schema type reference.
	if !strings.Contains(qualified, "kind public.user_kind") {
		t.Errorf("forced qualification should qualify the same-schema type ref: %q", qualified)
	}
}

func TestStripSchemaPrefixMode_QuotedTargetSchema(t *testing.T) {
	// The inspector qualifies same-schema type references via quote_ident, so a
	// target schema whose name requires quoting arrives as "My Schema".user_kind.
	// Default (smart-qualification) mode must still strip it; forced
	// qualification keeps it. (Regression: previously only the raw, unquoted
	// prefix was stripped, so quoted target schemas leaked into default output.)
	const typeRef = `"My Schema".user_kind`
	if got := stripSchemaPrefixMode(typeRef, "My Schema", false); got != "user_kind" {
		t.Errorf("default should strip quoted target-schema prefix: got %q", got)
	}
	if got := stripSchemaPrefixMode(typeRef, "My Schema", true); got != typeRef {
		t.Errorf("forced qualification should keep the ref: got %q", got)
	}
	// Cast form (e.g. a parameter default) with a quoted schema.
	if got := stripSchemaPrefixMode(`'a'::"My Schema".mood`, "My Schema", false); got != `'a'::mood` {
		t.Errorf("default should strip quoted schema in cast: got %q", got)
	}
	// Lowercase schema (no quoting required) is unaffected.
	if got := stripSchemaPrefixMode("public.user_kind", "public", false); got != "user_kind" {
		t.Errorf("default should strip unquoted prefix: got %q", got)
	}
}

func TestQualifySchema_Type(t *testing.T) {
	typ := &ir.Type{
		Schema:     "public",
		Name:       "status",
		Kind:       ir.TypeKindEnum,
		EnumValues: []string{"active", "inactive"},
	}

	def := generateTypeSQL(typ, "public", false)
	if !strings.Contains(def, "CREATE TYPE status AS ENUM") {
		t.Errorf("default should use the bare type name: %q", def)
	}
	if strings.Contains(def, "public.status") {
		t.Errorf("default should not qualify the target schema: %q", def)
	}

	qualified := generateTypeSQL(typ, "public", true)
	if !strings.Contains(qualified, "CREATE TYPE public.status AS ENUM") {
		t.Errorf("forced qualification should qualify the type name: %q", qualified)
	}
}

func TestQualifySchema_Sequence(t *testing.T) {
	seq := &ir.Sequence{
		Schema:        "public",
		Name:          "users_id_seq",
		StartValue:    1,
		Increment:     1,
		OwnedByTable:  "users",
		OwnedByColumn: "id",
	}

	def := generateSequenceSQL(seq, "public", false, true)
	if strings.Contains(def, "public.users_id_seq") || strings.Contains(def, "public.users") {
		t.Errorf("default should not qualify the target schema: %q", def)
	}

	qualified := generateSequenceSQL(seq, "public", true, true)
	if !strings.Contains(qualified, "public.users_id_seq") {
		t.Errorf("forced qualification should qualify the sequence name: %q", qualified)
	}
	if !strings.Contains(qualified, "OWNED BY public.users") {
		t.Errorf("forced qualification should qualify the OWNED BY table: %q", qualified)
	}
}

func TestQualifySchema_IndexOnTable(t *testing.T) {
	idx := &ir.Index{
		Schema:  "public",
		Table:   "account",
		Name:    "idx_account_kind",
		Type:    ir.IndexTypeRegular,
		Method:  "btree",
		Columns: []*ir.IndexColumn{{Name: "kind", Position: 1}},
	}

	// Default: the CREATE INDEX ... ON reference uses the bare table name.
	def := generateIndexSQLMode(idx, "public", false, false)
	if !strings.Contains(def, " ON account ") {
		t.Errorf("default should use the bare ON-table name: %q", def)
	}
	if strings.Contains(def, "public.account") {
		t.Errorf("default should not qualify the target schema: %q", def)
	}

	// Forced qualification: the ON-table reference keeps its schema prefix.
	qualified := generateIndexSQLMode(idx, "public", false, true)
	if !strings.Contains(qualified, " ON public.account ") {
		t.Errorf("forced qualification should qualify the ON-table name: %q", qualified)
	}
}

func TestQualifySchema_PolicyOnTable(t *testing.T) {
	policy := &ir.RLSPolicy{
		Schema:     "public",
		Table:      "account",
		Name:       "account_isolation",
		Command:    ir.PolicyCommandAll,
		Permissive: true,
		Using:      "(owner = current_user)",
	}

	// Default: the CREATE POLICY ... ON reference uses the bare table name.
	def := generatePolicySQLMode(policy, "public", false)
	if !strings.Contains(def, " ON account ") {
		t.Errorf("default should use the bare ON-table name: %q", def)
	}
	if strings.Contains(def, "public.account") {
		t.Errorf("default should not qualify the target schema: %q", def)
	}

	// Forced qualification: the ON-table reference keeps its schema prefix.
	qualified := generatePolicySQLMode(policy, "public", true)
	if !strings.Contains(qualified, " ON public.account ") {
		t.Errorf("forced qualification should qualify the ON-table name: %q", qualified)
	}
}

func TestQualifySchema_Procedure(t *testing.T) {
	defaultVal := "0"
	proc := &ir.Procedure{
		Schema:   "public",
		Name:     "adjust_balance",
		Language: "plpgsql",
		// Same-schema parameter type references arrive from the inspector
		// (oidvectortypes / pg_get_function_arguments) without schema identity,
		// so the IR stores them bare (#493).
		Parameters: []*ir.Parameter{
			{Name: "amount", DataType: "currency", Mode: "IN", Position: 1, DefaultValue: &defaultVal},
		},
		Definition: "BEGIN END;",
	}

	def := generateProcedureSQL(proc, "public", false, nil)
	if !strings.Contains(def, "CREATE OR REPLACE PROCEDURE adjust_balance") {
		t.Errorf("default should use the bare procedure name: %q", def)
	}
	if strings.Contains(def, "public.adjust_balance") || strings.Contains(def, "public.currency") {
		t.Errorf("default should not qualify the target schema: %q", def)
	}
	if !strings.Contains(def, "amount currency") {
		t.Errorf("default should keep the param type bare: %q", def)
	}

	qualified := generateProcedureSQL(proc, "public", true, nil)
	if !strings.Contains(qualified, "CREATE OR REPLACE PROCEDURE public.adjust_balance") {
		t.Errorf("forced qualification should qualify the procedure name: %q", qualified)
	}
	// #493 limitation: forced qualification cannot *add* a schema to a bare
	// same-schema param type reference, so it stays bare.
	if strings.Contains(qualified, "public.currency") {
		t.Errorf("forced qualification must not invent a schema for a bare param type ref: %q", qualified)
	}
	if !strings.Contains(qualified, "amount currency") {
		t.Errorf("forced qualification should preserve the bare same-schema param type ref: %q", qualified)
	}
	if !strings.Contains(qualified, "DEFAULT 0") {
		t.Errorf("forced qualification should preserve the DEFAULT clause: %q", qualified)
	}
}

func TestQualifySchema_DeferredForeignKeyClause(t *testing.T) {
	fk := &ir.Constraint{
		Name:             "fk_account_owner",
		Type:             ir.ConstraintTypeForeignKey,
		ReferencedSchema: "public",
		ReferencedTable:  "users",
		ReferencedColumns: []*ir.ConstraintColumn{
			{Name: "id", Position: 1},
		},
		IsValid: true,
	}

	// Default: the deferred FK REFERENCES uses the bare referenced-table name.
	if got := generateForeignKeyClauseMode(fk, "public", false, false); !strings.Contains(got, "REFERENCES users (id)") {
		t.Errorf("default should use the bare referenced table: %q", got)
	}
	// Forced qualification: the referenced table keeps its schema prefix.
	if got := generateForeignKeyClauseMode(fk, "public", false, true); !strings.Contains(got, "REFERENCES public.users (id)") {
		t.Errorf("forced qualification should qualify the referenced table: %q", got)
	}
}
