//go:build integration_migration_history

package integration_test

import (
	"database/sql"
	"os"
	"testing"

	"github.com/pressly/goose/v3"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/platform/migrations"
)

// TestCanary025UpgradeRepairsMigration00922And00923 verifies that databases
// upgraded from 0.2.5-canary.1 or 0.2.5-canary.2 (which recorded
// mobile_relay_settings under version 00922 before main assigned 00922 to the
// music avatar migration and 00923 to mobile_relay_settings) migrate cleanly
// to the latest version, keep existing mobile_relay_settings state intact, and
// migrate retired animal avatars without overwriting music or custom avatars.
func TestCanary025UpgradeRepairsMigration00922And00923(t *testing.T) {
	t.Run("canary 0.2.5-canary.1/2 upgrade", func(t *testing.T) {
		ctx := t.Context()
		databaseURL := newEmptyDatabase(t, "canary_025_repair")
		db := openMigrationTestDatabase(t, databaseURL)
		directory := teamHubMigrationDirectory(t)
		provider, err := goose.NewProvider(goose.DialectPostgres, db, os.DirFS(directory))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := provider.UpTo(ctx, 921); err != nil {
			t.Fatal(err)
		}

		// Simulate 0.2.5-canary.1 / 0.2.5-canary.2 applying mobile_relay_settings
		// under version 922 and persisting a non-default disabled setting.
		if _, err := db.ExecContext(ctx, `
			CREATE TABLE mobile_relay_settings (
				singleton boolean PRIMARY KEY DEFAULT true CONSTRAINT mobile_relay_settings_singleton_check CHECK (singleton),
				enabled boolean NOT NULL DEFAULT true,
				updated_at timestamptz NOT NULL DEFAULT now()
			);
			INSERT INTO mobile_relay_settings (singleton, enabled) VALUES (true, false);
			INSERT INTO goose_db_version (version_id, is_applied) VALUES (922, true);
		`); err != nil {
			t.Fatalf("simulate canary 00922 mobile_relay_settings: %v", err)
		}

		if _, err := db.ExecContext(ctx, `
			INSERT INTO actors(id, tenant_id, kind, display_name, handle) VALUES
				('actor_canary_sponsor', 'tenant_canary_025', 'human', 'Sponsor', NULL),
				('actor_canary_panther', 'tenant_canary_025', 'agent', 'Retired Panther', 'canary_panther'),
				('actor_canary_fox', 'tenant_canary_025', 'agent', 'Retired Fox', 'canary_fox'),
				('actor_canary_frog', 'tenant_canary_025', 'agent', 'Bare Frog', 'canary_frog'),
				('actor_canary_music', 'tenant_canary_025', 'agent', 'Custom Music', 'canary_music'),
				('actor_canary_image', 'tenant_canary_025', 'agent', 'Custom Image', 'canary_image'),
				('actor_canary_null', 'tenant_canary_025', 'agent', 'Unset Avatar', 'canary_null');
			INSERT INTO agent_registrations(
				actor_id, tenant_id, agent_management_id, status, description, instructions,
				runtime_model, created_by_actor_id, visibility_scope, agent_type,
				computer_id, local_runtime_type, workspace_grant_id, avatar_key
			) VALUES
				('actor_canary_panther', 'tenant_canary_025', 'mgmt_canary_panther', 'active', '', 'Assist the team', 'openai/gpt-5.4', 'actor_canary_sponsor', 'workspace', 'general', 'computer_fixture', 'codex', 'grant_files', 'figure:panther:698470'),
				('actor_canary_fox', 'tenant_canary_025', 'mgmt_canary_fox', 'active', '', 'Assist the team', 'openai/gpt-5.4', 'actor_canary_sponsor', 'workspace', 'general', 'computer_fixture', 'codex', 'grant_files', 'figure:fox:112233'),
				('actor_canary_frog', 'tenant_canary_025', 'mgmt_canary_frog', 'active', '', 'Assist the team', 'openai/gpt-5.4', 'actor_canary_sponsor', 'workspace', 'general', 'computer_fixture', 'codex', 'grant_files', 'figure:frog'),
				('actor_canary_music', 'tenant_canary_025', 'mgmt_canary_music', 'active', '', 'Assist the team', 'openai/gpt-5.4', 'actor_canary_sponsor', 'workspace', 'general', 'computer_fixture', 'codex', 'grant_files', 'figure:band_04:112233'),
				('actor_canary_image', 'tenant_canary_025', 'mgmt_canary_image', 'active', '', 'Assist the team', 'openai/gpt-5.4', 'actor_canary_sponsor', 'workspace', 'general', 'computer_fixture', 'codex', 'grant_files', 'image:FFFFFF'),
				('actor_canary_null', 'tenant_canary_025', 'mgmt_canary_null', 'active', '', 'Assist the team', 'openai/gpt-5.4', 'actor_canary_sponsor', 'workspace', 'general', 'computer_fixture', 'codex', 'grant_files', NULL);
		`); err != nil {
			t.Fatalf("seed agents: %v", err)
		}

		if err := migrations.Up(ctx, databaseURL); err != nil {
			t.Fatalf("upgrade canary database to latest migration: %v", err)
		}

		version, err := goose.GetDBVersionContext(ctx, db)
		if err != nil {
			t.Fatalf("read database version: %v", err)
		}
		if version < 924 {
			t.Fatalf("database version = %d, want >= 924", version)
		}

		var relayEnabled bool
		if err := db.QueryRowContext(ctx, `SELECT enabled FROM mobile_relay_settings WHERE singleton`).Scan(&relayEnabled); err != nil {
			t.Fatalf("read mobile_relay_settings: %v", err)
		}
		if relayEnabled {
			t.Fatalf("mobile_relay_settings.enabled = true, want preserved false")
		}

		want := map[string]string{
			"actor_canary_panther": "figure:band_04:698470",
			"actor_canary_fox":     "figure:beat_27:698470",
			"actor_canary_frog":    "figure:note_04:698470",
			"actor_canary_music":   "figure:band_04:112233",
			"actor_canary_image":   "image:FFFFFF",
			"actor_canary_null":    "",
		}
		assertTenantAvatarKeys(t, db, "tenant_canary_025", want)
	})

	t.Run("standard main database upgrade is idempotent", func(t *testing.T) {
		ctx := t.Context()
		databaseURL := newEmptyDatabase(t, "canary_025_main")
		db := openMigrationTestDatabase(t, databaseURL)
		directory := teamHubMigrationDirectory(t)
		provider, err := goose.NewProvider(goose.DialectPostgres, db, os.DirFS(directory))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := provider.UpTo(ctx, 923); err != nil {
			t.Fatal(err)
		}

		if _, err := db.ExecContext(ctx, `
			INSERT INTO mobile_relay_settings (singleton, enabled) VALUES (true, false);
			INSERT INTO actors(id, tenant_id, kind, display_name, handle) VALUES
				('actor_main_sponsor', 'tenant_main_025', 'human', 'Sponsor', NULL),
				('actor_main_music', 'tenant_main_025', 'agent', 'Custom Music', 'main_music'),
				('actor_main_default', 'tenant_main_025', 'agent', 'Default Music', 'main_default'),
				('actor_main_image', 'tenant_main_025', 'agent', 'Custom Image', 'main_image'),
				('actor_main_null', 'tenant_main_025', 'agent', 'Unset Avatar', 'main_null');
			INSERT INTO agent_registrations(
				actor_id, tenant_id, agent_management_id, status, description, instructions,
				runtime_model, created_by_actor_id, visibility_scope, agent_type,
				computer_id, local_runtime_type, workspace_grant_id, avatar_key
			) VALUES
				('actor_main_music', 'tenant_main_025', 'mgmt_main_music', 'active', '', 'Assist the team', 'openai/gpt-5.4', 'actor_main_sponsor', 'workspace', 'general', 'computer_fixture', 'codex', 'grant_files', 'figure:band_04:112233'),
				('actor_main_default', 'tenant_main_025', 'mgmt_main_default', 'active', '', 'Assist the team', 'openai/gpt-5.4', 'actor_main_sponsor', 'workspace', 'general', 'computer_fixture', 'codex', 'grant_files', 'figure:note_02:C5AFDC'),
				('actor_main_image', 'tenant_main_025', 'mgmt_main_image', 'active', '', 'Assist the team', 'openai/gpt-5.4', 'actor_main_sponsor', 'workspace', 'general', 'computer_fixture', 'codex', 'grant_files', 'image:FFFFFF'),
				('actor_main_null', 'tenant_main_025', 'mgmt_main_null', 'active', '', 'Assist the team', 'openai/gpt-5.4', 'actor_main_sponsor', 'workspace', 'general', 'computer_fixture', 'codex', 'grant_files', NULL);
		`); err != nil {
			t.Fatalf("seed main database: %v", err)
		}

		if err := migrations.Up(ctx, databaseURL); err != nil {
			t.Fatalf("upgrade main database to latest migration: %v", err)
		}

		var relayEnabled bool
		if err := db.QueryRowContext(ctx, `SELECT enabled FROM mobile_relay_settings WHERE singleton`).Scan(&relayEnabled); err != nil {
			t.Fatalf("read mobile_relay_settings: %v", err)
		}
		if relayEnabled {
			t.Fatalf("mobile_relay_settings.enabled = true, want preserved false")
		}

		want := map[string]string{
			"actor_main_music":   "figure:band_04:112233",
			"actor_main_default": "figure:note_02:C5AFDC",
			"actor_main_image":   "image:FFFFFF",
			"actor_main_null":    "",
		}
		assertTenantAvatarKeys(t, db, "tenant_main_025", want)
	})
}

func assertTenantAvatarKeys(t *testing.T, db *sql.DB, tenantID string, want map[string]string) {
	t.Helper()
	rows, err := db.QueryContext(t.Context(), `
		SELECT actor_id, coalesce(avatar_key, '')
		FROM agent_registrations
		WHERE tenant_id = $1
		ORDER BY actor_id
	`, tenantID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()

	got := make(map[string]string, len(want))
	for rows.Next() {
		var actorID, avatarKey string
		if err := rows.Scan(&actorID, &avatarKey); err != nil {
			t.Fatal(err)
		}
		got[actorID] = avatarKey
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(got) != len(want) {
		t.Fatalf("tenant %s has %d agent rows, want %d", tenantID, len(got), len(want))
	}
	for actorID, wantKey := range want {
		if got[actorID] != wantKey {
			t.Errorf("%s avatar_key = %q, want %q", actorID, got[actorID], wantKey)
		}
	}
}
