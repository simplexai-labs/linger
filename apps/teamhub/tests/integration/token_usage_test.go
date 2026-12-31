package integration_test

import (
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"testing"

	"github.com/simplexai-labs/linger/apps/teamhub/internal/agentruntimestate"
)

// A Human reads the tokens their own Agents used by day, deleted Agents
// included and cut at the reader's midnight. Each Operation counts once.
func TestTokenUsageCountsTheHumansOwnAgents(t *testing.T) {
	allowParallelIntegrationTest(t)
	env := newPersistentSessionEnv(t)
	insertRuntimeRoomMembership(t, env.pool, testRuntimeInboxRoom)
	service := agentruntimestate.New(env.pool)
	ensured, err := service.EnsureContext(t.Context(), agentruntimestate.EnsureContextInput{
		Ref:             agentruntimestate.ContextRef{Kind: "meta", AgentID: testRuntimeAgentID, RoomID: testRuntimeInboxRoom},
		TargetResidency: "active",
	})
	if err != nil {
		t.Fatal(err)
	}
	contextKey := ensured.Context.ContextKey
	startRuntimeEpoch(t, service, testRuntimeEpoch)
	submitted, err := service.SubmitTrustedTurn(t.Context(), agentruntimestate.SubmitTrustedTurnInput{
		ContextKey: contextKey, Epoch: testRuntimeEpoch,
		Inputs: []agentruntimestate.RuntimeInput{runtimeInput("token-usage-input", "trusted_turn", "", "once")},
	})
	if err != nil {
		t.Fatal(err)
	}
	if claimed, err := service.ClaimLocalRun(t.Context(), agentruntimestate.ClaimLocalRunInput{
		ClaimID: "token-usage-claim", ContextKey: contextKey, Epoch: testRuntimeEpoch,
	}); err != nil || claimed.Run == nil {
		t.Fatalf("claim: %+v %v", claimed, err)
	}
	for _, report := range []struct{ operationID, usage string }{
		{"operation-a", ""},
		{"operation-a", `[{"provider":"openai","model":"m-one","input":1,"cache_read":20,"cache_write":300,"output":4000,"reasoning":4000}]`},
		{"operation-a", `[{"provider":"openai","model":"m-one","input":1,"cache_read":20,"cache_write":300,"output":4000,"reasoning":4000}]`},
		{"operation-b", `[{"provider":"openai","model":"m-one","input":10000,"cache_read":0,"cache_write":0,"output":0},{"provider":"openai","model":"m-two","input":0,"cache_read":0,"cache_write":0,"output":200000}]`},
	} {
		if err := service.RecordRunOperation(t.Context(), agentruntimestate.RecordRunOperationInput{
			ContextKey: contextKey, Epoch: testRuntimeEpoch, RunID: submitted.RunID,
			OperationID: report.operationID, RuntimeType: "codex", Usage: json.RawMessage(report.usage),
		}); err != nil {
			t.Fatal(err)
		}
	}

	// The Run above is still going, so its last update counts. A second one
	// finished half an hour after midnight in Shanghai.
	if _, err := env.pool.Exec(t.Context(), `UPDATE agent_local_runs SET updated_at='2026-03-01T12:00:00Z' WHERE run_id=$1`, submitted.RunID); err != nil {
		t.Fatal(err)
	}
	if _, err := env.pool.Exec(t.Context(), `INSERT INTO agent_local_runs(run_id,context_key,status,terminal,started_at,finished_at,usage)
		VALUES('token-usage-later',$1,'succeeded','{}','2026-03-01T16:00:00Z','2026-03-01T16:30:00Z',
		       '{"operation-c":[{"provider":"openai","model":"m-one","input":1000000,"cache_read":0,"cache_write":0,"output":0}]}')`, contextKey); err != nil {
		t.Fatal(err)
	}

	type day struct {
		Date   string
		Tokens int64
	}
	read := func(client *http.Client, query string) (int, []byte) {
		status, _, body := env.request(client, http.MethodGet, "/v0/tenants/tenant_acme/token-usage"+query, nil, "")
		return status, body
	}
	expect := func(client *http.Client, zone string, want ...day) {
		t.Helper()
		status, body := read(client, "?timezone="+url.QueryEscape(zone))
		var usage struct{ Days []day }
		if err := json.Unmarshal(body, &usage); err != nil || status != http.StatusOK || usage.Days == nil {
			t.Fatalf("token usage=%d %s %v", status, body, err)
		}
		if !slices.Equal(usage.Days, want) {
			t.Errorf("%s: got %v, want %v", zone, usage.Days, want)
		}
	}
	registration := func(assignment string) {
		if _, err := env.pool.Exec(t.Context(), `UPDATE agent_registrations SET `+assignment+` WHERE agent_management_id=$1`, testRuntimeAgentID); err != nil {
			t.Fatal(err)
		}
	}
	alice := env.login("alice", alicePassword)
	registration(`status='revoked'`)
	expect(alice, "UTC", day{"2026-03-01", 1214321})
	expect(alice, "Asia/Shanghai", day{"2026-03-01", 214321}, day{"2026-03-02", 1000000})
	for _, query := range []string{"", "?timezone=", "?timezone=Local", "?timezone=Mars%2FOlympus"} {
		if status, body := read(alice, query); status != http.StatusBadRequest {
			t.Errorf("query %q=%d %s, want 400", query, status, body)
		}
	}
	if _, err := env.pool.Exec(t.Context(), `INSERT INTO actors(id,tenant_id,kind,display_name) VALUES('actor_acme_other','tenant_acme','human','Other')`); err != nil {
		t.Fatal(err)
	}
	registration(`created_by_actor_id='actor_acme_other'`)
	expect(alice, "UTC")
	if status, body := read(newClient(t), "?timezone=UTC"); status != http.StatusUnauthorized {
		t.Errorf("signed out=%d %s, want 401", status, body)
	}
}
