package ir

import "testing"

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
		"key order":       {rows[1], rows[0]},
	} {
		if RowDigest(other, []int{0, 1, 2}) == want {
			t.Errorf("%s did not change digest", name)
		}
	}
}
