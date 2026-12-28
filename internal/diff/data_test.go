package diff

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"

	"github.com/pgplex/pgschema/ir"
	"github.com/pgplex/pgschema/testutil"
	"github.com/stretchr/testify/require"
)

// dataTestTable builds a table listed under [data]. key names the primary key
// columns; every row has one value per column, "\x00" standing for NULL.
func dataTestTable(name string, columns []*ir.Column, key []string, rows ...[]string) *ir.Table {
	table := &ir.Table{
		Schema:      "public",
		Name:        name,
		Columns:     columns,
		Constraints: map[string]*ir.Constraint{},
		Indexes:     map[string]*ir.Index{},
		DataManaged: true,
		Rows:        []*ir.Row{},
	}
	for i, column := range columns {
		if column.Position == 0 {
			column.Position = i + 1
		}
	}
	if len(key) > 0 {
		primaryKey := &ir.Constraint{Schema: "public", Table: name, Name: name + "_pkey", Type: ir.ConstraintTypePrimaryKey}
		for i, column := range key {
			primaryKey.Columns = append(primaryKey.Columns, &ir.ConstraintColumn{Name: column, Position: i + 1})
		}
		table.Constraints[primaryKey.Name] = primaryKey
	}
	for _, values := range rows {
		row := &ir.Row{}
		for _, value := range values {
			if value == "\x00" {
				row.Values = append(row.Values, nil)
				continue
			}
			row.Values = append(row.Values, &value)
		}
		table.Rows = append(table.Rows, row)
	}
	return table
}

func textColumns(names ...string) []*ir.Column {
	columns := make([]*ir.Column, len(names))
	for i, name := range names {
		columns[i] = &ir.Column{Name: name, DataType: "text", IsNullable: true}
	}
	return columns
}

// dataSQL returns the row statements for one table, one per line.
func dataSQL(t *testing.T, current, desired *ir.Table) []string {
	t.Helper()
	return dataSQLWithTypes(t, current, desired, dataTypes{})
}

// dataSQLWithTypes is dataSQL for tables with columns of user-defined types.
func dataSQLWithTypes(t *testing.T, current, desired *ir.Table, types dataTypes) []string {
	t.Helper()
	tables := func(table *ir.Table) map[string]*ir.Table {
		if table == nil {
			return map[string]*ir.Table{}
		}
		return map[string]*ir.Table{table.Schema + "." + table.Name: table}
	}
	diffs, err := diffTableData(tables(current), tables(desired), types, "public")
	require.NoError(t, err)
	collector := newDiffCollector()
	require.NoError(t, generateDataSQL(diffs, "public", collector))
	var statements []string
	for _, step := range collector.diffs {
		require.Equal(t, DiffTypeTableData, step.Type)
		for _, statement := range step.Statements {
			require.True(t, statement.CanRunInTransaction)
			statements = append(statements, statement.SQL)
		}
	}
	return statements
}

// compositeType builds a composite type of the public schema from pairs of
// attribute name and type.
func compositeType(name string, attributes ...string) *ir.Type {
	typ := &ir.Type{Schema: "public", Name: name, Kind: ir.TypeKindComposite}
	for i := 0; i < len(attributes); i += 2 {
		typ.Columns = append(typ.Columns, &ir.TypeColumn{Name: attributes[i], DataType: attributes[i+1], Position: i/2 + 1})
	}
	return typ
}

// typesByName keys types as the diff does: schema.name.
func typesByName(list ...*ir.Type) map[string]*ir.Type {
	byName := map[string]*ir.Type{}
	for _, typ := range list {
		byName[typ.Schema+"."+typ.Name] = typ
	}
	return byName
}

func TestDisplayKey(t *testing.T) {
	tests := map[string]string{
		"US":                            "US",
		"a" + keySeparator + "b":        "a,b",
		"a,b" + keySeparator + "c":      `"a,b",c`,
		"a" + keySeparator + "b,c":      `a,"b,c"`,
		`say "hi"` + keySeparator + "x": `"say ""hi""",x`,
		"" + keySeparator + "":          ",",
	}
	for key, want := range tests {
		if got := displayKey(key); got != want {
			t.Errorf("displayKey(%q) = %q, want %q", key, got, want)
		}
	}
}

func TestSecondaryUniqueKeysMergesNullSemantics(t *testing.T) {
	table := &ir.Table{
		Constraints: map[string]*ir.Constraint{
			"pk": {Type: ir.ConstraintTypePrimaryKey, Columns: []*ir.ConstraintColumn{{Name: "id"}}},
			"uq": {Type: ir.ConstraintTypeUnique, Columns: []*ir.ConstraintColumn{{Name: "code"}, {Name: "region"}}},
		},
		Indexes: map[string]*ir.Index{
			"idx": {Type: ir.IndexTypeUnique, NullsNotDistinct: true, Columns: []*ir.IndexColumn{{Name: "code"}, {Name: "region"}}},
			"pki": {Type: ir.IndexTypeUnique, Columns: []*ir.IndexColumn{{Name: "id"}}},
		},
	}
	keys := secondaryUniqueKeys(table, []string{"id"})
	if len(keys) != 1 {
		t.Fatalf("got %d keys, want 1 (primary key excluded, duplicates merged): %+v", len(keys), keys)
	}
	if !keys[0].nullsNotDistinct {
		t.Errorf("expected NULLS NOT DISTINCT to win when any definition on the columns requires it")
	}
	if got := strings.Join(keys[0].columns, ","); got != "code,region" {
		t.Errorf("columns = %q, want code,region", got)
	}
}

func TestFormatDataLiteral(t *testing.T) {
	null := "\x00"
	for _, tc := range []struct {
		dataType string
		value    string
		want     string
	}{
		{"text", null, "NULL"},
		{"text", "", "''"},
		{"text", "France", "'France'"},
		{"text", "it's", "'it''s'"},
		{"text", "Côte d'Ivoire", "'Côte d''Ivoire'"},
		{"text", "日本", "'日本'"},
		{"text", `C:\temp`, `E'C:\\temp'`},
		{"text", `it's a \'`, `E'it''s a \\'''`},
		{"text", "two\nlines", "'two\nlines'"},
		// A number in a text column is text.
		{"text", "42", "'42'"},
		{"varchar(10)", "42", "'42'"},
		{"integer", "42", "42"},
		{"integer", "-42", "-42"},
		{"smallint", "7", "7"},
		{"bigint", "-9223372036854775808", "-9223372036854775808"},
		{"numeric", "2.00", "2.00"},
		{"numeric(10,2)", "-0.50", "-0.50"},
		{"numeric", "NaN", "'NaN'"},
		{"numeric", "Infinity", "'Infinity'"},
		{"double precision", "1.5", "1.5"},
		{"double precision", "1e+15", "1e+15"},
		{"double precision", "NaN", "'NaN'"},
		{"double precision", "-Infinity", "'-Infinity'"},
		// Written bare, -0 is the integer 0 with a minus sign: plain zero.
		{"double precision", "-0", "'-0'"},
		{"real", "-0", "'-0'"},
		{"boolean", "true", "true"},
		{"boolean", "false", "false"},
		{"boolean", "t", "true"},
		{"boolean", "f", "false"},
		// Every other type is a string that PostgreSQL reads as the column type.
		{"integer[]", "{1,2}", "'{1,2}'"},
		{"text[]", `{a,"b c",NULL}`, `'{a,"b c",NULL}'`},
		{"text[]", `{"a\\b"}`, `E'{"a\\\\b"}'`},
		{"jsonb", `{"k": "it's"}`, `'{"k": "it''s"}'`},
		{"jsonb", `{"k": "a\"b"}`, `E'{"k": "a\\"b"}'`},
		{"bytea", `\xdead`, `E'\\xdead'`},
		{"timestamptz", "2024-06-01 10:30:00+00", "'2024-06-01 10:30:00+00'"},
		{"date", "2024-06-01", "'2024-06-01'"},
		{"uuid", "a0eebc99-9c0b-4ef8-bb6d-6bb9bd380a11", "'a0eebc99-9c0b-4ef8-bb6d-6bb9bd380a11'"},
		{"status", "active", "'active'"},
		{"public.status", "active", "'active'"},
		// A domain over integer is not known to be one.
		{"positive_int", "5", "'5'"},
		{"money", "$12.50", "'$12.50'"},
	} {
		column := &ir.Column{Name: "c", DataType: tc.dataType}
		var value *string
		if tc.value != null {
			value = &tc.value
		}
		if got := FormatDataLiteral(column, value); got != tc.want {
			t.Errorf("FormatDataLiteral(%s, %q) = %s, want %s", tc.dataType, tc.value, got, tc.want)
		}
	}
}

// Rows are matched by key and columns by name: neither the order of the rows
// nor the position of a column has to be the same in the two states.
func TestDiffTableData_MatchesRowsByKeyAndColumnsByName(t *testing.T) {
	current := dataTestTable("country", textColumns("code", "name", "region"), []string{"code"},
		[]string{"US", "United States", "Americas"},
		[]string{"FR", "France", "Europe"},
		[]string{"XX", "Neutral Zone", "\x00"},
	)
	desired := dataTestTable("country", textColumns("region", "name", "code"), []string{"code"},
		[]string{"Europe", "France", "FR"},
		[]string{"\x00", "Israel", "IL"},
		[]string{"North America", "United States", "US"},
	)
	require.Equal(t, []string{
		"INSERT INTO country (region, name, code) VALUES (NULL, 'Israel', 'IL');",
		"UPDATE country SET region = 'North America' WHERE code = 'US';",
		"DELETE FROM country WHERE code = 'XX';",
	}, dataSQL(t, current, desired))
}

// A column that the plan adds holds, in the rows the table has, what the schema
// change gives it. So it is written for every row, whatever the desired value,
// except where both are known to be NULL: a column without a default.
func TestDiffTableData_AddedColumn(t *testing.T) {
	current := func() *ir.Table {
		return dataTestTable("country", textColumns("code", "name"), []string{"code"},
			[]string{"FR", "France"},
			[]string{"US", "United States"},
		)
	}
	desired := func(change func(region *ir.Column)) *ir.Table {
		table := dataTestTable("country", textColumns("code", "name", "region"), []string{"code"},
			[]string{"FR", "France", "Europe"},
			[]string{"US", "United States", "\x00"},
		)
		if change != nil {
			change(table.Columns[2])
		}
		return table
	}
	both := []string{
		"UPDATE country SET region = 'Europe' WHERE code = 'FR';",
		"UPDATE country SET region = NULL WHERE code = 'US';",
	}
	domainDefault := dataTypes{new: map[string]*ir.Type{
		"public.region": {Schema: "public", Name: "region", Kind: ir.TypeKindDomain, BaseType: "text", Default: "'Unknown'::text"},
		"public.plain":  {Schema: "public", Name: "plain", Kind: ir.TypeKindDomain, BaseType: "text"},
	}}

	// No default: the rows hold NULL, and US wants NULL.
	require.Equal(t, both[:1], dataSQL(t, current(), desired(nil)))
	require.Equal(t, both[:1], dataSQLWithTypes(t, current(), desired(func(region *ir.Column) {
		region.DataType = "public.plain"
	}), domainDefault))

	// A default of the column, or of its domain, is in every row.
	withDefault := "'Unknown'::text"
	require.Equal(t, both, dataSQL(t, current(), desired(func(region *ir.Column) {
		region.DefaultValue = &withDefault
	})))
	require.Equal(t, both, dataSQLWithTypes(t, current(), desired(func(region *ir.Column) {
		region.DataType = "public.region"
	}), domainDefault))
	// An array of the domain has no default.
	require.Equal(t, both[:1], dataSQLWithTypes(t, current(), desired(func(region *ir.Column) {
		region.DataType = "public.region[]"
	}), domainDefault))

	// Where the default cannot be told, every row is written. A type of
	// another schema is not in the IR, and may be a domain with a default.
	require.Equal(t, both, dataSQLWithTypes(t, current(), desired(func(region *ir.Column) {
		region.DataType = "other.region"
	}), domainDefault))
	require.Equal(t, both, dataSQLWithTypes(t, current(), desired(func(region *ir.Column) {
		region.DataType = `"Other Schema"."region.name"`
	}), domainDefault))
	// A type of the schema that is not in the IR is one that an extension
	// owns, and is taken to have no default.
	require.Equal(t, both[:1], dataSQLWithTypes(t, current(), desired(func(region *ir.Column) {
		region.DataType = `public."region.name"`
	}), domainDefault))
	// An INHERITS child takes a column of its parent with the default the
	// parent gives it, whatever default the child ends up with.
	child := desired(nil)
	child.Inherits = []ir.TableRef{{Schema: "public", Name: "place"}}
	require.Equal(t, both, dataSQL(t, current(), child))

	// A column that was generated is not new, and its values were not read:
	// with DROP EXPRESSION the rows keep them.
	wasGenerated := current()
	wasGenerated.Columns = append(wasGenerated.Columns, &ir.Column{Name: "region", DataType: "text", IsNullable: true, IsGenerated: true, Position: 3})
	require.Equal(t, both, dataSQL(t, wasGenerated, desired(nil)))
}

// A column whose type the plan changes is written for every row: what the row
// holds after ALTER COLUMN ... TYPE need not read as it did before, a real 1.1
// is 1.100000023841858 as double precision.
func TestDiffTableData_RetypedColumn(t *testing.T) {
	table := func(change func(columns []*ir.Column)) *ir.Table {
		columns := textColumns("code", "ratio", "name")
		columns[1].DataType = "real"
		if change != nil {
			change(columns)
		}
		return dataTestTable("rate", columns, []string{"code"},
			[]string{"a", "1.1", "A"},
			[]string{"b", "\x00", "B"},
		)
	}
	precision := func(precision, scale int) func(columns []*ir.Column) {
		return func(columns []*ir.Column) {
			columns[1].DataType, columns[1].Precision, columns[1].Scale = "numeric", &precision, &scale
		}
	}
	every := []string{
		"UPDATE rate SET ratio = 1.1 WHERE code = 'a';",
		"UPDATE rate SET ratio = NULL WHERE code = 'b';",
	}

	require.Empty(t, dataSQL(t, table(nil), table(nil)))
	require.Equal(t, every, dataSQL(t, table(nil), table(func(columns []*ir.Column) {
		columns[1].DataType = "double precision"
	})))
	// The modifier is part of the type.
	require.Empty(t, dataSQL(t, table(precision(10, 1)), table(precision(10, 1))))
	require.Equal(t, every, dataSQL(t, table(precision(10, 1)), table(precision(12, 1))))

	// A key column is what the rows are matched by, and is never written.
	length := func(length int) func(columns []*ir.Column) {
		return func(columns []*ir.Column) { columns[0].DataType, columns[0].MaxLength = "varchar", &length }
	}
	require.Empty(t, dataSQL(t, table(length(3)), table(length(5))))
}

// So is a column whose type is one that the plan changes the definition of, in
// a way that changes how its values read. That is a composite type with other
// attributes: the plan has no statement for the other ways two states of a
// type can differ, so the rows hold what they held. (Attributes that would end
// up in another order are an error: TestDiffTableData_CompositeAttributeOrder.)
func TestDiffTableData_ColumnOfChangedType(t *testing.T) {
	composite, types := compositeType, typesByName
	enum := func(labels ...string) *ir.Type {
		return &ir.Type{Schema: "public", Name: "mood", Kind: ir.TypeKindEnum, EnumValues: labels}
	}
	table := func(dataType string) *ir.Table {
		columns := textColumns("id", "value")
		columns[1].DataType = dataType
		return dataTestTable("thing", columns, []string{"id"}, []string{"1", "(1,2)"})
	}
	written := []string{"UPDATE thing SET value = '(1,2)' WHERE id = '1';"}

	for _, tc := range []struct {
		name     string
		dataType string
		old, new []*ir.Type
		want     []string
	}{
		{
			name:     "composite type that gains an attribute",
			dataType: "public.dims",
			old:      []*ir.Type{composite("dims", "w", "integer", "h", "integer")},
			new:      []*ir.Type{composite("dims", "w", "integer", "h", "integer", "d", "integer")},
			want:     written,
		},
		{
			name:     "composite type that loses its last attribute",
			dataType: "public.dims",
			old:      []*ir.Type{composite("dims", "w", "integer", "h", "integer")},
			new:      []*ir.Type{composite("dims", "w", "integer")},
			want:     written,
		},
		{
			// The plan drops h and adds d: (1,2) becomes (1,).
			name:     "composite type with an attribute of another name",
			dataType: "public.dims",
			old:      []*ir.Type{composite("dims", "w", "integer", "h", "integer")},
			new:      []*ir.Type{composite("dims", "w", "integer", "d", "integer")},
			want:     written,
		},
		{
			name:     "composite type with an attribute of another type",
			dataType: "public.dims",
			old:      []*ir.Type{composite("dims", "w", "integer", "h", "real")},
			new:      []*ir.Type{composite("dims", "w", "integer", "h", "double precision")},
			want:     written,
		},
		{
			name:     "composite type that stays as it is",
			dataType: "public.dims",
			old:      []*ir.Type{composite("dims", "w", "integer", "h", "integer")},
			new:      []*ir.Type{composite("dims", "w", "integer", "h", "integer")},
		},
		{
			name:     "array of the composite type",
			dataType: "public.dims[]",
			old:      []*ir.Type{composite("dims", "w", "integer", "h", "integer")},
			new:      []*ir.Type{composite("dims", "w", "integer", "h", "integer", "d", "integer")},
			want:     written,
		},
		{
			name:     "type whose name needs quoting",
			dataType: `public."Odd Type"`,
			old:      []*ir.Type{composite("Odd Type", "w", "integer")},
			new:      []*ir.Type{composite("Odd Type", "w", "integer", "h", "integer")},
			want:     written,
		},
		{
			name:     "composite type with an attribute of a changed type",
			dataType: "public.box",
			old:      []*ir.Type{composite("box", "size", "public.dims[]"), composite("dims", "w", "integer")},
			new:      []*ir.Type{composite("box", "size", "public.dims[]"), composite("dims", "w", "integer", "h", "integer")},
			want:     written,
		},
		{
			name:     "domain over a changed type",
			dataType: "public.size",
			old: []*ir.Type{
				{Schema: "public", Name: "size", Kind: ir.TypeKindDomain, BaseType: "public.dims"},
				composite("dims", "w", "integer"),
			},
			new: []*ir.Type{
				{Schema: "public", Name: "size", Kind: ir.TypeKindDomain, BaseType: "public.dims"},
				composite("dims", "w", "integer", "h", "integer"),
			},
			want: written,
		},
		{
			name:     "range over a changed type",
			dataType: "public.span",
			old: []*ir.Type{
				{Schema: "public", Name: "span", Kind: ir.TypeKindRange, Subtype: "public.dims"},
				composite("dims", "w", "integer"),
			},
			new: []*ir.Type{
				{Schema: "public", Name: "span", Kind: ir.TypeKindRange, Subtype: "public.dims"},
				composite("dims", "w", "integer", "h", "integer"),
			},
			want: written,
		},
		{
			// A range is dropped and created again, which PostgreSQL refuses
			// while a column uses it: the rows stay as they are.
			name:     "range over another subtype",
			dataType: "public.span",
			old:      []*ir.Type{{Schema: "public", Name: "span", Kind: ir.TypeKindRange, Subtype: "real"}},
			new:      []*ir.Type{{Schema: "public", Name: "span", Kind: ir.TypeKindRange, Subtype: "double precision"}},
		},
		{
			// The plan has no statement for it.
			name:     "domain with another base type",
			dataType: "public.size",
			old:      []*ir.Type{{Schema: "public", Name: "size", Kind: ir.TypeKindDomain, BaseType: "real"}},
			new:      []*ir.Type{{Schema: "public", Name: "size", Kind: ir.TypeKindDomain, BaseType: "double precision"}},
		},
		{
			// Its values read as they did.
			name:     "domain with another default, constraint and NOT NULL",
			dataType: "public.size",
			old:      []*ir.Type{{Schema: "public", Name: "size", Kind: ir.TypeKindDomain, BaseType: "text"}},
			new: []*ir.Type{{Schema: "public", Name: "size", Kind: ir.TypeKindDomain, BaseType: "text", Default: "'x'::text", NotNull: true,
				Constraints: []*ir.DomainConstraint{{Name: "size_check", Definition: "CHECK (VALUE <> '')"}}}},
		},
		{
			// Nor for this.
			name:     "type of another kind under the same name",
			dataType: "public.dims",
			old:      []*ir.Type{{Schema: "public", Name: "dims", Kind: ir.TypeKindDomain, BaseType: "text"}},
			new:      []*ir.Type{composite("dims", "w", "integer")},
		},
		{
			// A label keeps its text whatever happens to the others, and the
			// plan only ever adds labels.
			name:     "enum type with labels added, removed and moved",
			dataType: "public.mood",
			old:      []*ir.Type{enum("sad", "ok", "happy")},
			new:      []*ir.Type{enum("happy", "ok", "great")},
		},
		{
			name:     "type that is not of the schema",
			dataType: "other.dims",
			old:      []*ir.Type{composite("dims", "w", "integer")},
			new:      []*ir.Type{composite("dims", "w", "integer", "h", "integer")},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := dataSQLWithTypes(t, table(tc.dataType), table(tc.dataType), dataTypes{old: types(tc.old...), new: types(tc.new...)})
			require.Equal(t, tc.want, got)
		})
	}

	// The text of a key must mean the same row in both states.
	key := func() *ir.Table {
		columns := textColumns("id", "name")
		columns[0].DataType = "public.dims"
		return dataTestTable("thing", columns, []string{"id"}, []string{"(1,2)", "one"})
	}
	_, err := diffTableData(
		map[string]*ir.Table{"public.thing": key()},
		map[string]*ir.Table{"public.thing": key()},
		dataTypes{
			old: types(composite("dims", "w", "integer", "h", "integer")),
			new: types(composite("dims", "w", "integer", "h", "integer", "d", "integer")),
		}, "public",
	)
	require.ErrorContains(t, err, `table "thing": the plan changes the definition of type public.dims, the type of primary key column "id"`)

	// The type is looked up in the schema of the table.
	inApp := func() *ir.Table {
		table := key()
		table.Schema, table.Columns[0].DataType = "app", "app.dims"
		return table
	}
	appTypes := func(attributes ...string) map[string]*ir.Type {
		dims := composite("dims", attributes...)
		dims.Schema = "app"
		return types(dims)
	}
	_, err = diffTableData(
		map[string]*ir.Table{"app.thing": inApp()},
		map[string]*ir.Table{"app.thing": inApp()},
		dataTypes{old: appTypes("w", "integer", "h", "integer"), new: appTypes("w", "integer", "h", "integer", "d", "integer")},
		"public",
	)
	require.ErrorContains(t, err, `the plan changes the definition of type app.dims, the type of primary key column "id"`)

	other := func() *ir.Table {
		table := table("app.dims")
		table.Schema = "app"
		return table
	}
	diffs, err := diffTableData(
		map[string]*ir.Table{"app.thing": other()},
		map[string]*ir.Table{"app.thing": other()},
		dataTypes{old: appTypes("w", "integer"), new: appTypes("w", "integer", "h", "integer")},
		"public",
	)
	require.NoError(t, err)
	require.Len(t, diffs, 1)
	require.Len(t, diffs[0].Updates, 1)
}

// A composite value is written by position: (1,9,2). The plan matches the
// attributes of a type by name and can only append one, so the database can
// end up with them in another order than the schema files. A row of the files
// would then mean something else in the database, and there is no plan.
func TestDiffTableData_CompositeAttributeOrder(t *testing.T) {
	dims := func(attributes ...string) *ir.Type {
		typ := &ir.Type{Schema: "public", Name: "dims", Kind: ir.TypeKindComposite}
		for i, name := range attributes {
			typ.Columns = append(typ.Columns, &ir.TypeColumn{Name: name, DataType: "integer", Position: i + 1})
		}
		return typ
	}
	table := func(dataType string, rows ...[]string) *ir.Table {
		columns := textColumns("id", "value")
		columns[1].DataType = dataType
		return dataTestTable("thing", columns, []string{"id"}, rows...)
	}
	row := []string{"1", "(1,2)"}
	plan := func(current, desired *ir.Table, old, new []*ir.Type) error {
		tables := func(table *ir.Table) map[string]*ir.Table {
			if table == nil {
				return map[string]*ir.Table{}
			}
			return map[string]*ir.Table{"public.thing": table}
		}
		_, err := diffTableData(tables(current), tables(desired), dataTypes{old: typesByName(old...), new: typesByName(new...)}, "public")
		return err
	}
	wrap := func(kind ir.TypeKind, inner string) *ir.Type {
		wrapper := &ir.Type{Schema: "public", Name: "wrap", Kind: kind}
		switch kind {
		case ir.TypeKindDomain:
			wrapper.BaseType = inner
		case ir.TypeKindRange:
			wrapper.Subtype = inner
		case ir.TypeKindComposite:
			wrapper.Columns = []*ir.TypeColumn{{Name: "label", DataType: "text", Position: 1}, {Name: "inner", DataType: inner, Position: 2}}
		}
		return wrapper
	}

	for _, tc := range []struct {
		name     string
		dataType string
		old, new []*ir.Type
		want     string // the two orders, in the schema files and in the database
	}{
		{
			name: "attribute added in the middle",
			old:  []*ir.Type{dims("a", "b")}, new: []*ir.Type{dims("a", "x", "b")},
			want: "(a, x, b) in the schema files and (a, b, x) in the database",
		},
		{
			name: "attributes in another order",
			old:  []*ir.Type{dims("a", "b")}, new: []*ir.Type{dims("b", "a")},
			want: "(b, a) in the schema files and (a, b) in the database",
		},
		{
			// The plan drops a and adds z, at the end.
			name: "first attribute under another name",
			old:  []*ir.Type{dims("a", "b")}, new: []*ir.Type{dims("z", "b")},
			want: "(z, b) in the schema files and (b, z) in the database",
		},
		{
			name: "one dropped, and the rest in another order",
			old:  []*ir.Type{dims("a", "b", "c")}, new: []*ir.Type{dims("c", "a")},
			want: "(c, a) in the schema files and (a, c) in the database",
		},
		{
			name:     "in an array",
			dataType: "public.dims[]",
			old:      []*ir.Type{dims("a", "b")}, new: []*ir.Type{dims("a", "x", "b")},
			want: "(a, x, b) in the schema files and (a, b, x) in the database",
		},
		{
			name:     "in a domain",
			dataType: "public.wrap",
			old:      []*ir.Type{dims("a", "b"), wrap(ir.TypeKindDomain, "public.dims")},
			new:      []*ir.Type{dims("b", "a"), wrap(ir.TypeKindDomain, "public.dims")},
			want:     "(b, a) in the schema files and (a, b) in the database",
		},
		{
			name:     "in a range",
			dataType: "public.wrap",
			old:      []*ir.Type{dims("a", "b"), wrap(ir.TypeKindRange, "public.dims")},
			new:      []*ir.Type{dims("b", "a"), wrap(ir.TypeKindRange, "public.dims")},
			want:     "(b, a) in the schema files and (a, b) in the database",
		},
		{
			name:     "in a composite type",
			dataType: "public.wrap",
			old:      []*ir.Type{dims("a", "b"), wrap(ir.TypeKindComposite, "public.dims[]")},
			new:      []*ir.Type{dims("b", "a"), wrap(ir.TypeKindComposite, "public.dims[]")},
			want:     "(b, a) in the schema files and (a, b) in the database",
		},
		{
			// The wrapping type is created by this plan, around a type that
			// is not.
			name:     "in a type that is new",
			dataType: "public.wrap",
			old:      []*ir.Type{dims("a", "b")},
			new:      []*ir.Type{dims("b", "a"), wrap(ir.TypeKindDomain, "public.dims")},
			want:     "(b, a) in the schema files and (a, b) in the database",
		},
		// Orders that the plan reaches.
		{name: "type that is new", new: []*ir.Type{dims("b", "a")}},
		{name: "attribute added at the end", old: []*ir.Type{dims("a", "b")}, new: []*ir.Type{dims("a", "b", "x")}},
		{name: "attribute dropped", old: []*ir.Type{dims("a", "b", "c")}, new: []*ir.Type{dims("a", "c")}},
		{name: "last attribute under another name", old: []*ir.Type{dims("a", "b")}, new: []*ir.Type{dims("a", "z")}},
		{name: "type as it was", old: []*ir.Type{dims("a", "b")}, new: []*ir.Type{dims("a", "b")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dataType := tc.dataType
			if dataType == "" {
				dataType = "public.dims"
			}
			for name, states := range map[string][2]*ir.Table{
				// The rows read the same in both states: no statement is
				// needed, and the row of the database is the wrong one.
				"no row change": {table(dataType, row), table(dataType, row)},
				"only inserts":  {table(dataType), table(dataType, row)},
				"new table":     {nil, table(dataType, row)},
			} {
				err := plan(states[0], states[1], tc.old, tc.new)
				if tc.want == "" {
					require.NoError(t, err, name)
					continue
				}
				require.ErrorContains(t, err, `table "thing": column "value" holds values of composite type "dims", whose attributes are `+tc.want+` once this plan has run`, name)
				require.ErrorContains(t, err, "new ones last", name)
			}
		})
	}

	// Only the columns whose values are read and written count.
	old, new := []*ir.Type{dims("a", "b")}, []*ir.Type{dims("b", "a")}
	ignored := table("public.dims", row)
	ignored.IgnoredDataColumns = []string{"value"}
	ignored.Rows = []*ir.Row{{Values: ignored.Rows[0].Values[:1]}}
	require.NoError(t, plan(ignored, ignored, old, new))
	generated := table("public.dims", row)
	generated.Columns[1].IsGenerated = true
	generated.Rows = []*ir.Row{{Values: generated.Rows[0].Values[:1]}}
	require.NoError(t, plan(generated, generated, old, new))
	unlisted := table("public.dims", row)
	unlisted.DataManaged, unlisted.Rows = false, nil
	require.NoError(t, plan(unlisted, unlisted, old, new))
}

// The types of the managed schema are found under both spellings of a schema
// whose name needs quoting.
func TestDiffTableData_TypeInSchemaThatNeedsQuoting(t *testing.T) {
	table := func(dataType string) *ir.Table {
		columns := textColumns("id", "value")
		columns[1].DataType = dataType
		table := dataTestTable("thing", columns, []string{"id"}, []string{"1", "(1,2)"})
		table.Schema = "My Schema"
		return table
	}
	dims := func(attributes ...string) map[string]*ir.Type {
		typ := compositeType("dims", attributes...)
		typ.Schema = "My Schema"
		return typesByName(typ)
	}
	types := dataTypes{old: dims("w", "integer"), new: dims("w", "integer", "h", "integer")}
	for _, desired := range []string{`My Schema.dims`, `"My Schema".dims`, `My Schema.dims[]`, `"My Schema".dims[]`} {
		diffs, err := diffTableData(
			map[string]*ir.Table{"My Schema.thing": table(desired)},
			map[string]*ir.Table{"My Schema.thing": table(desired)},
			types, "My Schema",
		)
		require.NoError(t, err, desired)
		require.Len(t, diffs, 1, desired)
		require.Len(t, diffs[0].Updates, 1, desired)
	}
}

// A column that only the current state has, or that the desired state no
// longer reads (generated, or ignored), is in no statement.
func TestDiffTableData_ColumnOnlyInCurrentState(t *testing.T) {
	current := dataTestTable("country", textColumns("code", "name", "legacy", "slug"), []string{"code"},
		[]string{"FR", "France", "x", "fr"},
		[]string{"US", "USA", "y", "us"},
	)
	columns := textColumns("code", "name", "slug", "updated_at")
	columns[2].IsGenerated = true
	desired := dataTestTable("country", columns, []string{"code"},
		[]string{"FR", "France"},
		[]string{"IL", "Israel"},
		[]string{"US", "United States"},
	)
	desired.IgnoredDataColumns = []string{"updated_at"}
	require.Equal(t, []string{
		"INSERT INTO country (code, name) VALUES ('IL', 'Israel');",
		"UPDATE country SET name = 'United States' WHERE code = 'US';",
	}, dataSQL(t, current, desired))
}

// Every row of a table that is new is inserted; a table that the plan drops,
// or that is not listed, gets no row statement.
func TestDiffTableData_TablesInOneState(t *testing.T) {
	country := dataTestTable("country", textColumns("code", "name"), []string{"code"},
		[]string{"FR", "France"},
		[]string{"US", "United States"},
	)
	require.Equal(t, []string{
		"INSERT INTO country (code, name) VALUES ('FR', 'France');",
		"INSERT INTO country (code, name) VALUES ('US', 'United States');",
	}, dataSQL(t, nil, country))
	require.Empty(t, dataSQL(t, country, nil))

	unlisted := dataTestTable("country", textColumns("code", "name"), []string{"code"})
	unlisted.DataManaged, unlisted.Rows = false, nil
	require.Empty(t, dataSQL(t, country, unlisted))
}

// An identity column that is GENERATED ALWAYS takes a value only with
// OVERRIDING SYSTEM VALUE.
func TestDiffTableData_IdentityAlways(t *testing.T) {
	columns := textColumns("id", "name")
	columns[0].DataType = "integer"
	columns[0].Identity = &ir.Identity{Generation: "ALWAYS"}
	desired := dataTestTable("color", columns, []string{"id"}, []string{"1", "red"})
	require.Equal(t, []string{
		"INSERT INTO color (id, name) OVERRIDING SYSTEM VALUE VALUES (1, 'red');",
	}, dataSQL(t, nil, desired))

	// An INSERT may give a BY DEFAULT identity column its value as it is.
	columns[0].Identity.Generation = "BY DEFAULT"
	require.Equal(t, []string{"INSERT INTO color (id, name) VALUES (1, 'red');"}, dataSQL(t, nil, desired))
	columns[0].Identity.Generation = "ALWAYS"

	// Left alone when the column is not written.
	desired.Rows = []*ir.Row{{Values: desired.Rows[0].Values[1:]}}
	desired.Constraints = map[string]*ir.Constraint{
		"color_pkey": {Type: ir.ConstraintTypePrimaryKey, Columns: []*ir.ConstraintColumn{{Name: "name", Position: 1}}},
	}
	desired.IgnoredDataColumns = []string{"id"}
	require.Equal(t, []string{"INSERT INTO color (name) VALUES ('red');"}, dataSQL(t, nil, desired))
}

// A delete runs before the inserts and updates only when one of them takes a
// secondary unique value of the deleted row. Every case deletes the row with
// id 2 and inserts the one with id 20.
func TestDiffTableData_EarlyDeletes(t *testing.T) {
	const null = "\x00"
	unique := func(nullsNotDistinct bool, columns ...string) *ir.Constraint {
		constraint := &ir.Constraint{Type: ir.ConstraintTypeUnique, NullsNotDistinct: nullsNotDistinct}
		for i, column := range columns {
			constraint.Columns = append(constraint.Columns, &ir.ConstraintColumn{Name: column, Position: i + 1})
		}
		return constraint
	}
	early := []string{"DELETE", "INSERT"}
	late := []string{"INSERT", "DELETE"}

	for _, tc := range []struct {
		name           string
		currentColumns []string // desiredColumns when nil
		desiredColumns []string
		generated      string // a desired column that is generated
		unique         []*ir.Constraint
		expression     []string // columns of a unique expression index
		current        []string
		desired        []string
		want           []string
	}{
		{
			name:           "the unique value is taken",
			desiredColumns: []string{"id", "code"},
			unique:         []*ir.Constraint{unique(false, "code")},
			current:        []string{"2", "US"},
			desired:        []string{"20", "US"},
			want:           early,
		},
		{
			name:           "another unique value",
			desiredColumns: []string{"id", "code"},
			unique:         []*ir.Constraint{unique(false, "code")},
			current:        []string{"2", "US"},
			desired:        []string{"20", "UK"},
			want:           late,
		},
		{
			// Two rows with a NULL in a unique key do not collide.
			name:           "NULL in the key",
			desiredColumns: []string{"id", "code", "region"},
			unique:         []*ir.Constraint{unique(false, "code", "region")},
			current:        []string{"2", "US", null},
			desired:        []string{"20", "US", null},
			want:           late,
		},
		{
			name:           "NULL in the key, NULLS NOT DISTINCT",
			desiredColumns: []string{"id", "code", "region"},
			unique:         []*ir.Constraint{unique(true, "code", "region")},
			current:        []string{"2", "US", null},
			desired:        []string{"20", "US", null},
			want:           early,
		},
		{
			name:           "NULL in another part of the key, NULLS NOT DISTINCT",
			desiredColumns: []string{"id", "code", "region"},
			unique:         []*ir.Constraint{unique(true, "code", "region")},
			current:        []string{"2", null, "a"},
			desired:        []string{"20", "a", null},
			want:           late,
		},
		{
			name:           "NULL and the empty string, NULLS NOT DISTINCT",
			desiredColumns: []string{"id", "code", "region"},
			unique:         []*ir.Constraint{unique(true, "code", "region")},
			current:        []string{"2", "US", null},
			desired:        []string{"20", "US", ""},
			want:           late,
		},
		{
			// However NULL is told from a value, no value may read as NULL.
			name:           "NULL and the text n, NULLS NOT DISTINCT",
			desiredColumns: []string{"id", "code", "region"},
			unique:         []*ir.Constraint{unique(true, "code", "region")},
			current:        []string{"2", "US", null},
			desired:        []string{"20", "US", "n"},
			want:           late,
		},
		{
			name:           "NULL and the text v, NULLS NOT DISTINCT",
			desiredColumns: []string{"id", "code", "region"},
			unique:         []*ir.Constraint{unique(true, "code", "region")},
			current:        []string{"2", "US", "v"},
			desired:        []string{"20", "US", null},
			want:           late,
		},
		{
			// What the index holds is the value of an expression, which is
			// not known here: the column it is over says nothing.
			name:           "unique expression index",
			desiredColumns: []string{"id", "code"},
			expression:     []string{"code"},
			current:        []string{"2", "US"},
			desired:        []string{"20", "US"},
			want:           late,
		},
		{
			// The deleted row has no value in a column the plan adds. Its
			// first value is the one of the new row in that column.
			name:           "unique column that the current table does not have",
			currentColumns: []string{"id"},
			desiredColumns: []string{"id", "code"},
			unique:         []*ir.Constraint{unique(false, "code")},
			current:        []string{"2"},
			desired:        []string{"20", "2"},
			want:           late,
		},
		{
			// The values of a generated column are not read. The first value
			// of the new row is the one of the deleted row in that column.
			name:           "unique column that is generated in the desired table",
			currentColumns: []string{"id", "code"},
			desiredColumns: []string{"id", "code"},
			generated:      "code",
			unique:         []*ir.Constraint{unique(false, "code")},
			current:        []string{"2", "20"},
			desired:        []string{"20"},
			want:           late,
		},
		{
			// The keys are looked at in the order of their columns: "added"
			// cannot be compared, and "code" still is.
			name:           "a unique key that cannot be compared, and one that can",
			currentColumns: []string{"id", "code"},
			desiredColumns: []string{"id", "added", "code"},
			unique:         []*ir.Constraint{unique(false, "added"), unique(false, "code")},
			current:        []string{"2", "US"},
			desired:        []string{"20", "x", "US"},
			want:           early,
		},
		{
			name:           "the second of two unique keys",
			desiredColumns: []string{"id", "alpha", "code"},
			unique:         []*ir.Constraint{unique(false, "alpha"), unique(false, "code")},
			current:        []string{"2", "a", "US"},
			desired:        []string{"20", "b", "US"},
			want:           early,
		},
		{
			// The unique column is the third of the current table and the
			// second of the desired one.
			name:           "unique column at another position",
			currentColumns: []string{"id", "dropped", "code"},
			desiredColumns: []string{"id", "code"},
			unique:         []*ir.Constraint{unique(false, "code")},
			current:        []string{"2", "zz", "US"},
			desired:        []string{"20", "US"},
			want:           early,
		},
		{
			name:           "unique column at another position, another value",
			currentColumns: []string{"id", "dropped", "code"},
			desiredColumns: []string{"id", "code"},
			unique:         []*ir.Constraint{unique(false, "code")},
			current:        []string{"2", "US", "UK"},
			desired:        []string{"20", "US"},
			want:           late,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			currentColumns := tc.currentColumns
			if currentColumns == nil {
				currentColumns = tc.desiredColumns
			}
			current := dataTestTable("country", textColumns(currentColumns...), []string{"id"}, tc.current)
			desired := dataTestTable("country", textColumns(tc.desiredColumns...), []string{"id"}, tc.desired)
			for _, column := range desired.Columns {
				column.IsGenerated = column.Name == tc.generated
			}
			for i, constraint := range tc.unique {
				desired.Constraints[fmt.Sprintf("country_key%d", i)] = constraint
			}
			if tc.expression != nil {
				index := &ir.Index{Type: ir.IndexTypeUnique, IsExpression: true}
				for i, column := range tc.expression {
					index.Columns = append(index.Columns, &ir.IndexColumn{Name: column, Position: i + 1})
				}
				desired.Indexes["country_expression_idx"] = index
			}

			var got []string
			for _, statement := range dataSQL(t, current, desired) {
				verb, _, _ := strings.Cut(statement, " ")
				got = append(got, verb)
			}
			require.Equal(t, tc.want, got)
		})
	}
}

// The literal of a key in WHERE is the one of the key column's type, wherever
// the column is in the table.
func TestDiffTableData_WhereUsesTheTypeOfTheKeyColumn(t *testing.T) {
	integerKey := func(rows ...[]string) *ir.Table {
		columns := textColumns("label", "id")
		columns[1].DataType = "integer"
		return dataTestTable("item", columns, []string{"id"}, rows...)
	}
	require.Equal(t, []string{
		"UPDATE item SET label = 'two' WHERE id = 2;",
		"DELETE FROM item WHERE id = 3;",
	}, dataSQL(t,
		integerKey([]string{"b", "2"}, []string{"c", "3"}),
		integerKey([]string{"two", "2"}),
	))

	// A text key that reads as a number, after an integer column.
	textKey := func(rows ...[]string) *ir.Table {
		columns := textColumns("position", "code")
		columns[0].DataType = "integer"
		return dataTestTable("item", columns, []string{"code"}, rows...)
	}
	require.Equal(t, []string{
		"UPDATE item SET position = 2 WHERE code = '007';",
		"DELETE FROM item WHERE code = '010';",
	}, dataSQL(t,
		textKey([]string{"1", "007"}, []string{"3", "010"}),
		textKey([]string{"2", "007"}),
	))
}

// A table that is managed elsewhere is not created by the plan, and its rows
// are not planned either, whatever [data] selects.
func TestDiffTableData_ExternalTable(t *testing.T) {
	desired := dataTestTable("country", textColumns("code", "name"), []string{"code"}, []string{"FR", "France"})
	desired.IsExternal = true
	require.Empty(t, dataSQL(t, nil, desired))

	current := dataTestTable("country", textColumns("code", "name"), []string{"code"}, []string{"US", "United States"})
	current.IsExternal = true
	require.Empty(t, dataSQL(t, current, desired))
}

// PostgreSQL lets an INSERT give an always-identity column a value, with
// OVERRIDING SYSTEM VALUE, and lets no UPDATE do it. A row change that needs
// such an UPDATE is an error when the plan is made, not when it is applied.
func TestDiffTableData_IdentityAlwaysColumnCannotBeUpdated(t *testing.T) {
	columns := func() []*ir.Column {
		columns := textColumns("code", "position")
		columns[1].DataType = "integer"
		columns[1].Identity = &ir.Identity{Generation: "ALWAYS"}
		return columns
	}
	tables := func(table *ir.Table) map[string]*ir.Table {
		return map[string]*ir.Table{"public." + table.Name: table}
	}
	const want = `table "country": column "position" is GENERATED ALWAYS AS IDENTITY, which an UPDATE cannot set, and the row with primary key (FR) needs 7 there`

	desired := dataTestTable("country", columns(), []string{"code"}, []string{"FR", "7"}, []string{"NZ", "2"})

	// A value that differs.
	current := dataTestTable("country", columns(), []string{"code"}, []string{"FR", "1"}, []string{"NZ", "2"})
	_, err := diffTableData(tables(current), tables(desired), dataTypes{}, "public")
	require.ErrorContains(t, err, want)
	require.ErrorContains(t, err, "ignore_columns")

	// A column the plan adds: PostgreSQL numbers the rows the table has.
	current = dataTestTable("country", textColumns("code"), []string{"code"}, []string{"FR"}, []string{"NZ"})
	_, err = diffTableData(tables(current), tables(desired), dataTypes{}, "public")
	require.ErrorContains(t, err, want)

	// Rows that are inserted or deleted, and rows that keep their value.
	current = dataTestTable("country", columns(), []string{"code"}, []string{"NZ", "2"}, []string{"XX", "9"})
	require.Equal(t, []string{
		"INSERT INTO country (code, position) OVERRIDING SYSTEM VALUE VALUES ('FR', 7);",
		"DELETE FROM country WHERE code = 'XX';",
	}, dataSQL(t, current, desired))

	// A column that the plan retypes is written for every row, but an integer
	// reads the same under every integer type, and this one cannot be written.
	bigint := columns()
	bigint[1].DataType = "bigint"
	desired = dataTestTable("country", bigint, []string{"code"}, []string{"FR", "1"})
	current = dataTestTable("country", columns(), []string{"code"}, []string{"FR", "1"})
	require.Empty(t, dataSQL(t, current, desired))

	// GENERATED BY DEFAULT takes an UPDATE.
	byDefault := columns()
	byDefault[1].Identity.Generation = "BY DEFAULT"
	desired = dataTestTable("country", byDefault, []string{"code"}, []string{"FR", "7"})
	current = dataTestTable("country", columns(), []string{"code"}, []string{"FR", "1"})
	require.Equal(t, []string{"UPDATE country SET position = 7 WHERE code = 'FR';"}, dataSQL(t, current, desired))
}

// What plan rejects before the diff is an error here too, never a guess.
func TestDiffTableData_RejectsWhatItCannotCompare(t *testing.T) {
	newTable := func(change func(table *ir.Table)) *ir.Table {
		table := dataTestTable("country", textColumns("code", "name"), []string{"code"},
			[]string{"FR", "France"},
			[]string{"US", "United States"},
		)
		if change != nil {
			change(table)
		}
		return table
	}
	for _, tc := range []struct {
		name    string
		current func(table *ir.Table)
		desired func(table *ir.Table)
		want    string
	}{
		{
			name:    "current rows were not read",
			current: func(table *ir.Table) { table.Rows = nil },
			want:    `table "country": the rows in the database were not read`,
		},
		{
			name:    "current table is not listed",
			current: func(table *ir.Table) { table.DataManaged, table.Rows = false, nil },
			want:    `table "country": the rows in the database were not read`,
		},
		{
			name:    "current table has no primary key",
			current: func(table *ir.Table) { table.Constraints = map[string]*ir.Constraint{} },
			want:    `table "country" has no primary key in the database`,
		},
		{
			name:    "current table is a partition",
			current: func(table *ir.Table) { table.PartitionOf = "region" },
			want:    `table "country" is a partition in the database`,
		},
		{
			name:    "current table is partitioned",
			current: func(table *ir.Table) { table.IsPartitioned = true },
			want:    `table "country" is partitioned in the database`,
		},
		{
			name: "current table has INHERITS children",
			current: func(table *ir.Table) {
				table.AllInheritanceChildren = []ir.TableDependency{{Schema: "public", Name: "old_country"}}
			},
			want: `table "country" has INHERITS children in the database`,
		},
		{
			name: "primary key columns differ",
			current: func(table *ir.Table) {
				table.Constraints["country_pkey"].Columns = []*ir.ConstraintColumn{{Name: "name", Position: 1}}
			},
			want: `table "country": the primary key is (name) in the database and (code) in the schema files`,
		},
		{
			name:    "primary key type differs",
			current: func(table *ir.Table) { table.Columns[0].DataType = "integer" },
			want:    `table "country": primary key column "code" has type integer in the database and text in the schema files`,
		},
		{
			name:    "desired table is a partition",
			desired: func(table *ir.Table) { table.PartitionOf = "region" },
			want:    `table "country" is a partition in the schema files`,
		},
		{
			name:    "desired table is partitioned",
			desired: func(table *ir.Table) { table.IsPartitioned = true },
			want:    `table "country" is partitioned in the schema files`,
		},
		{
			name: "desired table has INHERITS children",
			desired: func(table *ir.Table) {
				table.AllInheritanceChildren = []ir.TableDependency{{Schema: "public", Name: "old_country"}}
			},
			want: `table "country" has INHERITS children in the schema files`,
		},
		{
			name:    "desired rows were not read",
			desired: func(table *ir.Table) { table.Rows = nil },
			want:    `table "country": the rows in the schema files were not read`,
		},
		{
			name:    "desired table has no primary key",
			desired: func(table *ir.Table) { table.Constraints = map[string]*ir.Constraint{} },
			want:    `table "country" has no primary key in the schema files`,
		},
		{
			name:    "desired key column is not a data column",
			desired: func(table *ir.Table) { table.Columns[0].IsGenerated = true },
			want:    `table "country": primary key column "code" is generated or ignored in the schema files`,
		},
		{
			name:    "row does not match the columns",
			desired: func(table *ir.Table) { table.Rows[1].Values = table.Rows[1].Values[:1] },
			want:    `table "country": a row in the schema files has 1 values for 2 columns`,
		},
		{
			name:    "two rows with one key",
			current: func(table *ir.Table) { table.Rows[1].Values[0] = table.Rows[0].Values[0] },
			want:    `table "country": two rows in the database have the primary key (FR)`,
		},
		{
			name:    "NULL in a key",
			desired: func(table *ir.Table) { table.Rows[1].Values[0] = nil },
			want:    `table "country": a row in the schema files has NULL in primary key column "code"`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			current, desired := newTable(tc.current), newTable(tc.desired)
			_, err := diffTableData(
				map[string]*ir.Table{"public.country": current},
				map[string]*ir.Table{"public.country": desired},
				dataTypes{}, "public",
			)
			require.ErrorContains(t, err, tc.want)
		})
	}
}

// The entry point of plan returns the error. The one without an error result,
// which only tests call, cannot go on without the rows either.
func TestGenerateMigration_ReportsRowsItCannotCompare(t *testing.T) {
	desired := dataTestTable("country", textColumns("code", "name"), []string{"code"}, []string{"FR", "France"})
	current := dataTestTable("country", textColumns("code", "name"), []string{"code"})
	current.Rows = nil

	_, err := GenerateMigrationForTarget(dataTestIR(current), dataTestIR(desired), "public", 0)
	require.ErrorContains(t, err, `table "country": the rows in the database were not read`)

	require.PanicsWithError(t, err.Error(), func() {
		GenerateMigration(dataTestIR(current), dataTestIR(desired), "public")
	})
}

// A key type of the managed schema is spelled with the schema quoted in an
// inspected database and unquoted in the desired state of plan.
func TestDiffTableData_SameKeyTypeSpelledTwoWays(t *testing.T) {
	newTable := func(dataType string) *ir.Table {
		table := dataTestTable("label", textColumns("status", "name"), []string{"status"}, []string{"active", "Active"})
		table.Schema = "My Schema"
		table.Columns[0].DataType = dataType
		return table
	}
	current, desired := newTable(`"My Schema".status`), newTable(`My Schema.status`)
	diffs, err := diffTableData(
		map[string]*ir.Table{"My Schema.label": current},
		map[string]*ir.Table{"My Schema.label": desired},
		dataTypes{}, "My Schema",
	)
	require.NoError(t, err)
	require.Empty(t, diffs)

	// Nor is the type of another column taken for one that the plan changes:
	// the row would be written for it.
	current.Columns[1].DataType, desired.Columns[1].DataType = `"My Schema".title`, `My Schema.title`
	diffs, err = diffTableData(
		map[string]*ir.Table{"My Schema.label": current},
		map[string]*ir.Table{"My Schema.label": desired},
		dataTypes{}, "My Schema",
	)
	require.NoError(t, err)
	require.Empty(t, diffs)
}

func dataTestIR(tables ...*ir.Table) *ir.IR {
	schemaIR := ir.NewIR()
	for _, table := range tables {
		schemaIR.GetOrCreateSchema(table.Schema).SetTable(table.Name, table)
	}
	return schemaIR
}

// A dump is not a plan: until dump writes rows itself, it has none.
func TestGenerateDump_HasNoRowStatements(t *testing.T) {
	country := dataTestTable("country", textColumns("code", "name"), []string{"code"}, []string{"FR", "France"})
	diffs, err := GenerateDump(dataTestIR(country), "public", false)
	require.NoError(t, err)
	for _, step := range diffs {
		require.NotEqual(t, DiffTypeTableData, step.Type)
	}
}

// Without [data] the diff does not look at rows.
func TestDiffTableData_NothingListed(t *testing.T) {
	table := dataTestTable("country", textColumns("code", "name"), nil)
	table.DataManaged, table.Rows = false, nil
	diffs, err := diffTableData(map[string]*ir.Table{"public.country": table}, map[string]*ir.Table{"public.country": table}, dataTypes{}, "public")
	require.NoError(t, err)
	require.Empty(t, diffs)
}

const literalRoundTripSchema = `
CREATE TYPE mood AS ENUM ('happy', 'it''s complicated', 'back\slash');
CREATE DOMAIN percent AS numeric(5,2) CHECK (VALUE BETWEEN 0 AND 100);
CREATE TYPE pair AS (label text, amount numeric);
CREATE TABLE literal (
    id integer PRIMARY KEY,
    t text,
    vc varchar(20),
    ch char(5),
    si smallint,
    bi bigint,
    num numeric,
    num2 numeric(10,2),
    r real,
    d double precision,
    b boolean,
    dt date,
    ts timestamp,
    tstz timestamptz,
    tm time,
    tmtz timetz,
    iv interval,
    u uuid,
    by bytea,
    j json,
    jb jsonb,
    ia integer[],
    ta text[],
    tsa timestamptz[],
    m mood,
    ma mood[],
    p percent,
    c pair,
    ip inet,
    rng int4range,
    tsr tstzrange,
    bits bit varying(8),
    x xml,
    pt point
);
`

// One INSERT for each row: in a VALUES list of several rows a literal takes its
// type from the other rows first, and '-0' would be read as numeric.
const literalRoundTripRows = `
INSERT INTO literal VALUES
    (1, 'plain', 'vc', 'ch', 1, 1, 1, 1.5, 1.5, 1.5, true,
     '2024-06-01', '2024-06-01 10:30:00', '2024-06-01 12:30:00+02', '10:30:00', '10:30:00+02', '1 year 2 mons 3 days 04:05:06',
     'a0eebc99-9c0b-4ef8-bb6d-6bb9bd380a11', '\x00ff', '{"k": 1}', '{"k": [1, 2]}',
     '{1,2,NULL}', '{a,"b c",NULL,"NULL"}', '{"2024-06-01 12:30:00+02"}',
     'happy', '{happy}', 12.5, '(a,1)', '10.0.0.1/8', '[1,5)', '[2024-01-01 00:00:00+00,2024-02-01 00:00:00+00)', B'101', '<a>1</a>', '(1,2)');
INSERT INTO literal VALUES
    (2, 'it''s', 'Côte d''Ivoire', '日本', -32768, -9223372036854775808, 'NaN', -0.50, '-0', '-0', false,
     '0001-01-01 BC', 'infinity', '-infinity', '23:59:59.999999', '00:00:00-12', '-1 year -2 mons +3 days -04:05:06',
     '00000000-0000-0000-0000-000000000000', '\x', '{"q": "it''s"}', '{"q": "a\"b\\c"}',
     '{}', '{"a\\b","it''s","x,y","{z}",""}', '{}',
     'it''s complicated', '{"it''s complicated","back\\slash"}', 0, '("a,b ""c"" \\d",)', '::1', 'empty', '(,)', B'', 'it''s <b/> text', '(-0,1e+300)');
INSERT INTO literal VALUES
    (3, 'C:\temp\x', E'tab\there', '', 32767, 9223372036854775807, 123456789012345678901234567890.123456789, 0, 'NaN', 'Infinity', NULL,
     '9999-12-31', '2024-02-29 23:59:59.999999', '1970-01-01 00:00:00+00', '00:00:00', '24:00:00+00', '-00:00:00.000001',
     NULL, '\x5c27', 'null', 'null',
     '{{1,2},{3,4}}', '{{a,b},{c,d}}', NULL,
     'back\slash', NULL, 100, '(,)', '192.168.0.1', '(,)', 'empty', B'11111111', '', '(0,0)');
INSERT INTO literal VALUES
    (4, '', NULL, NULL, 0, 0, 0, 0, 1e-45, 5e-324, NULL,
     NULL, NULL, NULL, NULL, NULL, '-1 day +02:03:04',
     NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL);
INSERT INTO literal VALUES
    (5, E'two\nlines; and a semicolon -- and a comment', '$1 $$ $tag$', NULL, NULL, NULL, 'Infinity', NULL, 3.4028235e+38, 1.7976931348623157e+308, NULL,
     NULL, NULL, NULL, NULL, NULL, '1 mon -1 days',
     NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL);
`

// The statements written for a row put back the value that was read, in a
// session whose settings read a date, a time, an interval or a backslash in
// another way than the session that read the rows.
func TestDataLiterals_RoundTrip(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}
	config := &ir.DataConfig{Tables: []string{"literal"}}
	source := testutil.ParseSQLToIRWithData(t, sharedTestPostgres, literalRoundTripSchema+literalRoundTripRows, "public", "", config)
	sourceTable := source.Schemas["public"].Tables["literal"]
	require.Len(t, sourceTable.Rows, 5)

	// From an empty table every row is an INSERT.
	empty := testutil.ParseSQLToIRWithData(t, sharedTestPostgres, literalRoundTripSchema, "public", "", config)
	inserts, err := GenerateMigrationForTarget(empty, source, "public", 0)
	require.NoError(t, err)
	require.Len(t, inserts, 5)

	// From rows that differ in every column, every row is an UPDATE of all of
	// them: rows 1 to 5 hold what rows 5 to 1 should.
	shifted := "UPDATE literal SET id = -id; UPDATE literal SET id = 6 + id;"
	other := testutil.ParseSQLToIRWithData(t, sharedTestPostgres, literalRoundTripSchema+literalRoundTripRows+shifted, "public", "", config)
	updates, err := GenerateMigrationForTarget(other, source, "public", 0)
	require.NoError(t, err)
	require.Len(t, updates, 4, "row 3 keeps its values")
	for _, step := range updates {
		require.Equal(t, DiffOperationAlter, step.Operation)
	}

	conn, _, _, _, _, _ := testutil.ConnectToPostgres(t, sharedTestPostgres)
	defer conn.Close()
	ctx := context.Background()
	session, err := conn.Conn(ctx)
	require.NoError(t, err)
	defer session.Close()

	exec := func(statement string) {
		t.Helper()
		_, err := session.ExecContext(ctx, statement)
		require.NoError(t, err, statement)
	}
	// Settings as far from those the rows were read under as they go. The
	// table is the one the last ParseSQLToIRWithData left, with shifted rows.
	exec(`SET search_path TO public`)
	exec(`SET TimeZone = 'Asia/Kolkata'`)
	exec(`SET DateStyle = 'SQL, DMY'`)
	exec(`SET IntervalStyle = 'sql_standard'`)
	exec(`SET bytea_output = 'escape'`)
	exec(`SET extra_float_digits = 0`)
	// PostgreSQL 19 has no other value for it than on.
	var conforming string
	if err := session.QueryRowContext(ctx, `SELECT set_config('standard_conforming_strings', 'off', false)`).Scan(&conforming); err != nil {
		t.Logf("standard_conforming_strings stays on: %v", err)
	}

	rowsOf := func() [][]sql.NullString {
		t.Helper()
		inspector := ir.NewInspector(conn, nil)
		inspector.DataConfig = config
		inspected, err := inspector.BuildIR(ctx, "public")
		require.NoError(t, err)
		var rows [][]sql.NullString
		for _, row := range inspected.Schemas["public"].Tables["literal"].Rows {
			values := make([]sql.NullString, len(row.Values))
			for i, value := range row.Values {
				if value != nil {
					values[i] = sql.NullString{String: *value, Valid: true}
				}
			}
			rows = append(rows, values)
		}
		return rows
	}
	want := func() [][]sql.NullString {
		var rows [][]sql.NullString
		for _, row := range sourceTable.Rows {
			values := make([]sql.NullString, len(row.Values))
			for i, value := range row.Values {
				if value != nil {
					values[i] = sql.NullString{String: *value, Valid: true}
				}
			}
			rows = append(rows, values)
		}
		return rows
	}()

	require.NotEqual(t, want, rowsOf())
	exec(buildSQLFromSteps(updates))
	require.Equal(t, want, rowsOf(), "after the UPDATE statements")

	exec(`DELETE FROM literal`)
	exec(buildSQLFromSteps(inserts))
	require.Equal(t, want, rowsOf(), "after the INSERT statements")
}

// DataChanges says, for each table with a row change, what a foreign key that
// references the table can react to: that a row is deleted, and which columns
// an UPDATE can change. A generated column is computed again with every
// UPDATE of its row, so it counts once the table has any update, in whichever
// state the column is generated.
func TestDataChanges(t *testing.T) {
	generated := func(name string) *ir.Column {
		expression := "lower(name)"
		return &ir.Column{Name: name, DataType: "text", IsNullable: true, IsGenerated: true, GeneratedExpr: &expression}
	}
	withSlug := func(slug string, rows ...[]string) *ir.Table {
		return dataTestTable("country", append(textColumns("code", "name", "region"), generated(slug)), []string{"code"}, rows...)
	}
	table := func(name string, rows ...[]string) *ir.Table {
		return dataTestTable(name, textColumns("code", "name", "region"), []string{"code"}, rows...)
	}

	current := dataTestIR(
		withSlug("old_slug", []string{"AU", "Australia", "Oceania"}, []string{"NZ", "New Zealand", "Oceania"}, []string{"FJ", "Fiji", "Oceania"}),
		table("city", []string{"SYD", "Sydney", "NSW"}),
		table("color", []string{"r", "red", "warm"}, []string{"b", "blue", "cold"}),
		table("unit", []string{"m", "metre", "SI"}, []string{"ft", "foot", "imperial"}),
		table("same", []string{"a", "A", "x"}),
		withSlugNamed("shape", []string{"sq", "square", "flat"}, []string{"cu", "cube", "solid"}),
	)
	desired := dataTestIR(
		// AU and FJ are updated, NZ is deleted, FR is inserted.
		withSlug("slug", []string{"AU", "Commonwealth of Australia", "Oceania"}, []string{"FJ", "Fiji", "Pacific"}, []string{"FR", "France", "Europe"}),
		table("city", []string{"SYD", "Sydney", "NSW"}, []string{"MEL", "Melbourne", "VIC"}),
		// One row is updated, in two columns.
		table("color", []string{"r", "crimson", "hot"}, []string{"b", "blue", "cold"}),
		table("unit", []string{"m", "metre", "SI"}),
		table("same", []string{"a", "A", "x"}),
		withSlugNamed("shape", []string{"sq", "square", "flat"}),
		// A table without rows to manage has no row change.
		func() *ir.Table {
			added := table("added")
			added.DataManaged, added.Rows = false, nil
			return added
		}(),
	)

	diffs, err := GenerateMigrationForTarget(current, desired, "public", 0)
	require.NoError(t, err)
	want := func(name string, deletes bool, updates ...string) DataChange {
		table, _ := current.Schemas["public"].GetTable(name)
		var columns []string
		for _, column := range table.DataColumns() {
			columns = append(columns, column.Name)
		}
		return DataChange{Table: name, KeyCount: 1, Columns: columns, Digest: ir.RowDigest(table.Rows, nil), Deletes: deletes, UpdatedColumns: updates}
	}
	require.Equal(t, []DataChange{
		want("city", false),
		want("color", false, "name", "region"),
		want("country", true, "name", "old_slug", "region", "slug"),
		// A delete is not an update: the generated column stays out.
		want("shape", true),
		want("unit", true),
	}, DataChanges(diffs))

	// Diffs read from a plan file have no source to tell from.
	for i := range diffs {
		diffs[i].Source = nil
	}
	require.Empty(t, DataChanges(diffs))
}

// A row change says which row of which table it is, and an UPDATE what it does
// to each column it sets: the literal the database has and the one written.
// The old literal is that of the column as the database has it, and there is
// none where no value was read.
func TestRowChangeOf(t *testing.T) {
	currentColumns := textColumns("code", "name", "rank", "slug")
	currentColumns[2].DataType = "integer"
	currentColumns[3].IsGenerated = true
	current := dataTestTable("country", currentColumns, []string{"code"},
		[]string{"FR", "France", "7"},
		[]string{"US", "\x00", "\x00"},
		[]string{"XX", "Nowhere", "0"},
	)
	// rank is retyped, slug is no longer generated, and region is new.
	desired := dataTestTable("country", textColumns("code", "name", "rank", "slug", "region"), []string{"code"},
		[]string{"FR", "France", "7", "fr", "Europe"},
		[]string{"US", "USA", "\x00", "us", "\x00"},
		[]string{"a.b", "Dotted", "1", "ab", "\x00"},
	)

	diffs, err := GenerateMigrationForTarget(dataTestIR(current), dataTestIR(desired), "public", 0)
	require.NoError(t, err)
	literal := func(text string) *string { return &text }
	rows := map[string]*RowChange{}
	for _, d := range diffs {
		row := RowChangeOf(d)
		require.Equal(t, d.Type == DiffTypeTableData, row != nil, d.Path)
		if row != nil {
			rows[d.Statements[0].SQL] = row
		}
	}
	require.Equal(t, map[string]*RowChange{
		"INSERT INTO country (code, name, rank, slug, region) VALUES ('a.b', 'Dotted', '1', 'ab', NULL);": {Schema: "public", Table: "country", Key: "a.b"},
		"UPDATE country SET rank = '7', slug = 'fr', region = 'Europe' WHERE code = 'FR';": {Schema: "public", Table: "country", Key: "FR", Changes: []ColumnChange{
			{Column: "rank", Old: literal("7"), New: "'7'"},
			{Column: "slug", New: "'fr'"},
			{Column: "region", New: "'Europe'"},
		}},
		"UPDATE country SET name = 'USA', rank = NULL, slug = 'us' WHERE code = 'US';": {Schema: "public", Table: "country", Key: "US", Changes: []ColumnChange{
			{Column: "name", Old: literal("NULL"), New: "'USA'"},
			{Column: "rank", Old: literal("NULL"), New: "NULL"},
			{Column: "slug", New: "'us'"},
		}},
		"DELETE FROM country WHERE code = 'XX';": {Schema: "public", Table: "country", Key: "XX"},
	}, rows)

	// A diff read from a plan file has no source to tell from.
	require.Nil(t, RowChangeOf(Diff{Type: DiffTypeTableData, Path: "public.country.FR"}))
}

// The old value of a column is the one the database has under that name,
// wherever the column is in a row of the database: the two states need not
// have their columns in the same order, the database can have a column that
// the schema files dropped, and the key need not come first.
func TestRowChangeOf_ColumnsInAnotherOrder(t *testing.T) {
	current := dataTestTable("country", textColumns("name", "gone", "rank", "code"), []string{"code"},
		[]string{"New Zealand", "GONE", "10", "NZ"},
	)
	desired := dataTestTable("country", textColumns("code", "rank", "name"), []string{"code"},
		[]string{"NZ", "20", "Aotearoa"},
	)

	diffs, err := diffTableData(map[string]*ir.Table{"public.country": current}, map[string]*ir.Table{"public.country": desired}, dataTypes{}, "public")
	require.NoError(t, err)
	collector := newDiffCollector()
	require.NoError(t, generateDataSQL(diffs, "public", collector))
	require.Len(t, collector.diffs, 1)
	require.Equal(t, "UPDATE country SET rank = '20', name = 'Aotearoa' WHERE code = 'NZ';", collector.diffs[0].Statements[0].SQL)

	literal := func(text string) *string { return &text }
	require.Equal(t, &RowChange{Schema: "public", Table: "country", Key: "NZ", Changes: []ColumnChange{
		{Column: "rank", Old: literal("'10'"), New: "'20'"},
		{Column: "name", Old: literal("'New Zealand'"), New: "'Aotearoa'"},
	}}, RowChangeOf(collector.diffs[0]))
}

// withSlugNamed is a table of the given name with a generated column, slug.
func withSlugNamed(name string, rows ...[]string) *ir.Table {
	expression := "lower(name)"
	columns := append(textColumns("code", "name", "region"), &ir.Column{Name: "slug", DataType: "text", IsNullable: true, IsGenerated: true, GeneratedExpr: &expression})
	return dataTestTable(name, columns, []string{"code"}, rows...)
}
