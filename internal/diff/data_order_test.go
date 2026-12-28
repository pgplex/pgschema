package diff

import (
	"testing"

	"github.com/pgplex/pgschema/ir"
	"github.com/stretchr/testify/require"
)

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

	// The old reference must disappear before the update. Only then can
	// the new city reference the new code.
	current := dataTestIR(country("A"), city([]string{"1", "A"}))
	desired := dataTestIR(country("B"), city([]string{"2", "B"}))
	diffs, err := GenerateMigrationForTarget(current, desired, "public", 0)
	require.NoError(t, err)
	require.Len(t, diffs, 3)
	require.Equal(t, "DELETE FROM city WHERE id = '1';", diffs[0].Statements[0].SQL)
	require.Equal(t, "UPDATE country SET code = 'B' WHERE id = '1';", diffs[1].Statements[0].SQL)
	require.Equal(t, "INSERT INTO city (id, country) VALUES ('2', 'B');", diffs[2].Statements[0].SQL)
}

// ValidateDataTables rejects self-references in the CLI. The diff entry
// points can also be called directly with an IR that has one.
func TestDataOrder_SelfReference(t *testing.T) {
	node := func(rows ...[]string) *ir.Table {
		table := dataTestTable("node", textColumns("id", "parent_id"), []string{"id"}, rows...)
		table.Constraints["parent"] = &ir.Constraint{
			Type: ir.ConstraintTypeForeignKey, Columns: constraintColumns("parent_id"),
			ReferencedTable: "node", ReferencedColumns: constraintColumns("id"),
		}
		return table
	}
	current := node([]string{"3", "\x00"}, []string{"4", "3"})
	desired := node([]string{"1", "2"}, []string{"2", "\x00"}, []string{"5", "5"})
	require.Equal(t, []string{
		"INSERT INTO node (id, parent_id) VALUES ('2', NULL);",
		"INSERT INTO node (id, parent_id) VALUES ('1', '2');",
		"INSERT INTO node (id, parent_id) VALUES ('5', '5');",
		"DELETE FROM node WHERE id = '4';",
		"DELETE FROM node WHERE id = '3';",
	}, dataSQL(t, current, desired))

	// RESTRICT still requires the child delete first even if the foreign
	// key's other checks are deferred until commit.
	empty := node()
	fk := empty.Constraints["parent"]
	fk.Deferrable, fk.InitiallyDeferred, fk.DeleteRule = true, true, "RESTRICT"
	require.Equal(t, []string{
		"DELETE FROM node WHERE id = '4';",
		"DELETE FROM node WHERE id = '3';",
	}, dataSQL(t, current, empty))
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
	diffs, err := GenerateMigrationForTarget(dataTestIR(country("A", "B", false)), dataTestIR(country("B", "A", false)), "public", 0)
	require.ErrorContains(t, err, "dependencies form a cycle")
	require.Empty(t, diffs)
	require.Len(t, dataSQL(t, country("A", "B", true), country("B", "A", true)), 2)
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
	require.Equal(t, []string{
		"DELETE FROM item WHERE id = '2';",
		"UPDATE item SET state = 'active' WHERE id = '1';",
	}, dataSQL(t, current, desired))
}

func TestDataOrder_PendingNotNull(t *testing.T) {
	current := dataTestTable("item", textColumns("id", "name"), []string{"id"}, []string{"1", "\x00"})
	current.Columns[1].IsNullable = false
	current.Columns[1].InvalidNotNullConstraint = "item_name_not_null"
	desired := dataTestTable("item", textColumns("id", "name"), []string{"id"}, []string{"1", "Anvil"})
	desired.Columns[1].IsNullable = false

	diffs, err := GenerateMigrationForTarget(dataTestIR(current), dataTestIR(desired), "public", 18)
	require.NoError(t, err)
	require.Len(t, diffs, 2)
	require.Equal(t, "UPDATE item SET name = 'Anvil' WHERE id = '1';", diffs[0].Statements[0].SQL)
	require.Equal(t, "ALTER TABLE item VALIDATE CONSTRAINT item_name_not_null;", diffs[1].Statements[0].SQL)
}

func TestDataOrder_NarrowAndBackfill(t *testing.T) {
	current := dataTestTable("item", textColumns("id", "name"), []string{"id"},
		[]string{"1", "\x00"}, []string{"2", "too long"})
	desired := dataTestTable("item", textColumns("id", "name"), []string{"id"}, []string{"1", "Anvil"})
	length := 5
	desired.Columns[1].DataType = "varchar"
	desired.Columns[1].MaxLength = &length
	desired.Columns[1].IsNullable = false

	diffs, err := GenerateMigrationForTarget(dataTestIR(current), dataTestIR(desired), "public", 19)
	require.NoError(t, err)
	require.Len(t, diffs, 4)
	require.Equal(t, "UPDATE item SET name = 'Anvil' WHERE id = '1';", diffs[0].Statements[0].SQL)
	require.Equal(t, "DELETE FROM item WHERE id = '2';", diffs[1].Statements[0].SQL)
	require.Contains(t, diffs[2].Statements[0].SQL, "ALTER COLUMN name TYPE varchar(5)")
	require.Equal(t, "ALTER TABLE item ALTER COLUMN name SET NOT NULL;", diffs[3].Statements[0].SQL)
}
