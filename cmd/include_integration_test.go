package cmd

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/pgplex/pgschema/testutil"
	"github.com/stretchr/testify/require"
)

// TestIncludeIntegration applies testdata/include/main.sql, a modular schema of
// \i include statements, and verifies that a multi-file dump recreates the same
// files.
func TestIncludeIntegration(t *testing.T) {
	source, err := filepath.Abs("../testdata/include")
	require.NoError(t, err)
	db := newTargetDB(t)
	majorVersion, err := testutil.GetMajorVersion(db.Conn)
	require.NoError(t, err)
	testutil.ShouldSkipTest(t, t.Name(), majorVersion)

	_, err = db.cli(t, "apply", "--file", filepath.Join(source, "main.sql"), "--auto-approve")
	require.NoError(t, err)
	_, err = db.cli(t, "dump", "--multi-file", "--file", "main.sql")
	require.NoError(t, err)

	want := objectFiles(t, source)
	require.NotEmpty(t, want)
	require.Equal(t, want, objectFiles(t, "."))
}

// objectFiles returns the content of the SQL files in the subdirectories of dir,
// by relative path.
func objectFiles(t *testing.T, dir string) map[string]string {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(dir, "*", "*.sql"))
	require.NoError(t, err)
	files := make(map[string]string)
	for _, path := range paths {
		content, err := os.ReadFile(path)
		require.NoError(t, err)
		name, err := filepath.Rel(dir, path)
		require.NoError(t, err)
		files[name] = string(content)
	}
	return files
}
