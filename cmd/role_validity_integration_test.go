package cmd

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRoleValidity(t *testing.T) {
	db := newTargetDB(t)
	writeFile(t, "schema.sql", "")
	configure := func(deadline string) {
		writeFile(t, "pgschema.toml", `[cluster.roles."expiry.login"]
login = true
connection_limit = 3
valid_until = "`+deadline+`"`)
	}

	configure("2030-01-01T05:30:00.123456+05:30")
	create := reload(t, db.plan(t, "public"))
	require.Equal(t, `CREATE ROLE "expiry.login" WITH LOGIN CONNECTION LIMIT 3 VALID UNTIL '2030-01-01T00:00:00.123456Z';`, strings.TrimSpace(sqlOf(create)))
	db.apply(t, "public", create)
	db.requireNoChanges(t, "public")

	// Another offset and a different session time zone represent the same instant.
	db.Exec(t, "ALTER DATABASE "+db.Name+" SET TimeZone = 'America/New_York'")
	configure("2029-12-31T16:00:00.123456-08:00")
	db.requireNoChanges(t, "public")

	configure("2031-01-01T00:00:00Z")
	change := reload(t, db.plan(t, "public"))
	require.Equal(t, `ALTER ROLE "expiry.login" WITH VALID UNTIL '2031-01-01T00:00:00Z';`, strings.TrimSpace(sqlOf(change)))
	// A saved deadline change also requires the field to stay managed.
	writeFile(t, "pgschema.toml", `[cluster.roles."expiry.login"]
login = true
connection_limit = 3`)
	require.ErrorContains(t, db.tryApply("public", change), "schema fingerprint mismatch")
	configure("2031-01-01T00:00:00Z")
	// A change of one microsecond alone must invalidate the saved plan.
	db.Exec(t, `ALTER ROLE "expiry.login" VALID UNTIL '2030-01-01T00:00:00.123457Z'`)
	require.ErrorContains(t, db.tryApply("public", change), "schema fingerprint mismatch")
	db.apply(t, "public", reload(t, db.plan(t, "public")))
	db.requireNoChanges(t, "public")

	for _, deadline := range []string{"-infinity", "infinity"} {
		configure(deadline)
		saved := reload(t, db.plan(t, "public"))
		require.Equal(t, `ALTER ROLE "expiry.login" WITH VALID UNTIL '`+deadline+`';`, strings.TrimSpace(sqlOf(saved)))
		db.apply(t, "public", saved)
		db.requireNoChanges(t, "public")
	}
}

func TestRoleValidityOmitted(t *testing.T) {
	db := newTargetDB(t)
	db.Exec(t, `CREATE ROLE expiry_default LOGIN;
CREATE ROLE expiry_external LOGIN VALID UNTIL '2000-01-01T00:00:00Z';`)
	writeFile(t, "schema.sql", "")
	writeFile(t, "pgschema.toml", `[cluster.roles.expiry_default]
login = true
valid_until = "infinity"

[cluster.roles.expiry_external]
login = true
connection_limit = 2`)

	// NULL already means no expiration. Updating another attribute must
	// leave an externally managed password deadline alone, even if expired.
	saved := reload(t, db.plan(t, "public"))
	require.Equal(t, "ALTER ROLE expiry_external WITH CONNECTION LIMIT 2;", strings.TrimSpace(sqlOf(saved)))
	db.Exec(t, "ALTER ROLE expiry_external VALID UNTIL '2001-01-01T00:00:00Z'")
	db.apply(t, "public", saved)
	db.requireNoChanges(t, "public")
	require.Equal(t, 1, db.Count(t, `SELECT count(*) FROM pg_roles
		WHERE rolname = 'expiry_external' AND rolvaliduntil = '2001-01-01T00:00:00Z'`))
}
