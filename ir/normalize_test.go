package ir

import (
	"regexp"
	"strings"
	"testing"
)

func TestStripSchemaPrefixFromBody(t *testing.T) {
	tests := []struct {
		name     string
		body     string
		schema   string
		expected string
	}{
		{
			name:     "empty body",
			body:     "",
			schema:   "public",
			expected: "",
		},
		{
			name:     "empty schema",
			body:     "SELECT * FROM public.users",
			schema:   "",
			expected: "SELECT * FROM public.users",
		},
		{
			name:     "no match",
			body:     "SELECT * FROM users",
			schema:   "public",
			expected: "SELECT * FROM users",
		},
		{
			name:     "simple table reference",
			body:     "SELECT * FROM public.users",
			schema:   "public",
			expected: "SELECT * FROM users",
		},
		{
			name:     "multiple references",
			body:     "INSERT INTO public.users SELECT * FROM public.accounts WHERE public.accounts.id > 0",
			schema:   "public",
			expected: "INSERT INTO users SELECT * FROM accounts WHERE accounts.id > 0",
		},
		{
			name:     "preserves string literal",
			body:     "RETURN 'Table: public.users'",
			schema:   "public",
			expected: "RETURN 'Table: public.users'",
		},
		{
			name:     "preserves escaped quotes in string",
			body:     "RETURN 'it''s public.users here'",
			schema:   "public",
			expected: "RETURN 'it''s public.users here'",
		},
		{
			name:     "strips outside but preserves inside string",
			body:     "SELECT public.users.id, 'public.users' FROM public.users",
			schema:   "public",
			expected: "SELECT users.id, 'public.users' FROM users",
		},
		{
			name:     "does not match partial identifier",
			body:     "SELECT * FROM not_public.users",
			schema:   "public",
			expected: "SELECT * FROM not_public.users",
		},
		{
			name:     "different schema not stripped",
			body:     "SELECT * FROM other_schema.users",
			schema:   "public",
			expected: "SELECT * FROM other_schema.users",
		},
		{
			name:     "type cast with schema",
			body:     "SELECT x::public.my_type FROM public.users",
			schema:   "public",
			expected: "SELECT x::my_type FROM users",
		},
		{
			name:     "start of body",
			body:     "public.users WHERE id = 1",
			schema:   "public",
			expected: "users WHERE id = 1",
		},
		{
			name:     "plpgsql function body",
			body:     "\nBEGIN\n    RETURN (SELECT count(*)::integer FROM public.users);\nEND;\n",
			schema:   "public",
			expected: "\nBEGIN\n    RETURN (SELECT count(*)::integer FROM users);\nEND;\n",
		},
		{
			name:     "identifier with dollar sign",
			body:     "public.user$1(full_name)",
			schema:   "public",
			expected: "user$1(full_name)",
		},
		{
			name:     "dollar-quoted function name in expression",
			body:     "(public.my_func$2(x) + public.other$fn(y))",
			schema:   "public",
			expected: "(my_func$2(x) + other$fn(y))",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := StripSchemaPrefixFromBody(tt.body, tt.schema)
			if result != tt.expected {
				t.Errorf("StripSchemaPrefixFromBody(%q, %q) = %q, want %q", tt.body, tt.schema, result, tt.expected)
			}
		})
	}
}

func TestNormalizeViewStripsSchemaPrefixFromDefinition(t *testing.T) {
	tests := []struct {
		name       string
		schema     string
		definition string
		expected   string
	}{
		{
			name:       "strips same-schema function qualification",
			schema:     "public",
			definition: " SELECT id,\n    created_at\n   FROM categories c\n  WHERE public.nlevel(path) = 8",
			expected:   " SELECT id,\n    created_at\n   FROM categories c\n  WHERE nlevel(path) = 8",
		},
		{
			name:       "preserves cross-schema function qualification",
			schema:     "public",
			definition: " SELECT id\n   FROM t\n  WHERE other_schema.some_func(x) = 1",
			expected:   " SELECT id\n   FROM t\n  WHERE other_schema.some_func(x) = 1",
		},
		{
			name:       "strips same-schema table reference",
			schema:     "public",
			definition: " SELECT id\n   FROM public.categories c\n  WHERE nlevel(path) = 8",
			expected:   " SELECT id\n   FROM categories c\n  WHERE nlevel(path) = 8",
		},
		{
			name:       "no-op when no schema prefix present",
			schema:     "public",
			definition: " SELECT id,\n    created_at\n   FROM categories c\n  WHERE nlevel(path) = 8",
			expected:   " SELECT id,\n    created_at\n   FROM categories c\n  WHERE nlevel(path) = 8",
		},
		{
			name:       "strips multiple occurrences",
			schema:     "myschema",
			definition: " SELECT myschema.func1(x), myschema.func2(y)\n   FROM myschema.tbl",
			expected:   " SELECT func1(x), func2(y)\n   FROM tbl",
		},
		{
			name:       "preserves string literals containing schema prefix",
			schema:     "public",
			definition: " SELECT 'public.data' AS label\n   FROM public.categories",
			expected:   " SELECT 'public.data' AS label\n   FROM categories",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			view := &View{
				Schema:     tt.schema,
				Name:       "test_view",
				Definition: tt.definition,
			}
			normalizeView(view, nil)
			if view.Definition != tt.expected {
				t.Errorf("normalizeView() definition = %q, want %q", view.Definition, tt.expected)
			}
		})
	}
}

func TestSplitColumnNameAndType(t *testing.T) {
	tests := []struct {
		name         string
		colDef       string
		expectedName string
		expectedType string
	}{
		{"simple", "id integer", "id", "integer"},
		{"schema qualified type", "col public.mytype", "col", "public.mytype"},
		{"quoted identifier", `"full name" text`, `"full name"`, "text"},
		{"quoted with schema type", `"my col" public.mytype`, `"my col"`, "public.mytype"},
		{"quoted with escaped quotes", `"it""s" integer`, `"it""s"`, "integer"},
		{"name only", "id", "id", ""},
		{"empty", "", "", ""},
		{"multi-word type", "col character varying", "col", "character varying"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			name, typePart := splitColumnNameAndType(tt.colDef)
			if name != tt.expectedName || typePart != tt.expectedType {
				t.Errorf("splitColumnNameAndType(%q) = (%q, %q), want (%q, %q)",
					tt.colDef, name, typePart, tt.expectedName, tt.expectedType)
			}
		})
	}
}

func TestSplitTableColumns(t *testing.T) {
	tests := []struct {
		name     string
		inner    string
		expected []string
	}{
		{
			name:     "simple columns",
			inner:    "id integer, name varchar",
			expected: []string{"id integer", " name varchar"},
		},
		{
			name:     "numeric with precision and scale",
			inner:    "id integer, amount numeric(10, 2), name varchar",
			expected: []string{"id integer", " amount numeric(10, 2)", " name varchar"},
		},
		{
			name:     "nested parentheses",
			inner:    "id integer, val numeric(10, 2), label character varying(100)",
			expected: []string{"id integer", " val numeric(10, 2)", " label character varying(100)"},
		},
		{
			name:     "quoted identifier with comma",
			inner:    `"a,b" integer, name varchar`,
			expected: []string{`"a,b" integer`, " name varchar"},
		},
		{
			name:     "quoted identifier with parenthesis",
			inner:    `"a(b)" integer, val numeric(10, 2)`,
			expected: []string{`"a(b)" integer`, " val numeric(10, 2)"},
		},
		{
			name:     "single column",
			inner:    "id integer",
			expected: []string{"id integer"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := splitTableColumns(tt.inner)
			if len(result) != len(tt.expected) {
				t.Fatalf("splitTableColumns(%q) returned %d parts, want %d: %v", tt.inner, len(result), len(tt.expected), result)
			}
			for i, part := range result {
				if part != tt.expected[i] {
					t.Errorf("splitTableColumns(%q)[%d] = %q, want %q", tt.inner, i, part, tt.expected[i])
				}
			}
		})
	}
}

func TestStripSchemaFromReturnType(t *testing.T) {
	tests := []struct {
		name       string
		returnType string
		schema     string
		expected   string
	}{
		{
			name:       "empty",
			returnType: "",
			schema:     "public",
			expected:   "",
		},
		{
			name:       "simple type no prefix",
			returnType: "integer",
			schema:     "public",
			expected:   "integer",
		},
		{
			name:       "simple type with prefix",
			returnType: "public.mytype",
			schema:     "public",
			expected:   "mytype",
		},
		{
			name:       "SETOF with prefix",
			returnType: "SETOF public.actor",
			schema:     "public",
			expected:   "SETOF actor",
		},
		{
			name:       "TABLE with custom type prefix",
			returnType: "TABLE(id uuid, name varchar, created_at public.datetimeoffset)",
			schema:     "public",
			expected:   "TABLE(id uuid, name varchar, created_at datetimeoffset)",
		},
		{
			name:       "TABLE with multiple custom type prefixes",
			returnType: "TABLE(id uuid, created_at public.datetimeoffset, updated_at public.datetimeoffset)",
			schema:     "public",
			expected:   "TABLE(id uuid, created_at datetimeoffset, updated_at datetimeoffset)",
		},
		{
			name:       "TABLE with no prefix to strip",
			returnType: "TABLE(id uuid, name varchar)",
			schema:     "public",
			expected:   "TABLE(id uuid, name varchar)",
		},
		{
			name:       "TABLE with numeric precision (commas in parens)",
			returnType: "TABLE(id integer, amount numeric(10, 2), name public.mytype)",
			schema:     "public",
			expected:   "TABLE(id integer, amount numeric(10, 2), name mytype)",
		},
		{
			name:       "array type with prefix",
			returnType: "public.mytype[]",
			schema:     "public",
			expected:   "mytype[]",
		},
		{
			name:       "TABLE with quoted column name",
			returnType: `TABLE("full name" public.mytype, id uuid)`,
			schema:     "public",
			expected:   `TABLE("full name" mytype, id uuid)`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := stripSchemaFromReturnType(tt.returnType, tt.schema, nil)
			if result != tt.expected {
				t.Errorf("stripSchemaFromReturnType(%q, %q) = %q, want %q", tt.returnType, tt.schema, result, tt.expected)
			}
		})
	}
}

func TestNormalizeExpressionParentheses(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{
			name:     "simple expression gets wrapped",
			input:    "tenant_id = 1",
			expected: "(tenant_id = 1)",
		},
		{
			name:     "already parenthesized",
			input:    "(tenant_id = 1)",
			expected: "(tenant_id = 1)",
		},
		{
			name:     "nested function call preserved",
			input:    "(id IN ( SELECT unnest(get_user_assigned_projects()) AS unnest))",
			expected: "(id IN ( SELECT unnest(get_user_assigned_projects()) AS unnest))",
		},
		{
			name:     "simple function call preserved",
			input:    "(has_scope('admin'))",
			expected: "(has_scope('admin'))",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := normalizeExpressionParentheses(tt.input)
			if result != tt.expected {
				t.Errorf("normalizeExpressionParentheses(%q) = %q, want %q", tt.input, result, tt.expected)
			}
		})
	}
}

func TestNormalizePolicyExpression(t *testing.T) {
	tests := []struct {
		name     string
		expr     string
		expected string
	}{
		{
			name:     "nested function call in policy expression",
			expr:     "(id IN ( SELECT unnest(get_user_assigned_projects()) AS unnest))",
			expected: "(id IN ( SELECT unnest(get_user_assigned_projects()) AS unnest))",
		},
		{
			// Schema qualifiers are preserved as rendered: GetRLSPoliciesForSchema sets
			// search_path to the table's schema, so qualifiers only appear for
			// cross-schema references and must survive normalization (issue #427).
			// Table-qualified column references (profiles.id when the schema is also
			// named profiles) must survive too (issue #449).
			name:     "qualified references preserved",
			expr:     "(id IN ( SELECT profiles.id FROM profiles WHERE (profiles.user_id = auth.uid())))",
			expected: "(id IN ( SELECT profiles.id FROM profiles WHERE (profiles.user_id = auth.uid())))",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := normalizePolicyExpression(tt.expr)
			if result != tt.expected {
				t.Errorf("normalizePolicyExpression(%q) = %q, want %q", tt.expr, result, tt.expected)
			}
		})
	}
}

func TestNormalizePrivilegeObjectName(t *testing.T) {
	tests := []struct {
		name       string
		objectName string
		schemaName string
		expected   string
	}{
		{
			name:       "empty object name",
			objectName: "",
			schemaName: "public",
			expected:   "",
		},
		{
			name:       "empty schema name",
			objectName: "f_test(p_items my_input[])",
			schemaName: "",
			expected:   "f_test(p_items my_input[])",
		},
		{
			name:       "no args",
			objectName: "f_test()",
			schemaName: "public",
			expected:   "f_test()",
		},
		{
			name:       "no schema prefix in args",
			objectName: "f_test(p_items my_input[])",
			schemaName: "public",
			expected:   "f_test(p_items my_input[])",
		},
		{
			name:       "temp schema prefix in array type",
			objectName: "f_test(p_items pgschema_tmp_20260326_161823_31f3dbda.my_input[])",
			schemaName: "pgschema_tmp_20260326_161823_31f3dbda",
			expected:   "f_test(p_items my_input[])",
		},
		{
			name:       "public schema prefix",
			objectName: "f_test(p_items public.my_input[])",
			schemaName: "public",
			expected:   "f_test(p_items my_input[])",
		},
		{
			name:       "multiple args with schema prefix",
			objectName: "f_test(a public.my_type, b integer, c public.other_type[])",
			schemaName: "public",
			expected:   "f_test(a my_type, b integer, c other_type[])",
		},
		{
			name:       "no parentheses",
			objectName: "my_table",
			schemaName: "public",
			expected:   "my_table",
		},
		{
			name:       "builtin types unchanged",
			objectName: "calculate_total(quantity integer, unit_price numeric)",
			schemaName: "public",
			expected:   "calculate_total(quantity integer, unit_price numeric)",
		},
		{
			name:       "type with precision in parens",
			objectName: "f_test(a public.my_type, b numeric(10, 2))",
			schemaName: "public",
			expected:   "f_test(a my_type, b numeric(10, 2))",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := normalizePrivilegeObjectName(tt.objectName, tt.schemaName, nil)
			if result != tt.expected {
				t.Errorf("normalizePrivilegeObjectName(%q, %q) = %q, want %q", tt.objectName, tt.schemaName, result, tt.expected)
			}
		})
	}
}

func TestNormalizeCheckClause(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{
			name:     "varchar IN with ::text cast - user form (has extra parens around column)",
			input:    "CHECK ((status)::text = ANY (ARRAY['pending'::character varying, 'shipped'::character varying, 'delivered'::character varying]::text[]))",
			expected: "CHECK (status::text IN ('pending'::character varying, 'shipped'::character varying, 'delivered'::character varying))",
		},
		{
			name:     "varchar IN without explicit cast - user form (no extra parens)",
			input:    "CHECK (status::text = ANY (ARRAY['pending'::character varying, 'shipped'::character varying, 'delivered'::character varying]::text[]))",
			expected: "CHECK (status::text IN ('pending'::character varying, 'shipped'::character varying, 'delivered'::character varying))",
		},
		{
			name:     "varchar IN with double cast - applied form (pgschema-generated SQL stored by PostgreSQL)",
			input:    "CHECK (status::text = ANY (ARRAY['pending'::character varying::text, 'shipped'::character varying::text, 'delivered'::character varying::text]))",
			expected: "CHECK (status::text IN ('pending'::character varying, 'shipped'::character varying, 'delivered'::character varying))",
		},
		{
			name:     "LIKE keeps conditions after the pattern (issue #648)",
			input:    "CHECK (((a IS NULL) OR (((a)::text ~~ 'p-%'::text) AND (b IS NOT NULL))))",
			expected: "CHECK (((a IS NULL) OR ((a::text LIKE 'p-%') AND (b IS NOT NULL))))",
		},
		{
			name:     "simple LIKE",
			input:    "CHECK ((type ~~ 'bb.risk.%'::text))",
			expected: "CHECK ((type LIKE 'bb.risk.%'))",
		},
		{
			name:     "NOT LIKE",
			input:    "CHECK ((name !~~ 'tmp_%'::text))",
			expected: "CHECK ((name NOT LIKE 'tmp_%'))",
		},
		{
			name:     "ILIKE",
			input:    "CHECK ((name ~~* 'abc%'::text))",
			expected: "CHECK ((name ILIKE 'abc%'))",
		},
		{
			name:     "NOT ILIKE with doubled quote in literal",
			input:    "CHECK ((name !~~* 'it''s%'::text))",
			expected: "CHECK ((name NOT ILIKE 'it''s%'))",
		},
		{
			name:     "multiple LIKE operators with trailing condition",
			input:    "CHECK ((((a ~~ 'x%'::text) OR (b !~~ 'y%'::text)) AND (c IS NOT NULL)))",
			expected: "CHECK ((((a LIKE 'x%') OR (b NOT LIKE 'y%')) AND (c IS NOT NULL)))",
		},
		{
			name:     "cast to a type whose name starts with text is left alone",
			input:    "CHECK ((status !~~ 'enabled'::text_status))",
			expected: "CHECK ((status !~~ 'enabled'::text_status))",
		},
		{
			name:     "cast to text array is left alone",
			input:    "CHECK ((value !~~ '{blocked}'::text[]))",
			expected: "CHECK ((value !~~ '{blocked}'::text[]))",
		},
		{
			name:     "cast to a type in a schema named text is left alone",
			input:    "CHECK ((value ~~ 'x'::text.pattern))",
			expected: "CHECK ((value ~~ 'x'::text.pattern))",
		},
		{
			name:     "operator text inside a string literal is left alone",
			input:    "CHECK ((note <> 'a !~~ ''::text'::text))",
			expected: "CHECK ((note <> 'a !~~ ''::text'::text))",
		},
		{
			name:     "operator text inside a quoted identifier is left alone",
			input:    "CHECK ((\"a !~~ 'x'::text\" IS NOT NULL))",
			expected: "CHECK ((\"a !~~ 'x'::text\" IS NOT NULL))",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := normalizeCheckClause(tt.input)
			t.Logf("Input:    %s", tt.input)
			t.Logf("Output:   %s", result)
			t.Logf("Expected: %s", tt.expected)
			if result != tt.expected {
				t.Errorf("normalizeCheckClause() = %v, want %v", result, tt.expected)
			}
		})
	}
}

func TestConvertAnyArrayToIn(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{
			name:     "element-level cast form (round-tripped through catalog)",
			input:    "(status)::text = ANY (ARRAY[('new'::character varying)::text, ('acknowledged'::character varying)::text])",
			expected: "(status)::text IN ('new'::character varying, 'acknowledged'::character varying)",
		},
		{
			name:     "array-level cast form (from natural IN-list DDL)",
			input:    "(status)::text = ANY ((ARRAY['new'::character varying, 'acknowledged'::character varying])::text[])",
			expected: "(status)::text IN ('new'::character varying, 'acknowledged'::character varying)",
		},
		{
			name:     "non-wrapped array with trailing cast",
			input:    "col::text = ANY (ARRAY['a'::character varying]::text[])",
			expected: "col::text IN ('a'::character varying)",
		},
		{
			name:     "enum cast is preserved",
			input:    "status = ANY (ARRAY['active'::public.status_type])",
			expected: "status IN ('active'::public.status_type)",
		},
		{
			name:     "integer array converted to IN, values unchanged",
			input:    "n = ANY (ARRAY[1, 2, 3])",
			expected: "n IN (1, 2, 3)",
		},
		{
			name:     "no ANY marker returns unchanged",
			input:    "status = 'active'",
			expected: "status = 'active'",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if result := convertAnyArrayToIn(tt.input); result != tt.expected {
				t.Errorf("convertAnyArrayToIn(%q) = %q, want %q", tt.input, result, tt.expected)
			}
		})
	}

	// The two equivalent catalog forms must canonicalize to the same string,
	// otherwise plan schedules a perpetual spurious index rebuild (issue #473).
	arrayLevel := convertAnyArrayToIn("(status)::text = ANY ((ARRAY['new'::character varying])::text[])")
	elementLevel := convertAnyArrayToIn("(status)::text = ANY (ARRAY[('new'::character varying)::text])")
	if arrayLevel != elementLevel {
		t.Errorf("equivalent forms did not converge:\n  array-level:   %q\n  element-level: %q", arrayLevel, elementLevel)
	}
}

func TestStripRedundantTextCast(t *testing.T) {
	tests := []struct {
		input    string
		expected string
	}{
		{"('new'::character varying)::text", "'new'::character varying"},
		{"('new'::varchar)::text", "'new'::varchar"},
		{"'new'::character varying::text", "'new'::character varying"},
		{"'new'::character varying", "'new'::character varying"},         // already clean
		{"'active'::public.status_type", "'active'::public.status_type"}, // custom type untouched
		{"42", "42"},
	}

	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			if result := stripRedundantTextCast(tt.input); result != tt.expected {
				t.Errorf("stripRedundantTextCast(%q) = %q, want %q", tt.input, result, tt.expected)
			}
		})
	}
}

func TestSerialSequenceName(t *testing.T) {
	long := strings.Repeat("t", 40)
	tests := []struct {
		table, column, want string
	}{
		{"users", "id", "users_id_seq"},
		// Longer part is trimmed first until the name fits in 63 bytes
		{long, strings.Repeat("c", 30), strings.Repeat("t", 29) + "_" + strings.Repeat("c", 29) + "_seq"},
		{long, "id", strings.Repeat("t", 40) + "_id_seq"},
	}
	for _, tt := range tests {
		if got := SerialSequenceName(tt.table, tt.column); got != tt.want {
			t.Errorf("SerialSequenceName(%q, %q) = %q, want %q", tt.table, tt.column, got, tt.want)
		}
		if len(SerialSequenceName(tt.table, tt.column)) > 63 {
			t.Errorf("SerialSequenceName(%q, %q) exceeds 63 bytes", tt.table, tt.column)
		}
	}
}

func TestNextvalSequenceName(t *testing.T) {
	tests := []struct {
		in, want string
	}{
		{"nextval('users_id_seq'::regclass)", "users_id_seq"},
		{"nextval('public.users_id_seq'::regclass)", "users_id_seq"},
		{`nextval('"MySeq"'::regclass)`, "MySeq"},
		{`nextval('"my schema"."My""Seq"'::regclass)`, `My"Seq`},
		{"nextval('shared_seq'::regclass) + 1", ""},
		{"42", ""},
	}
	for _, tt := range tests {
		if got := nextvalSequenceName(tt.in); got != tt.want {
			t.Errorf("nextvalSequenceName(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestMarkSerialColumns(t *testing.T) {
	def := func(s string) *string { return &s }
	col := func(name, typ, defVal string) *Column {
		return &Column{Name: name, DataType: typ, DefaultValue: def(defVal)}
	}
	schema := &Schema{
		Name: "public",
		Tables: map[string]*Table{
			"users":     {Name: "users", Columns: []*Column{col("id", "integer", "nextval('users_id_seq'::regclass)")}},
			"users_low": {Name: "users_low", PartitionOf: "users", Columns: []*Column{col("id", "integer", "nextval('users_low_id_seq'::regclass)")}},
			"orders":    {Name: "orders", Columns: []*Column{col("id", "integer", "nextval('shared_seq'::regclass)")}},
			"widget":    {Name: "widget", Columns: []*Column{col("id", "integer", "nextval('widget_custom_seq'::regclass)")}},
			"notes":     {Name: "notes", Columns: []*Column{col("id", "text", "nextval('notes_id_seq'::regclass)")}},
		},
		Sequences: map[string]*Sequence{
			"users_id_seq":      {Name: "users_id_seq", OwnedByTable: "users", OwnedByColumn: "id"},
			"users_low_id_seq":  {Name: "users_low_id_seq", OwnedByTable: "users_low", OwnedByColumn: "id"},
			"shared_seq":        {Name: "shared_seq"},
			"widget_custom_seq": {Name: "widget_custom_seq", OwnedByTable: "widget", OwnedByColumn: "id"},
			"notes_id_seq":      {Name: "notes_id_seq", OwnedByTable: "notes", OwnedByColumn: "id"},
		},
	}
	markSerialColumns(schema)

	want := map[string]bool{
		"users":     true,  // owned + default name + nextval default
		"users_low": true,  // the same rule applies to partition-owned sequences
		"orders":    false, // shared, unowned sequence (issue #573)
		"widget":    false, // owned but custom-named
		"notes":     false, // non-integer column
	}
	for table, wantSerial := range want {
		if got := schema.Tables[table].Columns[0].IsSerial; got != wantSerial {
			t.Errorf("%s.id IsSerial = %v, want %v", table, got, wantSerial)
		}
	}
}

// A schema name that needs quoting is rendered by the deparsers in quote_ident
// form; the qualifier must be stripped in that form too, or the current and
// desired states of a generated column expression never compare equal (#591).
func TestStripSchemaPrefixFromBody_QuotedSchema(t *testing.T) {
	cases := []struct {
		body, schema, want string
	}{
		{`"My Schema".calc(a)`, "My Schema", `calc(a)`},
		{`("My Schema".calc(a) + "My Schema"."Other"(b))`, "My Schema", `(calc(a) + "Other"(b))`},
		{`'"My Schema".calc'`, "My Schema", `'"My Schema".calc'`},
		{`"my""s".calc(a)`, `my"s`, `calc(a)`},
		{`public.calc(a)`, "public", `calc(a)`},
		{`other.calc(a)`, "My Schema", `other.calc(a)`},
		{`("public.foo" * 2)`, "public", `("public.foo" * 2)`},                      // a column literally named public.foo
		{`("My Schema".calc("My Schema.x"))`, "My Schema", `(calc("My Schema.x"))`}, // quoted schema token vs quoted column
	}
	for _, c := range cases {
		if got := StripSchemaPrefixFromBody(c.body, c.schema); got != c.want {
			t.Errorf("StripSchemaPrefixFromBody(%q, %q) = %q, want %q", c.body, c.schema, got, c.want)
		}
	}
}

// In a root → partition → sub-partition hierarchy the middle table is both a
// child and a parent. Whatever order the tables are visited in, every
// partition must lose the identity it inherits from the root. (#639)
func TestStripInheritedIdentityNested(t *testing.T) {
	build := func() *Schema {
		identityColumn := func() *Column { return &Column{Name: "id", Identity: &Identity{Generation: "ALWAYS"}} }
		return &Schema{
			Name: "public",
			Tables: map[string]*Table{
				"root":  {Schema: "public", Name: "root", IsPartitioned: true, Columns: []*Column{identityColumn()}},
				"mid":   {Schema: "public", Name: "mid", IsPartitioned: true, PartitionOf: "root", Columns: []*Column{identityColumn()}},
				"leaf":  {Schema: "public", Name: "leaf", PartitionOf: "mid", Columns: []*Column{identityColumn()}},
				"other": {Schema: "public", Name: "other", PartitionOf: "elsewhere", PartitionOfSchema: "other_schema", Columns: []*Column{identityColumn()}},
			},
		}
	}
	// Map iteration order varies between runs; repeat so an order-dependent
	// implementation is caught.
	for i := 0; i < 50; i++ {
		schema := build()
		stripInheritedIdentity(schema)
		if schema.Tables["root"].Columns[0].Identity == nil {
			t.Fatal("root lost its own identity")
		}
		for _, name := range []string{"mid", "leaf"} {
			if schema.Tables[name].Columns[0].Identity != nil {
				t.Fatalf("%s kept the identity inherited from root", name)
			}
		}
		if schema.Tables["other"].Columns[0].Identity == nil {
			t.Fatal("identity stripped although the parent is not visible")
		}
	}
}

func TestNormalizeOperatorSyntax(t *testing.T) {
	shadowed := map[string]bool{"+": true}
	tests := []struct {
		name  string
		input string
		want  string
	}{
		{
			name:  "same-schema operator becomes bare",
			input: "(h OPERATOR(public.->) 'a'::text) AND (h OPERATOR(public.?) 'k'::text)",
			want:  "(h -> 'a'::text) AND (h ? 'k'::text)",
		},
		{
			name:  "shadowed same-schema operator keeps its qualifier",
			input: "(a OPERATOR(public.+) 1) OR (h OPERATOR(public.->) 'a'::text)",
			want:  "(a OPERATOR(public.+) 1) OR (h -> 'a'::text)",
		},
		{
			name:  "operator in another schema keeps its qualifier",
			input: "(h OPERATOR(ext.->) 'a'::text)",
			want:  "(h OPERATOR(ext.->) 'a'::text)",
		},
		{
			name:  "unterminated or non-operator OPERATOR( text is copied through",
			input: "OPERATOR(public.foo) OPERATOR(public.-> xoperator(public.->) operator",
			want:  "OPERATOR(public.foo) OPERATOR(public.-> xoperator(public.->) operator",
		},
		{
			name:  "keyword case and whitespace before the parenthesis",
			input: "(h operator (public.->) 'a'::text) AND (h Operator\t(public.?) 'k'::text)",
			want:  "(h -> 'a'::text) AND (h ? 'k'::text)",
		},
		{
			name:  "quoted text is untouched",
			input: "'OPERATOR(public.->)'::text, \"OPERATOR(public.->)\", 'it''s OPERATOR(public.->)'",
			want:  "'OPERATOR(public.->)'::text, \"OPERATOR(public.->)\", 'it''s OPERATOR(public.->)'",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := normalizeOperatorSyntax(tt.input, "public", shadowed); got != tt.want {
				t.Errorf("normalizeOperatorSyntax(%q) = %q, want %q", tt.input, got, tt.want)
			}
		})
	}

	// The schema is also recognized in quote_ident form, as the deparsers
	// render a schema that needs quoting, while a quoted identifier that merely
	// looks like the construct is copied through.
	if got := normalizeOperatorSyntax(`(h OPERATOR("My Schema".->) 'a'::text) AS "OPERATOR(""My Schema"".->)"`, "My Schema", nil); got != `(h -> 'a'::text) AS "OPERATOR(""My Schema"".->)"` {
		t.Errorf("normalizeOperatorSyntax with quoted schema = %q", got)
	}

	// Deparsed expressions (generated expressions, index expressions, views)
	// and column defaults, including nextval-backed ones, reduce the operator;
	// a shadowed operator keeps its qualifier in both paths (issue #697).
	if got := normalizeDeparsedExpression("(h OPERATOR(public.->) 'a'::text)", "public", shadowed); got != "(h -> 'a'::text)" {
		t.Errorf("normalizeDeparsedExpression left operator syntax: %q", got)
	}
	if got := normalizeDefaultValue(`('"a"=>"1"'::hstore OPERATOR(public.->) 'a')`, "public", shadowed, nil); got != `('"a"=>"1"'::hstore -> 'a')` {
		t.Errorf("normalizeDefaultValue left operator syntax: %q", got)
	}
	if got := normalizeDefaultValue("ARRAY[nextval('s'::regclass)::integer] OPERATOR(public.->) ARRAY[1]", "public", shadowed, nil); got != "ARRAY[nextval('s'::regclass)::integer] -> ARRAY[1]" {
		t.Errorf("normalizeDefaultValue skipped the nextval default: %q", got)
	}
	if got := normalizeDefaultValue("(1 OPERATOR(public.+) 2)", "public", shadowed, nil); got != "(1 OPERATOR(public.+) 2)" {
		t.Errorf("normalizeDefaultValue rewrote a shadowed operator: %q", got)
	}

	// Prefix stripping alone (used to compare raw function bodies) leaves
	// OPERATOR(schema.op) exactly as written: OPERATOR() has its own
	// precedence, and dropping only the schema would leave OPERATOR(op).
	for input, want := range map[string]string{
		"SELECT 2 OPERATOR(public.*) 3 + public.f(4)":   "SELECT 2 OPERATOR(public.*) 3 + f(4)",
		"SELECT 2 operator (public.*) 3 + public.f(4)":  "SELECT 2 operator (public.*) 3 + f(4)",
		"SELECT 2 Operator\t(public.*) 3 + public.f(4)": "SELECT 2 Operator\t(public.*) 3 + f(4)",
		"SELECT xoperator(public.f(4))":                 "SELECT xoperator(f(4))",
	} {
		if got := StripSchemaPrefixFromBody(input, "public"); got != want {
			t.Errorf("StripSchemaPrefixFromBody(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestNormalizeDefaultValueStripsQuotedFunctionQualifier(t *testing.T) {
	// Defaults strip the same-schema qualifier from quoted function names the
	// way view, index and generated expressions already do (issue #697).
	for input, want := range map[string]string{
		`public."MyFunc"()`:         `"MyFunc"()`,
		`public."My ""Func"""(1)`:   `"My ""Func"""(1)`,
		`other."MyFunc"()`:          `other."MyFunc"()`,
		`public.get_status()`:       `get_status()`,
		`'public."MyFunc"()'::text`: `'public."MyFunc"()'`,
	} {
		if got := normalizeDefaultValue(input, "public", nil, nil); got != want {
			t.Errorf("normalizeDefaultValue(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestStripCastQualifiersKeepsShadowedTypes(t *testing.T) {
	shadowedTypes := map[string]bool{"name": true}
	re := regexp.MustCompile(`::public\.`)
	input := "ARRAY['a'::public.name, 'b'::public.status, 'c'::public.\"name\"]"
	want := "ARRAY['a'::public.name, 'b'::status, 'c'::public.\"name\"]"
	if got := StripCastQualifiers(input, re, shadowedTypes, ""); got != want {
		t.Errorf("StripCastQualifiers(%q) = %q, want %q", input, got, want)
	}
	if got := normalizeDefaultValue("'main'::pgschema_tmp_20260101_000000_abcd.name", "public", nil, shadowedTypes); got != "'main'::pgschema_tmp_20260101_000000_abcd.name" {
		t.Errorf("temp-schema cast to a shadowed type was stripped: %q", got)
	}
}

func TestNormalizeDefaultValueTypedNullOfShadowedQuotedType(t *testing.T) {
	shadowedTypes := map[string]bool{"char": true}
	for input, want := range map[string]string{
		`NULL::public."char"`:       `NULL::public."char"`,
		`NULL::"App Data".status`:   `NULL::"App Data".status`,
		`'NULL::"Status"'::text`:    `'NULL::"Status"'`,
		`COALESCE(NULL::text, 'x')`: `COALESCE(NULL, 'x')`,
	} {
		if got := normalizeDefaultValue(input, "public", nil, shadowedTypes); got != want {
			t.Errorf("normalizeDefaultValue(%s) = %q, want %q", input, got, want)
		}
	}
}
