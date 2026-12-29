package ir

import (
	"testing"

	"github.com/pgplex/pgschema/ir/queries"
	"github.com/stretchr/testify/require"
)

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
