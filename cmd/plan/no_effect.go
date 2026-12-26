package plan

import (
	"fmt"
	"io"
	"os"

	"github.com/pgplex/pgschema/internal/postgres"
)

// noEffectReasons explains, per kind, why the statement cannot change the plan.
var noEffectReasons = map[postgres.NoEffectKind]string{
	postgres.NoEffectOwner:                   "pgschema does not manage object ownership; change the owner outside pgschema, see https://www.pgschema.com/syntax/unsupported#object-ownership",
	postgres.NoEffectGlobalDefaultPrivileges: "pgschema manages default privileges only with IN SCHEMA; apply global ones outside pgschema, see https://www.pgschema.com/syntax/unsupported#global-default-privileges",
	postgres.NoEffectStatisticsNotManaged:    "pgschema manages extended statistics only with manage_statistics = true in pgschema.toml, see https://www.pgschema.com/syntax/create_statistics",
}

// warningWriter receives user-facing plan warnings; tests replace it.
var warningWriter io.Writer = os.Stderr

// stripNoEffectStatements removes desired-state statements that cannot change
// the plan and warns about each on w. Without the warning such a statement
// yields a successful empty plan, indistinguishable from convergence
// (issues #602, #603, #778).
func stripNoEffectStatements(w io.Writer, desiredSQL string, manageStatistics bool) string {
	stripped, found := postgres.StripNoEffectStatements(desiredSQL, manageStatistics)
	for _, stmt := range found {
		subject := "statement has"
		if stmt.Partial {
			subject = "OWNER TO action has"
		}
		fmt.Fprintf(w, "Warning: %s no effect: %s\n  %s\n", subject, stmt.SQL, noEffectReasons[stmt.Kind])
	}
	return stripped
}
