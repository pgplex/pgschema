package plan

import (
	"testing"

	"github.com/pgplex/pgschema/internal/plan"
	"github.com/pgplex/pgschema/testutil"
	"github.com/stretchr/testify/require"
)

// The plan is the same whatever the databases have standard_conforming_strings
// and quote_all_identifiers set to: both change the text PostgreSQL gives for
// what is inspected, and the first also what pgschema's own queries mean.
func TestPlan_SameUnderSessionSettingsOfTheDatabases(t *testing.T) {
	for _, setting := range testutil.SessionSettings {
		for _, where := range []string{"target", "plan database", "both"} {
			t.Run(setting+" in "+where, func(t *testing.T) {
				target, planDB := sharedTarget.NewDatabase(t), sharedPlanDB.NewDatabase(t)
				target.Exec(t, testutil.SessionSettingsSchema)
				if where != "plan database" {
					target.SetDefault(t, setting)
				}
				if where != "target" {
					planDB.SetDefault(t, setting)
				}

				migration := generateTestPlan(t, externalConfig(target, planDB, writeSchemaFile(t, testutil.SessionSettingsSchema)))
				require.Empty(t, migration.ToSQL(plan.SQLFormatRaw))
			})
		}
	}
}
