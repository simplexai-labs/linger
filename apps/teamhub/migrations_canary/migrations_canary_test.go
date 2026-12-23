package migrationscanary_test

import (
	"io/fs"
	"math"
	"testing"

	"github.com/pressly/goose/v3"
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
	migrations, err := goose.CollectMigrations("sql", 0, math.MaxInt64)
	if err != nil {
		t.Fatal(err)
	}
	if len(migrations) != len(matches) {
		t.Fatalf("discovered %d canary migrations, want %d", len(migrations), len(matches))
	}
}
