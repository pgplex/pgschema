package ir

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"maps"
	"slices"
	"sort"
	"time"

	"github.com/pgplex/pgschema/ir/queries"
)

// withUTF8 reads identifiers in the same encoding as the row queries that
// use them. Keep the usual parallel catalog reads for a UTF-8 pool. With
// another client encoding, reserve one session so the change applies to
// every catalog query and can be undone before returning it to the pool.
func (i *Inspector) withUTF8(ctx context.Context) (*Inspector, func(), error) {
	conn, err := i.pool.Conn(ctx)
	if err != nil {
		return nil, nil, err
	}
	var encoding string
	if err := conn.QueryRowContext(ctx, "SHOW client_encoding").Scan(&encoding); err != nil {
		conn.Close()
		return nil, nil, fmt.Errorf("read client encoding: %w", err)
	}
	if encoding == "UTF8" {
		conn.Close()
		return i, func() {}, nil
	}

	release := func() {
		// Never return a session with changed settings, even on cancellation.
		if _, err := conn.ExecContext(ctx, "SELECT pg_catalog.set_config('client_encoding', $1, false)", encoding); err != nil {
			conn.Raw(func(any) error { return driver.ErrBadConn })
		}
		conn.Close()
	}
	if _, err := conn.ExecContext(ctx, "SET client_encoding = 'UTF8'"); err != nil {
		release()
		return nil, nil, fmt.Errorf("set client encoding: %w", err)
	}

	pinned := *i
	pinned.pinned = conn
	pinned.db = &tracingDB{inner: conn}
	pinned.queries = queries.New(pinned.db)
	return &pinned, release, nil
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
	begin := i.pool.BeginTx
	if i.pinned != nil {
		begin = i.pinned.BeginTx
	}
	sqlTx, err := begin(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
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
