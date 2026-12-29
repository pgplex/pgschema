package plan

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"

	"github.com/pgplex/pgschema/cmd/util"
	"github.com/pgplex/pgschema/ir"
)

// validateOwner rejects an owner set in the given config table ("schema",
// "database") that the target does not have and the plan does not create: the
// ownership steps would fail at apply. An empty owner is not managed.
func validateOwner(ctx context.Context, cfg *util.ConnectionConfig, table, owner string, cluster *ir.ClusterConfig) error {
	if owner == "" || cluster.Creates(owner) {
		return nil
	}
	conn, err := util.Connect(cfg)
	if err != nil {
		return fmt.Errorf("connect to check the %s owner: %w", table, err)
	}
	defer conn.Close()

	var found int
	err = conn.QueryRowContext(ctx, "SELECT 1 FROM pg_catalog.pg_roles WHERE rolname = $1", owner).Scan(&found)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("role %s is the [%s] owner in pgschema.toml but does not exist on the target database; create it on the target first, or declare it under [cluster] in pgschema.toml", ir.QuoteIdentifier(owner), table)
	}
	if err != nil {
		return fmt.Errorf("check the %s owner: %w", table, err)
	}
	return nil
}

// applyManagedOwner makes owner the desired owner of the schema and of every
// object in it, which is what [schema] owner declares.
//
// Privileges granted to the owner leave both sides. An owner holds every
// privilege on what it owns, and inspection skips an owner's own grants, so
// once ownership is transferred a GRANT to the owner in the schema file can
// never be read back. On the target, a grant the future owner already has is
// merged into its owner privileges by ALTER ... OWNER TO; revoking it instead
// would run after the transfer and take the privilege away from the owner.
func applyManagedOwner(current, desired *ir.IR, schemaName, owner string) {
	for _, state := range []*ir.IR{current, desired} {
		schema, ok := state.GetSchema(schemaName)
		// PUBLIC is the pseudo-role in the privilege IR, even when the
		// configured owner is a role with that exact uppercase spelling.
		if !ok || owner == "PUBLIC" {
			continue
		}
		isOwnerGrant := func(p *ir.Privilege) bool { return p.Grantee == owner }
		schema.Privileges = slices.DeleteFunc(schema.Privileges, isOwnerGrant)
		// An exception to a global grant would otherwise be emitted as a
		// REVOKE after CREATE and OWNER TO, taking access from the owner.
		if db := state.Database; db != nil && db.DefaultPrivileges != nil {
			defaults := db.DefaultPrivileges
			defaults.Exceptions = slices.DeleteFunc(defaults.Exceptions, isOwnerGrant)
		}
		keptColumns := schema.ColumnPrivileges[:0:0]
		for _, privilege := range schema.ColumnPrivileges {
			if privilege.Grantee != owner {
				keptColumns = append(keptColumns, privilege)
			}
		}
		schema.ColumnPrivileges = keptColumns
	}
	if schema, ok := desired.GetSchema(schemaName); ok {
		schema.Owner = owner
	}
}
