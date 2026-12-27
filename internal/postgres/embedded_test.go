package postgres_test

import (
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/pgplex/pgschema/internal/postgres"
	"github.com/pgplex/pgschema/testutil"
	"github.com/stretchr/testify/require"
)

func testEmbeddedConfig(t *testing.T) *postgres.EmbeddedPostgresConfig {
	t.Helper()
	major := testutil.LatestPostgresVersion
	if v := os.Getenv("PGSCHEMA_POSTGRES_VERSION"); v != "" {
		var err error
		major, err = strconv.Atoi(v)
		require.NoError(t, err)
	}
	version, err := postgres.MapToEmbeddedPostgresVersion(major)
	require.NoError(t, err)
	return &postgres.EmbeddedPostgresConfig{
		Version:  version,
		Database: "testdb",
		Username: "testuser",
		Password: "testpass",
	}
}

// Every supported major version has embedded binaries. An older target is
// refused outright; a newer one is pointed to --plan-host, which needs no
// embedded binaries (issue #766).
func TestMapToEmbeddedPostgresVersion(t *testing.T) {
	for major := postgres.MinSupportedMajorVersion; major <= postgres.LatestMajorVersion; major++ {
		version, err := postgres.MapToEmbeddedPostgresVersion(major)
		require.NoError(t, err, "PostgreSQL %d", major)
		require.Regexp(t, fmt.Sprintf(`^%d\.`, major), string(version))
	}

	_, err := postgres.MapToEmbeddedPostgresVersion(postgres.MinSupportedMajorVersion - 1)
	require.ErrorContains(t, err, "unsupported PostgreSQL version")
	require.NotContains(t, err.Error(), "--plan-host", "an external plan database refuses the version too")

	_, err = postgres.MapToEmbeddedPostgresVersion(postgres.LatestMajorVersion + 1)
	require.ErrorContains(t, err, "--plan-host")
}

// holdPort returns a port that stays occupied for the rest of the test.
func holdPort(t *testing.T) int {
	t.Helper()
	held, err := net.Listen("tcp", "localhost:0")
	require.NoError(t, err)
	t.Cleanup(func() { held.Close() })
	return held.Addr().(*net.TCPAddr).Port
}

// stubFindAvailablePort replaces the port picker for the test and returns a
// counter of how many times it was called.
func stubFindAvailablePort(t *testing.T, pick func(call int, orig func() (int, error)) (int, error)) *int {
	t.Helper()
	orig := *postgres.FindAvailablePort
	t.Cleanup(func() { *postgres.FindAvailablePort = orig })
	calls := 0
	*postgres.FindAvailablePort = func() (int, error) {
		calls++
		return pick(calls, orig)
	}
	return &calls
}

// TestStartEmbeddedPostgres_RetriesWhenPortIsTaken hands the first launch
// attempt a port that is already in use, as happens when another process grabs
// the probed port before pg_ctl binds it, and expects the next attempt to come
// up on a fresh port instead of failing the whole start.
func TestStartEmbeddedPostgres_RetriesWhenPortIsTaken(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}

	taken := holdPort(t)
	calls := stubFindAvailablePort(t, func(call int, orig func() (int, error)) (int, error) {
		if call == 1 {
			return taken, nil
		}
		return orig()
	})

	embeddedPG, err := postgres.StartEmbeddedPostgres(testEmbeddedConfig(t))
	require.NoError(t, err, "second attempt should start on a fresh port")
	defer embeddedPG.Stop()

	_, port, _, _, _ := embeddedPG.GetConnectionDetails()
	require.Equal(t, 2, *calls, "expected exactly one retry")
	require.NotEqual(t, taken, port)
}

// TestStartEmbeddedPostgres_GivesUpAfterRetries keeps every attempt on the
// taken port and expects the start to fail after the bounded number of
// attempts rather than retry forever.
func TestStartEmbeddedPostgres_GivesUpAfterRetries(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}

	taken := holdPort(t)
	calls := stubFindAvailablePort(t, func(int, func() (int, error)) (int, error) {
		return taken, nil
	})

	embeddedPG, err := postgres.StartEmbeddedPostgres(testEmbeddedConfig(t))
	require.Error(t, err)
	require.Nil(t, embeddedPG)
	require.Equal(t, 3, *calls)
}

// TestStopOrphanedPostmaster verifies the fallback stop brings a running server down, so a failed launch that
// left a postmaster behind does not get its data directory deleted from under
// it.
func TestStopOrphanedPostmaster(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}

	config := testEmbeddedConfig(t)
	keptDir := useKeptBinariesDir(t)
	embeddedPG, err := postgres.StartEmbeddedPostgres(config)
	require.NoError(t, err)
	defer embeddedPG.Stop() // fails because the server is already down, but still removes the directory

	runtimePath := embeddedPG.RuntimePath()
	_, port, _, _, _ := embeddedPG.GetConnectionDetails()
	_, err = os.Stat(filepath.Join(runtimePath, "data", "postmaster.pid"))
	require.NoError(t, err, "server should be running before the stop")

	postgres.StopOrphanedPostmaster(keptDir, runtimePath)

	_, err = os.Stat(filepath.Join(runtimePath, "data", "postmaster.pid"))
	require.True(t, os.IsNotExist(err), "postmaster.pid should be gone after the stop")
	_, err = net.Dial("tcp", fmt.Sprintf("localhost:%d", port))
	require.Error(t, err, "nothing should be listening on the server's port")
}

func TestDetectMajorVersionFromDBUsesTargetEnvironment(t *testing.T) {
	key := filepath.Join(t.TempDir(), "missing key.pem")
	t.Setenv("PGSSLROOTCERT", "")
	t.Setenv("PGSSLCERT", "client.crt")
	t.Setenv("PGSSLKEY", key)
	_, _, err := postgres.DetectMajorVersionAndExtensionsFromDB("localhost", 1, "db", "user", "", "require")
	require.ErrorContains(t, err, key)
}

// useKeptBinariesDir makes the test keep unpacked binaries in a directory of
// its own, which does not exist yet.
func useKeptBinariesDir(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "kept")
	orig := *postgres.ExtractedBinariesDir
	t.Cleanup(func() { *postgres.ExtractedBinariesDir = orig })
	*postgres.ExtractedBinariesDir = func(postgres.PostgresVersion) string { return dir }
	return dir
}

// startAndCheckUnpacked starts a server, checks that it works, and reports
// whether the binaries were unpacked into its runtime directory.
func startAndCheckUnpacked(t *testing.T) bool {
	t.Helper()
	embeddedPG, err := postgres.StartEmbeddedPostgres(testEmbeddedConfig(t))
	require.NoError(t, err)
	defer embeddedPG.Stop()

	conn, _, _, _, _, _ := testutil.ConnectToPostgres(t, embeddedPG)
	defer conn.Close()
	// An extension needs files from both lib and share
	_, err = conn.Exec("CREATE EXTENSION citext")
	require.NoError(t, err)

	_, err = os.Stat(filepath.Join(embeddedPG.RuntimePath(), "bin"))
	return err == nil
}

// TestStartEmbeddedPostgres_ReusesUnpackedBinaries expects the first start to
// keep the binaries it unpacked and the second one to run from them.
func TestStartEmbeddedPostgres_ReusesUnpackedBinaries(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}

	dir := useKeptBinariesDir(t)
	require.True(t, startAndCheckUnpacked(t), "first start should unpack the archive")
	require.FileExists(t, filepath.Join(dir, "bin", "pg_ctl"))
	entries, err := os.ReadDir(filepath.Dir(dir))
	require.NoError(t, err)
	require.Len(t, entries, 1, "no temporary copy should be left behind")

	require.False(t, startAndCheckUnpacked(t), "second start should reuse the kept binaries")
}

// TestStartEmbeddedPostgres_BrokenKeptBinaries expects a start to succeed even
// when the kept binaries do not work, and to replace them for the next start.
func TestStartEmbeddedPostgres_BrokenKeptBinaries(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}

	dir := useKeptBinariesDir(t)
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "bin"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "bin", "pg_ctl"), []byte("broken"), 0o755))
	require.True(t, startAndCheckUnpacked(t), "the broken copy should not be used")

	entries, err := os.ReadDir(filepath.Dir(dir))
	require.NoError(t, err)
	require.Len(t, entries, 1, "neither the broken nor a temporary copy should be left behind")
	require.False(t, startAndCheckUnpacked(t), "next start should use the replaced copy")
}

// TestStartEmbeddedPostgres_IncompleteKeptBinaries expects a directory without
// binaries in it to be replaced by a usable copy.
func TestStartEmbeddedPostgres_IncompleteKeptBinaries(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}

	dir := useKeptBinariesDir(t)
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "share"), 0o755))
	require.True(t, startAndCheckUnpacked(t))
	require.False(t, startAndCheckUnpacked(t), "next start should use the replaced copy")
}

// TestBinariesPlatform expects platforms whose binaries do not run on each
// other's systems to get different names.
func TestBinariesPlatform(t *testing.T) {
	for _, tc := range []struct {
		goos, goarch, machine string
		alpine                bool
		want                  string
	}{
		{goos: "darwin", goarch: "arm64", want: "darwin-arm64"},
		{goos: "linux", goarch: "amd64", want: "linux-amd64"},
		{goos: "linux", goarch: "amd64", alpine: true, want: "linux-amd64-alpine"},
		{goos: "linux", goarch: "arm64", want: "linux-arm64"},
		{goos: "linux", goarch: "arm", machine: "armv6l\n", want: "linux-armv6"},
		{goos: "linux", goarch: "arm", machine: "armv7l\n", want: "linux-armv7"},
		{goos: "linux", goarch: "arm", machine: "armv7l\n", alpine: true, want: "linux-armv7-alpine"},
	} {
		got := postgres.BinariesPlatform(tc.goos, tc.goarch, tc.alpine, func() string { return tc.machine })
		require.Equal(t, tc.want, got)
	}
}

// TestStartEmbeddedPostgres_CannotKeepBinaries expects a start to succeed when
// there is nowhere to keep the unpacked binaries.
func TestStartEmbeddedPostgres_CannotKeepBinaries(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}

	if os.Geteuid() == 0 {
		t.Skip("root can write to a read-only directory")
	}

	dir := useKeptBinariesDir(t)
	parent := filepath.Dir(dir)
	require.NoError(t, os.Chmod(parent, 0o555))
	t.Cleanup(func() { os.Chmod(parent, 0o755) })
	require.True(t, startAndCheckUnpacked(t))
	require.NoDirExists(t, dir)
}

// localeEnvVars are the variables initdb reads to pick a locale, and from it
// an encoding, when it is given neither.
var localeEnvVars = []string{"LC_ALL", "LC_COLLATE", "LC_CTYPE", "LC_MESSAGES", "LC_MONETARY", "LC_NUMERIC", "LC_TIME", "LANG"}

// setLocaleEnv leaves lang as the only locale in the environment for the rest
// of the test. An empty variable counts as unset, so lang "" is an environment
// without a locale, as in most CI containers.
func setLocaleEnv(t *testing.T, lang string) {
	t.Helper()
	for _, name := range localeEnvVars {
		t.Setenv(name, "")
	}
	t.Setenv("LANG", lang)
}

// findUTF8Locale returns a UTF-8 locale installed on this machine, or "".
func findUTF8Locale() string {
	out, err := exec.Command("locale", "-a").Output()
	if err != nil {
		return ""
	}
	found := ""
	for _, name := range strings.Fields(string(out)) {
		upper := strings.ToUpper(name)
		if !strings.HasSuffix(upper, ".UTF-8") && !strings.HasSuffix(upper, ".UTF8") {
			continue
		}
		if strings.HasPrefix(name, "en_US.") {
			return name
		}
		// C.UTF-8 and POSIX.UTF-8 are the last resort: they are the closest to C
		if found == "" || strings.HasPrefix(found, "C.") || strings.HasPrefix(found, "POSIX.") {
			found = name
		}
	}
	return found
}

// requireUTF8PlanDatabase starts a server and expects its database to be UTF8
// with the C locale, and to take the non-ASCII text that an SQL_ASCII database
// refuses or miscounts.
func requireUTF8PlanDatabase(t *testing.T) {
	t.Helper()
	embeddedPG, err := postgres.StartEmbeddedPostgres(testEmbeddedConfig(t))
	require.NoError(t, err)
	defer embeddedPG.Stop()

	conn, _, _, _, _, _ := testutil.ConnectToPostgres(t, embeddedPG)
	defer conn.Close()

	for _, tc := range []struct {
		name, query, want string
	}{
		{"server encoding", `SHOW server_encoding`, "UTF8"},
		{"database encoding", `SELECT pg_encoding_to_char(encoding) FROM pg_database WHERE datname = current_database()`, "UTF8"},
		{"database collation", `SELECT datcollate FROM pg_database WHERE datname = current_database()`, "C"},
		{"database ctype", `SELECT datctype FROM pg_database WHERE datname = current_database()`, "C"},
		// Length is counted in characters, not bytes
		{"non-ASCII literal", `SELECT 'héé'::varchar(3)`, "héé"},
		{"non-ASCII length", `SELECT char_length('héé')::text`, "3"},
		{"jsonb unicode escape", `SELECT '{"n":"caf\u00e9"}'::jsonb ->> 'n'`, "café"},
		{"unicode escape string", `SELECT U&'h\00e9'`, "hé"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got string
			require.NoError(t, conn.QueryRow(tc.query).Scan(&got))
			require.Equal(t, tc.want, got)
		})
	}

	// Storing into a column is where a byte count turns into an error
	t.Run("non-ASCII value in a varchar(3) column", func(t *testing.T) {
		_, err := conn.Exec(`CREATE TABLE utf8_check (c varchar(3)); INSERT INTO utf8_check VALUES ('héé')`)
		require.NoError(t, err)
	})

	// A partition bound is computed when the partition is created, so the plan
	// database has to compute what a UTF-8 target does. The libc C locale maps
	// the case of ASCII letters only, and would store 'é' here.
	t.Run("partition bound computed from a non-ASCII letter", func(t *testing.T) {
		var versionNum int
		require.NoError(t, conn.QueryRow(`SELECT current_setting('server_version_num')::int`).Scan(&versionNum))
		if versionNum < 170000 {
			t.Skip("PostgreSQL 15 and 16 have no builtin locale provider")
		}
		_, err := conn.Exec(`CREATE TABLE bound_check (k text) PARTITION BY LIST (k);
			CREATE TABLE bound_check_p PARTITION OF bound_check FOR VALUES IN (upper('é'))`)
		require.NoError(t, err)
		var bound string
		require.NoError(t, conn.QueryRow(`SELECT pg_get_expr(relpartbound, oid) FROM pg_class WHERE relname = 'bound_check_p'`).Scan(&bound))
		require.Equal(t, `FOR VALUES IN ('É')`, bound)
	})

	// The builtin locale sorts as C does: by code point, so 'B' is before 'a'
	t.Run("text sorts by code point", func(t *testing.T) {
		var got bool
		require.NoError(t, conn.QueryRow(`SELECT 'B'::text < 'a'::text`).Scan(&got))
		require.True(t, got)
	})
}

// TestStartEmbeddedPostgres_UTF8WithoutLocaleInEnvironment expects the plan
// database to be UTF8 where the environment names no locale, which is where
// initdb would otherwise create an SQL_ASCII cluster.
func TestStartEmbeddedPostgres_UTF8WithoutLocaleInEnvironment(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}

	setLocaleEnv(t, "")
	requireUTF8PlanDatabase(t)
}

// TestStartEmbeddedPostgres_IgnoresLocaleInEnvironment expects the same plan
// database where the environment does name a locale, so that it does not
// differ between machines.
func TestStartEmbeddedPostgres_IgnoresLocaleInEnvironment(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}

	locale := findUTF8Locale()
	if locale == "" {
		t.Skip("no UTF-8 locale found on this machine")
	}
	setLocaleEnv(t, locale)
	requireUTF8PlanDatabase(t)
}
