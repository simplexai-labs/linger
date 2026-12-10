package integration_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/agentauth"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/agentcredential"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/agentsendmessage"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/roomevent"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/store"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/typedcard"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/voicelive"
)

func TestRoomHistoryClearPreservesDirectRoomAndAgent(t *testing.T) {
	allowParallelIntegrationTest(t)
	env := newRoomMembershipEnv(t)
	alice := env.login("alice", alicePassword)
	direct := requestDirectRoom(alice, env.server.URL, "actor_acme_official")
	if direct.status != http.StatusOK && direct.status != http.StatusCreated {
		t.Fatalf("open Direct Room status=%d body=%s", direct.status, direct.body)
	}
	roomID := direct.roomID
	suffix := strconv.FormatInt(time.Now().UnixNano(), 36)
	unclearedRoomID := createPrivateRoom(t, env, alice, "History clear synthetic "+suffix, "history-clear-synthetic-"+suffix)
	syntheticMessageID := "history-clear-synthetic-message-" + suffix
	if _, err := env.pool.Exec(t.Context(), `
		INSERT INTO messages(id,tenant_id,room_id,author_actor_id,body,segments,message_kind)
		VALUES($1,'tenant_acme',$2,'actor_acme_official','Synthetic uncleared','[{"type":"text","content":"Synthetic uncleared"}]','conversation')
	`, syntheticMessageID, unclearedRoomID); err != nil {
		t.Fatalf("seed synthetic Message without room_seq: %v", err)
	}
	env.createMessage(alice, roomID, "Before clear", "history-clear-before-"+suffix)
	env.createMessage(alice, roomID, "Before clear routine", "history-clear-before-routine-"+suffix)
	if _, err := env.pool.Exec(t.Context(), "update messages set fired_routine_id=$2,fired_routine_instruction='test routine',message_kind='agent_runtime' where room_id=$1 and body='Before clear routine'", roomID, "routine-history-clear-"+suffix); err != nil {
		t.Fatalf("mark Routine trigger Message: %v", err)
	}
	var rootMessageID string
	if err := env.pool.QueryRow(t.Context(), "select id from messages where room_id=$1 and body='Before clear'", roomID).Scan(&rootMessageID); err != nil {
		t.Fatalf("read root Message id: %v", err)
	}
	threadRoomID := "room_history_clear_thread_" + suffix
	createThreadRoomFixture(t, env.pool, roomID, threadRoomID, rootMessageID)
	env.createMessage(alice, threadRoomID, "Thread before clear", "history-clear-thread-before-"+suffix)
	if _, err := env.pool.Exec(t.Context(), `
		INSERT INTO voice_sessions(id,tenant_id,room_id,created_by_actor_id,status,provider_room_name,participant_identity,purpose,live_agent_actor_id,closed_at)
		VALUES($1,'tenant_acme',$2,'actor_acme_alice','closed',$3,$3,'chat_live','actor_acme_official',clock_timestamp())
	`, "history-clear-closed-voice-"+suffix, roomID, "history-clear-closed-provider-"+suffix); err != nil {
		t.Fatalf("seed closed Voice Live session: %v", err)
	}
	if _, err := env.pool.Exec(t.Context(), `
		UPDATE agent_local_runs
		SET status='succeeded',terminal='{"type":"succeeded"}'::jsonb,finished_at=clock_timestamp()
		WHERE context_key IN (
			SELECT context_key FROM agent_execution_contexts WHERE room_id=$1
		)
	`, roomID); err != nil {
		t.Fatalf("settle test Run: %v", err)
	}
	if _, err := env.pool.Exec(t.Context(), `
		INSERT INTO agent_local_runs(run_id,context_key,status,status_room_id,terminal,finished_at)
		SELECT $1,context_key,'succeeded',$2,'{"type":"succeeded"}'::jsonb,clock_timestamp()
		FROM agent_execution_contexts WHERE room_id=$3 AND context_kind='meta'
	`, "history-clear-thread-run-"+suffix, threadRoomID, roomID); err != nil {
		t.Fatalf("seed Thread Run: %v", err)
	}
	if _, err := env.pool.Exec(t.Context(), `
		INSERT INTO proactive_conversation_windows(room_id,tenant_id,judged_count)
		VALUES($1,'tenant_acme',7)
	`, roomID); err != nil {
		t.Fatalf("seed proactive window: %v", err)
	}
	if _, err := env.pool.Exec(t.Context(), `
		INSERT INTO proactive_pending_wakes(id,tenant_id,room_id,author_actor_id,agent_actor_id,body,source)
		VALUES
			($2,'tenant_acme',$1,'actor_acme_alice','actor_acme_official','review wake','review'),
			($3,'tenant_acme',$1,'actor_acme_alice','actor_acme_official','event wake','event')
	`, roomID, "history-clear-review-wake-"+suffix, "history-clear-event-wake-"+suffix); err != nil {
		t.Fatalf("seed proactive wakes: %v", err)
	}

	key := "history-clear-" + suffix
	status, _, body := env.request(alice, http.MethodPost, "/v0/rooms/"+roomID+"/history-clear", nil, key)
	if status != http.StatusOK {
		t.Fatalf("clear status=%d body=%s", status, body)
	}
	var response struct {
		RoomID                string `json:"room_id"`
		ClearedThroughRoomSeq int64  `json:"cleared_through_room_seq"`
	}
	if err := json.Unmarshal(body, &response); err != nil {
		t.Fatalf("decode clear response: %v body=%s", err, body)
	}
	if response.RoomID != roomID || response.ClearedThroughRoomSeq < 1 {
		t.Fatalf("unexpected clear response: %+v", response)
	}
	if got := countRows(t, env, "select count(*) from rooms where id=$1 and deleted_at is null and deletion_started_at is null", roomID); got != 1 {
		t.Fatalf("live Room rows=%d want=1", got)
	}
	if got := countRows(t, env, "select count(*) from agent_registrations where actor_id='actor_acme_official' and status='active'"); got != 1 {
		t.Fatalf("active Agent registrations=%d want=1", got)
	}
	if got := countRows(t, env, "select count(*) from room_members where room_id=$1", roomID); got != 2 {
		t.Fatalf("Room memberships=%d want=2", got)
	}
	if got := countRows(t, env, "select count(*) from messages where room_id=$1 and body='Before clear'", roomID); got != 1 {
		t.Fatalf("retained source messages=%d want=1", got)
	}
	if got := countRows(t, env, "select count(*) from room_events where room_id=$1 and event_type='room.history.cleared'", roomID); got != 1 {
		t.Fatalf("history clear events=%d want=1", got)
	}
	if got := countRows(t, env, "select count(*) from agent_execution_contexts where room_id=$1 and context_kind='meta' and terminal_reason is null", roomID); got != 1 {
		t.Fatalf("live meta Contexts=%d want=1", got)
	}
	var resetGeneration int64
	if err := env.pool.QueryRow(t.Context(), "select reset_generation from agent_execution_contexts where room_id=$1 and context_kind='meta'", roomID).Scan(&resetGeneration); err != nil {
		t.Fatalf("read reset generation: %v", err)
	}
	if resetGeneration != 1 {
		t.Fatalf("reset generation=%d want=1", resetGeneration)
	}
	if got := countRows(t, env, "select count(*) from agent_local_runs run join agent_execution_contexts context on context.context_key=run.context_key where context.room_id=$1 and run.history_cleared_at is null", roomID); got != 0 {
		t.Fatalf("unmarked pre-clear Runs=%d want=0", got)
	}
	if got := countRows(t, env, "select count(*) from agent_local_runs run join agent_execution_contexts context on context.context_key=run.context_key where context.room_id=$1 and run.history_cleared_at is not null", roomID); got == 0 {
		t.Fatal("pre-clear Runs were not marked")
	}
	var accountID string
	if err := env.pool.QueryRow(t.Context(), "select account_id from actors where id='actor_acme_alice'").Scan(&accountID); err != nil {
		t.Fatal(err)
	}
	queries := store.New(env.pool)
	routineState, err := queries.GetRoutineLatestOccurrenceState(t.Context(), store.GetRoutineLatestOccurrenceStateParams{RoomID: roomID, RoutineID: "routine-history-clear-" + suffix})
	if err != nil {
		t.Fatalf("read Routine occurrence after clear: %v", err)
	}
	if !routineState.LatestMessageTerminal {
		t.Fatal("cleared Routine occurrence lost its terminal Run link")
	}
	visibleRuns, err := queries.ListVisibleRoomRunStatusesForAccount(t.Context(), store.ListVisibleRoomRunStatusesForAccountParams{AccountID: accountID, RoomID: roomID})
	if err != nil {
		t.Fatal(err)
	}
	if len(visibleRuns) != 0 {
		t.Fatalf("visible cleared Runs=%d want=0", len(visibleRuns))
	}
	visibleThreadRuns, err := queries.ListVisibleRoomRunStatusesForAccount(t.Context(), store.ListVisibleRoomRunStatusesForAccountParams{AccountID: accountID, RoomID: threadRoomID})
	if err != nil {
		t.Fatal(err)
	}
	if len(visibleThreadRuns) != 0 {
		t.Fatalf("visible cleared Thread Runs=%d want=0", len(visibleThreadRuns))
	}
	if got := countRows(t, env, "select count(*) from rooms where id=$1 and history_cleared_through_room_seq>0", threadRoomID); got != 1 {
		t.Fatalf("cleared Thread Rooms=%d want=1", got)
	}
	if got := countRows(t, env, "select count(*) from room_events where room_id=$1 and event_type='room.history.cleared'", threadRoomID); got != 1 {
		t.Fatalf("Thread history clear events=%d want=1", got)
	}
	var contextKey string
	if err := env.pool.QueryRow(t.Context(), "select context_key from agent_execution_contexts where room_id=$1 and context_kind='meta'", roomID).Scan(&contextKey); err != nil {
		t.Fatalf("read meta Context key: %v", err)
	}
	status, contextBody := agentRuntimeStateRequest(t, env.application.Handler(), http.MethodGet,
		"/v0/agent-runtime/context?context_key="+url.QueryEscape(contextKey), teamHubInternalToken, nil)
	if status != http.StatusOK {
		t.Fatalf("read reset Context over HTTP status=%d body=%s", status, contextBody)
	}
	var contextResponse struct {
		ResetGeneration *int64 `json:"reset_generation"`
	}
	if err := json.Unmarshal(contextBody, &contextResponse); err != nil {
		t.Fatalf("decode reset Context HTTP response: %v body=%s", err, contextBody)
	}
	if contextResponse.ResetGeneration == nil || *contextResponse.ResetGeneration != 1 {
		t.Fatalf("HTTP reset_generation=%v want=1", contextResponse.ResetGeneration)
	}
	if _, err := queries.GetVoiceLiveHandoverForContext(t.Context(), contextKey); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("cleared Voice Live handover err=%v want no rows", err)
	}
	handoverMessages, err := queries.ListVoiceLiveHandoverMessages(t.Context(), roomID)
	if err != nil {
		t.Fatalf("read cleared Voice Live handover Messages: %v", err)
	}
	if len(handoverMessages) != 0 {
		t.Fatalf("cleared Voice Live handover Messages=%d want=0", len(handoverMessages))
	}
	voiceSearch, err := queries.SearchVoiceLiveMessagesForAccount(t.Context(), store.SearchVoiceLiveMessagesForAccountParams{AccountID: accountID, TenantID: acmeTenant, Query: "Before clear", PageLimit: 100})
	if err != nil {
		t.Fatal(err)
	}
	if len(voiceSearch) != 0 {
		t.Fatalf("cleared Voice Live search hits=%d want=0", len(voiceSearch))
	}

	var messageID string
	if err := env.pool.QueryRow(t.Context(), "select id from messages where room_id=$1 and body='Before clear'", roomID).Scan(&messageID); err != nil {
		t.Fatalf("read cleared Message id: %v", err)
	}
	dispositions, err := queries.ListRoomMessageDispositions(t.Context(), store.ListRoomMessageDispositionsParams{
		TenantID: acmeTenant, RoomID: roomID, AgentActorID: "actor_acme_official", ContextKey: contextKey,
		InboxID: "room:" + roomID, MessageIds: []string{messageID},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(dispositions) != 0 {
		t.Fatalf("cleared Message dispositions=%v want none", dispositions)
	}
	quoteRequest := humanTextMessage("Quote cleared Message")
	quoteRequest["context_message_ids"] = []string{messageID}
	status, _, body = env.request(alice, http.MethodPost, "/v0/rooms/"+roomID+"/messages", quoteRequest, "history-clear-quote-"+suffix)
	if status != http.StatusBadRequest || !bytes.Contains(body, []byte("INVALID_MESSAGE_CONTEXT")) {
		t.Fatalf("quote cleared Message status=%d body=%s", status, body)
	}
	status, _, body = env.request(alice, http.MethodPut, "/v0/rooms/"+roomID+"/messages/"+messageID+"/reactions/ok", nil, "")
	if status != http.StatusNotFound {
		t.Fatalf("react to cleared Message status=%d body=%s", status, body)
	}
	issued, err := agentcredential.New(env.pool).IssueManaged(t.Context(), acmeOfficialAgentManagementID, "history clear emoji")
	if err != nil {
		t.Fatal(err)
	}
	status, body = postAgentInRoom(t, env, issued.AccessToken, roomID, "/api/agent/v1/emoji-reactions", map[string]any{
		"invocation_id": mcpFileInvocationID("history-clear-emoji-" + suffix), "message_id": messageID, "emoji": "ok",
	})
	if status != http.StatusForbidden {
		t.Fatalf("Agent react to cleared Message status=%d body=%s", status, body)
	}
	if got := countRows(t, env, "select count(*) from room_events where room_id=$1 and event_type='message.reactions.changed' and resource_id=$2", roomID, messageID); got != 0 {
		t.Fatalf("cleared Message reaction events=%d want=0", got)
	}
	if got := countRows(t, env, "select count(*) from memory_source.conversation_messages where id=$1", messageID); got != 0 {
		t.Fatalf("cleared Memory source rows=%d want=0", got)
	}
	if got := countRows(t, env, "select count(*) from memory_source.conversation_messages where id=$1", syntheticMessageID); got != 1 {
		t.Fatalf("uncleared synthetic Memory source rows=%d want=1", got)
	}
	var judgedCount int64
	if err := env.pool.QueryRow(t.Context(), "select judged_count from proactive_conversation_windows where room_id=$1", roomID).Scan(&judgedCount); err != nil {
		t.Fatal(err)
	}
	if judgedCount != 0 {
		t.Fatalf("cleared proactive judged_count=%d want=0", judgedCount)
	}
	if got := countRows(t, env, "select count(*) from proactive_pending_wakes where id=$1 and delivered_at is null", "history-clear-review-wake-"+suffix); got != 0 {
		t.Fatalf("cleared review wakes=%d want=0", got)
	}
	if got := countRows(t, env, "select count(*) from proactive_pending_wakes where id=$1 and delivered_at is null", "history-clear-event-wake-"+suffix); got != 1 {
		t.Fatalf("unrelated event wakes=%d want=1", got)
	}
	visibleConversations, err := queries.CountRoomConversationMessages(t.Context(), roomID)
	if err != nil {
		t.Fatal(err)
	}
	if visibleConversations != 0 {
		t.Fatalf("cleared conversation count=%d want=0", visibleConversations)
	}
	styleCount, err := queries.CountHumanStyleMessages(t.Context(), store.CountHumanStyleMessagesParams{
		TenantID: acmeTenant, OwnerActorID: "actor_acme_alice", MinMessageBytes: 1, MaxMessageBytes: 10000,
		SinceAt: pgtype.Timestamptz{Time: time.Now().Add(-time.Hour), Valid: true},
	})
	if err != nil {
		t.Fatalf("count Human style Messages after clear: %v", err)
	}
	if styleCount.MsgCount != 0 {
		t.Fatalf("cleared Human style Messages=%d want=0", styleCount.MsgCount)
	}
	styleMessages, err := queries.ListHumanStyleMessages(t.Context(), store.ListHumanStyleMessagesParams{
		TenantID: acmeTenant, OwnerActorID: "actor_acme_alice", MinMessageBytes: 1, SampleLimit: 100,
		SinceAt: pgtype.Timestamptz{Time: time.Now().Add(-time.Hour), Valid: true},
		UntilAt: pgtype.Timestamptz{Time: time.Now().Add(time.Hour), Valid: true},
	})
	if err != nil {
		t.Fatalf("list Human style Messages after clear: %v", err)
	}
	for _, row := range styleMessages {
		if row.Body == "Before clear" {
			t.Fatal("Human style sync retained cleared Message")
		}
	}
	status, _, messages := env.request(alice, http.MethodGet, "/v0/rooms/"+roomID+"/messages", nil, "")
	if status != http.StatusOK || bytes.Contains(messages, []byte("Before clear")) {
		t.Fatalf("cleared Message list status=%d body=%s", status, messages)
	}
	if got := countRows(t, env, "select count(*) from agent_history_messages where source_room_id=$1 and body='Before clear'", roomID); got != 0 {
		t.Fatalf("cleared Agent history view rows=%d want=0", got)
	}
	status, _, _ = env.request(alice, http.MethodGet, "/v0/rooms/"+roomID+"/messages/"+messageID, nil, "")
	if status != http.StatusNotFound {
		t.Fatalf("cleared Message read status=%d want=404", status)
	}
	status, _, events := env.request(alice, http.MethodGet, "/v0/rooms/"+roomID+"/events?after=0&limit=200", nil, "")
	if status != http.StatusOK || bytes.Contains(events, []byte("Before clear")) || !bytes.Contains(events, []byte("room.history.cleared")) {
		t.Fatalf("cleared Room events status=%d body=%s", status, events)
	}
	status, _, search := env.request(alice, http.MethodGet, "/v0/tenants/"+acmeTenant+"/messages/search?q=Before%20clear", nil, "")
	if status != http.StatusOK || bytes.Contains(search, []byte("Before clear")) {
		t.Fatalf("cleared Message search status=%d body=%s", status, search)
	}
	status, _, search = env.request(alice, http.MethodGet, "/v0/tenants/"+acmeTenant+"/messages/search?q=Thread%20before%20clear", nil, "")
	if status != http.StatusOK || bytes.Contains(search, []byte("Thread before clear")) {
		t.Fatalf("cleared Thread search status=%d body=%s", status, search)
	}
	status, _, threadMessages := env.request(alice, http.MethodGet, "/v0/rooms/"+threadRoomID+"/messages", nil, "")
	if status != http.StatusOK || bytes.Contains(threadMessages, []byte("Thread before clear")) {
		t.Fatalf("cleared Thread Message list status=%d body=%s", status, threadMessages)
	}
	status, _, rooms := env.request(alice, http.MethodGet, "/v0/tenants/"+acmeTenant+"/rooms", nil, "")
	if status != http.StatusOK || bytes.Contains(rooms, []byte("Before clear")) || bytes.Contains(rooms, []byte(threadRoomID)) {
		t.Fatalf("cleared Room list status=%d body=%s", status, rooms)
	}
	roomRows, err := queries.ListRoomsForTenantAccount(t.Context(), store.ListRoomsForTenantAccountParams{AccountID: accountID, TenantID: acmeTenant, PageLimit: 100})
	if err != nil {
		t.Fatal(err)
	}
	var directRow *store.ListRoomsForTenantAccountRow
	for index := range roomRows {
		if roomRows[index].ID == roomID {
			directRow = &roomRows[index]
		}
		if roomRows[index].ID == threadRoomID {
			t.Fatal("cleared Thread Room remains listed")
		}
	}
	if directRow == nil {
		t.Fatal("Direct Room disappeared from the Room list")
	}
	if directRow.LatestMessagePresent || directRow.LatestMessageRawMessage != "" || directRow.UnreadMessageCount != 0 || directRow.UnreadMentionCount != 0 {
		t.Fatalf("cleared Room preview/unreads leaked: %+v", directRow)
	}
	threadPost := humanTextMessage("Thread after clear")
	status, _, body = env.request(alice, http.MethodPost, "/v0/rooms/"+threadRoomID+"/messages", threadPost, "history-clear-thread-after-"+suffix)
	if status != http.StatusNotFound {
		t.Fatalf("write cleared Thread status=%d body=%s", status, body)
	}
	agentInput := agentSendInput("thread:"+threadRoomID, "agent-invocation-sha256:"+strings.Repeat("a", 64), agentsendmessage.PreparedSegment{Type: "text", Content: "Agent Thread after clear"})
	_, err = newAgentSendService(t, env.pool, agentauth.New(env.pool)).Send(t.Context(), issued.AccessToken, agentInput)
	if !errors.Is(err, agentsendmessage.ErrInboxUnavailable) {
		t.Fatalf("Agent write cleared Thread err=%v want=%v", err, agentsendmessage.ErrInboxUnavailable)
	}
	agentInboxes, err := queries.ListAgentHistoryInboxes(t.Context(), store.ListAgentHistoryInboxesParams{TenantID: acmeTenant, ActorID: "actor_acme_official"})
	if err != nil {
		t.Fatal(err)
	}
	for _, inbox := range agentInboxes {
		if inbox.InboxID == "thread:"+threadRoomID {
			t.Fatal("cleared Thread remains in Agent inbox list")
		}
	}
	canReadThread, err := queries.CanReadAgentHistoryInbox(t.Context(), store.CanReadAgentHistoryInboxParams{TenantID: acmeTenant, ActorID: "actor_acme_official", InboxID: "thread:" + threadRoomID})
	if err != nil {
		t.Fatal(err)
	}
	if canReadThread {
		t.Fatal("cleared Thread remains readable through Agent inbox authorization")
	}
	history, err := store.New(env.pool).ReadAgentHistoryMessages(t.Context(), store.ReadAgentHistoryMessagesParams{
		TenantID: acmeTenant, ActorID: "actor_acme_alice", InboxID: "room:" + roomID, InboxIds: []string{}, MessageIds: []string{}, PageLimit: 100,
	})
	if err != nil {
		t.Fatalf("read cleared Agent history: %v", err)
	}
	for _, row := range history {
		if row.Body == "Before clear" {
			t.Fatal("Agent history retained cleared Message")
		}
	}

	env.createMessage(alice, roomID, "After clear", "history-clear-after-"+suffix)
	var afterClearMessageID string
	if err := env.pool.QueryRow(t.Context(), "select id from messages where room_id=$1 and body='After clear'", roomID).Scan(&afterClearMessageID); err != nil {
		t.Fatal(err)
	}
	if _, err := env.pool.Exec(t.Context(), "update messages set context_message_ids=array[$2::text] where id=$1", afterClearMessageID, messageID); err != nil {
		t.Fatalf("seed legacy cleared context reference: %v", err)
	}
	status, _, messages = env.request(alice, http.MethodGet, "/v0/rooms/"+roomID+"/messages", nil, "")
	if status != http.StatusOK || !bytes.Contains(messages, []byte("After clear")) || bytes.Contains(messages, []byte("Before clear")) {
		t.Fatalf("post-clear Message list status=%d body=%s", status, messages)
	}
	history, err = store.New(env.pool).ReadAgentHistoryMessages(t.Context(), store.ReadAgentHistoryMessagesParams{
		TenantID: acmeTenant, ActorID: "actor_acme_alice", InboxID: "room:" + roomID, InboxIds: []string{}, MessageIds: []string{}, PageLimit: 100,
	})
	if err != nil {
		t.Fatalf("read post-clear Agent history: %v", err)
	}
	foundAfterClear := false
	for _, row := range history {
		foundAfterClear = foundAfterClear || row.Body == "After clear"
	}
	if !foundAfterClear {
		t.Fatal("Agent history did not return post-clear Message")
	}
	visibleConversations, err = queries.CountRoomConversationMessages(t.Context(), roomID)
	if err != nil {
		t.Fatal(err)
	}
	if visibleConversations != 1 {
		t.Fatalf("post-clear conversation count=%d want=1", visibleConversations)
	}
	visibleWindow, err := queries.ListRoomConversationWindow(t.Context(), store.ListRoomConversationWindowParams{
		RoomID: roomID, Skip: 0, Take: 20,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(visibleWindow) != 1 || visibleWindow[0].Body != "After clear" {
		t.Fatalf("post-clear conversation window=%+v", visibleWindow)
	}
	if _, err := env.pool.Exec(t.Context(), `
		INSERT INTO proactive_outputs(message_id,tenant_id,owner_actor_id,room_id,source,local_run_id)
		VALUES($1,'tenant_acme','actor_acme_alice',$2,'review',$3),
		      ($4,'tenant_acme','actor_acme_alice',$2,'review',$5)
	`, messageID, roomID, "history-clear-proactive-run-before-"+suffix, afterClearMessageID, "history-clear-proactive-run-after-"+suffix); err != nil {
		t.Fatalf("seed proactive outputs: %v", err)
	}
	if got := countRows(t, env, "select count(*) from memory_source.proactive_exchanges('tenant_acme','actor_acme_alice',now()+interval '1 hour') where message_id=$1", messageID); got != 0 {
		t.Fatalf("cleared proactive exchange rows=%d want=0", got)
	}
	if got := countRows(t, env, "select count(*) from memory_source.proactive_exchanges('tenant_acme','actor_acme_alice',now()+interval '1 hour') where message_id=$1", afterClearMessageID); got != 1 {
		t.Fatalf("post-clear proactive exchange rows=%d want=1", got)
	}

	status, _, repeated := env.request(alice, http.MethodPost, "/v0/rooms/"+roomID+"/history-clear", nil, key)
	if status != http.StatusOK {
		t.Fatalf("replay status=%d body=%s", status, repeated)
	}
	var replay struct {
		ClearedThroughRoomSeq int64 `json:"cleared_through_room_seq"`
	}
	if err := json.Unmarshal(repeated, &replay); err != nil {
		t.Fatalf("decode replay response: %v body=%s", err, repeated)
	}
	if replay.ClearedThroughRoomSeq != response.ClearedThroughRoomSeq {
		t.Fatalf("replay cutoff=%d want=%d", replay.ClearedThroughRoomSeq, response.ClearedThroughRoomSeq)
	}
	if got := countRows(t, env, "select count(*) from room_events where room_id=$1 and event_type='room.history.cleared'", roomID); got != 1 {
		t.Fatalf("history clear events after replay=%d want=1", got)
	}
	status, _, messages = env.request(alice, http.MethodGet, "/v0/rooms/"+roomID+"/messages", nil, "")
	if status != http.StatusOK || !bytes.Contains(messages, []byte("After clear")) {
		t.Fatalf("idempotent replay changed post-clear history: status=%d body=%s", status, messages)
	}

	if _, err := env.pool.Exec(t.Context(), `
		UPDATE agent_local_runs
		SET status='succeeded',terminal='{"type":"succeeded"}'::jsonb,finished_at=clock_timestamp()
		WHERE context_key IN (
			SELECT context_key FROM agent_execution_contexts WHERE room_id=$1
		)
	`, roomID); err != nil {
		t.Fatalf("settle post-clear Run: %v", err)
	}
	secondKey := "history-clear-second-" + suffix
	status, _, body = env.request(alice, http.MethodPost, "/v0/rooms/"+roomID+"/history-clear", nil, secondKey)
	if status != http.StatusOK {
		t.Fatalf("second clear status=%d body=%s", status, body)
	}
	if err := json.Unmarshal(body, &response); err != nil {
		t.Fatalf("decode second clear response: %v body=%s", err, body)
	}
	if response.ClearedThroughRoomSeq <= replay.ClearedThroughRoomSeq {
		t.Fatalf("second cutoff=%d want greater than %d", response.ClearedThroughRoomSeq, replay.ClearedThroughRoomSeq)
	}
	if got := countRows(t, env, "select count(*) from room_events where room_id=$1 and event_type='room.history.cleared'", roomID); got != 2 {
		t.Fatalf("history clear events after second clear=%d want=2", got)
	}
	if err := env.pool.QueryRow(t.Context(), "select reset_generation from agent_execution_contexts where room_id=$1 and context_kind='meta'", roomID).Scan(&resetGeneration); err != nil {
		t.Fatalf("read second reset generation: %v", err)
	}
	if resetGeneration != 2 {
		t.Fatalf("second reset generation=%d want=2", resetGeneration)
	}
	status, contextBody = agentRuntimeStateRequest(t, env.application.Handler(), http.MethodGet,
		"/v0/agent-runtime/context?context_key="+url.QueryEscape(contextKey), teamHubInternalToken, nil)
	if status != http.StatusOK {
		t.Fatalf("read twice-reset Context over HTTP status=%d body=%s", status, contextBody)
	}
	if err := json.Unmarshal(contextBody, &contextResponse); err != nil {
		t.Fatalf("decode twice-reset Context HTTP response: %v body=%s", err, contextBody)
	}
	if contextResponse.ResetGeneration == nil || *contextResponse.ResetGeneration != 2 {
		t.Fatalf("second HTTP reset_generation=%v want=2", contextResponse.ResetGeneration)
	}
	if got := countRows(t, env, "select count(*) from agent_local_runs run join agent_execution_contexts context on context.context_key=run.context_key where context.room_id=$1 and run.history_cleared_at is null", roomID); got != 0 {
		t.Fatalf("unmarked post-clear Runs=%d want=0", got)
	}
	status, _, messages = env.request(alice, http.MethodGet, "/v0/rooms/"+roomID+"/messages", nil, "")
	if status != http.StatusOK || bytes.Contains(messages, []byte("After clear")) {
		t.Fatalf("second clear Message list status=%d body=%s", status, messages)
	}
}

func TestRoomHistoryClearRejectsBusyDirectRoom(t *testing.T) {
	allowParallelIntegrationTest(t)
	env := newRoomMembershipEnv(t)
	alice := env.login("alice", alicePassword)
	direct := requestDirectRoom(alice, env.server.URL, "actor_acme_official")
	if direct.status != http.StatusOK && direct.status != http.StatusCreated {
		t.Fatalf("open Direct Room status=%d body=%s", direct.status, direct.body)
	}
	env.createMessage(alice, direct.roomID, "Start work", "history-clear-busy-"+strconv.FormatInt(time.Now().UnixNano(), 36))
	status, _, body := env.request(alice, http.MethodPost, "/v0/rooms/"+direct.roomID+"/history-clear", nil, "history-clear-busy-key")
	if status != http.StatusConflict || !bytes.Contains(body, []byte("ROOM_HISTORY_CLEAR_BUSY")) {
		t.Fatalf("busy clear status=%d body=%s", status, body)
	}
	if got := countRows(t, env, "select count(*) from room_events where room_id=$1 and event_type='room.history.cleared'", direct.roomID); got != 0 {
		t.Fatalf("busy clear events=%d want=0", got)
	}
}

func TestRoomHistoryClearRejectsPresentationSequence(t *testing.T) {
	allowParallelIntegrationTest(t)
	env := newRoomMembershipEnv(t)
	alice := env.login("alice", alicePassword)
	direct := requestDirectRoom(alice, env.server.URL, "actor_acme_official")
	if direct.status != http.StatusOK && direct.status != http.StatusCreated {
		t.Fatalf("open Direct Room status=%d body=%s", direct.status, direct.body)
	}
	suffix := strconv.FormatInt(time.Now().UnixNano(), 36)
	for _, status := range []string{"pending", "delivering"} {
		sequenceID := "history-clear-sequence-" + status + "-" + suffix
		if _, err := env.pool.Exec(t.Context(), `
			INSERT INTO agent_presentation_sequences(id,tenant_id,room_id,agent_actor_id,status)
			VALUES($1,'tenant_acme',$2,'actor_acme_official',$3)
		`, sequenceID, direct.roomID, status); err != nil {
			t.Fatalf("seed %s presentation sequence: %v", status, err)
		}
		if _, err := env.pool.Exec(t.Context(), `
			INSERT INTO agent_presentation_sequence_items(sequence_id,position,content,pause_before,not_before)
			VALUES($1,1,'First bubble','none',clock_timestamp()),($1,2,'Second bubble','natural',clock_timestamp()+interval '2 seconds')
		`, sequenceID); err != nil {
			t.Fatalf("seed %s presentation items: %v", status, err)
		}
		assertRoomHistoryClearBusy(t, env, alice, direct.roomID, "history-clear-sequence-key-"+status+"-"+suffix)
		if _, err := env.pool.Exec(t.Context(), "update agent_presentation_sequences set status='canceled' where id=$1", sequenceID); err != nil {
			t.Fatalf("cancel %s presentation sequence: %v", status, err)
		}
	}
}

func TestRoomHistoryClearRejectsOpenDecision(t *testing.T) {
	allowParallelIntegrationTest(t)
	env := newRoomMembershipEnv(t)
	alice := env.login("alice", alicePassword)
	direct := requestDirectRoom(alice, env.server.URL, "actor_acme_official")
	if direct.status != http.StatusOK && direct.status != http.StatusCreated {
		t.Fatalf("open Direct Room status=%d body=%s", direct.status, direct.body)
	}
	suffix := strconv.FormatInt(time.Now().UnixNano(), 36)
	env.createMessage(alice, direct.roomID, "Decision work", "history-clear-decision-"+suffix)
	settleRoomHistoryClearRuns(t, env, direct.roomID)
	var messageID string
	if err := env.pool.QueryRow(t.Context(), "select id from messages where room_id=$1 and body='Decision work'", direct.roomID).Scan(&messageID); err != nil {
		t.Fatal(err)
	}
	if _, err := env.pool.Exec(t.Context(), `
		INSERT INTO message_cards(message_id,tenant_id,room_id,decision_owner_actor_id,card_type,intent)
		VALUES($1,'tenant_acme',$2,'actor_acme_alice','personal_notice','decision_requested')
	`, messageID, direct.roomID); err != nil {
		t.Fatal(err)
	}
	if _, err := env.pool.Exec(t.Context(), `
		INSERT INTO decisions(id,tenant_id,room_id,message_id,kind,requested_by_actor_id,decider_actor_id,status,request,view,expires_at)
		VALUES($1,'tenant_acme',$2,$3,'question','actor_acme_alice','actor_acme_alice','pending','{}','{}',clock_timestamp()+interval '1 hour')
	`, "history-clear-decision-row-"+suffix, direct.roomID, messageID); err != nil {
		t.Fatal(err)
	}
	assertRoomHistoryClearBusy(t, env, alice, direct.roomID, "history-clear-decision-key-"+suffix)

	if _, err := env.pool.Exec(t.Context(), `
		UPDATE decisions SET kind='connection_auth',status='authorizing',answer='{}',decided_at=clock_timestamp(),decided_by_actor_id='actor_acme_alice'
		WHERE id=$1
	`, "history-clear-decision-row-"+suffix); err != nil {
		t.Fatal(err)
	}
	assertRoomHistoryClearBusy(t, env, alice, direct.roomID, "history-clear-authorizing-key-"+suffix)
}

func TestRoomHistoryClearRejectsRunnableDecision(t *testing.T) {
	allowParallelIntegrationTest(t)
	env := newRoomMembershipEnv(t)
	alice := env.login("alice", alicePassword)
	direct := requestDirectRoom(alice, env.server.URL, "actor_acme_official")
	if direct.status != http.StatusOK && direct.status != http.StatusCreated {
		t.Fatalf("open Direct Room status=%d body=%s", direct.status, direct.body)
	}
	suffix := strconv.FormatInt(time.Now().UnixNano(), 36)
	env.createMessage(alice, direct.roomID, "Runnable decision", "history-clear-runnable-decision-"+suffix)
	settleRoomHistoryClearRuns(t, env, direct.roomID)
	var messageID string
	if err := env.pool.QueryRow(t.Context(), "select id from messages where room_id=$1 and body='Runnable decision'", direct.roomID).Scan(&messageID); err != nil {
		t.Fatal(err)
	}
	if _, err := env.pool.Exec(t.Context(), `
		INSERT INTO message_cards(message_id,tenant_id,room_id,decision_owner_actor_id,card_type,intent)
		VALUES($1,'tenant_acme',$2,'actor_acme_alice','personal_notice','decision_requested')
	`, messageID, direct.roomID); err != nil {
		t.Fatal(err)
	}
	decisionID := "history-clear-runnable-decision-row-" + suffix
	if _, err := env.pool.Exec(t.Context(), `
		INSERT INTO decisions(id,tenant_id,room_id,message_id,kind,requested_by_actor_id,decider_actor_id,status,request,view,answer,decided_at,decided_by_actor_id)
		VALUES($1,'tenant_acme',$2,$3,'connector_write','actor_acme_official','actor_acme_alice','approved','{}','{"title":"Write"}','{"decision":"approve"}',clock_timestamp(),'actor_acme_alice')
	`, decisionID, direct.roomID, messageID); err != nil {
		t.Fatal(err)
	}
	assertRoomHistoryClearBusy(t, env, alice, direct.roomID, "history-clear-runnable-approved-"+suffix)
	if _, err := env.pool.Exec(t.Context(), "update decisions set status='executing' where id=$1", decisionID); err != nil {
		t.Fatal(err)
	}
	assertRoomHistoryClearBusy(t, env, alice, direct.roomID, "history-clear-runnable-executing-"+suffix)
}

func TestRoomHistoryClearSkipsClearedDecisionHandoff(t *testing.T) {
	allowParallelIntegrationTest(t)
	env := newRoomMembershipEnv(t)
	alice := env.login("alice", alicePassword)
	direct := requestDirectRoom(alice, env.server.URL, "actor_acme_official")
	if direct.status != http.StatusOK && direct.status != http.StatusCreated {
		t.Fatalf("open Direct Room status=%d body=%s", direct.status, direct.body)
	}
	suffix := strconv.FormatInt(time.Now().UnixNano(), 36)
	env.createMessage(alice, direct.roomID, "Cleared decision", "history-clear-cleared-decision-"+suffix)
	settleRoomHistoryClearRuns(t, env, direct.roomID)
	var messageID string
	if err := env.pool.QueryRow(t.Context(), "select id from messages where room_id=$1 and body='Cleared decision'", direct.roomID).Scan(&messageID); err != nil {
		t.Fatal(err)
	}
	if _, err := env.pool.Exec(t.Context(), `
		INSERT INTO message_cards(message_id,tenant_id,room_id,decision_owner_actor_id,card_type,intent)
		VALUES($1,'tenant_acme',$2,'actor_acme_alice','personal_notice','decision_requested')
	`, messageID, direct.roomID); err != nil {
		t.Fatal(err)
	}
	decisionID := "history-clear-cleared-decision-row-" + suffix
	if _, err := env.pool.Exec(t.Context(), `
		INSERT INTO decisions(id,tenant_id,room_id,message_id,kind,requested_by_actor_id,decider_actor_id,status,request,view,answer,result,decided_at,decided_by_actor_id,finished_at)
		VALUES($1,'tenant_acme',$2,$3,'connector_write','actor_acme_official','actor_acme_alice','denied','{}','{"title":"Write"}','{"decision":"deny","comment":"no"}','{}',clock_timestamp(),'actor_acme_alice',clock_timestamp())
	`, decisionID, direct.roomID, messageID); err != nil {
		t.Fatal(err)
	}
	status, _, body := env.request(alice, http.MethodPost, "/v0/rooms/"+direct.roomID+"/history-clear", nil, "history-clear-cleared-decision-key-"+suffix)
	if status != http.StatusOK {
		t.Fatalf("clear status=%d body=%s", status, body)
	}
	cardChanges := countRows(t, env, "select count(*) from room_events where room_id=$1 and event_type='card.changed' and resource_id=$2", direct.roomID, messageID)
	handoffs := countRows(t, env, "select count(*) from messages where room_id=$1 and message_kind='agent_runtime' and card_context_message_id=$2", direct.roomID, messageID)
	notice, err := typedcard.New(env.pool).HandOffDecision(t.Context(), decisionID)
	if err != nil {
		t.Fatal(err)
	}
	if notice.Text == "" {
		t.Fatal("denied decision lost its AlterEgo notice text")
	}
	if got := countRows(t, env, "select count(*) from room_events where room_id=$1 and event_type='card.changed' and resource_id=$2", direct.roomID, messageID); got != cardChanges {
		t.Fatalf("cleared decision card changes=%d want=%d", got, cardChanges)
	}
	if got := countRows(t, env, "select count(*) from messages where room_id=$1 and message_kind='agent_runtime' and card_context_message_id=$2", direct.roomID, messageID); got != handoffs {
		t.Fatalf("cleared decision handoffs=%d want=%d", got, handoffs)
	}
}

func TestRoomHistoryClearRetiresRuntimePermissionApprovals(t *testing.T) {
	allowParallelIntegrationTest(t)
	for _, scope := range []string{"once", "task"} {
		t.Run(scope, func(t *testing.T) {
			env := newRoomMembershipEnv(t)
			alice := env.login("alice", alicePassword)
			direct := requestDirectRoom(alice, env.server.URL, "actor_acme_official")
			if direct.status != http.StatusOK && direct.status != http.StatusCreated {
				t.Fatalf("open Direct Room status=%d body=%s", direct.status, direct.body)
			}
			settleRoomHistoryClearRuns(t, env, direct.roomID)
			suffix := strconv.FormatInt(time.Now().UnixNano(), 36)
			env.createMessage(alice, direct.roomID, "Runtime permission "+scope, "history-clear-runtime-permission-"+scope+"-"+suffix)
			var messageID string
			if err := env.pool.QueryRow(t.Context(), "select id from messages where room_id=$1 and body=$2", direct.roomID, "Runtime permission "+scope).Scan(&messageID); err != nil {
				t.Fatal(err)
			}
			if _, err := env.pool.Exec(t.Context(), `
				INSERT INTO message_cards(message_id,tenant_id,room_id,decision_owner_actor_id,card_type,intent)
				VALUES($1,'tenant_acme',$2,'actor_acme_alice','personal_notice','decision_requested')
			`, messageID, direct.roomID); err != nil {
				t.Fatal(err)
			}
			var contextKey string
			if err := env.pool.QueryRow(t.Context(), "select context_key from agent_execution_contexts where room_id=$1 and context_kind='meta'", direct.roomID).Scan(&contextKey); err != nil {
				t.Fatal(err)
			}
			digest := "sha256:" + strings.Repeat("a", 64)
			request, err := json.Marshal(map[string]any{
				"context_key": contextKey, "action_digest": digest,
				"runtime": map[string]any{"execution_run_ref": "history-clear-runtime-run-" + suffix},
			})
			if err != nil {
				t.Fatal(err)
			}
			view, err := json.Marshal(map[string]any{
				"title": "Run guarded action",
				"computer_app": map[string]any{
					"bundle_id": "com.apple.Safari", "app_name": "Safari",
					"computer_id": "history-clear-computer", "can_remember": true,
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			answer, err := json.Marshal(map[string]any{"decision": "approve", "approval_scope": scope})
			if err != nil {
				t.Fatal(err)
			}
			decisionID := "history-clear-runtime-permission-row-" + scope + "-" + suffix
			if _, err := env.pool.Exec(t.Context(), `
				INSERT INTO decisions(id,tenant_id,room_id,message_id,kind,requested_by_actor_id,decider_actor_id,status,request,view,answer,decided_at,decided_by_actor_id,expires_at)
				VALUES($1,'tenant_acme',$2,$3,'runtime_permission','actor_acme_official','actor_acme_alice','approved',$4,$5,$6,clock_timestamp(),'actor_acme_alice',clock_timestamp()+interval '1 hour')
			`, decisionID, direct.roomID, messageID, request, view, answer); err != nil {
				t.Fatal(err)
			}
			settleRoomHistoryClearRuns(t, env, direct.roomID)
			status, _, body := env.request(alice, http.MethodPost, "/v0/rooms/"+direct.roomID+"/history-clear", nil, "history-clear-runtime-permission-key-"+scope+"-"+suffix)
			if status != http.StatusOK {
				t.Fatalf("clear status=%d body=%s", status, body)
			}
			cards := typedcard.New(env.pool)
			var consumedID string
			if scope == "once" {
				consumedID, err = cards.ConsumeRuntimePermission(t.Context(), contextKey, digest)
			} else {
				consumedID, err = cards.ClaimRuntimeComputerTaskApproval(t.Context(), contextKey, "com.apple.Safari", "history-clear-runtime-run-"+suffix)
			}
			if err != nil {
				t.Fatal(err)
			}
			if consumedID != "" {
				t.Fatalf("cleared %s approval was consumed: %s", scope, consumedID)
			}
			var decisionStatus string
			if err := env.pool.QueryRow(t.Context(), "select status from decisions where id=$1", decisionID).Scan(&decisionStatus); err != nil {
				t.Fatal(err)
			}
			if decisionStatus != "approved" {
				t.Fatalf("cleared approval status=%s want=approved", decisionStatus)
			}
			if got := countRows(t, env, "select count(*) from room_events where room_id=$1 and event_type='card.changed' and resource_id=$2", direct.roomID, messageID); got != 0 {
				t.Fatalf("cleared approval card changes=%d want=0", got)
			}
		})
	}
}

func TestRoomHistoryClearFencesRuntimePermissionConsumption(t *testing.T) {
	allowParallelIntegrationTest(t)
	env := newRoomMembershipEnv(t)
	alice := env.login("alice", alicePassword)
	direct := requestDirectRoom(alice, env.server.URL, "actor_acme_official")
	if direct.status != http.StatusOK && direct.status != http.StatusCreated {
		t.Fatalf("open Direct Room status=%d body=%s", direct.status, direct.body)
	}
	suffix := strconv.FormatInt(time.Now().UnixNano(), 36)
	env.createMessage(alice, direct.roomID, "Fenced runtime permission", "history-clear-fenced-permission-"+suffix)
	var messageID string
	if err := env.pool.QueryRow(t.Context(), "select id from messages where room_id=$1 and body='Fenced runtime permission'", direct.roomID).Scan(&messageID); err != nil {
		t.Fatal(err)
	}
	if _, err := env.pool.Exec(t.Context(), `
		INSERT INTO message_cards(message_id,tenant_id,room_id,decision_owner_actor_id,card_type,intent)
		VALUES($1,'tenant_acme',$2,'actor_acme_alice','personal_notice','decision_requested')
	`, messageID, direct.roomID); err != nil {
		t.Fatal(err)
	}
	var contextKey string
	if err := env.pool.QueryRow(t.Context(), "select context_key from agent_execution_contexts where room_id=$1 and context_kind='meta'", direct.roomID).Scan(&contextKey); err != nil {
		t.Fatal(err)
	}
	digest := "sha256:" + strings.Repeat("b", 64)
	request, err := json.Marshal(map[string]any{"context_key": contextKey, "action_digest": digest})
	if err != nil {
		t.Fatal(err)
	}
	decisionID := "history-clear-fenced-permission-row-" + suffix
	if _, err := env.pool.Exec(t.Context(), `
		INSERT INTO decisions(id,tenant_id,room_id,message_id,kind,requested_by_actor_id,decider_actor_id,status,request,view,answer,decided_at,decided_by_actor_id,expires_at)
		VALUES($1,'tenant_acme',$2,$3,'runtime_permission','actor_acme_official','actor_acme_alice','approved',$4,'{"title":"Run guarded action"}','{"decision":"approve","approval_scope":"once"}',clock_timestamp(),'actor_acme_alice',clock_timestamp()+interval '1 hour')
	`, decisionID, direct.roomID, messageID, request); err != nil {
		t.Fatal(err)
	}
	settleRoomHistoryClearRuns(t, env, direct.roomID)

	holdConnection, err := env.pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer holdConnection.Release()
	holdTx, err := holdConnection.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer holdTx.Rollback(t.Context())
	if err := store.New(holdTx).AcquireAdvisoryTransactionLock(t.Context(), "room-mutation|"+direct.roomID); err != nil {
		t.Fatal(err)
	}
	var holdPID int32
	if err := holdTx.QueryRow(t.Context(), "select pg_backend_pid()").Scan(&holdPID); err != nil {
		t.Fatal(err)
	}
	consumedResults := make(chan string, 1)
	consumeErrors := make(chan error, 1)
	go func() {
		id, err := typedcard.New(env.pool).ConsumeRuntimePermission(t.Context(), contextKey, digest)
		consumedResults <- id
		consumeErrors <- err
	}()
	waitForRoomWriterBlockedBy(t, env, holdPID)
	if _, err := holdTx.Exec(t.Context(), "update rooms set history_cleared_through_room_seq=next_room_seq where id=$1", direct.roomID); err != nil {
		t.Fatal(err)
	}
	if err := holdTx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	select {
	case id := <-consumedResults:
		if err := <-consumeErrors; err != nil {
			t.Fatal(err)
		}
		if id != "" {
			t.Fatalf("fenced cleared approval was consumed: %s", id)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("permission consumption did not finish after the Room fence was released")
	}
	var status string
	if err := env.pool.QueryRow(t.Context(), "select status from decisions where id=$1", decisionID).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != "approved" {
		t.Fatalf("fenced cleared approval status=%s want=approved", status)
	}
	if got := countRows(t, env, "select count(*) from room_events where room_id=$1 and event_type='card.changed' and resource_id=$2", direct.roomID, messageID); got != 0 {
		t.Fatalf("fenced cleared approval card changes=%d want=0", got)
	}
}

func TestRuntimeComputerTaskApprovalClaimAllowsNullExpiry(t *testing.T) {
	allowParallelIntegrationTest(t)
	env := newRoomMembershipEnv(t)
	alice := env.login("alice", alicePassword)
	direct := requestDirectRoom(alice, env.server.URL, "actor_acme_official")
	if direct.status != http.StatusOK && direct.status != http.StatusCreated {
		t.Fatalf("open Direct Room status=%d body=%s", direct.status, direct.body)
	}
	suffix := strconv.FormatInt(time.Now().UnixNano(), 36)
	env.createMessage(alice, direct.roomID, "Nullable task approval", "history-clear-null-expiry-"+suffix)
	var messageID string
	if err := env.pool.QueryRow(t.Context(), "select id from messages where room_id=$1 and body='Nullable task approval'", direct.roomID).Scan(&messageID); err != nil {
		t.Fatal(err)
	}
	if _, err := env.pool.Exec(t.Context(), `
		INSERT INTO message_cards(message_id,tenant_id,room_id,decision_owner_actor_id,card_type,intent)
		VALUES($1,'tenant_acme',$2,'actor_acme_alice','personal_notice','decision_requested')
	`, messageID, direct.roomID); err != nil {
		t.Fatal(err)
	}
	contextKey := `["meta","agent-management-acme-official","room","` + direct.roomID + `"]`
	request, err := json.Marshal(map[string]any{"context_key": contextKey})
	if err != nil {
		t.Fatal(err)
	}
	decisionID := "history-clear-null-expiry-row-" + suffix
	if _, err := env.pool.Exec(t.Context(), `
		INSERT INTO decisions(id,tenant_id,room_id,message_id,kind,requested_by_actor_id,decider_actor_id,status,request,view,answer,decided_at,decided_by_actor_id)
		VALUES($1,'tenant_acme',$2,$3,'runtime_permission','actor_acme_official','actor_acme_alice','approved',$4,'{"title":"Control Safari","computer_app":{"bundle_id":"com.apple.Safari","app_name":"Safari","computer_id":"computer-null-expiry","can_remember":true}}','{"decision":"approve","approval_scope":"task"}',clock_timestamp(),'actor_acme_alice')
	`, decisionID, direct.roomID, messageID, request); err != nil {
		t.Fatal(err)
	}
	claimedID, err := typedcard.New(env.pool).ClaimRuntimeComputerTaskApproval(t.Context(), contextKey, "com.apple.Safari", "run-null-expiry-"+suffix)
	if err != nil {
		t.Fatal(err)
	}
	if claimedID != decisionID {
		t.Fatalf("nullable-expiry task approval claimed=%q want=%q", claimedID, decisionID)
	}
	var status string
	if err := env.pool.QueryRow(t.Context(), "select status from decisions where id=$1", decisionID).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != "consumed" {
		t.Fatalf("nullable-expiry task approval status=%s want=consumed", status)
	}
}

func TestRoomHistoryClearPreservesAlterEgoRuntimePermissionConsumption(t *testing.T) {
	allowParallelIntegrationTest(t)
	for _, scenario := range []string{"clear", "delete"} {
		t.Run(scenario, func(t *testing.T) {
			env := newRoomMembershipEnv(t)
			alice := env.login("alice", alicePassword)
			direct := requestDirectRoom(alice, env.server.URL, "actor_acme_official")
			if direct.status != http.StatusOK && direct.status != http.StatusCreated {
				t.Fatalf("open Direct Room status=%d body=%s", direct.status, direct.body)
			}
			suffix := strconv.FormatInt(time.Now().UnixNano(), 36)
			env.createMessage(alice, direct.roomID, "AlterEgo runtime permission "+scenario, "history-clear-alterego-permission-"+scenario+"-"+suffix)
			var messageID string
			if err := env.pool.QueryRow(t.Context(), "select id from messages where room_id=$1 and body=$2", direct.roomID, "AlterEgo runtime permission "+scenario).Scan(&messageID); err != nil {
				t.Fatal(err)
			}
			if _, err := env.pool.Exec(t.Context(), `
				INSERT INTO message_cards(message_id,tenant_id,room_id,decision_owner_actor_id,card_type,intent)
				VALUES($1,'tenant_acme',$2,'actor_acme_alice','personal_notice','decision_requested')
			`, messageID, direct.roomID); err != nil {
				t.Fatal(err)
			}
			contextKey := `["alter_ego","task-history-clear"]`
			digest := "sha256:" + strings.Repeat("c", 64)
			request, err := json.Marshal(map[string]any{"context_key": contextKey, "action_digest": digest})
			if err != nil {
				t.Fatal(err)
			}
			decisionID := "history-clear-alterego-permission-row-" + scenario + "-" + suffix
			if _, err := env.pool.Exec(t.Context(), `
				INSERT INTO decisions(id,tenant_id,room_id,message_id,kind,requested_by_actor_id,decider_actor_id,alter_ego_task_id,status,request,view,answer,decided_at,decided_by_actor_id,expires_at)
				VALUES($1,'tenant_acme',$2,$3,'runtime_permission','actor_acme_official','actor_acme_alice','task-history-clear','approved',$4,'{"title":"Run guarded action"}','{"decision":"approve","approval_scope":"once"}',clock_timestamp(),'actor_acme_alice',clock_timestamp()+interval '1 hour')
			`, decisionID, direct.roomID, messageID, request); err != nil {
				t.Fatal(err)
			}
			settleRoomHistoryClearRuns(t, env, direct.roomID)
			if scenario == "clear" {
				status, _, body := env.request(alice, http.MethodPost, "/v0/rooms/"+direct.roomID+"/history-clear", nil, "history-clear-alterego-key-"+suffix)
				if status != http.StatusOK {
					t.Fatalf("clear status=%d body=%s", status, body)
				}
			} else {
				if _, err := env.pool.Exec(t.Context(), "update rooms set deletion_started_at=clock_timestamp(),deletion_started_by_actor_id='actor_acme_alice' where id=$1", direct.roomID); err != nil {
					t.Fatal(err)
				}
			}
			consumedID, err := typedcard.New(env.pool).ConsumeRuntimePermission(t.Context(), contextKey, digest)
			if err != nil {
				t.Fatal(err)
			}
			if consumedID != decisionID {
				t.Fatalf("AlterEgo approval after %s consumed=%q want=%q", scenario, consumedID, decisionID)
			}
			var decisionStatus string
			if err := env.pool.QueryRow(t.Context(), "select status from decisions where id=$1", decisionID).Scan(&decisionStatus); err != nil {
				t.Fatal(err)
			}
			if decisionStatus != "consumed" {
				t.Fatalf("AlterEgo approval status=%s want=consumed", decisionStatus)
			}
			if got := countRows(t, env, "select count(*) from room_events where room_id=$1 and event_type='card.changed' and resource_id=$2", direct.roomID, messageID); got != 0 {
				t.Fatalf("AlterEgo approval after %s card changes=%d want=0", scenario, got)
			}
		})
	}
}

func TestRoomHistoryClearRejectsActiveVoiceLive(t *testing.T) {
	allowParallelIntegrationTest(t)
	env := newRoomMembershipEnv(t)
	alice := env.login("alice", alicePassword)
	direct := requestDirectRoom(alice, env.server.URL, "actor_acme_official")
	if direct.status != http.StatusOK && direct.status != http.StatusCreated {
		t.Fatalf("open Direct Room status=%d body=%s", direct.status, direct.body)
	}
	suffix := strconv.FormatInt(time.Now().UnixNano(), 36)
	if _, err := env.pool.Exec(t.Context(), `
		INSERT INTO voice_sessions(id,tenant_id,room_id,created_by_actor_id,status,provider_room_name,participant_identity,purpose,live_agent_actor_id,live_lease_until)
		VALUES($1,'tenant_acme',$2,'actor_acme_alice','connected',$3,$3,'chat_live','actor_acme_official',clock_timestamp()+interval '1 minute')
	`, "history-clear-voice-"+suffix, direct.roomID, "history-clear-provider-"+suffix); err != nil {
		t.Fatal(err)
	}
	assertRoomHistoryClearBusy(t, env, alice, direct.roomID, "history-clear-voice-key-"+suffix)
}

func TestRoomHistoryClearMarksOnlyClosedChatLiveVoiceSessionsCleared(t *testing.T) {
	allowParallelIntegrationTest(t)
	env := newRoomMembershipEnv(t)
	alice := env.login("alice", alicePassword)
	direct := requestDirectRoom(alice, env.server.URL, "actor_acme_official")
	if direct.status != http.StatusOK && direct.status != http.StatusCreated {
		t.Fatalf("open Direct Room status=%d body=%s", direct.status, direct.body)
	}
	settleRoomHistoryClearRuns(t, env, direct.roomID)
	suffix := strconv.FormatInt(time.Now().UnixNano(), 36)
	closedLiveID := "history-clear-closed-live-" + suffix
	activeHardwareID := "history-clear-active-hardware-" + suffix
	closedHardwareID := "history-clear-closed-hardware-" + suffix
	activeDictationID := "history-clear-active-dictation-" + suffix
	closedDictationID := "history-clear-closed-dictation-" + suffix
	if _, err := env.pool.Exec(t.Context(), `
		INSERT INTO voice_sessions(id,tenant_id,room_id,created_by_actor_id,status,provider_room_name,participant_identity,purpose,closed_at)
		VALUES
			($1,'tenant_acme',$6,'actor_acme_alice','closed',$1||'-provider',$1||'-participant','chat_live',clock_timestamp()),
			($2,'tenant_acme',$6,'actor_acme_alice','connected',$2||'-provider',$2||'-participant','hardware_control',NULL),
			($3,'tenant_acme',$6,'actor_acme_alice','closed',$3||'-provider',$3||'-participant','hardware_control',clock_timestamp()),
			($4,'tenant_acme',$6,'actor_acme_alice','connected',$4||'-provider',$4||'-participant','chat_dictation',NULL),
			($5,'tenant_acme',$6,'actor_acme_alice','closed',$5||'-provider',$5||'-participant','chat_dictation',clock_timestamp())
	`, closedLiveID, activeHardwareID, closedHardwareID, activeDictationID, closedDictationID, direct.roomID); err != nil {
		t.Fatal(err)
	}
	status, _, body := env.request(alice, http.MethodPost, "/v0/rooms/"+direct.roomID+"/history-clear", nil, "history-clear-voice-scope-key-"+suffix)
	if status != http.StatusOK {
		t.Fatalf("clear status=%d body=%s", status, body)
	}
	for _, testCase := range []struct {
		id      string
		cleared int
	}{
		{closedLiveID, 1},
		{activeHardwareID, 0},
		{closedHardwareID, 0},
		{activeDictationID, 0},
		{closedDictationID, 0},
	} {
		if got := countRows(t, env, "select count(*) from voice_sessions where id=$1 and history_cleared_at is not null", testCase.id); got != testCase.cleared {
			t.Fatalf("voice session %s cleared=%d want=%d", testCase.id, got, testCase.cleared)
		}
	}
}

func newDirectHistoryClearVoiceFixture(t *testing.T) (*testEnv, *http.Client, string, string, string) {
	t.Helper()
	env, alice, _, groupSessionID := newVoiceLiveRoom(t)
	if status, _, body := env.request(alice, http.MethodDelete, "/v0/voice-sessions/"+groupSessionID, nil, "history-clear-close-group-live"); status != http.StatusOK {
		t.Fatalf("close group Voice Live session=%d body=%s", status, body)
	}
	direct := requestDirectRoom(alice, env.server.URL, "actor_acme_official")
	if direct.status != http.StatusOK && direct.status != http.StatusCreated {
		t.Fatalf("open Direct Room status=%d body=%s", direct.status, direct.body)
	}
	suffix := strconv.FormatInt(time.Now().UnixNano(), 36)
	status, _, body := env.request(alice, http.MethodPost, "/v0/rooms/"+direct.roomID+"/voice-sessions", map[string]any{"purpose": "chat_live"}, "history-clear-live-session-"+suffix)
	var voice struct {
		ID string `json:"id"`
	}
	decode(t, body, &voice)
	if status != http.StatusCreated || voice.ID == "" {
		t.Fatalf("create Direct Voice Live session=%d body=%s", status, body)
	}
	turnID := "lt_clear_" + suffix
	status, _, body = env.request(alice, http.MethodPost, "/v0/rooms/"+direct.roomID+"/messages", map[string]any{
		"raw_message": "@official remember the final reply",
		"segments": []map[string]any{
			{"type": "reference", "content": "@official", "target": "actor_acme_official", "target_type": "agent"},
			{"type": "text", "content": " remember the final reply"},
		},
		"voice_live_turn": map[string]any{"voice_session_id": voice.ID, "turn_id": turnID},
	}, "history-clear-live-turn-"+suffix)
	if status != http.StatusCreated {
		t.Fatalf("create Voice Live turn=%d body=%s", status, body)
	}
	status, _, body = env.request(alice, http.MethodDelete, "/v0/voice-sessions/"+voice.ID, nil, "history-clear-live-close-"+suffix)
	if status != http.StatusOK {
		t.Fatalf("close Voice Live session=%d body=%s", status, body)
	}
	settleRoomHistoryClearRuns(t, env, direct.roomID)
	return env, alice, direct.roomID, voice.ID, turnID
}

func waitForRoomWriterBlockedBy(t *testing.T, env *testEnv, blockerPID int32) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		var blocked bool
		if err := env.pool.QueryRow(t.Context(), `
			SELECT EXISTS(
				SELECT 1 FROM pg_stat_activity
				WHERE $1=ANY(pg_blocking_pids(pid))
			)
		`, blockerPID).Scan(&blocked); err != nil {
			t.Fatal(err)
		}
		if blocked {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("Room writer did not block on the Room mutation fence")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestRoomHistoryClearRejectsLateVoiceLiveReplyAfterClear(t *testing.T) {
	allowParallelIntegrationTest(t)
	env, _, roomID, sessionID, turnID := newDirectHistoryClearVoiceFixture(t)
	suffix := strconv.FormatInt(time.Now().UnixNano(), 36)
	holdConnection, err := env.pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer holdConnection.Release()
	holdTx, err := holdConnection.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer holdTx.Rollback(t.Context())
	if err := store.New(holdTx).AcquireAdvisoryTransactionLock(t.Context(), "room-mutation|"+roomID); err != nil {
		t.Fatal(err)
	}
	var holdPID int32
	if err := holdTx.QueryRow(t.Context(), "select pg_backend_pid()").Scan(&holdPID); err != nil {
		t.Fatal(err)
	}
	replyResults := make(chan error, 1)
	go func() {
		_, err := voicelive.SaveReply(t.Context(), env.pool, sessionID, "history-clear-late-reply-"+suffix, turnID, "Late spoken reply")
		replyResults <- err
	}()
	waitForRoomWriterBlockedBy(t, env, holdPID)
	if _, err := holdTx.Exec(t.Context(), "update rooms set history_cleared_through_room_seq=next_room_seq where id=$1", roomID); err != nil {
		t.Fatal(err)
	}
	if _, err := holdTx.Exec(t.Context(), "update voice_sessions set history_cleared_at=clock_timestamp() where id=$1", sessionID); err != nil {
		t.Fatal(err)
	}
	if err := holdTx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-replyResults:
		if !errors.Is(err, voicelive.ErrNotFound) {
			t.Fatalf("late Voice Live reply err=%v want=%v", err, voicelive.ErrNotFound)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("late Voice Live reply did not finish")
	}
	if got := countRows(t, env, "select count(*) from messages where room_id=$1 and body='Late spoken reply'", roomID); got != 0 {
		t.Fatalf("late Voice Live reply rows=%d want=0", got)
	}
}

func TestRoomHistoryClearWaitsForVoiceLiveReplyBeforeCutoff(t *testing.T) {
	allowParallelIntegrationTest(t)
	env, alice, roomID, sessionID, turnID := newDirectHistoryClearVoiceFixture(t)
	suffix := strconv.FormatInt(time.Now().UnixNano(), 36)
	holdConnection, err := env.pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer holdConnection.Release()
	holdTx, err := holdConnection.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer holdTx.Rollback(t.Context())
	if err := store.New(holdTx).AcquireRoomMutationFence(t.Context(), roomID); err != nil {
		t.Fatal(err)
	}
	var holdPID int32
	if err := holdTx.QueryRow(t.Context(), "select pg_backend_pid()").Scan(&holdPID); err != nil {
		t.Fatal(err)
	}
	reply, err := voicelive.SaveReply(t.Context(), env.pool, sessionID, "history-clear-early-reply-"+suffix, turnID, "Early spoken reply")
	if err != nil || reply.MessageID == "" {
		t.Fatalf("early Voice Live reply=%+v err=%v", reply, err)
	}
	type clearResult struct {
		status int
		body   []byte
		err    error
	}
	clearResults := make(chan clearResult, 1)
	go func() {
		request, err := http.NewRequest(http.MethodPost, env.server.URL+"/v0/rooms/"+roomID+"/history-clear", nil)
		if err != nil {
			clearResults <- clearResult{err: err}
			return
		}
		request.Header.Set("Idempotency-Key", "history-clear-live-reply-first-"+suffix)
		response, err := alice.Do(request)
		if err != nil {
			clearResults <- clearResult{err: err}
			return
		}
		defer response.Body.Close()
		body, err := io.ReadAll(response.Body)
		clearResults <- clearResult{status: response.StatusCode, body: body, err: err}
	}()
	waitForRoomWriterBlockedBy(t, env, holdPID)
	if err := holdTx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	select {
	case result := <-clearResults:
		if result.err != nil || result.status != http.StatusOK {
			t.Fatalf("clear after Voice Live reply status=%d body=%s err=%v", result.status, result.body, result.err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("history clear did not finish after Voice Live reply")
	}
	var cutoff, replySeq int64
	if err := env.pool.QueryRow(t.Context(), "select history_cleared_through_room_seq from rooms where id=$1", roomID).Scan(&cutoff); err != nil {
		t.Fatal(err)
	}
	if err := env.pool.QueryRow(t.Context(), "select room_seq from messages where id=$1", reply.MessageID).Scan(&replySeq); err != nil {
		t.Fatal(err)
	}
	if replySeq > cutoff {
		t.Fatalf("Voice Live reply seq=%d remains above cutoff=%d", replySeq, cutoff)
	}
	status, _, body := env.request(alice, http.MethodGet, "/v0/rooms/"+roomID+"/messages", nil, "")
	if status != http.StatusOK || bytes.Contains(body, []byte("Early spoken reply")) {
		t.Fatalf("cleared Voice Live reply leaked status=%d body=%s", status, body)
	}
}

func settleRoomHistoryClearRuns(t *testing.T, env *testEnv, roomID string) {
	t.Helper()
	if _, err := env.pool.Exec(t.Context(), `
		UPDATE agent_local_runs
		SET status='succeeded',terminal='{"type":"succeeded"}'::jsonb,finished_at=clock_timestamp()
		WHERE context_key IN (
			SELECT context_key FROM agent_execution_contexts WHERE room_id=$1
		)
	`, roomID); err != nil {
		t.Fatalf("settle test Runs: %v", err)
	}
}

func assertRoomHistoryClearBusy(t *testing.T, env *testEnv, alice *http.Client, roomID, key string) {
	t.Helper()
	status, _, body := env.request(alice, http.MethodPost, "/v0/rooms/"+roomID+"/history-clear", nil, key)
	if status != http.StatusConflict || !bytes.Contains(body, []byte("ROOM_HISTORY_CLEAR_BUSY")) {
		t.Fatalf("busy clear status=%d body=%s", status, body)
	}
	if got := countRows(t, env, "select count(*) from room_events where room_id=$1 and event_type='room.history.cleared'", roomID); got != 0 {
		t.Fatalf("busy clear events=%d want=0", got)
	}
}

func TestRoomHistoryClearRejectsNonDirectRoom(t *testing.T) {
	allowParallelIntegrationTest(t)
	env := newRoomMembershipEnv(t)
	alice := env.login("alice", alicePassword)
	suffix := strconv.FormatInt(time.Now().UnixNano(), 36)
	roomID := createPrivateRoom(t, env, alice, "History clear group "+suffix, "history-clear-group-"+suffix)
	status, _, body := env.request(alice, http.MethodPost, "/v0/rooms/"+roomID+"/history-clear", nil, "history-clear-group-key-"+suffix)
	if status != http.StatusConflict || !bytes.Contains(body, []byte("DIRECT_ROOM_REQUIRED")) {
		t.Fatalf("group clear status=%d body=%s", status, body)
	}
}

func TestRoomHistoryClearConcurrentCallsShareOneCutoff(t *testing.T) {
	allowParallelIntegrationTest(t)
	env := newRoomMembershipEnv(t)
	alice := env.login("alice", alicePassword)
	direct := requestDirectRoom(alice, env.server.URL, "actor_acme_official")
	if direct.status != http.StatusOK && direct.status != http.StatusCreated {
		t.Fatalf("open Direct Room status=%d body=%s", direct.status, direct.body)
	}
	type clearResult struct {
		status int
		body   []byte
		err    error
	}
	results := make(chan clearResult, 2)
	for _, key := range []string{"history-clear-concurrent-a", "history-clear-concurrent-b"} {
		go func(key string) {
			request, err := http.NewRequest(http.MethodPost, env.server.URL+"/v0/rooms/"+direct.roomID+"/history-clear", nil)
			if err != nil {
				results <- clearResult{err: err}
				return
			}
			request.Header.Set("Idempotency-Key", key)
			response, err := alice.Do(request)
			if err != nil {
				results <- clearResult{err: err}
				return
			}
			defer response.Body.Close()
			body, err := io.ReadAll(response.Body)
			results <- clearResult{status: response.StatusCode, body: body, err: err}
		}(key)
	}
	first := <-results
	second := <-results
	if first.err != nil || second.err != nil {
		t.Fatalf("concurrent clear errors: first=%v second=%v", first.err, second.err)
	}
	if first.status != http.StatusOK || second.status != http.StatusOK {
		t.Fatalf("concurrent clear statuses: first=%d %s second=%d %s", first.status, first.body, second.status, second.body)
	}
	var firstResponse, secondResponse ClearHistoryResponse
	if err := json.Unmarshal(first.body, &firstResponse); err != nil {
		t.Fatalf("decode first concurrent response: %v", err)
	}
	if err := json.Unmarshal(second.body, &secondResponse); err != nil {
		t.Fatalf("decode second concurrent response: %v", err)
	}
	if firstResponse.ClearedThroughRoomSeq != secondResponse.ClearedThroughRoomSeq {
		t.Fatalf("concurrent cutoffs differ: first=%d second=%d", firstResponse.ClearedThroughRoomSeq, secondResponse.ClearedThroughRoomSeq)
	}
	if got := countRows(t, env, "select count(*) from room_events where room_id=$1 and event_type='room.history.cleared'", direct.roomID); got != 1 {
		t.Fatalf("concurrent history clear events=%d want=1", got)
	}
	var resetGeneration int64
	if err := env.pool.QueryRow(t.Context(), "select reset_generation from agent_execution_contexts where room_id=$1 and context_kind='meta'", direct.roomID).Scan(&resetGeneration); err != nil {
		t.Fatal(err)
	}
	if resetGeneration != 1 {
		t.Fatalf("concurrent reset generation=%d want=1", resetGeneration)
	}
}

func TestRoomHistoryClearFencesThreadCreation(t *testing.T) {
	allowParallelIntegrationTest(t)
	env := newRoomMembershipEnv(t)
	alice := env.login("alice", alicePassword)
	direct := requestDirectRoom(alice, env.server.URL, "actor_acme_official")
	if direct.status != http.StatusOK && direct.status != http.StatusCreated {
		t.Fatalf("open Direct Room status=%d body=%s", direct.status, direct.body)
	}
	suffix := strconv.FormatInt(time.Now().UnixNano(), 36)
	env.createMessage(alice, direct.roomID, "Fenced Thread root", "history-clear-thread-fence-root-"+suffix)
	var rootMessageID string
	if err := env.pool.QueryRow(t.Context(), "select id from messages where room_id=$1 and body='Fenced Thread root'", direct.roomID).Scan(&rootMessageID); err != nil {
		t.Fatal(err)
	}

	holdConnection, err := env.pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer holdConnection.Release()
	holdTx, err := holdConnection.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer holdTx.Rollback(t.Context())
	if err := store.New(holdTx).AcquireAdvisoryTransactionLock(t.Context(), "room-mutation|"+direct.roomID); err != nil {
		t.Fatal(err)
	}
	var holdPID int32
	if err := holdTx.QueryRow(t.Context(), "select pg_backend_pid()").Scan(&holdPID); err != nil {
		t.Fatal(err)
	}

	type threadResult struct {
		status int
		body   []byte
		err    error
	}
	threadResults := make(chan threadResult, 1)
	go func() {
		request, err := http.NewRequest(http.MethodPost, env.server.URL+"/v0/rooms/"+direct.roomID+"/messages/"+rootMessageID+"/thread", nil)
		if err != nil {
			threadResults <- threadResult{err: err}
			return
		}
		response, err := alice.Do(request)
		if err != nil {
			threadResults <- threadResult{err: err}
			return
		}
		defer response.Body.Close()
		body, err := io.ReadAll(response.Body)
		threadResults <- threadResult{status: response.StatusCode, body: body, err: err}
	}()
	waitForRoomWriterBlockedBy(t, env, holdPID)
	select {
	case result := <-threadResults:
		t.Fatalf("Thread creation completed before the Room mutation fence was released: status=%d body=%s err=%v", result.status, result.body, result.err)
	default:
	}
	if err := holdTx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	select {
	case result := <-threadResults:
		if result.err != nil || result.status != http.StatusCreated {
			t.Fatalf("Thread creation after fence release status=%d body=%s err=%v", result.status, result.body, result.err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("Thread creation did not finish after the Room mutation fence was released")
	}
	var threadRoomID string
	if err := env.pool.QueryRow(t.Context(), "select id from rooms where parent_room_id=$1 and root_message_id=$2", direct.roomID, rootMessageID).Scan(&threadRoomID); err != nil {
		t.Fatal(err)
	}
	var cutoff int64
	if err := env.pool.QueryRow(t.Context(), "select history_cleared_through_room_seq from rooms where id=$1", threadRoomID).Scan(&cutoff); err != nil {
		t.Fatal(err)
	}
	if cutoff != 0 {
		t.Fatalf("new Thread cutoff=%d want=0", cutoff)
	}
}

func TestRoomHistoryClearHidesPreClearCommentMentions(t *testing.T) {
	allowParallelIntegrationTest(t)
	env := newRoomMembershipEnv(t)
	alice := env.login("alice", alicePassword)
	direct := requestDirectRoom(alice, env.server.URL, "actor_acme_official")
	if direct.status != http.StatusOK && direct.status != http.StatusCreated {
		t.Fatalf("open Direct Room status=%d body=%s", direct.status, direct.body)
	}
	suffix := strconv.FormatInt(time.Now().UnixNano(), 36)
	if _, err := roomevent.Append(t.Context(), store.New(env.pool), roomevent.Input{
		TenantID: acmeTenant, RoomID: direct.roomID, EventType: "document.comment.changed",
		ActorID: "actor_acme_alice", ResourceID: "history-clear-comment-" + suffix,
		Payload: map[string]any{
			"kind": "document.comment.changed", "attention_actor_ids": []string{"actor_acme_alice"},
		},
	}); err != nil {
		t.Fatal(err)
	}
	status, _, body := env.request(alice, http.MethodPost, "/v0/rooms/"+direct.roomID+"/history-clear", nil, "history-clear-comment-key-"+suffix)
	if status != http.StatusOK {
		t.Fatalf("clear status=%d body=%s", status, body)
	}
	var accountID string
	if err := env.pool.QueryRow(t.Context(), "select account_id from actors where id='actor_acme_alice'").Scan(&accountID); err != nil {
		t.Fatal(err)
	}
	rooms, err := store.New(env.pool).ListRoomsForTenantAccount(t.Context(), store.ListRoomsForTenantAccountParams{
		TenantID: acmeTenant, AccountID: accountID, PageLimit: 100,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, room := range rooms {
		if room.ID == direct.roomID {
			if room.UnreadMentionCount != 0 {
				t.Fatalf("cleared comment mention count=%d want=0", room.UnreadMentionCount)
			}
			return
		}
	}
	t.Fatal("Direct Room missing from Room list")
}

func TestRoomHistoryClearIgnoresRetiredThreadVisibility(t *testing.T) {
	allowParallelIntegrationTest(t)
	env := newRoomMembershipEnv(t)
	alice := env.login("alice", alicePassword)
	direct := requestDirectRoom(alice, env.server.URL, "actor_acme_official")
	if direct.status != http.StatusOK && direct.status != http.StatusCreated {
		t.Fatalf("open Direct Room status=%d body=%s", direct.status, direct.body)
	}
	suffix := strconv.FormatInt(time.Now().UnixNano(), 36)
	env.createMessage(alice, direct.roomID, "Retired Thread root", "history-clear-retired-thread-root-"+suffix)
	var rootMessageID string
	if err := env.pool.QueryRow(t.Context(), "select id from messages where room_id=$1 and body='Retired Thread root'", direct.roomID).Scan(&rootMessageID); err != nil {
		t.Fatal(err)
	}
	threadRoomID := "room_history_clear_retired_thread_" + suffix
	createThreadRoomFixture(t, env.pool, direct.roomID, threadRoomID, rootMessageID)
	settleRoomHistoryClearRuns(t, env, direct.roomID)
	if _, err := env.pool.Exec(t.Context(), "update rooms set deletion_started_at=clock_timestamp(),deletion_started_by_actor_id='actor_acme_alice' where id=$1", threadRoomID); err != nil {
		t.Fatal(err)
	}
	clear := func(key string) ClearHistoryResponse {
		t.Helper()
		status, _, body := env.request(alice, http.MethodPost, "/v0/rooms/"+direct.roomID+"/history-clear", nil, key)
		if status != http.StatusOK {
			t.Fatalf("clear status=%d body=%s", status, body)
		}
		var response ClearHistoryResponse
		if err := json.Unmarshal(body, &response); err != nil {
			t.Fatal(err)
		}
		return response
	}
	first := clear("history-clear-retired-thread-first-" + suffix)
	second := clear("history-clear-retired-thread-second-" + suffix)
	if first.ClearedThroughRoomSeq != second.ClearedThroughRoomSeq {
		t.Fatalf("retired Thread changed cutoff: first=%d second=%d", first.ClearedThroughRoomSeq, second.ClearedThroughRoomSeq)
	}
	if got := countRows(t, env, "select count(*) from room_events where room_id=$1 and event_type='room.history.cleared'", direct.roomID); got != 1 {
		t.Fatalf("retired Thread caused repeated clear events=%d want=1", got)
	}
	var resetGeneration int64
	if err := env.pool.QueryRow(t.Context(), "select reset_generation from agent_execution_contexts where room_id=$1 and context_kind='meta'", direct.roomID).Scan(&resetGeneration); err != nil {
		t.Fatal(err)
	}
	if resetGeneration != 1 {
		t.Fatalf("retired Thread reset generation=%d want=1", resetGeneration)
	}
}

func TestRoomHistoryClearSerializesVoiceSessionCreation(t *testing.T) {
	allowParallelIntegrationTest(t)
	t.Run("history clear waits for the Voice session fence", func(t *testing.T) {
		env := newRoomMembershipEnv(t)
		alice := env.login("alice", alicePassword)
		direct := requestDirectRoom(alice, env.server.URL, "actor_acme_official")
		if direct.status != http.StatusOK && direct.status != http.StatusCreated {
			t.Fatalf("open Direct Room status=%d body=%s", direct.status, direct.body)
		}
		settleRoomHistoryClearRuns(t, env, direct.roomID)
		holdConnection, err := env.pool.Acquire(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer holdConnection.Release()
		holdTx, err := holdConnection.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer holdTx.Rollback(t.Context())
		if err := store.New(holdTx).AcquireAdvisoryTransactionLock(t.Context(), "room-voice-session|"+direct.roomID); err != nil {
			t.Fatal(err)
		}
		var holdPID int32
		if err := holdTx.QueryRow(t.Context(), "select pg_backend_pid()").Scan(&holdPID); err != nil {
			t.Fatal(err)
		}
		type clearResult struct {
			status int
			body   []byte
			err    error
		}
		clearResults := make(chan clearResult, 1)
		go func() {
			request, err := http.NewRequest(http.MethodPost, env.server.URL+"/v0/rooms/"+direct.roomID+"/history-clear", nil)
			if err != nil {
				clearResults <- clearResult{err: err}
				return
			}
			request.Header.Set("Idempotency-Key", "history-clear-voice-fence-"+strconv.FormatInt(time.Now().UnixNano(), 36))
			response, err := alice.Do(request)
			if err != nil {
				clearResults <- clearResult{err: err}
				return
			}
			defer response.Body.Close()
			body, err := io.ReadAll(response.Body)
			clearResults <- clearResult{status: response.StatusCode, body: body, err: err}
		}()
		waitForRoomWriterBlockedBy(t, env, holdPID)
		if err := holdTx.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
		select {
		case result := <-clearResults:
			if result.err != nil || result.status != http.StatusOK {
				t.Fatalf("clear after Voice fence release status=%d body=%s err=%v", result.status, result.body, result.err)
			}
		case <-time.After(30 * time.Second):
			t.Fatal("history clear did not finish after the Voice fence was released")
		}
	})

	t.Run("Voice session waits for the history-clear fence", func(t *testing.T) {
		env, alice, roomID, _, _ := newDirectHistoryClearVoiceFixture(t)
		holdConnection, err := env.pool.Acquire(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer holdConnection.Release()
		holdTx, err := holdConnection.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer holdTx.Rollback(t.Context())
		if err := store.New(holdTx).AcquireAdvisoryTransactionLock(t.Context(), "room-voice-session|"+roomID); err != nil {
			t.Fatal(err)
		}
		var holdPID int32
		if err := holdTx.QueryRow(t.Context(), "select pg_backend_pid()").Scan(&holdPID); err != nil {
			t.Fatal(err)
		}
		type voiceResult struct {
			status int
			body   []byte
			err    error
		}
		voiceResults := make(chan voiceResult, 1)
		go func() {
			request, err := http.NewRequest(http.MethodPost, env.server.URL+"/v0/rooms/"+roomID+"/voice-sessions", strings.NewReader(`{"purpose":"chat_live"}`))
			if err != nil {
				voiceResults <- voiceResult{err: err}
				return
			}
			request.Header.Set("Content-Type", "application/json")
			request.Header.Set("Idempotency-Key", "history-clear-voice-create-"+strconv.FormatInt(time.Now().UnixNano(), 36))
			response, err := alice.Do(request)
			if err != nil {
				voiceResults <- voiceResult{err: err}
				return
			}
			defer response.Body.Close()
			body, err := io.ReadAll(response.Body)
			voiceResults <- voiceResult{status: response.StatusCode, body: body, err: err}
		}()
		deadline := time.Now().Add(30 * time.Second)
		for {
			var blocked bool
			if err := env.pool.QueryRow(t.Context(), `
				SELECT EXISTS(
					SELECT 1 FROM pg_stat_activity
					WHERE $1=ANY(pg_blocking_pids(pid))
				)
			`, holdPID).Scan(&blocked); err != nil {
				t.Fatal(err)
			}
			if blocked {
				break
			}
			select {
			case result := <-voiceResults:
				t.Fatalf("Voice session finished before the history-clear fence: status=%d body=%s err=%v", result.status, result.body, result.err)
			default:
			}
			if time.Now().After(deadline) {
				t.Fatal("Voice session did not block on the history-clear fence")
			}
			time.Sleep(10 * time.Millisecond)
		}
		if err := holdTx.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
		select {
		case result := <-voiceResults:
			if result.err != nil || result.status != http.StatusCreated {
				t.Fatalf("Voice session after fence release status=%d body=%s err=%v", result.status, result.body, result.err)
			}
		case <-time.After(30 * time.Second):
			t.Fatal("Voice session did not finish after the history-clear fence was released")
		}
	})
}

func TestRoomHistoryClearAndPresentationSequenceDoNotDeadlock(t *testing.T) {
	allowParallelIntegrationTest(t)
	env := newRoomMembershipEnv(t)
	alice := env.login("alice", alicePassword)
	direct := requestDirectRoom(alice, env.server.URL, "actor_acme_official")
	if direct.status != http.StatusOK && direct.status != http.StatusCreated {
		t.Fatalf("open Direct Room status=%d body=%s", direct.status, direct.body)
	}
	roomID := direct.roomID
	suffix := strconv.FormatInt(time.Now().UnixNano(), 36)
	env.createMessage(alice, roomID, "Start work", "history-clear-deadlock-message-"+suffix)
	settleRoomHistoryClearRuns(t, env, roomID)
	var managementID, agentID string
	if err := env.pool.QueryRow(t.Context(), `
		SELECT agent_management_id,actor_id FROM agent_registrations
		WHERE actor_id='actor_acme_official' AND tenant_id='tenant_acme'
	`).Scan(&managementID, &agentID); err != nil {
		t.Fatal(err)
	}

	clearConnection, err := env.pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer clearConnection.Release()
	clearTx, err := clearConnection.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer clearTx.Rollback(t.Context())
	var clearPID int32
	if err := clearTx.QueryRow(t.Context(), "select pg_backend_pid()").Scan(&clearPID); err != nil {
		t.Fatal(err)
	}
	if _, err := clearTx.Exec(t.Context(), "set local deadlock_timeout='100ms'"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.New(clearTx).GetRoomMemberForUpdate(t.Context(), store.GetRoomMemberForUpdateParams{
		RoomID: roomID, ActorID: agentID,
	}); err != nil {
		t.Fatalf("hold membership lock: %v", err)
	}

	sequenceConnection, err := env.pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer sequenceConnection.Release()
	sequenceTx, err := sequenceConnection.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer sequenceTx.Rollback(t.Context())
	var sequencePID int32
	if err := sequenceTx.QueryRow(t.Context(), "select pg_backend_pid()").Scan(&sequencePID); err != nil {
		t.Fatal(err)
	}
	sequenceResults := make(chan error, 1)
	go func() {
		service := agentsendmessage.NewPresentationSequenceService(env.pool)
		_, err := service.CreateAuthorizedInTx(t.Context(), sequenceTx, agentsendmessage.AuthorizedPresentationSequenceInput{
			RoomID: roomID, TenantID: acmeTenant, AgentActorID: agentID, AgentManagementID: managementID,
			IdempotencyKey: "history-clear-deadlock-sequence-" + suffix,
			Items: []agentsendmessage.PresentationItem{
				{Content: "First", PauseBefore: agentsendmessage.PresentationPauseNone},
				{Content: "Second", PauseBefore: agentsendmessage.PresentationPauseBrief},
			},
		})
		if err == nil {
			err = sequenceTx.Commit(t.Context())
		}
		sequenceResults <- err
	}()

	deadline := time.Now().Add(30 * time.Second)
	for {
		var blocked bool
		if err := env.pool.QueryRow(t.Context(), `
			SELECT EXISTS(
				SELECT 1 FROM pg_stat_activity
				WHERE pid=$2 AND $1=ANY(pg_blocking_pids(pid))
			)
		`, clearPID, sequencePID).Scan(&blocked); err != nil {
			t.Fatal(err)
		}
		if blocked {
			break
		}
		select {
		case sequenceErr := <-sequenceResults:
			t.Fatalf("presentation sequence finished before the coordinated lock wait: %v", sequenceErr)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("presentation sequence did not block on the membership lock")
		}
		time.Sleep(10 * time.Millisecond)
	}

	if err := store.New(clearTx).AcquireAdvisoryTransactionLock(t.Context(), "room-mutation|"+roomID); err != nil {
		t.Fatalf("history clear and presentation sequence deadlocked: %v", err)
	}
	if err := clearTx.Commit(t.Context()); err != nil {
		t.Fatalf("commit history clear lock transaction: %v", err)
	}
	select {
	case sequenceErr := <-sequenceResults:
		var postgresError *pgconn.PgError
		if errors.As(sequenceErr, &postgresError) && postgresError.Code == "40P01" {
			t.Fatalf("history clear and presentation sequence deadlocked: %v", sequenceErr)
		}
		if sequenceErr != nil {
			t.Fatalf("presentation sequence error: %v", sequenceErr)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("presentation sequence did not finish")
	}
}

func TestRoomHistoryClearWaitsForPendingWakeDeliveryLock(t *testing.T) {
	allowParallelIntegrationTest(t)
	env := newRoomMembershipEnv(t)
	alice := env.login("alice", alicePassword)
	direct := requestDirectRoom(alice, env.server.URL, "actor_acme_official")
	if direct.status != http.StatusOK && direct.status != http.StatusCreated {
		t.Fatalf("open Direct Room status=%d body=%s", direct.status, direct.body)
	}
	roomID := direct.roomID
	suffix := strconv.FormatInt(time.Now().UnixNano(), 36)
	env.createMessage(alice, roomID, "Wake lock work", "history-clear-wake-lock-message-"+suffix)
	settleRoomHistoryClearRuns(t, env, roomID)
	wakeID := "history-clear-wake-lock-" + suffix
	if _, err := env.pool.Exec(t.Context(), `
		INSERT INTO proactive_pending_wakes(id,tenant_id,room_id,author_actor_id,agent_actor_id,body,source)
		VALUES($1,'tenant_acme',$2,'actor_acme_alice','actor_acme_official','review wake','review')
	`, wakeID, roomID); err != nil {
		t.Fatal(err)
	}

	holdConnection, err := env.pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer holdConnection.Release()
	holdTx, err := holdConnection.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer holdTx.Rollback(t.Context())
	if _, err := holdTx.Exec(t.Context(), "set local deadlock_timeout = '100ms'"); err != nil {
		t.Fatal(err)
	}
	if err := store.New(holdTx).LockRoomPendingWakes(t.Context(), roomID); err != nil {
		t.Fatal(err)
	}
	var holdPID int32
	if err := holdTx.QueryRow(t.Context(), "select pg_backend_pid()").Scan(&holdPID); err != nil {
		t.Fatal(err)
	}

	type clearResult struct {
		status int
		body   []byte
		err    error
	}
	clearResults := make(chan clearResult, 1)
	go func() {
		request, err := http.NewRequest(http.MethodPost, env.server.URL+"/v0/rooms/"+roomID+"/history-clear", nil)
		if err != nil {
			clearResults <- clearResult{err: err}
			return
		}
		request.Header.Set("Idempotency-Key", "history-clear-wake-lock-"+suffix)
		response, err := alice.Do(request)
		if err != nil {
			clearResults <- clearResult{err: err}
			return
		}
		defer response.Body.Close()
		body, err := io.ReadAll(response.Body)
		clearResults <- clearResult{status: response.StatusCode, body: body, err: err}
	}()

	deadline := time.Now().Add(30 * time.Second)
	for {
		var blocked int
		if err := env.pool.QueryRow(t.Context(), `
			SELECT count(*) FROM pg_stat_activity
			WHERE datname=current_database() AND $1=ANY(pg_blocking_pids(pid))
		`, holdPID).Scan(&blocked); err != nil {
			t.Fatal(err)
		}
		if blocked > 0 {
			break
		}
		select {
		case cleared := <-clearResults:
			t.Fatalf("history clear did not wait for pending wake delivery lock: status=%d body=%s err=%v", cleared.status, cleared.body, cleared.err)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("history clear did not reach the pending wake delivery lock")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, err := store.New(holdTx).ListRoomMentionTargets(t.Context(), store.ListRoomMentionTargetsParams{
		RoomID: roomID, ActorIds: []string{"actor_acme_official"},
	}); err != nil {
		t.Fatalf("pending wake delivery deadlocked with history clear: %v", err)
	}
	if err := holdTx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	select {
	case cleared := <-clearResults:
		if cleared.err != nil || cleared.status != http.StatusOK {
			t.Fatalf("history clear after wake lock: status=%d body=%s err=%v", cleared.status, cleared.body, cleared.err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("history clear did not finish after wake lock release")
	}
	if got := countRows(t, env, "select count(*) from proactive_pending_wakes where id=$1", wakeID); got != 0 {
		t.Fatalf("review wake survived history clear: %d", got)
	}
}

func TestRoomHistoryClearDoesNotDeadlockWithLatePresentationStatus(t *testing.T) {
	allowParallelIntegrationTest(t)
	env := newRoomMembershipEnv(t)
	alice := env.login("alice", alicePassword)
	direct := requestDirectRoom(alice, env.server.URL, "actor_acme_official")
	if direct.status != http.StatusOK && direct.status != http.StatusCreated {
		t.Fatalf("open Direct Room status=%d body=%s", direct.status, direct.body)
	}
	settleRoomHistoryClearRuns(t, env, direct.roomID)
	suffix := strconv.FormatInt(time.Now().UnixNano(), 36)
	runID := "history-clear-late-status-run-" + suffix
	if _, err := env.pool.Exec(t.Context(), `
		INSERT INTO agent_local_runs(run_id,context_key,status,status_room_id,terminal,finished_at)
		SELECT $1,context_key,'succeeded',$2,'{"type":"succeeded"}'::jsonb,clock_timestamp()
		FROM agent_execution_contexts WHERE room_id=$2 AND context_kind='meta'
	`, runID, direct.roomID); err != nil {
		t.Fatal(err)
	}

	statusConnection, err := env.pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer statusConnection.Release()
	statusTx, err := statusConnection.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer statusTx.Rollback(t.Context())
	if _, err := statusTx.Exec(t.Context(), "set local deadlock_timeout = '100ms'"); err != nil {
		t.Fatal(err)
	}
	if err := store.New(statusTx).LockAgentLocalRunForVisibility(t.Context(), runID); err != nil {
		t.Fatal(err)
	}
	var statusPID int32
	if err := statusTx.QueryRow(t.Context(), "select pg_backend_pid()").Scan(&statusPID); err != nil {
		t.Fatal(err)
	}

	type clearResult struct {
		status int
		body   []byte
		err    error
	}
	clearResults := make(chan clearResult, 1)
	go func() {
		request, err := http.NewRequest(http.MethodPost, env.server.URL+"/v0/rooms/"+direct.roomID+"/history-clear", nil)
		if err != nil {
			clearResults <- clearResult{err: err}
			return
		}
		request.Header.Set("Idempotency-Key", "history-clear-late-status-key-"+suffix)
		response, err := alice.Do(request)
		if err != nil {
			clearResults <- clearResult{err: err}
			return
		}
		defer response.Body.Close()
		body, err := io.ReadAll(response.Body)
		clearResults <- clearResult{status: response.StatusCode, body: body, err: err}
	}()

	deadline := time.Now().Add(30 * time.Second)
	for {
		var blocked int
		if err := env.pool.QueryRow(t.Context(), `
			SELECT count(*) FROM pg_stat_activity
			WHERE datname=current_database() AND $1=ANY(pg_blocking_pids(pid))
		`, statusPID).Scan(&blocked); err != nil {
			t.Fatal(err)
		}
		if blocked > 0 {
			break
		}
		select {
		case cleared := <-clearResults:
			t.Fatalf("history clear did not wait for the terminal Run lock: status=%d body=%s err=%v", cleared.status, cleared.body, cleared.err)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("history clear did not reach the terminal Run lock")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, err := store.New(statusTx).LockAgentRunStatusRoom(t.Context(), direct.roomID); err != nil {
		t.Fatalf("late presentation status deadlocked with history clear: %v", err)
	}
	if err := statusTx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	select {
	case cleared := <-clearResults:
		if cleared.err != nil || cleared.status != http.StatusOK {
			t.Fatalf("history clear after Run lock release: status=%d body=%s err=%v", cleared.status, cleared.body, cleared.err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("history clear did not finish after Run lock release")
	}
	if got := countRows(t, env, "select count(*) from agent_local_runs where run_id=$1 and history_cleared_at is not null", runID); got != 1 {
		t.Fatalf("terminal Run cleared=%d want=1", got)
	}
}

func TestAgentSendMessageThreadRoomLocksMembershipBeforeThreadRoom(t *testing.T) {
	allowParallelIntegrationTest(t)
	env := newRoomMembershipEnv(t)
	alice := env.login("alice", alicePassword)
	direct := requestDirectRoom(alice, env.server.URL, "actor_acme_official")
	if direct.status != http.StatusOK && direct.status != http.StatusCreated {
		t.Fatalf("open Direct Room status=%d body=%s", direct.status, direct.body)
	}
	suffix := strconv.FormatInt(time.Now().UnixNano(), 36)
	rootMessageID := "history-clear-agent-thread-root-" + suffix
	if _, err := env.pool.Exec(t.Context(), `
		INSERT INTO messages(id,tenant_id,room_id,author_actor_id,body,segments,message_kind)
		VALUES($1,'tenant_acme',$2,'actor_acme_official','Agent Thread root','[{"type":"text","content":"Agent Thread root"}]','conversation')
	`, rootMessageID, direct.roomID); err != nil {
		t.Fatal(err)
	}
	threadRoomID := "room_history_clear_agent_thread_" + suffix
	createThreadRoomFixture(t, env.pool, direct.roomID, threadRoomID, rootMessageID)

	threadConnection, err := env.pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer threadConnection.Release()
	threadTx, err := threadConnection.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer threadTx.Rollback(t.Context())
	if _, err := store.New(threadTx).GetAgentSendMessageThreadRoom(t.Context(), store.GetAgentSendMessageThreadRoomParams{
		ThreadID: threadRoomID, TenantID: "tenant_acme", AgentActorID: "actor_acme_official",
	}); err != nil {
		t.Fatal(err)
	}
	roomConnection, err := env.pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer roomConnection.Release()
	roomTx, err := roomConnection.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer roomTx.Rollback(t.Context())
	roomCtx, roomCancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer roomCancel()
	if _, err := roomTx.Exec(roomCtx, "select id from rooms where id=$1 for no key update", threadRoomID); err != nil {
		t.Fatalf("Agent Thread write kept a conflicting SHARE lock on the Thread Room: %v", err)
	}

	membershipConnection, err := env.pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer membershipConnection.Release()
	membershipTx, err := membershipConnection.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer membershipTx.Rollback(t.Context())
	membershipCtx, membershipCancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer membershipCancel()
	if _, err := membershipTx.Exec(membershipCtx, "select actor_id from room_members where room_id=$1 and actor_id=$2 for no key update", direct.roomID, "actor_acme_official"); err != nil {
		t.Fatalf("Agent Thread write kept a conflicting SHARE lock on parent membership: %v", err)
	}
}

func TestRoomHistoryClearRoomLocksCompatibleWithThreadKeyShare(t *testing.T) {
	allowParallelIntegrationTest(t)
	env := newRoomMembershipEnv(t)
	alice := env.login("alice", alicePassword)
	direct := requestDirectRoom(alice, env.server.URL, "actor_acme_official")
	if direct.status != http.StatusOK && direct.status != http.StatusCreated {
		t.Fatalf("open Direct Room status=%d body=%s", direct.status, direct.body)
	}
	suffix := strconv.FormatInt(time.Now().UnixNano(), 36)
	rootMessageKey := "history-clear-thread-lock-root-" + suffix
	env.createMessage(alice, direct.roomID, "Thread lock root", rootMessageKey)
	var rootMessageID string
	if err := env.pool.QueryRow(t.Context(), "select id from messages where room_id=$1 and body='Thread lock root'", direct.roomID).Scan(&rootMessageID); err != nil {
		t.Fatal(err)
	}
	threadRoomID := "room_history_clear_thread_lock_" + suffix
	createThreadRoomFixture(t, env.pool, direct.roomID, threadRoomID, rootMessageID)

	holderConnection, err := env.pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer holderConnection.Release()
	holderTx, err := holderConnection.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer holderTx.Rollback(t.Context())
	if _, err := holderTx.Exec(t.Context(), "select id from rooms where id=$1 for key share", threadRoomID); err != nil {
		t.Fatal(err)
	}
	clearConnection, err := env.pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer clearConnection.Release()
	clearTx, err := clearConnection.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer clearTx.Rollback(t.Context())
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	lockedRoomIDs, err := store.New(clearTx).LockHistoryClearRooms(ctx, direct.roomID)
	if err != nil {
		t.Fatalf("history clear Room locks conflicted with Thread KEY SHARE: %v", err)
	}
	wantFirst, wantSecond := direct.roomID, threadRoomID
	if wantFirst > wantSecond {
		wantFirst, wantSecond = wantSecond, wantFirst
	}
	if len(lockedRoomIDs) != 2 || lockedRoomIDs[0] != wantFirst || lockedRoomIDs[1] != wantSecond {
		t.Fatalf("history clear locked Rooms=%v want=[%s %s]", lockedRoomIDs, wantFirst, wantSecond)
	}
}

type ClearHistoryResponse struct {
	RoomID                string `json:"room_id"`
	ClearedThroughRoomSeq int64  `json:"cleared_through_room_seq"`
}
