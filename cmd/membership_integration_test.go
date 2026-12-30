package cmd

import (
	"strings"
	"testing"

	"github.com/pgplex/pgschema/testutil"
	"github.com/stretchr/testify/require"
)

func TestMembershipOptions(t *testing.T) {
	db := newTargetDB(t)
	version, err := testutil.GetMajorVersion(db.Conn)
	require.NoError(t, err)
	db.Exec(t, `CREATE ROLE "option.team";
CREATE ROLE "member.one";
CREATE ROLE option_plain;
GRANT "option.team" TO option_plain WITH ADMIN OPTION;`)
	writeFile(t, "schema.sql", "")
	configure := func(options string) {
		writeFile(t, "pgschema.toml", `[cluster.roles."option.team"]
members = [{role = "option_plain", admin = true}, {role = "member.one", `+options+`}]`)
	}

	configure("admin = true")
	create := reload(t, db.plan(t, "public"))
	grant := `GRANT "option.team" TO "member.one" WITH ADMIN OPTION;`
	if version >= 16 {
		grant = `GRANT "option.team" TO "member.one" WITH ADMIN TRUE;`
	}
	require.Equal(t, grant, strings.TrimSpace(sqlOf(create)))
	require.Contains(t, create.HumanColored(false), "  + member.one in option.team (ADMIN TRUE)\n")
	db.apply(t, "public", create)
	db.requireNoChanges(t, "public")

	configure("admin = false")
	saved := reload(t, db.plan(t, "public"))
	require.Len(t, saved.Groups, 1)
	require.Len(t, saved.Groups[0].Steps, 1)
	step := saved.Groups[0].Steps[0]
	require.Equal(t, "role.membership", step.Type)
	require.Equal(t, "alter", step.Operation)
	require.Contains(t, saved.HumanColored(false), "  ~ member.one in option.team (ADMIN FALSE)\n")
	require.Equal(t, `"option.team"."member.one"`, step.Path)
	require.Contains(t, saved.HumanColored(false), "memberships: 1 to modify")
	// The saved plan still matches the catalog, but the project now keeps
	// this external administrator.
	configure("admin = true")
	require.ErrorContains(t, db.tryApply("public", saved), "lists with admin = true")
	db.requireNoChanges(t, "public")
	configure("admin = false")
	// A grant option changing between plan and apply invalidates the plan.
	db.Exec(t, `REVOKE ADMIN OPTION FOR "option.team" FROM "member.one"`)
	require.ErrorContains(t, db.tryApply("public", saved), "schema fingerprint mismatch")
	db.Exec(t, `GRANT "option.team" TO "member.one" WITH ADMIN OPTION`)
	db.apply(t, "public", saved)
	db.requireNoChanges(t, "public")
	require.Equal(t, 1, db.Count(t, `SELECT count(*) FROM pg_auth_members
		WHERE roleid='"option.team"'::regrole AND member='option_plain'::regrole AND admin_option`))

	if version < 16 {
		for _, option := range []string{"inherit = true", "set = false"} {
			configure(option)
			_, err := db.tryPlan("public")
			require.ErrorContains(t, err, "require PostgreSQL 16")
		}
		return
	}

	// Options left out take the values of a plain grant.
	db.Exec(t, `GRANT "option.team" TO "member.one" WITH INHERIT FALSE, SET TRUE`)
	configure("set = false")
	db.apply(t, "public", reload(t, db.plan(t, "public")))
	db.requireNoChanges(t, "public")
	require.Equal(t, 1, db.Count(t, `SELECT count(*) FROM pg_auth_members
		WHERE roleid='"option.team"'::regrole AND member='"member.one"'::regrole
		AND inherit_option AND NOT set_option AND NOT admin_option`))
	configure("admin = true, inherit = false, set = false")
	repair := reload(t, db.plan(t, "public"))
	require.Contains(t, sqlOf(repair), `GRANT "option.team" TO "member.one" WITH ADMIN TRUE GRANTED BY `+db.User+";")
	require.Contains(t, sqlOf(repair), `GRANT "option.team" TO "member.one" WITH INHERIT FALSE GRANTED BY `+db.User+";")
	db.apply(t, "public", repair)
	db.requireNoChanges(t, "public")
}

func TestMembershipOptionsMultipleGrantors(t *testing.T) {
	db := newTargetDB(t)
	version, err := testutil.GetMajorVersion(db.Conn)
	require.NoError(t, err)
	if version < 16 {
		t.Skip("multiple grantors require PostgreSQL 16")
	}
	db.Exec(t, `CREATE ROLE options_team;
CREATE ROLE "options.admin";
CREATE ROLE options_login;
GRANT options_team TO "options.admin" WITH ADMIN TRUE, SET FALSE;
GRANT options_team TO options_login WITH INHERIT FALSE, SET TRUE;
GRANT options_team TO options_login WITH INHERIT TRUE, SET TRUE GRANTED BY "options.admin";`)
	writeFile(t, "schema.sql", "")
	writeFile(t, "pgschema.toml", `[cluster.roles.options_team]
members = [{role = "options.admin", admin = true, set = false}, {role = "options_login", set = false, inherit = true}]`)
	saved := reload(t, db.plan(t, "public"))
	require.Equal(t, saved.Groups, db.plan(t, "public").Groups)
	require.Len(t, saved.Groups, 1)
	require.Len(t, saved.Groups[0].Steps, 2)
	require.True(t, saved.Groups[0].Steps[1].Continuation)
	require.Contains(t, saved.HumanColored(false), "memberships: 1 to modify")
	for _, grantor := range []string{db.User, `"options.admin"`} {
		require.Contains(t, sqlOf(saved), "GRANT options_team TO options_login WITH SET FALSE GRANTED BY "+grantor+";")
	}
	db.apply(t, "public", saved)
	db.requireNoChanges(t, "public")
	require.Equal(t, 1, db.Count(t, `SELECT count(*) FROM pg_auth_members
		WHERE roleid='options_team'::regrole AND member='options_login'::regrole AND inherit_option`))

	// Re-enabling SET takes just one grant, even though a different
	// grantor supplies INHERIT.
	writeFile(t, "pgschema.toml", `[cluster.roles.options_team]
members = [{role = "options.admin", admin = true, set = false}, {role = "options_login", set = true, inherit = true}]`)
	enable := reload(t, db.plan(t, "public"))
	require.Equal(t, "GRANT options_team TO options_login WITH SET TRUE GRANTED BY "+db.User+";", strings.TrimSpace(sqlOf(enable)))
	db.apply(t, "public", enable)
	db.requireNoChanges(t, "public")

	// The administrator cannot be demoted until its dependent grant goes.
	writeFile(t, "pgschema.toml", `[cluster.roles.options_team]
members = ["options_login", {role = "options.admin", admin = false}]`)
	_, err = db.tryPlan("public")
	require.ErrorContains(t, err, "depends on that administrator")
	writeFile(t, "pgschema.toml", `[cluster.roles.options_team]
members = [{role = "options.admin", admin = false, set = true}]`)
	remove := reload(t, db.plan(t, "public"))
	require.Contains(t, sqlOf(remove), `REVOKE options_team FROM options_login GRANTED BY "options.admin";`)
	require.True(t, strings.HasPrefix(strings.TrimSpace(sqlOf(remove)), `GRANT options_team TO "options.admin" WITH SET TRUE GRANTED BY `+db.User+";"))
	require.True(t, strings.HasSuffix(strings.TrimSpace(sqlOf(remove)), `GRANT options_team TO "options.admin" WITH ADMIN FALSE GRANTED BY `+db.User+";"))
	db.apply(t, "public", remove)
	db.requireNoChanges(t, "public")
}

func TestMembershipOptionsNewRoleCreator(t *testing.T) {
	db := newTargetDB(t)
	version, err := testutil.GetMajorVersion(db.Conn)
	require.NoError(t, err)
	db.Exec(t, `CREATE ROLE "creator.login" LOGIN CREATEROLE NOINHERIT PASSWORD 'pw';`)
	deploy := db.as("creator.login", "pw")
	writeFile(t, "schema.sql", "")
	options := "admin = true"
	if version >= 16 {
		options += ", inherit = true, set = false"
	}
	writeFile(t, "pgschema.toml", `[cluster.roles.creator_team]
members = [{role = "creator.login", `+options+`}]`)
	saved := reload(t, deploy.plan(t, "public"))
	if version >= 16 {
		require.Contains(t, sqlOf(saved), `GRANT creator_team TO "creator.login" WITH INHERIT TRUE, SET FALSE GRANTED BY "creator.login";`)
		// Applying as a different creator would leave the requested ADMIN
		// missing. Reject the saved plan before creating the role.
		require.ErrorContains(t, db.tryApply("public", saved), "requires ADMIN OPTION")
		require.Zero(t, db.Count(t, "SELECT count(*) FROM pg_roles WHERE rolname = 'creator_team'"))
	} else {
		require.Contains(t, sqlOf(saved), `GRANT creator_team TO "creator.login" WITH ADMIN OPTION;`)
	}
	deploy.apply(t, "public", saved)
	deploy.requireNoChanges(t, "public")
	if version >= 16 {
		require.Equal(t, 1, db.Count(t, `SELECT count(*) FROM pg_auth_members
			WHERE roleid='creator_team'::regrole AND member='"creator.login"'::regrole
			AND grantor=10 AND admin_option AND NOT inherit_option AND NOT set_option`))
	}
}

func TestMembershipOptionsBeforeDefaults(t *testing.T) {
	db := newTargetDB(t)
	version, err := testutil.GetMajorVersion(db.Conn)
	require.NoError(t, err)
	if version < 16 {
		t.Skip("membership inheritance requires PostgreSQL 16")
	}
	db.Exec(t, `CREATE ROLE mixed_team;
CREATE ROLE mixed_issuer;
CREATE ROLE mixed_deploy LOGIN PASSWORD 'pw';
CREATE ROLE mixed_old;
GRANT mixed_team TO mixed_issuer WITH ADMIN TRUE, INHERIT FALSE, SET FALSE;
GRANT mixed_issuer TO mixed_deploy WITH INHERIT TRUE;
GRANT mixed_team TO mixed_deploy WITH ADMIN TRUE, INHERIT FALSE, SET FALSE GRANTED BY mixed_issuer;
GRANT mixed_team TO mixed_old GRANTED BY mixed_deploy;`)
	writeFile(t, "pgschema.toml", `[cluster.roles.mixed_team]
members = [{role = "mixed_deploy", admin = false, inherit = true, set = false}]
[database]
default_privileges = ["mixed_team"]`)
	writeFile(t, "schema.sql", "ALTER DEFAULT PRIVILEGES FOR ROLE mixed_team REVOKE EXECUTE ON FUNCTIONS FROM PUBLIC;")
	deploy := db.as("mixed_deploy", "pw")
	saved := reload(t, deploy.plan(t, "public"))
	require.Len(t, saved.Groups, 1)
	steps := saved.Groups[0].Steps
	require.Len(t, steps, 4)
	require.Equal(t, "GRANT mixed_team TO mixed_deploy WITH INHERIT TRUE GRANTED BY mixed_issuer;", steps[0].SQL)
	require.Contains(t, steps[1].SQL, "ALTER DEFAULT PRIVILEGES")
	require.Equal(t, "REVOKE mixed_team FROM mixed_old GRANTED BY mixed_deploy;", steps[2].SQL)
	require.Equal(t, "GRANT mixed_team TO mixed_deploy WITH ADMIN FALSE GRANTED BY mixed_issuer;", steps[3].SQL)
	require.True(t, steps[3].Continuation)
	require.Contains(t, saved.HumanColored(false), "  ~ mixed_deploy in mixed_team (ADMIN FALSE, INHERIT TRUE)\n")
	deploy.apply(t, "public", saved)
	deploy.requireNoChanges(t, "public")
}
