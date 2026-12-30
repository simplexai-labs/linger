package integration_test

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/flynn/noise"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/agentruntimestate"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/config"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/jobs"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/messagecreation"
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
	roomID := env.createRoom(alice, acmeTenant, "\u725b\u9a6c\u5de5\u5382", "push-mode-collab-room")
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
	env.createMessage(alice, roomID, "\u8bf7\u5e2e\u6211\u770b\u4e00\u4e0b\u9501\u5c4f\u63a8\u9001", "push-human-msg")
	var humanMsgID string
	if err := env.pool.QueryRow(ctx, `SELECT id FROM messages WHERE room_id=$1 AND author_actor_id=$2 ORDER BY created_at DESC LIMIT 1`, roomID, aliceActorID).Scan(&humanMsgID); err != nil {
		t.Fatal(err)
	}

	seedPushMessage := func(targetRoomID, authorID, text, replyToID string, continues bool) (msgID, eventID string) {
		t.Helper()
		tx, err := env.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		queries := store.New(tx)
		author, err := queries.GetActor(ctx, store.GetActorParams{ID: authorID, TenantID: acmeTenant})
		if err != nil {
			t.Fatal(err)
		}
		content, err := messagecreation.Normalize([]messagecreation.Segment{{Type: "text", Content: text}})
		if err != nil {
			t.Fatal(err)
		}
		created, err := messagecreation.Create(ctx, queries, messagecreation.Draft{
			TenantID:         acmeTenant,
			RoomID:           targetRoomID,
			Author:           author,
			Content:          content,
			ReplyToMessageID: replyToID,
			Continues:        continues,
		})
		if err != nil {
			t.Fatalf("messagecreation.Create: %v", err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		var evID string
		if err := env.pool.QueryRow(ctx, `SELECT event_id FROM room_events WHERE room_id=$1 AND resource_id=$2 AND event_type='message.created'`,
			targetRoomID, created.Message.ID).Scan(&evID); err != nil {
			t.Fatal(err)
		}
		return created.Message.ID, evID
	}

	_, replyEventID := seedPushMessage(roomID, agentActorID, "\u5df2\u7ecf\u67e5\u5b8c\u5e76\u51bb\u7ed3\u65b9\u6848", humanMsgID, false)
	occurred := time.Now().Add(-mobilepush.ReplyDelay - time.Second)
	if _, err := env.pool.Exec(ctx, `UPDATE room_events SET occurred_at = $1 WHERE event_id = $2`, occurred, replyEventID); err != nil {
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

	// Run Worker directly and verify E2EE preview decrypts cleanly with zh-CN [\u56de\u590d\u4f60].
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
	wantBody := "[\u56de\u590d\u4f60] " + agentName + "\uff1a\u5df2\u7ecf\u67e5\u5b8c\u5e76\u51bb\u7ed3\u65b9\u6848"
	if preview.Title != "\u725b\u9a6c\u5de5\u5382" || preview.Subtitle != "" || preview.Body != wantBody {
		t.Fatalf("decrypted preview = %+v, want title=\u725b\u9a6c\u5de5\u5382 body=%q", preview, wantBody)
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
		INSERT INTO actors (id, tenant_id, kind, display_name, handle)
		VALUES ($1, $2, 'agent', 'Reviewer Agent', '@reviewer')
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
	seedPushMessage(roomID, secondAgentID, "Agent B update", "", false)
	// Agent A posts a continuing ack later.
	seedPushMessage(roomID, agentActorID, "On it...", "", true)
	// Agent A posts a later message addressed only to peers (NOT Alice).
	seedPushMessage(roomID, agentActorID, "FYI to Reviewer Agent", "", false)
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
	seedPushMessage(roomID, agentActorID, "Updated final for Alice", humanMsgID, false)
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
	_, threadEventID := seedPushMessage(threadID, agentActorID, "Thread reply", "", false)
	threadFacts, err := store.New(env.pool).GetMobilePushMessage(ctx, threadEventID)
	if err != nil {
		t.Fatal(err)
	}
	if len(threadFacts.RepliedActorIds) != 1 || threadFacts.RepliedActorIds[0] != aliceActorID {
		t.Fatalf("thread replied_actor_ids = %v, want [%s]", threadFacts.RepliedActorIds, aliceActorID)
	}
	if threadFacts.RoomName != "\u725b\u9a6c\u5de5\u5382" {
		t.Fatalf("thread room_name = %q, want parent name \u725b\u9a6c\u5de5\u5382", threadFacts.RoomName)
	}

	// 7b. Thread under a direct Room inherits direct_human_actor_id /
	//     direct_agent_actor_id from its parent direct Room so direct-chat
	//     Thread replies always alert even under global push_group_mode=none
	//     and render with the direct-chat preview format.
	directRootMsgID, _ := seedPushMessage(direct.roomID, agentActorID, "Agent started a topic", "", false)
	status, _, body = env.request(alice, http.MethodPost, "/v0/rooms/"+direct.roomID+"/messages/"+directRootMsgID+"/thread", map[string]any{}, "push-direct-thread-create")
	if status != http.StatusOK && status != http.StatusCreated {
		t.Fatalf("create direct thread = %d %s", status, body)
	}
	var directThreadResp struct {
		Room struct {
			ID string `json:"id"`
		} `json:"room"`
	}
	decode(t, body, &directThreadResp)
	directThreadID := directThreadResp.Room.ID
	if directThreadID == "" {
		t.Fatalf("create direct thread returned empty room id: %s", body)
	}
	if status, body, _ := phone.do(http.MethodPut, "/v0/me/phone/push-preferences", map[string]any{
		"replies": true, "decisions": true, "when_active": false, "group_mode": "none",
	}); status != http.StatusNoContent {
		t.Fatalf("PUT push-preferences group_mode=none = %d %s", status, body)
	}
	_, directThreadEvID := seedPushMessage(directThreadID, agentActorID, "Direct thread follow-up", "", false)
	if _, err := env.pool.Exec(ctx, `UPDATE room_events SET occurred_at = $1 WHERE event_id = $2`,
		time.Now().Add(-mobilepush.ReplyDelay-time.Second), directThreadEvID); err != nil {
		t.Fatal(err)
	}
	directThreadFacts, err := store.New(env.pool).GetMobilePushMessage(ctx, directThreadEvID)
	if err != nil {
		t.Fatal(err)
	}
	if directThreadFacts.DirectHumanActorID != aliceActorID || !directThreadFacts.FromDirectAgent {
		t.Fatalf("direct thread facts: direct_human=%q from_direct_agent=%t, want %q/true",
			directThreadFacts.DirectHumanActorID, directThreadFacts.FromDirectAgent, aliceActorID)
	}
	mu.Lock()
	calls = nil
	mu.Unlock()
	if err := worker.Work(ctx, &river.Job[mobilepush.Args]{Args: mobilepush.Args{EventID: directThreadEvID, TenantID: acmeTenant}}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	directThreadCalls := append([]pushCall(nil), calls...)
	mu.Unlock()
	if len(directThreadCalls) != 1 || directThreadCalls[0].Kind != mobilepush.KindMessage {
		t.Fatalf("direct thread under group_mode=none calls = %+v, want 1 message push", directThreadCalls)
	}
	directThreadPreview := openSealedPushPreview(t, directThreadCalls[0].Ciphertext, pushPriv, hostKey,
		staticKey.HostID(), directThreadID, directThreadEvID, mobilepush.KindMessage)
	if directThreadPreview.Title != agentName || directThreadPreview.Subtitle != "" || directThreadPreview.Body != "Direct thread follow-up" {
		t.Fatalf("direct thread preview = %+v, want direct format (title=%q subtitle='' body='Direct thread follow-up')", directThreadPreview, agentName)
	}
	_, _ = seedPushMessage(directThreadID, agentActorID, "Newer direct thread reply", "", false)
	directThreadSuperseded, err := store.New(env.pool).GetMobilePushMessage(ctx, directThreadEvID)
	if err != nil {
		t.Fatal(err)
	}
	if !directThreadSuperseded.Superseded {
		t.Fatal("later direct-thread Agent reply did not supersede earlier direct-thread message")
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

func TestMobilePushTakeoverDedupeNonBlockingFilterAndMilestones(t *testing.T) {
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
	drainCalls := func() []pushCall {
		mu.Lock()
		defer mu.Unlock()
		out := append([]pushCall(nil), calls...)
		calls = nil
		return out
	}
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
		"type": "pair", "invite": code.Invite, "name": "Milestone iPhone", "platform": "ios",
	})
	phoneID, _ := phone.hello["phone_id"].(string)
	if status, _, body := env.request(alice, http.MethodPost, "/v0/me/phones/"+phoneID+"/approve", nil, ""); status != http.StatusNoContent {
		t.Fatalf("approve = %d %s", status, body)
	}
	phone.awaitControl("approved")

	pushPriv := make([]byte, 32)
	_, _ = rand.Read(pushPriv)
	pushPub, err := curve25519.X25519(pushPriv, curve25519.Basepoint)
	if err != nil {
		t.Fatal(err)
	}
	if status, body, _ := phone.do(http.MethodPut, "/v0/me/phone/push-grant", map[string]any{
		"grant":           "grant-milestone",
		"service_url":     pushServer.URL,
		"push_public_key": base64.RawURLEncoding.EncodeToString(pushPub),
		"language":        "zh-CN",
	}); status != http.StatusNoContent {
		t.Fatalf("PUT push-grant = %d %s", status, body)
	}

	var aliceActorID string
	if err := env.pool.QueryRow(ctx, `SELECT id FROM actors WHERE tenant_id=$1 AND kind='human' LIMIT 1`, acmeTenant).Scan(&aliceActorID); err != nil {
		t.Fatal(err)
	}
	const agentActorID = "actor_acme_official"
	var agentName string
	if err := env.pool.QueryRow(ctx, `SELECT display_name FROM actors WHERE id=$1`, agentActorID).Scan(&agentName); err != nil {
		t.Fatal(err)
	}

	direct := requestDirectRoom(alice, env.server.URL, agentActorID)
	if direct.err != nil || direct.roomID == "" {
		t.Fatalf("direct room = %+v", direct)
	}
	groupRoomID := env.createRoom(alice, acmeTenant, "\u725b\u9a6c\u5de5\u5382", "milestone-group-room")
	if status, body := putRoomMember(t, env, alice, groupRoomID, agentActorID, "member"); status != http.StatusOK {
		t.Fatalf("add official agent = %d %s", status, body)
	}

	seedDecisionMsg := func(roomID, decisionID, kind, viewJSON string) string {
		t.Helper()
		tx, err := env.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		q := store.New(tx)
		author, err := q.GetActor(ctx, store.GetActorParams{ID: agentActorID, TenantID: acmeTenant})
		if err != nil {
			t.Fatal(err)
		}
		content, err := messagecreation.Normalize([]messagecreation.Segment{{Type: "text", Content: "Action needed"}})
		if err != nil {
			t.Fatal(err)
		}
		created, err := messagecreation.Create(ctx, q, messagecreation.Draft{
			TenantID: acmeTenant,
			RoomID:   roomID,
			Author:   author,
			Content:  content,
			Card: &messagecreation.Card{
				DecisionOwnerActorID: aliceActorID,
				CardType:             "personal_notice",
				Intent:               "decision_requested",
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO decisions(id,tenant_id,room_id,message_id,kind,requested_by_actor_id,decider_actor_id,status,request,view)
			VALUES($1,$2,$3,$4,$5,$6,$7,'pending','{}'::jsonb,$8::jsonb)`,
			decisionID, acmeTenant, roomID, created.Message.ID, kind, agentActorID, aliceActorID, viewJSON); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		var evID string
		if err := env.pool.QueryRow(ctx, `SELECT event_id FROM room_events WHERE room_id=$1 AND resource_id=$2 AND event_type='message.created'`,
			roomID, created.Message.ID).Scan(&evID); err != nil {
			t.Fatal(err)
		}
		past := time.Now().Add(-mobilepush.ReplyDelay - time.Second)
		if _, err := env.pool.Exec(ctx, `UPDATE room_events SET occurred_at=$1 WHERE event_id=$2`, past, evID); err != nil {
			t.Fatal(err)
		}
		return evID
	}

	worker := mobilepush.NewWorker(env.pool, staticKey.HostID(), pushServer.Client(), slog.Default(), nil)
	worker.SetStaticDH(staticKey.DH)
	milestoneWorker := worker.MilestoneWorker()

	// 1. Already-settled and expired decision cards never fall through to
	//    KindMessage even after ReplyDelay has elapsed.
	settledEventID := seedDecisionMsg(direct.roomID, "dec_settled_1", "question", `{"title":"Pick a lunch spot","questions":[{"question":"Where?","options":["A","B"]}]}`)
	if _, err := env.pool.Exec(ctx, `
		UPDATE decisions
		SET status='approved', decided_at=clock_timestamp(), decided_by_actor_id=$1, answer='{"decision":"approve"}'::jsonb
		WHERE id='dec_settled_1'`, aliceActorID); err != nil {
		t.Fatal(err)
	}
	settledFacts, err := store.New(env.pool).GetMobilePushMessage(ctx, settledEventID)
	if err != nil {
		t.Fatal(err)
	}
	if !settledFacts.HasDecision || len(settledFacts.DeciderActorIds) != 0 {
		t.Fatalf("settled decision facts: has_decision=%t deciders=%v, want true/empty", settledFacts.HasDecision, settledFacts.DeciderActorIds)
	}
	if err := worker.Work(ctx, &river.Job[mobilepush.Args]{Args: mobilepush.Args{EventID: settledEventID, TenantID: acmeTenant}}); err != nil {
		t.Fatal(err)
	}
	if got := drainCalls(); len(got) != 0 {
		t.Fatalf("settled decision triggered %d mobile.push calls, want 0", len(got))
	}
	expiredEventID := seedDecisionMsg(direct.roomID, "dec_expired_1", "question", `{"title":"Expired check","questions":[{"question":"Proceed?","options":["Yes","No"]}]}`)
	if _, err := env.pool.Exec(ctx, `UPDATE decisions SET expires_at=now() - interval '1 minute' WHERE id='dec_expired_1'`); err != nil {
		t.Fatal(err)
	}
	if err := worker.Work(ctx, &river.Job[mobilepush.Args]{Args: mobilepush.Args{EventID: expiredEventID, TenantID: acmeTenant}}); err != nil {
		t.Fatal(err)
	}
	if got := drainCalls(); len(got) != 0 {
		t.Fatalf("expired decision triggered %d mobile.push calls, want 0", len(got))
	}

	// 1b. browser_takeover card (introduced by migration 00944) is suppressed
	//     in mobile.push (VerificationAlerts owns its push) and never falls
	//     through to KindMessage even past ReplyDelay.
	takeoverEventID := seedDecisionMsg(direct.roomID, "dec_takeover_1", "browser_takeover", `{"takeover_id":"tk_1","origin":"https://example.com","app_name":"Chrome"}`)
	takeoverFacts, err := store.New(env.pool).GetMobilePushMessage(ctx, takeoverEventID)
	if err != nil {
		t.Fatal(err)
	}
	if !takeoverFacts.HasDecision || len(takeoverFacts.DeciderActorIds) != 0 {
		t.Fatalf("takeover facts: has_decision=%t deciders=%v, want true/empty", takeoverFacts.HasDecision, takeoverFacts.DeciderActorIds)
	}
	if err := worker.Work(ctx, &river.Job[mobilepush.Args]{Args: mobilepush.Args{EventID: takeoverEventID, TenantID: acmeTenant}}); err != nil {
		t.Fatal(err)
	}
	if got := drainCalls(); len(got) != 0 {
		t.Fatalf("browser_takeover triggered %d mobile.push calls, want 0", len(got))
	}

	// 2. Non-blocking search_key tips (setup_tip / quota_tip) never push,
	//    while blocking search_key cards (missing) still push KindDecision.
	for _, reason := range []string{"setup_tip", "quota_tip"} {
		evID := seedDecisionMsg(direct.roomID, "dec_search_"+reason, "search_key", `{"prompt":"Add key","backend":"exa","origin":"suggested","reason":"`+reason+`"}`)
		facts, err := store.New(env.pool).GetMobilePushMessage(ctx, evID)
		if err != nil {
			t.Fatal(err)
		}
		if !facts.HasDecision || len(facts.DeciderActorIds) != 0 {
			t.Fatalf("search_key %s facts: has_decision=%t deciders=%v, want true/empty", reason, facts.HasDecision, facts.DeciderActorIds)
		}
		if err := worker.Work(ctx, &river.Job[mobilepush.Args]{Args: mobilepush.Args{EventID: evID, TenantID: acmeTenant}}); err != nil {
			t.Fatal(err)
		}
		if got := drainCalls(); len(got) != 0 {
			t.Fatalf("non-blocking search_key %s triggered %d calls, want 0", reason, len(got))
		}
	}
	blockingSearchEvID := seedDecisionMsg(direct.roomID, "dec_search_missing", "search_key", `{"prompt":"Add Exa API key","backend":"exa","origin":"requested","reason":"missing"}`)
	if err := worker.Work(ctx, &river.Job[mobilepush.Args]{Args: mobilepush.Args{EventID: blockingSearchEvID, TenantID: acmeTenant}}); err != nil {
		t.Fatal(err)
	}
	if got := drainCalls(); len(got) != 1 || got[0].Kind != mobilepush.KindDecision {
		t.Fatalf("blocking search_key calls = %+v, want 1 decision push", got)
	}

	// 3. Run failure immediate push (run_failed_*) for direct and group meta Runs,
	//    plus exclusions for canceled, cancellation_requested, replied, and background Runs.
	ensureMetaContext := func(roomID, roomKind string) string {
		t.Helper()
		var ctxKey string
		if err := env.pool.QueryRow(ctx, `
			SELECT context_key FROM agent_execution_contexts
			WHERE agent_actor_id=$1 AND room_id=$2 AND context_kind='meta'`, agentActorID, roomID).Scan(&ctxKey); err == nil {
			return ctxKey
		}
		var mgmtID string
		if err := env.pool.QueryRow(ctx, `SELECT agent_management_id FROM agent_registrations WHERE actor_id=$1`, agentActorID).Scan(&mgmtID); err != nil {
			t.Fatal(err)
		}
		ctxKey = "ctx_fail_push_" + roomID
		if _, err := env.pool.Exec(ctx, `
			INSERT INTO agent_execution_contexts (
				context_key, tenant_id, context_kind, room_id, room_kind,
				agent_management_id, agent_actor_id, membership_epoch_id, target_residency
			)
			SELECT $1, membership.tenant_id, 'meta', membership.room_id, $2,
			       $3, membership.actor_id, membership.membership_epoch_id, 'active'
			FROM active_room_members membership
			WHERE membership.room_id=$4 AND membership.actor_id=$5`,
			ctxKey, roomKind, mgmtID, roomID, agentActorID); err != nil {
			t.Fatal(err)
		}
		return ctxKey
	}
	directCtxKey := ensureMetaContext(direct.roomID, "direct")
	groupCtxKey := ensureMetaContext(groupRoomID, "collaboration")

	seedRunningRun := func(runID, ctxKey, roomID string, cancelRequested bool, sourceMsgID, payloadJSON string) {
		t.Helper()
		if _, err := env.pool.Exec(ctx, `
			INSERT INTO agent_local_runs (run_id, context_key, status, started_at, status_room_id, cancellation_requested)
			VALUES ($1, $2, 'running', now(), $3, $4)`, runID, ctxKey, roomID, cancelRequested); err != nil {
			t.Fatal(err)
		}
		if payloadJSON != "" {
			hash := sha256.Sum256([]byte(runID + payloadJSON))
			var msgArg any
			if sourceMsgID != "" {
				msgArg = sourceMsgID
			}
			if _, err := env.pool.Exec(ctx, `
				INSERT INTO agent_runtime_inputs (
					context_key, input_id, input_sequence, payload, payload_hash,
					source_kind, source_message_id, source_inbox_id, status, local_run_id
				)
				VALUES ($1, $2, nextval('agent_runtime_input_sequence'), $3::jsonb, $4, 'inbox', $5, $6, 'handled', $7)`,
				ctxKey, "inp_"+runID, payloadJSON, hash[:], msgArg, "room:"+roomID, runID); err != nil {
				t.Fatal(err)
			}
			if _, err := env.pool.Exec(ctx, `
				INSERT INTO agent_local_run_inputs (run_id, context_key, input_id, relation, ordinal)
				VALUES ($1, $2, $3, 'initial', 0)`, runID, ctxKey, "inp_"+runID); err != nil {
				t.Fatal(err)
			}
		}
	}

	terminateRun := func(runID string, terminalJSON string) {
		t.Helper()
		tx, err := env.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		if _, err := agentruntimestate.TerminateLocalRuns(ctx, store.New(tx), []string{runID}, json.RawMessage(terminalJSON)); err != nil {
			t.Fatalf("TerminateLocalRuns(%s): %v", runID, err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}

	loadMilestoneArgs := func(runID string) (jobs.MobileMilestonePushArgs, bool) {
		t.Helper()
		var raw []byte
		err := env.pool.QueryRow(ctx, `
			SELECT args FROM river_job
			WHERE kind=$1 AND args->>'run_id'=$2
			ORDER BY id DESC LIMIT 1`, jobs.MobileMilestonePushArgs{}.Kind(), runID).Scan(&raw)
		if errors.Is(err, pgx.ErrNoRows) {
			return jobs.MobileMilestonePushArgs{}, false
		}
		if err != nil {
			t.Fatal(err)
		}
		var args jobs.MobileMilestonePushArgs
		if err := json.Unmarshal(raw, &args); err != nil {
			t.Fatal(err)
		}
		return args, true
	}

	// 3a. Direct abnormal failure -> enqueued & delivered immediately.
	seedRunningRun("run_fail_direct", directCtxKey, direct.roomID, false, "", `{"acceptedNotification":{"messages":[{"messageKind":"conversation"}]}}`)
	terminateRun("run_fail_direct", `{"type":"failed","error":"model_unavailable"}`)
	directArgs, ok := loadMilestoneArgs("run_fail_direct")
	if !ok || directArgs.Milestone != jobs.MobileMilestoneRunFailed || !strings.HasPrefix(directArgs.EventID, "run_failed_") {
		t.Fatalf("direct failed milestone args = %+v, ok=%t", directArgs, ok)
	}
	if err := milestoneWorker.Work(ctx, &river.Job[jobs.MobileMilestonePushArgs]{Args: directArgs}); err != nil {
		t.Fatal(err)
	}
	directCalls := drainCalls()
	if len(directCalls) != 1 || directCalls[0].Kind != mobilepush.KindMessage || directCalls[0].Handle.EventID != directArgs.EventID || directCalls[0].Handle.RoomID != direct.roomID {
		t.Fatalf("direct failed push calls = %+v", directCalls)
	}
	directPreview := openSealedPushPreview(t, directCalls[0].Ciphertext, pushPriv, hostKey,
		staticKey.HostID(), direct.roomID, directArgs.EventID, mobilepush.KindMessage)
	if directPreview.Title != agentName || directPreview.Subtitle != "" || directPreview.Body != "\u4efb\u52a1\u672a\u80fd\u5b8c\u6210\uff0c\u70b9\u51fb\u67e5\u770b\u8be6\u60c5" {
		t.Fatalf("direct failed preview = %+v", directPreview)
	}

	// 3b. Group abnormal failure triggered by Alice -> delivered under default mentions mode.
	env.createMessage(alice, groupRoomID, "Please check this", "milestone-group-trigger")
	var triggerMsgID string
	if err := env.pool.QueryRow(ctx, `SELECT id FROM messages WHERE room_id=$1 AND author_actor_id=$2 ORDER BY created_at DESC LIMIT 1`, groupRoomID, aliceActorID).Scan(&triggerMsgID); err != nil {
		t.Fatal(err)
	}
	seedRunningRun("run_fail_group", groupCtxKey, groupRoomID, false, triggerMsgID, `{"acceptedNotification":{"messages":[{"messageKind":"conversation"}]}}`)
	terminateRun("run_fail_group", `{"type":"failed","error":"process_interrupted"}`)
	groupArgs, ok := loadMilestoneArgs("run_fail_group")
	if !ok || !strings.HasPrefix(groupArgs.EventID, "run_failed_") {
		t.Fatalf("group failed milestone args = %+v, ok=%t", groupArgs, ok)
	}
	if err := milestoneWorker.Work(ctx, &river.Job[jobs.MobileMilestonePushArgs]{Args: groupArgs}); err != nil {
		t.Fatal(err)
	}
	groupCalls := drainCalls()
	if len(groupCalls) != 1 || groupCalls[0].Kind != mobilepush.KindMessage {
		t.Fatalf("group failed push calls = %+v", groupCalls)
	}
	groupPreview := openSealedPushPreview(t, groupCalls[0].Ciphertext, pushPriv, hostKey,
		staticKey.HostID(), groupRoomID, groupArgs.EventID, mobilepush.KindMessage)
	if groupPreview.Title != "\u725b\u9a6c\u5de5\u5382" || groupPreview.Body != agentName+"\uff1a\u4efb\u52a1\u672a\u80fd\u5b8c\u6210\uff0c\u70b9\u51fb\u67e5\u770b\u8be6\u60c5" {
		t.Fatalf("group failed preview = %+v", groupPreview)
	}

	// 3c. User-stopped canceled Run -> never enqueues or pushes.
	seedRunningRun("run_canceled_user", directCtxKey, direct.roomID, false, "", `{"acceptedNotification":{"messages":[{"messageKind":"conversation"}]}}`)
	terminateRun("run_canceled_user", `{"type":"canceled","reason":"user_requested"}`)
	if _, found := loadMilestoneArgs("run_canceled_user"); found {
		t.Fatal("user-canceled Run unexpectedly enqueued milestone push")
	}

	// 3d. Failed Run with cancellation_requested=true -> neither enqueues nor passes GetMobilePushFailedRun.
	seedRunningRun("run_fail_cancel_race", directCtxKey, direct.roomID, true, "", `{"acceptedNotification":{"messages":[{"messageKind":"conversation"}]}}`)
	terminateRun("run_fail_cancel_race", `{"type":"failed","error":"aborted"}`)
	if _, found := loadMilestoneArgs("run_fail_cancel_race"); found {
		t.Fatal("cancellation_requested failed Run unexpectedly enqueued milestone push")
	}
	if _, err := store.New(env.pool).GetMobilePushFailedRun(ctx, "run_fail_cancel_race"); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("cancellation_requested failed Run err = %v, want ErrNoRows", err)
	}

	// 3e. Failed Run that already delivered a visible reply -> never enqueues or pushes.
	seedRunningRun("run_fail_replied", directCtxKey, direct.roomID, false, "", `{"acceptedNotification":{"messages":[{"messageKind":"conversation"}]}}`)
	if _, err := env.pool.Exec(ctx, `
		INSERT INTO messages(id,tenant_id,room_id,author_actor_id,body,segments,message_kind,local_run_id)
		VALUES('msg_replied_before_fail',$1,$2,$3,'Already answered','[{"type":"text","content":"Already answered"}]'::jsonb,'conversation','run_fail_replied')`,
		acmeTenant, direct.roomID, agentActorID); err != nil {
		t.Fatal(err)
	}
	terminateRun("run_fail_replied", `{"type":"failed","error":"post_reply_crash"}`)
	if _, found := loadMilestoneArgs("run_fail_replied"); found {
		t.Fatal("already-replied failed Run unexpectedly enqueued milestone push")
	}
	if _, err := store.New(env.pool).GetMobilePushFailedRun(ctx, "run_fail_replied"); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("already-replied failed Run GetMobilePushFailedRun err = %v, want ErrNoRows", err)
	}

	// 3f. Failed Run that only posted a blocking decision card -> NOT treated
	//     as a final reply; still enqueues & returns a row from GetMobilePushFailedRun.
	seedRunningRun("run_fail_decision_only", directCtxKey, direct.roomID, false, "", `{"acceptedNotification":{"messages":[{"messageKind":"conversation"}]}}`)
	decisionRunEvID := seedDecisionMsg(direct.roomID, "dec_run_fail_only", "question", `{"title":"Approve action","questions":[{"question":"Go?","options":["Yes","No"]}]}`)
	if _, err := env.pool.Exec(ctx, `
		UPDATE messages m SET local_run_id='run_fail_decision_only'
		FROM room_events e
		WHERE e.event_id=$1 AND m.id=e.resource_id`, decisionRunEvID); err != nil {
		t.Fatal(err)
	}
	terminateRun("run_fail_decision_only", `{"type":"failed","error":"model_unavailable"}`)
	if args, ok := loadMilestoneArgs("run_fail_decision_only"); !ok || args.Milestone != jobs.MobileMilestoneRunFailed {
		t.Fatalf("decision-only failed Run milestone args = %+v, ok=%t, want enqueued run_failed", args, ok)
	}
	if _, err := store.New(env.pool).GetMobilePushFailedRun(ctx, "run_fail_decision_only"); err != nil {
		t.Fatalf("decision-only failed Run GetMobilePushFailedRun err = %v, want row", err)
	}

	// 3g. All four background-only visibility kinds (routine, proactive, callback, check)
	//     are suppressed at both enqueue and worker time.
	seedBackgroundRun := func(runID, sourceKind, sourceInboxID, payloadJSON string) {
		t.Helper()
		if _, err := env.pool.Exec(ctx, `
			INSERT INTO agent_local_runs (run_id, context_key, status, started_at, status_room_id, cancellation_requested)
			VALUES ($1, $2, 'running', now(), $3, false)`, runID, directCtxKey, direct.roomID); err != nil {
			t.Fatal(err)
		}
		hash := sha256.Sum256([]byte(runID + payloadJSON))
		if _, err := env.pool.Exec(ctx, `
			INSERT INTO agent_runtime_inputs (
				context_key, input_id, input_sequence, payload, payload_hash,
				source_kind, source_inbox_id, status, local_run_id
			)
			VALUES ($1, $2, nextval('agent_runtime_input_sequence'), $3::jsonb, $4, $5, $6, 'handled', $7)`,
			directCtxKey, "inp_"+runID, payloadJSON, hash[:], sourceKind, sourceInboxID, runID); err != nil {
			t.Fatal(err)
		}
		if _, err := env.pool.Exec(ctx, `
			INSERT INTO agent_local_run_inputs (run_id, context_key, input_id, relation, ordinal)
			VALUES ($1, $2, $3, 'initial', 0)`, runID, directCtxKey, "inp_"+runID); err != nil {
			t.Fatal(err)
		}
	}
	bgCases := []struct {
		runID, sourceKind, sourceInboxID, payload string
	}{
		{"run_fail_bg_routine", "inbox", "room:" + direct.roomID, `{"visibilityKind":"background_routine","acceptedNotification":{"messages":[{"messageKind":"agent_runtime","firedRoutine":"true"}]}}`},
		{"run_fail_bg_proactive", "inbox", "room:" + direct.roomID, `{"visibilityKind":"background_proactive","acceptedNotification":{"messages":[{"messageKind":"agent_runtime","firedRoutine":"false"}]}}`},
		{"run_fail_bg_callback", "inbox", "taskmeta:task_bg_1", `{"acceptedNotification":{"messages":[{"messageKind":"task_terminal_notice"}]}}`},
		{"run_fail_bg_check", "trusted_turn", "", `{}`},
	}
	for _, tc := range bgCases {
		seedBackgroundRun(tc.runID, tc.sourceKind, tc.sourceInboxID, tc.payload)
		terminateRun(tc.runID, `{"type":"failed","error":"background_failed"}`)
		if _, found := loadMilestoneArgs(tc.runID); found {
			t.Fatalf("%s unexpectedly enqueued milestone push", tc.runID)
		}
		if _, err := store.New(env.pool).GetMobilePushFailedRun(ctx, tc.runID); !errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("%s GetMobilePushFailedRun err = %v, want ErrNoRows", tc.runID, err)
		}
	}

	// 3h. Failed Run that replied earlier, then received a newer steered follow-up
	//     (or emitted a newer continues=true message) -> NOT suppressed.
	seedRunningRun("run_fail_after_steer", directCtxKey, direct.roomID, false, "", `{"acceptedNotification":{"messages":[{"messageKind":"conversation"}]}}`)
	if _, err := env.pool.Exec(ctx, `
		INSERT INTO messages(id,tenant_id,room_id,author_actor_id,body,segments,message_kind,local_run_id,created_at)
		VALUES('msg_replied_before_steer',$1,$2,$3,'First answer','[{"type":"text","content":"First answer"}]'::jsonb,'conversation','run_fail_after_steer',clock_timestamp() - interval '5 seconds')`,
		acmeTenant, direct.roomID, agentActorID); err != nil {
		t.Fatal(err)
	}
	steerPayload := `{"acceptedNotification":{"messages":[{"messageKind":"conversation","authorType":"user","mentioned":"true"}]}}`
	steerHash := sha256.Sum256([]byte("run_fail_after_steer" + steerPayload))
	if _, err := env.pool.Exec(ctx, `
		INSERT INTO agent_runtime_inputs (
			context_key, input_id, input_sequence, payload, payload_hash,
			source_kind, source_inbox_id, status, local_run_id, created_at
		)
		VALUES ($1, 'inp_steer_after_reply', nextval('agent_runtime_input_sequence'), $2::jsonb, $3, 'inbox', $4, 'handled', 'run_fail_after_steer', clock_timestamp())`,
		directCtxKey, steerPayload, steerHash[:], "room:"+direct.roomID); err != nil {
		t.Fatal(err)
	}
	if _, err := env.pool.Exec(ctx, `
		INSERT INTO agent_local_run_inputs (run_id, context_key, input_id, relation, ordinal)
		VALUES ('run_fail_after_steer', $1, 'inp_steer_after_reply', 'steer', 1)`, directCtxKey); err != nil {
		t.Fatal(err)
	}
	terminateRun("run_fail_after_steer", `{"type":"failed","error":"steer_failed"}`)
	if args, ok := loadMilestoneArgs("run_fail_after_steer"); !ok || args.Milestone != jobs.MobileMilestoneRunFailed {
		t.Fatalf("steered failed Run milestone args = %+v, ok=%t, want enqueued run_failed", args, ok)
	}
	if _, err := store.New(env.pool).GetMobilePushFailedRun(ctx, "run_fail_after_steer"); err != nil {
		t.Fatalf("steered failed Run GetMobilePushFailedRun err = %v, want row", err)
	}

	seedRunningRun("run_fail_after_continues", directCtxKey, direct.roomID, false, "", `{"acceptedNotification":{"messages":[{"messageKind":"conversation"}]}}`)
	if _, err := env.pool.Exec(ctx, `
		INSERT INTO messages(id,tenant_id,room_id,author_actor_id,body,segments,message_kind,continues,local_run_id,created_at)
		VALUES
		  ('msg_replied_before_cont',$1,$2,$3,'Initial reply','[{"type":"text","content":"Initial reply"}]'::jsonb,'conversation',false,'run_fail_after_continues',clock_timestamp() - interval '5 seconds'),
		  ('msg_cont_after_reply',$1,$2,$3,'Working on next step','[{"type":"text","content":"Working on next step"}]'::jsonb,'conversation',true,'run_fail_after_continues',clock_timestamp())`,
		acmeTenant, direct.roomID, agentActorID); err != nil {
		t.Fatal(err)
	}
	terminateRun("run_fail_after_continues", `{"type":"failed","error":"continued_work_failed"}`)
	if args, ok := loadMilestoneArgs("run_fail_after_continues"); !ok || args.Milestone != jobs.MobileMilestoneRunFailed {
		t.Fatalf("continued-after-reply failed Run milestone args = %+v, ok=%t, want enqueued run_failed", args, ok)
	}

	// 4. Meeting summary completion milestone push (titled & untitled) +
	//    suppression of delayed mobile.push when quick notes already settled ready.
	meetingArgs := jobs.MobileMilestonePushArgs{
		Milestone:    jobs.MobileMilestoneMeetingSummary,
		EventID:      "meeting_summary_test123",
		TenantID:     acmeTenant,
		RoomID:       direct.roomID,
		CaptureID:    "capture_test_1",
		OwnerActorID: aliceActorID,
		Title:        "Q3 \u4ea7\u54c1\u5468\u4f1a",
	}
	if err := milestoneWorker.Work(ctx, &river.Job[jobs.MobileMilestonePushArgs]{Args: meetingArgs}); err != nil {
		t.Fatal(err)
	}
	meetingCalls := drainCalls()
	if len(meetingCalls) != 1 || meetingCalls[0].Kind != mobilepush.KindMessage || meetingCalls[0].Handle.EventID != "meeting_summary_test123" || meetingCalls[0].Handle.RoomID != direct.roomID {
		t.Fatalf("meeting summary push calls = %+v", meetingCalls)
	}
	meetingPreview := openSealedPushPreview(t, meetingCalls[0].Ciphertext, pushPriv, hostKey,
		staticKey.HostID(), direct.roomID, "meeting_summary_test123", mobilepush.KindMessage)
	if meetingPreview.Title != "Linger" || meetingPreview.Subtitle != "\u4f1a\u8bae\u7eaa\u8981\u5df2\u751f\u6210" || meetingPreview.Body != "Q3 \u4ea7\u54c1\u5468\u4f1a \u00b7 \u70b9\u51fb\u67e5\u770b\u8981\u70b9\u4e0e\u5f85\u529e" {
		t.Fatalf("meeting summary preview = %+v", meetingPreview)
	}

	// 4b. When a completion/recovery message's meeting_notes capture has already
	//     settled ready before ReplyDelay elapses, mobile.push suppresses the
	//     duplicate message alert.
	q := store.New(env.pool)
	vs, err := q.CreateVoiceSession(ctx, store.CreateVoiceSessionParams{
		Client: "web", ID: "voice_fast_notes_dedup", AccountID: "account_alice",
		RoomID: direct.roomID, ProviderRoomName: "fast-notes-dedup",
		ParticipantIdentity: "fast-notes", Purpose: "hardware_control",
	})
	if err != nil {
		t.Fatal(err)
	}
	capSess, err := q.CreateLiveKitCaptureSession(ctx, store.CreateLiveKitCaptureSessionParams{
		ID: "capture_fast_notes_dedup", AccountID: "account_alice",
		RoomID: direct.roomID, VoiceSessionID: vs.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.pool.Exec(ctx, `UPDATE capture_sessions SET quick_notes_state='ready', quick_notes='{"title":"Fast sync","sections":[]}'::jsonb WHERE id=$1`, capSess.ID); err != nil {
		t.Fatal(err)
	}
	txNotes, err := env.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer txNotes.Rollback(ctx)
	qNotes := store.New(txNotes)
	agentActor, err := qNotes.GetActor(ctx, store.GetActorParams{ID: agentActorID, TenantID: acmeTenant})
	if err != nil {
		t.Fatal(err)
	}
	notesContent, err := messagecreation.Normalize([]messagecreation.Segment{{Type: "meeting_notes", Content: "Meeting summary", CaptureID: capSess.ID}})
	if err != nil {
		t.Fatal(err)
	}
	notesCreated, err := messagecreation.Create(ctx, qNotes, messagecreation.Draft{
		TenantID: acmeTenant, RoomID: direct.roomID, Author: agentActor, Content: notesContent,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := txNotes.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	var notesEvID string
	if err := env.pool.QueryRow(ctx, `SELECT event_id FROM room_events WHERE room_id=$1 AND resource_id=$2 AND event_type='message.created'`,
		direct.roomID, notesCreated.Message.ID).Scan(&notesEvID); err != nil {
		t.Fatal(err)
	}
	if _, err := env.pool.Exec(ctx, `UPDATE room_events SET occurred_at=$1 WHERE event_id=$2`, time.Now().Add(-mobilepush.ReplyDelay-time.Second), notesEvID); err != nil {
		t.Fatal(err)
	}
	notesFacts, err := store.New(env.pool).GetMobilePushMessage(ctx, notesEvID)
	if err != nil {
		t.Fatal(err)
	}
	if !notesFacts.MeetingSummaryReady {
		t.Fatal("expected MeetingSummaryReady=true for settled meeting_notes message")
	}
	if err := worker.Work(ctx, &river.Job[mobilepush.Args]{Args: mobilepush.Args{EventID: notesEvID, TenantID: acmeTenant}}); err != nil {
		t.Fatal(err)
	}
	if got := drainCalls(); len(got) != 0 {
		t.Fatalf("ready meeting_notes message triggered %d duplicate mobile.push calls, want 0", len(got))
	}
}
