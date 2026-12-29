package diff

import (
	"strings"
	"testing"

	"github.com/pgplex/pgschema/ir"
)

// TestSchemaOwnerFollowsDatabase covers a schema owned by pg_database_owner,
// as public is in a new database: it belongs to whoever owns the database.
func TestSchemaOwnerFollowsDatabase(t *testing.T) {
	for _, tt := range []struct {
		name          string
		owner         string
		databaseOwner string
		want          int
	}{
		{name: "database owner is the desired owner", owner: "pg_database_owner", databaseOwner: "app_owner", want: 0},
		{name: "database owner is another role", owner: "pg_database_owner", databaseOwner: "postgres", want: 1},
		{name: "schema already has the owner", owner: "app_owner", databaseOwner: "postgres", want: 0},
		{name: "owners were not read", owner: "", databaseOwner: "", want: 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			oldSchema := &ir.Schema{Name: "public", Owner: tt.owner, DatabaseOwner: tt.databaseOwner}
			newSchema := &ir.Schema{Name: "public", Owner: "app_owner"}
			steps := schemaOwnerSteps(oldSchema, newSchema)
			if len(steps) != tt.want {
				t.Errorf("got %v, want %d step(s)", steps, tt.want)
			}
		})
	}
}

func TestOwnershipStepTypesRoundTrip(t *testing.T) {
	for _, diffType := range []DiffType{DiffTypeSchemaOwner, DiffTypeDatabaseOwner} {
		name := diffType.String()
		if !strings.HasSuffix(name, ".owner") {
			t.Fatalf("type %d is named %q", diffType, name)
		}
		var parsed DiffType
		if err := parsed.UnmarshalJSON([]byte(`"` + name + `"`)); err != nil || parsed != diffType {
			t.Errorf("%q does not round-trip: %v, %v", name, parsed, err)
		}
	}
}

// The path of the schema's step is written like every other path, so a schema
// name with a dot in it is read back as one name.
func TestSchemaOwnerStepPath(t *testing.T) {
	for _, name := range []string{"app", "sales.eu", `odd"name`} {
		oldIR, newIR := ir.NewIR(), ir.NewIR()
		oldIR.Schemas[name] = &ir.Schema{Name: name, Owner: "deployer"}
		newIR.Schemas[name] = &ir.Schema{Name: name, Owner: "app_owner"}
		steps := GenerateMigration(oldIR, newIR, name)
		if len(steps) != 1 || steps[0].Type != DiffTypeSchemaOwner {
			t.Fatalf("%s: got steps %v, want one schema owner step", name, steps)
		}
		if got := SplitPath(steps[0].Path); len(got) != 1 || got[0] != name {
			t.Errorf("%s: path %s reads back as %q", name, steps[0].Path, got)
		}
	}
}
