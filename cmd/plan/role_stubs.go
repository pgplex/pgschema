package plan

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/pgplex/pgschema/cmd/util"
	"github.com/pgplex/pgschema/internal/postgres"
	"github.com/pgplex/pgschema/ir"
)

// validateReferencedRoles rejects desired-state SQL that grants to roles the
// target database does not have. Stubbing a missing role in the plan
// database would postpone the error until apply (issue #450).
//
// A role [cluster] declares present counts as there: the plan creates it
// before the schema's steps. One it declares absent does not, though the
// target still has it: the same plan drops it.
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
		if cluster.Retires(role) {
			return fmt.Errorf("role %s is referenced by the schema, but cluster.roles.%s in pgschema.toml declares it absent; remove the references before retiring the role", ir.QuoteIdentifier(role), role)
		}
		if !existing[role] && !cluster.Creates(role) {
			missing = append(missing, ir.QuoteIdentifier(role))
		}
	}
	switch len(missing) {
	case 0:
		return nil
	case 1:
		return fmt.Errorf("role %s is referenced by the schema but does not exist on the target database; create it on the target first, or declare it under [cluster] in pgschema.toml, see https://www.pgschema.com/cli/roles", missing[0])
	default:
		return fmt.Errorf("roles %s are referenced by the schema but do not exist on the target database; create them on the target first, or declare them under [cluster] in pgschema.toml, see https://www.pgschema.com/cli/roles", strings.Join(missing, ", "))
	}
}
