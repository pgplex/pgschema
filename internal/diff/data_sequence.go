package diff

import (
	"fmt"
	"slices"
	"strconv"

	"github.com/pgplex/pgschema/ir"
)

// advanceSequences returns, by the row operation it follows, the statements
// that move the sequences of the table past the values its rows give. Writing
// a serial or identity column explicitly leaves its sequence where it was, and
// a later INSERT without the column would draw a value that is taken.
//
// The desired rows are all the rows the table will have, so the last value is
// known here. Where the sequence stands is not: the statement checks that when
// it runs, and never moves a sequence back.
func (d *tableDataDiff) advanceSequences(schema *ir.Schema, ordered []*rowOperation, tableName, targetSchema string, qualifySchema bool) map[*rowOperation][]string {
	statements := make(map[*rowOperation][]string)
	for i, column := range d.Columns {
		var last *rowOperation
		for _, op := range ordered {
			if op.table == d && op.after != nil && (op.before == nil || slices.Contains(op.changes, i)) {
				last = op
			}
		}
		if last == nil {
			continue
		}

		var sequence string // SQL expression that names the sequence
		var low, high int64
		var ascending bool
		if column.Identity != nil {
			spec := ResolveIdentitySequenceSpec(column)
			low, high, ascending = spec.EffectiveMin, spec.EffectiveMax, spec.Ascending
			sequence = fmt.Sprintf("pg_get_serial_sequence(%s, %s)", quoteString(tableName), quoteString(column.Name))
		} else {
			if schema == nil {
				continue
			}
			seq := schema.DefaultSequence(column)
			if seq == nil {
				continue
			}
			// The inspector leaves out a minimum of 1 and the maximum of the type.
			low, ascending = 1, seq.Increment > 0
			_, high = identityTypeBounds(seq.DataType)
			if seq.MinValue != nil {
				low = *seq.MinValue
			}
			if seq.MaxValue != nil {
				high = *seq.MaxValue
			}
			sequence = quoteString(getTableNameWithSchemaMode(schema.Name, seq.Name, targetSchema, qualifySchema))
		}

		value, ok := furthestValue(d.Table.Rows, i, low, high, ascending)
		if !ok {
			continue
		}
		further, behind, notPast := "greatest", "<", "<="
		if !ascending {
			further, behind, notPast = "least", ">", ">="
		}
		// n is the last value the sequence gave. One that was created or
		// restarted and not used since has none, and nextval() then returns the
		// value it stands at. If that is past the rows, it is put back as not
		// used, which leaves the sequence as it was.
		lastValue := fmt.Sprintf("pg_sequence_last_value(%s)", sequence)
		statements[last] = append(statements[last], fmt.Sprintf(
			"SELECT setval(%s, %s(n, %d), n %s %d) FROM (SELECT coalesce(%s, nextval(%s)) AS n WHERE coalesce(%s %s %d, true)) AS s;",
			sequence, further, value, notPast, value, lastValue, sequence, lastValue, behind, value))
	}
	return statements
}

// furthestValue returns the value of a column that a sequence reaches last. It
// skips NULL and what the sequence cannot give: a value out of its bounds, or
// one that is no integer.
func furthestValue(rows []*ir.Row, column int, low, high int64, ascending bool) (int64, bool) {
	var furthest int64
	found := false
	for _, row := range rows {
		if row.Values[column] == nil {
			continue
		}
		value, err := strconv.ParseInt(*row.Values[column], 10, 64)
		if err != nil || value < low || value > high {
			continue
		}
		if !found || (ascending && value > furthest) || (!ascending && value < furthest) {
			furthest, found = value, true
		}
	}
	return furthest, found
}
