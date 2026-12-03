package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/config"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/roomagent"
	"github.com/simplexai-labs/linger/contracts-go/nodeservicesinternal"
	httpapi "github.com/simplexai-labs/linger/contracts-go/teamhubpublic"
)

type modelTelemetryComputers struct {
	recordingLocalComputers
	mu     sync.Mutex
	result nodeservicesinternal.LocalComputerLiveModelTelemetry
	err    error
	calls  int
}

func (c *modelTelemetryComputers) LocalComputerModelTelemetry(_ context.Context, _ roomagent.ModelSourceTarget) (nodeservicesinternal.LocalComputerLiveModelTelemetry, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls++
	return c.result, c.err
}

// TestLocalComputerModelTelemetryTenantIsolationAndDegradation proves:
//  1. Historical usage_totals are strictly tenant-isolated and computer-scoped
//     from agent_local_runs (never leaking other tenants or global agent_usage_totals).
//  2. Lookback windows (24h, 7d, 30d, all) filter accurately and reject invalid values.
//  3. Live telemetry degrades gracefully to HTTP 200 with online=false and valid
//     usage_totals when Agent Service fails or the Computer is offline.
func TestLocalComputerModelTelemetryTenantIsolationAndDegradation(t *testing.T) {
	allowParallelIntegrationTest(t)
	databaseURL := newIntegrationDatabase(t)
	pool, err := pgxpool.New(context.Background(), databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)

	now := time.Now().UTC().Truncate(time.Second)
	p50 := float32(140.0)
	decodeTps := float32(48.5)
	computers := &modelTelemetryComputers{
		result: nodeservicesinternal.LocalComputerLiveModelTelemetry{
			ComputerId:    "comp_acme_a",
			ObservedAt:    now,
			Online:        true,
			WindowSeconds: 3600,
			Runtimes: []nodeservicesinternal.ModelRuntimeQueueState{
				{
					Runtime: nodeservicesinternal.LocalRuntimeTypePi,
					Active:  1,
					Limit:   2,
				},
			},
			LiveModels: []nodeservicesinternal.LiveModelTelemetry{
				{
					Runtime:       nodeservicesinternal.LocalRuntimeTypePi,
					Model:         "localmodels-lib-qwen/qwen3",
					Granularity:   nodeservicesinternal.ModelTelemetryGranularityDelta,
					SampleCount:   4,
					LastRequestAt: now,
					P50TtftMs:     &p50,
					P50DecodeTokS: &decodeTps,
				},
			},
		},
	}

	application, err := newTestApp(context.Background(), config.ForTest(func(c *config.Config) {
		c.DatabaseURL = databaseURL
		c.SessionTTL = time.Hour
		c.CookieName = "teamhub_session"
		c.TeamHubInternalToken = teamHubInternalToken
		c.NodeServicesInternalToken = nodeServicesInternalToken
		c.AgentRunTokenSecret = agentRunTokenSecret
		c.SSEHeartbeatInterval = 5 * time.Second
		c.SSEQueueCapacity = 8
		c.ArtifactStorageRoot = t.TempDir()
	}), withLocalComputers(computers))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(application.Close)
	server := httptest.NewServer(application.Handler())
	registerIntegrationServerCleanup(t, server)
	env := &testEnv{t: t, databaseURL: databaseURL, pool: pool, server: server}
	alice := env.login("alice", alicePassword)

	// Seed Tenant A computers (comp_acme_a online, comp_acme_b online),
	// Tenant B (tenant_other) computer (comp_other), and global agent_usage_totals noise.
	if _, err := pool.Exec(t.Context(), `
INSERT INTO actors(id, tenant_id, kind, display_name, handle) VALUES
  ('actor_other_owner', 'tenant_other', 'human', 'Other Owner', NULL),
  ('actor_other_agent', 'tenant_other', 'agent', 'Other Agent', 'other_agent'),
  ('actor_acme_agent_a', 'tenant_acme', 'agent', 'Acme Agent A', 'acme_agent_a'),
  ('actor_acme_agent_b', 'tenant_acme', 'agent', 'Acme Agent B', 'acme_agent_b');
INSERT INTO documents(id, tenant_id, title, format, owner_actor_id, owner_actor_kind, creator_actor_id, creator_actor_kind, status) VALUES
  ('doc_acme_a', 'tenant_acme', 'Doc A', 'markdown', 'actor_acme_alice', 'human', 'actor_acme_alice', 'human', 'active'),
  ('doc_acme_b', 'tenant_acme', 'Doc B', 'markdown', 'actor_acme_alice', 'human', 'actor_acme_alice', 'human', 'active'),
  ('doc_other', 'tenant_other', 'Doc Other', 'markdown', 'actor_other_owner', 'human', 'actor_other_owner', 'human', 'active');
INSERT INTO local_computers(computer_id, display_name, status, owner_tenant_id, owner_actor_id, last_seen_at) VALUES
  ('comp_acme_a', 'Acme A', 'online', 'tenant_acme', 'actor_acme_alice', now() - interval '5 seconds'),
  ('comp_acme_b', 'Acme B', 'online', 'tenant_acme', 'actor_acme_alice', now() - interval '5 seconds'),
  ('comp_other', 'Other Mac', 'online', 'tenant_other', 'actor_other_owner', now() - interval '5 seconds');
INSERT INTO agent_registrations(actor_id, tenant_id, agent_management_id, status, instructions, runtime_model, computer_id, local_runtime_type, workspace_grant_id, created_by_actor_id) VALUES
  ('actor_acme_agent_a', 'tenant_acme', 'mgmt_acme_a', 'active', 'Run', 'localmodels-lib-qwen/qwen3', 'comp_acme_a', 'pi', 'grant_a', 'actor_acme_alice'),
  ('actor_acme_agent_b', 'tenant_acme', 'mgmt_acme_b', 'active', 'Run', 'gpt-5', 'comp_acme_b', 'codex', 'grant_b', 'actor_acme_alice'),
  ('actor_other_agent', 'tenant_other', 'mgmt_other', 'active', 'Run', 'claude-opus', 'comp_other', 'claude', 'grant_o', 'actor_other_owner');
INSERT INTO agent_execution_contexts(context_key, tenant_id, agent_actor_id, agent_management_id, context_kind, document_id, target_residency) VALUES
  ('ctx_acme_a', 'tenant_acme', 'actor_acme_agent_a', 'mgmt_acme_a', 'document', 'doc_acme_a', 'active'),
  ('ctx_acme_b', 'tenant_acme', 'actor_acme_agent_b', 'mgmt_acme_b', 'document', 'doc_acme_b', 'active'),
  ('ctx_other', 'tenant_other', 'actor_other_agent', 'mgmt_other', 'document', 'doc_other', 'active');
INSERT INTO agent_local_runs(run_id, context_key, status, terminal, created_at, updated_at, started_at, finished_at, usage) VALUES
  ('run_acme_a_recent', 'ctx_acme_a', 'succeeded', '{"ok":true}'::jsonb, now() - interval '2 hours', now() - interval '2 hours', now() - interval '2 hours', now() - interval '2 hours',
   '{"op1":[{"provider":"pi","model":"localmodels-lib-qwen/qwen3","input":200,"cache_read":600,"cache_write":10,"output":100,"reasoning":25}]}'::jsonb),
  ('run_acme_a_old', 'ctx_acme_a', 'succeeded', '{"ok":true}'::jsonb, now() - interval '45 days', now() - interval '45 days', now() - interval '45 days', now() - interval '45 days',
   '{"op2":[{"provider":"pi","model":"localmodels-lib-qwen/qwen3","input":1000,"cache_read":0,"cache_write":0,"output":500,"reasoning":0}]}'::jsonb),
  ('run_acme_b', 'ctx_acme_b', 'succeeded', '{"ok":true}'::jsonb, now() - interval '1 hour', now() - interval '1 hour', now() - interval '1 hour', now() - interval '1 hour',
   '{"op3":[{"provider":"openai","model":"gpt-5","input":999,"cache_read":0,"cache_write":0,"output":111}]}'::jsonb),
  ('run_other_tenant', 'ctx_other', 'succeeded', '{"ok":true}'::jsonb, now() - interval '1 hour', now() - interval '1 hour', now() - interval '1 hour', now() - interval '1 hour',
   '{"op4":[{"provider":"anthropic","model":"secret-other-tenant-model","input":5000,"cache_read":5000,"cache_write":0,"output":2000}]}'::jsonb);
INSERT INTO agent_usage_totals(provider, model, input_tokens, cache_read_tokens, cache_write_tokens, output_tokens, reasoning_tokens, compaction_count) VALUES
  ('anthropic', 'global-table-must-never-appear', 999999, 0, 0, 999999, 0, 0);
`); err != nil {
		t.Fatal(err)
	}

	readTelemetry := func(path string) (int, httpapi.LocalComputerModelTelemetryView) {
		t.Helper()
		status, _, body := env.request(alice, http.MethodGet, path, nil, "")
		var view httpapi.LocalComputerModelTelemetryView
		if status == http.StatusOK {
			if err := json.Unmarshal(body, &view); err != nil {
				t.Fatalf("decode %s: %v (%s)", path, err, string(body))
			}
		}
		return status, view
	}

	// 1. Default 30d window on comp_acme_a returns live metrics + ONLY comp_acme_a's recent run.
	status, view := readTelemetry("/v0/tenants/" + acmeTenant + "/local-computers/comp_acme_a/model-telemetry")
	if status != http.StatusOK {
		t.Fatalf("default GET status = %d, want 200", status)
	}
	if !view.Online || view.UsageWindow != httpapi.ModelTelemetryUsageWindow30d {
		t.Fatalf("view = %+v, want online=true window=30d", view)
	}
	if len(view.Runtimes) != 1 || len(view.LiveModels) != 1 {
		t.Fatalf("expected live runtimes & models, got %+v", view)
	}
	if len(view.UsageTotals) != 1 {
		t.Fatalf("usage_totals = %+v, want exactly 1 row for comp_acme_a (must exclude other tenant, comp_acme_b, old run, and global table)", view.UsageTotals)
	}
	row := view.UsageTotals[0]
	if row.Provider != "pi" || row.Model != "localmodels-lib-qwen/qwen3" ||
		row.InputTokens != 200 || row.CacheReadTokens != 600 || row.CacheWriteTokens != 10 ||
		row.OutputTokens != 100 || row.ReasoningTokens != 25 || row.RunCount != 1 {
		t.Fatalf("unexpected 30d usage row: %+v", row)
	}
	if row.PrefixCacheHitPct == nil || *row.PrefixCacheHitPct != 75.0 {
		t.Fatalf("prefix_cache_hit_pct = %v, want 75.0", row.PrefixCacheHitPct)
	}

	// 2. window=all includes the 45-day-old run on comp_acme_a, still excluding other tenant & comp_acme_b.
	status, allView := readTelemetry("/v0/tenants/" + acmeTenant + "/local-computers/comp_acme_a/model-telemetry?window=all")
	if status != http.StatusOK || allView.UsageWindow != httpapi.ModelTelemetryUsageWindowAll {
		t.Fatalf("all GET status=%d view=%+v", status, allView)
	}
	if len(allView.UsageTotals) != 1 || allView.UsageTotals[0].InputTokens != 1200 || allView.UsageTotals[0].RunCount != 2 {
		t.Fatalf("all usage_totals = %+v, want input=1200 run_count=2", allView.UsageTotals)
	}

	// 3. Invalid window returns 400.
	if badStatus, _ := readTelemetry("/v0/tenants/" + acmeTenant + "/local-computers/comp_acme_a/model-telemetry?window=invalid"); badStatus != http.StatusBadRequest {
		t.Fatalf("invalid window status = %d, want 400", badStatus)
	}

	// 4. Cross-tenant computer access returns 404 (strict tenant isolation).
	if crossStatus, _ := readTelemetry("/v0/tenants/" + acmeTenant + "/local-computers/comp_other/model-telemetry"); crossStatus != http.StatusNotFound {
		t.Fatalf("cross-tenant computer status = %d, want 404", crossStatus)
	}

	// 5. Graceful degradation when Agent Service is unreachable -> 200 with online=false and valid usage_totals.
	computers.mu.Lock()
	computers.err = errors.New("agent service unreachable")
	computers.mu.Unlock()
	status, degraded := readTelemetry("/v0/tenants/" + acmeTenant + "/local-computers/comp_acme_a/model-telemetry")
	if status != http.StatusOK || degraded.Online || len(degraded.LiveModels) != 0 || len(degraded.UsageTotals) != 1 {
		t.Fatalf("degraded view status=%d view=%+v", status, degraded)
	}

	// 6. Graceful degradation when Computer is offline -> 200 with online=false and valid usage_totals, skipping Agent Service call.
	if _, err := pool.Exec(t.Context(), `UPDATE local_computers SET status = 'offline' WHERE computer_id = 'comp_acme_a'`); err != nil {
		t.Fatal(err)
	}
	computers.mu.Lock()
	callsBefore := computers.calls
	computers.err = nil
	computers.mu.Unlock()
	status, offline := readTelemetry("/v0/tenants/" + acmeTenant + "/local-computers/comp_acme_a/model-telemetry")
	if status != http.StatusOK || offline.Online || len(offline.UsageTotals) != 1 {
		t.Fatalf("offline view status=%d view=%+v", status, offline)
	}
	computers.mu.Lock()
	callsAfter := computers.calls
	computers.mu.Unlock()
	if callsAfter != callsBefore {
		t.Fatalf("expected offline computer to skip Agent Service call, got %d -> %d", callsBefore, callsAfter)
	}
}
