package dump

import (
	"testing"

	"github.com/pgplex/pgschema/testutil"
	"github.com/stretchr/testify/require"
)

// The dump of a database does not depend on what the database has
// standard_conforming_strings and quote_all_identifiers set to.
func TestDump_SameUnderSessionSettingsOfTheDatabase(t *testing.T) {
	for _, setting := range testutil.SessionSettings {
		t.Run(setting, func(t *testing.T) {
			db := sharedPG.NewDatabase(t)
			db.Exec(t, testutil.SessionSettingsSchema)
			before := dumpSchema(t, db, "public")
			require.Contains(t, before, "varchar(10)")
			require.Contains(t, before, "add_one")

			db.SetDefault(t, setting)
			require.Equal(t, before, dumpSchema(t, db, "public"))
		})
	}
}
