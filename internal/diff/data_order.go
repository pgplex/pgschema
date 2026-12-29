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

// A partial index on a simple boolean flag has known membership. For
// expressions that we cannot evaluate, track updates to their inputs.
type keyFilter struct {
	flag        string
	expressions []string
}

func (f keyFilter) mayChange(op *rowOperation) bool {
	if len(f.expressions) == 0 {
		return false
	}
	changed := make(map[string]bool)
	for _, i := range op.changes {
		changed[op.table.Columns[i].Name] = true
	}
	// A predicate may refer to a generated column recomputed by this UPDATE.
	for _, col := range op.table.Table.Columns {
		if col.IsGenerated {
			changed[col.Name] = true
		}
	}
	for _, expr := range f.expressions {
		if expr == "" || exprReferencesAnyColumn(expr, changed) {
			return true
		}
	}
	return false
}

// Track both sides of an UPDATE as well as deletes and inserts.
func (d *tableDataDiff) keyChanges(columns []string, nullsNotDistinct bool, filter keyFilter) keyChanges {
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
	key := func(row *ir.Row, idx []int, flagIdx int) (string, bool) {
		if row == nil || idx == nil || newIdx == nil {
			return "", false
		}
		if filter.flag != "" {
			// WHERE flag excludes both false and NULL.
			v := row.Values[flagIdx]
			if v == nil || (*v != "true" && *v != "t") {
				return "", false
			}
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
			if d.numericColumns[newIdx[i]] && strings.Contains(v, ".") {
				v = strings.TrimSuffix(strings.TrimRight(v, "0"), ".")
			}
			parts[i] = "v" + v
		}
		return strings.Join(parts, keySeparator), true
	}
	keys := keyChanges{released: make(map[string][]*rowOperation), claimed: make(map[string][]*rowOperation)}
	if len(filter.expressions) != 0 {
		keys.kept = make(map[string][]*rowOperation)
	}
	oldFlag, newFlag := d.oldColIdx[filter.flag], d.colIdx[filter.flag]
	for _, ops := range [][]*rowOperation{d.Inserts, d.Updates, d.Deletes} {
		for _, op := range ops {
			old, had := key(op.before, oldIdx, oldFlag)
			newKey, has := key(op.after, newIdx, newFlag)
			if had && (!has || old != newKey) {
				keys.released[old] = append(keys.released[old], op)
			}
			if has && (!had || old != newKey) {
				keys.claimed[newKey] = append(keys.claimed[newKey], op)
			} else if has && filter.mayChange(op) {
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

func (deps rowDependencies) unique(d *tableDataDiff, key uniqueKey) error {
	// A generated value is absent from both rows. Group possible collisions
	// by the remaining columns. With no readable components the empty key
	// groups all deletes before updates and inserts.
	columns := key.columns
	var filter keyFilter
	for _, col := range d.Table.Columns {
		if col.IsGenerated && slices.Contains(columns, col.Name) {
			columns = slices.DeleteFunc(slices.Clone(columns), func(name string) bool { return name == col.Name })
			filter.expressions = append(filter.expressions, generatedExpr(col))
		}
	}

	// A boolean column predicate can be checked directly in both states.
	// For other predicates, an unchanged key might enter or leave the index.
	if key.partial != nil {
		where := key.partial.Where
		for _, col := range d.Columns {
			_, read := d.oldColIdx[col.Name]
			name := ir.QuoteIdentifier(col.Name)
			if read && col.DataType == "boolean" && (where == name || where == "("+name+")") {
				filter.flag = col.Name
				break
			}
		}
		if filter.flag == "" {
			filter.expressions = append(filter.expressions, where)
		}
	}
	keys := d.keyChanges(columns, key.nullsNotDistinct, filter)
	for k, claims := range keys.claimed {
		deps.require(claims, keys.released[k])
		deps.require(claims, keys.kept[k])
	}
	for k, updates := range keys.kept {
		if len(updates) > 1 {
			return fmt.Errorf("table %q: cannot order updates for unique key (%s) without evaluating %s. Split the change into separate plans that release the key before reusing it", d.Table.Name, strings.Join(key.columns, ", "), strings.Join(filter.expressions, ", "))
		}
		deps.require(updates, keys.released[k])
	}
	return nil
}

func (deps rowDependencies) foreignKey(child, parent *tableDataDiff, fk *ir.Constraint) {
	names := func(cols []*ir.ConstraintColumn) []string {
		names := make([]string, len(cols))
		for i, col := range cols {
			names[i] = col.Name
		}
		return names
	}
	keys := parent.keyChanges(names(fk.ReferencedColumns), false, keyFilter{})
	refs := child.keyChanges(names(fk.Columns), false, keyFilter{})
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
			if err := deps.unique(d, uk); err != nil {
				return nil, err
			}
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
	ordered := TopologicallySortTables(tables)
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
	partial          *ir.Index
}

// secondaryUniqueKeys lists immediate unique keys other than the primary
// key. Keep distinct predicates separate even when the columns match.
// Expression indexes cannot be evaluated and are skipped.
func secondaryUniqueKeys(table *ir.Table, pk []string) []uniqueKey {
	var keys []uniqueKey
	pkKey := strings.Join(pk, keySeparator)
	seen := make(map[string]int) // column set -> index in keys
	add := func(cols []string, nullsNotDistinct bool, partial *ir.Index) {
		k := strings.Join(cols, keySeparator)
		if len(cols) == 0 || k == pkKey {
			return
		}
		if partial != nil {
			keys = append(keys, uniqueKey{columns: cols, nullsNotDistinct: nullsNotDistinct, partial: partial})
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
		if c.Type != ir.ConstraintTypeUnique || c.InitiallyDeferred {
			continue
		}
		cols := make([]string, len(c.Columns))
		for i, cc := range c.Columns {
			cols[i] = cc.Name
		}
		add(cols, c.NullsNotDistinct, nil)
	}
	for _, name := range sortedKeys(table.Indexes) {
		idx := table.Indexes[name]
		if idx.Type != ir.IndexTypeUnique || idx.IsExpression {
			continue
		}
		cols := make([]string, len(idx.Columns))
		for i, ic := range idx.Columns {
			cols[i] = ic.Name
		}
		var partial *ir.Index
		if idx.IsPartial {
			partial = idx
		}
		add(cols, idx.NullsNotDistinct, partial)
	}
	sort.SliceStable(keys, func(a, b int) bool {
		return slices.Compare(keys[a].columns, keys[b].columns) < 0
	})
	return keys
}
