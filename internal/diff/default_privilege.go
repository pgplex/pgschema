package diff

import (
	"fmt"
	"strings"

	"github.com/pgplex/pgschema/ir"
)

// generateCreateDefaultPrivilegesSQL generates ALTER DEFAULT PRIVILEGES GRANT statements
func generateCreateDefaultPrivilegesSQL(privileges []*ir.DefaultPrivilege, targetSchema string, collector *diffCollector) {
	for _, dp := range privileges {
		sql := generateGrantDefaultPrivilegeSQL(dp, targetSchema)

		context := &diffContext{
			Type:                DiffTypeDefaultPrivilege,
			Operation:           DiffOperationCreate,
			Path:                fmt.Sprintf("default_privileges.%s.%s.%s", dp.OwnerRole, dp.ObjectType, dp.Grantee),
			Source:              dp,
			CanRunInTransaction: true,
		}

		collector.collect(context, sql)
	}
}

// generateDropDefaultPrivilegesSQL generates ALTER DEFAULT PRIVILEGES REVOKE statements
func generateDropDefaultPrivilegesSQL(privileges []*ir.DefaultPrivilege, targetSchema string, collector *diffCollector) {
	for _, dp := range privileges {
		sql := generateRevokeDefaultPrivilegeSQL(dp, targetSchema)

		context := &diffContext{
			Type:                DiffTypeDefaultPrivilege,
			Operation:           DiffOperationDrop,
			Path:                fmt.Sprintf("default_privileges.%s.%s.%s", dp.OwnerRole, dp.ObjectType, dp.Grantee),
			Source:              dp,
			CanRunInTransaction: true,
		}

		collector.collect(context, sql)
	}
}

// generateModifyDefaultPrivilegesSQL generates ALTER DEFAULT PRIVILEGES statements for modifications
func generateModifyDefaultPrivilegesSQL(diffs []*defaultPrivilegeDiff, targetSchema string, collector *diffCollector) {
	for _, diff := range diffs {
		statements := diff.generateAlterDefaultPrivilegeStatements(targetSchema)
		for _, stmt := range statements {
			context := &diffContext{
				Type:                DiffTypeDefaultPrivilege,
				Operation:           DiffOperationAlter,
				Path:                fmt.Sprintf("default_privileges.%s.%s.%s", diff.New.OwnerRole, diff.New.ObjectType, diff.New.Grantee),
				Source:              diff,
				CanRunInTransaction: true,
			}

			collector.collect(context, stmt)
		}
	}
}

// generateGrantDefaultPrivilegeSQL generates ALTER DEFAULT PRIVILEGES GRANT statement
func generateGrantDefaultPrivilegeSQL(dp *ir.DefaultPrivilege, targetSchema string) string {
	sortedPrivs := sortedPrivileges(dp.Privileges)

	privStr := strings.Join(sortedPrivs, ", ")
	grantee := formatGrantee(dp.Grantee)

	sql := fmt.Sprintf("ALTER DEFAULT PRIVILEGES FOR ROLE %s IN SCHEMA %s GRANT %s ON %s TO %s",
		ir.QuoteIdentifier(dp.OwnerRole), ir.QuoteIdentifier(targetSchema), privStr, dp.ObjectType, grantee)

	if dp.WithGrantOption {
		sql += " WITH GRANT OPTION"
	}

	return sql + ";"
}

// generateRevokeDefaultPrivilegeSQL generates ALTER DEFAULT PRIVILEGES REVOKE statement
func generateRevokeDefaultPrivilegeSQL(dp *ir.DefaultPrivilege, targetSchema string) string {
	sortedPrivs := sortedPrivileges(dp.Privileges)

	privStr := strings.Join(sortedPrivs, ", ")
	grantee := formatGrantee(dp.Grantee)

	return fmt.Sprintf("ALTER DEFAULT PRIVILEGES FOR ROLE %s IN SCHEMA %s REVOKE %s ON %s FROM %s;",
		ir.QuoteIdentifier(dp.OwnerRole), ir.QuoteIdentifier(targetSchema), privStr, dp.ObjectType, grantee)
}

// generateAlterDefaultPrivilegeStatements generates statements for privilege modifications
func (d *defaultPrivilegeDiff) generateAlterDefaultPrivilegeStatements(targetSchema string) []string {
	var statements []string

	toRevoke, toGrant, unchanged := privilegeChanges(d.Old.Privileges, d.New.Privileges)

	grantee := formatGrantee(d.New.Grantee)
	quotedOwner := ir.QuoteIdentifier(d.New.OwnerRole)
	quotedSchema := ir.QuoteIdentifier(targetSchema)

	// Generate REVOKE for removed privileges
	if len(toRevoke) > 0 {
		statements = append(statements, fmt.Sprintf("ALTER DEFAULT PRIVILEGES FOR ROLE %s IN SCHEMA %s REVOKE %s ON %s FROM %s;",
			quotedOwner, quotedSchema, strings.Join(toRevoke, ", "), d.Old.ObjectType, grantee))
	}

	// Generate GRANT for added privileges
	if len(toGrant) > 0 {
		sql := fmt.Sprintf("ALTER DEFAULT PRIVILEGES FOR ROLE %s IN SCHEMA %s GRANT %s ON %s TO %s",
			quotedOwner, quotedSchema, strings.Join(toGrant, ", "), d.New.ObjectType, grantee)
		if d.New.WithGrantOption {
			sql += " WITH GRANT OPTION"
		}
		statements = append(statements, sql+";")
	}

	// Handle WITH GRANT OPTION changes for unchanged privileges
	// If grant option changed, we need to revoke and re-grant privileges that exist in both old and new
	if d.Old.WithGrantOption != d.New.WithGrantOption {
		if len(unchanged) > 0 {
			unchangedStr := strings.Join(unchanged, ", ")

			// Revoke unchanged privileges first
			statements = append(statements, fmt.Sprintf("ALTER DEFAULT PRIVILEGES FOR ROLE %s IN SCHEMA %s REVOKE %s ON %s FROM %s;",
				quotedOwner, quotedSchema, unchangedStr, d.New.ObjectType, grantee))

			// Re-grant with correct option
			sql := fmt.Sprintf("ALTER DEFAULT PRIVILEGES FOR ROLE %s IN SCHEMA %s GRANT %s ON %s TO %s",
				quotedOwner, quotedSchema, unchangedStr, d.New.ObjectType, grantee)
			if d.New.WithGrantOption {
				sql += " WITH GRANT OPTION"
			}
			statements = append(statements, sql+";")
		}
	}

	return statements
}

// GetObjectName returns a unique identifier for the default privilege diff
func (d *defaultPrivilegeDiff) GetObjectName() string {
	return d.New.OwnerRole + ":" + string(d.New.ObjectType) + ":" + d.New.Grantee
}

// defaultPrivilegesEqual checks if two default privileges are structurally equal
func defaultPrivilegesEqual(old, new *ir.DefaultPrivilege) bool {
	if old.OwnerRole != new.OwnerRole {
		return false
	}
	if old.ObjectType != new.ObjectType {
		return false
	}
	if old.Grantee != new.Grantee {
		return false
	}
	if old.WithGrantOption != new.WithGrantOption {
		return false
	}

	// Compare privileges (order-independent)
	return sameMembers(old.Privileges, new.Privileges)
}
