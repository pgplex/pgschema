package ir

import (
	"strings"
	"testing"
)

// dataSchemaIR builds the IR of one schema holding the table and the types.
func dataSchemaIR(schemaName string, table *Table, types ...*Type) *IR {
	dbSchema := &Schema{
		Name:   schemaName,
		Tables: map[string]*Table{table.Name: table},
		Types:  map[string]*Type{},
	}
	for _, typeObj := range types {
		dbSchema.Types[typeObj.Name] = typeObj
	}
	return &IR{Schemas: map[string]*Schema{schemaName: dbSchema}}
}

// plan renames the schema of the plan database to the target schema without
// quoting it, so a type of a schema called "My Schema" is spelled
// My Schema.status there and "My Schema".status in an inspected database.
// Both name the type; the same name under another schema does not.
func TestValidateDataTables_TypeQualifierSpellings(t *testing.T) {
	const schemaName = "My Schema"
	config := &DataConfig{Tables: []string{"t"}}
	status := &Type{Schema: schemaName, Name: "status", Kind: TypeKindEnum}
	ref := &Type{Schema: schemaName, Name: "ref", Kind: TypeKindDomain, BaseType: "regclass"}
	table := func(keyType, targetType string) *Table {
		return &Table{
			Schema: schemaName,
			Name:   "t",
			Columns: []*Column{
				{Name: "id", Position: 1, DataType: keyType},
				{Name: "target", Position: 2, DataType: targetType, IsNullable: true},
			},
			Constraints: primaryKey(&ConstraintColumn{Name: "id", Position: 1}),
		}
	}

	for _, keyType := range []string{`My Schema.status`, `"My Schema".status`} {
		if err := ValidateDataTables(dataSchemaIR(schemaName, table(keyType, "text"), status), schemaName, config); err != nil {
			t.Errorf("key of type %s: unexpected error: %v", keyType, err)
		}
	}
	for _, keyType := range []string{`other.status`, `"Other Schema".status`, `status`, `My Schema.status[]`, `My Schema.ref`, `My Schema.missing`} {
		err := ValidateDataTables(dataSchemaIR(schemaName, table(keyType, "text"), status, ref), schemaName, config)
		if err == nil || !strings.Contains(err.Error(), `primary key column "id" has type `+keyType) {
			t.Errorf("key of type %s: error = %v, want it rejected", keyType, err)
		}
	}

	for _, targetType := range []string{`My Schema.ref`, `"My Schema".ref`, `My Schema.ref[]`} {
		err := ValidateDataTables(dataSchemaIR(schemaName, table("integer", targetType), ref), schemaName, config)
		want := `column "target" has type ` + targetType + `, which contains regclass;`
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("column of type %s: error = %v, want it to contain %q", targetType, err, want)
		}
	}
	// A domain of that name in another schema is not in the IR.
	if err := ValidateDataTables(dataSchemaIR(schemaName, table("integer", "other.ref"), ref), schemaName, config); err != nil {
		t.Errorf("column of type other.ref: unexpected error: %v", err)
	}
}

// Every table and view is a composite type of its own name, which is not
// among the types of the IR. A column that holds one, directly or inside
// another type, is rejected: what is in it cannot be checked.
func TestValidateDataTables_RowTypeOfTable(t *testing.T) {
	const schemaName = "My Schema"
	config := &DataConfig{Tables: []string{"t"}}
	pair := &Type{Schema: schemaName, Name: "pair", Kind: TypeKindComposite, Columns: []*TypeColumn{
		{Name: "label", DataType: "text", Position: 1},
		{Name: "r", DataType: `"My Schema".ref`, Position: 2},
	}}
	wrapped := &Type{Schema: schemaName, Name: "wrapped", Kind: TypeKindDomain, BaseType: `"My Schema".pair[]`}
	build := func(valueType string, ignored bool) (*IR, *DataConfig) {
		table := &Table{
			Schema: schemaName,
			Name:   "t",
			Columns: []*Column{
				{Name: "id", Position: 1, DataType: "integer"},
				{Name: "value", Position: 2, DataType: valueType, IsNullable: true},
			},
			Constraints: primaryKey(&ConstraintColumn{Name: "id", Position: 1}),
		}
		schema := dataSchemaIR(schemaName, table, pair, wrapped)
		dbSchema := schema.Schemas[schemaName]
		dbSchema.Tables["ref"] = &Table{Schema: schemaName, Name: "ref"}
		dbSchema.Views = map[string]*View{"Ref View": {Schema: schemaName, Name: "Ref View"}}
		cfg := config
		if ignored {
			cfg = &DataConfig{Tables: []string{"t"}, IgnoreColumns: []string{"value"}}
		}
		return schema, cfg
	}

	for valueType, relation := range map[string]string{
		`"My Schema".ref`:        `"My Schema".ref`,
		`My Schema.ref`:          `My Schema.ref`,
		`"My Schema".ref[]`:      `"My Schema".ref`,
		`"My Schema"."Ref View"`: `"My Schema"."Ref View"`,
		`"My Schema".pair`:       `"My Schema".ref`,
		`"My Schema".wrapped`:    `"My Schema".ref`,
		`"My Schema".t`:          `"My Schema".t`,
	} {
		schema, cfg := build(valueType, false)
		err := ValidateDataTables(schema, schemaName, cfg)
		want := `column "value" has type ` + valueType + `, which holds a row of ` + relation + `;`
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("column of type %s: error = %v, want it to contain %q", valueType, err, want)
		}
	}
	for _, valueType := range []string{`other.ref`, `ref`, `"My Schema".missing`, `text`} {
		schema, cfg := build(valueType, false)
		if err := ValidateDataTables(schema, schemaName, cfg); err != nil {
			t.Errorf("column of type %s: unexpected error: %v", valueType, err)
		}
	}
	// An ignored column is never read.
	schema, cfg := build(`"My Schema".ref`, true)
	if err := ValidateDataTables(schema, schemaName, cfg); err != nil {
		t.Errorf("ignored column: unexpected error: %v", err)
	}
}

// PostgreSQL does not let a type contain itself, but the IR is not checked for
// it: following the types must end all the same.
func TestValidateDataTables_TypeContainingItself(t *testing.T) {
	config := &DataConfig{Tables: []string{"t"}}
	table := &Table{
		Schema: "public",
		Name:   "t",
		Columns: []*Column{
			{Name: "id", Position: 1, DataType: "integer"},
			{Name: "target", Position: 2, DataType: "public.node", IsNullable: true},
		},
		Constraints: primaryKey(&ConstraintColumn{Name: "id", Position: 1}),
	}
	node := &Type{Schema: "public", Name: "node", Kind: TypeKindComposite, Columns: []*TypeColumn{
		{Name: "label", DataType: "text", Position: 1},
		{Name: "children", DataType: "public.node[]", Position: 2},
		{Name: "link", DataType: "public.link", Position: 3},
	}}
	link := &Type{Schema: "public", Name: "link", Kind: TypeKindDomain, BaseType: "public.node"}

	if err := ValidateDataTables(dataSchemaIR("public", table, node, link), "public", config); err != nil {
		t.Errorf("types without an OID alias: unexpected error: %v", err)
	}

	// The alias is still found when it comes after the loop.
	node.Columns = append(node.Columns, &TypeColumn{Name: "target", DataType: "regtype", Position: 4})
	err := ValidateDataTables(dataSchemaIR("public", table, node, link), "public", config)
	want := `column "target" has type public.node, which contains regtype;`
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("error = %v, want it to contain %q", err, want)
	}
}
