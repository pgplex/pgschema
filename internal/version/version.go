package version

import (
	_ "embed"
	"strings"
)

//go:embed VERSION
var versionFile string

// App returns the pgschema application version
func App() string {
	return strings.TrimSpace(versionFile)
}

// PlanFormat returns the plan format version
func PlanFormat() string {
	return "1.0.0"
}

// DataPlanFormat requires an executor that checks row guards under lock.
const DataPlanFormat = "1.1.0"
