package ir

import (
	"context"
	"database/sql"
	"fmt"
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
		entryTable, entryColumn, qualified := strings.Cut(entry, ".")
		if !qualified {
			if entry == column {
				return true
			}
			continue
		}
		if entryTable == table && entryColumn == column {
			return true
		}
	}
	return false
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
const DataSessionSettings = `SET LOCAL row_security = off;
SET LOCAL client_encoding = 'UTF8';
SET LOCAL TimeZone = 'UTC';
SET LOCAL DateStyle = 'ISO, MDY';
SET LOCAL IntervalStyle = 'postgres';
SET LOCAL bytea_output = 'hex';
SET LOCAL extra_float_digits = 3;
SET LOCAL lc_monetary = 'C'`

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
	columns := table.DataColumns()
	selects := make([]string, len(columns))
	for i, column := range columns {
		selects[i] = QuoteIdentifier(column.Name) + "::pg_catalog.text"
	}
	key := table.PrimaryKeyColumns()
	orderBy := make([]string, len(key))
	for i, name := range key {
		orderBy[i] = QuoteIdentifier(table.Name) + "." + QuoteIdentifier(name)
	}
	return fmt.Sprintf("SELECT %s FROM %s.%s ORDER BY %s",
		strings.Join(selects, ", "),
		QuoteIdentifier(table.Schema), QuoteIdentifier(table.Name),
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
	return traced(ctx, "data rows", func(ctx context.Context) error {
		return i.readDataRows(ctx, tables)
	})
}

// readDataRows reads every table inside one transaction. REPEATABLE READ gives
// all of them the same snapshot, and the transaction confines the SET LOCAL
// settings to this read, so the pooled connection goes back unchanged.
func (i *Inspector) readDataRows(ctx context.Context, tables []*Table) error {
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
		rows, err := readTableRows(ctx, tx, table)
		if err != nil {
			return err
		}
		table.Rows = rows
	}
	return nil
}

// readTableRows reads the rows of one table. It asks for one row more than
// MaxDataRows, which is enough to tell that the table is over the limit.
func readTableRows(ctx context.Context, tx queries.DBTX, table *Table) ([]*Row, error) {
	width := len(table.DataColumns())
	query := fmt.Sprintf("%s LIMIT %d", RowQuery(table), MaxDataRows+1)

	result, err := tx.QueryContext(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("failed to read rows of table %q: %w", table.Name, err)
	}
	defer result.Close()

	rows := []*Row{}
	for result.Next() {
		if len(rows) == MaxDataRows {
			return nil, fmt.Errorf("table %q has more than %d rows; tables listed under [data] are limited to %d rows", table.Name, MaxDataRows, MaxDataRows)
		}
		scanned := make([]sql.NullString, width)
		targets := make([]any, width)
		for i := range scanned {
			targets[i] = &scanned[i]
		}
		if err := result.Scan(targets...); err != nil {
			return nil, fmt.Errorf("failed to read rows of table %q: %w", table.Name, err)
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
		return nil, fmt.Errorf("failed to read rows of table %q: %w", table.Name, err)
	}
	return rows, nil
}
