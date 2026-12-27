package ir

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func columnNames(columns []*Column) []string {
	names := make([]string, len(columns))
	for i, column := range columns {
		names[i] = column.Name
	}
	return names
}

func primaryKey(columns ...*ConstraintColumn) map[string]*Constraint {
	return map[string]*Constraint{
		"t_pkey": {Name: "t_pkey", Type: ConstraintTypePrimaryKey, Columns: columns},
	}
}

func TestTable_DataColumns(t *testing.T) {
	table := &Table{
		Name: "country",
		// Deliberately not in position order.
		Columns: []*Column{
			{Name: "note", Position: 3},
			{Name: "code", Position: 1},
			{Name: "name_upper", Position: 5, IsGenerated: true},
			{Name: "updated_at", Position: 6},
			{Name: "name", Position: 2},
			{Name: "payload", Position: 4},
		},
		IgnoredDataColumns: []string{"updated_at"},
	}

	got := columnNames(table.DataColumns())
	want := []string{"code", "name", "note", "payload"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("DataColumns() = %v, want %v", got, want)
	}
	if table.Columns[0].Name != "note" {
		t.Errorf("DataColumns() reordered Table.Columns: first is %q", table.Columns[0].Name)
	}
}

func TestTable_DataColumns_IdentityIsData(t *testing.T) {
	table := &Table{Columns: []*Column{
		{Name: "id", Position: 1, Identity: &Identity{Generation: "ALWAYS"}},
		{Name: "name", Position: 2},
	}}
	got := columnNames(table.DataColumns())
	want := []string{"id", "name"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("DataColumns() = %v, want %v", got, want)
	}
}

func TestTable_PrimaryKeyColumns(t *testing.T) {
	tests := []struct {
		name  string
		table *Table
		want  []string
	}{
		{
			name:  "no constraints",
			table: &Table{},
			want:  nil,
		},
		{
			name: "unique but no primary key",
			table: &Table{Constraints: map[string]*Constraint{
				"t_code_key": {Type: ConstraintTypeUnique, Columns: []*ConstraintColumn{{Name: "code", Position: 1}}},
			}},
			want: nil,
		},
		{
			name:  "single column",
			table: &Table{Constraints: primaryKey(&ConstraintColumn{Name: "code", Position: 1})},
			want:  []string{"code"},
		},
		{
			name: "composite key in key order, not slice order",
			table: &Table{Constraints: primaryKey(
				&ConstraintColumn{Name: "a", Position: 2},
				&ConstraintColumn{Name: "b", Position: 1},
			)},
			want: []string{"b", "a"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.table.PrimaryKeyColumns(); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("PrimaryKeyColumns() = %v, want %v", got, tt.want)
			}
		})
	}
}

// The key columns in ORDER BY are qualified with the table name. A bare name
// would resolve to the output column of the same name, which is text, and the
// rows would be ordered as text: 10 before 2.
func TestRowQuery(t *testing.T) {
	tests := []struct {
		name  string
		table *Table
		want  string
	}{
		{
			name: "data columns as text, ordered by primary key",
			table: &Table{
				Schema: "public",
				Name:   "country",
				Columns: []*Column{
					{Name: "code", Position: 1},
					{Name: "name", Position: 2},
					{Name: "name_upper", Position: 3, IsGenerated: true},
					{Name: "updated_at", Position: 4},
				},
				Constraints:        primaryKey(&ConstraintColumn{Name: "code", Position: 1}),
				IgnoredDataColumns: []string{"updated_at"},
			},
			want: `SELECT code::pg_catalog.text, name::pg_catalog.text FROM public.country ORDER BY country.code`,
		},
		{
			name: "composite key orders by key order",
			table: &Table{
				Schema: "public",
				Name:   "pair",
				Columns: []*Column{
					{Name: "a", Position: 1},
					{Name: "b", Position: 2},
					{Name: "label", Position: 3},
				},
				Constraints: primaryKey(
					&ConstraintColumn{Name: "a", Position: 2},
					&ConstraintColumn{Name: "b", Position: 1},
				),
			},
			want: `SELECT a::pg_catalog.text, b::pg_catalog.text, label::pg_catalog.text FROM public.pair ORDER BY pair.b, pair.a`,
		},
		{
			name: "identifiers are quoted",
			table: &Table{
				Schema: "Tenant-1",
				Name:   "Order",
				Columns: []*Column{
					{Name: "select", Position: 1},
					{Name: "Display Name", Position: 2},
				},
				Constraints: primaryKey(&ConstraintColumn{Name: "select", Position: 1}),
			},
			want: `SELECT "select"::pg_catalog.text, "Display Name"::pg_catalog.text FROM "Tenant-1"."Order" ORDER BY "Order"."select"`,
		},
		{
			name: "an ignored key column still orders the rows",
			table: &Table{
				Schema: "public",
				Name:   "flag",
				Columns: []*Column{
					{Name: "id", Position: 1},
					{Name: "enabled", Position: 2},
				},
				Constraints:        primaryKey(&ConstraintColumn{Name: "id", Position: 1}),
				IgnoredDataColumns: []string{"id"},
			},
			want: `SELECT enabled::pg_catalog.text FROM public.flag ORDER BY flag.id`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := RowQuery(tt.table); got != tt.want {
				t.Errorf("RowQuery() =\n  %s\nwant\n  %s", got, tt.want)
			}
		})
	}
}

// Rows, the managed flag and the ignored columns are inspection state: they
// must stay out of plan files and of the schema fingerprint.
func TestTable_DataFieldsAreNotSerialized(t *testing.T) {
	value := "FR"
	table := &Table{
		Schema:             "public",
		Name:               "country",
		Columns:            []*Column{{Name: "code", Position: 1}, {Name: "updated_at", Position: 2}},
		DataManaged:        true,
		IgnoredDataColumns: []string{"updated_at"},
		Rows:               []*Row{{Values: []*string{&value}}},
		KeyFromSequence:    true,
	}
	withData, err := json.Marshal(table)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}

	table.DataManaged = false
	table.IgnoredDataColumns = nil
	table.Rows = nil
	table.KeyFromSequence = false
	withoutData, err := json.Marshal(table)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}

	if string(withData) != string(withoutData) {
		t.Errorf("JSON changed with data fields set:\n  %s\nwithout:\n  %s", withData, withoutData)
	}
	lower := strings.ToLower(string(withData))
	for _, word := range []string{`"fr"`, "rows", "datamanaged", "data_managed", "ignoreddatacolumns", "ignored_data_columns", "keyfromsequence", "key_from_sequence"} {
		if strings.Contains(lower, word) {
			t.Errorf("JSON contains %q: %s", word, withData)
		}
	}
}

// dataTables decides which tables are read without touching the database, so
// an inspector whose config selects nothing to read issues no query for rows.
func TestInspector_DataTables(t *testing.T) {
	newIR := func() *IR {
		schema := NewIR()
		dbSchema := schema.getOrCreateSchema("public")
		dbSchema.Tables["country"] = &Table{
			Schema: "public",
			Name:   "country",
			Columns: []*Column{
				{Name: "code", Position: 1},
				{Name: "name", Position: 2},
				{Name: "updated_at", Position: 3},
				{Name: "synced_at", Position: 4},
			},
			Constraints: primaryKey(&ConstraintColumn{Name: "code", Position: 1}),
		}
		dbSchema.Tables["audit_log"] = &Table{
			Schema: "public",
			Name:   "audit_log",
			Columns: []*Column{
				{Name: "message", Position: 1},
				{Name: "updated_at", Position: 2},
			},
			Constraints: map[string]*Constraint{},
		}
		dbSchema.Tables["users"] = &Table{
			Schema:      "public",
			Name:        "users",
			Columns:     []*Column{{Name: "id", Position: 1}, {Name: "updated_at", Position: 2}},
			Constraints: primaryKey(&ConstraintColumn{Name: "id", Position: 1}),
		}
		return schema
	}
	names := func(tables []*Table) []string {
		var result []string
		for _, table := range tables {
			result = append(result, table.Name)
		}
		return result
	}

	t.Run("nil config", func(t *testing.T) {
		schema := newIR()
		inspector := &Inspector{}
		if got := inspector.dataTables(schema, "public"); len(got) != 0 {
			t.Errorf("dataTables() = %v, want none", names(got))
		}
		for name, table := range schema.Schemas["public"].Tables {
			if table.DataManaged || table.IgnoredDataColumns != nil {
				t.Errorf("table %q was marked without a config", name)
			}
		}
	})

	t.Run("config matches no table", func(t *testing.T) {
		schema := newIR()
		inspector := &Inspector{DataConfig: &DataConfig{Tables: []string{"ref_*"}, IgnoreColumns: []string{"updated_at"}}}
		if got := inspector.dataTables(schema, "public"); len(got) != 0 {
			t.Errorf("dataTables() = %v, want none", names(got))
		}
		for name, table := range schema.Schemas["public"].Tables {
			if table.DataManaged || table.IgnoredDataColumns != nil {
				t.Errorf("table %q was marked though it is not listed", name)
			}
		}
	})

	t.Run("schema not inspected", func(t *testing.T) {
		inspector := &Inspector{DataConfig: &DataConfig{Tables: []string{"*"}}}
		if got := inspector.dataTables(newIR(), "other"); len(got) != 0 {
			t.Errorf("dataTables() = %v, want none", names(got))
		}
	})

	t.Run("listed tables", func(t *testing.T) {
		schema := newIR()
		inspector := &Inspector{DataConfig: &DataConfig{
			Tables:        []string{"country", "audit_log"},
			IgnoreColumns: []string{"updated_at", "country.synced_at", "audit_log.synced_at", "missing"},
		}}
		got := names(inspector.dataTables(schema, "public"))
		if want := []string{"country"}; !reflect.DeepEqual(got, want) {
			t.Errorf("dataTables() = %v, want %v (only tables with a primary key are read)", got, want)
		}

		tables := schema.Schemas["public"].Tables
		country := tables["country"]
		if !country.DataManaged {
			t.Error("country is not DataManaged")
		}
		if want := []string{"updated_at", "synced_at"}; !reflect.DeepEqual(country.IgnoredDataColumns, want) {
			t.Errorf("country.IgnoredDataColumns = %v, want %v", country.IgnoredDataColumns, want)
		}

		auditLog := tables["audit_log"]
		if !auditLog.DataManaged {
			t.Error("audit_log has no primary key but is listed, so it must be DataManaged")
		}
		if want := []string{"updated_at"}; !reflect.DeepEqual(auditLog.IgnoredDataColumns, want) {
			t.Errorf("audit_log.IgnoredDataColumns = %v, want %v", auditLog.IgnoredDataColumns, want)
		}

		users := tables["users"]
		if users.DataManaged || users.IgnoredDataColumns != nil {
			t.Errorf("users is not listed but got DataManaged=%v IgnoredDataColumns=%v", users.DataManaged, users.IgnoredDataColumns)
		}
	})

	t.Run("tables are read in name order", func(t *testing.T) {
		inspector := &Inspector{DataConfig: &DataConfig{Tables: []string{"*"}}}
		got := names(inspector.dataTables(newIR(), "public"))
		if want := []string{"country", "users"}; !reflect.DeepEqual(got, want) {
			t.Errorf("dataTables() = %v, want %v", got, want)
		}
	})
}

// With nothing to read, loading rows must not reach the database: this
// inspector has no connection at all.
func TestInspector_LoadDataRowsWithoutTables(t *testing.T) {
	schema := NewIR()
	dbSchema := schema.getOrCreateSchema("public")
	dbSchema.Tables["audit_log"] = &Table{
		Schema:      "public",
		Name:        "audit_log",
		Columns:     []*Column{{Name: "message", Position: 1}},
		Constraints: map[string]*Constraint{},
	}

	for name, config := range map[string]*DataConfig{
		"nil config":             nil,
		"matches no table":       {Tables: []string{"country"}},
		"only a keyless table":   {Tables: []string{"audit_log"}},
		"empty list of patterns": {},
	} {
		t.Run(name, func(t *testing.T) {
			inspector := &Inspector{DataConfig: config}
			if err := inspector.loadDataRows(context.Background(), schema, "public"); err != nil {
				t.Errorf("loadDataRows() error = %v", err)
			}
			if rows := dbSchema.Tables["audit_log"].Rows; rows != nil {
				t.Errorf("Rows = %v, want nil", rows)
			}
		})
	}
}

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

// Each setting is written once. The three lists are made of them: what a read
// of rows pins, what the load of the schema files pins, and what the
// transaction that changes rows pins, which is all of it.
func TestDataSettings(t *testing.T) {
	type lists struct{ read, load, write bool }
	for setting, want := range map[string]lists{
		// How the text that dump writes is read back, where nothing else in
		// the schema files depends on the setting.
		"client_encoding = 'UTF8'": {read: true, load: true, write: true},
		"lc_monetary = 'C'":        {read: true, load: true, write: true},
		"xmloption = content":      {load: true, write: true},
		"array_nulls = on":         {load: true, write: true},
		// How a value is printed, and what a literal in a CREATE TABLE means
		// too: left to the plan database while the schema files are loaded.
		"row_security = off":         {read: true, write: true},
		"TimeZone = 'UTC'":           {read: true, write: true},
		"DateStyle = 'ISO, MDY'":     {read: true, write: true},
		"IntervalStyle = 'postgres'": {read: true, write: true},
		"bytea_output = 'hex'":       {read: true, write: true},
		"extra_float_digits = 3":     {read: true, write: true},
	} {
		name := strings.Fields(setting)[0]
		for _, list := range []struct {
			name, statements, statement string
			want                        bool
		}{
			{"DataSessionSettings", DataSessionSettings, "SET LOCAL " + setting, want.read},
			{"DataLoadSettings", DataLoadSettings, "SET " + setting, want.load},
			{"DataWriteSettings", DataWriteSettings, "SET LOCAL " + setting, want.write},
		} {
			if list.want && !strings.Contains(list.statements, list.statement) {
				t.Errorf("%s does not contain %q:\n%s", list.name, list.statement, list.statements)
			}
			if !list.want && strings.Contains(list.statements, name) {
				t.Errorf("%s sets %s:\n%s", list.name, name, list.statements)
			}
		}
	}
	if strings.Contains(DataLoadSettings, "SET LOCAL") {
		t.Errorf("DataLoadSettings sets a setting for one transaction only:\n%s", DataLoadSettings)
	}

	// PostgreSQL 19 accepts no value but on, and a later version may drop the
	// setting: it is set only where it exists, and where a literal is read.
	for _, list := range []struct {
		name, statements, want string
	}{
		{"DataLoadSettings", DataLoadSettings, "set_config('standard_conforming_strings', 'on', false) WHERE EXISTS (SELECT 1 FROM pg_catalog.pg_settings"},
		{"DataWriteSettings", DataWriteSettings, "set_config('standard_conforming_strings', 'on', true) WHERE EXISTS (SELECT 1 FROM pg_catalog.pg_settings"},
	} {
		if !strings.Contains(list.statements, list.want) {
			t.Errorf("%s does not contain %q:\n%s", list.name, list.want, list.statements)
		}
	}
	if strings.Contains(DataSessionSettings, "standard_conforming_strings") {
		t.Errorf("DataSessionSettings sets standard_conforming_strings:\n%s", DataSessionSettings)
	}
}
