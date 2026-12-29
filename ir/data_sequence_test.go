package ir

import "testing"

// Normalization drops the schema of the sequence from a default, so the
// default of a sequence elsewhere must not find one here by its name.
func TestDefaultSequence(t *testing.T) {
	for _, tt := range []struct {
		schema, value string
		want          string
	}{
		{"public", "nextval('public.ids'::regclass)", "ids"},
		{"public", "nextval('ids'::regclass)", "ids"},
		{"public", "nextval('other.ids'::regclass)", ""},
		{"public", `nextval('"a.b".ids'::regclass)`, ""},
		{"My Schema", `nextval('"My Schema".ids'::regclass)`, "ids"},
		{"it's", `nextval('"it''s".ids'::regclass)`, "ids"},
		{"public", `nextval('public."Id''s"'::regclass)`, "Id's"},
		{"public", "nextval('public.missing'::regclass)", ""},
	} {
		schema := &Schema{Name: tt.schema, Sequences: map[string]*Sequence{"ids": {Name: "ids"}, "Id's": {Name: "Id's"}}}
		column := &Column{Name: "id", DataType: "bigint", DefaultValue: &tt.value}
		original := tt.value
		normalizeColumn(column, tt.schema, nil)
		got := ""
		if seq := schema.DefaultSequence(column); seq != nil {
			got = seq.Name
		}
		if got != tt.want {
			t.Errorf("%s in %s: sequence %q, want %q", original, tt.schema, got, tt.want)
		}
	}
}
