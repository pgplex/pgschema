package ir

import "testing"

func TestParseParametersFromSignature_UnnamedMultiWordTypes(t *testing.T) {
	tests := []struct {
		signature string
		want      []Parameter // Name, DataType and Mode
	}{
		{
			signature: "boolean, timestamp with time zone",
			want:      []Parameter{{DataType: "boolean", Mode: "IN"}, {DataType: "timestamp with time zone", Mode: "IN"}},
		},
		{
			signature: "double precision, character varying, bit varying, time without time zone",
			want: []Parameter{
				{DataType: "double precision", Mode: "IN"}, {DataType: "character varying", Mode: "IN"},
				{DataType: "bit varying", Mode: "IN"}, {DataType: "time without time zone", Mode: "IN"},
			},
		},
		{
			signature: "OUT timestamp without time zone[], VARIADIC double precision[], time with time zone DEFAULT now()",
			want: []Parameter{
				{DataType: "timestamp without time zone[]", Mode: "OUT"}, {DataType: "double precision[]", Mode: "VARIADIC"},
				{DataType: "time with time zone", Mode: "IN"},
			},
		},
		{
			// Named parameters keep their name, whatever the type
			signature: "at timestamp with time zone, ratio double precision, IN label character varying",
			want: []Parameter{
				{Name: "at", DataType: "timestamp with time zone", Mode: "IN"}, {Name: "ratio", DataType: "double precision", Mode: "IN"},
				{Name: "label", DataType: "character varying", Mode: "IN"},
			},
		},
		{
			// A name that is also the first word of such a type, as PostgreSQL prints it
			signature: `double integer, "time" text, "timestamp" double precision`,
			want: []Parameter{
				{Name: "double", DataType: "integer", Mode: "IN"}, {Name: `"time"`, DataType: "text", Mode: "IN"},
				{Name: `"timestamp"`, DataType: "double precision", Mode: "IN"},
			},
		},
	}
	inspector := &Inspector{}
	for _, tt := range tests {
		got := inspector.parseParametersFromSignature(tt.signature, "public")
		if len(got) != len(tt.want) {
			t.Errorf("%q: got %d parameters, want %d", tt.signature, len(got), len(tt.want))
			continue
		}
		for n, want := range tt.want {
			if got[n].Name != want.Name || got[n].DataType != want.DataType || got[n].Mode != want.Mode {
				t.Errorf("%q parameter %d: got name %q type %q mode %s, want name %q type %q mode %s",
					tt.signature, n+1, got[n].Name, got[n].DataType, got[n].Mode, want.Name, want.DataType, want.Mode)
			}
		}
	}
}
