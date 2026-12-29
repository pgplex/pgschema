package plan

import (
	"testing"

	"github.com/pgplex/pgschema/cmd/util"
	"github.com/pgplex/pgschema/testutil"
)

// Target and external plan databases live on separate servers because roles
// are shared by all databases of a server, and plan treats a role that is
// missing on the plan server differently from one that exists there.
var (
	sharedTarget testutil.SharedPostgres
	sharedPlanDB testutil.SharedPostgres
)

func TestMain(m *testing.M) {
	defer sharedTarget.Stop()
	defer sharedPlanDB.Stop()
	util.DataEnabled = true

	m.Run()
}
