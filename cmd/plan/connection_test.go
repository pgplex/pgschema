package plan

import (
	"testing"

	"github.com/pgplex/pgschema/cmd/util"
	"github.com/pgplex/pgschema/internal/postgres"
	"github.com/stretchr/testify/require"
)

func TestExplicitConnectionsReplaceFlatFields(t *testing.T) {
	target := util.ConnectionConfig{
		Host:    "target",
		SSLCert: "target.crt",
		SSLKey:  "target.key",
	}
	external := util.ConnectionConfig{
		User:        "plan",
		Password:    "plan password",
		SSLRootCert: "plan-ca",
	}
	originalTarget, originalExternal := target, external
	cfg := PlanConfig{
		Host:             "ignored",
		User:             "ignored",
		Password:         "ignored",
		SSLMode:          "require",
		SSLRootCert:      "ignored",
		ApplicationName:  "ignored",
		PlanDBUser:       "ignored",
		PlanDBSSLCert:    "ignored",
		PlanDBSSLKey:     "ignored",
		PlanDBSSLMode:    "require",
		TargetConnection: &target,
		PlanDBConnection: &external,
	}
	gotTarget := cfg.TargetConfig()
	gotPlan, ok := cfg.externalConnection()
	require.True(t, ok)
	require.Equal(t, target, gotTarget)
	require.Equal(t, external, gotPlan)
	require.Equal(t, external, cfg.providerConnection(nil))
	gotTarget.User = "changed"
	gotPlan.User = "changed"
	require.Equal(t, originalTarget, target)
	require.Equal(t, originalExternal, external)
}

func TestFlatConnectionIsolation(t *testing.T) {
	cfg := PlanConfig{
		Host:              "target",
		Password:          "target-secret",
		SSLCert:           "target.crt",
		SSLKey:            "target.key",
		SSLRootCert:       "target-ca",
		PlanDBHost:        "plan",
		PlanDBPassword:    "plan-secret",
		PlanDBSSLCert:     "plan.crt",
		PlanDBSSLKey:      "plan.key",
		PlanDBSSLRootCert: "plan-ca",
	}
	require.Equal(t, util.ConnectionConfig{
		Host:        "target",
		Password:    "target-secret",
		SSLCert:     "target.crt",
		SSLKey:      "target.key",
		SSLRootCert: "target-ca",
	}, cfg.TargetConfig())
	external, ok := cfg.externalConnection()
	require.True(t, ok)
	require.Equal(t, util.ConnectionConfig{
		Host:        "plan",
		Password:    "plan-secret",
		SSLCert:     "plan.crt",
		SSLKey:      "plan.key",
		SSLRootCert: "plan-ca",
	}, external)
	cfg.PlanDBHost = ""
	require.Equal(t, util.ConnectionConfig{SSLMode: "disable"}, cfg.providerConnection(&postgres.EmbeddedPostgres{}))
}

func TestLegacyTargetEnvironment(t *testing.T) {
	t.Setenv("PGSSLCERT", "target.crt")
	t.Setenv("PGSSLKEY", "target.key")
	t.Setenv("PGSSLROOTCERT", "target-ca")
	t.Setenv("PGPASSWORD", "target-secret")
	cfg := PlanConfig{SSLRootCert: "custom-ca", PlanDBHost: "plan"}
	require.Equal(t, util.ConnectionConfig{
		SSLCert:     "target.crt",
		SSLKey:      "target.key",
		SSLRootCert: "custom-ca",
		Password:    "target-secret",
	}, cfg.TargetConfig())
	external, ok := cfg.externalConnection()
	require.True(t, ok)
	require.Equal(t, util.ConnectionConfig{Host: "plan"}, external)
	cfg.TargetConnection = &util.ConnectionConfig{Host: "explicit"}
	require.Equal(t, util.ConnectionConfig{Host: "explicit"}, cfg.TargetConfig())
}
