package diff

import (
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"

	"github.com/pgplex/pgschema/ir"
)

// tableDataDiff holds the row changes of one table listed under [data].
type tableDataDiff struct {
	Table          *ir.Table      // desired table
	Columns        []*ir.Column   // desired data columns, in row order
	oldColumns     []*ir.Column   // current data columns in the order they were read
	numericColumns []bool         // numeric equality for dependency keys, indexed like Columns
	colIdx         map[string]int // column name -> index in Columns
	oldColIdx      map[string]int // column name -> index in a current row
	key            []string       // primary key column names, in key order
	pkIdx          []int          // indexes of the primary key columns within Columns
	guard          *DataChange    // shared by all row changes of this table

	Inserts, Updates, Deletes []*rowOperation
}

// rowOperation keeps both versions in their original column order so that
// foreign and unique keys can be compared even across schema changes.
type rowOperation struct {
	table         *tableDataDiff
	key           string
	before, after *ir.Row // nil before an insert or after a delete
	changes       []int   // indexes in table.Columns set by this UPDATE
}

// keySeparator joins primary key values internally; keyDisplaySeparator joins
// them for paths and plan output.
const (
	keySeparator        = "\x00"
	keyDisplaySeparator = ","
)

// diffTableData compares the rows of every desired table that is listed under
// [data] with the current table of the same name. Rows are matched by primary
// key. A table that only the current state has, or that is no longer listed,
// gets no row change: the first is dropped with its rows, and the rows of the
// second stay as they are.
func diffTableData(oldTables, newTables map[string]*ir.Table, types dataTypes, targetSchema string) ([]*tableDataDiff, error) {
	var keys []string
	for key, table := range newTables {
		if table.DataManaged && !table.IsExternal {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)

	var result []*tableDataDiff
	for _, key := range keys {
		// Also for a table without a row change: its rows may read as the
		// schema files have them and still mean something else.
		if err := types.attributeOrderError(newTables[key]); err != nil {
			return nil, err
		}
		d, err := diffRows(oldTables[key], newTables[key], types, targetSchema)
		if err != nil {
			return nil, err
		}
		if d != nil {
			result = append(result, d)
		}
	}
	return result, nil
}

// columnWrite says when a row that is in both states has a column written.
type columnWrite int

const (
	// writeChanged: when the text of the value differs.
	writeChanged columnWrite = iota
	// writeAlways: for every row, since the plan changes what the rows hold
	// in the column before the row statements run.
	writeAlways
	// writeUnlessNull: for every row but those that want NULL, which is what
	// a new column without a default holds (see addedAsNull).
	writeUnlessNull
	// writeNever: a primary key column, which the rows are matched by.
	writeNever
)

// dataState names one of the two states in an error.
type dataState string

const (
	currentDataState dataState = "in the database"
	desiredDataState dataState = "in the schema files"
)

// keyedRows is the rows of one state of a table, by primary key.
type keyedRows struct {
	colIdx map[string]int // data column name -> index in a row
	pkIdx  []int          // indexes of the primary key columns in a row
	byKey  map[string]*ir.Row
	order  []string // keys in the order the rows were read
}

// keyRows indexes the rows of a table by the text of their primary key. It
// rejects incomplete reads and tables that cannot safely be changed.
func keyRows(table *ir.Table, state dataState) (*keyedRows, error) {
	name := table.Name
	// A partition has no primary key of its own in the IR, so it comes first.
	if table.PartitionOf != "" {
		return nil, fmt.Errorf("table %q is a partition %s; the rows of a partition cannot be planned", name, state)
	}
	if table.IsPartitioned {
		return nil, fmt.Errorf("table %q is partitioned %s; the rows of a partitioned table cannot be planned", name, state)
	}
	key := table.PrimaryKeyColumns()
	if len(key) == 0 {
		return nil, fmt.Errorf("table %q has no primary key %s; the rows of a table listed under [data] are matched by primary key", name, state)
	}
	if table.Rows == nil {
		return nil, fmt.Errorf("table %q: the rows %s were not read, so they cannot be compared; the table must be listed under [data] tables for both states", name, state)
	}
	// Inspection uses ONLY, but an UPDATE or DELETE against the parent
	// could also change a child with the same key.
	if len(table.AllInheritanceChildren) > 0 {
		return nil, fmt.Errorf("table %q has INHERITS children %s; an UPDATE or DELETE could change their rows", name, state)
	}

	columns := table.DataColumns()
	rows := &keyedRows{
		colIdx: make(map[string]int, len(columns)),
		byKey:  make(map[string]*ir.Row, len(table.Rows)),
		order:  make([]string, 0, len(table.Rows)),
	}
	for i, column := range columns {
		rows.colIdx[column.Name] = i
	}
	for _, column := range key {
		idx, ok := rows.colIdx[column]
		if !ok {
			return nil, fmt.Errorf("table %q: primary key column %q is generated or ignored %s; its values were not read", name, column, state)
		}
		rows.pkIdx = append(rows.pkIdx, idx)
	}
	for _, row := range table.Rows {
		if len(row.Values) != len(columns) {
			return nil, fmt.Errorf("table %q: a row %s has %d values for %d columns", name, state, len(row.Values), len(columns))
		}
		for i, idx := range rows.pkIdx {
			if row.Values[idx] == nil {
				return nil, fmt.Errorf("table %q: a row %s has NULL in primary key column %q", name, state, key[i])
			}
		}
		k := rowKey(row, rows.pkIdx)
		if _, duplicate := rows.byKey[k]; duplicate {
			return nil, fmt.Errorf("table %q: two rows %s have the primary key (%s); rows are matched by the text of their key", name, state, displayKey(k))
		}
		rows.byKey[k] = row
		rows.order = append(rows.order, k)
	}
	return rows, nil
}

// diffRows compares the rows of one listed table. oldTable is nil when the
// table is new, and then every row is an insert.
//
// Columns are matched by name, since the two states need not have the same
// data columns: the plan may add a column, drop one or make one generated.
//
// Most schema changes run before the row statements.
// A new column gets its default in every row. A type change can cast the
// old value to one that reads differently. Such columns are written for
// every row that is in both states (see columnWrite).
func diffRows(oldTable, newTable *ir.Table, types dataTypes, targetSchema string) (*tableDataDiff, error) {
	newRows, err := keyRows(newTable, desiredDataState)
	if err != nil {
		return nil, err
	}
	d := &tableDataDiff{
		Table:   newTable,
		Columns: newTable.DataColumns(),
		colIdx:  newRows.colIdx,
		key:     newTable.PrimaryKeyColumns(),
		pkIdx:   newRows.pkIdx,
	}

	// Resolve domain chains once per column, outside the row-ordering loop.
	d.numericColumns = make([]bool, len(d.Columns))
	for i, column := range d.Columns {
		d.numericColumns[i] = types.isNumeric(newTable.Schema, column.DataType)
	}

	oldRows := &keyedRows{}
	if oldTable != nil {
		if oldRows, err = keyRows(oldTable, currentDataState); err != nil {
			return nil, err
		}
		// The key text of a row must mean the same row in both states.
		if oldKey := oldTable.PrimaryKeyColumns(); !slices.Equal(oldKey, d.key) {
			return nil, fmt.Errorf("table %q: the primary key is (%s) %s and (%s) %s; the rows of a table listed under [data] are matched by primary key, so a plan cannot change it",
				newTable.Name, strings.Join(oldKey, ", "), currentDataState, strings.Join(d.key, ", "), desiredDataState)
		}
		for _, column := range d.key {
			oldType, newType := oldTable.DataKeyType(column), newTable.DataKeyType(column)
			if oldType != newType {
				return nil, fmt.Errorf("table %q: primary key column %q has type %s %s and %s %s; the rows of a table listed under [data] are matched by the text of their primary key, so a plan cannot change its type",
					newTable.Name, column, oldType, currentDataState, newType, desiredDataState)
			}
			if types.rewrites(newTable.Schema, newType) {
				return nil, fmt.Errorf("table %q: the plan changes the definition of type %s, the type of primary key column %q; the rows of a table listed under [data] are matched by the text of their primary key, which that changes",
					newTable.Name, newType, column)
			}
		}
	}

	// oldIdx[i] is where column i of the desired state is in a current row,
	// or -1 for a column that the current rows do not have. write[i] is when
	// the column is written for a row that both states have.
	oldIdx := make([]int, len(d.Columns))
	write := make([]columnWrite, len(d.Columns))

	if oldTable != nil {
		d.oldColIdx = oldRows.colIdx
		d.oldColumns = oldTable.DataColumns()
		oldColumns := make(map[string]*ir.Column, len(oldTable.Columns))
		for _, column := range oldTable.Columns {
			oldColumns[column.Name] = column
		}
		for i, column := range d.Columns {
			oldIdx[i] = -1
			if idx, ok := oldRows.colIdx[column.Name]; ok {
				oldIdx[i] = idx
			}
			was := oldColumns[column.Name]
			switch {
			case slices.Contains(d.pkIdx, i):
				write[i] = writeNever
			case was == nil:
				// A column the current rows lack never reads the same, so it
				// is written for every row but the ones known to hold what
				// they want.
				if types.addedAsNull(newTable, column) {
					write[i] = writeUnlessNull
				}
			case columnTypeChanged(was, column, targetSchema), types.rewrites(newTable.Schema, column.DataType):
				write[i] = writeAlways
			}
		}
	}

	for _, k := range newRows.order {
		newRow := newRows.byKey[k]
		oldRow, exists := oldRows.byKey[k]
		if !exists {
			d.Inserts = append(d.Inserts, &rowOperation{table: d, key: k, after: newRow})
			continue
		}
		var changes []int
		for i, column := range d.Columns {
			// A column of the current table whose values were not read never
			// reads the same: it was generated, the plan drops its
			// expression, and the rows keep what they had.
			same := oldIdx[i] >= 0 && equalValue(oldRow.Values[oldIdx[i]], newRow.Values[i])
			switch write[i] {
			case writeNever:
				continue
			case writeChanged:
				if same {
					continue
				}
			case writeUnlessNull:
				if newRow.Values[i] == nil {
					continue
				}
			}
			// An INSERT can give such a column a value, an UPDATE cannot:
			// PostgreSQL only lets it be updated to DEFAULT. A value that
			// reads the same needs none, also when the plan changes the type
			// of the column: an identity column is of an integer type, and
			// an integer reads the same under each of them.
			if column.Identity != nil && column.Identity.Generation == "ALWAYS" {
				if same {
					continue
				}
				return nil, fmt.Errorf("table %q: column %q is GENERATED ALWAYS AS IDENTITY, which an UPDATE cannot set, and the row with primary key (%s) needs a different value; add the column to [data] ignore_columns, or make it GENERATED BY DEFAULT AS IDENTITY",
					newTable.Name, column.Name, displayKey(k))
			}
			changes = append(changes, i)
		}
		if len(changes) > 0 {
			d.Updates = append(d.Updates, &rowOperation{table: d, key: k, before: oldRow, after: newRow, changes: changes})
		}
	}

	for _, k := range oldRows.order {
		if _, kept := newRows.byKey[k]; !kept {
			d.Deletes = append(d.Deletes, &rowOperation{table: d, key: k, before: oldRows.byKey[k]})
		}
	}

	if len(d.Inserts) == 0 && len(d.Updates) == 0 && len(d.Deletes) == 0 {
		return nil, nil
	}

	d.guard = d.dataGuard(oldTable, oldRows.pkIdx, oldIdx, write)
	return d, nil
}

// dataGuard reuses the comparison above. A new or formerly generated column
// has no old value even when its write mode is writeChanged. Keep the key
// first, in primary key order rather than column order.
func (d *tableDataDiff) dataGuard(old *ir.Table, keyIndexes, oldIdx []int, write []columnWrite) *DataChange {
	guard := &DataChange{
		Table: d.Table.Name, Columns: slices.Clone(d.key), KeyCount: len(d.key),
		Deletes: len(d.Deletes) > 0,
	}
	var rows []*ir.Row
	indexes := slices.Clone(keyIndexes)
	if old != nil {
		rows = old.Rows
		for i, column := range d.Columns {
			if oldIdx[i] >= 0 && write[i] == writeChanged {
				guard.Columns = append(guard.Columns, column.Name)
				indexes = append(indexes, oldIdx[i])
			}
		}
	}
	guard.Digest = ir.RowDigest(rows, indexes)
	if len(d.Updates) == 0 {
		return guard
	}

	// An UPDATE also recomputes generated columns. Cover both definitions,
	// since a column change can run on either side of the row statements.
	updated := make(map[string]bool)
	for _, table := range []*ir.Table{old, d.Table} {
		for _, column := range table.Columns {
			if column.IsGenerated {
				updated[column.Name] = true
			}
		}
	}
	for _, update := range d.Updates {
		for _, change := range update.changes {
			updated[d.Columns[change].Name] = true
		}
	}
	guard.UpdatedColumns = slices.Sorted(maps.Keys(updated))
	return guard
}

func rowKey(row *ir.Row, pkIdx []int) string {
	parts := make([]string, len(pkIdx))
	for i, idx := range pkIdx {
		parts[i] = *row.Values[idx]
	}
	return strings.Join(parts, keySeparator)
}

// displayKey renders a key for paths and plan output. A composite key is
// joined with commas; a value containing a comma or a quote is quoted CSV
// style so distinct keys never render the same.
func displayKey(key string) string {
	parts := strings.Split(key, keySeparator)
	for i, part := range parts {
		if strings.ContainsAny(part, keyDisplaySeparator+`"`) {
			parts[i] = `"` + strings.ReplaceAll(part, `"`, `""`) + `"`
		}
	}
	return strings.Join(parts, keyDisplaySeparator)
}

func equalValue(a, b *string) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

// DataChange records what must be checked under lock for one table.
// Columns begins with the primary key, then the other columns whose text
// survives the plan's schema changes. Deletes and UpdatedColumns describe
// the events that could trigger foreign key actions.
type DataChange struct {
	Table          string   `json:"table"`
	Columns        []string `json:"columns"`
	KeyCount       int      `json:"key_count"`
	Digest         string   `json:"digest"`
	Deletes        bool     `json:"deletes,omitempty"`
	UpdatedColumns []string `json:"updated_columns,omitempty"`
}
