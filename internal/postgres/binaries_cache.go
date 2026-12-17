package postgres

import (
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"

	"github.com/pgplex/pgschema/internal/logger"
)

// embedded-postgres downloads an archive once but unpacks it on every start,
// which takes longer than starting the server. pgschema keeps one unpacked copy
// per version next to the archive and runs later servers from it.

// extractedBinariesDir returns where the unpacked binaries of a version are
// kept, or "" if there is no home directory to keep them in.
// It is a variable so tests can use a directory of their own.
var extractedBinariesDir = func(version PostgresVersion) string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".embedded-postgres-go",
		fmt.Sprintf("pgschema-extracted-%s-%s-%s", runtime.GOOS, runtime.GOARCH, version))
}

// hasExtractedBinaries reports whether dir holds unpacked binaries. A directory
// that exists is complete, because saveExtractedBinaries renames it into place.
func hasExtractedBinaries(dir string) bool {
	if dir == "" {
		return false
	}
	_, err := os.Stat(filepath.Join(dir, "bin", "pg_ctl"))
	return err == nil
}

// saveExtractedBinaries copies the binaries that embedded-postgres unpacked into
// runtimePath to dir. Best effort: without the copy, the next start unpacks the
// archive again.
func saveExtractedBinaries(runtimePath, dir string) {
	if dir == "" {
		return
	}
	if _, err := os.Stat(dir); err == nil {
		return
	}
	if err := copyBinaries(runtimePath, dir); err != nil {
		logger.Get().Debug("could not keep the unpacked PostgreSQL binaries", "dir", dir, "error", err)
	}
}

func copyBinaries(runtimePath, dir string) error {
	if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
		return err
	}
	// Copy to a temporary sibling and rename it, so that other processes only
	// ever see a complete copy. If one of them got there first, the rename
	// fails and its copy stays.
	tmp, err := os.MkdirTemp(filepath.Dir(dir), filepath.Base(dir)+".tmp-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	for _, name := range []string{"bin", "lib", "share"} {
		if err := copyTree(filepath.Join(runtimePath, name), filepath.Join(tmp, name)); err != nil {
			return err
		}
	}
	if err := os.Chmod(tmp, 0o755); err != nil {
		return err
	}
	return os.Rename(tmp, dir)
}

// copyTree copies a directory, keeping symlinks (os.CopyFS rejects them).
func copyTree(src, dst string) error {
	return filepath.WalkDir(src, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		switch {
		case entry.IsDir():
			return os.MkdirAll(target, 0o755)
		case entry.Type()&fs.ModeSymlink != 0:
			link, err := os.Readlink(path)
			if err != nil {
				return err
			}
			return os.Symlink(link, target)
		default:
			return copyFile(path, target)
		}
	})
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	info, err := in.Stat()
	if err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, info.Mode().Perm())
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}
