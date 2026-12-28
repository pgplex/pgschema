package ir

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"hash"
	"io"
	"slices"

	"github.com/pgplex/pgschema/ir/queries"
)

// RowDigest covers the values that survive the plan's schema changes.
// A primary key collation change can reorder the same rows between planning
// and the locked read. Sort a copy by projected text bytes so both checks
// agree without changing the inspected order used by schema fingerprints.
func RowDigest(rows []*Row, indexes []int) string {
	compare := func(a, b *string) int {
		switch {
		case a == b:
			return 0
		case a == nil:
			return -1
		case b == nil:
			return 1
		default:
			return cmp.Compare(*a, *b)
		}
	}
	ordered := slices.Clone(rows)
	slices.SortFunc(ordered, func(a, b *Row) int {
		if indexes == nil {
			return slices.CompareFunc(a.Values, b.Values, compare)
		}
		for _, i := range indexes {
			if c := compare(a.Values[i], b.Values[i]); c != 0 {
				return c
			}
		}
		return 0
	})
	h := sha256.New()
	HashRows(h, ordered, indexes)
	return fmt.Sprintf("%x", h.Sum(nil))
}

// HashRows appends the row encoding shared by schema fingerprints and row
// guards. A nil projection includes every value. Lengths delimit both rows
// and values, and the marker distinguishes NULL from the empty string.
func HashRows(h hash.Hash, rows []*Row, indexes []int) {
	length := func(n int) { h.Write(binary.BigEndian.AppendUint64(nil, uint64(n))) }
	length(len(rows))
	for _, row := range rows {
		width := len(row.Values)
		if indexes != nil {
			width = len(indexes)
		}
		length(width)
		for i := range width {
			idx := i
			if indexes != nil {
				idx = indexes[i]
			}
			value := row.Values[idx]
			if value == nil {
				h.Write([]byte{0})
				continue
			}
			h.Write([]byte{1})
			length(len(*value))
			io.WriteString(h, *value)
		}
	}
}

// ReadRowDigest reads the guard projection under the table lock. The first
// keyCount columns are the primary key, in index order.
func ReadRowDigest(ctx context.Context, db queries.DBTX, schema, table string, columns []string, keyCount int) (string, error) {
	if keyCount < 1 || keyCount > len(columns) {
		return "", fmt.Errorf("invalid primary key for table %q", table)
	}
	rows, err := readRows(ctx, db, table, rowQuery(schema, table, columns, columns[:keyCount]), len(columns))
	if err != nil {
		return "", err
	}
	return RowDigest(rows, nil), nil
}
