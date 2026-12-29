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
		got, err := ParseMembershipStep(sql, "drop", "team", "reader", true)
		require.NoError(t, err)
		require.Equal(t, name, got.Grantor)
	}
	got, err := ParseMembershipStep(`REVOKE "a GRANTED BY b" FROM "a GRANTED BY b";`, "drop", "a GRANTED BY b", "a GRANTED BY b", true)
	require.NoError(t, err)
	require.Empty(t, got.Grantor)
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

func TestParseMembershipStep(t *testing.T) {
	for _, tc := range []struct {
		sql, op string
		pg16    bool
		want    MembershipChange
	}{
		{"GRANT team TO reader;", "create", false, MembershipChange{}},
		{"GRANT team TO reader WITH ADMIN OPTION;", "create", false, MembershipChange{Admin: new(true)}},
		{"REVOKE ADMIN /*only*/ OPTION FOR TEAM FROM reader;", "alter", false, MembershipChange{Admin: new(false)}},
		{"GRANT team TO reader WITH INHERIT FALSE;", "create", true, MembershipChange{Inherit: new(false)}},
		{`GRANT team TO reader WITH ADMIN FALSE, INHERIT TRUE, SET FALSE GRANTED BY "Grant""or";`, "alter", true, MembershipChange{Admin: new(false), Inherit: new(true), Set: new(false), Grantor: `Grant"or`}},
	} {
		got, err := ParseMembershipStep(tc.sql, tc.op, "team", "reader", tc.pg16)
		require.NoError(t, err)
		require.Equal(t, tc.want, got)
	}
	got, err := ParseMembershipStep(`GRANT "SET FALSE" TO reader; -- INHERIT TRUE`, "create", "SET FALSE", "reader", true)
	require.NoError(t, err)
	require.Empty(t, got)
	for _, tc := range []struct {
		sql, op string
		pg16    bool
	}{
		{"GRANT team TO reader WITH ADMIN TRUE;", "create", false},
		{"GRANT team TO reader WITH SET TRUE;", "create", false},
		{"GRANT team TO reader WITH SET TRUE;", "alter", true},
		{"GRANT team TO reader WITH SET FALSE, SET TRUE;", "create", true},
		{"GRANT team TO reader WITH INHERIT FALSE,;", "create", true},
		{"GRANT team TO reader WITH INHERIT NO;", "create", true},
		{"GRANT team TO reader WITH ADMIN TRUE GRANTED BY ;", "alter", true},
		{"GRANT team TO reader WITH ADMIN TRUE GRANTED BY CURRENT_ROLE;", "alter", true},
		{"GRANT team TO reader WITH ADMIN TRUE GRANTED BY 'owner';", "alter", true},
		{"GRANT team TO reader; REVOKE team FROM reader;", "create", true},
		{"GRANT team TO other;", "create", true},
		{"GRANT other TO reader;", "create", true},
		{"GRANT team TO reader;", "drop", true},
		{"REVOKE team FROM reader;", "alter", true},
		{"REVOKE ADMIN OPTION FOR team FROM reader;", "drop", false},
		{"REVOKE team FROM reader CASCADE;", "drop", true},
	} {
		_, err := ParseMembershipStep(tc.sql, tc.op, "team", "reader", tc.pg16)
		require.Error(t, err, tc.sql)
	}
}
