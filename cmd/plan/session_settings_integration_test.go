package plan

import (
	"testing"

	"github.com/pgplex/pgschema/internal/plan"
	"github.com/pgplex/pgschema/testutil"
	"github.com/stretchr/testify/require"
)

// The plan is the same whatever the databases have the settings of
// testutil.SessionSettings set to: they change the text PostgreSQL gives for
// what is inspected, and standard_conforming_strings also what pgschema's own
// queries mean.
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

// Only inspection pins the time zone. The session that loads the schema files
// keeps the one of the plan database, which is where a literal without a zone
// is read, and the plan says in UTC what it was read as.
func TestPlan_LoadsSchemaFilesUnderSettingsOfThePlanDatabase(t *testing.T) {
	target, planDB := sharedTarget.NewDatabase(t), sharedPlanDB.NewDatabase(t)
	planDB.SetDefault(t, "TimeZone = 'Asia/Tokyo'")

	migration := generateTestPlan(t, externalConfig(target, planDB, writeSchemaFile(t, `
CREATE TABLE visit (id integer PRIMARY KEY, at timestamptz DEFAULT '2024-01-01 00:00:00');
`)))
	require.Contains(t, migration.ToSQL(plan.SQLFormatRaw), "'2023-12-31 15:00:00+00'")
}
