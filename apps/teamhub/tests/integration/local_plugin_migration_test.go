//go:build integration_migration_history

package integration_test

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/pressly/goose/v3"

	"github.com/simplexai-labs/linger/apps/teamhub/internal/demodata"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/platform/migrations"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/store"
)

func TestLocalPluginMigrationUpgrade(t *testing.T) {
	ctx := t.Context()
	url := newEmptyDatabase(t, "plugin_upgrade")
	db := openMigrationTestDatabase(t, url)
	dir := teamHubMigrationDirectory(t)
	provider, err := goose.NewProvider(goose.DialectPostgres, db, os.DirFS(dir))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.UpTo(ctx, 936); err != nil {
		t.Fatal(err)
	}
	if err := demodata.SeedIdentities(ctx, url); err != nil {
		t.Fatal(err)
	}
	// Seed the previous schema without running the new Computer queries against it.
	const id = "actor_acme_official"
	if _, err := db.ExecContext(ctx, `INSERT INTO local_computers(computer_id,display_name,owner_tenant_id,owner_actor_id,runtime_diagnostics) VALUES('computer_acme_alice','Existing','tenant_acme','actor_acme_alice','[{"type":"codex","status":"ready"}]')`); err != nil {
		t.Fatal(err)
	}
	const change = `UPDATE agent_registrations SET local_runtime_type='acp' WHERE actor_id=$1`
	if _, err := db.ExecContext(ctx, change, id); err == nil {
		t.Fatal("unexpected ACP support before upgrade")
	}
	if err := migrations.UpFrom(ctx, url, dir); err != nil {
		t.Fatal(err)
	}
	var preserved bool
	if err := db.QueryRowContext(ctx, `SELECT c.plugin_inventory IS NULL AND c.runtime_diagnostics->0->>'type'='codex' AND a.local_runtime_type='codex' FROM runtime_local_computers c JOIN agent_registrations a USING(computer_id) WHERE a.actor_id=$1`, id).Scan(&preserved); err != nil || !preserved {
		t.Fatalf("previous placement or Computer changed: %v", err)
	}
	if _, err := db.ExecContext(ctx, change, id); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE agent_registrations SET local_runtime_type='unregistered' WHERE actor_id=$1`, id); err == nil {
		t.Fatal("accepted invalid runtime")
	}
}

func TestLocalPluginPreviewMigrationUpgrade(t *testing.T) {
	ctx := t.Context()
	dir := teamHubMigrationDirectory(t)
	repair, err := exec.Command("bash", filepath.Join(dir, "../scripts/plugin-preview-repair.sh")).Output()
	if err != nil {
		t.Fatal(err)
	}
	for _, first := range []int{924, 925, 926, 927, 928, 929, 930, 931, 932, 933, 934, 936} {
		t.Run(fmt.Sprint(first), func(t *testing.T) {
			url := newEmptyDatabase(t, "plugin_preview")
			db := openMigrationTestDatabase(t, url)
			// Run the preview's own numbered history, including both collisions.
			files, err := filepath.Glob(filepath.Join(dir, "*.sql"))
			if err != nil {
				t.Fatal(err)
			}
			preview := fstest.MapFS{}
			for _, path := range files {
				name := filepath.Base(path)
				version, err := strconv.Atoi(name[:5])
				if err != nil {
					t.Fatal(err)
				}
				switch version {
				case 940, 937:
					// Preview builds added inventory immediately before ACP.
					start := first
					if first == 933 || first == 934 {
						start += 2
					}
					if version == 937 {
						start++
					}
					name = fmt.Sprintf("%05d%s", start, name[5:])
				case 938:
					if first != 934 && first != 936 {
						continue
					}
				case 939:
					if first == 936 {
						break
					}
					// The channel preview occupied two consecutive Goose versions.
					if first < 931 {
						continue
					}
					slot := first
					if first < 933 {
						slot += 2
					}
					preview[fmt.Sprintf("%05d_channel_preview.sql", slot)] = &fstest.MapFile{Data: []byte("-- +goose Up\nSELECT 1;\n")}
					name = fmt.Sprintf("%05d%s", slot+1, name[5:])
				default:
					if version >= first {
						continue
					}
				}
				data, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				preview[name] = &fstest.MapFile{Data: data}
			}
			provider, err := goose.NewProvider(goose.DialectPostgres, db, preview)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = provider.Up(ctx); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				if _, err = db.ExecContext(ctx, string(repair)); err != nil {
					t.Fatal(err)
				}
			}
			if err = migrations.UpFrom(ctx, url, dir); err != nil {
				t.Fatal(err)
			}
			var restored bool
			if err = db.QueryRowContext(ctx, `SELECT
				EXISTS (SELECT FROM pg_constraint WHERE conrelid='paired_phones'::regclass AND conname='paired_phones_session_requires_approval')
				AND EXISTS (SELECT FROM pg_constraint WHERE conname='voice_provider_keys_provider_check' AND pg_get_constraintdef(oid) LIKE '%openai%')
				AND EXISTS (SELECT FROM information_schema.columns WHERE table_name='web_search_settings' AND column_name='allow_provider_open')
				AND to_regclass('web_local_search_preferences') IS NOT NULL
				AND to_regclass('idx_command_replays_completed_scope_op_created_at') IS NOT NULL
				AND to_regclass('memory_source.meeting_summary_inputs') IS NOT NULL
				AND to_regclass('memory_index.tracking_item_revision_seq') IS NOT NULL
				AND EXISTS (SELECT FROM information_schema.columns WHERE table_name='proactive_pending_wakes' AND column_name='plan_item_ids')
				AND EXISTS (SELECT FROM information_schema.columns WHERE table_name='agent_local_runs' AND column_name='claim_not_before')
				AND to_regprocedure('agent_local_run_is_background_only(text)') IS NOT NULL
				AND to_regclass('im_channel_session_cleanup') IS NOT NULL
				AND to_regclass('web_site_authorizations') IS NOT NULL
				AND EXISTS (SELECT FROM information_schema.columns WHERE table_name='accounts' AND column_name='generation_language')
				AND EXISTS (SELECT FROM information_schema.columns WHERE table_name='personal_profile_revisions' AND column_name='language')
				AND EXISTS (SELECT FROM information_schema.columns WHERE table_name='runtime_local_computers' AND column_name='plugin_inventory')
				AND EXISTS (SELECT FROM pg_constraint WHERE conname='agent_registrations_placement_check' AND pg_get_constraintdef(oid) LIKE '%acp%')`).Scan(&restored); err != nil || !restored {
				t.Fatalf("incomplete upgrade: %v", err)
			}
		})
	}
}

func TestChannelPluginMigrationUpgrade(t *testing.T) {
	ctx := t.Context()
	url := newEmptyDatabase(t, "channel_upgrade")
	db := openMigrationTestDatabase(t, url)
	provider, err := goose.NewProvider(goose.DialectPostgres, db, os.DirFS(teamHubMigrationDirectory(t)))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = provider.UpTo(ctx, 938); err != nil {
		t.Fatal(err)
	}
	if err = demodata.SeedIdentities(ctx, url); err != nil {
		t.Fatal(err)
	}
	const insert = `INSERT INTO im_channel_bindings(id,tenant_id,account_id,human_actor_id,provider,sealed_credentials,outbound_room_seq) SELECT $1,tenant_id,account_id,id,$1,'test',37 FROM actors WHERE id='actor_acme_alice'`
	for i, id := range []string{"wechat", "plugin.example.chat", "example"} {
		if i == 1 {
			if _, err = provider.UpTo(ctx, 939); err != nil {
				t.Fatal(err)
			}
		}
		if _, err = db.ExecContext(ctx, insert, id); err != nil {
			t.Fatal(err)
		}
	}
	var n int
	if err = db.QueryRowContext(ctx, `SELECT count(*) FROM im_channel_bindings WHERE sealed_credentials='test' AND outbound_room_seq=37`).Scan(&n); err != nil || n != 3 {
		t.Fatalf("expected preserved bindings: %d, %v", n, err)
	}
	for _, bad := range []string{"imessage", "plugin.bad.", "Bad provider"} {
		if _, err = db.ExecContext(ctx, insert, bad); err == nil {
			t.Fatalf("invalid identifier accepted: %s", bad)
		}
	}
	if _, err := provider.Down(ctx); err == nil {
		t.Fatal("rollback would orphan a registered channel")
	}
	if _, err = db.ExecContext(ctx, `DELETE FROM im_channel_bindings WHERE id IN ('example','plugin.example.chat')`); err != nil {
		t.Fatal(err)
	}
	if _, err := provider.Down(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := provider.UpTo(ctx, 939); err != nil {
		t.Fatal(err)
	}
}

func TestChannelSessionLifecycle(t *testing.T) {
	ctx := t.Context()
	url := newEmptyDatabase(t, "channel_sessions")
	providerDB := openMigrationTestDatabase(t, url)
	history, err := goose.NewProvider(goose.DialectPostgres, providerDB, os.DirFS(teamHubMigrationDirectory(t)))
	if err != nil {
		t.Fatal(err)
	}
	// Exercise channel rollback before the forward-only inventory migration.
	if _, err := history.UpTo(ctx, 939); err != nil {
		t.Fatal(err)
	}
	if err := demodata.SeedIdentities(ctx, url); err != nil {
		t.Fatal(err)
	}
	db, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(ctx)
	q := store.New(db)
	var account string
	if err := db.QueryRow(ctx, "SELECT account_id FROM actors WHERE id='actor_acme_alice'").Scan(&account); err != nil {
		t.Fatal(err)
	}
	const tenant, actor, provider = "tenant_acme", "actor_acme_alice", "plugin.example.chat"
	if _, err := db.Exec(ctx, "INSERT INTO local_computers(computer_id,display_name,owner_tenant_id,owner_actor_id) VALUES('pc','Test',$1,$2)", tenant, actor); err != nil {
		t.Fatal(err)
	}
	if count, err := q.BeginIMChannelPairing(ctx, store.BeginIMChannelPairingParams{TenantID: tenant, HumanActorID: actor, Provider: provider, ID: "bad", AccountID: account, ConfigJson: []byte("{}")}); err != nil || count != 0 {
		t.Fatal("reserved unknown computer", count, err)
	}
	start := func(id string) {
		t.Helper()
		if count, err := q.BeginIMChannelPairing(ctx, store.BeginIMChannelPairingParams{TenantID: tenant, HumanActorID: actor, Provider: provider, ID: id, AccountID: account, SealedCredentials: []byte(id), ConfigJson: []byte(`{"computer_id":"pc","fingerprint":"fp"}`), TtlSeconds: 600}); err != nil || count != 1 {
			t.Fatal(err)
		}
	}
	confirm := func(id string, want error) {
		t.Helper()
		_, err := q.UpsertIMChannelBinding(ctx, store.UpsertIMChannelBindingParams{
			ID: id, TenantID: tenant, HumanActorID: actor, AccountID: account, Provider: provider,
			SealedCredentials: []byte(id),
			ConfigJson:        []byte(`{"computer_id":"pc","fingerprint":"fp","remote_user_id":"peer"}`),
		})
		if !errors.Is(err, want) {
			t.Fatalf("confirm %s: %v, want %v", id, err, want)
		}
	}
	cleanup := func(id string) {
		t.Helper()
		all, err := q.ListEnabledIMChannelBindings(ctx)
		var rows []store.ListEnabledIMChannelBindingsRow
		for _, row := range all {
			if row.CleanupPending {
				rows = append(rows, row)
			}
		}
		if err != nil || id == "" && len(rows) != 0 || id != "" && (len(rows) != 1 || rows[0].ID != id || string(rows[0].SealedCredentials) != id) {
			t.Fatalf("cleanup for %q: %v (%d)", id, err, len(rows))
		}
	}
	expire := func(id string) {
		t.Helper()
		if _, err := db.Exec(ctx, "UPDATE im_channel_session_cleanup SET config_json = config_json || jsonb_build_object('pairing_deadline', now() - interval '1 second') WHERE id=$1", id); err != nil {
			t.Fatal(err)
		}
	}
	// Hold the existing binding at the point a pause or disconnect has locked
	// it. A concurrent confirmation must wait here before claiming its pairing.
	for _, action := range []string{"pause", "disconnect"} {
		t.Run(action, func(t *testing.T) {
			current, pending := action+"-old", action+"-new"
			start(current)
			confirm(current, nil)
			start(pending)
			other, err := pgx.Connect(ctx, url)
			if err != nil {
				t.Fatal(err)
			}
			defer other.Close(ctx)
			pid := other.PgConn().PID()
			tx, err := db.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = tx.Exec(ctx, "SELECT id FROM im_channel_bindings WHERE id=$1 FOR UPDATE", current); err != nil {
				t.Fatal(err)
			}
			finished := make(chan error, 1)
			go func() {
				_, err := store.New(other).UpsertIMChannelBinding(ctx, store.UpsertIMChannelBindingParams{
					ID: pending, TenantID: tenant, HumanActorID: actor, AccountID: account, Provider: provider,
					SealedCredentials: []byte(pending), ConfigJson: []byte(`{"computer_id":"pc","fingerprint":"fp"}`),
				})
				finished <- err
				close(finished)
			}()
			defer func() { _ = tx.Rollback(ctx); <-finished }()
			for deadline := time.Now().Add(5 * time.Second); ; {
				var waiting bool
				if err := tx.QueryRow(ctx, "SELECT pg_backend_pid() = ANY(pg_blocking_pids($1))", pid).Scan(&waiting); err != nil {
					t.Fatal(err)
				}
				if waiting {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("confirmation did not reach the binding lock")
				}
				time.Sleep(time.Millisecond)
			}
			if action == "pause" {
				_, err = store.New(tx).SetIMChannelBindingEnabled(ctx, store.SetIMChannelBindingEnabledParams{TenantID: tenant, HumanActorID: actor, Provider: provider, ExpectedID: current, Enabled: false})
			} else {
				_, err = store.New(tx).DeleteIMChannelBinding(ctx, store.DeleteIMChannelBindingParams{TenantID: tenant, HumanActorID: actor, Provider: provider})
			}
			if err != nil {
				t.Fatal(err)
			}
			if err = tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if err = <-finished; !errors.Is(err, pgx.ErrNoRows) {
				t.Fatalf("confirmation should lose its claim without a deadlock: %v", err)
			}
			if action == "pause" {
				if _, err := q.DeleteIMChannelBinding(ctx, store.DeleteIMChannelBindingParams{TenantID: tenant, HumanActorID: actor, Provider: provider}); err != nil {
					t.Fatal(err)
				}
			}
			for _, id := range []string{current, pending} {
				if err = q.CompleteIMChannelSessionCleanup(ctx, id); err != nil {
					t.Fatal(err)
				}
			}
		})
		if t.Failed() {
			return
		}
	}
	start("aborted")
	cleanup("")
	expire("aborted")
	confirm("aborted", pgx.ErrNoRows)
	cleanup("aborted")
	confirm("aborted", pgx.ErrNoRows)
	if err := q.CompleteIMChannelSessionCleanup(ctx, "aborted"); err != nil {
		t.Fatal(err)
	}
	start("older")
	if err := q.MarkIMChannelPairingStarted(ctx, "older"); err != nil {
		t.Fatal(err)
	}
	cleanup("")
	start("newer")
	if count, err := q.DeleteIMChannelBinding(ctx, store.DeleteIMChannelBindingParams{TenantID: tenant, HumanActorID: actor, Provider: provider}); err != nil || count != 0 {
		t.Fatal("missing binding", count, err)
	}
	cleanup("older")
	confirm("older", pgx.ErrNoRows)
	confirm("newer", nil)
	cleanup("older")
	if err := q.CompleteIMChannelSessionCleanup(ctx, "older"); err != nil {
		t.Fatal(err)
	}
	confirm("older", pgx.ErrNoRows)
	confirm("newer", pgx.ErrNoRows)
	if _, err := q.SetIMChannelBindingEnabled(ctx, store.SetIMChannelBindingEnabledParams{TenantID: tenant, HumanActorID: actor, Provider: provider, ExpectedID: "newer", Enabled: false}); err != nil {
		t.Fatal(err)
	}
	cleanup("")
	// An in-flight re-enable must serialize with removal even when the
	// paused binding would otherwise be invisible to the removal update.
	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := store.New(tx).SetIMChannelBindingEnabled(ctx, store.SetIMChannelBindingEnabledParams{TenantID: tenant, HumanActorID: actor, Provider: provider, ExpectedID: "newer", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	var locked *pgconn.PgError
	if _, err := providerDB.ExecContext(ctx, "SELECT 1 FROM local_computers WHERE computer_id='pc' FOR NO KEY UPDATE NOWAIT"); !errors.As(err, &locked) || locked.Code != "55P03" {
		t.Fatal("removal could race re-enable", err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	start("third")
	if _, err := q.SetIMChannelBindingEnabled(ctx, store.SetIMChannelBindingEnabledParams{TenantID: tenant, HumanActorID: actor, Provider: provider, ExpectedID: "stale", Enabled: true}); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatal("stale toggle", err)
	}
	confirm("third", nil)
	cleanup("newer")
	for range 2 {
		if err := q.CompleteIMChannelSessionCleanup(ctx, "newer"); err != nil {
			t.Fatal(err)
		}
	}
	start("late")
	if _, err := q.DeleteIMChannelBinding(ctx, store.DeleteIMChannelBindingParams{TenantID: tenant, HumanActorID: actor, Provider: provider}); err != nil {
		t.Fatal(err)
	}
	confirm("late", pgx.ErrNoRows)
	cleanup("third")
	if err := q.CompleteIMChannelSessionCleanup(ctx, "third"); err != nil {
		t.Fatal(err)
	}
	expire("late")
	cleanup("late")

	if _, err := history.DownTo(ctx, 938); err != nil {
		t.Fatal(err)
	}
	if _, err := history.Down(ctx); err == nil {
		t.Fatal("rollback discarded pending session cleanup")
	}
	cleanup("late")
	if err := q.CompleteIMChannelSessionCleanup(ctx, "late"); err != nil {
		t.Fatal(err)
	}
	if _, err := history.Down(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := history.Up(ctx); err != nil {
		t.Fatal(err)
	}
	cleanup("")
	start("active")
	confirm("active", nil)
	start("pending")
	if _, err := q.RemoveAgentRuntimeLocalComputer(ctx, "pc"); err != nil {
		t.Fatal(err)
	}
	if err := q.RetireComputerChannels(ctx, "pc"); err != nil {
		t.Fatal(err)
	}
	confirm("pending", pgx.ErrNoRows)
	cleanup("")
	row, err := q.GetIMChannelBindingForActor(ctx, store.GetIMChannelBindingForActorParams{TenantID: tenant, HumanActorID: actor, Provider: provider})
	if err != nil || row.Enabled || row.RuntimeStatus != "disconnected" {
		t.Fatal("binding still active", err)
	}
	if _, err := q.SetIMChannelBindingEnabled(ctx, store.SetIMChannelBindingEnabledParams{TenantID: tenant, HumanActorID: actor, Provider: provider, ExpectedID: "active", Enabled: true}); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatal("re-enabled removed Computer", err)
	}
}
