// Package migrations runs database migrations serially and verifies that a fresh database can be initialized.
package migrations

import (
	"context"
	"database/sql"
	"fmt"
	"io/fs"
	"os"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
	"github.com/pressly/goose/v3/database"
	migrationfiles "github.com/simplexai-labs/linger/apps/teamhub/migrations"
	migrationscanary "github.com/simplexai-labs/linger/apps/teamhub/migrations_canary"
)

// CanaryVersionTable isolates Canary-only experimental migrations from main's
// goose_db_version sequence so main and Canary sequences never collide.
const CanaryVersionTable = "goose_db_version_canary"

// Up runs the database migrations compiled into the binary, serially, followed
// by any Canary-only experimental migrations tracked in goose_db_version_canary.
func Up(ctx context.Context, databaseURL string) error {
	return up(ctx, databaseURL, migrationfiles.Files, migrationscanary.Files)
}

// UpFrom runs database migrations serially from the given absolute directory; tests use it to replay part of the migration history.
func UpFrom(ctx context.Context, databaseURL, directory string) error {
	return up(ctx, databaseURL, os.DirFS(directory), nil)
}

// UpFromWithCanary runs main migrations from mainDirectory (goose_db_version)
// followed by optional Canary-only migrations from canaryDirectory
// (goose_db_version_canary) under the same PostgreSQL advisory lock.
func UpFromWithCanary(ctx context.Context, databaseURL, mainDirectory, canaryDirectory string) error {
	var canaryFS fs.FS
	if canaryDirectory != "" {
		canaryFS = os.DirFS(canaryDirectory)
	}
	return up(ctx, databaseURL, os.DirFS(mainDirectory), canaryFS)
}

func up(ctx context.Context, databaseURL string, migrationFiles, canaryMigrationFiles fs.FS) error {
	config, err := pgx.ParseConfig(databaseURL)
	if err != nil {
		return fmt.Errorf("parse database URL: %w", err)
	}
	db := stdlib.OpenDB(*config)
	defer db.Close()
	if err := db.PingContext(ctx); err != nil {
		return fmt.Errorf("connect for migration: %w", err)
	}
	// The PostgreSQL session advisory lock belongs to the connection that acquired it; the same dedicated
	// connection must be kept during migration and unlock on that connection, and must not be returned to the pool before trying to release.
	lockConnection, err := db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("acquire migration connection: %w", err)
	}
	defer lockConnection.Close()
	if _, err := lockConnection.ExecContext(ctx, "select pg_advisory_lock(hashtext('teamhub_migrations'))"); err != nil {
		return fmt.Errorf("lock migrations: %w", err)
	}
	// Even when the call context is canceled, unlocking is still attempted; closing the dedicated connection is the fallback that releases the session lock.
	defer lockConnection.ExecContext(context.Background(), "select pg_advisory_unlock(hashtext('teamhub_migrations'))")
	provider, canaryProvider, err := newMigrationProviders(db, migrationFiles, canaryMigrationFiles)
	if err != nil {
		return err
	}
	if _, err := provider.Up(ctx); err != nil {
		return fmt.Errorf("apply migrations: %w", err)
	}
	if canaryProvider != nil {
		if _, err := canaryProvider.Up(ctx); err != nil {
			return fmt.Errorf("apply canary migrations: %w", err)
		}
	}
	return nil
}

func newMigrationProviders(db *sql.DB, migrationFiles, canaryMigrationFiles fs.FS) (*goose.Provider, *goose.Provider, error) {
	provider, err := goose.NewProvider(goose.DialectPostgres, db, migrationFiles)
	if err != nil {
		return nil, nil, fmt.Errorf("prepare public migrations: %w", err)
	}
	if canaryMigrationFiles == nil {
		return provider, nil, nil
	}
	matches, err := fs.Glob(canaryMigrationFiles, "*.sql")
	if err != nil {
		return nil, nil, fmt.Errorf("list canary migrations: %w", err)
	}
	if len(matches) == 0 {
		return provider, nil, nil
	}
	canaryStore, err := database.NewStore(database.DialectPostgres, CanaryVersionTable)
	if err != nil {
		return nil, nil, fmt.Errorf("prepare canary migration store: %w", err)
	}
	canaryProvider, err := goose.NewProvider("", db, canaryMigrationFiles, goose.WithStore(canaryStore))
	if err != nil {
		return nil, nil, fmt.Errorf("prepare canary migrations: %w", err)
	}
	return provider, canaryProvider, nil
}
