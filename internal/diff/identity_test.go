package diff

import (
	"fmt"
	"math"
	"testing"

	"github.com/pgplex/pgschema/ir"
)

func int64Ptr(v int64) *int64 { return &v }

func identityClause(gen, opts string) string {
	base := fmt.Sprintf("GENERATED %s AS IDENTITY", gen)
	if opts == "" {
		return base
	}
	return fmt.Sprintf("%s (%s)", base, opts)
}

func TestFormatIdentityClause(t *testing.T) {
	tests := []struct {
		name string
		col  *ir.Column
		want string
	}{
		{
			name: "nil identity",
			col:  &ir.Column{Name: "id", DataType: "bigint"},
			want: "",
		},
		{
			name: "default bigint nil pointers",
			col: &ir.Column{
				Name:     "id",
				DataType: "bigint",
				Identity: &ir.Identity{Generation: "ALWAYS"},
			},
			want: "GENERATED ALWAYS AS IDENTITY",
		},
		{
			name: "default bigint explicit defaults",
			col: &ir.Column{
				Name:     "id",
				DataType: "bigint",
				Identity: &ir.Identity{
					Generation: "ALWAYS",
					Start:      int64Ptr(1),
					Increment:  int64Ptr(1),
					Minimum:    int64Ptr(1),
					Maximum:    int64Ptr(math.MaxInt64),
					Cache:      int64Ptr(1),
				},
			},
			want: "GENERATED ALWAYS AS IDENTITY",
		},
		{
			name: "default integer explicit defaults",
			col: &ir.Column{
				Name:     "id",
				DataType: "integer",
				Identity: &ir.Identity{
					Generation: "BY DEFAULT",
					Start:      int64Ptr(1),
					Increment:  int64Ptr(1),
					Minimum:    int64Ptr(1),
					Maximum:    int64Ptr(math.MaxInt32),
				},
			},
			want: identityClause("BY DEFAULT", ""),
		},
		{
			name: "default smallint explicit defaults",
			col: &ir.Column{
				Name:     "id",
				DataType: "smallint",
				Identity: &ir.Identity{
					Generation: "ALWAYS",
					Start:      int64Ptr(1),
					Increment:  int64Ptr(1),
					Minimum:    int64Ptr(1),
					Maximum:    int64Ptr(math.MaxInt16),
				},
			},
			want: "GENERATED ALWAYS AS IDENTITY",
		},
		{
			name: "start with only",
			col: &ir.Column{
				Name:     "id",
				DataType: "bigint",
				Identity: &ir.Identity{
					Generation: "ALWAYS",
					Start:      int64Ptr(7),
					Increment:  int64Ptr(1),
					Minimum:    int64Ptr(1),
					Maximum:    int64Ptr(math.MaxInt64),
				},
			},
			want: "GENERATED ALWAYS AS IDENTITY (START WITH 7)",
		},
		{
			name: "all options",
			col: &ir.Column{
				Name:     "id",
				DataType: "integer",
				Identity: &ir.Identity{
					Generation: "BY DEFAULT",
					Start:      int64Ptr(10),
					Increment:  int64Ptr(2),
					Minimum:    int64Ptr(5),
					Maximum:    int64Ptr(1000),
					Cache:      int64Ptr(20),
					Cycle:      true,
				},
			},
			want: identityClause("BY DEFAULT", "START WITH 10 INCREMENT BY 2 MINVALUE 5 MAXVALUE 1000 CACHE 20 CYCLE"),
		},
		{
			name: "minvalue implies start",
			col: &ir.Column{
				Name:     "id",
				DataType: "bigint",
				Identity: &ir.Identity{
					Generation: "ALWAYS",
					Start:      int64Ptr(10),
					Increment:  int64Ptr(1),
					Minimum:    int64Ptr(10),
					Maximum:    int64Ptr(math.MaxInt64),
				},
			},
			want: "GENERATED ALWAYS AS IDENTITY (MINVALUE 10)",
		},
		{
			name: "negative minvalue with positive start",
			col: &ir.Column{
				Name:     "id",
				DataType: "bigint",
				Identity: &ir.Identity{
					Generation: "ALWAYS",
					Start:      int64Ptr(1),
					Increment:  int64Ptr(1),
					Minimum:    int64Ptr(-10),
					Maximum:    int64Ptr(math.MaxInt64),
				},
			},
			want: "GENERATED ALWAYS AS IDENTITY (START WITH 1 MINVALUE -10)",
		},
		{
			name: "descending default bounds",
			col: &ir.Column{
				Name:     "id",
				DataType: "bigint",
				Identity: &ir.Identity{
					Generation: "ALWAYS",
					Start:      int64Ptr(-1),
					Increment:  int64Ptr(-1),
					Minimum:    int64Ptr(math.MinInt64),
					Maximum:    int64Ptr(-1),
				},
			},
			want: "GENERATED ALWAYS AS IDENTITY (INCREMENT BY -1)",
		},
		{
			name: "descending custom bounds and start",
			col: &ir.Column{
				Name:     "id",
				DataType: "integer",
				Identity: &ir.Identity{
					Generation: "ALWAYS",
					Start:      int64Ptr(25),
					Increment:  int64Ptr(-5),
					Minimum:    int64Ptr(-100),
					Maximum:    int64Ptr(50),
				},
			},
			want: "GENERATED ALWAYS AS IDENTITY (START WITH 25 INCREMENT BY -5 MINVALUE -100 MAXVALUE 50)",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := FormatIdentityClause(tt.col)
			if got != tt.want {
				t.Errorf("FormatIdentityClause() = %q, want %q", got, tt.want)
			}
		})
	}
}
