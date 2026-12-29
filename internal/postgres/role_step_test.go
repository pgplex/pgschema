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
