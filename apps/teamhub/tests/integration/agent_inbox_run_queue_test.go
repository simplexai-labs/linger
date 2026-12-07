package integration_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/simplexai-labs/linger/apps/teamhub/internal/agentruntimestate"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/store"
)

// A Message's transaction decides how it reaches each Context: it joins the
// newest queued Run that holds only the same Inbox's notifications, starts a
// queued Run otherwise, and enters each Context once.
func TestInboxMessagesQueueRunsInTheirTransaction(t *testing.T) {
	allowParallelIntegrationTest(t)
	env := newRuntimeStateTestEnv(t)
	useAllActionableRuntimeAgent(t, env)

	first := queueRuntimeInboxMessage(t, env, "queue-first", "1", "first", false)
	second := queueRuntimeInboxMessage(t, env, "queue-second", "2", "second", false)
	if first.RunID == "" || second.RunID != first.RunID || first.Status != "handled" {
		t.Fatalf("same-Inbox notifications did not share the queued Run: first=%+v second=%+v", first, second)
	}
	again := queueRuntimeInboxMessage(t, env, "queue-again", "3", "again", false)
	if _, err := env.pool.Exec(t.Context(), `SELECT queue_agent_inbox_notification($1,$2,'tenant_acme','queue-again',3,false)`,
		env.contextKey, "room:"+testRuntimeInboxRoom); err != nil {
		t.Fatal(err)
	}
	if got := countRuntimeInputs(t, env.pool, "queue-again"); got != 1 || again.RunID != first.RunID {
		t.Fatalf("repeated Message entered the Context %d times: %+v", got, again)
	}

	// A trusted turn in the queue keeps later notifications out of its Run.
	trusted, err := env.service.SubmitTrustedTurn(t.Context(), agentruntimestate.SubmitTrustedTurnInput{ContextKey: env.contextKey, Epoch: env.epoch,
		Inputs: []agentruntimestate.RuntimeInput{runtimeInput("queue-trusted-input", "trusted_turn", "", "trusted")},
	})
	if err != nil {
		t.Fatal(err)
	}
	after := queueRuntimeInboxMessage(t, env, "queue-after-trusted", "4", "after", false)
	if after.RunID == "" || after.RunID == first.RunID || after.RunID == trusted.RunID {
		t.Fatalf("notification after a trusted turn joined another Run: %+v trusted=%s", after, trusted.RunID)
	}

	// The first claim takes the oldest Run; it continues nothing.
	claimed, err := env.service.ClaimLocalRun(t.Context(), agentruntimestate.ClaimLocalRunInput{
		ClaimID: "queue-claim-first", ContextKey: env.contextKey, Epoch: env.epoch,
	})
	if err != nil || claimed.Run == nil || claimed.Run.RunID != first.RunID || len(claimed.Run.Inputs) != 3 || claimed.Run.ContinuesContext {
		t.Fatalf("claim first Run=%+v err=%v", claimed, err)
	}

	// A targeted Message steers the running Run that reads its Inbox.
	steered := queueRuntimeInboxMessage(t, env, "queue-mention", "5", "mention", true)
	if steered.Status != "steering" || steered.SteerGroupID == "" || steered.RunID != "" {
		t.Fatalf("mention beside the reading Run did not steer: %+v", steered)
	}
	var payload json.RawMessage
	if err := env.pool.QueryRow(t.Context(), `SELECT payload FROM agent_runtime_inputs WHERE input_id=$1`, steered.InputID).Scan(&payload); err != nil {
		t.Fatal(err)
	}
	var notification struct {
		Accepted struct {
			Targeted bool `json:"targeted"`
			Messages []struct {
				ID           string `json:"id"`
				Mentioned    bool   `json:"mentioned"`
				MessageKind  string `json:"messageKind"`
				FiredRoutine *bool  `json:"firedRoutine"`
			} `json:"messages"`
		} `json:"acceptedNotification"`
	}
	if err := json.Unmarshal(payload, &notification); err != nil || !notification.Accepted.Targeted ||
		len(notification.Accepted.Messages) != 1 || notification.Accepted.Messages[0].ID != "queue-mention" || !notification.Accepted.Messages[0].Mentioned ||
		notification.Accepted.Messages[0].MessageKind != "conversation" || notification.Accepted.Messages[0].FiredRoutine != nil {
		t.Fatalf("steer payload=%s err=%v", payload, err)
	}
	if _, err := env.service.FinishLocalRun(t.Context(), agentruntimestate.FinishLocalRunInput{ContextKey: env.contextKey, Epoch: env.epoch,
		RunID: first.RunID, Terminal: json.RawMessage(`{"type":"succeeded"}`),
	}); err != nil {
		t.Fatal(err)
	}

	// A chat steers the running Run whatever Inbox it reads; other targeted
	// input steers only the Run that reads its Inbox.
	if _, err := env.service.CancelLocalRun(t.Context(), agentruntimestate.CancelLocalRunInput{ContextKey: env.contextKey, Epoch: env.epoch, RunID: after.RunID}); err != nil {
		t.Fatal(err)
	}
	other, err := env.service.ClaimLocalRun(t.Context(), agentruntimestate.ClaimLocalRunInput{
		ClaimID: "queue-claim-trusted", ContextKey: env.contextKey, Epoch: env.epoch,
	})
	if err != nil || other.Run == nil || other.Run.RunID != trusted.RunID || !other.Run.ContinuesContext {
		t.Fatalf("claim trusted Run=%+v err=%v", other, err)
	}
	chat := queueRuntimeInboxMessage(t, env, "queue-chat-beside", "6", "beside", true)
	if chat.Status != "steering" || chat.SteerGroupID == "" {
		t.Fatalf("chat beside a Run that does not read the Inbox did not steer: %+v", chat)
	}
	wake := queueRuntimeWakeMessage(t, env, "queue-wake-beside", "7", false)
	if wake.Status != "handled" || wake.RunID == "" || wake.RunID == trusted.RunID {
		t.Fatalf("targeted wake beside a Run that does not read the Inbox: %+v", wake)
	}
}

// In a Meta Context a chat does not wait behind other queued work: it does
// not join a queued Run that serves no chat, and the claim takes the Run that
// serves a chat before older queued Runs.
func TestMetaChatIsClaimedBeforeOlderQueuedWork(t *testing.T) {
	allowParallelIntegrationTest(t)
	env := newRuntimeStateTestEnv(t)
	useAllActionableRuntimeAgent(t, env)

	routine := queueRuntimeWakeMessage(t, env, "chat-first-routine", "1", false)
	ambient := queueRuntimeInboxMessage(t, env, "chat-first-ambient", "2", "talk among Humans", false)
	if routine.RunID == "" || ambient.RunID != routine.RunID {
		t.Fatalf("same-Inbox non-chat input did not share its queued Run: routine=%+v ambient=%+v", routine, ambient)
	}
	chat := queueRuntimeInboxMessage(t, env, "chat-first-chat", "3", "a question", true)
	if chat.Status != "handled" || chat.RunID == "" || chat.RunID == routine.RunID {
		t.Fatalf("chat joined the queued Run that serves no chat: chat=%+v routine=%+v", chat, routine)
	}
	cardAnswer := queueRuntimeWakeMessage(t, env, "chat-first-card-answer", "4", true)
	if cardAnswer.RunID != chat.RunID {
		t.Fatalf("a hidden Message a Human waits on did not join the chat Run: %+v chat=%+v", cardAnswer, chat)
	}

	claimed, err := env.service.ClaimLocalRun(t.Context(), agentruntimestate.ClaimLocalRunInput{
		ClaimID: "chat-first-claim", ContextKey: env.contextKey, Epoch: env.epoch,
	})
	if err != nil || claimed.Run == nil || claimed.Run.RunID != chat.RunID {
		t.Fatalf("claim=%+v err=%v, want the chat Run %s before the older Run %s", claimed, err, chat.RunID, routine.RunID)
	}
}

// queueRuntimeWakeMessage writes a hidden agent_runtime Message in the test
// Room, a proactive wake or, when humanWaiting, a Human's card answer, and
// queues it as targeting the Agent.
func queueRuntimeWakeMessage(t *testing.T, env runtimeStateTestEnv, messageID, sequence string, humanWaiting bool) queuedRuntimeInboxInput {
	t.Helper()
	if _, err := env.pool.Exec(t.Context(), `
		INSERT INTO messages(id,tenant_id,room_id,author_actor_id,body,segments,message_kind,human_waiting)
		VALUES($1,'tenant_acme',$2,'actor_acme_alice','wake','[{"type":"text","content":"wake"}]'::jsonb,'agent_runtime',$3)`,
		messageID, testRuntimeInboxRoom, humanWaiting); err != nil {
		t.Fatal(err)
	}
	if _, err := env.pool.Exec(t.Context(), `SELECT queue_agent_inbox_notification($1,$2,'tenant_acme',$3,$4::bigint,true)`,
		env.contextKey, "room:"+testRuntimeInboxRoom, messageID, sequence); err != nil {
		t.Fatalf("queue wake %s: %v", messageID, err)
	}
	return queuedRuntimeInbox(t, env.pool, env.contextKey, messageID)
}

// An Inbox input names each Message's kind, whether a Routine fired it and
// whether a Human waits on it, so the Agent Service can tell a Routine from a
// proactive wake and a Human's card answer from both.
func TestInboxInputNamesWhatQueuedIt(t *testing.T) {
	allowParallelIntegrationTest(t)
	env := newRuntimeStateTestEnv(t)
	payload := func(messageID string, firedRoutine, humanWaiting bool) json.RawMessage {
		t.Helper()
		if _, err := env.pool.Exec(t.Context(), `
			INSERT INTO messages(id,tenant_id,room_id,author_actor_id,body,segments,message_kind,fired_routine_id,fired_routine_instruction,human_waiting)
			VALUES($1,'tenant_acme',$2,'actor_acme_alice','wake','[{"type":"text","content":"wake"}]'::jsonb,'agent_runtime',
				CASE WHEN $3 THEN 'routine-1' END,CASE WHEN $3 THEN 'check in' END,$4)`,
			messageID, testRuntimeInboxRoom, firedRoutine, humanWaiting); err != nil {
			t.Fatal(err)
		}
		var payload json.RawMessage
		if err := env.pool.QueryRow(t.Context(), `
			SELECT agent_inbox_notification_payload('input-'||$1,'tenant_acme',agent_actor_id,$2,$1,1,false,false)
			FROM agent_execution_contexts WHERE context_key=$3`,
			messageID, "room:"+testRuntimeInboxRoom, env.contextKey).Scan(&payload); err != nil {
			t.Fatal(err)
		}
		return payload
	}
	type origin struct {
		Accepted struct {
			Messages []struct {
				MessageKind  string `json:"messageKind"`
				FiredRoutine *bool  `json:"firedRoutine"`
				HumanWaiting *bool  `json:"humanWaiting"`
			} `json:"messages"`
		} `json:"acceptedNotification"`
	}
	for _, test := range []struct {
		messageID                  string
		firedRoutine, humanWaiting bool
	}{{"wake-routine", true, false}, {"wake-proactive", false, false}, {"wake-card-answer", false, true}} {
		var got origin
		raw := payload(test.messageID, test.firedRoutine, test.humanWaiting)
		if err := json.Unmarshal(raw, &got); err != nil || len(got.Accepted.Messages) != 1 ||
			got.Accepted.Messages[0].MessageKind != "agent_runtime" ||
			(got.Accepted.Messages[0].FiredRoutine != nil) != test.firedRoutine ||
			(got.Accepted.Messages[0].HumanWaiting != nil) != test.humanWaiting {
			t.Fatalf("%s payload=%s err=%v", test.messageID, raw, err)
		}
	}
	// Only a hidden agent_runtime Message carries the flag.
	if _, err := env.pool.Exec(t.Context(), `
		INSERT INTO messages(id,tenant_id,room_id,author_actor_id,body,segments,message_kind,human_waiting)
		VALUES('chat-waiting','tenant_acme',$1,'actor_acme_alice','hi','[{"type":"text","content":"hi"}]'::jsonb,'conversation',true)`,
		testRuntimeInboxRoom); err == nil {
		t.Fatal("a conversation Message carried human_waiting")
	}
}

// A queued Run lists its Context in the fallback scan once it has waited past
// the grace period, and in the work a new epoch takes up regardless of age,
// without any wake hint reaching the Agent Service.
func TestQueuedInboxRunIsDurableWork(t *testing.T) {
	allowParallelIntegrationTest(t)
	env := newRuntimeStateTestEnv(t)
	useAllActionableRuntimeAgent(t, env)
	if _, err := env.pool.Exec(t.Context(), `UPDATE agent_execution_contexts SET target_residency='suspended' WHERE context_key=$1`, env.contextKey); err != nil {
		t.Fatal(err)
	}
	waiting := func() []string {
		t.Helper()
		keys, err := env.service.ListWaitingContexts(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		return keys
	}
	if keys := waiting(); len(keys) != 0 {
		t.Fatalf("idle Context waits: %v", keys)
	}
	queueRuntimeInboxMessage(t, env, "durable-queued", "1", "queued", false)
	// The fallback scan only reports Runs that waited past its grace period.
	if keys := waiting(); len(keys) != 0 {
		t.Fatalf("fresh queued Run waits: %v", keys)
	}
	if _, err := env.pool.Exec(t.Context(), `UPDATE agent_local_runs SET created_at=clock_timestamp()-interval '31 seconds' WHERE context_key=$1 AND status='queued'`, env.contextKey); err != nil {
		t.Fatal(err)
	}
	if keys := waiting(); len(keys) != 1 || keys[0] != env.contextKey {
		t.Fatalf("waiting Contexts=%v, want the queued one", keys)
	}
	started, err := env.service.StartEpoch(t.Context(), "durable-queued-epoch")
	if err != nil || len(started.WaitingContextKeys) != 1 || started.WaitingContextKeys[0] != env.contextKey {
		t.Fatalf("queued Run was not taken up by a new epoch: %+v %v", started, err)
	}
}

func TestWaitingAndStartupWakeQueriesFilterUnclaimableDocumentAndArchivedTaskRuns(t *testing.T) {
	allowParallelIntegrationTest(t)
	env, alice := newRoomDocumentRealtimeEnvWithRuntimeOptions(t, 0, 0, 0, roomDocumentRuntimeTestOptions{
		revisionExport: true, jobPollInterval: 10 * time.Millisecond,
	})
	ctx := t.Context()
	queries := store.New(env.pool)
	service := agentruntimestate.New(env.pool)
	startRuntimeEpoch(t, service, "wake-filter-epoch")

	assertWakeMembership := func(contextKey string, want bool, stage string) {
		t.Helper()
		queued, err := queries.ListAgentContextsWithQueuedWork(ctx)
		if err != nil {
			t.Fatalf("%s ListAgentContextsWithQueuedWork: %v", stage, err)
		}
		waiting, err := queries.ListAgentContextsWithWaitingRuns(ctx)
		if err != nil {
			t.Fatalf("%s ListAgentContextsWithWaitingRuns: %v", stage, err)
		}
		if got := slices.Contains(queued, contextKey); got != want {
			t.Fatalf("%s ListAgentContextsWithQueuedWork contains %s = %t, want %t (got=%v)", stage, contextKey, got, want, queued)
		}
		if got := slices.Contains(waiting, contextKey); got != want {
			t.Fatalf("%s ListAgentContextsWithWaitingRuns contains %s = %t, want %t (got=%v)", stage, contextKey, got, want, waiting)
		}
	}

	// 1. A claimable alter_ego queued Run appears in both startup and waiting
	// queries once past the grace period, and disappears when task_archive_suspended is set.
	const taskID, taskRoomID = "task_wake_filter", "room_task_wake_filter"
	insertRuntimeRoomMembership(t, env.pool, taskRoomID)
	seedTaskActivityParticipant(t, env, taskID, taskRoomID)
	ensuredTask, err := service.EnsureContext(ctx, agentruntimestate.EnsureContextInput{
		Ref:             agentruntimestate.ContextRef{Kind: "alter_ego", AgentID: testRuntimeAgentID, TaskID: taskID},
		TargetResidency: "active",
	})
	if err != nil {
		t.Fatal(err)
	}
	taskRun, err := service.SubmitTrustedTurn(ctx, agentruntimestate.SubmitTrustedTurnInput{
		ContextKey: ensuredTask.Context.ContextKey,
		Epoch:      "wake-filter-epoch",
		Inputs:     []agentruntimestate.RuntimeInput{runtimeInput("wake-filter-task-1", "trusted_turn", "meta:actor_acme_official:"+taskID, "run task")},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.pool.Exec(ctx, `UPDATE agent_local_runs SET created_at = clock_timestamp() - interval '60 seconds' WHERE run_id = $1`, taskRun.RunID); err != nil {
		t.Fatal(err)
	}
	assertWakeMembership(ensuredTask.Context.ContextKey, true, "active alter_ego queued run")

	if _, err := env.pool.Exec(ctx, `UPDATE agent_execution_contexts SET task_archive_suspended = true WHERE context_key = $1`, ensuredTask.Context.ContextKey); err != nil {
		t.Fatal(err)
	}
	assertWakeMembership(ensuredTask.Context.ContextKey, false, "archived alter_ego context")

	// 2. A pending-anchor Document comment Run is excluded while unclaimable,
	// and appears in both queries once its anchor attaches.
	suffix := strconv.FormatInt(time.Now().UnixNano(), 36)
	roomID := createPrivateRoom(t, env, alice, "Wake filter doc "+suffix, "wake-filter-doc-room-"+suffix)
	addDocumentAgentToRoom(t, env, alice, roomID, "wake-filter-doc-agent-"+suffix)
	doc := createRoomDocumentForCommentRefs(t, env, alice, roomID, "Wake filter doc", "wake-filter-doc-"+suffix)
	status, _, body := env.request(alice, http.MethodPost, "/v0/documents/"+doc.ID+"/comment-threads", map[string]any{
		"current_context": map[string]any{"binding_kind": "room", "context_id": roomID},
		"anchor":          map[string]any{"quoted_text": "selected text", "block_id": "block_wake_filter_1", "context_before": "", "context_after": ""},
		"initial_comment": map[string]any{"segments": []map[string]any{{"type": "text", "content": "Review "}, {"type": "reference", "content": "@official", "actor_id": "actor_acme_official"}}},
		"durable_head":    durableHeadPayload(doc.DurableHead.PersistedSeq, doc.DurableHead.StateHash, doc.DurableHead.StateHashVersion),
	}, "wake-filter-comment-"+suffix)
	if status != http.StatusCreated {
		t.Fatalf("create document comment thread: status=%d body=%s", status, body)
	}
	var thread roomDocumentCommentThreadResponse
	decode(t, body, &thread)
	docRunID := waitForDocumentCommentRun(t, env, thread.Comments[0].ID)
	docContextKey := fmt.Sprintf(`["document","%s","%s"]`, acmeOfficialAgentManagementID, doc.ID)
	if _, err := env.pool.Exec(ctx, `UPDATE agent_local_runs SET created_at = clock_timestamp() - interval '60 seconds' WHERE run_id = $1`, docRunID); err != nil {
		t.Fatal(err)
	}
	var claimable bool
	if err := env.pool.QueryRow(ctx, `SELECT agent_document_run_claimable($1, $2)`, docRunID, docContextKey).Scan(&claimable); err != nil {
		t.Fatal(err)
	}
	if claimable {
		t.Fatalf("pending-anchor document run %s unexpectedly claimable", docRunID)
	}
	assertWakeMembership(docContextKey, false, "pending-anchor document run")

	credential := openRoomDocumentSessionForCommentRefs(t, env, alice, doc.ID, "wake-filter-runtime-"+suffix)
	if check := validateCommentThreadRefs(t, env, doc.ID, []string{thread.ID}); check != "available" {
		t.Fatalf("check anchors: %s", check)
	}
	appendCommentThreadRefs(t, env, doc.ID, credential.claims(t).ActorID, "wake-filter-batch-"+suffix, 0, []string{thread.ID})
	waitForDocumentCommentRunQueued(t, env, docRunID, "active")

	if err := env.pool.QueryRow(ctx, `SELECT agent_document_run_claimable($1, $2)`, docRunID, docContextKey).Scan(&claimable); err != nil {
		t.Fatal(err)
	}
	if !claimable {
		t.Fatalf("attached-anchor document run %s not claimable", docRunID)
	}
	assertWakeMembership(docContextKey, true, "attached-anchor document run")
}
