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

// keepPlanRoleGrants takes the target's object grants to planRole, the login
// of the plan database, out of the comparison.
//
// That role creates, and so owns, every object of the desired state, and
// PostgreSQL folds a grant to an owner into its owner privileges. A GRANT to
// it in the schema file therefore never shows in the desired state, while the
// same grant on another role's object on the target does: comparing the two
// would revoke a grant the schema file declares. Inspection has already left
// out the grants on the role's own objects. Column grants are recorded for an
// owner too, so they stay compared.
func keepPlanRoleGrants(current *ir.IR, schemaName, planRole string) {
	schema, ok := current.GetSchema(schemaName)
	// PUBLIC is the pseudo-role in the privilege IR, even when the login is
	// a role with that exact uppercase spelling.
	if !ok || planRole == "PUBLIC" {
		return
	}
	schema.Privileges = slices.DeleteFunc(schema.Privileges, func(p *ir.Privilege) bool { return p.Grantee == planRole })
}
