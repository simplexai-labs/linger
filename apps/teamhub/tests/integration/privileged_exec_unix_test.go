//go:build !windows

package integration_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/simplexai-labs/linger/apps/teamhub/internal/agentruntimestate"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/config"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/typedcard"
)

type fakePrivilegedBridge struct {
	mu      sync.Mutex
	handler func(w http.ResponseWriter, r *http.Request, payload map[string]any)
}

func startFakePrivilegedBridge(t *testing.T, secret string) (string, *fakePrivilegedBridge) {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "th-pe-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	sockPath := filepath.Join(dir, "bt.sock")
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: sockPath, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(sockPath, 0o600); err != nil {
		_ = ln.Close()
		t.Fatal(err)
	}
	bridge := &fakePrivilegedBridge{}
	srv := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "Bearer "+secret {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			body, _ := io.ReadAll(r.Body)
			var payload map[string]any
			_ = json.Unmarshal(body, &payload)
			bridge.mu.Lock()
			fn := bridge.handler
			bridge.mu.Unlock()
			if fn == nil {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			fn(w, r, payload)
		}),
	}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() {
		_ = srv.Close()
		_ = ln.Close()
	})
	return sockPath, bridge
}

func (b *fakePrivilegedBridge) set(fn func(w http.ResponseWriter, r *http.Request, payload map[string]any)) {
	b.mu.Lock()
	b.handler = fn
	b.mu.Unlock()
}

func TestPrivilegedExecFullLifecycleWithPostgresAndBridge(t *testing.T) {
	allowParallelIntegrationTest(t)
	const secret = "0123456789abcdef0123456789abcdef0123456789abcdef"
	sockPath, bridge := startFakePrivilegedBridge(t, secret)
	env, alice, issued, roomID := newAgentCLIIdentity(t, withConfig(func(cfg *config.Config) {
		cfg.Mobile.BrowserTakeoverSocket = sockPath
		cfg.Mobile.BrowserTakeoverSecret = secret
	}))
	ctx := t.Context()

	var computerID string
	if err := env.pool.QueryRow(ctx, `SELECT computer_id FROM agent_registrations WHERE actor_id='actor_acme_official'`).Scan(&computerID); err != nil {
		t.Fatal(err)
	}
	if _, err := env.pool.Exec(ctx, `UPDATE local_computers SET platform='darwin', display_name='Alice MacBook' WHERE computer_id=$1`, computerID); err != nil {
		t.Fatal(err)
	}

	createCard := func(tag string, extra map[string]any) (int, []byte) {
		t.Helper()
		invID := fmt.Sprintf("agent-invocation-sha256:%x", sha256.Sum256([]byte(tag)))
		body := map[string]any{
			"invocation_id": invID,
			"title":         "Set Wi-Fi DNS",
			"purpose":       "Point Wi-Fi DNS to 1.1.1.1",
			"argv":          []string{"networksetup", "-setdnsservers", "Wi-Fi", "1.1.1.1"},
			"cwd":           "/Users/alice",
		}
		for k, v := range extra {
			body[k] = v
		}
		return postAgentInRoom(t, env, issued.AccessToken, roomID, "/api/agent/v1/privileged-exec-requests", body)
	}

	// Explicit out-of-bounds ttl_seconds: 0 and exec_timeout_seconds: 0 are rejected with 400.
	if status, resp := createCard("inv_bad_ttl", map[string]any{"ttl_seconds": 0}); status != http.StatusBadRequest {
		t.Fatalf("ttl_seconds=0 status=%d want 400: %s", status, resp)
	}
	if status, resp := createCard("inv_bad_timeout", map[string]any{"exec_timeout_seconds": 0}); status != http.StatusBadRequest {
		t.Fatalf("exec_timeout_seconds=0 status=%d want 400: %s", status, resp)
	}

	// Create card and verify idempotent replay + conflict detection.
	status, rawCreate := createCard("inv_priv_1", nil)
	if status != http.StatusOK {
		t.Fatalf("create card: %d %s", status, rawCreate)
	}
	var created struct {
		InteractionID string `json:"interaction_id"`
		MessageID     string `json:"message_id"`
		CommandDigest string `json:"command_digest"`
		Status        string `json:"status"`
	}
	decode(t, rawCreate, &created)
	wantDigest := typedcard.PrivilegedExecCommandDigest(computerID, []string{"networksetup", "-setdnsservers", "Wi-Fi", "1.1.1.1"}, "/Users/alice")
	if created.CommandDigest != wantDigest || created.Status != "pending" {
		t.Fatalf("unexpected created card: %+v want digest %s", created, wantDigest)
	}
	if stReplay, rawReplay := createCard("inv_priv_1", nil); stReplay != http.StatusOK || !strings.Contains(string(rawReplay), created.InteractionID) {
		t.Fatalf("idempotent replay failed: %d %s", stReplay, rawReplay)
	}
	if stConflict, _ := createCard("inv_priv_1", map[string]any{"title": "Different title"}); stConflict != http.StatusConflict {
		t.Fatalf("idempotency conflict status=%d want 409", stConflict)
	}

	// Wrong digest returns 409 COMMAND_DIGEST_MISMATCH without hitting bridge.
	if code, _, body := env.request(alice, http.MethodPost, "/v0/decisions/"+created.InteractionID+"/privileged-exec", map[string]any{
		"expected_version": 1,
		"confirm_digest":   strings.Repeat("0", 64),
		"password":         "wrong",
	}, ""); code != http.StatusConflict || !strings.Contains(string(body), "COMMAND_DIGEST_MISMATCH") {
		t.Fatalf("wrong digest: %d %s", code, body)
	}

	// Attempt 1 & 2 wrong password return 403 INVALID_PASSWORD (never 401), rolling back to pending.
	bridge.set(func(w http.ResponseWriter, _ *http.Request, payload map[string]any) {
		if payload["computer_id"] != computerID {
			t.Errorf("bridge computer_id=%v want %s", payload["computer_id"], computerID)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"outcome": "auth_failed", "exit_code": 1, "duration_ms": 12})
	})
	code, _, body := env.request(alice, http.MethodPost, "/v0/decisions/"+created.InteractionID+"/privileged-exec", map[string]any{
		"expected_version": 1,
		"confirm_digest":   created.CommandDigest,
		"password":         "bad-pass-1",
	}, "")
	if code != http.StatusForbidden || !strings.Contains(string(body), "INVALID_PASSWORD") {
		t.Fatalf("attempt 1 wrong password: %d %s", code, body)
	}
	// Verify password never persisted in Postgres decisions table.
	var storedRow string
	if err := env.pool.QueryRow(ctx, `SELECT coalesce(view::text,'') || coalesce(answer::text,'') || coalesce(result::text,'') FROM decisions WHERE id=$1`, created.InteractionID).Scan(&storedRow); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(storedRow, "bad-pass-1") {
		t.Fatal("password leaked into Postgres decisions row")
	}

	// Stale version 1 after rollback (now version 3) must return 409 CONFLICT.
	if code, _, _ := env.request(alice, http.MethodPost, "/v0/decisions/"+created.InteractionID+"/privileged-exec", map[string]any{
		"expected_version": 1,
		"confirm_digest":   created.CommandDigest,
		"password":         "bad-pass-stale",
	}, ""); code != http.StatusConflict {
		t.Fatalf("stale version status=%d want 409", code)
	}

	// Attempt 2 wrong password returns 403 INVALID_PASSWORD with attempts_remaining=1.
	code, _, body = env.request(alice, http.MethodPost, "/v0/decisions/"+created.InteractionID+"/privileged-exec", map[string]any{
		"expected_version": 3,
		"confirm_digest":   created.CommandDigest,
		"password":         "bad-pass-2",
	}, "")
	if code != http.StatusForbidden || !strings.Contains(string(body), `"attempts_remaining"`) {
		t.Fatalf("attempt 2 wrong password: %d %s", code, body)
	}

	// Attempt 3 succeeds with real base64 password forwarded to bridge and settles to succeeded.
	var sawPassword string
	bridge.set(func(w http.ResponseWriter, _ *http.Request, payload map[string]any) {
		rawB64, _ := payload["password_b64"].(string)
		decoded, _ := base64.StdEncoding.DecodeString(rawB64)
		sawPassword = string(decoded)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"outcome":        "succeeded",
			"exit_code":      0,
			"duration_ms":    42,
			"output":         "DNS updated",
			"output_preview": "DNS updated",
		})
	})
	code, _, body = env.request(alice, http.MethodPost, "/v0/decisions/"+created.InteractionID+"/privileged-exec", map[string]any{
		"expected_version": 5,
		"confirm_digest":   created.CommandDigest,
		"password":         "real-admin-pass",
	}, "")
	if code != http.StatusOK || !strings.Contains(string(body), `"status":"succeeded"`) {
		t.Fatalf("attempt 3 succeed: %d %s", code, body)
	}
	if sawPassword != "real-admin-pass" {
		t.Fatalf("bridge received password %q, want real-admin-pass", sawPassword)
	}
	if err := env.pool.QueryRow(ctx, `SELECT coalesce(view::text,'') || coalesce(answer::text,'') || coalesce(result::text,'') FROM decisions WHERE id=$1`, created.InteractionID).Scan(&storedRow); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(storedRow, "real-admin-pass") {
		t.Fatal("succeeded password leaked into Postgres decisions row")
	}

	// Card #2: 3rd consecutive wrong password locks card with 409 AUTH_FAILED_LIMIT.
	status, raw2 := createCard("inv_priv_lock", nil)
	if status != http.StatusOK {
		t.Fatalf("create card 2: %d %s", status, raw2)
	}
	var card2 struct {
		InteractionID string `json:"interaction_id"`
		CommandDigest string `json:"command_digest"`
	}
	decode(t, raw2, &card2)
	bridge.set(func(w http.ResponseWriter, _ *http.Request, _ map[string]any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"outcome": "auth_failed", "exit_code": 1, "duration_ms": 5})
	})
	for attempt, ver := range []int64{1, 3, 5} {
		code, _, body = env.request(alice, http.MethodPost, "/v0/decisions/"+card2.InteractionID+"/privileged-exec", map[string]any{
			"expected_version": ver,
			"confirm_digest":   card2.CommandDigest,
			"password":         "wrong",
		}, "")
		if attempt < 2 && code != http.StatusForbidden {
			t.Fatalf("card2 attempt %d status=%d want 403: %s", attempt+1, code, body)
		}
		if attempt == 2 && (code != http.StatusConflict || !strings.Contains(string(body), "AUTH_FAILED_LIMIT")) {
			t.Fatalf("card2 attempt 3 status=%d want 409 AUTH_FAILED_LIMIT: %s", code, body)
		}
	}

	// Card #3: Post-write bridge drop settles to unknown (exec_unknown), never rolling back.
	status, raw3 := createCard("inv_priv_drop", map[string]any{"requires_password": false})
	if status != http.StatusOK {
		t.Fatalf("create card 3: %d %s", status, raw3)
	}
	var card3 struct {
		InteractionID string `json:"interaction_id"`
		CommandDigest string `json:"command_digest"`
	}
	decode(t, raw3, &card3)
	bridge.set(func(w http.ResponseWriter, _ *http.Request, _ map[string]any) {
		if hj, ok := w.(http.Hijacker); ok {
			if conn, _, err := hj.Hijack(); err == nil {
				_ = conn.Close()
				return
			}
		}
		w.WriteHeader(http.StatusInternalServerError)
	})
	code, _, body = env.request(alice, http.MethodPost, "/v0/decisions/"+card3.InteractionID+"/privileged-exec", map[string]any{
		"expected_version": 1,
		"confirm_digest":   card3.CommandDigest,
	}, "")
	if code != http.StatusOK || !strings.Contains(string(body), `"status":"unknown"`) || !strings.Contains(string(body), `"outcome_code":"exec_unknown"`) {
		t.Fatalf("post-write drop: %d %s", code, body)
	}

	// Card #3b: Daemon 400 INVALID_COMMAND settles terminally as exec_failed (never rolls back with 503).
	status, raw3b := createCard("inv_priv_invalid_cmd", map[string]any{"requires_password": false})
	if status != http.StatusOK {
		t.Fatalf("create card 3b: %d %s", status, raw3b)
	}
	var card3b struct {
		InteractionID string `json:"interaction_id"`
		CommandDigest string `json:"command_digest"`
	}
	decode(t, raw3b, &card3b)
	bridge.set(func(w http.ResponseWriter, _ *http.Request, _ map[string]any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code":    "INVALID_COMMAND",
			"message": "arguments targeting Linger daemon state or socket path are forbidden",
		})
	})
	code, _, body = env.request(alice, http.MethodPost, "/v0/decisions/"+card3b.InteractionID+"/privileged-exec", map[string]any{
		"expected_version": 1,
		"confirm_digest":   card3b.CommandDigest,
	}, "")
	if code != http.StatusOK || !strings.Contains(string(body), `"status":"failed"`) || !strings.Contains(string(body), `"outcome_code":"exec_failed"`) {
		t.Fatalf("daemon 400 INVALID_COMMAND should settle terminally as exec_failed, got %d %s", code, body)
	}

	// Card #4: Card expiring mid-execution settles to 410 CARD_EXPIRED on auth_failed.
	status, raw4 := createCard("inv_priv_exp_exec", nil)
	if status != http.StatusOK {
		t.Fatalf("create card 4: %d %s", status, raw4)
	}
	var card4 struct {
		InteractionID string `json:"interaction_id"`
		CommandDigest string `json:"command_digest"`
	}
	decode(t, raw4, &card4)
	bridge.set(func(w http.ResponseWriter, _ *http.Request, _ map[string]any) {
		_, _ = env.pool.Exec(ctx, `UPDATE decisions SET expires_at=clock_timestamp() - interval '1 second' WHERE id=$1`, card4.InteractionID)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"outcome": "auth_failed", "exit_code": 1, "duration_ms": 5})
	})
	code, _, body = env.request(alice, http.MethodPost, "/v0/decisions/"+card4.InteractionID+"/privileged-exec", map[string]any{
		"expected_version": 1,
		"confirm_digest":   card4.CommandDigest,
		"password":         "wrong",
	}, "")
	if code != http.StatusGone || !strings.Contains(string(body), "CARD_EXPIRED") {
		t.Fatalf("expired during exec: %d %s", code, body)
	}

	// Card #5: Pending expiry + orphaned executing crash recovery + deleting-Room expiry.
	cards := typedcard.New(env.pool)
	status, raw5 := createCard("inv_priv_orphan", nil)
	if status != http.StatusOK {
		t.Fatalf("create card 5: %d %s", status, raw5)
	}
	var card5 struct {
		InteractionID string `json:"interaction_id"`
	}
	decode(t, raw5, &card5)
	if _, err := env.pool.Exec(ctx, `UPDATE decisions SET status='executing', answer='{"decision":"approve"}'::jsonb, decided_at=clock_timestamp() - interval '10 minutes', decided_by_actor_id='actor_acme_alice' WHERE id=$1`, card5.InteractionID); err != nil {
		t.Fatal(err)
	}
	if expired, _, err := cards.ExpireDecision(ctx, card5.InteractionID); err != nil || !expired {
		t.Fatalf("orphan executing recovery = (%v, %v), want (true, nil)", expired, err)
	}
	var st5, code5 string
	if err := env.pool.QueryRow(ctx, `SELECT status, coalesce(result->>'outcome_code','') FROM decisions WHERE id=$1`, card5.InteractionID).Scan(&st5, &code5); err != nil {
		t.Fatal(err)
	}
	if st5 != "unknown" || code5 != typedcard.OutcomeCodePrivilegedExecUnknown {
		t.Fatalf("orphan recovered state=(%q,%q) want unknown/%s", st5, code5, typedcard.OutcomeCodePrivilegedExecUnknown)
	}

	// Pending expiry when the Room started deleting settles cleanly without pgx.ErrNoRows.
	status, raw6 := createCard("inv_priv_delroom", nil)
	if status != http.StatusOK {
		t.Fatalf("create card 6: %d %s", status, raw6)
	}
	var card6 struct {
		InteractionID string `json:"interaction_id"`
	}
	decode(t, raw6, &card6)
	if _, err := env.pool.Exec(ctx, `UPDATE decisions SET expires_at=clock_timestamp() - interval '1 second' WHERE id=$1`, card6.InteractionID); err != nil {
		t.Fatal(err)
	}
	if _, err := env.pool.Exec(ctx, `UPDATE rooms SET deletion_started_at=clock_timestamp(), deletion_started_by_actor_id='actor_acme_alice' WHERE id=$1`, roomID); err != nil {
		t.Fatal(err)
	}
	if expired, _, err := cards.ExpireDecision(ctx, card6.InteractionID); err != nil || !expired {
		t.Fatalf("deleting-room expiry = (%v, %v), want (true, nil)", expired, err)
	}
	var st6 string
	if err := env.pool.QueryRow(ctx, `SELECT status FROM decisions WHERE id=$1`, card6.InteractionID).Scan(&st6); err != nil {
		t.Fatal(err)
	}
	if st6 != "expired" {
		t.Fatalf("deleting-room expired status=%q want expired", st6)
	}
	// Restore room live state and test pre-connect daemon unavailable rollback + live computer removal.
	if _, err := env.pool.Exec(ctx, `UPDATE rooms SET deletion_started_at=NULL, deletion_started_by_actor_id=NULL WHERE id=$1`, roomID); err != nil {
		t.Fatal(err)
	}
	status, raw7 := createCard("inv_priv_unavail", nil)
	if status != http.StatusOK {
		t.Fatalf("create card 7: %d %s", status, raw7)
	}
	var card7 struct {
		InteractionID string `json:"interaction_id"`
		CommandDigest string `json:"command_digest"`
	}
	decode(t, raw7, &card7)
	_ = os.Remove(sockPath)
	code, _, body = env.request(alice, http.MethodPost, "/v0/decisions/"+card7.InteractionID+"/privileged-exec", map[string]any{
		"expected_version": 1,
		"confirm_digest":   card7.CommandDigest,
		"password":         "pw",
	}, "")
	if code != http.StatusServiceUnavailable || !strings.Contains(string(body), "LOCAL_DAEMON_UNAVAILABLE") {
		t.Fatalf("pre-connect unavailable: %d %s", code, body)
	}
	// Removing the Computer blocks approval even for an existing pending card.
	if _, err := env.pool.Exec(ctx, `UPDATE local_computers SET status='removed', removed_at=clock_timestamp() WHERE computer_id=$1`, computerID); err != nil {
		t.Fatal(err)
	}
	if code, _, _ := env.request(alice, http.MethodPost, "/v0/decisions/"+card7.InteractionID+"/privileged-exec", map[string]any{
		"expected_version": 3,
		"confirm_digest":   card7.CommandDigest,
		"password":         "pw",
	}, ""); code != http.StatusForbidden {
		t.Fatalf("removed computer status=%d want 403", code)
	}
}

func TestPrivilegedExecHonorsExplicitUserStop(t *testing.T) {
	allowParallelIntegrationTest(t)
	env := newRuntimeStateTestEnv(t)
	ctx := t.Context()

	if _, err := env.pool.Exec(ctx, `
		INSERT INTO local_computers(computer_id,display_name,platform,status,owner_tenant_id,owner_actor_id)
		VALUES('computer_priv_stop','Stop Mac','darwin','online','tenant_acme','actor_acme_alice')
	`); err != nil {
		t.Fatal(err)
	}

	submitted, err := env.service.SubmitTrustedTurn(ctx, agentruntimestate.SubmitTrustedTurnInput{
		ContextKey: env.contextKey, Epoch: env.epoch,
		Inputs: []agentruntimestate.RuntimeInput{runtimeInput("priv-stop-in", "trusted_turn", "", "Run elevated")},
	})
	if err != nil {
		t.Fatal(err)
	}
	if claimed, err := env.service.ClaimLocalRun(ctx, agentruntimestate.ClaimLocalRunInput{
		ClaimID: "priv-stop-claim", ContextKey: env.contextKey, Epoch: env.epoch,
	}); err != nil || claimed.Run == nil {
		t.Fatalf("claim run: %+v %v", claimed, err)
	}

	cards := typedcard.New(env.pool)
	makeCard := func(key, runID, claimedRunID string) (typedcard.CreateResult, error) {
		return cards.CreateDecision(ctx, testRuntimeInboxRoom, testRuntimeAgentID, key, bytes.Repeat([]byte{byte(len(key))}, 32), typedcard.DecisionCommand{
			DeciderActorID: "actor_acme_alice",
			RunID:          runID,
			ClaimedRunID:   claimedRunID,
			PrivilegedExec: &typedcard.PrivilegedExecDecision{
				Title:              "Flush DNS",
				Purpose:            "Clear DNS cache",
				Argv:               []string{"dscacheutil", "-flushcache"},
				Cwd:                "/Users/alice",
				ComputerID:         "computer_priv_stop",
				HostName:           "Stop Mac",
				Platform:           "darwin",
				RequiresPassword:   true,
				TTL:                2 * time.Minute,
				ExecTimeoutSeconds: 30,
			},
		})
	}

	card1, err := makeCard("priv-stop-1", submitted.RunID, submitted.RunID)
	if err != nil {
		t.Fatal(err)
	}
	card2, err := makeCard("priv-stop-2", submitted.RunID, submitted.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if err := env.service.RequeueLocalRun(ctx, agentruntimestate.RequeueLocalRunInput{
		ContextKey: env.contextKey, Epoch: env.epoch, RunID: submitted.RunID,
	}); err != nil {
		t.Fatal(err)
	}
	if res, err := env.service.CancelLocalRun(ctx, agentruntimestate.CancelLocalRunInput{
		ContextKey: env.contextKey, Epoch: env.epoch, RunID: submitted.RunID,
	}); err != nil || res.Status != "canceled" {
		t.Fatalf("cancel run: %+v %v", res, err)
	}

	// 1. Synchronous BeginPrivilegedExecExecution must refuse and expire card1 with stopped_by_user.
	digest := typedcard.PrivilegedExecCommandDigest("computer_priv_stop", []string{"dscacheutil", "-flushcache"}, "/Users/alice")
	if _, err := cards.BeginPrivilegedExecExecution(ctx, "account_alice", card1.DecisionID, 1, digest, true); !errors.Is(err, typedcard.ErrConflict) {
		t.Fatalf("begin on stopped run err=%v want ErrConflict", err)
	}
	var st1, code1 string
	if err := env.pool.QueryRow(ctx, `SELECT status, coalesce(result->>'outcome_code','') FROM decisions WHERE id=$1`, card1.DecisionID).Scan(&st1, &code1); err != nil {
		t.Fatal(err)
	}
	if st1 != "expired" || code1 != typedcard.OutcomeCodeStoppedByUser {
		t.Fatalf("card1=(%q,%q) want expired/%s", st1, code1, typedcard.OutcomeCodeStoppedByUser)
	}

	// 2. Background ExpireStoppedRunApprovals expires remaining card2 with stopped_by_user.
	if err := cards.ExpireStoppedRunApprovals(ctx, submitted.RunID); err != nil {
		t.Fatal(err)
	}
	var st2, code2 string
	if err := env.pool.QueryRow(ctx, `SELECT status, coalesce(result->>'outcome_code','') FROM decisions WHERE id=$1`, card2.DecisionID).Scan(&st2, &code2); err != nil {
		t.Fatal(err)
	}
	if st2 != "expired" || code2 != typedcard.OutcomeCodeStoppedByUser {
		t.Fatalf("card2=(%q,%q) want expired/%s", st2, code2, typedcard.OutcomeCodeStoppedByUser)
	}

	// 3. Late creation carrying ClaimedRunID for the already-canceled stopped Run is rejected.
	if _, err := makeCard("priv-stop-late", "", submitted.RunID); !errors.Is(err, typedcard.ErrRunStopped) {
		t.Fatalf("late card for stopped run err=%v want ErrRunStopped", err)
	}
}
