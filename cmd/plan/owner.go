package plan

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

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
