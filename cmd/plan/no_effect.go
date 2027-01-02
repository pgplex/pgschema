package plan

import (
	"fmt"
	"io"
	"os"
	"slices"

	"github.com/pgplex/pgschema/internal/postgres"
	"github.com/pgplex/pgschema/ir"
)

// noEffectReasons explains, per kind, why the statement cannot change the plan.
var noEffectReasons = map[postgres.NoEffectKind]string{
	postgres.NoEffectOwner:                   "ownership is not read from schema files; set [schema] owner in pgschema.toml to manage the schema owner only, and [database] owner for the database, see https://www.pgschema.com/docs/syntax/unsupported#object-ownership",
	postgres.NoEffectRole:                    "roles are not read from schema files; declare role attributes and memberships under [cluster] in pgschema.toml. Run anything else in PostgreSQL: passwords, VALID UNTIL, role settings, comments and dropping a role are not managed, see https://www.pgschema.com/docs/cli/roles-memberships#roles-in-schema-files",
	postgres.NoEffectSchema:                  "pgschema does not manage privileges, comments or names of a schema itself; run the statement in PostgreSQL, see https://www.pgschema.com/docs/syntax/unsupported#schemas-and-databases",
	postgres.NoEffectDatabase:                "pgschema does not manage privileges, comments or settings of a database; run the statement in PostgreSQL, see https://www.pgschema.com/docs/syntax/unsupported#schemas-and-databases",
	postgres.NoEffectSetRole:                 "pgschema does not switch roles from schema files, which are only loaded into the plan database; pass --role to plan, apply and dump to create objects as another role, see https://www.pgschema.com/docs/cli/schema-database-owner#running-as-another-role",
	postgres.NoEffectTablespace:              "pgschema does not manage tablespaces, which belong to the whole cluster; run the statement in PostgreSQL, see https://www.pgschema.com/docs/syntax/unsupported#cluster-level-commands",
	postgres.NoEffectPrivilege:               "pgschema manages privileges on tables, sequences, routines and types only; run the statement in PostgreSQL, see https://www.pgschema.com/docs/syntax/unsupported#other-privileges",
	postgres.NoEffectGlobalDefaultPrivileges: "list the creator in [database] default_privileges in pgschema.toml to manage database-wide defaults, see https://www.pgschema.com/docs/syntax/unsupported#global-default-privileges",
}

// warningWriter receives user-facing plan warnings; tests replace it.
var warningWriter io.Writer = os.Stderr

// splitPlanStatements keeps database-wide ACLs out of the temporary
// database. Only explicitly selected creators participate in the diff.
// Warn about statements that would otherwise silently do nothing.
func splitPlanStatements(w io.Writer, desiredSQL string, creators []string) (string, []ir.GlobalDefaultRule, error) {
	var rules []ir.GlobalDefaultRule
	stripped, found := postgres.StripNoEffectStatements(desiredSQL)
	for _, stmt := range found {
		if stmt.Kind == postgres.NoEffectGlobalDefaultPrivileges && len(creators) > 0 {
			rule, err := postgres.ParseGlobalDefault(stmt.RawSQL)
			if err != nil {
				return "", nil, fmt.Errorf("%s: %w", stmt.SQL, err)
			}
			var selected []string
			for _, creator := range rule.Creators {
				if slices.Contains(creators, creator) {
					selected = append(selected, creator)
				} else {
					fmt.Fprintf(w, "Warning: ignoring database-wide defaults for %s because it is not listed in [database] default_privileges\n", ir.QuoteIdentifier(creator))
				}
			}
			if len(selected) > 0 {
				rule.Creators = selected
				rules = append(rules, rule)
			}
			continue
		}
		subject := "statement has"
		if stmt.Partial {
			subject = "OWNER TO action has"
		}
		fmt.Fprintf(w, "Warning: %s no effect: %s\n  %s\n", subject, stmt.SQL, noEffectReasons[stmt.Kind])
	}
	return stripped, rules, nil
}

// warnPlanRoleGrants reports the object grants to planRole, the login that
// loads the schema file into the plan database. keepPlanRoleGrants leaves
// them out of the comparison, so without this they would do nothing in silence.
func warnPlanRoleGrants(w io.Writer, desiredSQL, planRole string) {
	if planRole == "PUBLIC" {
		return
	}
	for _, statement := range postgres.GrantsToRole(desiredSQL, planRole) {
		fmt.Fprintf(w, "Warning: the grant to %s has no effect: %s\n  %s loads the schema file into the plan database and owns every object there, so its object grants are not compared; manage them in PostgreSQL or grant to a group role, see https://www.pgschema.com/docs/cli/schema-database-owner#privileges\n",
			ir.QuoteIdentifier(planRole), statement, ir.QuoteIdentifier(planRole))
	}
}
