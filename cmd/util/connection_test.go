package util

import (
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/require"
)

func TestValidateSSLMode(t *testing.T) {
	// Valid modes
	validModes := []string{"disable", "allow", "prefer", "require", "verify-ca", "verify-full"}
	for _, mode := range validModes {
		if err := ValidateSSLMode(mode); err != nil {
			t.Errorf("ValidateSSLMode(%q) returned error: %v", mode, err)
		}
	}

	// Invalid modes
	invalidModes := []string{"", "reqiure", "DISABLE", "ssl", "none"}
	for _, mode := range invalidModes {
		if err := ValidateSSLMode(mode); err == nil {
			t.Errorf("ValidateSSLMode(%q) should have returned error", mode)
		}
	}
}

func TestDSNRoundTrip(t *testing.T) {
	cfg := ConnectionConfig{
		Host:            "db.example",
		Port:            5432,
		Database:        "db 'one'",
		User:            "test user",
		Password:        "s'ecret \\ sslmode=disable",
		ApplicationName: "client's \\ name",
		SSLMode:         "require",
	}
	parsed, err := pgx.ParseConfig(buildDSN(&cfg))
	require.NoError(t, err)
	require.Equal(t, cfg.Database, parsed.Database)
	require.Equal(t, cfg.User, parsed.User)
	require.Equal(t, cfg.Password, parsed.Password)
	require.Equal(t, cfg.ApplicationName, parsed.RuntimeParams["application_name"])
	require.NotNil(t, parsed.TLSConfig)
	require.Empty(t, parsed.Fallbacks)
}

func TestDSNIsolatesCredentials(t *testing.T) {
	t.Setenv("PGPASSWORD", "target-only")
	t.Setenv("PGSSLCERT", "target.crt")
	t.Setenv("PGSSLKEY", "target.key")
	t.Setenv("PGSSLROOTCERT", "target-ca.crt")
	t.Setenv("PGSSLMODE", "disable")
	t.Setenv("PGPASSFILE", t.TempDir()+"/missing")
	cfg := ConnectionConfig{
		Host:     "localhost",
		Port:     5432,
		User:     "plan",
		Database: "plan",
	}
	parsed, err := pgx.ParseConfig(buildDSN(&cfg))
	require.NoError(t, err)
	require.Empty(t, parsed.Password)
	require.NotNil(t, parsed.TLSConfig)
	require.Empty(t, parsed.TLSConfig.Certificates)
	require.Empty(t, cfg.SSLMode)
}

func TestConnectRequiresUser(t *testing.T) {
	// pgx would otherwise connect as PGUSER, or as the OS user.
	t.Setenv("PGUSER", "target-only")
	_, err := Connect(&ConnectionConfig{Host: "localhost", Port: 5432, Database: "plan"})
	require.ErrorContains(t, err, "database user is required")
}

func TestCertificatePathsInDSN(t *testing.T) {
	cfg := ConnectionConfig{
		Host:        "localhost",
		Port:        5432,
		User:        "test",
		Password:    "don't leak this password",
		SSLCert:     "client's cert",
		SSLKey:      "dir\\client key",
		SSLRootCert: t.TempDir() + "/missing ca",
	}
	original := cfg
	dsn := buildDSN(&cfg)
	require.Contains(t, dsn, "sslcert='client\\'s cert'")
	require.Contains(t, dsn, "sslkey='dir\\\\client key'")
	_, err := Connect(&cfg)
	require.ErrorContains(t, err, cfg.SSLRootCert)
	require.NotContains(t, err.Error(), "leak this password")
	require.Equal(t, original, cfg)
}

func TestCertificateFlagPrecedence(t *testing.T) {
	cmd := &cobra.Command{}
	AddCertificateFlags(cmd, "", "PG")
	AddCertificateFlags(cmd, "plan-", "PGSCHEMA_PLAN_")
	for _, name := range []string{"SSLCERT", "SSLKEY", "SSLROOTCERT"} {
		t.Setenv("PG"+name, "target-"+name)
		t.Setenv("PGSCHEMA_PLAN_"+name, "plan-"+name)
	}
	require.NoError(t, cmd.ParseFlags([]string{"--sslcert=client cert", "--sslrootcert=", "--plan-sslkey=other key"}))
	t.Setenv("PGSSLMODE", "require")
	t.Setenv("PGPASSWORD", "target-password")
	t.Setenv("PGSCHEMA_PLAN_HOST", "plan")
	t.Setenv("PGSCHEMA_PLAN_DB", "db")
	t.Setenv("PGSCHEMA_PLAN_USER", "user")
	t.Setenv("PGSCHEMA_PLAN_PASSWORD", "plan-password")
	t.Setenv("PGSCHEMA_PLAN_SSLMODE", "verify-full")
	target, err := TargetFromFlags(cmd, ConnectionConfig{SSLMode: "prefer"})
	require.NoError(t, err)
	require.Equal(t, "client cert", target.SSLCert)
	require.Equal(t, "target-SSLKEY", target.SSLKey)
	require.Empty(t, target.SSLRootCert)
	require.Equal(t, "require", target.SSLMode)
	require.Equal(t, "target-password", target.Password)
	plan, err := PlanDBFromFlags(cmd, ConnectionConfig{})
	require.NoError(t, err)
	require.Equal(t, "plan-SSLCERT", plan.SSLCert)
	require.Equal(t, "other key", plan.SSLKey)
	require.Equal(t, "plan-SSLROOTCERT", plan.SSLRootCert)
	require.Equal(t, "verify-full", plan.SSLMode)
	require.Equal(t, "plan-password", plan.Password)
}

func TestGetIRFromDatabaseUsesTargetEnvironment(t *testing.T) {
	root := t.TempDir() + "/missing ca.pem"
	t.Setenv("PGSSLROOTCERT", root)
	_, err := GetIRFromDatabase("localhost", 1, "db", "user", "", "verify-full", "public", "", nil, "")
	require.ErrorContains(t, err, root)
}

// PGOPTIONS carries session settings for the target, such as the role to run
// as. A plan database is another server, where that role may not exist.
func TestPGOptionsReachTheTargetOnly(t *testing.T) {
	t.Setenv("PGOPTIONS", "-c role=app_owner -c statement_timeout=30s")
	cmd := &cobra.Command{}
	AddCertificateFlags(cmd, "", "PG")
	AddCertificateFlags(cmd, "plan-", "PGSCHEMA_PLAN_")

	target, err := TargetFromFlags(cmd, ConnectionConfig{Host: "localhost", Port: 5432, User: "deployer", Database: "app", SSLMode: "prefer"})
	require.NoError(t, err)
	parsed, err := parseConfig(target)
	require.NoError(t, err)
	require.Equal(t, "-c role=app_owner -c statement_timeout=30s", parsed.RuntimeParams["options"])

	legacy := ConnectionConfig{Host: "localhost", Port: 5432, User: "deployer", Database: "app"}.WithTargetEnv()
	parsed, err = parseConfig(&legacy)
	require.NoError(t, err)
	require.Equal(t, "-c role=app_owner -c statement_timeout=30s", parsed.RuntimeParams["options"])

	t.Setenv("PGSCHEMA_PLAN_HOST", "plan")
	t.Setenv("PGSCHEMA_PLAN_DB", "db")
	t.Setenv("PGSCHEMA_PLAN_USER", "user")
	external, err := PlanDBFromFlags(cmd, ConnectionConfig{Port: 5432, SSLMode: "prefer"})
	require.NoError(t, err)
	embedded := ConnectionConfig{Host: "localhost", Port: 5432, User: "postgres", Database: "postgres", SSLMode: "disable"}
	for _, plan := range []*ConnectionConfig{external, &embedded} {
		parsed, err = parseConfig(plan)
		require.NoError(t, err)
		require.NotContains(t, parsed.RuntimeParams, "options")
	}
}
