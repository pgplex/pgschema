package apply

import (
	"fmt"

	"github.com/pgplex/pgschema/ir"
)

func (a *roleAuthority) checkGlobalDefault(creator, grantee string, super bool) error {
	missing := ""
	if a.roles[creator] == nil {
		missing = creator
	} else if grantee != "PUBLIC" && a.roles[grantee] == nil {
		missing = grantee
	}
	if missing != "" {
		return fmt.Errorf("database default privileges require role %s, which no longer exists. Generate a new plan", ir.QuoteIdentifier(missing))
	}
	// In PostgreSQL 15 every membership allows SET ROLE, even with
	// NOINHERIT. From 16 onward SET alone cannot change the defaults.
	need := inheritedPrivileges
	reason := "it must inherit the creator's privileges"
	if !a.pg16 {
		need = setRole
		reason = "it must be a member of the creator role"
	}
	if !super && !a.has(creator, need) {
		return fmt.Errorf("applying role %s cannot change database default privileges for %s because %s. Nothing was applied",
			ir.QuoteIdentifier(a.user), ir.QuoteIdentifier(creator), reason)
	}
	return nil
}
