package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/simplexai-labs/linger/apps/teamhub/internal/agentruntimestate"
)

func TestCodexRecoveryAcrossDesktopAndPairedPhone(t *testing.T) {
	allowParallelIntegrationTest(t)
	for _, kind := range []string{"local", "codex", "thread", "departed", "revoked thread", "deletion lock order"} {
		t.Run(kind, func(t *testing.T) { testCodexRecoveryAcrossDesktopAndPairedPhone(t, kind) })
	}
}

func testCodexRecoveryAcrossDesktopAndPairedPhone(t *testing.T, kind string) {
	t.Helper()
	web, alice, phone, phoneID, code, hostKey, static := newPairedPhone(t)
	roomID := "room_codex_recovery"
	thread := kind == "thread" || kind == "revoked thread"
	if thread {
		insertRuntimeStatusAuthorityFixture(t, web.pool, roomID, "root")
	} else {
		insertRuntimeRoomMembership(t, web.pool, roomID)
	}
	env := useRuntimeRoomContext(t, runtimeStateTestEnv{pool: web.pool, service: agentruntimestate.New(web.pool), epoch: testRuntimeEpoch}, roomID)
	startRuntimeEpoch(t, env.service, env.epoch)
	inbox := "room:" + roomID
	if thread {
		createThreadRoomFixture(t, env.pool, roomID, "room_codex_thread", "root")
		roomID = "room_codex_thread"
		inbox = "thread:" + roomID
	}
	messageID := createAgentMentionRequest(t, env.pool, roomID, "actor_acme_alice")
	runID := queuedRuntimeInbox(t, env.pool, env.contextKey, messageID).RunID
	claim := func(id string) *agentruntimestate.ClaimedLocalRun {
		t.Helper()
		r, err := env.service.ClaimLocalRun(t.Context(), agentruntimestate.ClaimLocalRunInput{ClaimID: id, ContextKey: env.contextKey, Epoch: env.epoch})
		if err != nil {
			t.Fatal(err)
		}
		return r.Run
	}
	if claim("initial") == nil {
		t.Fatal("missing initial claim")
	}
	if _, err := env.service.OpenRuntimeStatus(t.Context(), agentruntimestate.OpenStatusInput{ContextKey: env.contextKey, Epoch: env.epoch, LocalRunID: runID, InitialSourceIDs: []string{inbox}}); err != nil {
		t.Fatal(err)
	}
	checkpoint := runtimeSessionCheckpoint(0, activeRuntimeConfigurationRevision(t, env.pool), "quota-thread")
	if kind == "local" {
		checkpoint.ProviderKind, checkpoint.SchemaVersion = "local", 2
		checkpoint.Session = json.RawMessage(`{"nativeSession":{"provider":"codex","threadId":"quota-thread"},"executionResources":{"version":1,"effectiveSha256":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","skills":[]}}`)
	}
	failure := json.RawMessage(`{"type":"failed","error":"private fixture","failure":{"code":"quota_exhausted","runtime_type":"codex","recovery":{"completed_tools":1,"safety":"execution_outcome_unknown","recovery_guidance":"check_codex_login","account_switch":"unsupported","reset_at":"2030-01-01T00:00:00Z"}}}`)
	for range 2 {
		if _, err := env.service.FinishLocalRun(t.Context(), agentruntimestate.FinishLocalRunInput{ContextKey: env.contextKey, Epoch: env.epoch, RunID: runID, Terminal: failure, Session: &checkpoint}); err != nil {
			t.Fatal(err)
		}
	}
	env.service = agentruntimestate.New(web.pool)
	if claim("restart") != nil {
		t.Fatal("paused Run replayed")
	}
	path := "/v0/rooms/" + roomID + "/runs/" + runID + "/recovery"
	if kind == "revoked thread" {
		// Removing the only mention leaves the parent membership intact but
		// revokes the Agent's right to receive this Thread's Inbox.
		if _, err := env.pool.Exec(t.Context(), `UPDATE messages SET mentioned_actor_ids='{}' WHERE id=$1`, messageID); err != nil {
			t.Fatal(err)
		}
	}
	if kind == "departed" {
		if _, err := env.pool.Exec(t.Context(), `DELETE FROM room_members WHERE room_id=$1 AND actor_id='actor_acme_official'`, roomID); err != nil {
			t.Fatal(err)
		}
	}
	if kind == "departed" || kind == "revoked thread" {
		if status, _, body := web.request(alice, "GET", path, nil, ""); status != 200 || !strings.Contains(string(body), `"can_resume":false`) {
			t.Fatalf("read after loss of access %d %s", status, body)
		}
		if status, _, body := web.request(alice, "POST", path, map[string]any{"action": "resume", "expected_revision": 1, "confirmed_effects": true}, ""); status != 409 {
			t.Fatalf("resume after loss of access %d %s", status, body)
		}
		if status, _, body := web.request(alice, "POST", path, map[string]any{"action": "stop", "expected_revision": 1}, ""); status != 200 || !strings.Contains(string(body), `"state":"stopped"`) {
			t.Fatalf("stop after loss of access %d %s", status, body)
		}
		return
	}
	if kind == "local" {
		// Polling must not wait on either row held by a configuration update.
		tx, err := env.pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(t.Context())
		if _, err = tx.Exec(t.Context(), `SELECT 1 FROM agent_registrations a JOIN agent_execution_contexts c ON c.agent_actor_id=a.actor_id WHERE c.context_key=$1 FOR UPDATE OF a,c`, env.contextKey); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, web.server.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		response, err := alice.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = response.Body.Close()
		if response.StatusCode != http.StatusOK {
			t.Fatalf("read during configuration change %d", response.StatusCode)
		}
		if err := tx.Rollback(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	status, body, reset := phone.do("GET", path, nil)
	if status != 200 || !strings.Contains(string(body), `"can_resume":true`) || !strings.Contains(string(body), "2030-01-01") || strings.Contains(string(body), "private") {
		t.Fatalf("phone read %d %s %s", status, body, reset)
	}
	decision := map[string]any{"action": "resume", "expected_revision": 1}
	if kind == "deletion lock order" {
		// Block resume at each step of Agent deletion. The deleting transaction
		// must still be able to take every later lock without waiting.
		locks := []struct{ query, id string }{
			{`SELECT 1 FROM room_members WHERE room_id=$1 AND actor_id='actor_acme_official' FOR UPDATE`, roomID},
			{`SELECT 1 FROM agent_registrations WHERE actor_id=$1 FOR UPDATE`, "actor_acme_official"},
			{`SELECT 1 FROM agent_execution_contexts WHERE context_key=$1 FOR NO KEY UPDATE`, env.contextKey},
			{`SELECT 1 FROM rooms WHERE id=$1 FOR UPDATE`, roomID},
		}
		for i, held := range locks[:len(locks)-1] {
			tx, err := env.pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(t.Context())
			if tag, err := tx.Exec(t.Context(), held.query, held.id); err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("hold lock %d: %v", i, err)
			}
			done := make(chan int, 1)
			go func() {
				defer close(done)
				status, _, _ := web.request(alice, "POST", path, decision, "")
				done <- status
			}()
			waitForLockWaiter(t, web)
			for _, next := range locks[i+1:] {
				if tag, err := tx.Exec(t.Context(), next.query+" NOWAIT", next.id); err != nil || tag.RowsAffected() != 1 {
					t.Errorf("resume took %s before %s: %v", next.query, held.query, err)
					break
				}
			}
			if err := tx.Rollback(t.Context()); err != nil {
				t.Fatal(err)
			}
			if status := <-done; status != 409 {
				t.Fatalf("unconfirmed resume %d", status)
			}
		}
		return
	}
	if status, _, body := web.request(alice, "POST", path, decision, ""); status != 409 {
		t.Fatalf("unverified %d %s", status, body)
	}
	decision["confirmed_effects"] = true
	if status, _, _ := web.request(&http.Client{}, "POST", path, decision, ""); status != 401 {
		t.Fatalf("unpaired status %d", status)
	}
	done := make(chan []byte, 1)
	go func() {
		defer close(done)
		status, _, body := web.request(alice, "POST", path, decision, "")
		if status != 200 {
			t.Errorf("desktop %d %s", status, body)
		}
		done <- body
	}()
	status, body, reset = phone.do("POST", path, decision)
	desktop := <-done
	var receipt agentruntimestate.RunRecovery
	if status != 200 || json.Unmarshal(body, &receipt) != nil || receipt.State != "resumed" || receipt.Revision != 2 || receipt.ContinuationRunID == "" || !strings.Contains(string(desktop), receipt.ContinuationRunID) {
		t.Fatalf("receipts %s %d %s %s", desktop, status, body, reset)
	}
	if status, _, _ := web.request(alice, "POST", path, map[string]any{"action": "stop", "expected_revision": 1}, ""); status != 409 {
		t.Fatalf("stale stop %d", status)
	}
	if claim("continued") == nil || claim("duplicate") != nil {
		t.Fatal("wanted exactly one continuation")
	}
	var n int
	if err := env.pool.QueryRow(t.Context(), `SELECT count(*) FROM agent_local_run_inputs link JOIN agent_runtime_inputs i USING (input_id,context_key) WHERE link.run_id=$1 AND i.source_kind='trusted_turn' AND i.source_message_id IS NULL AND i.payload->>'messageId'=$2 AND i.payload#>>'{sourceInboxIds,0}'=$3`, receipt.ContinuationRunID, "continue-"+runID, inbox).Scan(&n); err != nil || n != 1 {
		t.Fatalf("isolated continuation inputs=%d err=%v", n, err)
	}
	if status, _, _ := web.request(alice, "DELETE", "/v0/me/phones/"+phoneID, nil, ""); status != 204 {
		t.Fatalf("revoke %d", status)
	}
	again := dialMobilePhone(t, code.LAN[0], hostKey, static, map[string]any{"type": "resume"})
	if again.hello["type"] == "welcome" {
		t.Fatal("revoked phone resumed")
	}
}

func TestCodexRecoveryWithoutCheckpointCanOnlyStop(t *testing.T) {
	allowParallelIntegrationTest(t)
	web, alice := newAgentRunEnv(t, "http://agent-service.invalid")
	const roomID = "room_codex_stop"
	insertRuntimeRoomMembership(t, web.pool, roomID)
	env := useRuntimeRoomContext(t, runtimeStateTestEnv{pool: web.pool, service: agentruntimestate.New(web.pool), epoch: testRuntimeEpoch}, roomID)
	startRuntimeEpoch(t, env.service, env.epoch)
	messageID := createAgentMentionRequest(t, env.pool, roomID, "actor_acme_alice")
	runID := acceptPresentationInboxMessage(t, env, roomID, messageID).RunID
	if _, err := env.service.ClaimLocalRun(t.Context(), agentruntimestate.ClaimLocalRunInput{ClaimID: "claim", ContextKey: env.contextKey, Epoch: env.epoch}); err != nil {
		t.Fatal(err)
	}
	if _, err := env.service.OpenRuntimeStatus(t.Context(), agentruntimestate.OpenStatusInput{ContextKey: env.contextKey, Epoch: env.epoch, LocalRunID: runID, InitialSourceIDs: []string{"room:" + roomID}}); err != nil {
		t.Fatal(err)
	}
	failure := json.RawMessage(`{"type":"failed","error":"Codex usage limit reached","failure":{"code":"quota_exhausted","runtime_type":"codex","recovery":{"completed_tools":0,"safety":"review_required","recovery_guidance":"check_codex_login","account_switch":"unsupported"}}}`)
	if _, err := env.service.FinishLocalRun(t.Context(), agentruntimestate.FinishLocalRunInput{ContextKey: env.contextKey, Epoch: env.epoch, RunID: runID, Terminal: failure}); err != nil {
		t.Fatal(err)
	}
	path := "/v0/rooms/" + roomID + "/runs/" + runID + "/recovery"
	if status, _, body := web.request(alice, "POST", path, map[string]any{"action": "resume", "expected_revision": 1, "confirmed_effects": true}, ""); status != 409 {
		t.Fatalf("unsafe resume %d %s", status, body)
	}
	for range 2 {
		status, _, body := web.request(alice, "POST", path, map[string]any{"action": "stop", "expected_revision": 1}, "")
		if status != 200 || !strings.Contains(string(body), `"state":"stopped"`) || strings.Contains(string(body), "reset_at") {
			t.Fatalf("stop %d %s", status, body)
		}
	}
}
