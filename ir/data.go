package ir

import (
	"context"
	"database/sql"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/pgplex/pgschema/ir/queries"
)

// DataConfig is the [data] table of pgschema.toml.
type DataConfig struct {
	// Tables lists the tables whose rows pgschema manages, as unqualified names
	// or glob patterns. They follow the rules of the [ignore] patterns: "*" is
	// a wildcard and a leading "!" excludes.
	Tables []string `toml:"tables,omitempty"`

	// IgnoreColumns lists the columns pgschema never reads or writes. "column"
	// applies to every listed table, "table.column" to that table only. Both
	// parts are exact names, not patterns.
	IgnoreColumns []string `toml:"ignore_columns,omitempty"`
}

// IsDataTable reports whether pgschema manages the rows of the table.
func (c *DataConfig) IsDataTable(table string) bool {
	if c == nil {
		return false
	}
	return matchPatterns(table, c.Tables)
}

// IgnoresColumn reports whether the column of a listed table is left alone.
// It does not check that the table is listed.
func (c *DataConfig) IgnoresColumn(table, column string) bool {
	if c == nil {
		return false
	}
	for _, entry := range c.IgnoreColumns {
		if ignoreColumnsEntryNames(entry, table, column) {
			return true
		}
	}
	return false
}

// ignoreColumnsEntryNames reports whether one ignore_columns entry names the
// column of the table. Nothing in an entry is a pattern.
func ignoreColumnsEntryNames(entry, table, column string) bool {
	entryTable, entryColumn, qualified := strings.Cut(entry, ".")
	if !qualified {
		return entry == column
	}
	return entryTable == table && entryColumn == column
}

// ExactTables returns the tables entries that name one table: those with no
// wildcard and no leading "!".
func (c *DataConfig) ExactTables() []string {
	if c == nil {
		return nil
	}
	var tables []string
	for _, entry := range c.Tables {
		if strings.HasPrefix(entry, "!") || strings.Contains(entry, "*") {
			continue
		}
		tables = append(tables, entry)
	}
	return tables
}

// Validate checks the syntax of the entries. It does not look at any database.
func (c *DataConfig) Validate() error {
	if c == nil {
		return nil
	}
	for _, entry := range c.Tables {
		if entry == "" {
			return fmt.Errorf("[data] tables: entry %q is empty", entry)
		}
		name := strings.TrimPrefix(entry, "!")
		if hasOuterSpace(entry) || hasOuterSpace(name) {
			return fmt.Errorf("[data] tables: entry %q has leading or trailing whitespace", entry)
		}
		if name == "" {
			return fmt.Errorf("[data] tables: entry %q has no table name after \"!\"", entry)
		}
		if strings.Contains(name, ".") {
			return fmt.Errorf("[data] tables: entry %q must be an unqualified table name, without a schema", entry)
		}
		// The patterns are matched with filepath.Match, where these are special
		// too, and a malformed pattern such as "ref_[a" would match nothing.
		if strings.ContainsAny(name, `?[]\`) {
			return fmt.Errorf("[data] tables: entry %q contains one of ? [ ] \\, but \"*\" is the only wildcard", entry)
		}
	}
	for _, entry := range c.IgnoreColumns {
		if entry == "" {
			return fmt.Errorf("[data] ignore_columns: entry %q is empty", entry)
		}
		table, column, qualified := strings.Cut(entry, ".")
		if !qualified {
			if hasOuterSpace(entry) {
				return fmt.Errorf("[data] ignore_columns: entry %q has leading or trailing whitespace", entry)
			}
			continue
		}
		if hasOuterSpace(table) || hasOuterSpace(column) {
			return fmt.Errorf("[data] ignore_columns: entry %q has whitespace around the table or column name", entry)
		}
		if table == "" || column == "" || strings.Contains(column, ".") {
			return fmt.Errorf("[data] ignore_columns: entry %q must be \"column\" or \"table.column\"", entry)
		}
	}
	return nil
}

// hasOuterSpace reports whether s starts or ends with whitespace.
func hasOuterSpace(s string) bool {
	return strings.TrimSpace(s) != s
}

// MaxDataRows is the most rows a table listed under [data] may have. The rows
// are held in memory and compared one by one, which suits config tables only.
const MaxDataRows = 10000

// Row is one row of a table listed under [data]. Values has one entry per
// column of Table.DataColumns, in that order, holding the text PostgreSQL
// prints for the value under DataSessionSettings. A nil entry is SQL NULL; an
// empty string is the empty string.
type Row struct {
	Values []*string
}

// DataColumns returns the columns whose values make up a row, in position
// order: every column except the generated ones, which cannot be written, and
// the ones in IgnoredDataColumns, which must not be read.
func (t *Table) DataColumns() []*Column {
	columns := make([]*Column, 0, len(t.Columns))
	for _, column := range t.columnsByPosition() {
		if column.IsGenerated || slices.Contains(t.IgnoredDataColumns, column.Name) {
			continue
		}
		columns = append(columns, column)
	}
	return columns
}

// columnsByPosition returns the columns in position order, leaving t.Columns
// as it is.
func (t *Table) columnsByPosition() []*Column {
	columns := slices.Clone(t.Columns)
	sort.SliceStable(columns, func(a, b int) bool { return columns[a].Position < columns[b].Position })
	return columns
}

// PrimaryKeyColumns returns the names of the primary key columns in key order,
// or nil when the table has no primary key.
func (t *Table) PrimaryKeyColumns() []string {
	for _, constraint := range t.Constraints {
		if constraint.Type != ConstraintTypePrimaryKey {
			continue
		}
		columns := slices.Clone(constraint.Columns)
		sort.SliceStable(columns, func(a, b int) bool { return columns[a].Position < columns[b].Position })
		names := make([]string, len(columns))
		for i, column := range columns {
			names[i] = column.Name
		}
		return names
	}
	return nil
}

// DataKeyType returns the type of a column in one spelling for both states of
// a plan, so that the type of a primary key column can be compared across
// them. The two states spell a type of the managed schema differently when the
// name of the schema needs quoting: an inspected database quotes it, and the
// desired state got it as plain text when the temporary schema was renamed
// ("My Schema".status and My Schema.status; see normalizeSchemaNames in
// cmd/plan). It returns "" for a column the table does not have.
func (t *Table) DataKeyType(column string) string {
	for _, candidate := range t.Columns {
		if candidate.Name != column {
			continue
		}
		if rest, ok := strings.CutPrefix(candidate.DataType, t.Schema+"."); ok {
			return QuoteIdentifier(t.Schema) + "." + rest
		}
		return candidate.DataType
	}
	return ""
}

// The settings that rows depend on, each written once with the value it is
// pinned to. The three lists below are made of these slices.

// dataTextSettings decide both how a value is printed as text and how that
// text is read back.
var dataTextSettings = []string{
	"client_encoding = 'UTF8'",
	"lc_monetary = 'C'",
}

// dataOutputSettings decide how a value is printed as text. row_security is
// among them because it decides which rows there are to print, or to change.
// Text printed under these settings reads back as the same value under any
// other: a time carries its zone, a date starts with the year, an interval
// has a sign wherever one is needed.
var dataOutputSettings = []string{
	"row_security = off",
	"TimeZone = 'UTC'",
	"DateStyle = 'ISO, MDY'",
	"IntervalStyle = 'postgres'",
	"bytea_output = 'hex'",
	"extra_float_digits = 3",
}

// dataInputSettings decide how text is read and not how a value is printed:
// whether an xml value is a document or content, and whether NULL in an array
// literal is a NULL element or the string.
var dataInputSettings = []string{
	"xmloption = content",
	"array_nulls = on",
}

// standardConformingStrings turns standard_conforming_strings on where the
// server has it; %t says whether for the transaction only. PostgreSQL 19
// accepts no other value, and a later version may drop the setting, where a
// plain SET would fail. Under off, a backslash in an ordinary string literal
// is an escape, and '\\' is one backslash and not two. It belongs with
// dataInputSettings.
const standardConformingStrings = `SELECT pg_catalog.set_config('standard_conforming_strings', 'on', %t) ` +
	`WHERE EXISTS (SELECT 1 FROM pg_catalog.pg_settings WHERE name = 'standard_conforming_strings')`

// DataSessionSettings pins the settings that change how a value is printed as
// text, so that rows read from the plan database and from the target database
// are comparable whatever either one is configured to. row_security is off, as
// in pg_dump, so that a role subject to row-level security fails instead of
// reading part of a table.
//
// Two kinds of value are still not comparable as text. The OID-alias types
// (regclass, regtype, regproc and the like) print a name that depends on
// search_path, on quote_all_identifiers and on the schema the object is in,
// which differs in the plan database; a table with such a column is rejected
// before its rows are compared. A type with a user-defined cast to text is
// read through that cast.
//
// Run it inside a transaction: SET LOCAL lasts until the transaction ends.
var DataSessionSettings = setStatements("SET LOCAL", dataTextSettings, dataOutputSettings)

// DataLoadSettings pins, for the session that loads the schema files into the
// plan database, the settings that decide how the text of a row is read back:
// '12,50' is a different amount of money under another lc_monetary, and
// '{a,NULL}' a different array under array_nulls = off. With them a row that
// dump wrote is the same row in any plan database.
//
// It is the shorter list on purpose. The session runs every statement of the
// schema files, and a table that is not listed under [data] must come out as
// it does without [data]. So nothing is pinned that an ordinary statement
// depends on under a default configuration: under a pinned TimeZone or
// DateStyle the literal of a column default or of a CHECK constraint would
// mean something else than it does in the target database, and the plan would
// change it; under row_security = off a statement that touches a table whose
// policies apply to the plan user would fail. Nor do rows need those: text
// printed under dataOutputSettings reads back the same under any setting of
// them.
//
// A literal the pins do not cover, such as a timestamptz without a zone or
// the date '01/02/2024', is therefore read by the plan database's own
// settings, in an INSERT like in the CREATE TABLE next to it.
var DataLoadSettings = setStatements("SET", dataTextSettings, dataInputSettings) +
	";\n" + fmt.Sprintf(standardConformingStrings, false)

// DataWriteSettings pins every setting for the transaction that changes the
// rows of the target database: those of DataLoadSettings, under which the
// text of the plan is read as it was in the plan database, and those of
// DataSessionSettings. Of the latter row_security = off is the one that
// matters: an UPDATE or DELETE would otherwise skip the rows that a policy
// hides, without a word. The others are pinned so that the transaction reads
// the rows it checks as plan read them.
//
// Run it inside a transaction: SET LOCAL lasts until the transaction ends.
var DataWriteSettings = setStatements("SET LOCAL", dataTextSettings, dataOutputSettings, dataInputSettings) +
	";\n" + fmt.Sprintf(standardConformingStrings, true)

// setStatements returns one statement for each setting, separated by ";".
func setStatements(set string, settings ...[]string) string {
	var statements []string
	for _, setting := range slices.Concat(settings...) {
		statements = append(statements, set+" "+setting)
	}
	return strings.Join(statements, ";\n")
}

// RowQuery returns the SELECT that reads the data columns of a table as text,
// ordered by primary key. The table must have a primary key.
//
// The cast names pg_catalog.text, because a type called text earlier on the
// search_path would otherwise be the one cast to.
//
// The key columns are qualified with the table name, so that they order by
// their own type. A bare name in ORDER BY resolves to the output column of
// that name first, which here is the text of the value: 10 would sort before
// 2, in an order that depends on the collation of the database.
func RowQuery(table *Table) string {
	var columns []string
	for _, column := range table.DataColumns() {
		columns = append(columns, column.Name)
	}
	return rowQuery(table.Schema, table.Name, columns, table.PrimaryKeyColumns())
}

func rowQuery(schema, table string, columns, key []string) string {
	selects := make([]string, len(columns))
	for i, column := range columns {
		selects[i] = QuoteIdentifier(column) + "::pg_catalog.text"
	}
	orderBy := make([]string, len(key))
	for i, name := range key {
		orderBy[i] = QuoteIdentifier(table) + "." + QuoteIdentifier(name)
	}
	return fmt.Sprintf("SELECT %s FROM %s.%s ORDER BY %s",
		strings.Join(selects, ", "),
		QuoteIdentifier(schema), QuoteIdentifier(table),
		strings.Join(orderBy, ", "))
}

// dataTables marks the tables of the inspected schema that are listed under
// [data] and returns the ones whose rows can be read, in name order. A listed
// table without a primary key is marked but not returned: there is no key to
// order its rows by. It runs no query.
//
// Tables matched by [ignore] are not in the IR and so are never marked.
func (i *Inspector) dataTables(schema *IR, targetSchema string) []*Table {
	if i.DataConfig == nil || len(i.DataConfig.Tables) == 0 {
		return nil
	}
	dbSchema, ok := schema.Schemas[targetSchema]
	if !ok {
		return nil
	}

	names := make([]string, 0, len(dbSchema.Tables))
	for name := range dbSchema.Tables {
		if i.DataConfig.IsDataTable(name) {
			names = append(names, name)
		}
	}
	sort.Strings(names)

	var readable []*Table
	for _, name := range names {
		table := dbSchema.Tables[name]
		table.DataManaged = true
		for _, column := range table.columnsByPosition() {
			if i.DataConfig.IgnoresColumn(name, column.Name) {
				table.IgnoredDataColumns = append(table.IgnoredDataColumns, column.Name)
			}
		}
		if len(table.PrimaryKeyColumns()) > 0 {
			readable = append(readable, table)
		}
	}
	return readable
}

// loadDataRows reads the rows of the tables listed under [data] into
// Table.Rows. It needs the columns and constraints of every table. When there
// is no table to read it issues no query.
func (i *Inspector) loadDataRows(ctx context.Context, schema *IR, targetSchema string) error {
	tables := i.dataTables(schema, targetSchema)
	if len(tables) == 0 {
		return nil
	}
	// A plan database is inspected in a temporary schema that stands in for
	// the managed one. What is read besides the rows depends on which of the
	// two this is: see readDataRows.
	planDatabase := i.managedSchema != targetSchema
	return traced(ctx, "data rows", func(ctx context.Context) error {
		return i.readDataRows(ctx, tables, planDatabase)
	})
}

// readDataRows reads every table inside one transaction. REPEATABLE READ gives
// all of them the same snapshot, and the transaction confines the SET LOCAL
// settings to this read, so the pooled connection goes back unchanged.
//
// What else it reads depends on the database:
//
//   - In a plan database it sets Table.KeyFromSequence (see keyFromSequence).
//     A sequence shows that a key was drawn from it only where it is new, as
//     it is after the schema files were loaded. In a target database the
//     sequences have been in use all along, and a role that may read the
//     table need not have a privilege on them.
//   - In a target database it sets Table.IncomingForeignKeys from the catalog
//     (see IncomingForeignKeys). The foreign keys of a plan database are the
//     ones of the schema files, which are in the IR (see Schema.ForeignKeysTo).
func (i *Inspector) readDataRows(ctx context.Context, tables []*Table, planDatabase bool) error {
	start := time.Now()
	sqlTx, err := i.conn.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return fmt.Errorf("failed to begin the transaction that reads rows: %w", err)
	}
	defer sqlTx.Rollback()
	tx := &tracingDB{inner: sqlTx}
	tx.record(ctx, "BEGIN ISOLATION LEVEL REPEATABLE READ READ ONLY", start)

	if _, err := tx.ExecContext(ctx, DataSessionSettings); err != nil {
		return fmt.Errorf("failed to set the session settings for reading rows: %w", err)
	}

	for _, table := range tables {
		if err := checkDataTableRead(ctx, tx, table); err != nil {
			return err
		}
		rows, err := readTableRows(ctx, tx, table)
		if err != nil {
			return err
		}
		table.Rows = rows
		if planDatabase {
			if table.KeyFromSequence, err = keyFromSequence(ctx, tx, table); err != nil {
				return err
			}
		}
	}
	if planDatabase {
		return nil
	}
	return readIncomingForeignKeys(ctx, tx, tables)
}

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

// readIncomingForeignKeys sets Table.IncomingForeignKeys of the tables, which
// are in one schema.
func readIncomingForeignKeys(ctx context.Context, tx queries.DBTX, tables []*Table) error {
	byName := make(map[string]*Table, len(tables))
	for _, table := range tables {
		byName[table.Name] = table
	}
	keys, err := IncomingForeignKeys(ctx, tx, tables[0].Schema, slices.Sorted(maps.Keys(byName)))
	if err != nil {
		return err
	}
	for _, key := range keys {
		table := byName[key.ReferencedTable]
		table.IncomingForeignKeys = append(table.IncomingForeignKeys, key)
	}
	return nil
}

// columnCountQuery counts the columns a table has. $1 is the table, qualified
// and quoted. pg_attribute lists them all, whatever the reader may select.
const columnCountQuery = `SELECT pg_catalog.count(*) FROM pg_catalog.pg_attribute WHERE attrelid = $1::pg_catalog.regclass AND attnum > 0 AND NOT attisdropped`

// keyCastQuery reports whether the type of a column has a cast to text that
// runs a function of the user's own. $1 is the table, qualified and quoted,
// and $2 the name of the column as it is. A cast that PostgreSQL ships has an
// OID below 16384. One declared WITH INOUT or WITHOUT FUNCTION gives the text
// the output function gives, and is no different from having none.
const keyCastQuery = `SELECT EXISTS (
    SELECT 1
    FROM pg_catalog.pg_attribute a
    JOIN pg_catalog.pg_cast c ON c.castsource = a.atttypid
    WHERE a.attrelid = $1::pg_catalog.regclass AND a.attname = $2 AND NOT a.attisdropped
      AND c.casttarget = 'pg_catalog.text'::pg_catalog.regtype
      AND c.castmethod = 'f' AND c.oid >= 16384)`

// checkDataTableRead makes sure the rows of a table can be read for what they
// are, before they are read.
//
// The columns of the IR come from information_schema.columns, which leaves
// out a column the reader holds no privilege on. RowQuery would then not ask
// for it, PostgreSQL would have nothing to refuse, and the rows would be
// compared and written without the column.
//
// The values are read with a cast to text (see RowQuery), and a cast function
// of the user's own for the type of a primary key column decides the text the
// rows are matched by: it can give two keys the same text, and it is not there
// in a plan database, which has only what the schema files create. For the
// other columns such a cast is a known limitation.
func checkDataTableRead(ctx context.Context, tx queries.DBTX, table *Table) error {
	qualified := QuoteIdentifier(table.Schema) + "." + QuoteIdentifier(table.Name)

	var columns int
	if err := tx.QueryRowContext(ctx, columnCountQuery, qualified).Scan(&columns); err != nil {
		return fmt.Errorf("failed to count the columns of table %q: %w", table.Name, err)
	}
	if columns != len(table.Columns) {
		return fmt.Errorf("table %q: the database user sees %d of its %d columns; reading the rows of a table listed under [data] needs the SELECT privilege on the whole table, not on some of its columns", table.Name, len(table.Columns), columns)
	}

	for _, column := range table.PrimaryKeyColumns() {
		var cast bool
		if err := tx.QueryRowContext(ctx, keyCastQuery, qualified, column).Scan(&cast); err != nil {
			return fmt.Errorf("failed to look for a cast to text of primary key column %q of table %q: %w", column, table.Name, err)
		}
		if cast {
			return fmt.Errorf("table %q: primary key column %q has a type with a user-defined cast to text (CREATE CAST ... WITH FUNCTION); the rows of a table listed under [data] are matched by the text of their primary key, which that function decides. Drop the cast, or remove the table from [data] tables", table.Name, column)
		}
	}
	return nil
}

// keyFromSequenceQuery reports whether the sequence that a column owns has
// handed out a value. $1 is the table, qualified and quoted, and $2 the name
// of the column as it is. A serial or identity column owns its sequence. For
// a column that owns none pg_get_serial_sequence returns NULL, and for a
// sequence that was never used pg_sequence_last_value does; both give false.
const keyFromSequenceQuery = `SELECT pg_catalog.pg_sequence_last_value(pg_catalog.pg_get_serial_sequence($1, $2)::pg_catalog.regclass) IS NOT NULL`

// keyFromSequence reports whether a primary key column of the table took a
// value from its sequence. The sequences must be new, as they are after the
// schema files were loaded into a plan database: then one that has handed out
// a value did so for a row that an INSERT wrote without its key, and the key
// that row gets can differ from one load to the next.
//
// It is a heuristic, and looks at the sequence, not at the rows: a setval() in
// the schema files reports a key that was not drawn, and an ALTER SEQUENCE ...
// RESTART after the INSERTs hides one that was. A sequence the column does not
// own, as in DEFAULT nextval('shared_seq'), is not looked at.
func keyFromSequence(ctx context.Context, tx queries.DBTX, table *Table) (bool, error) {
	qualified := QuoteIdentifier(table.Schema) + "." + QuoteIdentifier(table.Name)
	for _, column := range table.PrimaryKeyColumns() {
		var drawn bool
		if err := tx.QueryRowContext(ctx, keyFromSequenceQuery, qualified, column).Scan(&drawn); err != nil {
			return false, fmt.Errorf("failed to read the sequence of primary key column %q of table %q: %w", column, table.Name, err)
		}
		if drawn {
			return true, nil
		}
	}
	return false, nil
}

// readTableRows reads the rows of one table. It asks for one row more than
// MaxDataRows, which is enough to tell that the table is over the limit.
func readTableRows(ctx context.Context, tx queries.DBTX, table *Table) ([]*Row, error) {
	return readRows(ctx, tx, table.Name, RowQuery(table), len(table.DataColumns()))
}

func readRows(ctx context.Context, tx queries.DBTX, table, query string, width int) ([]*Row, error) {
	query = fmt.Sprintf("%s LIMIT %d", query, MaxDataRows+1)

	result, err := tx.QueryContext(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("failed to read rows of table %q: %w", table, err)
	}
	defer result.Close()

	rows := []*Row{}
	for result.Next() {
		if len(rows) == MaxDataRows {
			return nil, fmt.Errorf("table %q has more than %d rows; tables listed under [data] are limited to %d rows", table, MaxDataRows, MaxDataRows)
		}
		scanned := make([]sql.NullString, width)
		targets := make([]any, width)
		for i := range scanned {
			targets[i] = &scanned[i]
		}
		if err := result.Scan(targets...); err != nil {
			return nil, fmt.Errorf("failed to read rows of table %q: %w", table, err)
		}
		row := &Row{Values: make([]*string, width)}
		for i, value := range scanned {
			if value.Valid {
				row.Values[i] = &value.String
			}
		}
		rows = append(rows, row)
	}
	if err := result.Err(); err != nil {
		return nil, fmt.Errorf("failed to read rows of table %q: %w", table, err)
	}
	return rows, nil
}

// dataKeyTypes are the built-in types a primary key column of a table listed
// under [data] may have, as the inspector spells them in Column.DataType:
// varchar(n) is "varchar" and char(n) is "character". An enum of the inspected
// schema is allowed too. Rows are matched by the text of their key values, and
// v1 accepts no other type for them: a domain is rejected whatever it is over.
var dataKeyTypes = []string{"smallint", "integer", "bigint", "text", "varchar", "character", "uuid", "boolean", "date"}

// dataKeyTypesText names the allowed key types the way a user writes them.
const dataKeyTypesText = "smallint, integer, bigint, text, varchar, char, uuid, boolean, date or an enum of the same schema"

// oidAliasTypes print the name of the object an OID refers to. The name depends
// on the search_path and on the schema the object is in, which differs in the
// plan database (see DataSessionSettings); a role or a database need not exist
// there at all. regdatabase is new in PostgreSQL 19.
var oidAliasTypes = []string{
	"regclass", "regtype", "regproc", "regprocedure", "regoper", "regoperator",
	"regnamespace", "regrole", "regconfig", "regdictionary", "regcollation",
	"regdatabase",
}

// ValidateDataTables checks that pgschema can manage the rows of every table
// of the schema that is listed under [data], and that every ignore_columns
// entry names a column of one of them. It returns the first problem it finds.
//
// It checks one database state, and that must be a state the user writes: the
// desired state in plan, the inspected database in dump. It must not run on
// the current state in plan. A target database that breaks a rule is repaired
// by a plan, and that plan could not be made.
//
// What needs no database is checked when pgschema.toml is loaded: the syntax
// of the entries, and that no table is both listed by name and ignored. A
// foreign key hidden by [ignore] constraints is not in the IR, so the
// inspector reports it (see ignoredForeignKeyError).
func ValidateDataTables(schemaIR *IR, schemaName string, cfg *DataConfig) error {
	if cfg == nil {
		return nil
	}

	var tables []*Table
	if dbSchema, ok := schemaIR.GetSchema(schemaName); ok {
		for _, name := range slices.Sorted(maps.Keys(dbSchema.Tables)) {
			if cfg.IsDataTable(name) {
				tables = append(tables, dbSchema.Tables[name])
			}
		}
		for _, table := range tables {
			if err := validateDataTable(dbSchema, table, cfg); err != nil {
				return err
			}
		}
	}

	for _, entry := range cfg.IgnoreColumns {
		if !ignoreColumnsEntryNamesAny(entry, tables) {
			return fmt.Errorf("[data] ignore_columns: entry %q matches no column of a table listed under [data] tables; an entry is a \"column\" or \"table.column\" name, not a pattern", entry)
		}
	}

	if cycle := dataForeignKeyCycle(tables); cycle != nil {
		quoted := make([]string, len(cycle))
		for i, name := range cycle {
			quoted[i] = fmt.Sprintf("%q", name)
		}
		return fmt.Errorf("foreign key cycle between tables listed under [data]: %s; pgschema cannot order the row changes of tables that reference each other", strings.Join(quoted, " -> "))
	}
	return nil
}

// validateDataTable checks one listed table on its own.
func validateDataTable(dbSchema *Schema, table *Table, cfg *DataConfig) error {
	// Before the primary key: a partition has no primary key of its own in the
	// IR, and "has no primary key" would send the user the wrong way.
	if table.IsPartitioned {
		return fmt.Errorf("table %q is partitioned; [data] tables cannot list a partitioned table", table.Name)
	}
	if table.PartitionOf != "" {
		return fmt.Errorf("table %q is a partition of %q; [data] tables cannot list a partition", table.Name, table.PartitionOf)
	}

	key := table.PrimaryKeyColumns()
	if len(key) == 0 {
		return fmt.Errorf("table %q has no primary key; a table listed under [data] needs one, because its rows are matched by primary key", table.Name)
	}
	columns := table.columnsByPosition()
	for _, name := range key {
		for _, column := range columns {
			if column.Name != name {
				continue
			}
			if err := validateDataKeyColumn(dbSchema, table, column, cfg); err != nil {
				return err
			}
		}
	}

	if len(table.AllInheritanceChildren) > 0 {
		children := make([]string, len(table.AllInheritanceChildren))
		for i, child := range table.AllInheritanceChildren {
			children[i] = fmt.Sprintf("%q", child.Name)
			if child.Schema != table.Schema {
				children[i] = fmt.Sprintf("%q.%q", child.Schema, child.Name)
			}
		}
		sort.Strings(children)
		return fmt.Errorf("table %q has INHERITS children (%s); [data] tables cannot list a table that other tables inherit from, because reading it returns their rows too", table.Name, strings.Join(children, ", "))
	}

	for _, name := range slices.Sorted(maps.Keys(table.Constraints)) {
		constraint := table.Constraints[name]
		if constraint.Type == ConstraintTypeForeignKey && constraint.ReferencedSchema == table.Schema && constraint.ReferencedTable == table.Name {
			return fmt.Errorf("table %q has a foreign key to itself (%s); [data] tables cannot list a table whose rows reference each other", table.Name, name)
		}
	}

	for _, column := range columns {
		if cfg.IgnoresColumn(table.Name, column.Name) {
			// A generated column is never written, and an identity column
			// always has a value to fall back on.
			if !column.IsNullable && !dbSchema.SuppliesColumn(column) {
				return fmt.Errorf("[data] ignore_columns: column %q of table %q is NOT NULL and has no default; an ignored column must be nullable or have a default, because pgschema inserts rows without it", column.Name, table.Name)
			}
			continue
		}
		if column.IsGenerated {
			continue
		}
		if relation := rowTypeIn(dbSchema, column.DataType); relation != "" {
			return fmt.Errorf("table %q: column %q has type %s, which holds a row of %s; pgschema does not look into the row type of a table or view, whose values depend on the order and the types of its columns; add the column to [data] ignore_columns or remove the table from [data] tables", table.Name, column.Name, column.DataType, relation)
		}
		if alias := oidAliasIn(dbSchema, column.DataType); alias != "" {
			contains := ""
			if strings.TrimSuffix(column.DataType, "[]") != alias {
				contains = ", which contains " + alias
			}
			return fmt.Errorf("table %q: column %q has type %s%s; the text of a %s value names an object differently from one database to another; add the column to [data] ignore_columns or remove the table from [data] tables", table.Name, column.Name, column.DataType, contains, alias)
		}
	}
	return nil
}

// validateDataKeyColumn checks one primary key column of a listed table.
func validateDataKeyColumn(dbSchema *Schema, table *Table, column *Column, cfg *DataConfig) error {
	if column.IsGenerated {
		return fmt.Errorf("table %q: primary key column %q is generated; a table listed under [data] needs a primary key that can be written", table.Name, column.Name)
	}
	if cfg.IgnoresColumn(table.Name, column.Name) {
		return fmt.Errorf("[data] ignore_columns: column %q of table %q is part of the primary key, which identifies the rows and cannot be ignored", column.Name, table.Name)
	}
	// An identity column has no DefaultValue.
	if column.DefaultValue != nil && nextvalSequenceName(*column.DefaultValue) == "" {
		return fmt.Errorf("table %q: primary key column %q has a default, %s; under [data] the only default a primary key column may have is a sequence (serial or nextval) or an identity", table.Name, column.Name, *column.DefaultValue)
	}
	keyType := schemaType(dbSchema, column.DataType)
	if !slices.Contains(dataKeyTypes, column.DataType) && (keyType == nil || keyType.Kind != TypeKindEnum) {
		typeName := column.DataType
		if typeName == "char" {
			// The one-byte internal type. char(n) is spelled "character".
			typeName = `"char"`
		}
		return fmt.Errorf("table %q: primary key column %q has type %s; under [data] a primary key column must be %s", table.Name, column.Name, typeName, dataKeyTypesText)
	}
	// Collation is already quoted. Which collations are deterministic is in the
	// catalog, and v1 does not look there.
	if column.Collation != "" && column.Collation != `"C"` && column.Collation != `"POSIX"` {
		return fmt.Errorf("table %q: primary key column %q has collation %s; under [data] a primary key column must have the default collation, \"C\" or \"POSIX\"", table.Name, column.Name, column.Collation)
	}
	return nil
}

// SuppliesColumn reports whether a row written without the column gets a
// value for it: from the default of the column or of its domain, from an
// identity, or because the column is generated. A domain created over another
// has the default of that one as its own.
//
// A domain of another schema is not in the IR (see schemaType), and its
// default is not seen.
func (s *Schema) SuppliesColumn(column *Column) bool {
	if column.DefaultValue != nil || column.Identity != nil || column.IsGenerated {
		return true
	}
	domain := schemaType(s, column.DataType)
	return domain != nil && domain.Kind == TypeKindDomain && domain.Default != ""
}

// schemaObjectName returns the name of the object of the inspected schema
// that dataType names, without its quotes, and whether dataType names one. A
// column of a user-defined type, an attribute of a composite and the base of a
// domain are all spelled schema.name, the name quoted as quote_ident does. The
// schema is spelled in one of two ways: quoted by quote_ident in an inspected
// database, and never quoted in the desired state of plan, where the
// temporary schema of the plan database was renamed to the target schema as
// plain text ("My Schema".status and My Schema.status).
func schemaObjectName(dbSchema *Schema, dataType string) (string, bool) {
	for _, schemaName := range []string{dbSchema.Name, `"` + strings.ReplaceAll(dbSchema.Name, `"`, `""`) + `"`} {
		name, qualified := strings.CutPrefix(dataType, schemaName+".")
		if !qualified || name == "" || nextIdentifier(name) != name {
			continue
		}
		return unquoteIdentifier(name), true
	}
	return "", false
}

// schemaType returns the type of the inspected schema that dataType names, or
// nil (see schemaObjectName for how it is spelled).
//
// A type of another schema is not in the IR and is not found, whatever it is.
func schemaType(dbSchema *Schema, dataType string) *Type {
	if name, ok := schemaObjectName(dbSchema, dataType); ok {
		return dbSchema.Types[name]
	}
	return nil
}

// findInDataType returns what leaf says of the first type, among dataType and
// the types a value of it is made of, that it says anything of, or "". It
// looks through arrays and into the domains, composites and ranges of the
// inspected schema, to any depth. visited holds the types already looked
// into, so that a type that contains itself ends the search.
//
// Known limitation: a wrapper type of another schema is not in the IR (see
// schemaType), and neither is a multirange, so nothing inside one of those is
// found.
func findInDataType(dbSchema *Schema, dataType string, visited map[*Type]bool, leaf func(element string) string) string {
	element := strings.TrimSuffix(dataType, "[]")
	if found := leaf(element); found != "" {
		return found
	}
	wrapper := schemaType(dbSchema, element)
	if wrapper == nil || visited[wrapper] {
		return ""
	}
	visited[wrapper] = true
	switch wrapper.Kind {
	case TypeKindDomain:
		return findInDataType(dbSchema, wrapper.BaseType, visited, leaf)
	case TypeKindRange:
		return findInDataType(dbSchema, wrapper.Subtype, visited, leaf)
	case TypeKindComposite:
		for _, attribute := range wrapper.Columns {
			if found := findInDataType(dbSchema, attribute.DataType, visited, leaf); found != "" {
				return found
			}
		}
	}
	return ""
}

// oidAliasIn returns the OID-alias type that a value of dataType holds, or ""
// when it holds none (see findInDataType for where it looks).
func oidAliasIn(dbSchema *Schema, dataType string) string {
	return findInDataType(dbSchema, dataType, map[*Type]bool{}, func(element string) string {
		if slices.Contains(oidAliasTypes, element) {
			return element
		}
		return ""
	})
}

// rowTypeIn returns the table or view of the inspected schema whose row type
// a value of dataType holds, as dataType spells it, or "" when it holds none.
// Every table and view is a composite type of its own name. Those are not
// among the types of the IR, so what is inside one is not looked at: an
// OID-alias column, whose text differs from one database to another, or
// columns in another order than the schema files have them.
//
// A table that [ignore] matches is not in the IR and is not found, and
// neither is one of another schema.
func rowTypeIn(dbSchema *Schema, dataType string) string {
	return findInDataType(dbSchema, dataType, map[*Type]bool{}, func(element string) string {
		name, ok := schemaObjectName(dbSchema, element)
		if !ok {
			return ""
		}
		if _, isTable := dbSchema.Tables[name]; isTable {
			return element
		}
		if _, isView := dbSchema.Views[name]; isView {
			return element
		}
		return ""
	})
}

// ignoredForeignKeyError returns the error for a foreign key that [ignore]
// constraints matches while its table, or the table of the same schema it
// references, has its rows managed. An ignored constraint is not in the IR:
// the checks for self-references and cycles would not see the foreign key,
// and row changes could not be ordered by it.
func (i *Inspector) ignoredForeignKeyError(schemaName, tableName, constraintName, referencedSchema, referencedTable string) error {
	listed := ""
	switch {
	case i.managesRowsOf(tableName):
		listed = tableName
	case referencedSchema == schemaName && i.managesRowsOf(referencedTable):
		listed = referencedTable
	default:
		return nil
	}
	return fmt.Errorf("foreign key %q on table %q cannot be ignored: table %q is listed under [data] tables, and pgschema orders the row changes of such a table by its foreign keys; change [ignore] constraints so that it no longer matches %q", constraintName, tableName, listed, constraintName)
}

// managesRowsOf reports whether the rows of the table are managed: it is
// listed under [data] and not taken out again by [ignore] tables.
func (i *Inspector) managesRowsOf(table string) bool {
	return i.DataConfig.IsDataTable(table) && !i.ignoreConfig.ShouldIgnoreTable(table)
}

// ignoreColumnsEntryNamesAny reports whether an ignore_columns entry names a
// column of one of the tables.
func ignoreColumnsEntryNamesAny(entry string, tables []*Table) bool {
	for _, table := range tables {
		for _, column := range table.Columns {
			if ignoreColumnsEntryNames(entry, table.Name, column.Name) {
				return true
			}
		}
	}
	return false
}

// dataForeignKeyCycle returns the names of tables whose foreign keys form a
// cycle, the first one repeated at the end, or nil when there is no cycle.
// Only foreign keys from one of the given tables to another count: a cycle
// that goes through a table pgschema does not write rows to is no obstacle.
func dataForeignKeyCycle(tables []*Table) []string {
	byName := make(map[string]*Table, len(tables))
	for _, table := range tables {
		byName[table.Name] = table
	}

	const (
		unvisited = iota
		onPath
		done
	)
	state := make(map[string]int, len(tables))
	var path []string
	var visit func(table *Table) []string
	visit = func(table *Table) []string {
		state[table.Name] = onPath
		path = append(path, table.Name)
		for _, name := range slices.Sorted(maps.Keys(table.Constraints)) {
			constraint := table.Constraints[name]
			referenced, listed := byName[constraint.ReferencedTable]
			if constraint.Type != ConstraintTypeForeignKey || constraint.ReferencedSchema != table.Schema || !listed {
				continue
			}
			switch state[referenced.Name] {
			case onPath:
				start := slices.Index(path, referenced.Name)
				return append(slices.Clone(path[start:]), referenced.Name)
			case unvisited:
				if cycle := visit(referenced); cycle != nil {
					return cycle
				}
			}
		}
		path = path[:len(path)-1]
		state[table.Name] = done
		return nil
	}
	for _, table := range tables {
		if state[table.Name] != unvisited {
			continue
		}
		if cycle := visit(table); cycle != nil {
			return cycle
		}
	}
	return nil
}
