package integration_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/simplexai-labs/linger/apps/teamhub/internal/agentruntimestate"
	httpapi "github.com/simplexai-labs/linger/contracts-go/teamhubpublic"
)

const chatAgent = "actor_acme_official"

func createAgentChat(t *testing.T, env *testEnv, alice *http.Client, request map[string]any, key string) httpapi.Room {
	t.Helper()
	status, _, body := env.request(alice, "POST", "/v0/tenants/"+acmeTenant+"/agent-chats", request, key)
	if status != 201 {
		t.Fatalf("create chat %d %s", status, body)
	}
	var room httpapi.Room
	decode(t, body, &room)
	return room
}

func TestAgentChatIsolation(t *testing.T) {
	allowParallelIntegrationTest(t)
	env, alice := newAgentRegistrationEnv(t, &recordingAgentManagement{})
	ctx := t.Context()
	primary := requestDirectRoom(alice, env.server.URL, chatAgent).roomID
	side := createAgentChat(t, env, alice, map[string]any{"kind": "side", "agent_actor_id": chatAgent, "title": "Review"}, "chat-side")
	if side.Title == nil || *side.Title != "Review" || side.Kind != "room" || side.Origin != nil {
		t.Fatalf("side %+v", side)
	}
	if status, _ := putRoomMember(t, env, alice, side.Id, "actor_acme_alice", "member"); status != 409 {
		t.Fatalf("side membership mutation %d", status)
	}
	first := createHumanMessage(t, env, alice, primary, "Before anchor", "chat-first")
	anchor := createHumanMessage(t, env, alice, primary, "Anchor", "chat-anchor")
	if _, err := env.pool.Exec(ctx, `INSERT INTO messages(id,tenant_id,room_id,author_actor_id,body,segments,message_kind,created_at,notice)
 SELECT 'test-'||kind,tenant_id,room_id,author_actor_id,kind,segments,kind,created_at,
 CASE WHEN kind='room_notice' THEN '{"type":"member_added"}'::jsonb END
 FROM messages CROSS JOIN unnest(ARRAY['agent_runtime','task_terminal_notice','room_notice']) kind WHERE id=$1`, anchor); err != nil {
		t.Fatal(err)
	}
	req := map[string]any{"kind": "fork", "agent_actor_id": chatAgent, "origin_room_id": primary, "origin_message_id": anchor}
	later := make(chan directRoomResponse, 1)
	go func() {
		status, _, body := env.request(alice, http.MethodPost, "/v0/rooms/"+primary+"/messages", humanTextMessage("Primary only"), "chat-next")
		later <- directRoomResponse{status: status, body: body}
	}()
	fork := createAgentChat(t, env, alice, req, "chat-fork")
	if result := <-later; result.status != 201 {
		t.Fatalf("next %d %s", result.status, result.body)
	}
	if createAgentChat(t, env, alice, req, "chat-fork").Id != fork.Id {
		t.Fatal("fork replay created a second Room")
	}
	sibling := createAgentChat(t, env, alice, req, "chat-sibling")
	if fork.Origin == nil || sibling.Origin == nil || fork.Origin.SnapshotId == sibling.Origin.SnapshotId {
		t.Fatal("missing independent snapshots")
	}
	quotes := fork.Origin.Messages
	n := len(quotes)
	if n < 3 || quotes[n-3].Id != first || quotes[n-2].Id != "test-room_notice" || quotes[n-1].Id != anchor {
		t.Fatalf("wrong prefix %+v", quotes)
	}
	if countRows(t, env, `SELECT count(*) FROM agent_local_runs r JOIN agent_execution_contexts c USING(context_key) WHERE c.room_id=ANY($1)`, []string{fork.Id, sibling.Id, side.Id}) != 0 {
		t.Fatal("chat creation started a Run")
	}
	if countRows(t, env, `SELECT count(DISTINCT context_key) FROM agent_execution_contexts WHERE room_id=ANY($1) AND context_kind='meta' AND room_kind='direct' AND agent_actor_id=$2`, []string{primary, side.Id, fork.Id, sibling.Id}, chatAgent) != 4 {
		t.Fatal("missing independent direct Meta contexts")
	}
	env.createMessage(alice, side.Id, "Side only", "chat-side-send")
	env.createMessage(alice, fork.Id, "Fork only", "chat-fork-send")
	env.createMessage(alice, fork.Id, "Second turn", "chat-fork-repeat")
	if countRows(t, env, `SELECT count(*) FROM agent_runtime_inputs WHERE payload->'forkSnapshot'->>'id'=$1 AND payload::text LIKE '%Anchor%' AND payload::text NOT LIKE '%Primary only%'`, fork.Origin.SnapshotId) != 1 {
		t.Fatal("fork seed missing, polluted or duplicated")
	}
	if countRows(t, env, `SELECT count(*) FROM agent_runtime_inputs i JOIN agent_execution_contexts c USING(context_key)
 WHERE (c.room_id=$1 AND i.payload::text LIKE '%Fork only%') OR (c.room_id=$2 AND i.payload::text LIKE '%Side only%') OR (c.room_id=$3 AND i.payload::text LIKE '%Primary only%')`, primary, fork.Id, side.Id) != 0 {
		t.Fatal("cross-chat delivery")
	}
	for _, id := range []string{side.Id, fork.Id} {
		if status, _, body := env.request(alice, "DELETE", "/v0/rooms/"+id, nil, ""); status != 204 {
			t.Fatalf("delete %d %s", status, body)
		}
	}
	if requestDirectRoom(alice, env.server.URL, chatAgent).roomID != primary {
		t.Fatal("primary changed")
	}
	if status, _, body := env.request(alice, "GET", "/v0/rooms/"+sibling.Id, nil, ""); status != 200 || !strings.Contains(string(body), sibling.Origin.SnapshotId) {
		t.Fatalf("sibling %d %s", status, body)
	}
	peer := seedPeerHuman(t, env)
	if status, _, _ := env.request(peer, "POST", "/v0/tenants/"+acmeTenant+"/agent-chats", req, "chat-unauthorized"); status != 404 {
		t.Fatalf("unauthorized fork %d", status)
	}
	if status, _, _ := env.request(peer, "GET", "/v0/rooms/"+primary+"/messages/"+anchor, nil, ""); status != 404 {
		t.Fatalf("unauthorized jump %d", status)
	}
	req["origin_message_id"] = "test-agent_runtime"
	if status, _, _ := env.request(alice, "POST", "/v0/tenants/"+acmeTenant+"/agent-chats", req, "chat-hidden"); status != 404 {
		t.Fatalf("hidden anchor %d", status)
	}
}

func TestAgentChatForkDoesNotReplayCards(t *testing.T) {
	allowParallelIntegrationTest(t)
	env, pool := newConnectedAnotherMeEnv(t, nil)
	alice := env.login("alice", alicePassword)
	origin := anotherMeRoomID(t, pool, "actor_acme_alice")
	var card, agent string
	if err := pool.QueryRow(t.Context(), `SELECT c.message_id,r.direct_agent_actor_id
 FROM message_cards c JOIN rooms r ON r.id=c.room_id WHERE r.id=$1 LIMIT 1`, origin).Scan(&card, &agent); err != nil {
		t.Fatal(err)
	}
	req := map[string]any{"kind": "fork", "agent_actor_id": agent, "origin_room_id": origin, "origin_message_id": card}
	status, _, body := env.request(alice, "POST", "/v0/tenants/"+acmeTenant+"/agent-chats", req, "fork-card")
	var fork httpapi.Room
	decode(t, body, &fork)
	if status != 201 || fork.Origin == nil || len(fork.Origin.Messages) == 0 {
		t.Fatalf("fork card %d %s", status, body)
	}
	if quote := fork.Origin.Messages[len(fork.Origin.Messages)-1]; quote.Id != card || quote.Text != "[Card]" {
		t.Fatalf("unexpected card quote %+v", quote)
	}
	if countRows(t, env, `SELECT count(*) FROM messages WHERE room_id=$1`, fork.Id) != 0 || countRows(t, env, `SELECT count(*) FROM agent_runtime_inputs i JOIN agent_execution_contexts c USING(context_key) WHERE c.room_id=$1`, fork.Id) != 0 {
		t.Fatal("fork replayed a Message or triggered a runtime input")
	}
}

func startAgentChatDelivery(
	t *testing.T, env *testEnv, alice *http.Client, room string, service *agentruntimestate.Service, epoch string,
) (string, string, func(text, target, want string) httpapi.Message) {
	t.Helper()
	ctx := t.Context()
	startRuntimeEpoch(t, service, epoch)
	if _, err := env.pool.Exec(ctx, `UPDATE local_computers SET status='online',last_seen_at=now(),runtime_diagnostics='[{"type":"codex","status":"ready","version":"0.166.0"}]'`); err != nil {
		t.Fatal(err)
	}
	env.createMessage(alice, room, "Start", "chat-delivery-start")
	var key string
	if err := env.pool.QueryRow(ctx, `SELECT context_key FROM agent_execution_contexts WHERE room_id=$1 AND context_kind='meta'`, room).Scan(&key); err != nil {
		t.Fatal(err)
	}
	claim, err := service.ClaimLocalRun(ctx, agentruntimestate.ClaimLocalRunInput{ContextKey: key, Epoch: epoch, ClaimID: "delivery-claim"})
	if err != nil || claim.Run == nil {
		t.Fatalf("claim %+v %v", claim, err)
	}
	run := claim.Run.RunID
	if _, err := service.OpenRuntimeStatus(ctx, agentruntimestate.OpenStatusInput{ContextKey: key, Epoch: epoch, LocalRunID: run, InitialSourceIDs: []string{"room:" + room}}); err != nil {
		t.Fatal(err)
	}
	if _, err := service.OfferRuntimePresentationEvents(ctx, agentruntimestate.OfferPresentationEventsInput{LocalRunID: run, Events: []agentruntimestate.OfferedPresentationEvent{{CommandID: "chat-working", Event: json.RawMessage(`{"type":"status.changed","status":"working"}`)}}}); err != nil {
		t.Fatal(err)
	}
	send := func(text, target, want string) httpapi.Message {
		t.Helper()
		req := humanTextMessage(text)
		req["delivery_mode"] = "queue"
		if target != "" {
			req["delivery_mode"] = "steer"
			req["target_run_id"] = target
		}
		status, _, body := env.request(alice, "POST", "/v0/rooms/"+room+"/messages", req, "delivery-"+text)
		var m httpapi.Message
		decode(t, body, &m)
		if status != 201 || m.Delivery == nil || string(m.Delivery.Status) != want {
			t.Fatalf("delivery %d %s", status, body)
		}
		return m
	}
	return key, run, send
}

func TestAgentChatDelivery(t *testing.T) {
	allowParallelIntegrationTest(t)
	env, alice := newAgentRegistrationEnv(t, &recordingAgentManagement{})
	room := requestDirectRoom(alice, env.server.URL, chatAgent).roomID
	ctx := t.Context()
	service := agentruntimestate.New(env.pool)
	const epoch = "chat-delivery"
	key, run, send := startAgentChatDelivery(t, env, alice, room, service, epoch)
	queued := send("queue", "", "queued")
	if queuedRuntimeInbox(t, env.pool, key, queued.Id).RunID == run || send("queue", "", "queued").Id != queued.Id {
		t.Fatal("queue injected or duplicated")
	}
	if stale := send("stale", "gone", "queued"); stale.Delivery.Reason == nil || *stale.Delivery.Reason != "target_not_running" {
		t.Fatalf("stale %+v", stale)
	}
	if _, err := env.pool.Exec(ctx, `UPDATE local_computers SET last_seen_at=now()-interval '10 minutes'`); err != nil {
		t.Fatal(err)
	}
	if offline := send("offline", run, "queued"); offline.Delivery.Reason == nil || *offline.Delivery.Reason != "computer_offline" || queuedRuntimeInbox(t, env.pool, key, offline.Id).RunID == run {
		t.Fatalf("offline %+v", offline)
	}
	if _, err := env.pool.Exec(ctx, `UPDATE local_computers SET last_seen_at=now()`); err != nil {
		t.Fatal(err)
	}
	var uncertainID string
	for _, outcome := range []string{"queued", "applied", "uncertain", "restart"} {
		m := send(outcome, run, "steering")
		if outcome == "uncertain" {
			uncertainID = m.Id
		}
		group := queuedRuntimeInbox(t, env.pool, key, m.Id).SteerGroupID
		if err := service.AssignSteerRun(ctx, agentruntimestate.AssignSteerRunInput{ContextKey: key, Epoch: epoch, GroupID: group, RunID: run}); err != nil {
			t.Fatal(err)
		}
		var err error
		switch outcome {
		case "queued":
			_, err = service.EnqueueSteer(ctx, agentruntimestate.EnqueueSteerInput{ContextKey: key, Epoch: epoch, GroupID: group})
		case "restart":
			startRuntimeEpoch(t, service, "replacement")
			outcome = "uncertain"
		default:
			err = service.CompleteSteer(ctx, agentruntimestate.CompleteSteerInput{ContextKey: key, Epoch: epoch, GroupID: group, RunID: run, Outcome: outcome})
		}
		if err != nil {
			t.Fatal(err)
		}
		status, _, body := env.request(alice, "GET", "/v0/rooms/"+room+"/messages/"+m.Id, nil, "")
		var saved httpapi.Message
		decode(t, body, &saved)
		if status != 200 || saved.Id != m.Id || saved.Delivery == nil || string(saved.Delivery.Status) != outcome {
			t.Fatalf("expected %s: %d %s", outcome, status, body)
		}
		if reason := map[string]string{"queued": "not_applied", "uncertain": "acknowledgement_missing"}[outcome]; reason != "" && (saved.Delivery.Reason == nil || *saved.Delivery.Reason != reason) {
			t.Fatalf("missing reason %q: %s", reason, body)
		}
		placed := queuedRuntimeInbox(t, env.pool, key, m.Id)
		if placed.RunID == "" || (placed.RunID == run) != (outcome != "queued") {
			t.Fatalf("unexpected Run for %s: %+v", outcome, placed)
		}
		if countRows(t, env, `SELECT count(*) FROM agent_runtime_inputs i JOIN agent_local_run_inputs r USING(context_key,input_id) WHERE i.source_message_id=$1`, m.Id) != 1 {
			t.Fatal("duplicate run input")
		}
	}
	if n, err := service.RedeliverUnconfirmedRunInputs(ctx, run); err != nil || n != 2 {
		t.Fatalf("redelivery count=%d err=%v", n, err)
	}
	status, _, body := env.request(alice, "GET", "/v0/rooms/"+room+"/messages/"+uncertainID, nil, "")
	var resent httpapi.Message
	decode(t, body, &resent)
	if status != 200 || resent.Id != uncertainID || resent.Delivery == nil || resent.Delivery.Status != "queued" {
		t.Fatalf("manual redelivery did not show the latest placement: %d %s", status, body)
	}
}

func TestAgentChatNoDeliveryWithoutPlacement(t *testing.T) {
	allowParallelIntegrationTest(t)
	env, alice := newAgentRegistrationEnv(t, &recordingAgentManagement{})
	room := createPrivateRoom(t, env, alice, "Group chat", "delivery-group")
	if status, body := putRoomMember(t, env, alice, room, chatAgent, "member"); status != 200 {
		t.Fatalf("join %d %s", status, body)
	}
	req := humanTextMessage("For the group")
	req["delivery_mode"] = "queue"
	status, _, body := env.request(alice, "POST", "/v0/rooms/"+room+"/messages", req, "group-send")
	var msg httpapi.Message
	decode(t, body, &msg)
	if status != 201 || countRows(t, env, `SELECT count(*) FROM agent_runtime_inputs WHERE source_message_id=$1`, msg.Id) != 0 || strings.Contains(string(body), `"delivery"`) {
		t.Fatalf("unaddressed group message %d %s", status, body)
	}
	if status, _, body := env.request(alice, "GET", "/v0/rooms/"+room+"/messages/"+msg.Id, nil, ""); status != 200 || strings.Contains(string(body), `"delivery"`) {
		t.Fatalf("unplaced receipt %d %s", status, body)
	}
}

func TestAgentChatForkQueuedBeforeMaterialization(t *testing.T) {
	allowParallelIntegrationTest(t)
	env, alice := newAgentRegistrationEnv(t, &recordingAgentManagement{})
	primary := requestDirectRoom(alice, env.server.URL, chatAgent).roomID
	anchor := createHumanMessage(t, env, alice, primary, "Frozen anchor", "busy-anchor")
	fork := createAgentChat(t, env, alice, map[string]any{"kind": "fork", "agent_actor_id": chatAgent, "origin_room_id": primary, "origin_message_id": anchor}, "busy-fork")
	ctx := t.Context()
	service := agentruntimestate.New(env.pool)
	const epoch = "busy-fork"
	key, first, send := startAgentChatDelivery(t, env, alice, fork.Id, service, epoch)
	queued := send("queued", "", "queued")
	extra := send("coalesced", "", "queued")
	steer := send("rejected", first, "steering")
	group := queuedRuntimeInbox(t, env.pool, key, steer.Id).SteerGroupID
	if err := service.AssignSteerRun(ctx, agentruntimestate.AssignSteerRunInput{ContextKey: key, Epoch: epoch, GroupID: group, RunID: first}); err != nil {
		t.Fatal(err)
	}
	fallback, err := service.EnqueueSteer(ctx, agentruntimestate.EnqueueSteerInput{ContextKey: key, Epoch: epoch, GroupID: group})
	if err != nil {
		t.Fatal(err)
	}
	finish := func(run, terminal string) {
		t.Helper()
		if _, err := service.FinishLocalRun(ctx, agentruntimestate.FinishLocalRunInput{ContextKey: key, Epoch: epoch, RunID: run, Terminal: json.RawMessage(terminal)}); err != nil {
			t.Fatal(err)
		}
	}
	claim := func(ids ...string) string {
		t.Helper()
		result, err := service.ClaimLocalRun(ctx, agentruntimestate.ClaimLocalRunInput{ContextKey: key, Epoch: epoch, ClaimID: ids[0]})
		if err != nil || result.Run == nil || len(result.Run.Inputs) != len(ids) {
			t.Fatalf("claim %v: %+v %v", ids, result, err)
		}
		for i, input := range result.Run.Inputs {
			var payload struct {
				ForkSnapshot *struct {
					ID       string                   `json:"id"`
					Messages []httpapi.AgentChatQuote `json:"messages"`
				} `json:"forkSnapshot"`
			}
			decode(t, input.Payload, &payload)
			seed := payload.ForkSnapshot
			if input.SourceMessageID != ids[i] || (seed != nil) != (i == 0) {
				t.Errorf("expected message %s at ordinal %d with snapshot=%t, got %s with snapshot=%t", ids[i], i, i == 0, input.SourceMessageID, seed != nil)
			}
			if seed != nil && (seed.ID != fork.Origin.SnapshotId || !slices.Equal(seed.Messages, fork.Origin.Messages)) {
				t.Error("queued Run lost the frozen fork history")
			}
		}
		return result.Run.RunID
	}
	finish(first, `{"type":"failed","error":"provider stopped"}`)
	second := claim(queued.Id, extra.Id)
	finish(second, `{"type":"canceled"}`)
	if claim(steer.Id) != fallback.RunID {
		t.Fatal("the rejected Steer did not retain its queued Run")
	}
}

func TestAgentChatRetryForkSeed(t *testing.T) {
	allowParallelIntegrationTest(t)
	env, alice := newAgentRegistrationEnv(t, &recordingAgentManagement{})
	ctx := t.Context()
	primary := requestDirectRoom(alice, env.server.URL, chatAgent).roomID
	anchor := createHumanMessage(t, env, alice, primary, "Frozen anchor", "retry-anchor")
	fork := createAgentChat(t, env, alice, map[string]any{"kind": "fork", "agent_actor_id": chatAgent, "origin_room_id": primary, "origin_message_id": anchor}, "retry-fork")
	service := agentruntimestate.New(env.pool)
	const epoch = "retry-fork-epoch"
	startRuntimeEpoch(t, service, epoch)
	var key string
	if err := env.pool.QueryRow(ctx, `SELECT context_key FROM agent_execution_contexts WHERE room_id=$1 AND context_kind='meta'`, fork.Id).Scan(&key); err != nil {
		t.Fatal(err)
	}
	turn := func(id string, wantSeed bool, terminal string) {
		t.Helper()
		env.createMessage(alice, fork.Id, id, "retry-"+id)
		claim, err := service.ClaimLocalRun(ctx, agentruntimestate.ClaimLocalRunInput{ContextKey: key, Epoch: epoch, ClaimID: id})
		if err != nil || claim.Run == nil || len(claim.Run.Inputs) != 1 {
			t.Fatalf("claim %s %+v %v", id, claim, err)
		}
		if hasSeed := strings.Contains(string(claim.Run.Inputs[0].Payload), fork.Origin.SnapshotId); hasSeed != wantSeed {
			t.Fatalf("turn %s has snapshot=%t want %t", id, hasSeed, wantSeed)
		}
		if _, err := service.FinishLocalRun(ctx, agentruntimestate.FinishLocalRunInput{ContextKey: key, Epoch: epoch, RunID: claim.Run.RunID, Terminal: json.RawMessage(terminal)}); err != nil {
			t.Fatal(err)
		}
	}
	turn("first", true, `{"type":"failed","error":"provider startup failed"}`)
	turn("retry", true, `{"type":"succeeded"}`)
	var revision int64
	if err := env.pool.QueryRow(ctx, `SELECT configuration_revision FROM agent_registrations WHERE actor_id=$1`, chatAgent).Scan(&revision); err != nil {
		t.Fatal(err)
	}
	reserved := runtimeSessionCheckpoint(0, revision, "fork-session")
	reserved.Session = json.RawMessage(`{"nativeSession":{"lingerMaterialized":false}}`)
	if _, err := service.CheckpointRuntimeSession(ctx, agentruntimestate.CheckpointSessionInput{ContextKey: key, Epoch: epoch, Checkpoint: reserved}); err != nil {
		t.Fatal(err)
	}
	turn("reserved", true, `{"type":"succeeded"}`)
	if _, err := service.CheckpointRuntimeSession(ctx, agentruntimestate.CheckpointSessionInput{ContextKey: key, Epoch: epoch, Checkpoint: runtimeSessionCheckpoint(1, revision, "fork-session")}); err != nil {
		t.Fatal(err)
	}
	turn("subsequent", false, `{"type":"succeeded"}`)
}

func TestAgentChatForkBudget(t *testing.T) {
	allowParallelIntegrationTest(t)
	env, alice := newAgentRegistrationEnv(t, &recordingAgentManagement{})
	primary := requestDirectRoom(alice, env.server.URL, chatAgent).roomID
	if _, err := env.pool.Exec(t.Context(), `INSERT INTO messages(id,tenant_id,room_id,author_actor_id,body,segments,created_at)
 SELECT 'quote-'||i,'tenant_acme',$1,'actor_acme_alice','Quote '||i,'[{"type":"text","content":"Quote"}]',now()+i*interval '1 second' FROM generate_series(1,105) i`, primary); err != nil {
		t.Fatal(err)
	}
	req := map[string]any{"kind": "fork", "agent_actor_id": chatAgent, "origin_room_id": primary, "origin_message_id": "quote-105"}
	parent := createAgentChat(t, env, alice, req, "count-cap")
	quotes := parent.Origin.Messages
	if len(quotes) != 100 || quotes[0].Id != "quote-6" || quotes[99].Id != "quote-105" {
		t.Fatalf("wrong tail of %d quotes", len(quotes))
	}
	next := createHumanMessage(t, env, alice, parent.Id, "Nested anchor", "nested-anchor")
	nested := createAgentChat(t, env, alice, map[string]any{"kind": "fork", "agent_actor_id": chatAgent, "origin_room_id": parent.Id, "origin_message_id": next}, "nested-cap")
	if q := nested.Origin.Messages; len(q) != 100 || q[0].Id != "quote-7" || q[99].Id != next {
		t.Fatal("nested fork exceeded its shared budget")
	}
	if _, err := env.pool.Exec(t.Context(), `UPDATE messages SET body=repeat('🔍',4000) WHERE room_id=$1`, primary); err != nil {
		t.Fatal(err)
	}
	fork := createAgentChat(t, env, alice, req, "byte-cap")
	quotes = fork.Origin.Messages
	if len(quotes) != 2 || quotes[1].Id != "quote-105" || countRows(t, env, `SELECT count(*) FROM agent_chats WHERE room_id=$1 AND octet_length(visible_prefix::text)<=32768`, fork.Id) != 1 {
		t.Fatalf("wrong byte-bounded tail of %d quotes", len(quotes))
	}
	if _, err := env.pool.Exec(t.Context(), `UPDATE messages SET body=repeat('🔍',10000) WHERE id='quote-105'`); err != nil {
		t.Fatal(err)
	}
	oversized := createAgentChat(t, env, alice, req, "large-anchor").Origin.Messages
	if last := oversized[len(oversized)-1]; last.Id != "quote-105" || last.Text != strings.Repeat("🔍", 4096) {
		t.Fatal("missing or malformed anchor excerpt")
	}
}
