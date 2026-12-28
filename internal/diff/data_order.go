package diff

import (
	"fmt"
	"slices"

	"github.com/pgplex/pgschema/ir"
)

type keyChanges struct {
	released, claimed map[string][]*rowOperation
}

// Track both sides of an UPDATE as well as deletes and inserts.
func (d *tableDataDiff) keyChanges(columns []string, nullsNotDistinct, includeUnchanged bool) keyChanges {
	indexes := func(cols map[string]int) []int {
		idx := make([]int, len(columns))
		for i, name := range columns {
			pos, ok := cols[name]
			if !ok {
				return nil // added, generated or ignored column
			}
			idx[i] = pos
		}
		return idx
	}
	key := func(row *ir.Row, idx []int) (string, bool) {
		if row == nil || len(idx) == 0 {
			return "", false
		}
		if nullsNotDistinct {
			return nullAwareKey(row, idx), true
		}
		return completeRowKey(row, idx)
	}
	keys := keyChanges{released: make(map[string][]*rowOperation), claimed: make(map[string][]*rowOperation)}
	oldIdx, newIdx := indexes(d.oldColIdx), indexes(d.colIdx)
	for _, ops := range [][]*rowOperation{d.Inserts, d.Updates, d.Deletes} {
		for _, op := range ops {
			old, had := key(op.before, oldIdx)
			newKey, has := key(op.after, newIdx)
			if had && (!has || old != newKey) {
				keys.released[old] = append(keys.released[old], op)
			}
			// An update can enter a partial unique index without changing
			// the indexed value. Keep that claim against other releases.
			if has && (includeUnchanged || !had || old != newKey) {
				keys.claimed[newKey] = append(keys.claimed[newKey], op)
			}
		}
	}
	return keys
}

// Keep prerequisites for the same value grouped: a partial unique index
// can have many candidate holders and claimants of one key.
type rowDependencies map[*rowOperation][][]*rowOperation

func (deps rowDependencies) require(ops, first []*rowOperation) {
	if len(first) != 0 {
		for _, op := range ops {
			deps[op] = append(deps[op], first)
		}
	}
}

func (deps rowDependencies) unique(d *tableDataDiff, key uniqueKey) {
	keys := d.keyChanges(key.columns, key.nullsNotDistinct, true)
	for k, claims := range keys.claimed {
		deps.require(claims, keys.released[k])
	}
}

func (deps rowDependencies) foreignKey(child, parent *tableDataDiff, fk *ir.Constraint) {
	names := func(cols []*ir.ConstraintColumn) []string {
		names := make([]string, len(cols))
		for i, col := range cols {
			names[i] = col.Name
		}
		return names
	}
	keys := parent.keyChanges(names(fk.ReferencedColumns), false, false)
	refs := child.keyChanges(names(fk.Columns), false, false)
	// Release a reference before its parent key disappears. RESTRICT
	// still fires immediately on an initially deferred foreign key.
	for k, drops := range keys.released {
		if fk.InitiallyDeferred {
			drops = slices.DeleteFunc(drops, func(op *rowOperation) bool {
				if op.after == nil {
					return fk.DeleteRule != "RESTRICT"
				}
				return fk.UpdateRule != "RESTRICT"
			})
		}
		deps.require(drops, refs.released[k])
	}
	if !fk.InitiallyDeferred {
		for k, claims := range refs.claimed {
			deps.require(claims, keys.claimed[k])
		}
	}
}

// Keep the usual table and statement order for independent changes. Visit
// prerequisites first, including those of a delete pulled ahead of an insert.
func orderRowOperations(diffs []*tableDataDiff) ([]*rowOperation, error) {
	byTable := make(map[ir.TableRef]*tableDataDiff, len(diffs))
	var tables []*ir.Table
	for _, d := range diffs {
		byTable[ir.TableRef{Schema: d.Table.Schema, Name: d.Table.Name}] = d
		tables = append(tables, d.Table)
	}
	deps := make(rowDependencies)
	for _, d := range diffs {
		for _, uk := range secondaryUniqueKeys(d.Table, d.key) {
			deps.unique(d, uk)
		}
		for _, name := range sortedKeys(d.Table.Constraints) {
			fk := d.Table.Constraints[name]
			if fk.Type != ir.ConstraintTypeForeignKey {
				continue
			}
			schema := fk.ReferencedSchema
			if schema == "" {
				schema = d.Table.Schema
			}
			if parent := byTable[ir.TableRef{Schema: schema, Name: fk.ReferencedTable}]; parent != nil {
				deps.foreignKey(d, parent, fk)
			}
		}
	}

	var inserts, updates, deletes []*rowOperation
	ordered := topologicallySortTables(tables)
	for _, table := range ordered {
		d := byTable[ir.TableRef{Schema: table.Schema, Name: table.Name}]
		inserts = append(inserts, d.Inserts...)
		updates = append(updates, d.Updates...)
	}
	for _, table := range reverseSlice(ordered) {
		d := byTable[ir.TableRef{Schema: table.Schema, Name: table.Name}]
		deletes = append(deletes, d.Deletes...)
	}

	const (
		visiting = iota + 1
		done
	)
	state := make(map[*rowOperation]int)
	var result []*rowOperation
	var visit func(*rowOperation) error
	visit = func(op *rowOperation) error {
		switch state[op] {
		case done:
			return nil
		case visiting:
			return fmt.Errorf("table %q: cannot order row changes involving primary key (%s): unique or foreign key dependencies form a cycle. Split the change into separate plans using an intermediate value", op.table.Table.Name, displayKey(op.key))
		}
		state[op] = visiting
		for _, group := range deps[op] {
			for _, first := range group {
				if first == op { // a row can reference itself
					continue
				}
				if err := visit(first); err != nil {
					return err
				}
			}
		}
		state[op] = done
		result = append(result, op)
		return nil
	}
	for _, op := range slices.Concat(inserts, updates, deletes) {
		if err := visit(op); err != nil {
			return nil, err
		}
	}
	return result, nil
}
