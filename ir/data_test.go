package ir

import (
	"reflect"
	"strings"
	"testing"

	"github.com/pgplex/pgschema/ir/queries"
	"github.com/stretchr/testify/require"
)

func TestDataConfig_IsDataTable(t *testing.T) {
	tests := []struct {
		name     string
		config   *DataConfig
		table    string
		expected bool
	}{
		{
			name:     "nil config",
			config:   nil,
			table:    "country",
			expected: false,
		},
		{
			name:     "empty list",
			config:   &DataConfig{},
			table:    "country",
			expected: false,
		},
		{
			name:     "exact match",
			config:   &DataConfig{Tables: []string{"country", "tax_rate"}},
			table:    "tax_rate",
			expected: true,
		},
		{
			name:     "no match",
			config:   &DataConfig{Tables: []string{"country", "tax_rate"}},
			table:    "users",
			expected: false,
		},
		{
			name:     "glob match",
			config:   &DataConfig{Tables: []string{"ref_*"}},
			table:    "ref_currency",
			expected: true,
		},
		{
			name:     "glob no match",
			config:   &DataConfig{Tables: []string{"ref_*"}},
			table:    "country",
			expected: false,
		},
		{
			name:     "negation excludes",
			config:   &DataConfig{Tables: []string{"ref_*", "!ref_tmp"}},
			table:    "ref_tmp",
			expected: false,
		},
		{
			name:     "negation leaves other matches",
			config:   &DataConfig{Tables: []string{"ref_*", "!ref_tmp"}},
			table:    "ref_a",
			expected: true,
		},
		{
			name:     "case-sensitive",
			config:   &DataConfig{Tables: []string{"country"}},
			table:    "Country",
			expected: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.config.IsDataTable(tt.table); got != tt.expected {
				t.Errorf("IsDataTable(%q) = %v, want %v", tt.table, got, tt.expected)
			}
		})
	}
}

func TestDataConfig_IgnoresColumn(t *testing.T) {
	tests := []struct {
		name     string
		config   *DataConfig
		table    string
		column   string
		expected bool
	}{
		{
			name:     "nil config",
			config:   nil,
			table:    "tax_rate",
			column:   "updated_at",
			expected: false,
		},
		{
			name:     "empty list",
			config:   &DataConfig{Tables: []string{"tax_rate"}},
			table:    "tax_rate",
			column:   "updated_at",
			expected: false,
		},
		{
			name:     "bare name applies to every table",
			config:   &DataConfig{IgnoreColumns: []string{"updated_at"}},
			table:    "tax_rate",
			column:   "updated_at",
			expected: true,
		},
		{
			name:     "table.column applies to that table",
			config:   &DataConfig{IgnoreColumns: []string{"tax_rate.updated_at"}},
			table:    "tax_rate",
			column:   "updated_at",
			expected: true,
		},
		{
			name:     "table.column does not apply to another table",
			config:   &DataConfig{IgnoreColumns: []string{"country.updated_at"}},
			table:    "tax_rate",
			column:   "updated_at",
			expected: false,
		},
		{
			name:     "other column",
			config:   &DataConfig{IgnoreColumns: []string{"updated_at", "tax_rate.note"}},
			table:    "tax_rate",
			column:   "rate",
			expected: false,
		},
		{
			name:     "one of several entries",
			config:   &DataConfig{IgnoreColumns: []string{"updated_at", "feature_flag.enabled"}},
			table:    "feature_flag",
			column:   "enabled",
			expected: true,
		},
		{
			name:     "column name is case-sensitive",
			config:   &DataConfig{IgnoreColumns: []string{"updated_at"}},
			table:    "tax_rate",
			column:   "Updated_At",
			expected: false,
		},
		{
			name:     "table name is case-sensitive",
			config:   &DataConfig{IgnoreColumns: []string{"tax_rate.updated_at"}},
			table:    "Tax_Rate",
			column:   "updated_at",
			expected: false,
		},
		{
			name:     "table name is not a glob",
			config:   &DataConfig{IgnoreColumns: []string{"tax_*.updated_at"}},
			table:    "tax_rate",
			column:   "updated_at",
			expected: false,
		},
		{
			name:     "column name is not a glob",
			config:   &DataConfig{IgnoreColumns: []string{"updated_*"}},
			table:    "tax_rate",
			column:   "updated_at",
			expected: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.config.IgnoresColumn(tt.table, tt.column); got != tt.expected {
				t.Errorf("IgnoresColumn(%q, %q) = %v, want %v", tt.table, tt.column, got, tt.expected)
			}
		})
	}
}

func TestDataConfig_Validate(t *testing.T) {
	valid := []struct {
		name   string
		config *DataConfig
	}{
		{name: "nil config", config: nil},
		{name: "empty config", config: &DataConfig{}},
		{
			name: "tables and ignore_columns",
			config: &DataConfig{
				Tables:        []string{"country", "tax_rate", "feature_flag", "ref_*", "!ref_tmp"},
				IgnoreColumns: []string{"updated_at", "feature_flag.enabled"},
			},
		},
		{name: "wildcard", config: &DataConfig{Tables: []string{"ref_*"}}},
		{name: "wildcard alone", config: &DataConfig{Tables: []string{"*"}}},
		{name: "negation", config: &DataConfig{Tables: []string{"!ref_tmp"}}},
	}
	for _, tt := range valid {
		t.Run(tt.name, func(t *testing.T) {
			if err := tt.config.Validate(); err != nil {
				t.Errorf("Validate() error = %v, want nil", err)
			}
		})
	}

	// Each error names the key and quotes the offending entry.
	invalid := []struct {
		name    string
		config  *DataConfig
		wantKey string
		entry   string
		// wantText, when set, is wording the error must also carry.
		wantText string
	}{
		{
			name:    "empty tables entry",
			config:  &DataConfig{Tables: []string{"country", ""}},
			wantKey: "tables",
			entry:   `""`,
		},
		{
			name:     "tables entry that is only a negation",
			config:   &DataConfig{Tables: []string{"ref_*", "!"}},
			wantKey:  "tables",
			entry:    `"!"`,
			wantText: "no table name after",
		},
		{
			name:     "tables entry with an unclosed bracket",
			config:   &DataConfig{Tables: []string{"country", "ref_[a"}},
			wantKey:  "tables",
			entry:    `"ref_[a"`,
			wantText: "only wildcard",
		},
		{
			name:     "tables entry with a question mark",
			config:   &DataConfig{Tables: []string{"ref_?"}},
			wantKey:  "tables",
			entry:    `"ref_?"`,
			wantText: "only wildcard",
		},
		{
			name:     "tables entry with a character class",
			config:   &DataConfig{Tables: []string{"ref_[ab]"}},
			wantKey:  "tables",
			entry:    `"ref_[ab]"`,
			wantText: "only wildcard",
		},
		{
			name:     "tables entry with a closing bracket",
			config:   &DataConfig{Tables: []string{"ref_a]"}},
			wantKey:  "tables",
			entry:    `"ref_a]"`,
			wantText: "only wildcard",
		},
		{
			name:     "tables entry with a backslash",
			config:   &DataConfig{Tables: []string{`a\b`}},
			wantKey:  "tables",
			entry:    `"a\\b"`,
			wantText: "only wildcard",
		},
		{
			name:     "negated tables entry with a question mark",
			config:   &DataConfig{Tables: []string{"ref_*", "!ref_?"}},
			wantKey:  "tables",
			entry:    `"!ref_?"`,
			wantText: "only wildcard",
		},
		{
			name:     "blank tables entry",
			config:   &DataConfig{Tables: []string{" "}},
			wantKey:  "tables",
			entry:    `" "`,
			wantText: "whitespace",
		},
		{
			name:     "tables entry with leading whitespace",
			config:   &DataConfig{Tables: []string{" country"}},
			wantKey:  "tables",
			entry:    `" country"`,
			wantText: "whitespace",
		},
		{
			name:     "tables entry with trailing whitespace",
			config:   &DataConfig{Tables: []string{"country\t"}},
			wantKey:  "tables",
			entry:    `"country\t"`,
			wantText: "whitespace",
		},
		{
			name:     "tables entry with whitespace after the negation",
			config:   &DataConfig{Tables: []string{"ref_*", "! ref_tmp"}},
			wantKey:  "tables",
			entry:    `"! ref_tmp"`,
			wantText: "whitespace",
		},
		{
			name:    "qualified tables entry",
			config:  &DataConfig{Tables: []string{"country", "public.tax_rate"}},
			wantKey: "tables",
			entry:   `"public.tax_rate"`,
		},
		{
			name:    "qualified tables entry after negation",
			config:  &DataConfig{Tables: []string{"ref_*", "!public.ref_tmp"}},
			wantKey: "tables",
			entry:   `"!public.ref_tmp"`,
		},
		{
			name:    "empty ignore_columns entry",
			config:  &DataConfig{IgnoreColumns: []string{"updated_at", ""}},
			wantKey: "ignore_columns",
			entry:   `""`,
		},
		{
			name:     "blank ignore_columns entry",
			config:   &DataConfig{IgnoreColumns: []string{" "}},
			wantKey:  "ignore_columns",
			entry:    `" "`,
			wantText: "whitespace",
		},
		{
			name:     "ignore_columns entry with leading whitespace",
			config:   &DataConfig{IgnoreColumns: []string{" updated_at"}},
			wantKey:  "ignore_columns",
			entry:    `" updated_at"`,
			wantText: "whitespace",
		},
		{
			name:     "ignore_columns entry with trailing whitespace",
			config:   &DataConfig{IgnoreColumns: []string{"updated_at "}},
			wantKey:  "ignore_columns",
			entry:    `"updated_at "`,
			wantText: "whitespace",
		},
		{
			name:     "ignore_columns entry with whitespace after the table",
			config:   &DataConfig{IgnoreColumns: []string{"t .c"}},
			wantKey:  "ignore_columns",
			entry:    `"t .c"`,
			wantText: "whitespace",
		},
		{
			name:     "ignore_columns entry with whitespace before the column",
			config:   &DataConfig{IgnoreColumns: []string{"t. c"}},
			wantKey:  "ignore_columns",
			entry:    `"t. c"`,
			wantText: "whitespace",
		},
		{
			name:    "ignore_columns entry with more than one dot",
			config:  &DataConfig{IgnoreColumns: []string{"updated_at", "public.tax_rate.updated_at"}},
			wantKey: "ignore_columns",
			entry:   `"public.tax_rate.updated_at"`,
		},
		{
			name:    "ignore_columns entry that is only a dot",
			config:  &DataConfig{IgnoreColumns: []string{"."}},
			wantKey: "ignore_columns",
			entry:   `"."`,
		},
		{
			name:    "ignore_columns entry with an empty table",
			config:  &DataConfig{IgnoreColumns: []string{".x"}},
			wantKey: "ignore_columns",
			entry:   `".x"`,
		},
		{
			name:    "ignore_columns entry with an empty column",
			config:  &DataConfig{IgnoreColumns: []string{"x."}},
			wantKey: "ignore_columns",
			entry:   `"x."`,
		},
	}
	for _, tt := range invalid {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.config.Validate()
			if err == nil {
				t.Fatal("Validate() should return an error")
			}
			for _, want := range []string{tt.wantKey, tt.entry, tt.wantText} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q should mention %s", err.Error(), want)
				}
			}
		})
	}
}

func TestDataConfig_ExactTables(t *testing.T) {
	tests := []struct {
		name     string
		config   *DataConfig
		expected []string
	}{
		{name: "nil config", config: nil, expected: nil},
		{name: "empty list", config: &DataConfig{}, expected: nil},
		{
			name:     "exact names in order",
			config:   &DataConfig{Tables: []string{"tax_rate", "country", "feature_flag"}},
			expected: []string{"tax_rate", "country", "feature_flag"},
		},
		{
			name:     "wildcards and negations are left out",
			config:   &DataConfig{Tables: []string{"tax_rate", "ref_*", "!ref_tmp", "country", "*"}},
			expected: []string{"tax_rate", "country"},
		},
		{
			name:     "only wildcards and negations",
			config:   &DataConfig{Tables: []string{"ref_*", "!ref_tmp"}},
			expected: nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.config.ExactTables(); !reflect.DeepEqual(got, tt.expected) {
				t.Errorf("ExactTables() = %#v, want %#v", got, tt.expected)
			}
		})
	}
}

// An action letter that pg_constraint has and this code does not know must
// not read as an action that leaves rows alone.
func TestForeignKeyRule(t *testing.T) {
	for letter, want := range map[string]string{"a": "NO ACTION", "r": "RESTRICT", "c": "CASCADE", "n": "SET NULL", "d": "SET DEFAULT"} {
		rule, err := foreignKeyRule(letter)
		require.NoError(t, err)
		require.Equal(t, want, rule)
	}
	for _, letter := range []string{"x", "", "C"} {
		_, err := foreignKeyRule(letter)
		require.ErrorContains(t, err, `unknown foreign key action "`+letter+`"`)
	}

	// The catalog read fails on one, whichever of the two actions has it.
	row := queries.GetIncomingForeignKeyActionsRow{ConstraintName: "visit_country", FromSchema: "app", FromTable: "visit", ToTable: "country", ToColumns: []string{"id"}, DeleteAction: "c", UpdateAction: "a"}
	key, err := incomingForeignKey(row)
	require.NoError(t, err)
	require.Equal(t, &IncomingForeignKey{Name: "visit_country", Schema: "app", Table: "visit", ReferencedTable: "country", ReferencedColumns: []string{"id"}, DeleteRule: "CASCADE", UpdateRule: "NO ACTION"}, key)

	const unknown = `foreign key "visit_country" of table "app"."visit", which references table "country": unknown foreign key action "x"; this version of pgschema cannot tell what it does to rows`
	row.DeleteAction, row.UpdateAction = "x", "a"
	_, err = incomingForeignKey(row)
	require.EqualError(t, err, unknown)
	row.DeleteAction, row.UpdateAction = "c", "x"
	_, err = incomingForeignKey(row)
	require.EqualError(t, err, unknown)
}

// ForeignKeysTo lists every foreign key of the schema to one of its tables,
// whatever its rules, by referencing table and then by name.
func TestSchemaForeignKeysTo(t *testing.T) {
	foreignKey := func(table, name, toSchema, toTable, onDelete, onUpdate string, toColumns ...string) *Constraint {
		constraint := &Constraint{Schema: "app", Table: table, Name: name, Type: ConstraintTypeForeignKey,
			ReferencedSchema: toSchema, ReferencedTable: toTable, DeleteRule: onDelete, UpdateRule: onUpdate}
		for i, column := range toColumns {
			constraint.ReferencedColumns = append(constraint.ReferencedColumns, &ConstraintColumn{Name: column, Position: i + 1})
		}
		return constraint
	}
	schema := &Schema{Name: "app", Tables: map[string]*Table{}}
	for table, constraints := range map[string][]*Constraint{
		"visit": {
			foreignKey("visit", "visit_b", "app", "country", "CASCADE", "NO ACTION", "id"),
			foreignKey("visit", "visit_a", "app", "country", "NO ACTION", "SET NULL", "region", "code"),
			foreignKey("visit", "visit_city", "app", "city", "CASCADE", "CASCADE", "id"),
			foreignKey("visit", "visit_other", "other", "country", "CASCADE", "CASCADE", "id"),
			{Schema: "app", Table: "visit", Name: "visit_pkey", Type: ConstraintTypePrimaryKey},
		},
		"audit":   {foreignKey("audit", "audit_country", "app", "country", "RESTRICT", "SET DEFAULT", "id")},
		"country": {{Schema: "app", Table: "country", Name: "country_pkey", Type: ConstraintTypePrimaryKey}},
	} {
		schema.Tables[table] = &Table{Schema: "app", Name: table, Constraints: map[string]*Constraint{}}
		for _, constraint := range constraints {
			schema.Tables[table].Constraints[constraint.Name] = constraint
		}
	}

	require.Equal(t, []*IncomingForeignKey{
		{Name: "audit_country", Schema: "app", Table: "audit", ReferencedTable: "country", ReferencedColumns: []string{"id"}, DeleteRule: "RESTRICT", UpdateRule: "SET DEFAULT"},
		{Name: "visit_a", Schema: "app", Table: "visit", ReferencedTable: "country", ReferencedColumns: []string{"region", "code"}, DeleteRule: "NO ACTION", UpdateRule: "SET NULL"},
		{Name: "visit_b", Schema: "app", Table: "visit", ReferencedTable: "country", ReferencedColumns: []string{"id"}, DeleteRule: "CASCADE", UpdateRule: "NO ACTION"},
	}, schema.ForeignKeysTo("country"))
	require.Empty(t, schema.ForeignKeysTo("visit"))
}
