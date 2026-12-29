package postgres

import (
	"testing"

	"github.com/pgplex/pgschema/ir"
	"github.com/stretchr/testify/require"
)

func TestParseGlobalDefault(t *testing.T) {
	tests := []struct {
		sql  string
		want ir.GlobalDefaultRule
	}{
		{
			`alter default privileges for role App revoke execute on routines from public;`,
			ir.GlobalDefaultRule{Creators: []string{"app"}, Grantees: []string{""}, Privileges: []string{"EXECUTE"}, ObjectType: "FUNCTIONS", Revoke: true},
		},
		{
			`ALTER DEFAULT PRIVILEGES FOR USER "A  B", revoke, Éon
				GRANT SELECT, Insert, Update ON TABLES TO GROUP "my""role", "current_user", léon WITH GRANT OPTION`,
			ir.GlobalDefaultRule{Creators: []string{"A  B", "revoke", "Éon"}, Grantees: []string{`my"role`, "current_user", "léon"},
				Privileges: []string{"SELECT", "INSERT", "UPDATE"}, ObjectType: "TABLES", GrantOption: true},
		},
		{
			`ALTER DEFAULT PRIVILEGES FOR ROLE owner REVOKE GRANT OPTION FOR ALL PRIVILEGES ON SEQUENCES FROM reader RESTRICT`,
			ir.GlobalDefaultRule{Creators: []string{"owner"}, Grantees: []string{"reader"}, Privileges: []string{"ALL"}, ObjectType: "SEQUENCES", Revoke: true, GrantOption: true},
		},
		{
			`ALTER DEFAULT PRIVILEGES FOR ROLE app GRANT all ON TYPES TO "public", "Public"`,
			ir.GlobalDefaultRule{Creators: []string{"app"}, Grantees: []string{"", "Public"}, Privileges: []string{"ALL"}, ObjectType: "TYPES"},
		},
		{
			`ALTER DEFAULT PRIVILEGES FOR ROLE app GRANT CREATE, USAGE ON SCHEMAS TO reader`,
			ir.GlobalDefaultRule{Creators: []string{"app"}, Grantees: []string{"reader"}, Privileges: []string{"CREATE", "USAGE"}, ObjectType: "SCHEMAS"},
		},
		{
			`ALTER DEFAULT PRIVILEGES FOR ROLE app GRANT SELECT ON LARGE /* nested /* comment */ */ OBJECTS TO reader`,
			ir.GlobalDefaultRule{Creators: []string{"app"}, Grantees: []string{"reader"}, Privileges: []string{"SELECT"}, ObjectType: "LARGE OBJECTS"},
		},
	}
	for _, tt := range tests {
		got, err := ParseGlobalDefault(tt.sql)
		require.NoError(t, err, tt.sql)
		require.Equal(t, tt.want, got, tt.sql)
	}
}

func TestGlobalDefaultRawSQL(t *testing.T) {
	stripped, statements := StripNoEffectStatements(`
		-- comment 'wrong'
		ALTER DEFAULT PRIVILEGES FOR ROLE "my;  role" /* comment */
			REVOKE EXECUTE ON FUNCTIONS FROM "O'Brien--  /*";
		ALTER DEFAULT PRIVILEGES FOR ROLE app GRANT SELECT ON TABLES TO reader 'secret';
		ALTER DEFAULT PRIVILEGES FOR ROLE app GRANT SELECT ON TABLES TO reader $$ignored$$;
		ALTER DEFAULT PRIVILEGES FOR ROLE app IN SCHEMA public GRANT SELECT ON TABLES TO reader;
	`)
	require.Len(t, statements, 3)
	require.NotContains(t, stripped, "REVOKE")
	require.Contains(t, stripped, "IN SCHEMA public")
	rule, err := ParseGlobalDefault(statements[0].RawSQL)
	require.NoError(t, err)
	require.Equal(t, []string{"my;  role"}, rule.Creators)
	require.Equal(t, []string{"O'Brien--  /*"}, rule.Grantees)
	for _, s := range statements[1:] {
		require.NotContains(t, s.SQL, "secret")
		require.NotContains(t, s.SQL, "ignored")
		_, err := ParseGlobalDefault(s.RawSQL)
		require.Error(t, err)
	}
}

func TestParseGlobalDefaultRejectsInvalidRules(t *testing.T) {
	for _, fragment := range []string{
		"", "GRANT SELECT ON TABLES TO app", "FOR ROLE", "FOR ROLE app", "FOR ROLE app, GRANT SELECT ON TABLES TO bob",
		"FOR ROLE PUBLIC GRANT EXECUTE ON FUNCTIONS TO app", "FOR ROLE CURRENT_USER GRANT SELECT ON TABLES TO app",
		"FOR ROLE app IN SCHEMA public GRANT SELECT ON TABLES TO bob", "FOR ROLE app GRANT ALL, SELECT ON TABLES TO bob",
		"FOR ROLE app GRANT SELECT, ALL ON TABLES TO bob", "FOR ROLE app GRANT SELECT (id) ON TABLES TO bob",
		"FOR ROLE app GRANT SELECT ON TABLE TO bob", "FOR ROLE app GRANT SELECT ON TABLES FROM bob",
		"FOR ROLE app GRANT SELECT ON TABLES TO", "FOR ROLE app GRANT SELECT ON TABLES TO bob,",
		"FOR ROLE app GRANT SELECT ON TABLES TO GROUP", "FOR ROLE app GRANT SELECT ON TABLES TO CURRENT_ROLE",
		"FOR ROLE app GRANT SELECT ON TABLES TO SESSION_USER", "FOR ROLE app GRANT SELECT ON TABLES TO user",
		`FOR ROLE app GRANT SELECT ON TABLES TO "PUBLIC"`, `FOR ROLE app GRANT SELECT ON TABLES TO "unfinished`,
		"FOR ROLE app GRANT SELECT ON TABLES TO bob WITH GRANT", "FOR ROLE app GRANT SELECT ON TABLES TO PUBLIC WITH GRANT OPTION",
		"FOR ROLE app REVOKE SELECT ON TABLES FROM bob CASCADE", "FOR ROLE app REVOKE GRANT OPTION SELECT ON TABLES FROM bob",
		"FOR ROLE app GRANT SELECT ON TABLES TO bob /* unfinished", "FOR ROLE app GRANT SELECT ON TABLES TO bob; DROP ROLE app",
	} {
		_, err := ParseGlobalDefault("ALTER DEFAULT PRIVILEGES " + fragment)
		require.Error(t, err, fragment)
	}
}

func TestGlobalDefaultExceptionScope(t *testing.T) {
	defaults := &ir.GlobalDefaults{}
	defaults.SetChanges(map[ir.GlobalDefaultKey]ir.DefaultAccess{
		{Creator: "creator", ObjectType: "TABLES", Grantee: "reader", Privilege: "SELECT"}: ir.DefaultGrant,
		{Creator: "creator", ObjectType: "FUNCTIONS", Privilege: "EXECUTE"}:                ir.DefaultNone,
	}, nil)
	for _, sql := range []string{
		"REVOKE SELECT ON TABLE app.item, other.secret FROM reader;",
		"REVOKE SELECT ON ALL TABLES IN SCHEMA app, other FROM reader;",
		"GRANT EXECUTE ON FUNCTION other.f() TO PUBLIC;",
	} {
		_, _, err := MarkDefaultExceptions(sql, "app", defaults, nil)
		require.ErrorContains(t, err, "outside the managed schema")
	}
	sql, markers, err := MarkDefaultExceptions(`GRANT EXECUTE ON FUNCTION app.f(other.kind) TO PUBLIC;
REVOKE SELECT ON app.item FROM reader;
REVOKE UPDATE ON app.item FROM reader;`, "app", defaults, nil)
	require.NoError(t, err)
	require.Len(t, markers, 2)
	require.NotContains(t, sql, "GRANT UPDATE")
}
