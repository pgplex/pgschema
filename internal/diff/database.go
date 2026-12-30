package diff

import (
	"fmt"

	"github.com/pgplex/pgschema/ir"
)

// GenerateDatabaseMigration compares [database] owner with the target. An
// empty owner means the database's owner is not managed. Like [cluster], the
// desired side is the config itself and nothing is run on a plan database.
//
// The step goes after the role steps, which may create the owner, and before
// the schema's: whoever owns the database owns a public schema that belongs to
// pg_database_owner.
func GenerateDatabaseMigration(owner string, current *ir.Database) []Diff {
	if owner == "" || current == nil || current.Owner == owner {
		return nil
	}
	statement := fmt.Sprintf("ALTER DATABASE %s OWNER TO %s;", ir.QuoteIdentifier(current.Name), ir.QuoteIdentifier(owner))
	return []Diff{statementStep(DiffTypeDatabaseOwner, DiffOperationAlter, Path(current.Name), statement, current)}
}
