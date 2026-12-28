package diff

import (
	"strings"
	"testing"

	"github.com/pgplex/pgschema/ir"
)

func TestGenerateDatabaseMigration(t *testing.T) {
	tests := []struct {
		name    string
		owner   string
		current *ir.Database
		want    string
	}{
		{name: "another owner", owner: "app_owner", current: &ir.Database{Name: "app", Owner: "postgres"},
			want: "database.owner/alter app: ALTER DATABASE app OWNER TO app_owner;"},
		{name: "names that need quotes", owner: "App Owner", current: &ir.Database{Name: "my-app", Owner: "postgres"},
			want: `database.owner/alter my-app: ALTER DATABASE "my-app" OWNER TO "App Owner";`},
		{name: "already the owner", owner: "app_owner", current: &ir.Database{Name: "app", Owner: "app_owner"}},
		{name: "not managed", current: &ir.Database{Name: "app", Owner: "postgres"}},
		{name: "not read", owner: "app_owner"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := strings.Join(roleTestSQL(GenerateDatabaseMigration(tt.owner, tt.current)), "\n"); got != tt.want {
				t.Errorf("got %q, want %q", got, tt.want)
			}
		})
	}
}
