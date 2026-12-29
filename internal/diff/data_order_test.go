package diff

import (
	"testing"

	"github.com/pgplex/pgschema/ir"
	"github.com/stretchr/testify/require"
)

func orderedChanges(t *testing.T, current, desired []*ir.Table) ([]string, error) {
	t.Helper()
	tables := func(list []*ir.Table) map[string]*ir.Table {
		m := make(map[string]*ir.Table)
		for _, table := range list {
			m[table.Schema+"."+table.Name] = table
		}
		return m
	}
	diffs, err := diffTableData(tables(current), tables(desired), dataTypes{}, "public")
	require.NoError(t, err)
	ops, err := orderRowOperations(diffs)
	if err != nil {
		return nil, err
	}
	var got []string
	for _, op := range ops {
		verb := "update"
		if op.before == nil {
			verb = "insert"
		} else if op.after == nil {
			verb = "delete"
		}
		got = append(got, verb+" "+op.table.Table.Name+" "+displayKey(op.key))
	}
	return got, nil
}

func TestDataOrder_ForeignKeyToUpdatedValue(t *testing.T) {
	country := func(code string) *ir.Table {
		table := dataTestTable("country", textColumns("id", "code"), []string{"id"}, []string{"1", code})
		table.Constraints["uk"] = &ir.Constraint{Type: ir.ConstraintTypeUnique, Columns: constraintColumns("code")}
		return table
	}
	city := func(rows ...[]string) *ir.Table {
		table := dataTestTable("city", textColumns("id", "country"), []string{"id"}, rows...)
		table.Constraints["fk"] = &ir.Constraint{
			Type: ir.ConstraintTypeForeignKey, Columns: constraintColumns("country"),
			ReferencedTable: "country", ReferencedColumns: constraintColumns("code"),
		}
		return table
	}
	before := []*ir.Table{country("A"), city([]string{"1", "A"})}
	after := []*ir.Table{country("B"), city([]string{"2", "B"})}
	got, err := orderedChanges(t, before, after)
	require.NoError(t, err)
	require.Equal(t, []string{"delete city 1", "update country 1", "insert city 2"}, got)
}

func TestDataOrder_SelfReference(t *testing.T) {
	node := func(rows ...[]string) *ir.Table {
		table := dataTestTable("node", textColumns("id", "parent_id"), []string{"id"}, rows...)
		table.Constraints["parent"] = &ir.Constraint{
			Type: ir.ConstraintTypeForeignKey, Columns: constraintColumns("parent_id"),
			ReferencedTable: "node", ReferencedColumns: constraintColumns("id"),
		}
		return table
	}
	before := []*ir.Table{node([]string{"3", "\x00"}, []string{"4", "3"})}
	after := []*ir.Table{node([]string{"1", "2"}, []string{"2", "\x00"}, []string{"5", "5"})}
	got, err := orderedChanges(t, before, after)
	require.NoError(t, err)
	require.Equal(t, []string{"insert node 2", "insert node 1", "insert node 5", "delete node 4", "delete node 3"}, got)

	empty := node()
	fk := empty.Constraints["parent"]
	fk.Deferrable, fk.InitiallyDeferred, fk.DeleteRule = true, true, "RESTRICT"
	got, err = orderedChanges(t, before, []*ir.Table{empty})
	require.NoError(t, err)
	require.Equal(t, []string{"delete node 4", "delete node 3"}, got)
}

func TestDataOrder_UniqueSwap(t *testing.T) {
	country := func(first, second string, deferred bool) *ir.Table {
		table := dataTestTable("country", textColumns("id", "code"), []string{"id"},
			[]string{"1", first}, []string{"2", second})
		table.Constraints["code_key"] = &ir.Constraint{
			Type: ir.ConstraintTypeUnique, Columns: constraintColumns("code"),
			Deferrable: deferred, InitiallyDeferred: deferred,
		}
		return table
	}
	for _, deferred := range []bool{false, true} {
		got, err := orderedChanges(t, []*ir.Table{country("A", "B", deferred)}, []*ir.Table{country("B", "A", deferred)})
		if deferred {
			require.NoError(t, err)
			require.Equal(t, []string{"update country 1", "update country 2"}, got)
		} else {
			require.ErrorContains(t, err, "dependencies form a cycle")
			require.Empty(t, got)
		}
	}
}

func TestDataOrder_PartialIndex(t *testing.T) {
	// The UPDATE enters the partial index without changing code.
	current := dataTestTable("item", textColumns("id", "code", "state"), []string{"id"},
		[]string{"1", "A", "inactive"}, []string{"2", "A", "active"})
	desired := dataTestTable("item", textColumns("id", "code", "state"), []string{"id"},
		[]string{"1", "A", "active"})
	desired.Indexes["active_code"] = &ir.Index{
		Type: ir.IndexTypeUnique, IsPartial: true, Where: "state = 'active'",
		Columns: []*ir.IndexColumn{{Name: "code"}},
	}
	got, err := orderedChanges(t, []*ir.Table{current}, []*ir.Table{desired})
	require.NoError(t, err)
	require.Equal(t, []string{"delete item 2", "update item 1"}, got)
}

func TestDataOrder_NullKeys(t *testing.T) {
	for _, nullsNotDistinct := range []bool{true, false} {
		current := dataTestTable("item", textColumns("id", "value"), []string{"id"}, []string{"1", "\x00"})
		desired := dataTestTable("item", textColumns("id", "value"), []string{"id"}, []string{"2", "\x00"})
		desired.Constraints["unique_value"] = &ir.Constraint{
			Type: ir.ConstraintTypeUnique, Columns: constraintColumns("value"), NullsNotDistinct: nullsNotDistinct,
		}
		got, err := orderedChanges(t, []*ir.Table{current}, []*ir.Table{desired})
		require.NoError(t, err)
		if nullsNotDistinct {
			require.Equal(t, []string{"delete item 1", "insert item 2"}, got)
		} else {
			require.Equal(t, []string{"insert item 2", "delete item 1"}, got)
		}
	}
}

func TestDataOrder_LeavePartialIndex(t *testing.T) {
	// The UPDATE frees the code for an INSERT by changing only the predicate.
	current := dataTestTable("item", textColumns("id", "code", "state"), []string{"id"},
		[]string{"2", "A", "active"})
	desired := dataTestTable("item", textColumns("id", "code", "state"), []string{"id"},
		[]string{"1", "A", "active"}, []string{"2", "A", "inactive"})
	desired.Indexes["active_code"] = &ir.Index{
		Type: ir.IndexTypeUnique, IsPartial: true, Where: "state = 'active'",
		Columns: []*ir.IndexColumn{{Name: "code"}},
	}
	got, err := orderedChanges(t, []*ir.Table{current}, []*ir.Table{desired})
	require.NoError(t, err)
	require.Equal(t, []string{"update item 2", "insert item 1"}, got)
}

func TestDataOrder_NumericKeys(t *testing.T) {
	parent := func(rows ...[]string) *ir.Table {
		cols := textColumns("id", "code")
		cols[1].DataType = "numeric"
		table := dataTestTable("parent", cols, []string{"id"}, rows...)
		table.Constraints["uk"] = &ir.Constraint{Type: ir.ConstraintTypeUnique, Columns: constraintColumns("code")}
		return table
	}
	child := func(rows ...[]string) *ir.Table {
		cols := textColumns("id", "ref")
		cols[1].DataType = "numeric"
		table := dataTestTable("child", cols, []string{"id"}, rows...)
		table.Constraints["fk"] = &ir.Constraint{
			Type: ir.ConstraintTypeForeignKey, Columns: constraintColumns("ref"),
			ReferencedTable: "parent", ReferencedColumns: constraintColumns("code"),
		}
		return table
	}
	before := []*ir.Table{parent([]string{"1", "2.00"}), child()}
	after := []*ir.Table{parent([]string{"1", "1.0"}, []string{"2", "2.0"}), child([]string{"1", "1.00"})}
	got, err := orderedChanges(t, before, after)
	require.NoError(t, err)
	require.Equal(t, []string{"update parent 1", "insert parent 2", "insert child 1"}, got)

	after = []*ir.Table{parent([]string{"1", "1.0"}), child([]string{"1", "1.00"})}
	got, err = orderedChanges(t, before, after)
	require.NoError(t, err)
	require.Equal(t, []string{"update parent 1", "insert child 1"}, got)
}

func TestDataOrder_GeneratedUniqueColumn(t *testing.T) {
	item := func(rows ...[]string) *ir.Table {
		cols := textColumns("id", "raw", "code")
		cols[2].IsGenerated = true
		cols[2].GeneratedExpr = new("lower(raw)")
		table := dataTestTable("item", cols, []string{"id"}, rows...)
		table.Constraints["uk"] = &ir.Constraint{Type: ir.ConstraintTypeUnique, Columns: constraintColumns("code")}
		return table
	}
	current := item([]string{"1", "ABC"})
	desired := item([]string{"2", "abc"})
	got, err := orderedChanges(t, []*ir.Table{current}, []*ir.Table{desired})
	require.NoError(t, err)
	require.Equal(t, []string{"delete item 1", "insert item 2"}, got)

	// An update can both claim a deleted row's value and free its own.
	current = item([]string{"1", "ABC"}, []string{"2", "XYZ"})
	desired = item([]string{"2", "abc"}, []string{"3", "xyz"})
	got, err = orderedChanges(t, []*ir.Table{current}, []*ir.Table{desired})
	require.NoError(t, err)
	require.Equal(t, []string{"delete item 1", "update item 2", "insert item 3"}, got)
}

// What an expression index holds is not known here, and the columns it is over
// say nothing about it: only the unique keys next to it order the rows.
func TestDataOrder_UniqueExpressionIndex(t *testing.T) {
	item := func(id string) *ir.Table {
		table := dataTestTable("item", textColumns("id", "code"), []string{"id"}, []string{id, "A"})
		table.Indexes["expression"] = &ir.Index{
			Type: ir.IndexTypeUnique, IsExpression: true, Columns: []*ir.IndexColumn{{Name: "code"}},
		}
		return table
	}
	got, err := orderedChanges(t, []*ir.Table{item("1")}, []*ir.Table{item("2")})
	require.NoError(t, err)
	require.Equal(t, []string{"insert item 2", "delete item 1"}, got)

	desired := item("2")
	desired.Indexes["plain"] = &ir.Index{Type: ir.IndexTypeUnique, Columns: []*ir.IndexColumn{{Name: "code"}}}
	got, err = orderedChanges(t, []*ir.Table{item("1")}, []*ir.Table{desired})
	require.NoError(t, err)
	require.Equal(t, []string{"delete item 1", "insert item 2"}, got)
}

func TestDataOrder_PartialIndexSwap(t *testing.T) {
	item := func(where, first, second string) *ir.Table {
		cols := textColumns("id", "code", "active")
		cols[2].DataType = "boolean"
		table := dataTestTable("item", cols, []string{"id"}, []string{"1", "A", first}, []string{"2", "A", second})
		table.Indexes["active_code"] = &ir.Index{
			Type: ir.IndexTypeUnique, IsPartial: true, Where: where,
			Columns: []*ir.IndexColumn{{Name: "code"}},
		}
		return table
	}
	for _, where := range []string{"active", "(active)"} {
		before, after := item(where, "false", "true"), item(where, "true", "false")
		got, err := orderedChanges(t, []*ir.Table{before}, []*ir.Table{after})
		require.NoError(t, err)
		require.Equal(t, []string{"update item 2", "update item 1"}, got)
		got, err = orderedChanges(t, []*ir.Table{after}, []*ir.Table{before})
		require.NoError(t, err)
		require.Equal(t, []string{"update item 1", "update item 2"}, got)
	}
	// An arbitrary SQL predicate cannot be evaluated from the key alone.
	before, after := item("active IS TRUE", "false", "true"), item("active IS TRUE", "true", "false")
	got, err := orderedChanges(t, []*ir.Table{before}, []*ir.Table{after})
	require.ErrorContains(t, err, "cannot order")
	require.Empty(t, got)
}

func TestDataOrder_UnrelatedUpdates(t *testing.T) {
	item := func(first, second string) *ir.Table {
		cols := textColumns("id", "raw", "label", "code")
		cols[3].IsGenerated = true
		cols[3].GeneratedExpr = new("lower(raw)")
		table := dataTestTable("item", cols, []string{"id"},
			[]string{"1", "ABC", first}, []string{"2", "DEF", second})
		table.Constraints["uk"] = &ir.Constraint{Type: ir.ConstraintTypeUnique, Columns: constraintColumns("code")}
		return table
	}
	before, after := item("one", "two"), item("first", "second")
	got, err := orderedChanges(t, []*ir.Table{before}, []*ir.Table{after})
	require.NoError(t, err)
	require.Equal(t, []string{"update item 1", "update item 2"}, got)

	// Both generated keys might change. Neither row can safely go first.
	after.Rows[0].Values[1], after.Rows[1].Values[1] = new("def"), new("abc")
	got, err = orderedChanges(t, []*ir.Table{before}, []*ir.Table{after})
	require.ErrorContains(t, err, "cannot order")
	require.Empty(t, got)
}
