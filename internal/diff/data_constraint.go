package diff

import (
	"maps"
	"slices"

	"github.com/pgplex/pgschema/ir"
)

// Constraints on existing tables check all their rows when added. A backfill
// may be precisely what makes those rows valid. Keep drops before the writes,
// but install the new definitions (and their comments) after the repairs.
func (d *ddlDiff) constraintsAfterData(rows []*tableDataDiff) map[DiffSource]bool {
	if len(rows) == 0 {
		return nil
	}
	changed := make(map[string]bool)
	for _, row := range rows {
		changed[row.Table.Schema+"."+row.Table.Name] = true
	}
	later := make(map[DiffSource]bool)
	for _, td := range d.modifiedTables {
		local := changed[td.Table.Schema+"."+td.Table.Name]
		deferConstraint := func(c *ir.Constraint) {
			if c.Type == ir.ConstraintTypePrimaryKey {
				return // managed rows require a stable primary key
			}
			if local || (c.Type == ir.ConstraintTypeForeignKey && changed[fkReferencedTableKey(c)]) {
				later[c] = true
			}
		}
		for _, c := range td.AddedConstraints {
			deferConstraint(c)
		}
		for _, change := range td.ModifiedConstraints {
			deferConstraint(change.New)
		}
		if local {
			// A non-unique index can stay in place during repairs. Keep the
			// normal replacement order when the old index enforces uniqueness.
			unique := make(map[string]bool)
			for _, old := range td.DroppedIndexes {
				unique[old.Name] = old.Type == ir.IndexTypeUnique
			}
			for _, idx := range td.AddedIndexes {
				if idx.Type == ir.IndexTypeUnique && !unique[idx.Name] {
					later[idx] = true
				}
			}
		}
	}
	// This includes foreign keys of new tables bound to a key created on
	// an existing table. They must still follow the referenced unique key.
	for _, fk := range d.fkPostAdds {
		if changed[fkReferencedTableKey(fk.constraint)] || changed[fk.table.Schema+"."+fk.table.Name] {
			later[fk.constraint] = true
		}
	}
	if len(later) == 0 {
		return nil
	}

	// Only keys enforced during the backfill should constrain its order.
	// For instance, swapping values is legal before adding a UNIQUE key.
	// Leave the desired IR unchanged for DDL generation and other callers.
	for _, row := range rows {
		table := *row.Table
		table.Constraints = maps.Clone(table.Constraints)
		table.Indexes = maps.Clone(table.Indexes)
		maps.DeleteFunc(table.Constraints, func(_ string, c *ir.Constraint) bool { return later[c] })
		maps.DeleteFunc(table.Indexes, func(_ string, i *ir.Index) bool { return later[i] })
		row.Table = &table
	}
	return later
}

// Keep each step intact for online planning, with keys before referencing
// foreign keys, even if their original table order was different.
func (c *diffCollector) finishDataConstraints() {
	if len(c.afterData) == 0 {
		return
	}
	var keys, foreignKeys []Diff
	c.diffs = slices.DeleteFunc(c.diffs, func(step Diff) bool {
		// Index replacements emit an ALTER containing both DROP and CREATE.
		if !c.afterData[step.Source] || (step.Operation != DiffOperationCreate && step.Operation != DiffOperationAlter) {
			return false
		}
		if fk, ok := step.Source.(*ir.Constraint); ok && fk.Type == ir.ConstraintTypeForeignKey {
			foreignKeys = append(foreignKeys, step)
		} else {
			keys = append(keys, step)
		}
		return true
	})
	c.diffs = append(c.diffs, keys...)
	c.diffs = append(c.diffs, foreignKeys...)
}
