//go:build integration_migration_history

package integration_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/platform/migrations"
)

func TestCanaryMigrationSequenceIsIsolatedFromMain(t *testing.T) {
	databaseURL := newEmptyDatabase(t, "canary_sequence")
	mainDir := baselineMigrationDirectory(t)
	canaryDir := t.TempDir()

	// 1. Fresh DB: apply main baseline (00852) + canary 00001.
	canary00001 := `-- +goose Up
CREATE TABLE IF NOT EXISTS canary_exp_items (
    id text PRIMARY KEY,
    label text NOT NULL
);
`
	if err := os.WriteFile(filepath.Join(canaryDir, "00001_canary_exp_items.sql"), []byte(canary00001), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := migrations.UpFromWithCanary(t.Context(), databaseURL, mainDir, canaryDir); err != nil {
		t.Fatalf("initial main + canary up failed: %v", err)
	}

	pool, err := pgxpool.New(t.Context(), databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()

	var mainMax, canaryMax int64
	if err := pool.QueryRow(t.Context(), "SELECT max(version_id) FROM goose_db_version WHERE is_applied").Scan(&mainMax); err != nil {
		t.Fatalf("query goose_db_version: %v", err)
	}
	if err := pool.QueryRow(t.Context(), "SELECT max(version_id) FROM goose_db_version_canary WHERE is_applied").Scan(&canaryMax); err != nil {
		t.Fatalf("query goose_db_version_canary: %v", err)
	}
	if mainMax != 852 || canaryMax != 1 {
		t.Fatalf("initial versions = (main=%d, canary=%d), want (852, 1)", mainMax, canaryMax)
	}

	// 2. Main advances with an unrelated migration (00853) while DB already has
	// canary 00001 applied -> zero sequence collision.
	main00853 := `-- +goose Up
CREATE TABLE main_other_feature (
    id text PRIMARY KEY
);
`
	if err := os.WriteFile(filepath.Join(mainDir, "00853_main_other_feature.sql"), []byte(main00853), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := migrations.UpFromWithCanary(t.Context(), databaseURL, mainDir, canaryDir); err != nil {
		t.Fatalf("main advancing after canary failed: %v", err)
	}
	if err := pool.QueryRow(t.Context(), "SELECT max(version_id) FROM goose_db_version WHERE is_applied").Scan(&mainMax); err != nil {
		t.Fatal(err)
	}
	if mainMax != 853 {
		t.Fatalf("mainMax = %d, want 853", mainMax)
	}

	// 3. Canary stacks a second experimental migration (00002).
	canary00002 := `-- +goose Up
ALTER TABLE canary_exp_items ADD COLUMN IF NOT EXISTS note text NOT NULL DEFAULT '';
`
	if err := os.WriteFile(filepath.Join(canaryDir, "00002_canary_exp_items_note.sql"), []byte(canary00002), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := migrations.UpFromWithCanary(t.Context(), databaseURL, mainDir, canaryDir); err != nil {
		t.Fatalf("canary stacking 00002 failed: %v", err)
	}
	if err := pool.QueryRow(t.Context(), "SELECT max(version_id) FROM goose_db_version_canary WHERE is_applied").Scan(&canaryMax); err != nil {
		t.Fatal(err)
	}
	if canaryMax != 2 {
		t.Fatalf("canaryMax = %d, want 2", canaryMax)
	}

	// 4. Feature 1 is promoted to main as idempotent 00854, and Canary retires
	// 00001 while keeping 00002 + adding 00003. Existing Canary DB upgrades cleanly.
	main00854 := `-- +goose Up
CREATE TABLE IF NOT EXISTS canary_exp_items (
    id text PRIMARY KEY,
    label text NOT NULL
);
`
	if err := os.WriteFile(filepath.Join(mainDir, "00854_promote_exp_items.sql"), []byte(main00854), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(canaryDir, "00001_canary_exp_items.sql")); err != nil {
		t.Fatal(err)
	}
	canary00003 := `-- +goose Up
CREATE INDEX IF NOT EXISTS canary_exp_items_label_idx ON canary_exp_items (label);
`
	if err := os.WriteFile(filepath.Join(canaryDir, "00003_canary_exp_items_idx.sql"), []byte(canary00003), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := migrations.UpFromWithCanary(t.Context(), databaseURL, mainDir, canaryDir); err != nil {
		t.Fatalf("promote to idempotent main + retire canary 00001 + apply 00003 failed: %v", err)
	}
	if err := pool.QueryRow(t.Context(), "SELECT max(version_id) FROM goose_db_version WHERE is_applied").Scan(&mainMax); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(t.Context(), "SELECT max(version_id) FROM goose_db_version_canary WHERE is_applied").Scan(&canaryMax); err != nil {
		t.Fatal(err)
	}
	if mainMax != 854 || canaryMax != 3 {
		t.Fatalf("after promote + advance = (main=%d, canary=%d), want (854, 3)", mainMax, canaryMax)
	}

	// 5. Clean Canary baseline (empty canaryDir, zero .sql files) succeeds cleanly
	// on an existing Canary DB that previously ran canary migrations.
	emptyCanaryDir := t.TempDir()
	if err := migrations.UpFromWithCanary(t.Context(), databaseURL, mainDir, emptyCanaryDir); err != nil {
		t.Fatalf("empty canaryDir on existing Canary DB failed: %v", err)
	}

	// 6. A new experimental Canary migration (00004) added after an empty
	// baseline applies cleanly, and re-running UpFromWithCanary is idempotent.
	nextCanaryDir := t.TempDir()
	canary00004 := `-- +goose Up
ALTER TABLE canary_exp_items ADD COLUMN IF NOT EXISTS tag text NOT NULL DEFAULT '';
`
	if err := os.WriteFile(filepath.Join(nextCanaryDir, "00004_canary_exp_items_tag.sql"), []byte(canary00004), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := migrations.UpFromWithCanary(t.Context(), databaseURL, mainDir, nextCanaryDir); err != nil {
		t.Fatalf("canary advancing to 00004 after empty baseline failed: %v", err)
	}
	if err := migrations.UpFromWithCanary(t.Context(), databaseURL, mainDir, nextCanaryDir); err != nil {
		t.Fatalf("idempotent re-run of dual-sequence migrations failed: %v", err)
	}
	if err := pool.QueryRow(t.Context(), "SELECT max(version_id) FROM goose_db_version_canary WHERE is_applied").Scan(&canaryMax); err != nil {
		t.Fatal(err)
	}
	if canaryMax != 4 {
		t.Fatalf("after 00004 = canaryMax %d, want 4", canaryMax)
	}

	// Verify table, promoted index, and new column actually work.
	if _, err := pool.Exec(context.Background(), "INSERT INTO canary_exp_items (id, label, note, tag) VALUES ('1', 'ok', 'ready', 'v4')"); err != nil {
		t.Fatalf("insert into canary_exp_items failed: %v", err)
	}
}

func TestCanaryMigrationUpgradesMainOnlyDatabaseAndIsAtomic(t *testing.T) {
	databaseURL := newEmptyDatabase(t, "canary_upgrade_atomic")
	mainDir := baselineMigrationDirectory(t)

	// Start with an existing main-only database (no goose_db_version_canary table yet).
	if err := migrations.UpFrom(t.Context(), databaseURL, mainDir); err != nil {
		t.Fatalf("initial main-only up failed: %v", err)
	}

	pool, err := pgxpool.New(t.Context(), databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()

	// A failing Canary SQL migration rolls back its DDL and does not record version 1,
	// while keeping the main sequence intact.
	canaryDir := t.TempDir()
	brokenPath := filepath.Join(canaryDir, "00001_canary_atomic.sql")
	brokenSQL := `-- +goose Up
CREATE TABLE canary_partial_table (id text PRIMARY KEY);
SELECT missing_canary_function();
`
	if err := os.WriteFile(brokenPath, []byte(brokenSQL), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := migrations.UpFromWithCanary(t.Context(), databaseURL, mainDir, canaryDir); err == nil {
		t.Fatal("invalid Canary migration succeeded")
	}

	var partialExists bool
	if err := pool.QueryRow(t.Context(), "SELECT to_regclass('public.canary_partial_table') IS NOT NULL").Scan(&partialExists); err != nil || partialExists {
		t.Fatalf("failed Canary DDL committed=%v err=%v", partialExists, err)
	}
	var failedRecorded int
	if err := pool.QueryRow(t.Context(), "SELECT count(*) FROM goose_db_version_canary WHERE version_id = 1 AND is_applied").Scan(&failedRecorded); err != nil || failedRecorded != 0 {
		t.Fatalf("failed Canary migration recorded=%d err=%v", failedRecorded, err)
	}

	// Replacing with valid Canary SQL upgrades the main-only DB cleanly.
	validSQL := `-- +goose Up
CREATE TABLE canary_partial_table (id text PRIMARY KEY);
`
	if err := os.WriteFile(brokenPath, []byte(validSQL), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := migrations.UpFromWithCanary(t.Context(), databaseURL, mainDir, canaryDir); err != nil {
		t.Fatalf("valid Canary migration after failed attempt failed: %v", err)
	}

	var mainMax, canaryMax int64
	if err := pool.QueryRow(t.Context(), "SELECT max(version_id) FROM goose_db_version WHERE is_applied").Scan(&mainMax); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(t.Context(), "SELECT max(version_id) FROM goose_db_version_canary WHERE is_applied").Scan(&canaryMax); err != nil {
		t.Fatal(err)
	}
	if mainMax != 852 || canaryMax != 1 {
		t.Fatalf("after recovery = (main=%d, canary=%d), want (852, 1)", mainMax, canaryMax)
	}
}
