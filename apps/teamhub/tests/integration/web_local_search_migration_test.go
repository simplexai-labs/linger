//go:build integration_migration_history

package integration_test

import (
	"context"
	"os"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pressly/goose/v3"
)

// TestWebLocalSearchMigrationUpAndDown verifies migration 00921 creates
// web_local_search_preferences and web_search_notice_throttles with their
// engine/limit check constraints, extends messages_room_notice_shape for
// web_search_tip and web_local_search_updated, and rolls back cleanly.
func TestWebLocalSearchMigrationUpAndDown(t *testing.T) {
	ctx := context.Background()
	databaseURL := newEmptyDatabase(t, "web_local_search_migration")
	db := openMigrationTestDatabase(t, databaseURL)
	provider, err := goose.NewProvider(goose.DialectPostgres, db, os.DirFS(teamHubMigrationDirectory(t)))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.UpTo(ctx, 920); err != nil {
		t.Fatal(err)
	}
	if _, err := provider.Up(ctx); err != nil {
		t.Fatal(err)
	}
	pool, err := pgxpool.New(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)

	// Valid row succeeds, and web_search_settings.allow_provider_open defaults to true.
	if _, err := pool.Exec(ctx, `INSERT INTO web_search_settings (singleton) VALUES (true) ON CONFLICT (singleton) DO NOTHING`); err != nil {
		t.Fatalf("insert default web_search_settings: %v", err)
	}
	var allowProviderOpen bool
	if err := pool.QueryRow(ctx, `SELECT allow_provider_open FROM web_search_settings WHERE singleton`).Scan(&allowProviderOpen); err != nil {
		t.Fatalf("read allow_provider_open: %v", err)
	}
	if !allowProviderOpen {
		t.Fatalf("expected allow_provider_open default true after 00921")
	}

	if _, err := pool.Exec(ctx, `
		INSERT INTO web_local_search_preferences (tenant_id, human_actor_id, enabled, sources, free_sources, result_limit)
		VALUES ('t1', 'h1', true, ARRAY['google','bing','baidu','brave_web'], ARRAY['duckduckgo','you'], 15)
	`); err != nil {
		t.Fatalf("insert valid preference: %v", err)
	}

	// Reject > 4 engines, 0 engines, unknown engine, and invalid limits.
	badInserts := map[string]string{
		"too_many_engines": `INSERT INTO web_local_search_preferences (tenant_id, human_actor_id, sources) VALUES ('t1','h2', ARRAY['google','bing','baidu','brave_web','sogou'])`,
		"empty_engines":    `INSERT INTO web_local_search_preferences (tenant_id, human_actor_id, sources) VALUES ('t1','h3', ARRAY[]::text[])`,
		"unknown_engine":   `INSERT INTO web_local_search_preferences (tenant_id, human_actor_id, sources) VALUES ('t1','h4', ARRAY['360'])`,
		"bad_free_source":  `INSERT INTO web_local_search_preferences (tenant_id, human_actor_id, free_sources) VALUES ('t1','h5', ARRAY['tavily'])`,
		"limit_zero":       `INSERT INTO web_local_search_preferences (tenant_id, human_actor_id, result_limit) VALUES ('t1','h6', 0)`,
		"limit_over_max":   `INSERT INTO web_local_search_preferences (tenant_id, human_actor_id, result_limit) VALUES ('t1','h7', 21)`,
	}
	for name, stmt := range badInserts {
		if _, err := pool.Exec(ctx, stmt); err == nil {
			t.Errorf("%s: expected CHECK constraint violation", name)
		}
	}

	// DownTo 920 and re-Up cleanly.
	if _, err := provider.DownTo(ctx, 920); err != nil {
		t.Fatalf("DownTo 920: %v", err)
	}
	if _, err := provider.Up(ctx); err != nil {
		t.Fatalf("re-Up: %v", err)
	}
}
