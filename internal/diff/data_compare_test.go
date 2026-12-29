package diff

import (
	"strings"
	"testing"

	"github.com/pgplex/pgschema/ir"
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

func TestDiffTableData_ColumnMapping(t *testing.T) {
	key := []string{"region", "id"}
	before := dataTestTable("label", textColumns("name", "id", "region", "old_note"), key,
		[]string{"one", "1", "a", "drop"}, []string{"two", "2", "a", "drop"}, []string{"old", "1", "b", "drop"})
	after := dataTestTable("label", textColumns("id", "region", "name", "note"), key,
		[]string{"1", "a", "one", "\x00"}, []string{"2", "a", "\x00", "new"}, []string{"1", "c", "insert", "\x00"})
	after.Columns = append(after.Columns, &ir.Column{Name: "slug", Position: 5, IsGenerated: true})
	d, err := diffRows(before, after, dataTypes{}, "public")
	require.NoError(t, err)
	require.Len(t, d.Inserts, 1)
	require.Same(t, after.Rows[2], d.Inserts[0].after)
	require.Len(t, d.Deletes, 1)
	require.Same(t, before.Rows[2], d.Deletes[0].before)
	require.Len(t, d.Updates, 1)
	update := d.Updates[0]
	require.Equal(t, "a,2", displayKey(update.key))
	require.Same(t, before.Rows[1], update.before)
	require.Same(t, after.Rows[1], update.after)
	require.Equal(t, []int{2, 3}, update.changes)
	require.Equal(t, []int{1, 0}, d.pkIdx)
	require.Equal(t, &DataChange{
		Table: "label", Columns: []string{"region", "id", "name"}, KeyCount: 2, Deletes: true,
		UpdatedColumns: []string{"name", "note", "slug"}, Digest: ir.RowDigest(before.Rows, []int{2, 1, 0}),
	}, d.guard)
}

func TestDiffTableData_WriteModes(t *testing.T) {
	key := []string{"id"}
	before := dataTestTable("item", textColumns("id", "price"), key, []string{"1", "10"})
	price := textColumns("id", "price", "note", "source", "tag")
	price[1].DataType = "integer"
	defaultText := "'stock'"
	price[3].DefaultValue = &defaultText
	price[4].DataType = "public.tag"
	domain := &ir.Type{Schema: "public", Name: "tag", Kind: ir.TypeKindDomain, BaseType: "text", Default: defaultText}
	after := dataTestTable("item", price, key, []string{"1", "10", "\x00", "\x00", "\x00"})
	d, err := diffRows(before, after, dataTypes{new: typesByName(domain)}, "public")
	require.NoError(t, err)
	require.Len(t, d.Updates, 1)
	// A retype can change the stored value. New columns with defaults must
	// also be updated when the desired row explicitly supplies NULL.
	require.Equal(t, []int{1, 3, 4}, d.Updates[0].changes)
	require.Equal(t, []string{"id"}, d.guard.Columns)
	require.Equal(t, ir.RowDigest(before.Rows, []int{0}), d.guard.Digest)
}

func TestDiffTableData_IdentityAndSelection(t *testing.T) {
	table := func(value string) *ir.Table {
		cols := textColumns("id", "rank")
		cols[1].DataType = "integer"
		cols[1].Identity = &ir.Identity{Generation: "ALWAYS"}
		return dataTestTable("item", cols, []string{"id"}, []string{"a", value})
	}
	old, desired := table("1"), table("2")
	tables := map[string]*ir.Table{"public.item": desired}
	diffs, err := diffTableData(nil, tables, dataTypes{}, "public")
	require.NoError(t, err)
	require.Len(t, diffs, 1)
	require.Len(t, diffs[0].Inserts, 1)
	require.Empty(t, diffs[0].guard.UpdatedColumns)

	_, err = diffRows(old, desired, dataTypes{}, "public")
	require.ErrorContains(t, err, "GENERATED ALWAYS AS IDENTITY")
	same, err := diffRows(old, table("1"), dataTypes{}, "public")
	require.NoError(t, err)
	require.Nil(t, same)
	// An integer reads the same under every integer type.
	retyped := table("1")
	retyped.Columns[1].DataType = "bigint"
	same, err = diffRows(old, retyped, dataTypes{}, "public")
	require.NoError(t, err)
	require.Nil(t, same)

	for _, state := range []struct{ managed, external bool }{{false, false}, {true, true}} {
		desired.DataManaged, desired.IsExternal = state.managed, state.external
		diffs, err = diffTableData(nil, tables, dataTypes{}, "public")
		require.NoError(t, err)
		require.Empty(t, diffs)
	}
}

func TestDiffTableData_CompositeChanges(t *testing.T) {
	pair := compositeType("pair", "a", "text", "b", "text")
	envelope := compositeType("envelope", "next", "public.envelope[]", "values", "public.pair[]")
	types := dataTypes{old: typesByName(pair, envelope), new: typesByName(pair, envelope)}
	table := dataTestTable("item", textColumns("id", "value"), []string{"id"}, []string{"1", "(,)"})
	table.Columns[1].DataType = "public.envelope"
	tables := map[string]*ir.Table{"public.item": table}
	diff := func() ([]*tableDataDiff, error) { return diffTableData(tables, tables, types, "public") }
	steps, err := diff()
	require.NoError(t, err)
	require.Empty(t, steps)
	types.new["public.pair"] = compositeType("pair", "a", "text", "b", "text", "c", "text")
	steps, err = diff()
	require.NoError(t, err)
	require.Len(t, steps, 1)
	require.Equal(t, []int{1}, steps[0].Updates[0].changes)
	types.new["public.pair"] = compositeType("pair", "a", "text", "c", "text", "b", "text")
	_, err = diff()
	require.ErrorContains(t, err, "attributes are (a, c, b) in the schema files and (a, b, c) in the database")
}

// changedColumns returns the columns that the one row of the table is updated
// in, by name.
func changedColumns(t *testing.T, before, after *ir.Table, types dataTypes) []string {
	t.Helper()
	d, err := diffRows(before, after, types, "public")
	require.NoError(t, err)
	if d == nil {
		return nil
	}
	require.Len(t, d.Updates, 1)
	var names []string
	for _, i := range d.Updates[0].changes {
		names = append(names, after.DataColumns()[i].Name)
	}
	return names
}

// A column that the plan adds is written for a row that wants NULL unless the
// row is known to get NULL there.
func TestDiffTableData_AddedColumnWantsNull(t *testing.T) {
	types := dataTypes{new: typesByName(
		&ir.Type{Schema: "public", Name: "region", Kind: ir.TypeKindDomain, BaseType: "text", Default: "'Unknown'::text"},
		&ir.Type{Schema: "public", Name: "plain", Kind: ir.TypeKindDomain, BaseType: "text"},
	)}
	written := []string{"region"}
	for name, tc := range map[string]struct {
		dataType string
		change   func(table *ir.Table)
		want     []string
	}{
		"no default":                 {dataType: "text"},
		"default of the column":      {"text", func(table *ir.Table) { table.Columns[1].DefaultValue = new("'Unknown'::text") }, written},
		"default of the domain":      {dataType: "public.region", want: written},
		"domain without a default":   {dataType: "public.plain"},
		"array of the domain":        {dataType: "public.region[]"},
		"type of another schema":     {dataType: "other.region", want: written},
		"quoted names, other schema": {dataType: `"Other Schema"."region.name"`, want: written},
		// It is one that an extension owns, and is taken to have no default.
		"type that is not in the IR": {dataType: `public."region.name"`},
		// The rows get the default of the parent, which the child may drop.
		"INHERITS child": {"text", func(table *ir.Table) { table.Inherits = []ir.TableRef{{Schema: "public", Name: "place"}} }, written},
	} {
		t.Run(name, func(t *testing.T) {
			columns := textColumns("code", "region")
			columns[1].DataType = tc.dataType
			after := dataTestTable("country", columns, []string{"code"}, []string{"US", "\x00"})
			if tc.change != nil {
				tc.change(after)
			}
			before := dataTestTable("country", textColumns("code"), []string{"code"}, []string{"US"})
			require.Equal(t, tc.want, changedColumns(t, before, after, types))
		})
	}

	// A column that was generated is not new, and its values were not read:
	// after DROP EXPRESSION the rows keep them.
	before := dataTestTable("country", textColumns("code"), []string{"code"}, []string{"US"})
	before.Columns = append(before.Columns, &ir.Column{Name: "region", DataType: "text", IsNullable: true, IsGenerated: true, Position: 2})
	after := dataTestTable("country", textColumns("code", "region"), []string{"code"}, []string{"US", "\x00"})
	require.Equal(t, written, changedColumns(t, before, after, dataTypes{}))
}

// The modifier is part of the type of a column: under another one the rows may
// read differently. A key column is never written, and only gets longer.
func TestDiffTableData_TypeModifiers(t *testing.T) {
	table := func(length, precision int) *ir.Table {
		columns := textColumns("code", "ratio")
		columns[0].DataType, columns[0].MaxLength = "varchar", &length
		columns[1].DataType, columns[1].Precision, columns[1].Scale = "numeric", &precision, new(1)
		return dataTestTable("rate", columns, []string{"code"}, []string{"a", "1.1"})
	}
	require.Empty(t, changedColumns(t, table(3, 10), table(5, 10), dataTypes{}))
	require.Equal(t, []string{"ratio"}, changedColumns(t, table(3, 10), table(3, 12), dataTypes{}))
}

// A value is rewritten where the plan changes how its type reads, which of the
// changes to a type that is in use is one to a composite type, at any depth.
func TestDiffTableData_ColumnOfChangedType(t *testing.T) {
	dims := func(attributes ...string) *ir.Type { return compositeType("dims", attributes...) }
	wrap := func(kind ir.TypeKind, inner string) *ir.Type {
		typ := &ir.Type{Schema: "public", Name: "wrap", Kind: kind}
		switch kind {
		case ir.TypeKindDomain:
			typ.BaseType = inner
		case ir.TypeKindRange:
			typ.Subtype = inner
		case ir.TypeKindComposite:
			typ.Columns = []*ir.TypeColumn{{Name: "inner", DataType: inner, Position: 1}}
		}
		return typ
	}
	enum := func(labels ...string) *ir.Type {
		return &ir.Type{Schema: "public", Name: "wrap", Kind: ir.TypeKindEnum, EnumValues: labels}
	}
	list := func(types ...*ir.Type) []*ir.Type { return types }
	one, two := dims("w", "integer"), dims("w", "integer", "h", "integer")
	written := []string{"value"}
	for _, tc := range []struct {
		name, dataType string
		old, new       []*ir.Type
		want           []string
	}{
		{"unchanged", "public.dims", list(two), list(two), nil},
		{"loses its last attribute", "public.dims", list(two), list(one), written},
		{"last attribute renamed", "public.dims", list(two), list(dims("w", "integer", "d", "integer")), written},
		{"attribute retyped", "public.dims", list(two), list(dims("w", "integer", "h", "bigint")), written},
		{"array", "public.dims[]", list(one), list(two), written},
		{"quoted name", `public."Odd Type"`, list(compositeType("Odd Type", "w", "integer")), list(compositeType("Odd Type", "w", "integer", "h", "integer")), written},
		{"inside a composite", "public.wrap", list(one, wrap(ir.TypeKindComposite, "public.dims[]")), list(two, wrap(ir.TypeKindComposite, "public.dims[]")), written},
		{"inside a domain", "public.wrap", list(one, wrap(ir.TypeKindDomain, "public.dims")), list(two, wrap(ir.TypeKindDomain, "public.dims")), written},
		{"inside a range", "public.wrap", list(one, wrap(ir.TypeKindRange, "public.dims")), list(two, wrap(ir.TypeKindRange, "public.dims")), written},
		// The plan has no statement for these, or none that changes a value.
		{"range over another subtype", "public.wrap", list(wrap(ir.TypeKindRange, "real")), list(wrap(ir.TypeKindRange, "double precision")), nil},
		{"domain over another type", "public.wrap", list(wrap(ir.TypeKindDomain, "real")), list(wrap(ir.TypeKindDomain, "double precision")), nil},
		{"another kind of type", "public.dims", list(&ir.Type{Schema: "public", Name: "dims", Kind: ir.TypeKindDomain, BaseType: "text"}), list(one), nil},
		{"enum labels", "public.wrap", list(enum("sad", "ok")), list(enum("ok", "great")), nil},
		{"type of another schema", "other.dims", list(one), list(two), nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			columns := textColumns("id", "value")
			columns[1].DataType = tc.dataType
			table := dataTestTable("thing", columns, []string{"id"}, []string{"1", "(1,2)"})
			require.Equal(t, tc.want, changedColumns(t, table, table, dataTypes{old: typesByName(tc.old...), new: typesByName(tc.new...)}))
		})
	}

	// The text of a key must mean the same row in both states.
	columns := textColumns("id")
	columns[0].DataType = "public.dims"
	key := dataTestTable("thing", columns, []string{"id"}, []string{"(1,2)"})
	_, err := diffRows(key, key, dataTypes{old: typesByName(one), new: typesByName(two)}, "public")
	require.ErrorContains(t, err, `the plan changes the definition of type public.dims, the type of primary key column "id"`)

	// Both spellings of a schema that needs quoting name its types.
	mine := func(typ ir.Type) map[string]*ir.Type {
		typ.Schema = "My Schema"
		return typesByName(&typ)
	}
	for _, dataType := range []string{`My Schema.dims`, `"My Schema".dims[]`} {
		columns := textColumns("id", "value")
		columns[1].DataType = dataType
		table := dataTestTable("thing", columns, []string{"id"}, []string{"1", "(1,2)"})
		table.Schema = "My Schema"
		require.Equal(t, written, changedColumns(t, table, table, dataTypes{old: mine(*one), new: mine(*two)}), dataType)
	}
}

// A composite value is written by position, and the plan can only add an
// attribute at the end. Where the order in the database would differ from the
// schema files there is no plan, even if no row reads differently.
func TestDiffTableData_CompositeAttributeOrder(t *testing.T) {
	dims := func(names ...string) *ir.Type {
		var attributes []string
		for _, name := range names {
			attributes = append(attributes, name, "integer")
		}
		return compositeType("dims", attributes...)
	}
	wrap := &ir.Type{Schema: "public", Name: "wrap", Kind: ir.TypeKindDomain, BaseType: "public.dims"}
	table := func(dataType string, rows ...[]string) *ir.Table {
		columns := textColumns("id", "value")
		columns[1].DataType = dataType
		return dataTestTable("thing", columns, []string{"id"}, rows...)
	}
	row := []string{"1", "(1,2)"}
	for _, tc := range []struct {
		name, dataType string
		old, new       []*ir.Type
		want           string
	}{
		{"moved", "public.dims", []*ir.Type{dims("a", "b")}, []*ir.Type{dims("b", "a")}, "(b, a) in the schema files and (a, b) in the database"},
		{"first one renamed", "public.dims", []*ir.Type{dims("a", "b")}, []*ir.Type{dims("z", "b")}, "(z, b) in the schema files and (b, z) in the database"},
		{"dropped and moved", "public.dims[]", []*ir.Type{dims("a", "b", "c")}, []*ir.Type{dims("c", "a")}, "(c, a) in the schema files and (a, c) in the database"},
		// The plan creates the domain, around a type that is there.
		{"inside a new type", "public.wrap", []*ir.Type{dims("a", "b")}, []*ir.Type{dims("b", "a"), wrap}, "(b, a) in the schema files and (a, b) in the database"},
		{"new type", "public.dims", nil, []*ir.Type{dims("b", "a")}, ""},
		{"added last", "public.dims", []*ir.Type{dims("a", "b")}, []*ir.Type{dims("a", "b", "x")}, ""},
		{"middle one dropped", "public.dims", []*ir.Type{dims("a", "b", "c")}, []*ir.Type{dims("a", "c")}, ""},
		{"last one renamed", "public.dims", []*ir.Type{dims("a", "b")}, []*ir.Type{dims("a", "z")}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			types := dataTypes{old: typesByName(tc.old...), new: typesByName(tc.new...)}
			desired := map[string]*ir.Table{"public.thing": table(tc.dataType, row)}
			for state, current := range map[string]map[string]*ir.Table{
				"no row change": desired,
				"only inserts":  {"public.thing": table(tc.dataType)},
				"new table":     {},
			} {
				_, err := diffTableData(current, desired, types, "public")
				if tc.want == "" {
					require.NoError(t, err, state)
				} else {
					require.ErrorContains(t, err, tc.want+" once this plan has run", state)
				}
			}
		})
	}

	// Only the columns whose values are written count.
	types := dataTypes{old: typesByName(dims("a", "b")), new: typesByName(dims("b", "a"))}
	for name, change := range map[string]func(table *ir.Table){
		"ignored":    func(table *ir.Table) { table.IgnoredDataColumns = []string{"value"} },
		"generated":  func(table *ir.Table) { table.Columns[1].IsGenerated = true },
		"not listed": func(table *ir.Table) { table.DataManaged, table.Rows = false, nil },
	} {
		thing := table("public.dims", []string{"1"})
		change(thing)
		tables := map[string]*ir.Table{"public.thing": thing}
		_, err := diffTableData(tables, tables, types, "public")
		require.NoError(t, err, name)
	}
}

func TestDataOrder_DomainKeys(t *testing.T) {
	domains := typesByName(
		&ir.Type{Schema: "public", Name: "amount", Kind: ir.TypeKindDomain, BaseType: "numeric"},
		&ir.Type{Schema: "public", Name: "balance", Kind: ir.TypeKindDomain, BaseType: "public.amount"},
		&ir.Type{Schema: "public", Name: "fixed", Kind: ir.TypeKindDomain, BaseType: "numeric(6,2)"},
		&ir.Type{Schema: "public", Name: "label", Kind: ir.TypeKindDomain, BaseType: "text"},
	)
	types := dataTypes{old: domains, new: domains}
	parent := func(typ, id, value string) *ir.Table {
		cols := textColumns("id", "code")
		cols[1].DataType = typ
		table := dataTestTable("parent", cols, []string{"id"}, []string{id, value})
		table.Constraints["uk"] = &ir.Constraint{Type: ir.ConstraintTypeUnique, Columns: constraintColumns("code")}
		return table
	}
	for _, typ := range []string{"public.amount", "public.balance", "public.label"} {
		t.Run(typ, func(t *testing.T) {
			d, err := diffRows(parent(typ, "1", "2.00"), parent(typ, "2", "2.0"), types, "public")
			require.NoError(t, err)
			ops, err := orderRowOperations([]*tableDataDiff{d})
			require.NoError(t, err)
			require.Len(t, ops, 2)
			if typ == "public.label" {
				// Text preserves both values as distinct keys.
				require.Same(t, d.Inserts[0], ops[0])
			} else {
				require.Same(t, d.Deletes[0], ops[0])
			}
		})
	}

	// The parent acquires the key in an UPDATE, which would usually follow inserts.
	p, err := diffRows(parent("public.balance", "1", "1.0"), parent("public.balance", "1", "2.0"), types, "public")
	require.NoError(t, err)
	child := dataTestTable("child", textColumns("id", "ref"), []string{"id"}, []string{"1", "2.00"})
	child.Columns[1].DataType = "public.fixed"
	child.Constraints["fk"] = &ir.Constraint{
		Type: ir.ConstraintTypeForeignKey, Columns: constraintColumns("ref"),
		ReferencedTable: "parent", ReferencedColumns: constraintColumns("code"),
	}
	c, err := diffRows(nil, child, types, "public")
	require.NoError(t, err)
	ops, err := orderRowOperations([]*tableDataDiff{p, c})
	require.NoError(t, err)
	require.Len(t, ops, 2)
	require.Same(t, p.Updates[0], ops[0])
}
