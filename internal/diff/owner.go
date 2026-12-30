package diff

import (
	"fmt"

	"github.com/pgplex/pgschema/ir"
)

// DatabaseOwnerRole owns the public schema of a new database (PostgreSQL 15+).
// Its only member is the database owner, so a schema it owns follows that role.
const DatabaseOwnerRole = "pg_database_owner"

// A schema's owner is independent of the owners of objects inside it.
// Compare against the database owner after any ALTER DATABASE in this plan.
func schemaOwnerSteps(current, desired *ir.Schema) []Diff {
	if current == nil || desired == nil || current.Owner == "" || desired.Owner == "" || current.Owner == desired.Owner {
		return nil
	}
	if current.Owner == DatabaseOwnerRole && current.DatabaseOwner == desired.Owner {
		return nil
	}
	statement := fmt.Sprintf("ALTER SCHEMA %s OWNER TO %s;", ir.QuoteIdentifier(desired.Name), ir.QuoteIdentifier(desired.Owner))
	return []Diff{statementStep(DiffTypeSchemaOwner, DiffOperationAlter, Path(desired.Name), statement, &schemaDiff{Old: current, New: desired})}
}
