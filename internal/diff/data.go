package diff

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/pgplex/pgschema/ir"
)

// tableDataDiff holds the row changes of one table listed under [data].
type tableDataDiff struct {
	Table   *ir.Table      // desired table
	Columns []*ir.Column   // desired data columns, the order of every Row here
	colIdx  map[string]int // column name -> index in Columns
	key     []string       // primary key column names, in key order
	pkIdx   []int          // indexes of the primary key columns within Columns
	// generated names the generated columns of the table, in either state.
	generated []string
	Inserts   []*ir.Row
	Updates   []*rowUpdate
	Deletes   []*rowDelete
}

type rowUpdate struct {
	Key     string
	Row     *ir.Row // desired values
	Changed []int   // indexes into Columns of the values to write
	// Old holds, for each entry of Changed, the literal of the value that the
	// database has there, or nil when none was read: the plan adds the column,
	// or its values were generated.
	Old []*string
}

type rowDelete struct {
	Key      string
	PKValues []*string // the primary key values of the current row, in key order
	// Early is set when an inserted or updated row reuses one of this row's
	// secondary unique values, so the delete must precede the inserts.
	Early bool
}

// dataRow is the DiffSource of one row change; the object name is the
// primary key, so the plan lists rows under their table by key.
type dataRow struct {
	key string
	// table is the name of the table, and sets the columns that the UPDATE of
	// the row sets: what DataChanges reports.
	table string
	sets  []string
	// schema and changes are the rest of what a plan shows for the row (see
	// RowChange).
	schema  string
	changes []ColumnChange
}

func (r *dataRow) GetObjectName() string { return r.key }

// RowChange is what a plan shows for one row change besides its statement:
// which row of which table, and for an UPDATE what it does to each column.
// The three names are kept apart because the path of the diff cannot be taken
// apart again: it joins them with dots, and each of them can hold dots.
//
// It is part of a plan file, so that a plan read back from one lists its rows
// as it did when it was made.
type RowChange struct {
	Schema string `json:"schema"`
	Table  string `json:"table"`
	// Key is the primary key of the row as the plan prints it (see displayKey).
	Key string `json:"key"`
	// Changes has one entry for each column an UPDATE sets, in the order of
	// its SET clause. An INSERT and a DELETE have none.
	Changes []ColumnChange `json:"changes,omitempty"`
}

// ColumnChange is one column that the UPDATE of a row sets. Old and New are
// SQL literals as formatDataLiteral writes them, New the one of the statement:
// NULL is NULL, and the string that reads NULL is 'NULL'.
type ColumnChange struct {
	Column string `json:"column"`
	// Old is nil when no value was read from the database: the plan adds the
	// column, or its values were generated.
	Old *string `json:"old,omitempty"`
	New string  `json:"new"`
}

// RowChangeOf returns the row change that a diff of GenerateMigration stands
// for, or nil for any other diff, and for one read from JSON, which has no
// source.
func RowChangeOf(d Diff) *RowChange {
	row, ok := d.Source.(*dataRow)
	if !ok {
		return nil
	}
	return &RowChange{Schema: row.schema, Table: row.table, Key: row.key, Changes: row.changes}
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
//
// plan rejects a state whose rows cannot be compared before it gets here (see
// validateDataState in cmd/plan). Such a state is an error here as well, since
// not every caller is plan: a row change computed from it would be a guess.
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

// dataTypes is the user-defined types of the two states, by schema and name
// ("public.mood"). The rows of a column of such a type depend on them: on what
// the plan does to the type, and on the default of a domain.
type dataTypes struct {
	old, new map[string]*ir.Type
}

// find returns the type that a column or attribute of a table or type in
// schema names, or nil when it is not a type of that schema. The two states
// spell the schema differently when its name needs quoting (see
// ir.Table.DataKeyType), and both spellings are understood.
func (t dataTypes) find(types map[string]*ir.Type, schema, dataType string) *ir.Type {
	return types[schema+"."+unquoteIdent(stripSchemaPrefix(dataType, schema))]
}

// anyComposite reports whether visit holds for one of the composite types that
// a value of dataType holds and that both states have: the type itself, the
// element of an array, and what a composite, a domain or a range of the
// schema is made of, to any depth. visit gets the type as the database has it
// and as the schema files do.
func (t dataTypes) anyComposite(schema, dataType string, visit func(before, after *ir.Type) bool) bool {
	dataType = strings.TrimSuffix(dataType, "[]")
	after := t.find(t.new, schema, dataType)
	if after == nil {
		return false
	}
	switch after.Kind {
	case ir.TypeKindComposite:
		before := t.find(t.old, schema, dataType)
		if before != nil && before.Kind == ir.TypeKindComposite && visit(before, after) {
			return true
		}
		for _, attribute := range after.Columns {
			if t.anyComposite(schema, attribute.DataType, visit) {
				return true
			}
		}
	case ir.TypeKindDomain:
		return t.anyComposite(schema, after.BaseType, visit)
	case ir.TypeKindRange:
		return t.anyComposite(schema, after.Subtype, visit)
	}
	return false
}

// rewrites reports whether the plan changes how the values of a type read, so
// that a row holding one is no longer what was read from the database:
// (1,2) is (1,2,) once its composite type has a third attribute.
//
// Only what the plan has a statement for counts, and of the changes to a type
// that is still in use, that is a composite type gaining, losing or retyping
// an attribute. An enum only gains labels, and a label keeps its text. A
// domain changes its default, its constraints or NOT NULL, none of which
// changes a value. A range is dropped and created again, which PostgreSQL
// refuses while a column uses it. Where the two states differ in another way
// (the base type of a domain, the kind of the type) the plan leaves the type,
// and the rows, as they are. Attributes that end up in another order than the
// schema files have them are an error: see attributeOrderError.
func (t dataTypes) rewrites(schema, dataType string) bool {
	return t.anyComposite(schema, dataType, func(before, after *ir.Type) bool {
		return !typesEqual(before, after)
	})
}

// attributeOrderError fails for a listed table with a data column that holds
// a composite type whose attributes the database will have in another order
// than the schema files once the plan has run.
//
// A composite value is written by position, as in (1,9,2), while the plan
// matches the attributes of a type by name: it drops those the files no
// longer have and adds the new ones, which PostgreSQL puts last (see
// generateAlterCompositeStatements). An attribute added in the middle,
// renamed, or moved leaves the database with another order than the files,
// and from then on the text of a row means one thing in the files and another
// in the database, in the rows this plan writes and in every row it leaves
// alone. The same text on both sides hides it, so no later plan would notice.
func (t dataTypes) attributeOrderError(table *ir.Table) error {
	for _, column := range table.DataColumns() {
		var err error
		t.anyComposite(table.Schema, column.DataType, func(before, after *ir.Type) bool {
			inFiles := make([]string, len(after.Columns))
			added := make(map[string]bool, len(after.Columns))
			for i, attribute := range after.Columns {
				inFiles[i] = attribute.Name
				added[attribute.Name] = true
			}
			// The attributes that stay, in the order they have, then the
			// new ones in the order of the files.
			var inDatabase []string
			for _, attribute := range before.Columns {
				if added[attribute.Name] {
					inDatabase = append(inDatabase, attribute.Name)
					delete(added, attribute.Name)
				}
			}
			for _, name := range inFiles {
				if added[name] {
					inDatabase = append(inDatabase, name)
				}
			}
			if slices.Equal(inFiles, inDatabase) {
				return false
			}
			err = fmt.Errorf("table %q: column %q holds values of composite type %q, whose attributes are (%s) %s and (%s) %s once this plan has run: a plan adds an attribute at the end and never moves one. A composite value is written by position, so the rows of the schema files would mean something else in the database. Declare the attributes in the order the database has them, with new ones last, or change the type in a migration of its own",
				table.Name, column.Name, after.Name, strings.Join(inFiles, ", "), desiredDataState, strings.Join(inDatabase, ", "), currentDataState)
			return true
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// addedAsNull reports whether a column the plan adds is known to be NULL in
// the rows the table has: it has no default, and neither has its domain. A
// domain created over another one has the default of that one as its own.
//
// It is not known where the default cannot be told from the IR. A type of
// another schema is not there, and may be a domain with a default. An
// INHERITS child takes a column of its parent with the default the parent
// gives it, whatever default the child ends up with.
//
// Known limitation: a domain of the managed schema that an extension owns is
// not in the IR either, and is taken to have no default.
//
// An identity column is numbered as well, but it is NOT NULL: no row wants
// NULL there, and every row is written without asking here.
func (t dataTypes) addedAsNull(table *ir.Table, column *ir.Column) bool {
	if column.DefaultValue != nil && *column.DefaultValue != "" {
		return false
	}
	if len(table.Inherits) > 0 {
		return false
	}
	if domain := t.find(t.new, table.Schema, column.DataType); domain != nil {
		return domain.Default == ""
	}
	// A type of pg_catalog is spelled without a schema, and has no dot.
	ofThisSchema := stripSchemaPrefix(column.DataType, table.Schema) != column.DataType
	return ofThisSchema || !strings.Contains(column.DataType, ".")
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
// fails when the rows cannot stand for the table: they were not read, or what
// was read covers more than the table itself.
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
	// Reading a table returns the rows of its INHERITS children too, and a
	// DELETE computed from them would be run against the table.
	if len(table.AllInheritanceChildren) > 0 {
		return nil, fmt.Errorf("table %q has INHERITS children %s; the rows read for it include theirs", name, state)
	}

	columns := table.DataColumns()
	rows := &keyedRows{
		colIdx: columnIndex(columns),
		byKey:  make(map[string]*ir.Row, len(table.Rows)),
		order:  make([]string, 0, len(table.Rows)),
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
// The schema changes of the plan run before the row statements, and some
// change what a row holds: a new column has its default in every row, and a
// column of another type holds the old value cast to it, which need not read
// as before. Such a column is written for every row that is in both states,
// whatever was read from the database (see columnWrite).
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
	for _, table := range []*ir.Table{oldTable, newTable} {
		if table == nil {
			continue
		}
		for _, column := range table.Columns {
			if column.IsGenerated && !slices.Contains(d.generated, column.Name) {
				d.generated = append(d.generated, column.Name)
			}
		}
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
	var oldData []*ir.Column // the columns of a current row
	if oldTable != nil {
		oldData = oldTable.DataColumns()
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
			d.Inserts = append(d.Inserts, newRow)
			continue
		}
		var changed []int
		var old []*string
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
				return nil, fmt.Errorf("table %q: column %q is GENERATED ALWAYS AS IDENTITY, which an UPDATE cannot set, and the row with primary key (%s) needs %s there; add the column to [data] ignore_columns, or make it GENERATED BY DEFAULT AS IDENTITY",
					newTable.Name, column.Name, displayKey(k), formatDataLiteral(column, newRow.Values[i]))
			}
			changed = append(changed, i)
			var was *string
			if oldIdx[i] >= 0 {
				literal := formatDataLiteral(oldData[oldIdx[i]], oldRow.Values[oldIdx[i]])
				was = &literal
			}
			old = append(old, was)
		}
		if len(changed) > 0 {
			d.Updates = append(d.Updates, &rowUpdate{Key: k, Row: newRow, Changed: changed, Old: old})
		}
	}

	var deletedRows []*ir.Row // current rows behind d.Deletes, same order
	for _, k := range oldRows.order {
		if _, kept := newRows.byKey[k]; kept {
			continue
		}
		oldRow := oldRows.byKey[k]
		del := &rowDelete{Key: k}
		for _, idx := range oldRows.pkIdx {
			del.PKValues = append(del.PKValues, oldRow.Values[idx])
		}
		d.Deletes = append(d.Deletes, del)
		deletedRows = append(deletedRows, oldRow)
	}

	markEarlyDeletes(d, deletedRows, oldRows.colIdx)

	if len(d.Inserts) == 0 && len(d.Updates) == 0 && len(d.Deletes) == 0 {
		return nil, nil
	}
	return d, nil
}

// markEarlyDeletes flags deletes whose row shares a secondary unique value
// (a UNIQUE constraint or unique index other than the primary key) with an
// inserted or updated row. Such a delete has to run before the inserts and
// updates or the unique constraint rejects them. Deletes not flagged run
// after the updates, so child rows re-pointed at new parent rows no longer
// block them.
func markEarlyDeletes(d *tableDataDiff, deletedRows []*ir.Row, oldColIdx map[string]int) {
	if (len(d.Inserts) == 0 && len(d.Updates) == 0) || len(d.Deletes) == 0 {
		return
	}
	for _, uk := range secondaryUniqueKeys(d.Table, d.key) {
		cols := uk.columns
		newIdx := make([]int, len(cols))
		oldIdx := make([]int, len(cols))
		usable := true
		for i, name := range cols {
			ni, okNew := d.colIdx[name]
			oi, okOld := oldColIdx[name]
			if !okNew || !okOld {
				usable = false
				break
			}
			newIdx[i], oldIdx[i] = ni, oi
		}
		if !usable {
			continue
		}
		// A NULL never collides under a default unique key, but under
		// NULLS NOT DISTINCT it is a value like any other.
		keyOf := func(row *ir.Row, idx []int) (string, bool) {
			if uk.nullsNotDistinct {
				return nullAwareKey(row, idx), true
			}
			return completeRowKey(row, idx)
		}
		claimed := make(map[string]bool, len(d.Inserts)+len(d.Updates))
		for _, row := range d.Inserts {
			if k, ok := keyOf(row, newIdx); ok {
				claimed[k] = true
			}
		}
		for _, upd := range d.Updates {
			if k, ok := keyOf(upd.Row, newIdx); ok {
				claimed[k] = true
			}
		}
		for i, row := range deletedRows {
			if k, ok := keyOf(row, oldIdx); ok && claimed[k] {
				d.Deletes[i].Early = true
			}
		}
	}
}

// nullAwareKey joins key values, encoding NULL distinctly from any text.
func nullAwareKey(row *ir.Row, idx []int) string {
	parts := make([]string, len(idx))
	for i, ci := range idx {
		if v := row.Values[ci]; v != nil {
			parts[i] = "v" + *v
		} else {
			parts[i] = "n"
		}
	}
	return strings.Join(parts, keySeparator)
}

type uniqueKey struct {
	columns          []string
	nullsNotDistinct bool
}

// secondaryUniqueKeys lists every UNIQUE constraint and unique index of a
// table, except the primary key. A partial unique index counts as if it
// covered every row, since its predicate cannot be evaluated here; that only
// ever adds early deletes. Expression indexes cannot be evaluated either and
// are skipped.
func secondaryUniqueKeys(table *ir.Table, pk []string) []uniqueKey {
	var keys []uniqueKey
	pkKey := strings.Join(pk, keySeparator)
	seen := make(map[string]int) // column set -> index in keys
	add := func(cols []string, nullsNotDistinct bool) {
		k := strings.Join(cols, keySeparator)
		if len(cols) == 0 || k == pkKey {
			return
		}
		if i, ok := seen[k]; ok {
			// Several definitions on the same columns: the strictest NULL
			// semantics decides whether NULLs can collide.
			keys[i].nullsNotDistinct = keys[i].nullsNotDistinct || nullsNotDistinct
			return
		}
		seen[k] = len(keys)
		keys = append(keys, uniqueKey{columns: cols, nullsNotDistinct: nullsNotDistinct})
	}
	for _, c := range table.Constraints {
		if c.Type != ir.ConstraintTypeUnique {
			continue
		}
		cols := make([]string, len(c.Columns))
		for i, cc := range c.Columns {
			cols[i] = cc.Name
		}
		add(cols, c.NullsNotDistinct)
	}
	for _, idx := range table.Indexes {
		if idx.Type != ir.IndexTypeUnique || idx.IsExpression {
			continue
		}
		cols := make([]string, len(idx.Columns))
		for i, ic := range idx.Columns {
			cols[i] = ic.Name
		}
		add(cols, idx.NullsNotDistinct)
	}
	sort.Slice(keys, func(a, b int) bool {
		return strings.Join(keys[a].columns, ",") < strings.Join(keys[b].columns, ",")
	})
	return keys
}

func columnIndex(cols []*ir.Column) map[string]int {
	idx := make(map[string]int, len(cols))
	for i, col := range cols {
		idx[col.Name] = i
	}
	return idx
}

func rowKey(row *ir.Row, pkIdx []int) string {
	k, _ := completeRowKey(row, pkIdx)
	return k
}

// completeRowKey is rowKey, also reporting whether every key value is non-null.
func completeRowKey(row *ir.Row, pkIdx []int) (string, bool) {
	parts := make([]string, len(pkIdx))
	complete := true
	for i, idx := range pkIdx {
		if v := row.Values[idx]; v != nil {
			parts[i] = *v
		} else {
			complete = false
		}
	}
	return strings.Join(parts, keySeparator), complete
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

// generateDataSQL emits one statement per row change, in an order that keeps
// foreign keys between the listed tables satisfied at every step:
//
//  1. deletes of rows whose secondary unique values an inserted or updated
//     row reuses, children before parents, so the statements below do not
//     collide;
//  2. inserts, parents before children;
//  3. updates, parents before children, so a child re-pointed at a new parent
//     row finds it;
//  4. the other deletes, children before parents, after the updates that
//     moved any remaining references away from the deleted rows.
//
// It is called last, so that every statement follows the schema changes of
// the plan: the tables, columns and constraints are those of the desired
// state by then, and the foreign keys that order the tables are the desired
// ones.
func generateDataSQL(diffs []*tableDataDiff, targetSchema string, collector *diffCollector) {
	if len(diffs) == 0 {
		return
	}
	byTable := make(map[*ir.Table]*tableDataDiff, len(diffs))
	tables := make([]*ir.Table, 0, len(diffs))
	for _, d := range diffs {
		byTable[d.Table] = d
		tables = append(tables, d.Table)
	}
	ordered := make([]*tableDataDiff, 0, len(diffs))
	for _, table := range topologicallySortTables(tables) {
		ordered = append(ordered, byTable[table])
	}
	name := func(d *tableDataDiff) string {
		return getTableNameWithSchema(d.Table.Schema, d.Table.Name, targetSchema)
	}

	for _, d := range reverseSlice(ordered) {
		d.emitDeletes(collector, name(d), true)
	}

	for _, d := range ordered {
		colNames := make([]string, len(d.Columns))
		overriding := ""
		for i, col := range d.Columns {
			colNames[i] = ir.QuoteIdentifier(col.Name)
			if col.Identity != nil && col.Identity.Generation == "ALWAYS" {
				overriding = " OVERRIDING SYSTEM VALUE"
			}
		}
		for _, row := range d.Inserts {
			values := make([]string, len(d.Columns))
			for i, col := range d.Columns {
				values[i] = formatDataLiteral(col, row.Values[i])
			}
			sql := fmt.Sprintf("INSERT INTO %s (%s)%s VALUES (%s);", name(d), strings.Join(colNames, ", "), overriding, strings.Join(values, ", "))
			collector.collect(d.context(DiffOperationCreate, rowKey(row, d.pkIdx)), sql)
		}
	}

	for _, d := range ordered {
		for _, upd := range d.Updates {
			sets := make([]string, len(upd.Changed))
			changes := make([]ColumnChange, len(upd.Changed))
			for i, ci := range upd.Changed {
				col := d.Columns[ci]
				literal := formatDataLiteral(col, upd.Row.Values[ci])
				sets[i] = fmt.Sprintf("%s = %s", ir.QuoteIdentifier(col.Name), literal)
				changes[i] = ColumnChange{Column: col.Name, Old: upd.Old[i], New: literal}
			}
			where := make([]string, len(d.pkIdx))
			for i, pi := range d.pkIdx {
				col := d.Columns[pi]
				where[i] = fmt.Sprintf("%s = %s", ir.QuoteIdentifier(col.Name), formatDataLiteral(col, upd.Row.Values[pi]))
			}
			sql := fmt.Sprintf("UPDATE %s SET %s WHERE %s;", name(d), strings.Join(sets, ", "), strings.Join(where, " AND "))
			collector.collect(d.context(DiffOperationAlter, upd.Key, changes...), sql)
		}
	}

	for _, d := range reverseSlice(ordered) {
		d.emitDeletes(collector, name(d), false)
	}
}

// emitDeletes collects the per-row deletes flagged Early, or the rest.
func (d *tableDataDiff) emitDeletes(collector *diffCollector, name string, early bool) {
	for _, del := range d.Deletes {
		if del.Early != early {
			continue
		}
		where := make([]string, len(d.pkIdx))
		for i, pi := range d.pkIdx {
			col := d.Columns[pi]
			where[i] = fmt.Sprintf("%s = %s", ir.QuoteIdentifier(col.Name), formatDataLiteral(col, del.PKValues[i]))
		}
		sql := fmt.Sprintf("DELETE FROM %s WHERE %s;", name, strings.Join(where, " AND "))
		collector.collect(d.context(DiffOperationDrop, del.Key), sql)
	}
}

// context describes the statement for one row. changes has the columns that
// an UPDATE sets.
func (d *tableDataDiff) context(op DiffOperation, key string, changes ...ColumnChange) *diffContext {
	var sets []string
	for _, change := range changes {
		sets = append(sets, change.Column)
	}
	if op == DiffOperationAlter {
		// PostgreSQL computes a generated column again with every UPDATE of
		// its row. Which columns it is computed from is not worked out.
		sets = append(sets, d.generated...)
	}
	return &diffContext{
		Type:                DiffTypeTableData,
		Operation:           op,
		Path:                fmt.Sprintf("%s.%s.%s", d.Table.Schema, d.Table.Name, displayKey(key)),
		Source:              &dataRow{key: displayKey(key), table: d.Table.Name, sets: sets, schema: d.Table.Schema, changes: changes},
		CanRunInTransaction: true,
	}
}

// DataChange says what the row changes of a plan do to the rows that one
// table already has. Other tables can depend on exactly that: a foreign key
// with an action such as ON DELETE CASCADE changes their rows when a row is
// deleted, or a referenced column updated, with no statement of the plan
// naming them.
type DataChange struct {
	// Table is the name of the table, without its schema.
	Table string
	// Deletes is true when a row is deleted.
	Deletes bool
	// UpdatedColumns names, in order, the columns whose values an UPDATE can
	// change: the ones a statement sets, and once any row is updated the
	// generated columns of the table too.
	UpdatedColumns []string
}

// DataChanges returns one DataChange for each table that has a row change in
// the diffs, ordered by table name. A table with inserts only has one too.
//
// It reads the Source of each diff, which is not part of a plan file: the
// diffs must be the ones GenerateMigration returned, not ones read from JSON.
func DataChanges(diffs []Diff) []DataChange {
	byTable := map[string]*DataChange{}
	for _, d := range diffs {
		row, ok := d.Source.(*dataRow)
		if !ok {
			continue
		}
		change := byTable[row.table]
		if change == nil {
			change = &DataChange{Table: row.table}
			byTable[row.table] = change
		}
		if d.Operation == DiffOperationDrop {
			change.Deletes = true
		}
		for _, column := range row.sets {
			if !slices.Contains(change.UpdatedColumns, column) {
				change.UpdatedColumns = append(change.UpdatedColumns, column)
			}
		}
	}
	changes := make([]DataChange, 0, len(byTable))
	for _, name := range slices.Sorted(maps.Keys(byTable)) {
		slices.Sort(byTable[name].UpdatedColumns)
		changes = append(changes, *byTable[name])
	}
	return changes
}

var plainNumber = regexp.MustCompile(`^-?[0-9]+(\.[0-9]+)?([eE][-+]?[0-9]+)?$`)

// formatDataLiteral renders the text of a value, as it was read under
// ir.DataSessionSettings, as a SQL literal for the column. NULL is NULL.
// Numbers and booleans are written bare. Everything else is a string that
// PostgreSQL reads as the type of the column: the same text it printed for
// the value, which says the same under any TimeZone, DateStyle or
// IntervalStyle (see ir.DataSessionSettings).
//
// A string that holds a backslash is written as an escape string, E'...',
// which reads the same whether standard_conforming_strings is on or off.
func formatDataLiteral(col *ir.Column, v *string) string {
	if v == nil {
		return "NULL"
	}
	// The types are spelled as the inspector spells them: numeric(10,2) with
	// its modifier, and an array, a domain or an enum under another name.
	base, _, _ := strings.Cut(col.DataType, "(")
	switch base {
	case "smallint", "integer", "bigint", "numeric":
		// NaN and the infinities of numeric are strings.
		if plainNumber.MatchString(*v) {
			return *v
		}
	case "real", "double precision":
		// So are those of the floating-point types, and negative zero: a
		// bare -0 is the integer 0 with a minus sign in front of it.
		if plainNumber.MatchString(*v) && *v != "-0" {
			return *v
		}
	case "boolean":
		// A cast to text gives true and false, the output function t and f.
		switch *v {
		case "t", "true":
			return "true"
		case "f", "false":
			return "false"
		}
	}
	if strings.Contains(*v, `\`) {
		return "E'" + strings.NewReplacer(`\`, `\\`, "'", "''").Replace(*v) + "'"
	}
	return quoteString(*v)
}
