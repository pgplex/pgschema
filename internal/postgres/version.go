package postgres

import (
	"fmt"

	embeddedpostgres "github.com/fergusstrange/embedded-postgres"
)

// The PostgreSQL major versions pgschema supports. This is the one place to
// change in Go code when a major version is added or dropped: the embedded plan
// database, the external plan database check, their error messages and the test
// suite's default version (testutil.LatestPostgresVersion) all derive from it.
// The CI matrices and the docs list the versions separately.
const (
	// MinSupportedMajorVersion is the oldest major version pgschema supports.
	MinSupportedMajorVersion = 14
	// LatestMajorVersion is the newest major version pgschema is tested against,
	// and the newest one the embedded plan database can run.
	LatestMajorVersion = 19
)

// embeddedVersions holds the embedded-postgres release of every major version
// from MinSupportedMajorVersion to LatestMajorVersion.
var embeddedVersions = map[int]PostgresVersion{
	14: embeddedpostgres.V14,
	15: embeddedpostgres.V15,
	16: embeddedpostgres.V16,
	17: embeddedpostgres.V17,
	18: embeddedpostgres.V18,
	// embedded-postgres v1.34.0 has no V19 constant, but it downloads any
	// published version, and the 19 binaries are published.
	19: "19.0.0",
}

// checkMinSupportedVersion refuses a major version older than pgschema supports.
func checkMinSupportedVersion(majorVersion int) error {
	if majorVersion < MinSupportedMajorVersion {
		return fmt.Errorf("unsupported PostgreSQL version %d (pgschema supports PostgreSQL %d and later)",
			majorVersion, MinSupportedMajorVersion)
	}
	return nil
}

// MapToEmbeddedPostgresVersion maps a PostgreSQL major version to the
// embedded-postgres version that runs it. A target newer than LatestMajorVersion
// has no embedded binaries, but it can still be planned against an external plan
// database of the same version (--plan-host).
func MapToEmbeddedPostgresVersion(majorVersion int) (PostgresVersion, error) {
	if err := checkMinSupportedVersion(majorVersion); err != nil {
		return "", err
	}
	if version, ok := embeddedVersions[majorVersion]; ok {
		return version, nil
	}
	return "", fmt.Errorf("PostgreSQL %d is newer than the embedded plan database supports (%d-%d); use an external plan database of the same version with --plan-host",
		majorVersion, MinSupportedMajorVersion, LatestMajorVersion)
}
