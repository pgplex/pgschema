package ir

import (
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"hash"
	"io"
)

// RowDigest covers every row in primary key order, projected onto the columns
// that still read the same way after the plan's schema changes.
func RowDigest(rows []*Row, indexes []int) string {
	h := sha256.New()
	HashRows(h, rows, indexes)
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
