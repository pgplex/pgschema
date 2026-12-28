package diff

import (
	"slices"

	"github.com/pgplex/pgschema/ir"
)

// DataColumnForAdd returns the ADD COLUMN definition for a populated table.
// A required column without a default starts nullable when the row changes
// will supply every value. The plan also checks whether its domain allows NULL.
func DataColumnForAdd(table *ir.Table, col *ir.Column) *ir.Column {
	if !table.DataManaged || table.IsExternal || col.IsNullable || col.IsInherited ||
		col.DefaultValue != nil || col.IsGenerated || col.Identity != nil || col.IsSerial ||
		slices.Contains(table.IgnoredDataColumns, col.Name) {
		return col
	}
	interim := *col
	interim.IsNullable = true
	return &interim
}

// splitDataColumnChanges leaves the column in a state that accepts both the
// current and desired rows. The remaining ALTERs run after the updates and
// deletes. Keep them as ColumnDiffs so the online NOT NULL rewrite (including
// its separate validation transaction) runs in the same place.
func (d *ddlDiff) splitDataColumnChanges(targetSchema string) ([]Diff, bool) {
	if len(d.dataDiffs) == 0 {
		return nil, false
	}
	positions := func(columns []*ir.Column) map[string]int {
		byName := make(map[string]int, len(columns))
		for index, column := range columns {
			byName[column.Name] = index
		}
		return byName
	}

	after := newDiffCollector()
	var narrowed []*tableDiff
	for _, td := range d.modifiedTables {
		table := td.Table
		if !table.DataManaged || (len(td.ModifiedColumns) == 0 && len(td.AddedColumns) == 0) {
			continue
		}
		old := d.oldTables[table.Schema+"."+table.Name]
		if old == nil || len(old.Rows) == 0 {
			continue
		}
		for i, col := range td.AddedColumns {
			if interim := DataColumnForAdd(table, col); interim != col {
				td.AddedColumns[i] = interim
				finish := ColumnDiff{Old: interim, New: col}
				finish.collectSQL(table, targetSchema, after)
			}
		}
		oldIdx := positions(old.DataColumns())
		newIdx := positions(table.DataColumns())
		narrowedColumns := make(map[string]bool)
		for i, cd := range td.ModifiedColumns {
			col := cd.New
			idx, read := oldIdx[col.Name]
			if _, written := newIdx[col.Name]; !read || !written {
				continue
			}
			requireValue := !col.IsNullable && (cd.Old.IsNullable || cd.Old.InvalidNotNullConstraint != "") &&
				slices.ContainsFunc(old.Rows, func(row *ir.Row) bool { return row.Values[idx] == nil })
			interim := *col
			narrow := !cd.Inherited && prepareBackfillType(cd.Old, &interim)
			if !requireValue && !narrow {
				continue
			}

			if requireValue {
				interim.IsNullable = cd.Old.IsNullable
				interim.InvalidNotNullConstraint = cd.Old.InvalidNotNullConstraint
				// ADD IDENTITY itself requires NOT NULL.
				interim.Identity = cd.Old.Identity
			}
			if narrow {
				narrowedColumns[col.Name] = true
			}
			before, finish := *cd, *cd
			if requireValue && cd.Old.InvalidNotNullConstraint != "" {
				// Validation is emitted from the old column. Only the last
				// step should see the pending constraint.
				original := *cd.Old
				original.InvalidNotNullConstraint = ""
				before.Old = &original
			}
			before.New = &interim
			finish.Old = &interim
			td.ModifiedColumns[i] = &before
			finish.collectSQL(table, targetSchema, after)
		}
		if len(narrowedColumns) != 0 {
			narrowed = append(narrowed, &tableDiff{Table: table, TypeChangedColumns: narrowedColumns})
		}
	}
	for _, view := range d.allNewViews {
		if viewDependsOnRecreatedColumn(view, narrowed) {
			return after.diffs, true
		}
	}
	return after.diffs, false
}

// prepareBackfillType starts with the desired column and adjusts its type
// to hold both current and desired values. It reports whether an ALTER TYPE
// is still needed after the writes.
func prepareBackfillType(old, interim *ir.Column) bool {
	var narrow bool
	switch interim.DataType {
	case "numeric", "decimal":
		if old.DataType != interim.DataType || interim.Precision == nil {
			return false
		}
		narrow = true
		if old.Precision != nil {
			scale := func(col *ir.Column) int {
				if col.Scale == nil {
					return 0 // numeric(p) means numeric(p, 0)
				}
				return *col.Scale
			}
			oldScale, newScale := scale(old), scale(interim)
			oldDigits, newDigits := *old.Precision-oldScale, *interim.Precision-newScale
			if newScale >= oldScale && newDigits >= oldDigits {
				return false
			}
			if newScale > oldScale || newDigits > oldDigits {
				// One limit shrinks while the other grows. Either constrained
				// type could overflow or round values during the backfill.
				interim.Precision, interim.Scale = nil, nil
				return true
			}
		}
	case "varchar", "character varying":
		narrow = interim.MaxLength != nil && (old.DataType == "text" || (old.DataType == interim.DataType &&
			(old.MaxLength == nil || *old.MaxLength > *interim.MaxLength)))
	case "integer":
		narrow = old.DataType == "bigint"
	case "smallint":
		narrow = old.DataType == "bigint" || old.DataType == "integer"
	}
	if !narrow {
		return false
	}
	// Pure narrowing can wait until the original values are replaced.
	interim.DataType = old.DataType
	interim.MaxLength = old.MaxLength
	interim.Precision = old.Precision
	interim.Scale = old.Scale
	return true
}
