package postgres

import (
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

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
	_, err = os.Stat("/etc/alpine-release")
	platform := binariesPlatform(runtime.GOOS, runtime.GOARCH, err == nil, func() string {
		machine, _ := exec.Command("uname", "-m").Output()
		return string(machine)
	})
	return filepath.Join(home, ".embedded-postgres-go",
		fmt.Sprintf("pgschema-extracted-%s-%s", platform, version))
}

// binariesPlatform names the platform that binaries are built for. Like
// embedded-postgres, it tells apart the Linux builds that do not run on each
// other's systems, which can share a home directory: Alpine (musl) and others,
// and 32-bit ARM v6 and v7.
func binariesPlatform(goos, goarch string, alpine bool, machine func() string) string {
	platform := goos + "-" + goarch
	if goos != "linux" {
		return platform
	}
	if goarch == "arm" {
		switch name := machine(); {
		case strings.HasPrefix(name, "armv7"):
			platform += "v7"
		case strings.HasPrefix(name, "armv6"):
			platform += "v6"
		}
	}
	if alpine {
		platform += "-alpine"
	}
	return platform
}

// hasExtractedBinaries reports whether dir holds unpacked binaries. They are
// complete, because saveExtractedBinaries renames them into place.
func hasExtractedBinaries(dir string) bool {
	if dir == "" {
		return false
	}
	_, err := os.Stat(filepath.Join(dir, "bin", "pg_ctl"))
	return err == nil
}

// saveExtractedBinaries copies the binaries that embedded-postgres unpacked into
// runtimePath to dir. An existing copy is kept unless replace is set, which is
// for a copy that servers failed to start from. Best effort: without a copy, the
// next start unpacks the archive again.
func saveExtractedBinaries(runtimePath, dir string, replace bool) {
	if dir == "" || (!replace && hasExtractedBinaries(dir)) {
		return
	}
	if err := copyBinaries(runtimePath, dir, replace); err != nil {
		logger.Get().Debug("could not keep the unpacked PostgreSQL binaries", "dir", dir, "error", err)
	}
}

func copyBinaries(runtimePath, dir string, replace bool) error {
	parent := filepath.Dir(dir)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return err
	}
	// Copy to a temporary sibling and rename it, so that other processes only
	// ever see a complete copy.
	work, err := os.MkdirTemp(parent, filepath.Base(dir)+".tmp-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(work)
	fresh := filepath.Join(work, "new")
	for _, name := range []string{"bin", "lib", "share"} {
		if err := copyTree(filepath.Join(runtimePath, name), filepath.Join(fresh, name)); err != nil {
			return err
		}
	}

	// Another process may have saved its copy in the meantime
	if !replace && hasExtractedBinaries(dir) {
		return nil
	}
	old := filepath.Join(work, "old")
	if err := os.Rename(dir, old); err != nil && !os.IsNotExist(err) {
		return err
	}
	if err := os.Rename(fresh, dir); err != nil {
		_ = os.Rename(old, dir) // put back what was there, if anything
		return err
	}
	return nil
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
