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

// This file holds the checks on the rows of [data] tables that plan can only
// make with the plan database at hand, or with both the current and the
// desired state. The rules a single state must keep are in
// ir.ValidateDataTables.

// dataLoadSettings returns the statements that the plan database session runs
// before it loads the schema files, or "" when [data] lists no table. They pin
// how the text of a row is read, and nothing that another statement of the
// schema files depends on (see ir.DataLoadSettings).
func dataLoadSettings(cfg *ir.DataConfig) string {
	if cfg == nil || len(cfg.Tables) == 0 {
		return ""
	}
	return ir.DataLoadSettings
}

// warnUnmanagedRows warns about every table of the desired state that holds
// rows and that [data] does not manage: loading the schema files left rows in
// it, and those rows are not part of the plan. Any statement can have put them
// there, an INSERT into the table as much as a trigger that fired for a row of
// another one, so the warning names no cause. The table is not listed, or a
// "!" entry excludes it. schema is the schema of the plan database that the
// files were loaded into.
//
// It looks only when [data] lists a table. A project that does not manage rows
// is planned as before: no extra queries, and no warning about rows that were
// never loaded anywhere but the plan database.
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
		if table.DataManaged {
			continue
		}
		// The rows of a partition are reported once, for the partitioned table.
		if table.PartitionOf != "" && table.PartitionOfSchema == schema {
			if _, ok := desiredSchema.Tables[table.PartitionOf]; ok {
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

// rejectRowsChangedByLoad fails when a row of the desired state holds the name
// of the temporary schema that the schema files were loaded into.
//
// The files are rewritten before they are loaded, so that names qualified with
// the target schema resolve in the temporary one. String literals are left
// alone, but a dollar-quoted block is rewritten like a function body, whatever
// it is: a row value written as $$...$$ can come out changed. Every rewrite
// inside such a block puts in the name of the temporary schema, which carries
// a timestamp and random digits and so occurs in no real data. A value built
// from current_schema() holds the name too, as does one that a trigger or a
// default takes from the schema it runs in, and is as wrong.
//
// Call it before the temporary schema is renamed in the IR: the rename does
// not touch rows.
func rejectRowsChangedByLoad(desired *ir.IR, tempSchema string) error {
	desiredSchema, ok := desired.GetSchema(tempSchema)
	if !ok {
		return nil
	}
	for _, name := range slices.Sorted(maps.Keys(desiredSchema.Tables)) {
		table := desiredSchema.Tables[name]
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

// validateDataState checks what takes both states to decide, for every table
// that is listed under [data]. desired must have passed ir.ValidateDataTables
// and name the target schema, not the temporary schema of the plan database.
// It returns the first problem it finds.
//
// The current state is not held to the rules of ir.ValidateDataTables, since a
// plan is how a database that breaks one is repaired. Here it is looked at
// only where the plan cannot repair it, or where a row change computed from it
// would be wrong.
func validateDataState(current, desired *ir.IR, schema string, cfg *ir.DataConfig) error {
	if cfg == nil {
		return nil
	}
	desiredTables := map[string]*ir.Table{}
	desiredSchema, _ := desired.GetSchema(schema)
	if desiredSchema != nil {
		desiredTables = desiredSchema.Tables
	}
	currentTables := map[string]*ir.Table{}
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

	// A table that a pattern selects is in the list as much as one that is
	// named. Without this the plan would drop it, and its rows with it, for
	// being absent from the schema files: the one thing a plan never does to
	// the rows of a listed table (see "has no rows in the schema files"
	// below). Dropping it takes a word in pgschema.toml first.
	for _, name := range slices.Sorted(maps.Keys(currentTables)) {
		if _, ok := desiredTables[name]; !ok && cfg.IsDataTable(name) {
			return fmt.Errorf("table %q is not in the schema files, but it is in the database and [data] tables selects it, so the plan would drop it with its rows; to keep it, add its CREATE TABLE and its rows to the schema files (pgschema dump writes them), and to drop it, exclude it first by adding %q to [data] tables", name, "!"+name)
		}
	}

	for _, name := range slices.Sorted(maps.Keys(desiredTables)) {
		table := desiredTables[name]
		if !cfg.IsDataTable(name) {
			continue
		}
		if table.KeyFromSequence {
			return fmt.Errorf("table %q: a row took its primary key from a sequence: an INSERT in the schema files leaves out a serial or identity key column, and the value it then gets can differ from one plan to the next. Give every row its primary key in the INSERT (pgschema only sees that the sequence was used, which another table that uses the sequence, a failed INSERT or a setval() causes too)", name)
		}
		currentTable, ok := currentTables[name]
		if !ok {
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

	// The schema files cannot show a listed table as partitioned or as a
	// partition, and a plan does not turn either into an ordinary table: for a
	// partitioned table it drops the partitions, and the rows with them. A
	// partition has no primary key of its own in the IR, so it comes first:
	// "has no primary key" would send the user the wrong way.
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

	// Reading the table returns the rows of its INHERITS children too, since
	// ir.RowQuery has no ONLY: a row of a child would be compared as a row of
	// this table, and deleted from it for not being in the schema files. That
	// holds for a child the plan detaches or drops as well, because the rows
	// were read before the plan runs. So every child is an error, and the
	// children go first, in a plan that does not manage the rows.
	if len(current.AllInheritanceChildren) > 0 {
		children := make([]string, len(current.AllInheritanceChildren))
		for i, child := range current.AllInheritanceChildren {
			children[i] = fmt.Sprintf("%q", child.Name)
			if child.Schema != current.Schema {
				children[i] = fmt.Sprintf("%q.%q", child.Schema, child.Name)
			}
		}
		slices.Sort(children)
		return fmt.Errorf("table %q has INHERITS children in the database (%s); [data] tables cannot list a table that other tables inherit from, because reading and changing its rows reaches theirs too. To detach the children (ALTER TABLE ... NO INHERIT) or to drop them, %s", name, strings.Join(children, ", "), leaveOut)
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

	// The schema changes run before the row changes, and PostgreSQL refuses
	// this one for a table that has rows.
	currentColumns := make(map[string]bool, len(current.Columns))
	for _, column := range current.Columns {
		currentColumns[column.Name] = true
	}
	for _, column := range desired.Columns {
		if currentColumns[column.Name] || column.IsNullable || desiredSchema.SuppliesColumn(column) {
			continue
		}
		return fmt.Errorf("table %q has rows (%s), and the schema files add column %q as NOT NULL with no default, which PostgreSQL rejects for a table that has rows: give the column a default, or add it without NOT NULL first and set NOT NULL in a later plan", name, rows, column.Name)
	}
	return nil
}

// rejectForeignKeyActions fails when a row change of the plan would set off a
// foreign key action that changes rows of another table: CASCADE, SET NULL or
// SET DEFAULT. Those rows change with no statement of the plan naming them,
// whether or not their table is listed under [data], so the plan would not
// say what apply does.
//
// It looks at the foreign keys the database has and at the ones the schema
// files have. One that the plan drops blocks like one that it keeps, and so
// does one that it adds. It does not look for a referencing row: the rule
// must not depend on what the other table holds on the day of the plan.
//
// The rule is the same wherever the foreign key is; the way out is not, so
// the error says which state has the action (see foreignKeyActionError).
func rejectForeignKeyActions(changes []diff.DataChange, current, desired *ir.IR, schema string) error {
	currentSchema, inDatabase := current.GetSchema(schema)
	desiredSchema, inFiles := desired.GetSchema(schema)
	for _, change := range changes {
		var currentKeys, desiredKeys []*ir.IncomingForeignKey
		if inDatabase {
			if table, ok := currentSchema.GetTable(change.Table); ok {
				currentKeys = table.IncomingForeignKeys
			}
		}
		if inFiles {
			desiredKeys = desiredSchema.ForeignKeysTo(change.Table)
		}
		events := rowEvents(change)

		for _, key := range currentKeys {
			for _, event := range events {
				action := event.action(key)
				if action == "" {
					continue
				}
				// The action that the same foreign key has in the schema
				// files for this event, if it has one there.
				desiredAction := ""
				if twin := sameForeignKey(desiredKeys, key); twin != nil {
					desiredAction = event.action(twin)
				}
				place := foreignKeyElsewhere
				switch {
				case desiredAction != "":
					place = foreignKeyInBoth
					if desiredAction != action {
						action = fmt.Sprintf("%s (%s in the schema files)", action, desiredAction)
					}
				case key.Schema == schema && hasTable(currentSchema, key.Table):
					// The referencing table is one that the plan manages, so
					// the plan is what takes the action away: it drops the
					// foreign key or its table, or changes the action.
					place = foreignKeyInDatabase
				}
				return foreignKeyActionError(change.Table, event, key, action, place, schema)
			}
		}
		// No foreign key of the database has an action that these row changes
		// set off, so one of the schema files that does is new, or new with
		// this action.
		for _, key := range desiredKeys {
			for _, event := range events {
				if action := event.action(key); action != "" {
					return foreignKeyActionError(change.Table, event, key, action, foreignKeyInFiles, schema)
				}
			}
		}
	}
	return nil
}

func hasTable(dbSchema *ir.Schema, name string) bool {
	_, ok := dbSchema.GetTable(name)
	return ok
}

// sameForeignKey returns the key with the name and the referencing table of
// the given one, or nil.
func sameForeignKey(keys []*ir.IncomingForeignKey, key *ir.IncomingForeignKey) *ir.IncomingForeignKey {
	for _, other := range keys {
		if other.Name == key.Name && other.Schema == key.Schema && other.Table == key.Table {
			return other
		}
	}
	return nil
}

// ForeignKeyAction returns the first action of key that change would fire,
// or "" if it would change no referencing rows. Apply uses the same rule as
// plan on the foreign keys it reads under lock.
func ForeignKeyAction(change diff.DataChange, key *ir.IncomingForeignKey) string {
	for _, event := range rowEvents(change) {
		if action := event.action(key); action != "" {
			return action
		}
	}
	return ""
}

// rowEvent is what a row change does to a table that a foreign key to the
// table can react to: a row is deleted (column is empty), or a column of a
// row is updated.
type rowEvent struct {
	column string
}

// rowEvents returns the events of the row changes of one table, the delete
// first and then the updated columns in order.
func rowEvents(change diff.DataChange) []rowEvent {
	var events []rowEvent
	if change.Deletes {
		events = append(events, rowEvent{})
	}
	for _, column := range change.UpdatedColumns {
		events = append(events, rowEvent{column: column})
	}
	return events
}

// action returns the action of the foreign key that the event sets off, as
// it is written in a CREATE TABLE (ON DELETE CASCADE), or "" when the event
// sets off none that changes rows.
func (e rowEvent) action(key *ir.IncomingForeignKey) string {
	switch {
	case e.column == "" && ir.ChangesRows(key.DeleteRule):
		return "ON DELETE " + key.DeleteRule
	case e.column != "" && ir.ChangesRows(key.UpdateRule) && slices.Contains(key.ReferencedColumns, e.column):
		return "ON UPDATE " + key.UpdateRule
	}
	return ""
}

// foreignKeyPlace says which state has a foreign key with the action that a
// row change sets off, which decides the way out of the error.
type foreignKeyPlace int

const (
	// Both states have it.
	foreignKeyInBoth foreignKeyPlace = iota
	// Only the database has it, and the plan is what takes it away.
	foreignKeyInDatabase
	// Only the database has it, on a table of another schema or one that
	// [ignore] leaves out: the schema files never show it.
	foreignKeyElsewhere
	// Only the schema files have it: the plan adds it.
	foreignKeyInFiles
)

// foreignKeyActionError returns the error for a foreign key whose action a
// row change of its referenced table sets off. The referencing table is named
// with its schema when that is not the managed one.
func foreignKeyActionError(table string, event rowEvent, key *ir.IncomingForeignKey, action string, place foreignKeyPlace, schema string) error {
	referencing := fmt.Sprintf("%q", key.Table)
	if key.Schema != schema {
		referencing = fmt.Sprintf("%q.%q", key.Schema, key.Table)
	}
	changesRows := fmt.Sprintf("PostgreSQL would then change rows of %s that no statement of the plan names", referencing)
	const byHand = "make this row change in the database by hand: the next plan then has nothing left to do for it"

	var where, wayOut string
	switch place {
	case foreignKeyInBoth:
		wayOut = changesRows + ". Change the action of the foreign key to NO ACTION or RESTRICT in a plan of its own, before this row change, or " + byHand
	case foreignKeyInDatabase:
		where = "in the database "
		wayOut = fmt.Sprintf("The schema files drop that foreign key or change its action, but a row change is planned only once the database has no such action. Make the foreign key change in a plan of its own first, with table %q left out of [data] tables, and list the table afterwards", table)
	case foreignKeyElsewhere:
		where = "in the database "
		wayOut = changesRows + ". Change the action of the foreign key to NO ACTION or RESTRICT, or " + byHand
	case foreignKeyInFiles:
		where = "in the schema files "
		wayOut = "The plan adds that foreign key, or gives it that action, before it changes rows, and " + changesRows + ". Leave the foreign key as the database has it for now (out of the schema files, if it is new), apply this row change, and add the foreign key or the action in the next plan"
	}

	did, referenced := "deletes rows", "the table"
	if event.column != "" {
		did, referenced = fmt.Sprintf("updates column %q", event.column), "the column"
	}
	return fmt.Errorf("table %q: the plan %s, and %sforeign key %q of table %s references %s with %s. %s",
		table, did, where, key.Name, referencing, referenced, action, wayOut)
}
