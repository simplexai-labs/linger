package integration_test

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/flynn/noise"
	"github.com/riverqueue/river"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/config"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/mobilegateway"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/mobilepush"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/store"
	"golang.org/x/crypto/chacha20poly1305"
	"golang.org/x/crypto/curve25519"
	"golang.org/x/crypto/hkdf"
)

func openSealedPushPreview(t *testing.T, ct string, pushPriv, hostPub []byte, hostID, roomID, eventID, kind string) mobilepush.PreviewPayload {
	t.Helper()
	raw, err := base64.RawURLEncoding.DecodeString(ct)
	if err != nil {
		t.Fatalf("decode ct: %v", err)
	}
	if len(raw) < 1+32+chacha20poly1305.Overhead || raw[0] != mobilepush.PreviewEnvelopeVersion {
		t.Fatalf("bad envelope header len=%d ver=%x", len(raw), raw[0])
	}
	ekPub := raw[1:33]
	pushPub, err := curve25519.X25519(pushPriv, curve25519.Basepoint)
	if err != nil {
		t.Fatal(err)
	}
	dh1, err := curve25519.X25519(pushPriv, ekPub)
	if err != nil {
		t.Fatal(err)
	}
	dh2, err := curve25519.X25519(pushPriv, hostPub)
	if err != nil {
		t.Fatal(err)
	}
	ikm := append(append([]byte(nil), dh1...), dh2...)
	salt := append(append([]byte(nil), ekPub...), pushPub...)
	okm := make([]byte, chacha20poly1305.KeySize+chacha20poly1305.NonceSize)
	if _, err := io.ReadFull(hkdf.New(sha256.New, ikm, salt, []byte(mobilepush.PreviewHKDFInfo)), okm); err != nil {
		t.Fatal(err)
	}
	aead, err := chacha20poly1305.New(okm[:chacha20poly1305.KeySize])
	if err != nil {
		t.Fatal(err)
	}
	aad := []byte(hostID + "|" + roomID + "|" + eventID + "|" + kind)
	plain, err := aead.Open(nil, okm[chacha20poly1305.KeySize:], raw[33:], aad)
	if err != nil {
		t.Fatalf("decrypt preview: %v", err)
	}
	var payload mobilepush.PreviewPayload
	if err := json.Unmarshal(plain, &payload); err != nil {
		t.Fatalf("unmarshal preview: %v", err)
	}
	return payload
}

func TestMobilePushGroupModesRoomOverrideAndEncryptedPreview(t *testing.T) {
	allowParallelIntegrationTest(t)
	ctx := t.Context()

	var mu sync.Mutex
	type pushCall struct {
		Grant      string            `json:"grant"`
		Kind       string            `json:"kind"`
		Handle     mobilepush.Handle `json:"handle"`
		Ciphertext string            `json:"ciphertext"`
	}
	var calls []pushCall
	pushServer := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req pushCall
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("decode push send: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		mu.Lock()
		calls = append(calls, req)
		mu.Unlock()
		w.WriteHeader(http.StatusAccepted)
	}))
	defer pushServer.Close()

	secret := make([]byte, 32)
	_, _ = rand.Read(secret)
	staticKey, err := mobilegateway.NewStaticKey(secret)
	if err != nil {
		t.Fatal(err)
	}
	settings := config.ForTest()
	settings.Mobile = config.MobileConfig{
		StaticKeySecret: secret,
		LANAddress:      "127.0.0.1:0",
		PushServiceURL:  pushServer.URL,
	}
	env := newPersistentSessionEnvWithConfig(t, settings)
	alice := env.login("alice", alicePassword)

	code := waitForPairingCode(t, env, alice)
	hostKey, err := base64.RawURLEncoding.DecodeString(code.HostKey)
	if err != nil {
		t.Fatal(err)
	}
	phoneStatic, err := noise.DH25519.GenerateKeypair(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	phone := dialMobilePhone(t, code.LAN[0], hostKey, phoneStatic, map[string]any{
		"type": "pair", "invite": code.Invite, "name": "Push iPhone", "platform": "ios",
	})
	phoneID, _ := phone.hello["phone_id"].(string)
	if status, _, body := env.request(alice, http.MethodPost, "/v0/me/phones/"+phoneID+"/approve", nil, ""); status != http.StatusNoContent {
		t.Fatalf("approve = %d %s", status, body)
	}
	phone.awaitControl("approved")

	// 1. GET /v0/me/phone/push-preferences defaults & browser 403.
	if status, _, _ := env.request(alice, http.MethodGet, "/v0/me/phone/push-preferences", nil, ""); status != http.StatusForbidden {
		t.Fatalf("browser GET push-preferences = %d, want 403", status)
	}
	status, body, _ := phone.do(http.MethodGet, "/v0/me/phone/push-preferences", nil)
	if status != http.StatusOK {
		t.Fatalf("phone GET push-preferences = %d %s", status, body)
	}
	var prefs struct {
		Replies        bool   `json:"replies"`
		Decisions      bool   `json:"decisions"`
		WhenActive     bool   `json:"when_active"`
		GroupMode      string `json:"group_mode"`
		PreviewEnabled bool   `json:"preview_enabled"`
		Language       string `json:"language"`
	}
	decode(t, body, &prefs)
	if !prefs.Replies || !prefs.Decisions || prefs.WhenActive || prefs.GroupMode != "mentions" || prefs.PreviewEnabled || prefs.Language != "en" {
		t.Fatalf("unexpected default preferences: %+v", prefs)
	}

	// 2. Register push grant with dedicated push_public_key + zh-CN language.
	pushPriv := make([]byte, 32)
	_, _ = rand.Read(pushPriv)
	pushPub, err := curve25519.X25519(pushPriv, curve25519.Basepoint)
	if err != nil {
		t.Fatal(err)
	}
	pushPubB64 := base64.RawURLEncoding.EncodeToString(pushPub)
	if status, body, _ := phone.do(http.MethodPut, "/v0/me/phone/push-grant", map[string]any{
		"grant":           "grant-1",
		"service_url":     pushServer.URL,
		"push_public_key": pushPubB64,
		"language":        "zh-CN",
	}); status != http.StatusNoContent {
		t.Fatalf("PUT push-grant = %d %s", status, body)
	}

	// 3. Updating group_mode without push_public_key preserves the stored key.
	if status, body, _ := phone.do(http.MethodPut, "/v0/me/phone/push-preferences", map[string]any{
		"replies": true, "decisions": true, "when_active": false, "group_mode": "all",
	}); status != http.StatusNoContent {
		t.Fatalf("PUT push-preferences = %d %s", status, body)
	}
	status, body, _ = phone.do(http.MethodGet, "/v0/me/phone/push-preferences", nil)
	if status != http.StatusOK {
		t.Fatalf("GET push-preferences after update = %d %s", status, body)
	}
	decode(t, body, &prefs)
	if prefs.GroupMode != "all" || !prefs.PreviewEnabled || prefs.Language != "zh-CN" {
		t.Fatalf("preferences after omitted push_public_key = %+v", prefs)
	}

	// Clearing push_public_key via null turns off preview without dropping grant.
	if status, body, _ := phone.do(http.MethodPut, "/v0/me/phone/push-preferences", map[string]any{
		"replies": true, "decisions": true, "when_active": false, "group_mode": "mentions", "push_public_key": nil,
	}); status != http.StatusNoContent {
		t.Fatalf("PUT push-preferences clear key = %d %s", status, body)
	}
	status, body, _ = phone.do(http.MethodGet, "/v0/me/phone/push-preferences", nil)
	if status != http.StatusOK {
		t.Fatalf("GET push-preferences after clear = %d %s", status, body)
	}
	decode(t, body, &prefs)
	if prefs.GroupMode != "mentions" || prefs.PreviewEnabled {
		t.Fatalf("preferences after clearing push_public_key = %+v", prefs)
	}
	// Restore key via push-preferences.
	if status, body, _ := phone.do(http.MethodPut, "/v0/me/phone/push-preferences", map[string]any{
		"replies": true, "decisions": true, "when_active": false, "push_public_key": pushPubB64,
	}); status != http.StatusNoContent {
		t.Fatalf("PUT push-preferences restore key = %d %s", status, body)
	}

	// 4. Per-Room push_mode CRUD on collaboration Room + Room/RoomListItem projection.
	roomID := env.createRoom(alice, acmeTenant, "牛马工厂", "push-mode-collab-room")
	// Empty body rejected.
	if status, _, _ := phone.do(http.MethodPut, "/v0/rooms/"+roomID+"/push-mode", map[string]any{}); status != http.StatusBadRequest {
		t.Fatalf("empty push-mode body = %d, want 400", status)
	}
	// Set to "all".
	status, body, _ = phone.do(http.MethodPut, "/v0/rooms/"+roomID+"/push-mode", map[string]any{"push_mode": "all"})
	if status != http.StatusOK || !strings.Contains(string(body), `"push_mode":"all"`) {
		t.Fatalf("PUT push-mode all = %d %s", status, body)
	}
	// Verify GET /v0/rooms/{roomId} and GET /v0/tenants/{tenantId}/rooms include push_mode.
	status, body, _ = phone.do(http.MethodGet, "/v0/rooms/"+roomID, nil)
	if status != http.StatusOK || !strings.Contains(string(body), `"push_mode":"all"`) {
		t.Fatalf("GET room missing push_mode = %d %s", status, body)
	}
	status, body, _ = phone.do(http.MethodGet, "/v0/tenants/"+acmeTenant+"/rooms", nil)
	if status != http.StatusOK || !strings.Contains(string(body), `"push_mode":"all"`) {
		t.Fatalf("list rooms missing push_mode = %d %s", status, body)
	}
	// Clear back to global default (null -> omitted from JSON).
	status, body, _ = phone.do(http.MethodPut, "/v0/rooms/"+roomID+"/push-mode", map[string]any{"push_mode": nil})
	if status != http.StatusOK || strings.Contains(string(body), `"push_mode"`) {
		t.Fatalf("PUT push-mode null = %d %s", status, body)
	}
	status, body, _ = phone.do(http.MethodGet, "/v0/rooms/"+roomID, nil)
	if status != http.StatusOK || strings.Contains(string(body), `"push_mode"`) {
		t.Fatalf("GET room after null still has push_mode = %d %s", status, body)
	}
	// Non-member Room returns 404.
	if status, _, _ := phone.do(http.MethodPut, "/v0/rooms/room_does_not_exist/push-mode", map[string]any{"push_mode": "mute"}); status != http.StatusNotFound {
		t.Fatalf("unknown room push-mode = %d, want 404", status)
	}

	// Direct Room rejects per-room push_mode writes with 400.
	direct := requestDirectRoom(alice, env.server.URL, "actor_acme_official")
	if direct.err != nil || direct.roomID == "" {
		t.Fatalf("direct room = %+v", direct)
	}
	if status, _, body := env.request(alice, http.MethodPut, "/v0/rooms/"+direct.roomID+"/push-mode", map[string]any{"push_mode": "mute"}, ""); status != http.StatusBadRequest {
		t.Fatalf("direct room push-mode = %d %s, want 400", status, body)
	}

	// 5. SQL trigger rules + encrypted preview delivery:
	//    Create a Human message and an Agent reply referencing it via reply_to_message_id.
	var aliceActorID string
	if err := env.pool.QueryRow(ctx, `SELECT id FROM actors WHERE tenant_id=$1 AND kind='human' LIMIT 1`, acmeTenant).Scan(&aliceActorID); err != nil {
		t.Fatal(err)
	}
	const agentActorID = "actor_acme_official"
	if status, body := putRoomMember(t, env, alice, roomID, agentActorID, "member"); status != http.StatusOK {
		t.Fatalf("add official agent = %d %s", status, body)
	}
	var agentName string
	if err := env.pool.QueryRow(ctx, `SELECT display_name FROM actors WHERE id=$1`, agentActorID).Scan(&agentName); err != nil {
		t.Fatal(err)
	}
	env.createMessage(alice, roomID, "请帮我看一下锁屏推送", "push-human-msg")
	var humanMsgID string
	if err := env.pool.QueryRow(ctx, `SELECT id FROM messages WHERE room_id=$1 AND author_actor_id=$2 ORDER BY created_at DESC LIMIT 1`, roomID, aliceActorID).Scan(&humanMsgID); err != nil {
		t.Fatal(err)
	}

	const replyMsgID = "message_agent_reply_push_1"
	const replyEventID = "event_agent_reply_push_1"
	if _, err := env.pool.Exec(ctx, `
		UPDATE rooms SET next_room_seq = next_room_seq + 1 WHERE id = $1`, roomID); err != nil {
		t.Fatal(err)
	}
	var nextSeq int64
	if err := env.pool.QueryRow(ctx, `SELECT next_room_seq FROM rooms WHERE id = $1`, roomID).Scan(&nextSeq); err != nil {
		t.Fatal(err)
	}
	occurred := time.Now().Add(-mobilepush.ReplyDelay - time.Second)
	if _, err := env.pool.Exec(ctx, `
		INSERT INTO messages (id, tenant_id, room_id, author_actor_id, body, segments, message_kind, room_seq, reply_to_message_id, continues, created_at)
		VALUES ($1, $2, $3, $4, $5, '[]'::jsonb, 'conversation', $6, $7, false, $8)`,
		replyMsgID, acmeTenant, roomID, agentActorID, "已经查完并冻结方案", nextSeq, humanMsgID, occurred); err != nil {
		t.Fatal(err)
	}
	if _, err := env.pool.Exec(ctx, `
		INSERT INTO room_events (event_id, tenant_id, room_id, room_seq, event_type, actor_id, resource_type, resource_id, occurred_at)
		VALUES ($1, $2, $3, $4, 'message.created', $5, 'message', $6, $7)`,
		replyEventID, acmeTenant, roomID, nextSeq, agentActorID, replyMsgID, occurred); err != nil {
		t.Fatal(err)
	}

	// Verify GetMobilePushMessage populates replied_actor_ids with Alice.
	facts, err := store.New(env.pool).GetMobilePushMessage(ctx, replyEventID)
	if err != nil {
		t.Fatal(err)
	}
	if len(facts.RepliedActorIds) != 1 || facts.RepliedActorIds[0] != aliceActorID {
		t.Fatalf("replied_actor_ids = %v, want [%s]", facts.RepliedActorIds, aliceActorID)
	}

	// Run Worker directly and verify E2EE preview decrypts cleanly with zh-CN [回复你].
	worker := mobilepush.NewWorker(env.pool, staticKey.HostID(), pushServer.Client(), slog.Default(), nil)
	worker.SetStaticDH(staticKey.DH)
	if err := worker.Work(ctx, &river.Job[mobilepush.Args]{
		Args: mobilepush.Args{EventID: replyEventID, TenantID: acmeTenant},
	}); err != nil {
		t.Fatalf("worker.Work: %v", err)
	}
	mu.Lock()
	gotCalls := append([]pushCall(nil), calls...)
	mu.Unlock()
	if len(gotCalls) != 1 {
		t.Fatalf("push calls = %d, want 1", len(gotCalls))
	}
	if gotCalls[0].Kind != mobilepush.KindMessage || gotCalls[0].Ciphertext == "" {
		t.Fatalf("unexpected push call: %+v", gotCalls[0])
	}
	preview := openSealedPushPreview(t, gotCalls[0].Ciphertext, pushPriv, hostKey,
		staticKey.HostID(), roomID, replyEventID, mobilepush.KindMessage)
	wantBody := "[回复你] " + agentName + "：已经查完并冻结方案"
	if preview.Title != "牛马工厂" || preview.Subtitle != "" || preview.Body != wantBody {
		t.Fatalf("decrypted preview = %+v, want title=牛马工厂 body=%q", preview, wantBody)
	}

	// 6. Multi-Agent group chat isolation:
	//    - A concurrent running Run belonging to Agent B must not mark Agent A's
	//      finished reply as run_active.
	//    - A later message from Agent B must not supersede Agent A's message.
	//    - A later continues=true message from Agent A must not supersede it.
	//    - A later message from Agent A that does NOT address Alice must NOT
	//      supersede Agent A's earlier reply to Alice (prevents dropped mentions/replies).
	//    - A later non-continuing message from Agent A that STILL addresses Alice
	//      DOES supersede it.
	const secondAgentID = "actor_push_second_agent"
	if _, err := env.pool.Exec(ctx, `
		INSERT INTO actors (id, tenant_id, kind, display_name)
		VALUES ($1, $2, 'agent', 'Reviewer Agent')
		ON CONFLICT (id) DO NOTHING`, secondAgentID, acmeTenant); err != nil {
		t.Fatal(err)
	}
	if _, err := env.pool.Exec(ctx, `
		INSERT INTO agent_registrations (
			actor_id, tenant_id, agent_management_id, status, instructions, runtime_model,
			created_by_actor_id, computer_id, local_runtime_type, workspace_grant_id, visibility_scope
		)
		VALUES ($1, $2, 'mgmt_push_agent_b', 'active', 'Review push rules.', 'gpt-5',
			$3, 'computer_acme_alice', 'codex', 'grant_files', 'workspace')
		ON CONFLICT (actor_id) DO NOTHING`, secondAgentID, acmeTenant, aliceActorID); err != nil {
		t.Fatal(err)
	}
	if status, body := putRoomMember(t, env, alice, roomID, secondAgentID, "member"); status != http.StatusOK {
		t.Fatalf("add second agent = %d %s", status, body)
	}
	if _, err := env.pool.Exec(ctx, `
		INSERT INTO agent_execution_contexts (
			context_key, tenant_id, context_kind, room_id, room_kind,
			agent_management_id, agent_actor_id, membership_epoch_id, target_residency
		)
		SELECT 'ctx_push_agent_b_' || membership.room_id, membership.tenant_id, 'meta',
		       membership.room_id, 'collaboration', 'mgmt_push_agent_b',
		       membership.actor_id, membership.membership_epoch_id, 'active'
		FROM active_room_members membership
		WHERE membership.room_id = $1 AND membership.actor_id = $2
		ON CONFLICT (agent_actor_id, room_id) WHERE (context_kind = 'meta' AND room_id IS NOT NULL) DO NOTHING`,
		roomID, secondAgentID); err != nil {
		t.Fatal(err)
	}
	var secondCtxKey string
	if err := env.pool.QueryRow(ctx, `
		SELECT context_key FROM agent_execution_contexts
		WHERE agent_actor_id = $1 AND room_id = $2 AND context_kind = 'meta'`,
		secondAgentID, roomID).Scan(&secondCtxKey); err != nil {
		t.Fatal(err)
	}
	if _, err := env.pool.Exec(ctx, `
		INSERT INTO agent_local_runs (run_id, context_key, status, started_at, status_room_id)
		VALUES ('run_push_agent_b', $1, 'running', now(), $2)`, secondCtxKey, roomID); err != nil {
		t.Fatal(err)
	}
	// Agent B posts a later message in the same Room.
	nextSeq++
	if _, err := env.pool.Exec(ctx, `UPDATE rooms SET next_room_seq = $2 WHERE id = $1`, roomID, nextSeq); err != nil {
		t.Fatal(err)
	}
	if _, err := env.pool.Exec(ctx, `
		INSERT INTO messages (id, tenant_id, room_id, author_actor_id, body, segments, message_kind, room_seq, continues, created_at)
		VALUES ('message_agent_b_later', $1, $2, $3, 'Agent B update', '[]'::jsonb, 'conversation', $4, false, now())`,
		acmeTenant, roomID, secondAgentID, nextSeq); err != nil {
		t.Fatal(err)
	}
	if _, err := env.pool.Exec(ctx, `
		INSERT INTO room_events (event_id, tenant_id, room_id, room_seq, event_type, actor_id, resource_type, resource_id, occurred_at)
		VALUES ('event_agent_b_later', $1, $2, $3, 'message.created', $4, 'message', 'message_agent_b_later', now())`,
		acmeTenant, roomID, nextSeq, secondAgentID); err != nil {
		t.Fatal(err)
	}
	// Agent A posts a continuing ack later.
	nextSeq++
	if _, err := env.pool.Exec(ctx, `UPDATE rooms SET next_room_seq = $2 WHERE id = $1`, roomID, nextSeq); err != nil {
		t.Fatal(err)
	}
	if _, err := env.pool.Exec(ctx, `
		INSERT INTO messages (id, tenant_id, room_id, author_actor_id, body, segments, message_kind, room_seq, continues, created_at)
		VALUES ('message_agent_a_cont', $1, $2, $3, 'On it...', '[]'::jsonb, 'conversation', $4, true, now())`,
		acmeTenant, roomID, agentActorID, nextSeq); err != nil {
		t.Fatal(err)
	}
	if _, err := env.pool.Exec(ctx, `
		INSERT INTO room_events (event_id, tenant_id, room_id, room_seq, event_type, actor_id, resource_type, resource_id, occurred_at)
		VALUES ('event_agent_a_cont', $1, $2, $3, 'message.created', $4, 'message', 'message_agent_a_cont', now())`,
		acmeTenant, roomID, nextSeq, agentActorID); err != nil {
		t.Fatal(err)
	}
	// Agent A posts a later message addressed only to peers (NOT Alice).
	nextSeq++
	if _, err := env.pool.Exec(ctx, `UPDATE rooms SET next_room_seq = $2 WHERE id = $1`, roomID, nextSeq); err != nil {
		t.Fatal(err)
	}
	if _, err := env.pool.Exec(ctx, `
		INSERT INTO messages (id, tenant_id, room_id, author_actor_id, body, segments, message_kind, room_seq, continues, created_at)
		VALUES ('message_agent_a_peer', $1, $2, $3, 'FYI to Reviewer Agent', '[]'::jsonb, 'conversation', $4, false, now())`,
		acmeTenant, roomID, agentActorID, nextSeq); err != nil {
		t.Fatal(err)
	}
	if _, err := env.pool.Exec(ctx, `
		INSERT INTO room_events (event_id, tenant_id, room_id, room_seq, event_type, actor_id, resource_type, resource_id, occurred_at)
		VALUES ('event_agent_a_peer', $1, $2, $3, 'message.created', $4, 'message', 'message_agent_a_peer', now())`,
		acmeTenant, roomID, nextSeq, agentActorID); err != nil {
		t.Fatal(err)
	}
	factsIsolated, err := store.New(env.pool).GetMobilePushMessage(ctx, replyEventID)
	if err != nil {
		t.Fatal(err)
	}
	if factsIsolated.RunActive {
		t.Fatal("Agent B's running Run marked Agent A's reply as run_active")
	}
	if factsIsolated.Superseded {
		t.Fatal("Agent B's message, Agent A's continuing message, or Agent A's unrelated peer message superseded Agent A's reply to Alice")
	}
	// Agent A posts a later non-continuing reply that ALSO addresses Alice -> now superseded is true.
	nextSeq++
	if _, err := env.pool.Exec(ctx, `UPDATE rooms SET next_room_seq = $2 WHERE id = $1`, roomID, nextSeq); err != nil {
		t.Fatal(err)
	}
	if _, err := env.pool.Exec(ctx, `
		INSERT INTO messages (id, tenant_id, room_id, author_actor_id, body, segments, message_kind, room_seq, reply_to_message_id, continues, created_at)
		VALUES ('message_agent_a_final2', $1, $2, $3, 'Updated final for Alice', '[]'::jsonb, 'conversation', $4, $5, false, now())`,
		acmeTenant, roomID, agentActorID, nextSeq, humanMsgID); err != nil {
		t.Fatal(err)
	}
	if _, err := env.pool.Exec(ctx, `
		INSERT INTO room_events (event_id, tenant_id, room_id, room_seq, event_type, actor_id, resource_type, resource_id, occurred_at)
		VALUES ('event_agent_a_final2', $1, $2, $3, 'message.created', $4, 'message', 'message_agent_a_final2', now())`,
		acmeTenant, roomID, nextSeq, agentActorID); err != nil {
		t.Fatal(err)
	}
	factsSuperseded, err := store.New(env.pool).GetMobilePushMessage(ctx, replyEventID)
	if err != nil {
		t.Fatal(err)
	}
	if !factsSuperseded.Superseded {
		t.Fatal("later non-continuing message from same Agent still addressing Alice did not supersede earlier reply")
	}

	// 7. Thread rooted at Alice's message rejects direct push-mode writes (400),
	//    inherits parent collaboration Room's push_mode, and includes Alice in
	//    replied_actor_ids.
	status, _, body = env.request(alice, http.MethodPost, "/v0/rooms/"+roomID+"/messages/"+humanMsgID+"/thread", map[string]any{}, "push-thread-create")
	if status != http.StatusOK && status != http.StatusCreated {
		t.Fatalf("create thread = %d %s", status, body)
	}
	var threadResp struct {
		Room struct {
			ID string `json:"id"`
		} `json:"room"`
	}
	decode(t, body, &threadResp)
	threadID := threadResp.Room.ID
	if threadID == "" {
		t.Fatalf("create thread returned empty room id: %s", body)
	}
	if status, _, _ := phone.do(http.MethodPut, "/v0/rooms/"+threadID+"/push-mode", map[string]any{"push_mode": "mute"}); status != http.StatusBadRequest {
		t.Fatalf("PUT thread push-mode = %d, want 400", status)
	}
	if status, body, _ := phone.do(http.MethodPut, "/v0/rooms/"+roomID+"/push-mode", map[string]any{"push_mode": "mute"}); status != http.StatusOK {
		t.Fatalf("PUT parent push-mode mute = %d %s", status, body)
	}
	threadTargets, err := store.New(env.pool).ListPushTargetsForRoom(ctx, store.ListPushTargetsForRoomParams{
		TenantID: acmeTenant, RoomID: threadID,
	})
	if err != nil || len(threadTargets) != 1 || threadTargets[0].RoomPushMode != "mute" {
		t.Fatalf("thread targets = %+v, err = %v; want inherited room_push_mode=mute", threadTargets, err)
	}
	if _, err := env.pool.Exec(ctx, `UPDATE rooms SET next_room_seq = next_room_seq + 1 WHERE id = $1`, threadID); err != nil {
		t.Fatal(err)
	}
	var threadSeq int64
	if err := env.pool.QueryRow(ctx, `SELECT next_room_seq FROM rooms WHERE id = $1`, threadID).Scan(&threadSeq); err != nil {
		t.Fatal(err)
	}
	if _, err := env.pool.Exec(ctx, `
		INSERT INTO messages (id, tenant_id, room_id, author_actor_id, body, segments, message_kind, room_seq, continues, created_at)
		VALUES ('message_thread_agent_reply', $1, $2, $3, 'Thread reply', '[]'::jsonb, 'conversation', $4, false, now())`,
		acmeTenant, threadID, agentActorID, threadSeq); err != nil {
		t.Fatal(err)
	}
	if _, err := env.pool.Exec(ctx, `
		INSERT INTO room_events (event_id, tenant_id, room_id, room_seq, event_type, actor_id, resource_type, resource_id, occurred_at)
		VALUES ('event_thread_agent_reply', $1, $2, $3, 'message.created', $4, 'message', 'message_thread_agent_reply', now())`,
		acmeTenant, threadID, threadSeq, agentActorID); err != nil {
		t.Fatal(err)
	}
	threadFacts, err := store.New(env.pool).GetMobilePushMessage(ctx, "event_thread_agent_reply")
	if err != nil {
		t.Fatal(err)
	}
	if len(threadFacts.RepliedActorIds) != 1 || threadFacts.RepliedActorIds[0] != aliceActorID {
		t.Fatalf("thread replied_actor_ids = %v, want [%s]", threadFacts.RepliedActorIds, aliceActorID)
	}
	if threadFacts.RoomName != "牛马工厂" {
		t.Fatalf("thread room_name = %q, want parent name 牛马工厂", threadFacts.RoomName)
	}

	// 8. Leaving the Room removes Alice from ListPushTargetsForRoom.
	if status, _, body := env.request(alice, http.MethodPut, "/v0/rooms/"+roomID+"/participation", map[string]any{"status": "left"}, "push-mode-leave"); status != http.StatusOK {
		t.Fatalf("leave room = %d %s", status, body)
	}
	targets, err := store.New(env.pool).ListPushTargetsForRoom(ctx, store.ListPushTargetsForRoomParams{
		TenantID: acmeTenant, RoomID: roomID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(targets) != 0 {
		t.Fatalf("left member still returned in ListPushTargetsForRoom: %d", len(targets))
	}
}
