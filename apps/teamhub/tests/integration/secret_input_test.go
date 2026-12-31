package integration_test

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/simplexai-labs/linger/apps/teamhub/internal/agentcredential"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/config"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/retention"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/typedcard"
)

func postAgentWithContext(t *testing.T, env *testEnv, token, contextKind, contextID, path string, payload any) (int, http.Header, []byte) {
	t.Helper()
	var bodyReader io.Reader
	if payload != nil {
		body, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		bodyReader = bytes.NewReader(body)
	}
	request, err := http.NewRequest(http.MethodPost, env.server.URL+path, bodyReader)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+token)
	if payload != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	if contextKind != "" && contextID != "" {
		request.Header.Set("X-TeamHub-Context-Kind", contextKind)
		request.Header.Set("X-TeamHub-Context-Id", contextID)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	return response.StatusCode, response.Header, raw
}

func extractSecretIDFromNotice(t *testing.T, notice string) string {
	t.Helper()
	idx := strings.Index(notice, "\npayload=")
	if idx < 0 {
		t.Fatalf("notice missing payload line: %q", notice)
	}
	var payload struct {
		Decision string `json:"decision"`
		SecretID string `json:"secret_id"`
	}
	if err := json.Unmarshal([]byte(notice[idx+len("\npayload="):]), &payload); err != nil {
		t.Fatalf("decode notice payload: %v", err)
	}
	if payload.Decision != "submitted" || payload.SecretID == "" {
		t.Fatalf("unexpected notice payload: %+v", payload)
	}
	return payload.SecretID
}

// TestSecretInputEndToEndBurnOnReadAndRetention verifies Room creation,
// out-of-band encrypted submission, zero plaintext leakage in messages or
// decisions, cross-agent isolation, atomic burn-on-read, and retention cleanup.
func TestSecretInputEndToEndBurnOnReadAndRetention(t *testing.T) {
	allowParallelIntegrationTest(t)
	env, alice, issued, roomID := newAgentCLIIdentity(t, withConfig(func(cfg *config.Config) {
		cfg.ExternalApps.SecretEncryptionKey = base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{11}, 32))
	}))
	unique := strings.ReplaceAll(time.Now().Format("150405.000000000"), ".", "")

	reqBody := map[string]any{
		"invocation_id": mcpFileInvocationID("secret-room-" + unique),
		"title":         "Magpie API Key",
		"purpose":       "Write provider key into Magpie config",
		"field_label":   "API Key",
		"target":        "~/.config/magpie/config.json",
		"placeholder":   "sk-...",
		"ttl_seconds":   900,
	}
	status, headers, body := postAgentWithContext(t, env, issued.AccessToken, "room", roomID, "/api/agent/v1/secret-requests", reqBody)
	if status != http.StatusOK || headers.Get("Cache-Control") != "no-store" {
		t.Fatalf("create secret request status=%d cc=%q body=%s", status, headers.Get("Cache-Control"), body)
	}
	var created struct {
		InteractionID string `json:"interaction_id"`
		MessageID     string `json:"message_id"`
		RoomID        string `json:"room_id"`
		Status        string `json:"status"`
		ExpiresAt     string `json:"expires_at"`
	}
	decode(t, body, &created)
	if created.Status != "pending" || created.RoomID != roomID || created.InteractionID == "" || created.ExpiresAt == "" {
		t.Fatalf("unexpected create response: %+v", created)
	}

	// Idempotent replay returns the same card; a changed payload returns 409.
	if status, _, replay := postAgentWithContext(t, env, issued.AccessToken, "room", roomID, "/api/agent/v1/secret-requests", reqBody); status != http.StatusOK || !strings.Contains(string(replay), created.InteractionID) {
		t.Fatalf("replay status=%d body=%s", status, replay)
	}
	changedBody := map[string]any{
		"invocation_id": reqBody["invocation_id"],
		"title":         "Different Key",
		"purpose":       "Different purpose",
		"field_label":   "API Key",
	}
	if status, _, body := postAgentWithContext(t, env, issued.AccessToken, "room", roomID, "/api/agent/v1/secret-requests", changedBody); status != http.StatusConflict {
		t.Fatalf("changed replay status=%d body=%s", status, body)
	}

	// Empty secret is rejected with 400.
	if status, _, body := env.request(alice, http.MethodPost, "/v0/decisions/"+created.InteractionID+"/secret", map[string]any{
		"secret": "   ",
	}, "secret-empty-"+unique); status != http.StatusBadRequest {
		t.Fatalf("empty secret status=%d body=%s", status, body)
	}
	// Stale expected_version returns 409.
	if status, _, body := env.request(alice, http.MethodPost, "/v0/decisions/"+created.InteractionID+"/secret", map[string]any{
		"expected_version": 99,
		"secret":           "sk-stale-check",
	}, "secret-stale-"+unique); status != http.StatusConflict {
		t.Fatalf("stale version status=%d body=%s", status, body)
	}

	// Sponsor submits the real secret out-of-band.
	const plaintextSecret = "sk-live-magpie-9876543210-supersecret"
	status, submitHeaders, submitBody := env.request(alice, http.MethodPost, "/v0/decisions/"+created.InteractionID+"/secret", map[string]any{
		"expected_version": 1,
		"secret":           plaintextSecret,
	}, "secret-submit-"+unique)
	if status != http.StatusOK || submitHeaders.Get("Cache-Control") != "no-store" {
		t.Fatalf("submit secret status=%d cc=%q body=%s", status, submitHeaders.Get("Cache-Control"), submitBody)
	}
	if strings.Contains(string(submitBody), plaintextSecret) {
		t.Fatalf("submit response leaked plaintext secret")
	}
	if !strings.Contains(string(submitBody), `"status":"answered"`) || !strings.Contains(string(submitBody), `"decision":"submitted"`) {
		t.Fatalf("unexpected submit response body: %s", submitBody)
	}

	// Duplicate submission is rejected with 409.
	if status, _, body := env.request(alice, http.MethodPost, "/v0/decisions/"+created.InteractionID+"/secret", map[string]any{
		"secret": "sk-duplicate-attempt",
	}, "secret-dup-"+unique); status != http.StatusConflict {
		t.Fatalf("duplicate submit status=%d body=%s", status, body)
	}

	// Verify no plaintext secret exists in decisions or messages.
	var storedAnswer, storedResult, storedView string
	if err := env.pool.QueryRow(t.Context(), `SELECT answer::text, result::text, view::text FROM decisions WHERE id=$1`, created.InteractionID).Scan(&storedAnswer, &storedResult, &storedView); err != nil {
		t.Fatal(err)
	}
	for label, content := range map[string]string{"answer": storedAnswer, "result": storedResult, "view": storedView} {
		if strings.Contains(content, plaintextSecret) {
			t.Fatalf("decisions.%s leaked plaintext secret", label)
		}
	}
	var handoffID, handoffBody string
	if err := env.pool.QueryRow(t.Context(), `SELECT id, body FROM messages WHERE card_context_message_id=$1 AND message_kind='agent_runtime'`, created.MessageID).Scan(&handoffID, &handoffBody); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(handoffBody, plaintextSecret) {
		t.Fatalf("handoff message leaked plaintext secret")
	}
	assertHumanVisibleMessageIDs(t, env, alice, roomID, handoffID, false)

	secretID := extractSecretIDFromNotice(t, handoffBody)

	// Ciphertext in ephemeral_secrets is encrypted (not equal to plaintext).
	var ciphertext []byte
	if err := env.pool.QueryRow(t.Context(), `SELECT ciphertext FROM ephemeral_secrets WHERE id=$1`, secretID).Scan(&ciphertext); err != nil {
		t.Fatal(err)
	}
	if len(ciphertext) == 0 || bytes.Contains(ciphertext, []byte(plaintextSecret)) {
		t.Fatalf("ephemeral_secrets.ciphertext was not encrypted")
	}

	// Cross-agent isolation: another Agent cannot redeem this secret (404).
	otherActorID := "actor_secret_other_" + unique
	otherAgentID := "agent-management-secret-other-" + unique
	if _, err := env.pool.Exec(t.Context(), `INSERT INTO actors(id, tenant_id, kind, display_name, handle) VALUES ($1, 'tenant_acme', 'agent', 'Other Secret Agent', $2)`, otherActorID, "@"+otherAgentID); err != nil {
		t.Fatal(err)
	}
	if _, err := env.pool.Exec(t.Context(), `INSERT INTO agent_registrations(
		actor_id, tenant_id, agent_management_id, status, description, instructions,
		runtime_model, created_by_actor_id, visibility_scope, agent_type,
		computer_id, local_runtime_type, workspace_grant_id
	) VALUES ($1, 'tenant_acme', $2, 'active', 'Other agent', 'Help', 'model-local', 'actor_acme_alice', 'sponsor', 'general', 'computer_fixture', 'codex', 'grant_files')`, otherActorID, otherAgentID); err != nil {
		t.Fatal(err)
	}
	otherCred, err := agentcredential.New(env.pool).IssueManaged(t.Context(), otherAgentID, "other agent CLI")
	if err != nil {
		t.Fatal(err)
	}
	if status, _, body := postAgentWithContext(t, env, otherCred.AccessToken, "", "", "/api/agent/v1/secrets/"+secretID+"/redeem", nil); status != http.StatusNotFound {
		t.Fatalf("cross-agent redeem status=%d body=%s", status, body)
	}

	// Requesting Agent redeems once and receives exact plaintext.
	status, redeemHeaders, redeemBody := postAgentWithContext(t, env, issued.AccessToken, "room", roomID, "/api/agent/v1/secrets/"+secretID+"/redeem", nil)
	if status != http.StatusOK || redeemHeaders.Get("Cache-Control") != "no-store" {
		t.Fatalf("redeem status=%d cc=%q body=%s", status, redeemHeaders.Get("Cache-Control"), redeemBody)
	}
	var redeemed struct {
		SecretID   string `json:"secret_id"`
		DecisionID string `json:"decision_id"`
		Secret     string `json:"secret"`
		ExpiresAt  string `json:"expires_at"`
	}
	decode(t, redeemBody, &redeemed)
	if redeemed.SecretID != secretID || redeemed.DecisionID != created.InteractionID || redeemed.Secret != plaintextSecret {
		t.Fatalf("unexpected redeemed payload: %+v", redeemed)
	}

	// DB row is atomically burned (consumed_at set, ciphertext NULL).
	if got := countRows(t, env, `SELECT count(*) FROM ephemeral_secrets WHERE id=$1 AND consumed_at IS NOT NULL AND ciphertext IS NULL`, secretID); got != 1 {
		t.Fatalf("burned secret rows=%d, want 1", got)
	}

	// Second redeem fails with 404.
	if status, _, body := postAgentWithContext(t, env, issued.AccessToken, "room", roomID, "/api/agent/v1/secrets/"+secretID+"/redeem", nil); status != http.StatusNotFound {
		t.Fatalf("second redeem status=%d body=%s", status, body)
	}

	// Retention sweep removes consumed rows.
	if err := retention.Sweep(t.Context(), env.pool, retention.Core); err != nil {
		t.Fatalf("retention sweep failed: %v", err)
	}
	if got := countRows(t, env, `SELECT count(*) FROM ephemeral_secrets WHERE id=$1`, secretID); got != 0 {
		t.Fatalf("consumed secret rows after retention=%d, want 0", got)
	}
}

// TestSecretInputDeclineExpiryAndStorageUnavailable verifies declining via
// POST /v0/decisions/:id, rejecting expired cards with 410 Gone, and returning
// 503 when no secret encryption key is configured.
func TestSecretInputDeclineExpiryAndStorageUnavailable(t *testing.T) {
	allowParallelIntegrationTest(t)
	env, alice, issued, roomID := newAgentCLIIdentity(t, withConfig(func(cfg *config.Config) {
		cfg.ExternalApps.SecretEncryptionKey = base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{13}, 32))
	}))
	unique := strings.ReplaceAll(time.Now().Format("150405.000000000"), ".", "")

	// 1. Decline flow.
	status, _, body := postAgentWithContext(t, env, issued.AccessToken, "room", roomID, "/api/agent/v1/secret-requests", map[string]any{
		"invocation_id": mcpFileInvocationID("secret-decline-" + unique),
		"title":         "Prod DB Password",
		"purpose":       "Run migration",
		"field_label":   "Password",
	})
	if status != http.StatusOK {
		t.Fatalf("create decline card status=%d body=%s", status, body)
	}
	var declineCard struct {
		InteractionID string `json:"interaction_id"`
		MessageID     string `json:"message_id"`
	}
	decode(t, body, &declineCard)

	status, _, body = env.request(alice, http.MethodPost, "/v0/decisions/"+declineCard.InteractionID, map[string]any{
		"expected_version": 1,
		"decision":         "deny",
		"comment":          "Use staging instead",
	}, "secret-deny-"+unique)
	if status != http.StatusOK || !strings.Contains(string(body), `"status":"denied"`) {
		t.Fatalf("decline status=%d body=%s", status, body)
	}
	if status, _, body := env.request(alice, http.MethodPost, "/v0/decisions/"+declineCard.InteractionID+"/secret", map[string]any{
		"secret": "late-secret",
	}, "secret-after-deny-"+unique); status != http.StatusConflict {
		t.Fatalf("submit after decline status=%d body=%s", status, body)
	}

	// 2. Expired card returns 410 Gone and persists no ephemeral secret.
	status, _, body = postAgentWithContext(t, env, issued.AccessToken, "room", roomID, "/api/agent/v1/secret-requests", map[string]any{
		"invocation_id": mcpFileInvocationID("secret-expire-" + unique),
		"title":         "Expiring Token",
		"purpose":       "Test expiry",
		"field_label":   "Token",
	})
	if status != http.StatusOK {
		t.Fatalf("create expiry card status=%d body=%s", status, body)
	}
	var expireCard struct {
		InteractionID string `json:"interaction_id"`
	}
	decode(t, body, &expireCard)
	if _, err := env.pool.Exec(t.Context(), `UPDATE decisions SET expires_at=clock_timestamp()-interval '1 minute' WHERE id=$1`, expireCard.InteractionID); err != nil {
		t.Fatal(err)
	}
	if status, _, body := env.request(alice, http.MethodPost, "/v0/decisions/"+expireCard.InteractionID+"/secret", map[string]any{
		"secret": "too-late-token",
	}, "secret-expired-"+unique); status != http.StatusGone {
		t.Fatalf("submit expired status=%d body=%s", status, body)
	}
	if got := countRows(t, env, `SELECT count(*) FROM ephemeral_secrets WHERE decision_id=$1`, expireCard.InteractionID); got != 0 {
		t.Fatalf("expired card stored %d ephemeral secrets, want 0", got)
	}

	// 3. Without encryption key or seed, secret submission returns 503.
	unconfiguredEnv, unconfiguredAlice, unconfiguredCred, unconfiguredRoom := newAgentCLIIdentity(t, withConfig(func(cfg *config.Config) {
		cfg.ExternalApps.SecretEncryptionKey = ""
		cfg.EphemeralSecretKey = ""
	}))
	status, _, body = postAgentWithContext(t, unconfiguredEnv, unconfiguredCred.AccessToken, "room", unconfiguredRoom, "/api/agent/v1/secret-requests", map[string]any{
		"invocation_id": mcpFileInvocationID("secret-unconfigured-" + unique),
		"title":         "No Key Test",
		"purpose":       "Test 503",
		"field_label":   "Key",
	})
	if status != http.StatusOK {
		t.Fatalf("create unconfigured card status=%d body=%s", status, body)
	}
	var unconfiguredCard struct {
		InteractionID string `json:"interaction_id"`
	}
	decode(t, body, &unconfiguredCard)
	if status, _, body := unconfiguredEnv.request(unconfiguredAlice, http.MethodPost, "/v0/decisions/"+unconfiguredCard.InteractionID+"/secret", map[string]any{
		"secret": "blocked-without-key",
	}, "secret-503-"+unique); status != http.StatusServiceUnavailable {
		t.Fatalf("unconfigured storage status=%d body=%s", status, body)
	}
}

// TestSecretInputAlterEgoTaskScopeIsolation verifies that a delegated Task's
// AlterEgo can request and redeem a secret (including via the
// EphemeralSecretKey fallback) while the Room Meta or another Task cannot.
func TestSecretInputAlterEgoTaskScopeIsolation(t *testing.T) {
	allowParallelIntegrationTest(t)
	env, alice, issued, roomID := newAgentCLIIdentity(t, withConfig(func(cfg *config.Config) {
		cfg.ExternalApps.SecretEncryptionKey = ""
		cfg.EphemeralSecretKey = base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{17}, 32))
	}))
	unique := strings.ReplaceAll(time.Now().Format("150405.000000000"), ".", "")
	taskA := createDelegatedTask(t, env, issued, "secret-task-a-"+unique, "Configure Magpie", "Configure Magpie.", roomID)
	taskB := createDelegatedTask(t, env, issued, "secret-task-b-"+unique, "Other Task", "Other task.", roomID)

	status, _, body := postAgentWithContext(t, env, issued.AccessToken, "task", taskA.TaskID, "/api/agent/v1/secret-requests", map[string]any{
		"invocation_id": mcpFileInvocationID("secret-task-" + unique),
		"title":         "Task Magpie Key",
		"purpose":       "Write key in delegated task",
		"field_label":   "API Key",
		"target":        "~/.config/magpie/config.json",
	})
	if status != http.StatusOK {
		t.Fatalf("task secret request status=%d body=%s", status, body)
	}
	var created struct {
		InteractionID string `json:"interaction_id"`
	}
	decode(t, body, &created)

	const taskSecret = "sk-task-scoped-secret-xyz"
	if status, _, body := env.request(alice, http.MethodPost, "/v0/decisions/"+created.InteractionID+"/secret", map[string]any{
		"expected_version": 1,
		"secret":           taskSecret,
	}, "task-secret-submit-"+unique); status != http.StatusOK {
		t.Fatalf("submit task secret status=%d body=%s", status, body)
	}

	notice, err := typedcard.New(env.pool).HandOffDecision(t.Context(), created.InteractionID)
	if err != nil || notice.AlterEgoTaskID != taskA.TaskID {
		t.Fatalf("handoff notice=%+v err=%v", notice, err)
	}
	if strings.Contains(notice.Text, taskSecret) {
		t.Fatalf("alter-ego notice leaked plaintext secret")
	}
	secretID := extractSecretIDFromNotice(t, notice.Text)

	// Room Meta (no task ID) and another Task (taskB) cannot redeem taskA's secret.
	if status, _, body := postAgentWithContext(t, env, issued.AccessToken, "room", roomID, "/api/agent/v1/secrets/"+secretID+"/redeem", nil); status != http.StatusNotFound {
		t.Fatalf("room meta redeem of task secret status=%d body=%s", status, body)
	}
	if status, _, body := postAgentWithContext(t, env, issued.AccessToken, "task", taskB.TaskID, "/api/agent/v1/secrets/"+secretID+"/redeem", nil); status != http.StatusNotFound {
		t.Fatalf("other task redeem of task secret status=%d body=%s", status, body)
	}

	// Originating Task redeems once, then second redeem fails.
	status, _, redeemBody := postAgentWithContext(t, env, issued.AccessToken, "task", taskA.TaskID, "/api/agent/v1/secrets/"+secretID+"/redeem", nil)
	if status != http.StatusOK || !strings.Contains(string(redeemBody), taskSecret) {
		t.Fatalf("originating task redeem status=%d body=%s", status, redeemBody)
	}
	if status, _, body := postAgentWithContext(t, env, issued.AccessToken, "task", taskA.TaskID, "/api/agent/v1/secrets/"+secretID+"/redeem", nil); status != http.StatusNotFound {
		t.Fatalf("originating task second redeem status=%d body=%s", status, body)
	}
}
