package dump

import (
	"fmt"
	"io"
	"maps"
	"slices"

	"github.com/pgplex/pgschema/ir"
)

// requireListedTables rejects a [data] tables entry that names a table the
// database does not have, as plan does for the schema files. A pattern may
// match nothing, and a later "!" entry takes a name back.
func requireListedTables(schemaIR *ir.IR, schemaName string, cfg *ir.DataConfig) error {
	var tables map[string]*ir.Table
	if dbSchema, ok := schemaIR.GetSchema(schemaName); ok {
		tables = dbSchema.Tables
	}
	for _, name := range cfg.ExactTables() {
		if _, ok := tables[name]; !ok && cfg.IsDataTable(name) {
			return fmt.Errorf("table %q is not in schema %q of the database, but it is listed under [data] tables; create it, or remove %q from [data] tables (a view or any other object of that name is not a table)", name, schemaName, name)
		}
	}
	return nil
}

// warnMissingParentRows warns when a dumped row references a table of the same
// schema that is not listed under [data]. The dump leaves the referenced row
// out, so plan cannot load the files as they are. It is no error: the user can
// still write the missing rows into the files.
func warnMissingParentRows(w io.Writer, schemaIR *ir.IR, schemaName string) {
	dbSchema, ok := schemaIR.GetSchema(schemaName)
	if !ok {
		return
	}
	for _, name := range slices.Sorted(maps.Keys(dbSchema.Tables)) {
		table := dbSchema.Tables[name]
		if !table.DataManaged || table.IsExternal {
			continue
		}
		for _, constraintName := range slices.Sorted(maps.Keys(table.Constraints)) {
			key := table.Constraints[constraintName]
			if key.Type != ir.ConstraintTypeForeignKey || key.ReferencedSchema != schemaName {
				continue
			}
			parent, ok := dbSchema.Tables[key.ReferencedTable]
			if ok && parent.DataManaged && !parent.IsExternal || !hasReferencingRow(table, key) {
				continue
			}
			fmt.Fprintf(w, "Warning: rows of table %q reference table %q (foreign key %q), whose rows are not in the dump, so plan cannot load it\n"+
				"  Add %q to [data] tables in pgschema.toml, or leave a nullable referencing column out with ignore_columns\n",
				name, key.ReferencedTable, constraintName, key.ReferencedTable)
		}
	}
}

// hasReferencingRow reports whether the dump has a row that the foreign key
// checks: one with a value in every referencing column.
func hasReferencingRow(table *ir.Table, key *ir.Constraint) bool {
	columns := table.DataColumns()
	var indexes []int
	for _, column := range key.Columns {
		i := slices.IndexFunc(columns, func(c *ir.Column) bool { return c.Name == column.Name })
		if i < 0 {
			return false
		}
		indexes = append(indexes, i)
	}
	return slices.ContainsFunc(table.Rows, func(row *ir.Row) bool {
		return !slices.ContainsFunc(indexes, func(i int) bool { return row.Values[i] == nil })
	})
}
