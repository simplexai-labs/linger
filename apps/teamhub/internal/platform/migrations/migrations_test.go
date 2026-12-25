package migrations

import (
	"database/sql"
	"io/fs"
	"testing"
	"testing/fstest"

	"github.com/pressly/goose/v3"
	migrationfiles "github.com/simplexai-labs/linger/apps/teamhub/migrations"
	migrationscanary "github.com/simplexai-labs/linger/apps/teamhub/migrations_canary"
)

func TestNewMigrationProvidersEmbeddedDualSequence(t *testing.T) {
	if CanaryVersionTable == goose.DefaultTablename {
		t.Fatalf("CanaryVersionTable %q must differ from default %q", CanaryVersionTable, goose.DefaultTablename)
	}

	mainProvider, canaryProvider, err := newMigrationProviders(new(sql.DB), migrationfiles.Files, migrationscanary.Files)
	if err != nil {
		t.Fatalf("newMigrationProviders(embedded): %v", err)
	}

	mainFiles, err := fs.Glob(migrationfiles.Files, "*.sql")
	if err != nil {
		t.Fatalf("glob embedded main migrations: %v", err)
	}
	if got := len(mainProvider.ListSources()); got != len(mainFiles) || got == 0 {
		t.Fatalf("discovered %d embedded main migrations, want %d (>0)", got, len(mainFiles))
	}

	canaryFiles, err := fs.Glob(migrationscanary.Files, "*.sql")
	if err != nil {
		t.Fatalf("glob embedded canary migrations: %v", err)
	}
	if len(canaryFiles) == 0 {
		if canaryProvider != nil {
			t.Fatalf("expected nil canaryProvider when zero Canary SQL files exist")
		}
		return
	}
	if canaryProvider == nil {
		t.Fatalf("expected non-nil canaryProvider for %d embedded Canary SQL files", len(canaryFiles))
	}
	if got := len(canaryProvider.ListSources()); got != len(canaryFiles) {
		t.Fatalf("discovered %d embedded canary migrations, want %d", got, len(canaryFiles))
	}
}

func TestNewMigrationProvidersDualSequenceRules(t *testing.T) {
	mainFS := fstest.MapFS{
		"00001_main_init.sql": &fstest.MapFile{Data: []byte("-- +goose Up\nSELECT 1;\n")},
		"00002_main_next.sql": &fstest.MapFile{Data: []byte("-- +goose Up\nSELECT 2;\n")},
	}

	t.Run("allows overlapping version numbers between main and canary", func(t *testing.T) {
		canaryFS := fstest.MapFS{
			"00001_canary_exp.sql": &fstest.MapFile{Data: []byte("-- +goose Up\nSELECT 1;\n")},
		}
		mainProvider, canaryProvider, err := newMigrationProviders(new(sql.DB), mainFS, canaryFS)
		if err != nil {
			t.Fatalf("overlapping main/canary version numbers failed: %v", err)
		}
		if got := len(mainProvider.ListSources()); got != 2 {
			t.Fatalf("main sources = %d, want 2", got)
		}
		if canaryProvider == nil || len(canaryProvider.ListSources()) != 1 {
			t.Fatalf("canary sources = %v, want 1", canaryProvider)
		}
		if got := canaryProvider.ListSources()[0].Version; got != 1 {
			t.Fatalf("canary version = %d, want 1", got)
		}
	})

	t.Run("skips canary provider when canary fs is nil or has no sql files", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			canaryFS fs.FS
		}{
			{name: "nil fs", canaryFS: nil},
			{
				name: "readme only",
				canaryFS: fstest.MapFS{
					"README.md": &fstest.MapFile{Data: []byte("# Canary migrations\n")},
				},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				mainProvider, canaryProvider, err := newMigrationProviders(new(sql.DB), mainFS, tc.canaryFS)
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				if mainProvider == nil || len(mainProvider.ListSources()) != 2 {
					t.Fatalf("mainProvider sources unexpected: %v", mainProvider)
				}
				if canaryProvider != nil {
					t.Fatalf("expected nil canaryProvider, got %v", canaryProvider)
				}
			})
		}
	})

	t.Run("rejects duplicate canary versions", func(t *testing.T) {
		canaryFS := fstest.MapFS{
			"00001_first.sql":  &fstest.MapFile{Data: []byte("-- +goose Up\nSELECT 1;\n")},
			"00001_second.sql": &fstest.MapFile{Data: []byte("-- +goose Up\nSELECT 2;\n")},
		}
		if _, _, err := newMigrationProviders(new(sql.DB), mainFS, canaryFS); err == nil {
			t.Fatal("expected error for duplicate Canary migration versions")
		}
	})

	t.Run("rejects malformed canary migration filename", func(t *testing.T) {
		canaryFS := fstest.MapFS{
			"missing_version.sql": &fstest.MapFile{Data: []byte("-- +goose Up\nSELECT 1;\n")},
		}
		if _, _, err := newMigrationProviders(new(sql.DB), mainFS, canaryFS); err == nil {
			t.Fatal("expected error for malformed Canary migration filename")
		}
	})
}
