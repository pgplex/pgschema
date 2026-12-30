package cmd

import (
	"strings"
	"testing"

	"github.com/pgplex/pgschema/testutil"
	"github.com/stretchr/testify/require"
)

// member_of lists the roles without a section that a managed role is directly
// in: predefined roles, and roles another system owns. The list is complete,
// so a grant made out of band shows in the plan as a revoke.
func TestMemberOf(t *testing.T) {
	db := newTargetDB(t)
	version, err := testutil.GetMajorVersion(db.Conn)
	require.NoError(t, err)
	db.Exec(t, `CREATE ROLE mo_reporting;
CREATE ROLE mo_external;
CREATE ROLE mo_team;
GRANT pg_write_all_data TO mo_reporting;
GRANT mo_external TO mo_reporting WITH ADMIN OPTION;
GRANT mo_team TO mo_reporting;`)
	writeFile(t, "schema.sql", "")
	const team = "\n[cluster.roles.mo_team]\nmembers = [\"mo_reporting\"]\n"
	configure := func(memberOf string) {
		writeFile(t, "pgschema.toml", "[cluster.roles.mo_reporting]\n"+memberOf+team)
	}
	grantedBy := ""
	if version >= 16 {
		grantedBy = " GRANTED BY " + db.User
	}
	inRoles := func(roles ...string) int {
		return db.Count(t, `SELECT count(*) FROM pg_auth_members m JOIN pg_roles r ON r.oid = m.roleid
			WHERE m.member = 'mo_reporting'::regrole AND r.rolname = ANY(string_to_array($1, ','))`, strings.Join(roles, ","))
	}

	configure(`member_of = ["pg_read_all_data", {role = "mo_external", admin = true}]`)
	saved := reload(t, db.plan(t, "public"))
	summary := saved.HumanColored(false)
	require.Contains(t, summary, "memberships: 1 to add, 1 to drop")
	require.Contains(t, summary, "  + mo_reporting in pg_read_all_data\n")
	require.Contains(t, summary, "  - mo_reporting in pg_write_all_data\n")
	require.Equal(t, "GRANT pg_read_all_data TO mo_reporting;\n\nREVOKE pg_write_all_data FROM mo_reporting"+grantedBy+";",
		strings.TrimSpace(sqlOf(saved)))

	// The grants of a managed role in other roles are part of the fingerprint.
	db.Exec(t, "GRANT pg_monitor TO mo_reporting")
	require.ErrorContains(t, db.tryApply("public", saved), "schema fingerprint mismatch")
	db.Exec(t, "REVOKE pg_monitor FROM mo_reporting")
	// A saved step has to match the list as it is at apply.
	configure(`member_of = ["pg_read_all_data", "pg_write_all_data", {role = "mo_external", admin = true}]`)
	require.ErrorContains(t, db.tryApply("public", saved), "conflicts with the configured")
	configure(`member_of = [{role = "mo_external", admin = true}]`)
	require.ErrorContains(t, db.tryApply("public", saved), "conflicts with the configured")
	require.Equal(t, 1, inRoles("pg_read_all_data", "pg_write_all_data"))

	configure(`member_of = ["pg_read_all_data", {role = "mo_external", admin = true}]`)
	db.apply(t, "public", saved)
	db.requireNoChanges(t, "public")
	require.Equal(t, 2, inRoles("pg_read_all_data", "mo_external"))
	require.Zero(t, inRoles("pg_write_all_data"))

	if version >= 16 {
		// A grant the role made to a member without a section is not in any
		// list. It stays, and so does the ADMIN it depends on.
		db.Exec(t, `CREATE ROLE mo_outsider;
SET ROLE mo_reporting;
GRANT mo_external TO mo_outsider;
RESET ROLE;`)
		configure(`member_of = ["pg_read_all_data"]`)
		_, err = db.tryPlan("public")
		require.ErrorContains(t, err, "cannot revoke mo_external from mo_reporting: the grant to mo_outsider depends")
		configure(`member_of = ["pg_read_all_data", "mo_external"]`)
		_, err = db.tryPlan("public")
		require.ErrorContains(t, err, "cannot remove ADMIN OPTION on mo_external from mo_reporting")
		configure(`member_of = ["pg_read_all_data", {role = "mo_external", admin = true}]`)
		db.requireNoChanges(t, "public")
		db.Exec(t, "REVOKE mo_external FROM mo_outsider GRANTED BY mo_reporting")
	}

	// A grant made out of band is drift.
	db.Exec(t, "GRANT pg_monitor TO mo_reporting")
	require.Equal(t, "REVOKE pg_monitor FROM mo_reporting"+grantedBy+";", strings.TrimSpace(sqlOf(db.plan(t, "public"))))
	db.Exec(t, "REVOKE pg_monitor FROM mo_reporting")

	// An entry describes the whole grant, as in members.
	configure(`member_of = ["pg_read_all_data", "mo_external"]`)
	demote := reload(t, db.plan(t, "public"))
	require.Contains(t, demote.HumanColored(false), "  ~ mo_reporting in mo_external (ADMIN FALSE)\n")
	configure(`member_of = ["pg_read_all_data", {role = "mo_external", admin = true}]`)
	require.ErrorContains(t, db.tryApply("public", demote), "lists with admin = true")
	configure(`member_of = ["pg_read_all_data", "mo_external"]`)
	db.apply(t, "public", demote)
	db.requireNoChanges(t, "public")
	require.Zero(t, db.Count(t, `SELECT count(*) FROM pg_auth_members
		WHERE roleid = 'mo_external'::regrole AND member = 'mo_reporting'::regrole AND admin_option`))

	// A role with a section has one place for its grants.
	configure(`member_of = ["mo_team"]`)
	_, err = db.tryPlan("public")
	require.ErrorContains(t, err, "list mo_reporting under cluster.roles.mo_team members")
	configure(`member_of = ["mo_absent"]`)
	_, err = db.tryPlan("public")
	require.ErrorContains(t, err, "role mo_absent is named in a membership under [cluster] in pgschema.toml but does not exist on the target database; create it on the target first, or add a [cluster.roles] section for it in pgschema.toml")

	// Omitted means none. The grant in the managed role is not affected.
	configure("")
	clear := reload(t, db.plan(t, "public"))
	require.Contains(t, clear.HumanColored(false), "memberships: 2 to drop")
	db.apply(t, "public", clear)
	db.requireNoChanges(t, "public")
	require.Zero(t, inRoles("pg_read_all_data", "mo_external"))
	require.Equal(t, 1, inRoles("mo_team"))

	// Without a section the role's grants are not managed.
	db.Exec(t, "GRANT pg_monitor TO mo_reporting")
	writeFile(t, "pgschema.toml", "[cluster.roles.mo_other]\n")
	db.Exec(t, "CREATE ROLE mo_other")
	db.requireNoChanges(t, "public")
	require.Equal(t, 1, inRoles("pg_monitor"))
}

// Granting a role takes ADMIN OPTION on it, which a deployment role rarely
// has on a predefined role. The saved plan is refused before anything runs.
func TestMemberOf_LimitedRole(t *testing.T) {
	db := newTargetDB(t)
	version, err := testutil.GetMajorVersion(db.Conn)
	require.NoError(t, err)
	db.Exec(t, `CREATE ROLE mo_deploy LOGIN CREATEROLE PASSWORD 'pw';`)
	deploy := db.as("mo_deploy", "pw")
	writeFile(t, "schema.sql", "")
	writeFile(t, "pgschema.toml", `[cluster.roles.mo_created]
member_of = ["pg_read_all_data"]`)
	saved := reload(t, deploy.plan(t, "public"))
	require.Contains(t, sqlOf(saved), "CREATE ROLE mo_created;\n\nGRANT pg_read_all_data TO mo_created;")
	if version >= 16 {
		require.ErrorContains(t, deploy.tryApply("public", saved), "requires ADMIN OPTION on pg_read_all_data")
		require.Zero(t, db.Count(t, "SELECT count(*) FROM pg_roles WHERE rolname = 'mo_created'"))
		db.Exec(t, "GRANT pg_read_all_data TO mo_deploy WITH ADMIN OPTION")
	}
	deploy.apply(t, "public", saved)
	deploy.requireNoChanges(t, "public")
	db.requireNoChanges(t, "public")
	require.Equal(t, 1, db.Count(t, `SELECT count(*) FROM pg_auth_members
		WHERE roleid = 'pg_read_all_data'::regrole AND member = 'mo_created'::regrole`))

	if version < 16 {
		return
	}
	// The deployment role's own grant is not pgschema's to revoke, and
	// PostgreSQL keeps an administrator that another grant depends on.
	writeFile(t, "pgschema.toml", `[cluster.roles.mo_created]
member_of = ["pg_read_all_data"]
[cluster.roles.mo_deploy]
login = true
createrole = true`)
	_, err = db.tryPlan("public")
	require.ErrorContains(t, err, "cannot revoke pg_read_all_data from mo_deploy: the grant to mo_created depends")
}
