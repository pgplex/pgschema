package diff

import (
	"slices"

	"github.com/pgplex/pgschema/ir"
)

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
		if !table.DataManaged || len(td.ModifiedColumns) == 0 {
			continue
		}
		old := d.oldTables[table.Schema+"."+table.Name]
		if old == nil || len(old.Rows) == 0 {
			continue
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
			narrow := !cd.Inherited && narrowsDataColumn(cd.Old, col)
			if !requireValue && !narrow {
				continue
			}

			interim := *col
			if requireValue {
				interim.IsNullable = cd.Old.IsNullable
				interim.InvalidNotNullConstraint = cd.Old.InvalidNotNullConstraint
				// ADD IDENTITY itself requires NOT NULL.
				interim.Identity = cd.Old.Identity
			}
			if narrow {
				interim.DataType = cd.Old.DataType
				interim.MaxLength = cd.Old.MaxLength
				interim.Precision = cd.Old.Precision
				interim.Scale = cd.Old.Scale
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

// Move a conversion past the writes only when every desired value fits the
// old type without rounding or truncation. In particular, increasing the
// scale of a numeric column needs the new type before the first write.
func narrowsDataColumn(old, new *ir.Column) bool {
	switch new.DataType {
	case "numeric", "decimal":
		if old.DataType != new.DataType || new.Precision == nil {
			return false
		}
		if old.Precision == nil {
			return true
		}
		if old.Scale == nil || new.Scale == nil {
			return false
		}
		return *new.Scale <= *old.Scale && *new.Precision-*new.Scale <= *old.Precision-*old.Scale &&
			(*new.Precision != *old.Precision || *new.Scale != *old.Scale)
	case "varchar", "character varying":
		return new.MaxLength != nil && (old.DataType == "text" || (old.DataType == new.DataType &&
			(old.MaxLength == nil || *old.MaxLength > *new.MaxLength)))
	case "integer":
		return old.DataType == "bigint"
	case "smallint":
		return old.DataType == "bigint" || old.DataType == "integer"
	}
	return false
}
