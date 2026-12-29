package apply

import (
	"fmt"
	"slices"

	"github.com/pgplex/pgschema/cmd/util"
	"github.com/pgplex/pgschema/internal/diff"
	"github.com/pgplex/pgschema/internal/plan"
	"github.com/pgplex/pgschema/ir"
)

// The applying role may differ from the planner. Check its authority and
// external grantees before the first group, including for a saved plan.
func checkGlobalDefaults(p *plan.Plan, target *util.ConnectionConfig, config *util.Config) error {
	var names, granted, recipients []string
	creators := make(map[string]bool)
	var created []string
	for _, group := range p.Groups {
		for _, step := range group.Steps {
			if step.Type == diff.DiffTypeRole.String() && step.Operation == diff.DiffOperationCreate.String() {
				created = append(created, diff.SplitPath(step.Path)[0])
			}
			if step.Type == diff.DiffTypeRoleMembership.String() && step.Operation == diff.DiffOperationCreate.String() {
				if path := diff.SplitPath(step.Path); len(path) == 2 {
					granted = append(granted, path[0])
					recipients = append(recipients, path[1])
				}
			}
			if step.Type != diff.DiffTypeGlobalDefaultPrivilege.String() {
				continue
			}
			path := diff.SplitPath(step.Path)
			if len(path) != 4 || !slices.Contains(config.DefaultPrivilegeCreators(), path[0]) {
				return fmt.Errorf("database default privilege %s is outside the configured [database] default_privileges", step.Path)
			}
			creators[path[0]] = true
			names = append(names, path[0])
			if path[2] != "PUBLIC" {
				names = append(names, path[2])
			}
		}
	}
	if len(names) == 0 {
		return nil
	}
	conn, err := util.Connect(target)
	if err != nil {
		return fmt.Errorf("connect to check database default privileges: %w", err)
	}
	defer conn.Close()
	// PostgreSQL 15 requires membership. From 16 onward the role needs
	// the creator's privileges without a SET ROLE.
	// Follow only planned grants reachable from this login. An unrelated
	// membership change cannot give it access to the creator.
	rows, err := conn.Query(`
		WITH RECURSIVE
		me AS (SELECT rolname::text, rolsuper,
			COALESCE(current_setting('createrole_self_grant', true) LIKE '%inherit%', false) AS self_grant,
			CASE WHEN current_setting('server_version_num')::int >= 160000 THEN 'USAGE' ELSE 'MEMBER' END AS priv
			FROM pg_catalog.pg_roles WHERE rolname = current_user),
		planned AS (SELECT unnest($2::text[]) AS parent, unnest($3::text[]) AS member),
		reachable(name) AS (
			SELECT rolname FROM me
			UNION
			SELECT p.parent FROM reachable a
			JOIN planned p ON true
			CROSS JOIN me
			LEFT JOIN pg_catalog.pg_roles src ON src.rolname = a.name
			LEFT JOIN pg_catalog.pg_roles dst ON dst.rolname = p.member
			WHERE a.name = p.member OR pg_catalog.pg_has_role(src.oid, dst.oid, me.priv)
				OR (me.self_grant AND p.member = ANY($4::text[]))
		)
		SELECT n, dst.oid IS NOT NULL, me.rolsuper OR
			(me.self_grant AND n = ANY($4::text[])) OR EXISTS (
				SELECT FROM reachable a LEFT JOIN pg_catalog.pg_roles src ON src.rolname = a.name
				WHERE a.name = n OR pg_catalog.pg_has_role(src.oid, dst.oid, me.priv))
		FROM (SELECT DISTINCT unnest($1::text[]) AS n) names
		CROSS JOIN me
		LEFT JOIN pg_catalog.pg_roles dst ON dst.rolname = n ORDER BY n`, names, granted, recipients, created)
	if err != nil {
		return fmt.Errorf("check database default privileges: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		var exists, has bool
		if err := rows.Scan(&name, &exists, &has); err != nil {
			return err
		}
		if !exists && !slices.Contains(created, name) {
			return fmt.Errorf("database default privileges require role %s, which no longer exists. Generate a new plan", ir.QuoteIdentifier(name))
		}
		if creators[name] && !has {
			return fmt.Errorf("the applying role cannot change database default privileges for %s. Nothing was applied", ir.QuoteIdentifier(name))
		}
	}
	return rows.Err()
}
