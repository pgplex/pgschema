package diff

import (
	"strings"
	"testing"

	"github.com/pgplex/pgschema/ir"
)

func TestGenerateFunctionSQLSearchPath(t *testing.T) {
	tests := []struct {
		name  string
		value string
		want  string
	}{
		{"nonempty path", `public, extensions`, `public, extensions`},
		{"empty path", `""`, `''`},
		{"empty first entry", `"", public, extensions`, `'', public, extensions`},
		{"empty middle entry", `public, "", extensions`, `public, '', extensions`},
		{"empty last entry", `public, extensions, ""`, `public, extensions, ''`},
		{"consecutive empty entries", `"", "", public, ""`, `'', '', public, ''`},
		{"quoted schemas", `"$user", "MixedCase", public`, `"$user", "MixedCase", public`},
		{"escaped quotes and commas", `"a"", ""b", "", "a,b"`, `"a"", ""b", '', "a,b"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			function := &ir.Function{
				Schema:     "public",
				Name:       "demo_fn",
				ReturnType: "integer",
				Language:   "sql",
				SetConfig:  []string{"search_path=" + tt.value},
				Definition: " SELECT 1; ",
			}
			got := generateFunctionSQL(function, "public", false, nil)
			want := "\nSET search_path = " + tt.want + "\n"
			if !strings.Contains(got, want) {
				t.Errorf("generateFunctionSQL() =\n%s\nwant SET clause %q", got, want)
			}
		})
	}
}
