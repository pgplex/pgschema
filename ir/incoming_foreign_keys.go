package ir

import (
	"context"
	"fmt"
	"maps"
	"slices"

	"github.com/pgplex/pgschema/ir/queries"
)

// IncomingForeignKey is a foreign key as the table it references sees it:
// which table it comes from, which columns it references, and what it does
// when a referenced row is deleted or updated. Its rules can be any: see
// ChangesRows for the ones that matter to a table listed under [data].
type IncomingForeignKey struct {
	Name string // name of the constraint
	// Schema and Table name the referencing table, which can be in any schema.
	Schema string
	Table  string
	// ReferencedTable is the listed table and ReferencedColumns its columns
	// that the key references, in key order.
	ReferencedTable   string
	ReferencedColumns []string
	// DeleteRule and UpdateRule are spelled as in Constraint: CASCADE, SET
	// NULL, SET DEFAULT, NO ACTION or RESTRICT.
	DeleteRule string
	UpdateRule string
}

// ChangesRows reports whether the rule of a foreign key changes rows of the
// referencing table. With NO ACTION and RESTRICT PostgreSQL refuses the
// statement instead.
func ChangesRows(rule string) bool {
	return rule == "CASCADE" || rule == "SET NULL" || rule == "SET DEFAULT"
}

// ForeignKeysTo returns every foreign key of the schema that references one
// of its tables, whatever its rules, ordered by referencing table and then by
// constraint name. It reads the IR, so it sees what the inspection kept: for
// the foreign keys that a database has from anywhere, see IncomingForeignKeys.
func (s *Schema) ForeignKeysTo(table string) []*IncomingForeignKey {
	var keys []*IncomingForeignKey
	for _, tableName := range slices.Sorted(maps.Keys(s.Tables)) {
		from := s.Tables[tableName]
		for _, name := range slices.Sorted(maps.Keys(from.Constraints)) {
			constraint := from.Constraints[name]
			// Only a foreign key has a referenced table.
			if constraint.ReferencedSchema != s.Name || constraint.ReferencedTable != table {
				continue
			}
			key := &IncomingForeignKey{
				Name:            constraint.Name,
				Schema:          from.Schema,
				Table:           from.Name,
				ReferencedTable: table,
				DeleteRule:      constraint.DeleteRule,
				UpdateRule:      constraint.UpdateRule,
			}
			for _, column := range constraint.ReferencedColumns {
				key.ReferencedColumns = append(key.ReferencedColumns, column.Name)
			}
			keys = append(keys, key)
		}
	}
	return keys
}

// foreignKeyRule spells the action letter of pg_constraint (confdeltype,
// confupdtype) as Constraint spells the rule. A letter it does not know is an
// error: read as a rule that leaves rows alone, an action that a later
// PostgreSQL adds would get past the checks made with ChangesRows.
func foreignKeyRule(letter string) (string, error) {
	switch letter {
	case "a":
		return "NO ACTION", nil
	case "r":
		return "RESTRICT", nil
	case "c":
		return "CASCADE", nil
	case "n":
		return "SET NULL", nil
	case "d":
		return "SET DEFAULT", nil
	}
	return "", fmt.Errorf("unknown foreign key action %q", letter)
}

// IncomingForeignKeys reads the foreign keys that reference one of the given
// tables of a schema and have a rule that changes rows, on delete or on
// update. It reads pg_constraint, so it sees a foreign key from any schema and
// from a table that [ignore] leaves out of the IR, which is the point: the
// rows that such a key changes are in no plan.
func IncomingForeignKeys(ctx context.Context, db queries.DBTX, schema string, tables []string) ([]*IncomingForeignKey, error) {
	rows, err := queries.New(db).GetIncomingForeignKeyActions(ctx, queries.GetIncomingForeignKeyActionsParams{
		ToSchema: schema,
		ToTables: tables,
	})
	if err != nil {
		return nil, fmt.Errorf("failed to read the foreign keys that reference [data] tables: %w", err)
	}
	keys := make([]*IncomingForeignKey, len(rows))
	for i, row := range rows {
		if keys[i], err = incomingForeignKey(row); err != nil {
			return nil, err
		}
	}
	return keys, nil
}

// incomingForeignKey turns a row of the catalog read into a foreign key.
func incomingForeignKey(row queries.GetIncomingForeignKeyActionsRow) (*IncomingForeignKey, error) {
	key := &IncomingForeignKey{
		Name:              row.ConstraintName,
		Schema:            row.FromSchema,
		Table:             row.FromTable,
		ReferencedTable:   row.ToTable,
		ReferencedColumns: row.ToColumns,
	}
	var err error
	if key.DeleteRule, err = foreignKeyRule(row.DeleteAction); err == nil {
		key.UpdateRule, err = foreignKeyRule(row.UpdateAction)
	}
	if err != nil {
		return nil, fmt.Errorf("foreign key %q of table %q.%q, which references table %q: %w; this version of pgschema cannot tell what it does to rows",
			key.Name, key.Schema, key.Table, key.ReferencedTable, err)
	}
	return key, nil
}
