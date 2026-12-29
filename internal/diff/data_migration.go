package diff

import (
	"maps"
	"slices"

	"github.com/pgplex/pgschema/ir"
)

// RowChange identifies a row and describes the column assignments of an
// UPDATE. A plan can save this alongside the SQL to display the change.
type RowChange struct {
	Schema string `json:"schema"`
	Table  string `json:"table"`
	// Key is the primary key of the row as the plan prints it (see displayKey).
	Key string `json:"key"`
	// Changes has one entry for each column an UPDATE sets, in the order of
	// its SET clause. An INSERT and a DELETE have none.
	Changes []ColumnChange `json:"changes,omitempty"`
}

// ColumnChange describes a single SET assignment. Both values are SQL
// literals, so NULL and the text 'NULL' remain distinct.
type ColumnChange struct {
	Column string `json:"column"`
	// Old is nil when no value was read from the database: the plan adds the
	// column, or its values were generated.
	Old *string `json:"old,omitempty"`
	New string  `json:"new"`
}

// dataRow links a row statement to its display information and its table's
// shared preconditions. Diff.Source is excluded from JSON.
type dataRow struct {
	RowChange
	guard *DataChange
}

func (r *dataRow) GetObjectName() string { return r.Key }

// RowChangeOf returns display information for one generated row statement.
// A diff read back from JSON no longer has its source.
func RowChangeOf(d Diff) *RowChange {
	row, ok := d.Source.(*dataRow)
	if !ok {
		return nil
	}
	return &row.RowChange
}

// DataChanges returns one guard per changed table in stable lock order.
// A table with inserts only also needs a guard to catch concurrent inserts.
func DataChanges(diffs []Diff) []DataChange {
	byTable := make(map[string]*DataChange)
	for _, d := range diffs {
		if row, ok := d.Source.(*dataRow); ok {
			byTable[row.Table] = row.guard
		}
	}
	changes := make([]DataChange, 0, len(byTable))
	for _, name := range slices.Sorted(maps.Keys(byTable)) {
		changes = append(changes, *byTable[name])
	}
	return changes
}

func generateDataSQL(diffs []*tableDataDiff, desired *ir.IR, targetSchema string, qualifySchema bool) ([]Diff, error) {
	ordered, err := orderRowOperations(diffs)
	if err != nil {
		return nil, err
	}
	sequences := make(map[*rowOperation][]string)
	for _, d := range diffs {
		schema, _ := desired.GetSchema(d.Table.Schema)
		name := getTableNameWithSchemaMode(d.Table.Schema, d.Table.Name, targetSchema, qualifySchema)
		maps.Copy(sequences, d.advanceSequences(schema, ordered, name, targetSchema, qualifySchema))
	}
	collector := newDiffCollector()
	for _, op := range ordered {
		d := op.table
		table := d.Table
		render := rowSQL{
			name:      getTableNameWithSchemaMode(table.Schema, table.Name, targetSchema, qualifySchema),
			columns:   d.Columns,
			pkIdx:     d.pkIdx,
			oldColIdx: d.oldColIdx,
		}
		row := &dataRow{
			RowChange: RowChange{Schema: table.Schema, Table: table.Name, Key: displayKey(op.key)},
			guard:     d.guard,
		}
		ctx := &diffContext{
			Type:                DiffTypeTableData,
			Path:                Path(row.Schema, row.Table, row.Key),
			Source:              row,
			CanRunInTransaction: true,
		}
		switch {
		case op.before == nil:
			ctx.Operation = DiffOperationCreate
			collector.collect(ctx, render.insert(op.after))
		case op.after == nil:
			ctx.Operation = DiffOperationDrop
			collector.collect(ctx, render.delete(op.before))
		default:
			ctx.Operation = DiffOperationAlter
			for _, i := range op.changes {
				col := d.Columns[i]
				change := ColumnChange{Column: col.Name, New: FormatDataLiteral(col, op.after.Values[i])}
				// A retyped column can have a different literal for the same
				// text. Missing or previously generated columns have no old value.
				if j, ok := d.oldColIdx[col.Name]; ok {
					change.Old = new(FormatDataLiteral(d.oldColumns[j], op.before.Values[j]))
				}
				row.Changes = append(row.Changes, change)
			}
			collector.collect(ctx, render.update(op.before, op.after, op.changes))
		}
		// Part of the same change, so that the plan lists the row once.
		step := &collector.diffs[len(collector.diffs)-1]
		for _, sql := range sequences[op] {
			step.Statements = append(step.Statements, SQLStatement{SQL: sql, CanRunInTransaction: true})
		}
	}
	return collector.diffs, nil
}
