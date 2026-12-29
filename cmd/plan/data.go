package plan

import (
	"context"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"

	"github.com/pgplex/pgschema/cmd/util"
	"github.com/pgplex/pgschema/internal/diff"
	"github.com/pgplex/pgschema/ir"
)

// Pin the plan database session settings only when the project manages rows.
func dataLoadSettings(cfg *ir.DataConfig) string {
	if cfg == nil || len(cfg.Tables) == 0 {
		return ""
	}
	return ir.DataLoadSettings
}

// Warn when loading the schema files left rows outside [data]. Even a trigger
// or a CREATE TABLE AS can produce these rows, so check the plan database
// before dropping its temporary schema. No extra queries without [data].
func warnUnmanagedRows(ctx context.Context, w io.Writer, planDB *util.ConnectionConfig, desired *ir.IR, schema string, cfg *ir.DataConfig) error {
	if cfg == nil || len(cfg.Tables) == 0 {
		return nil
	}
	desiredSchema, ok := desired.GetSchema(schema)
	if !ok {
		return nil
	}

	var unmanaged []*ir.Table
	for _, name := range slices.Sorted(maps.Keys(desiredSchema.Tables)) {
		table := desiredSchema.Tables[name]
		if table.IsExternal || table.DataManaged {
			continue
		}
		// The rows of a partition are reported once, for the partitioned table.
		if table.PartitionOf != "" && table.PartitionOfSchema == schema {
			if parent := desiredSchema.Tables[table.PartitionOf]; parent != nil && !parent.IsExternal {
				continue
			}
		}
		unmanaged = append(unmanaged, table)
	}
	if len(unmanaged) == 0 {
		return nil
	}

	conn, err := util.Connect(planDB)
	if err != nil {
		return fmt.Errorf("failed to connect to the plan database to look for rows of tables not listed under [data]: %w", err)
	}
	defer conn.Close()

	for _, table := range unmanaged {
		// ONLY: the rows of an INHERITS child are its own, not its parent's. A
		// partitioned table holds no rows itself.
		only := "ONLY "
		if table.IsPartitioned {
			only = ""
		}
		query := fmt.Sprintf("SELECT EXISTS (SELECT 1 FROM %s%s.%s)", only, ir.QuoteIdentifier(schema), ir.QuoteIdentifier(table.Name))
		var hasRows bool
		if err := conn.QueryRowContext(ctx, query).Scan(&hasRows); err != nil {
			return fmt.Errorf("failed to look for rows of table %q in the plan database: %w", table.Name, err)
		}
		if hasRows {
			fmt.Fprintf(w, "Warning: rows for table %q are not managed: loading the schema files leaves rows in the table, and they are not part of the plan\n  pgschema plans rows only for the tables that [data] tables in pgschema.toml selects; change that list to manage these rows\n", table.Name)
		}
	}
	return nil
}

// warnListedTablesWithoutRows names the listed tables that the schema files
// give no rows, which is easy to do by leaving out the file that holds them. It
// runs after validateDataState, which refuses to empty a table: the table is
// new or empty in the database, and nothing is lost.
func warnListedTablesWithoutRows(w io.Writer, desired *ir.IR, schema string) {
	desiredSchema, ok := desired.GetSchema(schema)
	if !ok {
		return
	}
	for _, name := range slices.Sorted(maps.Keys(desiredSchema.Tables)) {
		table := desiredSchema.Tables[name]
		if table.IsExternal || !table.DataManaged || len(table.Rows) > 0 {
			continue
		}
		fmt.Fprintf(w, "Warning: table %q is listed under [data], but the schema files have no rows for it\n  If it should have rows, check that the schema files include its INSERT statements (with several files, the \\i line of the file that holds them)\n", name)
	}
}

// Check before renaming the temporary schema in the IR. Its generated name in
// a value can come from rewriting a dollar-quoted literal, current_schema(),
// or a default or trigger evaluated in the plan database.
func rejectRowsChangedByLoad(desired *ir.IR, tempSchema string) error {
	desiredSchema, ok := desired.GetSchema(tempSchema)
	if !ok {
		return nil
	}
	for _, name := range slices.Sorted(maps.Keys(desiredSchema.Tables)) {
		table := desiredSchema.Tables[name]
		if table.IsExternal || !table.DataManaged {
			continue
		}
		columns := table.DataColumns()
		for _, row := range table.Rows {
			for i, value := range row.Values {
				if value == nil || !strings.Contains(*value, tempSchema) {
					continue
				}
				return fmt.Errorf("table %q: the value of column %q in the row with primary key (%s) was changed while loading the schema files: it names the temporary schema they are loaded into. pgschema rewrites schema names inside a dollar-quoted string ($$...$$) as it does in a function body; write the value as an ordinary string ('...') instead. A value that comes from current_schema(), or from a trigger or a default that records the name of the schema, cannot be managed",
					table.Name, columns[i].Name, primaryKeyText(table, row))
			}
		}
	}
	return nil
}

// primaryKeyText returns the primary key values of a row, in key order.
func primaryKeyText(table *ir.Table, row *ir.Row) string {
	columns := table.DataColumns()
	var values []string
	for _, key := range table.PrimaryKeyColumns() {
		i := slices.IndexFunc(columns, func(column *ir.Column) bool { return column.Name == key })
		if i < 0 || row.Values[i] == nil {
			continue
		}
		values = append(values, *row.Values[i])
	}
	return strings.Join(values, ", ")
}

// validateDataState follows ir.ValidateDataTables on the desired schema.
// A plan can repair a current table that fails those checks, so only reject
// differences that cannot safely be handled in the same plan as the rows.
func validateDataState(current, desired *ir.IR, schema string, cfg *ir.DataConfig) error {
	if cfg == nil || len(cfg.Tables) == 0 {
		return nil
	}
	var desiredTables map[string]*ir.Table
	desiredSchema, _ := desired.GetSchema(schema)
	if desiredSchema != nil {
		desiredTables = desiredSchema.Tables
	}
	var currentTables map[string]*ir.Table
	if currentSchema, ok := current.GetSchema(schema); ok {
		currentTables = currentSchema.Tables
	}

	// A pattern may match nothing. A name is a statement that the table
	// exists, unless a later "!" entry takes it back.
	for _, name := range cfg.ExactTables() {
		if _, ok := desiredTables[name]; !ok && cfg.IsDataTable(name) {
			return fmt.Errorf("table %q is not in the schema files, but it is listed under [data] tables; add its CREATE TABLE to the schema files, or remove %q from [data] tables (a view or any other object of that name is not a table)", name, name)
		}
	}

	// Dropping a table selected by a wildcard also drops its rows. Require
	// an explicit exclusion first, even when it happens to be empty.
	for _, name := range slices.Sorted(maps.Keys(currentTables)) {
		if currentTables[name].IsExternal {
			continue
		}
		if _, ok := desiredTables[name]; !ok && cfg.IsDataTable(name) {
			return fmt.Errorf("table %q is not in the schema files, but it is in the database and [data] tables selects it, so the plan would drop it with its rows; to keep it, add its CREATE TABLE and its rows to the schema files (pgschema dump writes them), and to drop it, exclude it first by adding %q to [data] tables", name, "!"+name)
		}
	}

	for _, name := range slices.Sorted(maps.Keys(desiredTables)) {
		table := desiredTables[name]
		if table.IsExternal || !cfg.IsDataTable(name) {
			continue
		}
		if table.KeyFromSequence {
			return fmt.Errorf("table %q: a row took its primary key from a sequence: an INSERT in the schema files leaves out a serial or identity key column, and the value it then gets can differ from one plan to the next. Give every row its primary key in the INSERT (pgschema only sees that the sequence was used, which another table that uses the sequence, a failed INSERT or a setval() causes too)", name)
		}
		currentTable, ok := currentTables[name]
		if !ok || currentTable.IsExternal {
			continue
		}
		if err := validateDataTableChange(currentTable, table, desiredSchema); err != nil {
			return err
		}
	}
	return nil
}

// validateDataTableChange checks a listed table that is in both states.
func validateDataTableChange(current, desired *ir.Table, desiredSchema *ir.Schema) error {
	name := desired.Name
	const leaveOut = "make that change in a plan of its own, with the table left out of [data] tables, and list the table afterwards"

	// Check partitions first. A partition has no primary key in the IR, and
	// dropping partitions to make an ordinary table would lose their rows.
	if current.PartitionOf != "" {
		return fmt.Errorf("table %q is a partition of %q in the database; [data] tables cannot list a partition. To turn it into a table of its own, %s", name, current.PartitionOf, leaveOut)
	}
	if current.IsPartitioned {
		return fmt.Errorf("table %q is partitioned in the database and an ordinary table in the schema files; [data] tables cannot list a partitioned table, and a plan does not move its rows into an ordinary one. To replace the table, %s", name, leaveOut)
	}

	// Rows are matched by primary key across the two states, as text. Without
	// a key in the database its rows were not read at all.
	currentKey, desiredKey := current.PrimaryKeyColumns(), desired.PrimaryKeyColumns()
	if len(currentKey) == 0 {
		return fmt.Errorf("table %q has no primary key in the database; the rows of a table listed under [data] are matched by primary key, in the database as in the schema files. To add the key, %s", name, leaveOut)
	}
	if !slices.Equal(currentKey, desiredKey) {
		return fmt.Errorf("table %q: the primary key is (%s) in the database and (%s) in the schema files; the rows of a table listed under [data] are matched by primary key, so a plan cannot change it. To change the key, %s",
			name, strings.Join(currentKey, ", "), strings.Join(desiredKey, ", "), leaveOut)
	}
	for _, key := range desiredKey {
		currentType, desiredType := current.DataKeyType(key), desired.DataKeyType(key)
		if currentType != desiredType {
			return fmt.Errorf("table %q: primary key column %q has type %s in the database and %s in the schema files; the rows of a table listed under [data] are matched by the text of their primary key, so a plan cannot change its type. To change the type, %s",
				name, key, currentType, desiredType, leaveOut)
		}
	}

	// Inspection uses ONLY, but an UPDATE or DELETE can still reach children.
	if len(current.AllInheritanceChildren) > 0 {
		children := make([]string, len(current.AllInheritanceChildren))
		for i, child := range current.AllInheritanceChildren {
			children[i] = fmt.Sprintf("%q", child.Name)
			if child.Schema != current.Schema {
				children[i] = fmt.Sprintf("%q.%q", child.Schema, child.Name)
			}
		}
		slices.Sort(children)
		return fmt.Errorf("table %q has INHERITS children in the database (%s); [data] tables cannot list a table that other tables inherit from, because an UPDATE or DELETE can also change their rows. To detach the children (ALTER TABLE ... NO INHERIT) or to drop them, %s", name, strings.Join(children, ", "), leaveOut)
	}

	if len(current.Rows) == 0 {
		return nil
	}
	rows := fmt.Sprintf("%d in the database", len(current.Rows))

	// Never "delete everything": an empty table in the schema files is far
	// more often a table whose rows were not written down yet.
	if len(desired.Rows) == 0 {
		return fmt.Errorf("table %q has no rows in the schema files, but %s; pgschema does not empty a table listed under [data]. Run pgschema dump to write the rows of the database into the schema files, or remove the table from [data] tables", name, rows)
	}

	// Check the definition used before the backfill. Even if we can defer
	// the column's NOT NULL, its domain may itself prohibit NULL.
	currentColumns := make(map[string]bool, len(current.Columns))
	for _, column := range current.Columns {
		currentColumns[column.Name] = true
	}
	for _, column := range desired.Columns {
		if currentColumns[column.Name] || desiredSchema.CanOmitDataColumn(diff.DataColumnForAdd(desired, column)) {
			continue
		}
		return fmt.Errorf("table %q has rows (%s), and the schema files add column %q as NOT NULL with no default. The column or its domain would reject NULL before the row changes run. Give the column a default or use a nullable type and column until the rows are populated", name, rows, column.Name)
	}
	return nil
}
