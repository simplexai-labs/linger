//go:build !windows

package native

import (
	"io/fs"
	"os"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/platform/privatefs"
)

// Unix private directories are created 0700 and checked without following links.
func protectPrivateDir(path string) error { return privatefs.EnsureDir(path) }

// privateModeMatches requires the permission bits to equal want exactly.
func privateModeMatches(info fs.FileInfo, want fs.FileMode) bool {
	return info.Mode().Perm() == want
}

// syncDirectory makes a completed rename durable.
func syncDirectory(path string) error {
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}
