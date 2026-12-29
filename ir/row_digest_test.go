package ir

import (
	"crypto/sha256"
	"slices"
	"testing"
)

func TestRowDigest(t *testing.T) {
	row := func(a, b string, c *string) *Row { return &Row{Values: []*string{&a, &b, c}} }
	empty := ""
	rows := []*Row{row("ab", "c", nil), row("d", "e", &empty)}
	want := RowDigest(rows, []int{0, 1, 2})
	if got := RowDigest([]*Row{row("c", "ab", nil), row("e", "d", &empty)}, []int{1, 0, 2}); got != want {
		t.Fatal("digest must follow guard column order")
	}
	for name, other := range map[string][]*Row{
		"NULL vs empty":   {row("ab", "c", &empty), rows[1]},
		"column boundary": {row("a", "bc", nil), rows[1]},
		"other row":       {rows[0], row("d", "edited", &empty)},
		"missing row":     rows[:1],
		"extra duplicate": {rows[0], rows[1], rows[1]},
	} {
		if RowDigest(other, []int{0, 1, 2}) == want {
			t.Errorf("%s did not change digest", name)
		}
	}
}

func TestRowDigestIgnoresRowOrder(t *testing.T) {
	// Plan rows are in the original collation order with a column that
	// will be dropped. Under lock only the projected values are read.
	rows := []*Row{
		{Values: []*string{new("ignored"), nil, new("a")}},
		{Values: []*string{new("other"), new(""), new("Z")}},
	}
	checked := []*Row{
		{Values: []*string{new("Z"), new("")}},
		{Values: []*string{new("a"), nil}},
	}
	original := slices.Clone(rows)
	want := RowDigest(rows, []int{2, 1})
	if RowDigest(checked, nil) != want {
		t.Fatal("changing collation order must preserve the guard digest")
	}
	if !slices.Equal(rows, original) {
		t.Fatal("guard reordered the inspected rows")
	}
	// Fingerprints still hash the inspected order.
	first, second := sha256.New(), sha256.New()
	HashRows(first, rows, nil)
	HashRows(second, []*Row{rows[1], rows[0]}, nil)
	if slices.Equal(first.Sum(nil), second.Sum(nil)) {
		t.Fatal("fingerprint lost row order")
	}
}
