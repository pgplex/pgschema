package diff

import (
	"testing"

	"github.com/pgplex/pgschema/ir"
	"github.com/pgplex/pgschema/testutil"
	"github.com/stretchr/testify/require"
)

// Supply the row step directly so these tests isolate its placement among
// column changes, independently of how rows are compared.
func backfillDiff(old, desired *ir.Column, value *string, update string) *ddlDiff {
	old.Name, desired.Name = "amount", "amount"
	before := &ir.Table{
		Schema: "public", Name: "price", DataManaged: true,
		Columns: []*ir.Column{old}, Rows: []*ir.Row{{Values: []*string{value}}},
	}
	after := &ir.Table{Schema: "public", Name: "price", DataManaged: true, Columns: []*ir.Column{desired}}
	return &ddlDiff{
		oldTables:    map[string]*ir.Table{"public.price": before},
		allNewTables: map[string]*ir.Table{"public.price": after},
		modifiedTables: []*tableDiff{{
			Table: after, ModifiedColumns: []*ColumnDiff{{Old: old, New: desired}},
		}},
		dataDiffs: []Diff{{Statements: []SQLStatement{{SQL: update, CanRunInTransaction: true}}}},
	}
}

func backfillSteps(d *ddlDiff) []Diff {
	collector := newDiffCollector()
	d.generateModifySQL("public", collector, map[string]bool{}, nil)
	return collector.diffs
}

func TestDataColumnBackfill(t *testing.T) {
	const (
		update     = "UPDATE price SET amount = 1;"
		setNotNull = "ALTER TABLE price ALTER COLUMN amount SET NOT NULL;"
	)
	for _, tc := range []struct {
		name   string
		change func(*ddlDiff)
		want   []string
	}{
		{"fill null first", nil, []string{update, setNotNull}},
		{"validate old constraint once", func(d *ddlDiff) {
			old := d.oldTables["public.price"].Columns[0]
			old.IsNullable = false
			old.InvalidNotNullConstraint = "amount_nn"
		}, []string{update, "ALTER TABLE price VALIDATE CONSTRAINT amount_nn;"}},
		{"no nulls", func(d *ddlDiff) { d.oldTables["public.price"].Rows[0].Values[0] = new("2") }, []string{setNotNull, update}},
		{"empty table", func(d *ddlDiff) { d.oldTables["public.price"].Rows = nil }, []string{setNotNull, update}},
		{"no old table", func(d *ddlDiff) { d.oldTables = nil }, []string{setNotNull, update}},
		{"no row changes", func(d *ddlDiff) { d.dataDiffs = nil }, []string{setNotNull}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := backfillDiff(&ir.Column{DataType: "integer", IsNullable: true}, &ir.Column{DataType: "integer"}, nil, update)
			if tc.change != nil {
				tc.change(d)
			}
			var got []string
			for _, step := range backfillSteps(d) {
				require.Len(t, step.Statements, 1)
				got = append(got, step.Statements[0].SQL)
				if step.Statements[0].SQL != update {
					require.IsType(t, &ColumnDiff{}, step.Source)
					require.Equal(t, DiffTypeTableColumn, step.Type)
				}
			}
			require.Equal(t, tc.want, got)
		})
	}
}

func TestDataColumnBackfillWithDependentView(t *testing.T) {
	const update = "UPDATE price SET amount = 1;"
	d := backfillDiff(&ir.Column{DataType: "integer", IsNullable: true}, &ir.Column{DataType: "smallint"}, new("40000"), update)
	old := d.oldTables["public.price"]
	old.Rows = append(old.Rows, &ir.Row{Values: []*string{nil}})
	view := &ir.View{Schema: "public", Name: "amounts", Definition: "SELECT amount FROM price"}
	d.allNewViews = map[string]*ir.View{"public.amounts": view}
	d.deferredAddedViews = []*ir.View{view}
	steps := backfillSteps(d)
	require.Len(t, steps, 4)
	require.Equal(t, update, steps[0].Statements[0].SQL)
	require.Contains(t, steps[1].Statements[0].SQL, "TYPE smallint")
	require.Contains(t, steps[2].Statements[0].SQL, "SET NOT NULL")
	require.Equal(t, DiffTypeView, steps[3].Type)

	// The original value overflows smallint. A view created too soon also
	// prevents PostgreSQL from changing the type of the column it reads.
	conn, _, _, _, _, _ := testutil.ConnectToPostgres(t, sharedTestPostgres)
	defer conn.Close()
	tx, err := conn.BeginTx(t.Context(), nil)
	require.NoError(t, err)
	defer tx.Rollback()
	_, err = tx.Exec("CREATE TEMP TABLE price (amount integer); INSERT INTO price VALUES (40000), (NULL)")
	require.NoError(t, err)
	_, err = tx.Exec(buildSQLFromSteps(steps))
	require.NoError(t, err)
	var count int
	require.NoError(t, tx.QueryRow("SELECT count(*) FROM amounts WHERE amount = 1").Scan(&count))
	require.Equal(t, 2, count)
}

func TestDataColumnWidenBeforeBackfill(t *testing.T) {
	// A higher scale must be in place before the write, or it rounds 1.25.
	const update = "UPDATE price SET amount = 1.25;"
	old := &ir.Column{DataType: "numeric", Precision: new(6), Scale: new(1)}
	desired := &ir.Column{DataType: "numeric", Precision: new(6), Scale: new(2)}
	steps := backfillSteps(backfillDiff(old, desired, new("1.2"), update))
	require.Len(t, steps, 2)
	require.Contains(t, steps[0].Statements[0].SQL, "TYPE numeric")
	require.Equal(t, update, steps[1].Statements[0].SQL)
}
