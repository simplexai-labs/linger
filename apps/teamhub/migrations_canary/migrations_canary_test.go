package migrationscanary_test

import (
	"database/sql"
	"io/fs"
	"strings"
	"testing"

	"github.com/pressly/goose/v3"
	"github.com/pressly/goose/v3/database"
	migrationscanary "github.com/simplexai-labs/linger/apps/teamhub/migrations_canary"
)

func TestCanaryMigrationVersionsAreUnique(t *testing.T) {
	matches, err := fs.Glob(migrationscanary.Files, "*.sql")
	if err != nil {
		t.Fatal(err)
	}
	if len(matches) == 0 {
		return
	}
	store, err := database.NewStore(database.DialectPostgres, "goose_db_version_canary")
	if err != nil {
		t.Fatal(err)
	}
	provider, err := goose.NewProvider("", new(sql.DB), migrationscanary.Files, goose.WithStore(store))
	if err != nil {
		t.Fatal(err)
	}
	sources := provider.ListSources()
	if len(sources) != len(matches) {
		t.Fatalf("discovered %d embedded canary migrations, want %d", len(sources), len(matches))
	}
	for _, src := range sources {
		if src.Version <= 0 {
			t.Fatalf("canary migration %s has non-positive version %d", src.Path, src.Version)
		}
		content, err := fs.ReadFile(migrationscanary.Files, src.Path)
		if err != nil {
			t.Fatalf("read embedded canary migration %s: %v", src.Path, err)
		}
		if !strings.Contains(string(content), "-- +goose Up") {
			t.Fatalf("canary migration %s is missing '-- +goose Up' directive", src.Path)
		}
	}
}
