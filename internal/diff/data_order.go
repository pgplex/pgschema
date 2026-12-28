package diff

import (
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/pgplex/pgschema/ir"
)

type keyChanges struct {
	released, claimed, kept map[string][]*rowOperation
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
	oldIdx, newIdx := indexes(d.oldColIdx), indexes(d.colIdx)
	key := func(row *ir.Row, idx []int) (string, bool) {
		if row == nil || len(idx) == 0 || len(newIdx) == 0 {
			return "", false
		}
		parts := make([]string, len(idx))
		for i, pos := range idx {
			value := row.Values[pos]
			if value == nil {
				if !nullsNotDistinct {
					return "", false
				}
				parts[i] = "n"
				continue
			}
			// PostgreSQL preserves numeric scale in text but ignores it
			// for equality. Only normalize dependency keys, never writes.
			v := *value
			if d.Columns[newIdx[i]].DataType == "numeric" && strings.Contains(v, ".") {
				v = strings.TrimSuffix(strings.TrimRight(v, "0"), ".")
			}
			parts[i] = "v" + v
		}
		return strings.Join(parts, keySeparator), true
	}
	keys := keyChanges{released: make(map[string][]*rowOperation), claimed: make(map[string][]*rowOperation)}
	if includeUnchanged {
		keys.kept = make(map[string][]*rowOperation)
	}
	for _, ops := range [][]*rowOperation{d.Inserts, d.Updates, d.Deletes} {
		for _, op := range ops {
			old, had := key(op.before, oldIdx)
			newKey, has := key(op.after, newIdx)
			if had && (!has || old != newKey) {
				keys.released[old] = append(keys.released[old], op)
			}
			if has && (!had || old != newKey) {
				keys.claimed[newKey] = append(keys.claimed[newKey], op)
			} else if has && includeUnchanged {
				keys.kept[newKey] = append(keys.kept[newKey], op)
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
	// An UPDATE may enter or leave a partial index without changing the
	// indexed value. Schedule these updates after releases and before claims.
	keys := d.keyChanges(key.columns, key.nullsNotDistinct, key.partial)
	for k, claims := range keys.claimed {
		deps.require(claims, keys.released[k])
		deps.require(claims, keys.kept[k])
	}
	for k, updates := range keys.kept {
		deps.require(updates, keys.released[k])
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

type uniqueKey struct {
	columns          []string
	nullsNotDistinct bool
	partial          bool
}

// secondaryUniqueKeys lists immediate unique keys other than the primary
// key. A partial index counts as if it covered every row, since its
// predicate cannot be evaluated here.
// Expression indexes cannot be evaluated and are skipped.
func secondaryUniqueKeys(table *ir.Table, pk []string) []uniqueKey {
	var keys []uniqueKey
	pkKey := strings.Join(pk, keySeparator)
	seen := make(map[string]int) // column set -> index in keys
	add := func(cols []string, nullsNotDistinct, partial bool) {
		k := strings.Join(cols, keySeparator)
		if len(cols) == 0 || k == pkKey {
			return
		}
		if i, ok := seen[k]; ok {
			// Several definitions on the same columns: the strictest NULL
			// semantics decides whether NULLs can collide.
			keys[i].partial = keys[i].partial || partial
			keys[i].nullsNotDistinct = keys[i].nullsNotDistinct || nullsNotDistinct
			return
		}
		seen[k] = len(keys)
		keys = append(keys, uniqueKey{columns: cols, nullsNotDistinct: nullsNotDistinct, partial: partial})
	}
	for _, c := range table.Constraints {
		if c.Type != ir.ConstraintTypeUnique || c.InitiallyDeferred {
			continue
		}
		cols := make([]string, len(c.Columns))
		for i, cc := range c.Columns {
			cols[i] = cc.Name
		}
		add(cols, c.NullsNotDistinct, false)
	}
	for _, idx := range table.Indexes {
		if idx.Type != ir.IndexTypeUnique || idx.IsExpression {
			continue
		}
		cols := make([]string, len(idx.Columns))
		for i, ic := range idx.Columns {
			cols[i] = ic.Name
		}
		add(cols, idx.NullsNotDistinct, idx.IsPartial)
	}
	sort.Slice(keys, func(a, b int) bool {
		return slices.Compare(keys[a].columns, keys[b].columns) < 0
	})
	return keys
}
