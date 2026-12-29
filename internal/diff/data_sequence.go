package diff

import (
	"fmt"
	"math"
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
		var start, low, high, increment int64
		if column.Identity != nil {
			spec := ResolveIdentitySequenceSpec(column)
			start, low, high, increment = spec.EffectiveStart, spec.EffectiveMin, spec.EffectiveMax, spec.Increment
			sequence = fmt.Sprintf("pg_get_serial_sequence(%s, %s)", quoteString(tableName), quoteString(column.Name))
		} else {
			if schema == nil {
				continue
			}
			seq := schema.DefaultSequence(column)
			if seq == nil {
				continue
			}
			start, low, high, increment = seq.StartValue, math.MinInt64, math.MaxInt64, seq.Increment
			if seq.MinValue != nil {
				low = *seq.MinValue
			}
			if seq.MaxValue != nil {
				high = *seq.MaxValue
			}
			sequence = quoteString(getTableNameWithSchemaMode(schema.Name, seq.Name, targetSchema, qualifySchema))
		}

		ascending := increment > 0
		value, ok := furthestValue(d.Table.Rows, i, low, high, ascending)
		// Before its first use a sequence stands at its start, which it has
		// not given out yet.
		if !ok || (ascending && value < start) || (!ascending && value > start) {
			continue
		}
		unused, behind := start-1, "<"
		if !ascending {
			unused, behind = start+1, ">"
		}
		if (ascending && start == math.MinInt64) || (!ascending && start == math.MaxInt64) {
			continue
		}
		// A sequence that was restarted and not used since has no last value,
		// so where it stands is read with nextval() and taken back by one step.
		// Near its bound nextval() could fail, and the value is set as it is.
		target := strconv.FormatInt(value, 10)
		if ascending && value <= high-increment {
			target = fmt.Sprintf("greatest(nextval(%s) - %d, %d)", sequence, increment, value)
		} else if !ascending && value >= low-increment {
			target = fmt.Sprintf("least(nextval(%s) + %d, %d)", sequence, -increment, value)
		}
		statements[last] = append(statements[last], fmt.Sprintf("SELECT setval(%s, %s) WHERE coalesce(pg_sequence_last_value(%s), %d) %s %d;",
			sequence, target, sequence, unused, behind, value))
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
