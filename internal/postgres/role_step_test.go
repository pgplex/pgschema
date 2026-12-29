package postgres

import (
	"testing"

	"github.com/pgplex/pgschema/ir"
	"github.com/stretchr/testify/require"
)

func TestRoleOptionKeywords(t *testing.T) {
	flags, ok := RoleOptionKeywords(`/* superuser */ aLtEr
		ROLE "Team "" WITH REPLICATION" with nOLogin PASSWORD 'BYPASSRLS'; -- createdb`,
		"alter", `Team " WITH REPLICATION`)
	require.True(t, ok)
	require.Equal(t, map[string]bool{"with": true, "nologin": true, "password": true}, flags)
	_, ok = RoleOptionKeywords(`alter role "Team" with login;`, "alter", "team")
	require.False(t, ok, "quoted identifiers are case sensitive")
}

func TestMembershipGrantor(t *testing.T) {
	for _, name := range []string{"deployer", "a.b", `odd " GRANTED BY name`} {
		sql := "REVOKE team FROM reader granted /* by */ BY " + ir.QuoteIdentifier(name) + ";"
		got, ok := MembershipGrantor(sql)
		require.True(t, ok)
		require.Equal(t, name, got)
	}
	for _, sql := range []string{"REVOKE team FROM reader;", `REVOKE "a GRANTED BY b" FROM reader;`, `REVOKE team FROM "a GRANTED BY b";`} {
		_, ok := MembershipGrantor(sql)
		require.False(t, ok, sql)
	}
}

func TestNewOwner(t *testing.T) {
	owner, ok := NewOwner(`alter table "something" owner /* target */ to App_Owner;`)
	require.True(t, ok)
	require.Equal(t, "app_owner", owner)
	for _, role := range []string{"app_owner", "App Owner", `odd "quoted" name`, `"`, `a OWNER TO b`, `a" OWNER TO "b`, "user"} {
		sql := "ALTER TABLE \"x OWNER TO y\" OWNER TO " + ir.QuoteIdentifier(role) + ";"
		if got, ok := NewOwner(sql); !ok || got != role {
			t.Errorf("NewOwner(%s) = %q, %v, want %q", sql, got, ok, role)
		}
	}
	for _, sql := range []string{"", ";", `"`, "DROP TABLE x;", `ALTER TABLE "x";`} {
		if got, ok := NewOwner(sql); ok {
			t.Errorf("NewOwner(%s) = %q, want none", sql, got)
		}
	}
}

func TestMembershipAccess(t *testing.T) {
	existingInherit, existingSet := MembershipAccess("GRANT team TO reader;", true, false)
	require.True(t, existingInherit)
	require.False(t, existingSet)
	inherit, set := MembershipAccess(`GRANT "SET FALSE" TO reader; -- INHERIT TRUE`, false, true)
	require.False(t, inherit)
	require.True(t, set)
	inherit, set = MembershipAccess("grant team to reader with inherit true, set false;", false, true)
	require.True(t, inherit)
	require.False(t, set)
	inherit, set = MembershipAccess("GRANT team TO reader WITH INHERIT FALSE;", true, true)
	require.False(t, inherit)
	require.True(t, set)
}
