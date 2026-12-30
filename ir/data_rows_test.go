package ir

import (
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
			want: `SELECT code::pg_catalog.text, name::pg_catalog.text FROM ONLY public.country ORDER BY country.code`,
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
			want: `SELECT a::pg_catalog.text, b::pg_catalog.text, label::pg_catalog.text FROM ONLY public.pair ORDER BY pair.b, pair.a`,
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
			want: `SELECT "select"::pg_catalog.text, "Display Name"::pg_catalog.text FROM ONLY "Tenant-1"."Order" ORDER BY "Order"."select"`,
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
			want: `SELECT enabled::pg_catalog.text FROM ONLY public.flag ORDER BY flag.id`,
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
		Schema:              "public",
		Name:                "country",
		Columns:             []*Column{{Name: "code", Position: 1}, {Name: "updated_at", Position: 2}},
		DataManaged:         true,
		IgnoredDataColumns:  []string{"updated_at"},
		Rows:                []*Row{{Values: []*string{&value}}},
		KeyFromSequence:     true,
		IncomingForeignKeys: []*IncomingForeignKey{{Name: "city_country"}},
	}
	withData, err := json.Marshal(table)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}

	table.DataManaged = false
	table.IgnoredDataColumns = nil
	table.Rows = nil
	table.KeyFromSequence = false
	table.IncomingForeignKeys = nil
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

// Each setting is written once. The lists are made of them: what a read of
// rows pins, what the load of the schema files pins, what the transaction
// that changes rows pins, which is all of it, and what the sessions that
// inspect a schema pin.
func TestDataSettings(t *testing.T) {
	type lists struct{ read, load, write, inspect bool }
	for setting, want := range map[string]lists{
		// How the text that dump writes is read back, where nothing else in
		// the schema files depends on the setting.
		"client_encoding = 'UTF8'": {read: true, load: true, write: true},
		"lc_monetary = 'C'":        {read: true, load: true, write: true},
		"xmloption = content":      {load: true, write: true},
		"array_nulls = on":         {load: true, write: true},
		// Which rows there are to print.
		"row_security = off": {read: true, write: true},
		// How a value is printed, and what a literal in a CREATE TABLE means
		// too: left to the plan database while the schema files are loaded.
		"TimeZone = 'UTC'":           {read: true, write: true, inspect: true},
		"DateStyle = 'ISO, MDY'":     {read: true, write: true, inspect: true},
		"IntervalStyle = 'postgres'": {read: true, write: true, inspect: true},
		"bytea_output = 'hex'":       {read: true, write: true, inspect: true},
		"extra_float_digits = 3":     {read: true, write: true, inspect: true},
	} {
		name := strings.Fields(setting)[0]
		for _, list := range []struct {
			name, statements, statement string
			want                        bool
		}{
			{"DataSessionSettings", DataSessionSettings, "SET LOCAL " + setting, want.read},
			{"DataLoadSettings", DataLoadSettings, "SET " + setting, want.load},
			{"DataWriteSettings", DataWriteSettings, "SET LOCAL " + setting, want.write},
			{"InspectionSettings", InspectionSettings, "SET " + setting, want.inspect},
		} {
			if list.want && !strings.Contains(list.statements, list.statement) {
				t.Errorf("%s does not contain %q:\n%s", list.name, list.statement, list.statements)
			}
			if !list.want && strings.Contains(list.statements, name) {
				t.Errorf("%s sets %s:\n%s", list.name, name, list.statements)
			}
		}
	}
	// A setting for one transaction would be gone before the next statement of
	// a session that is not in one.
	for name, statements := range map[string]string{"DataLoadSettings": DataLoadSettings, "InspectionSettings": InspectionSettings} {
		if strings.Contains(statements, "SET LOCAL") {
			t.Errorf("%s sets a setting for one transaction only:\n%s", name, statements)
		}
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

func TestTable_DataKeyType(t *testing.T) {
	table := &Table{
		Schema: "My Schema",
		Columns: []*Column{
			{Name: "loaded", DataType: "My Schema.status"},
			{Name: "inspected", DataType: `"My Schema".status`},
			{Name: "external", DataType: "other.status"},
			{Name: "id", DataType: "bigint"},
		},
	}
	for name, want := range map[string]string{
		"loaded": `"My Schema".status`, "inspected": `"My Schema".status`,
		"external": "other.status", "id": "bigint", "missing": "",
	} {
		if got := table.DataKeyType(name); got != want {
			t.Errorf("DataKeyType(%q) = %q, want %q", name, got, want)
		}
	}
}
