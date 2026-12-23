// Package migrationscanary embeds Canary-only experimental SQL migrations
// tracked in goose_db_version_canary independently of main's goose_db_version.
package migrationscanary

import (
	"embed"
	"io/fs"
)

//go:embed sql
var rawFiles embed.FS

// Files exposes the embedded Canary-only SQL migration directory.
// It may contain zero .sql files on a clean Canary baseline.
var Files fs.FS = mustSub(rawFiles, "sql")

func mustSub(root fs.FS, dir string) fs.FS {
	sub, err := fs.Sub(root, dir)
	if err != nil {
		panic(err)
	}
	return sub
}
