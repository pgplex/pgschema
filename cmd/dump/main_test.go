package dump

import (
	"testing"

	"github.com/pgplex/pgschema/testutil"
)

var (
	// sharedPG hosts the databases that tests dump.
	sharedPG testutil.SharedPostgres
	// sharedPlanDB builds the desired state for tests that plan against a dump.
	sharedPlanDB testutil.SharedPostgres
)

func TestMain(m *testing.M) {
	defer sharedPG.Stop()
	defer sharedPlanDB.Stop()
	m.Run()
}
