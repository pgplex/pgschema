package plan

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/pgplex/pgschema/cmd/util"
	"github.com/pgplex/pgschema/internal/diff"
	"github.com/pgplex/pgschema/internal/postgres"
	"github.com/pgplex/pgschema/ir"
)

// validateReferencedRoles rejects desired-state SQL that grants to roles the
// target database does not have. Stubbing a missing role in the plan
// database would postpone the error until apply (issue #450).
//
// A configured role counts as present because the plan creates it first.
func validateReferencedRoles(ctx context.Context, cfg *util.ConnectionConfig, desiredSQL string, project *util.Config, globals []ir.GlobalDefaultRule) error {
	cluster := project.Cluster
	referenced := postgres.ExtractReferencedRoles(desiredSQL)
	for _, rule := range globals {
		for _, grantee := range rule.Grantees {
			if grantee != "" && !project.Ignore.ShouldIgnoreDefaultPrivilege(grantee) && !slices.Contains(referenced, grantee) {
				referenced = append(referenced, grantee)
			}
		}
	}
	if len(referenced) == 0 {
		return nil
	}

	conn, err := util.Connect(cfg)
	if err != nil {
		return fmt.Errorf("connect to check referenced roles: %w", err)
	}
	defer conn.Close()

	rows, err := conn.QueryContext(ctx, "SELECT rolname FROM pg_catalog.pg_roles")
	if err != nil {
		return fmt.Errorf("query target roles: %w", err)
	}
	defer rows.Close()
	existing := make(map[string]bool)
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return fmt.Errorf("scan target role: %w", err)
		}
		existing[name] = true
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read target roles: %w", err)
	}

	var missing []string
	for _, role := range referenced {
		if !existing[role] && !cluster.Creates(role) {
			missing = append(missing, role)
		}
	}
	switch len(missing) {
	case 0:
		return nil
	case 1:
		return diff.MissingRoleError(missing[0], "is referenced by the schema")
	default:
		for i, role := range missing {
			missing[i] = ir.QuoteIdentifier(role)
		}
		return fmt.Errorf("roles %s are referenced by the schema but do not exist on the target database; create them on the target first, or add a [cluster.roles] section for each in pgschema.toml, see https://www.pgschema.com/docs/cli/roles-memberships", strings.Join(missing, ", "))
	}
}
