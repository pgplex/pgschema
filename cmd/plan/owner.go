package plan

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/pgplex/pgschema/cmd/util"
	"github.com/pgplex/pgschema/ir"
)

// validateSchemaOwner rejects a [schema] owner the target does not have and
// the plan does not create: every ownership step would fail at apply.
func validateSchemaOwner(ctx context.Context, cfg *util.ConnectionConfig, owner string, cluster *ir.ClusterConfig) error {
	if cluster.Creates(owner) {
		return nil
	}
	conn, err := util.Connect(cfg)
	if err != nil {
		return fmt.Errorf("connect to check the schema owner: %w", err)
	}
	defer conn.Close()

	var found int
	err = conn.QueryRowContext(ctx, "SELECT 1 FROM pg_catalog.pg_roles WHERE rolname = $1", owner).Scan(&found)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("role %s is the [schema] owner in pgschema.toml but does not exist on the target database; create it on the target first, or declare it under [cluster] in pgschema.toml", ir.QuoteIdentifier(owner))
	}
	if err != nil {
		return fmt.Errorf("check the schema owner: %w", err)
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
		if !ok {
			continue
		}
		kept := schema.Privileges[:0:0]
		for _, privilege := range schema.Privileges {
			if privilege.Grantee != owner {
				kept = append(kept, privilege)
			}
		}
		schema.Privileges = kept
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
