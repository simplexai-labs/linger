package integration_test

import (
	"encoding/json"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/agentruntimestate"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/store"
)

func TestSQLVisibilityClassificationAndOpenPromotion(t *testing.T) {
	allowParallelIntegrationTest(t)
	env := newRuntimeStateTestEnv(t)
	ctx := t.Context()
	queries := store.New(env.pool)

	cases := []struct {
		name       string
		payload    string
		inbox      string
		sourceKind string
		wantKind   string
	}{
		{
			name:       "taskmeta callback",
			payload:    `{"sourceInboxIds":["taskmeta:task_42"]}`,
			inbox:      "taskmeta:task_42",
			sourceKind: "inbox",
			wantKind:   "background_callback",
		},
		{
			name:       "mixed proactive and fired routine prefers proactive",
			payload:    `{"acceptedNotification":{"inboxId":"room:r1","messages":[{"messageKind":"agent_runtime","firedRoutine":true,"humanWaiting":false},{"messageKind":"agent_runtime","humanWaiting":false}]}}`,
			inbox:      "room:r1",
			sourceKind: "inbox",
			wantKind:   "background_proactive",
		},
		{
			name:       "routine only",
			payload:    `{"acceptedNotification":{"inboxId":"room:r1","messages":[{"messageKind":"agent_runtime","firedRoutine":true,"humanWaiting":false}]}}`,
			inbox:      "room:r1",
			sourceKind: "inbox",
			wantKind:   "background_routine",
		},
		{
			name:       "conversation in notification",
			payload:    `{"acceptedNotification":{"inboxId":"room:r1","messages":[{"messageKind":"agent_runtime","firedRoutine":true},{"messageKind":"conversation"}]}}`,
			inbox:      "room:r1",
			sourceKind: "inbox",
			wantKind:   "starting",
		},
		{
			name:       "empty-source trusted turn without key classifies as background_check",
			payload:    `{"messageId":"check-1","body":"Check tasks"}`,
			inbox:      "",
			sourceKind: "trusted_turn",
			wantKind:   "background_check",
		},
		{
			name:       "explicit visibilityKind override",
			payload:    `{"visibilityKind":"background_check"}`,
			inbox:      "",
			sourceKind: "trusted_turn",
			wantKind:   "background_check",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var got string
			if err := env.pool.QueryRow(ctx,
				`SELECT public.agent_runtime_input_visibility_kind($1::jsonb, $2::text, $3::text)`,
				tc.payload, tc.inbox, tc.sourceKind,
			).Scan(&got); err != nil {
				t.Fatalf("classify %s: %v", tc.name, err)
			}
			if got != tc.wantKind {
				t.Fatalf("got %q, want %q", got, tc.wantKind)
			}
		})
	}

	var accountID string
	if err := env.pool.QueryRow(ctx, `SELECT account_id FROM actors WHERE id='actor_acme_alice'`).Scan(&accountID); err != nil {
		t.Fatal(err)
	}

	const msgID = "message_visibility_starting"
	insertRuntimeStatusMessageFixture(t, env.pool, testRuntimeInboxRoom, msgID, "hello")
	payload, err := json.Marshal(map[string]any{
		"messageId":      "input-visibility-starting",
		"body":           "hello",
		"sourceInboxIds": []string{"room:" + testRuntimeInboxRoom},
	})
	if err != nil {
		t.Fatal(err)
	}
	submitted, err := env.service.SubmitTrustedTurn(ctx, agentruntimestate.SubmitTrustedTurnInput{
		ContextKey: env.contextKey,
		Epoch:      env.epoch,
		Inputs: []agentruntimestate.RuntimeInput{{
			InputID:         "input-visibility-starting",
			Payload:         payload,
			SourceKind:      "trusted_turn",
			SourceInboxID:   "room:" + testRuntimeInboxRoom,
			SourceMessageID: msgID,
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	resolved, err := queries.ResolveAgentRuntimeInputsVisibility(ctx, store.ResolveAgentRuntimeInputsVisibilityParams{
		ContextKey: env.contextKey,
		InputIds:   []string{"input-visibility-starting"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if resolved.VisibilityKind != "starting" || resolved.VisibilityTitle != "" {
		t.Fatalf("resolved queued visibility = %+v, want starting", resolved)
	}

	resolvedRoom, err := queries.ResolveAgentRuntimeMetaStatusRoom(ctx, store.ResolveAgentRuntimeMetaStatusRoomParams{
		ContextKey: env.contextKey,
		InboxID:    "room:" + testRuntimeInboxRoom,
	})
	if err != nil || resolvedRoom != testRuntimeInboxRoom {
		t.Fatalf("ResolveAgentRuntimeMetaStatusRoom = (%q, %v), want %q", resolvedRoom, err, testRuntimeInboxRoom)
	}

	if _, err := env.service.ClaimLocalRun(ctx, agentruntimestate.ClaimLocalRunInput{
		ClaimID: "claim-visibility-starting", ContextKey: env.contextKey, Epoch: env.epoch,
	}); err != nil {
		t.Fatal(err)
	}
	opened, err := env.service.OpenRuntimeStatus(ctx, agentruntimestate.OpenStatusInput{
		ContextKey: env.contextKey, Epoch: env.epoch,
		LocalRunID: submitted.RunID, InitialSourceIDs: []string{"room:" + testRuntimeInboxRoom},
	})
	if err != nil || !opened.Opened {
		t.Fatalf("OpenRuntimeStatus = (%+v, %v), want opened", opened, err)
	}
	statuses, err := queries.ListVisibleRoomRunStatusesForAccount(ctx, store.ListVisibleRoomRunStatusesForAccountParams{
		AccountID: accountID, RoomID: testRuntimeInboxRoom,
	})
	if err != nil || len(statuses) != 1 || statuses[0].VisibilityKind != "starting" {
		t.Fatalf("after open: statuses=%+v err=%v, want starting", statuses, err)
	}

	workingEvent := json.RawMessage(`{"type":"status.changed","status":"working"}`)
	if _, err := env.service.OfferRuntimePresentationEvents(ctx, agentruntimestate.OfferPresentationEventsInput{
		LocalRunID: submitted.RunID,
		Events:     []agentruntimestate.OfferedPresentationEvent{{CommandID: "cmd-visibility-working", Event: workingEvent}},
	}); err != nil {
		t.Fatal(err)
	}
	statuses, err = queries.ListVisibleRoomRunStatusesForAccount(ctx, store.ListVisibleRoomRunStatusesForAccountParams{
		AccountID: accountID, RoomID: testRuntimeInboxRoom,
	})
	if err != nil || len(statuses) != 1 || statuses[0].VisibilityKind != "foreground" {
		t.Fatalf("after working: statuses=%+v err=%v, want foreground", statuses, err)
	}
}

func TestSQLQueueAheadAcrossAlterEgoYieldedForegroundAndBackgroundRuns(t *testing.T) {
	allowParallelIntegrationTest(t)
	env := newRuntimeStateTestEnv(t)
	ctx := t.Context()
	queries := store.New(env.pool)

	var accountID string
	if err := env.pool.QueryRow(ctx, `SELECT account_id FROM actors WHERE id='actor_acme_alice'`).Scan(&accountID); err != nil {
		t.Fatal(err)
	}

	readRunQueueState := func(runID string) (stored pgtype.Int4, effective pgtype.Int4, visibility pgtype.Text) {
		t.Helper()
		if err := env.pool.QueryRow(ctx, `
			SELECT queue_ahead, agent_local_run_queue_ahead(run_id), visibility_kind
			FROM agent_local_runs
			WHERE run_id = $1`, runID,
		).Scan(&stored, &effective, &visibility); err != nil {
			t.Fatalf("read queue_ahead for %s: %v", runID, err)
		}
		return stored, effective, visibility
	}

	// 1. Yielded meta foreground run exposes ModelQueue queue_ahead and clears on working.
	const fgMsgID = "message_queue_ahead_fg"
	insertRuntimeStatusMessageFixture(t, env.pool, testRuntimeInboxRoom, fgMsgID, "hello")
	fgPayload, err := json.Marshal(map[string]any{
		"messageId":      "input-queue-ahead-fg",
		"body":           "hello",
		"sourceInboxIds": []string{"room:" + testRuntimeInboxRoom},
	})
	if err != nil {
		t.Fatal(err)
	}
	fgSubmitted, err := env.service.SubmitTrustedTurn(ctx, agentruntimestate.SubmitTrustedTurnInput{
		ContextKey: env.contextKey,
		Epoch:      env.epoch,
		Inputs: []agentruntimestate.RuntimeInput{{
			InputID:         "input-queue-ahead-fg",
			Payload:         fgPayload,
			SourceKind:      "trusted_turn",
			SourceInboxID:   "room:" + testRuntimeInboxRoom,
			SourceMessageID: fgMsgID,
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.service.ClaimLocalRun(ctx, agentruntimestate.ClaimLocalRunInput{
		ClaimID: "claim-queue-ahead-fg", ContextKey: env.contextKey, Epoch: env.epoch,
	}); err != nil {
		t.Fatal(err)
	}
	if opened, err := env.service.OpenRuntimeStatus(ctx, agentruntimestate.OpenStatusInput{
		ContextKey: env.contextKey, Epoch: env.epoch,
		LocalRunID: fgSubmitted.RunID, InitialSourceIDs: []string{"room:" + testRuntimeInboxRoom},
	}); err != nil || !opened.Opened {
		t.Fatalf("OpenRuntimeStatus(fg) = (%+v, %v), want opened", opened, err)
	}
	if _, err := env.service.OfferRuntimePresentationEvents(ctx, agentruntimestate.OfferPresentationEventsInput{
		LocalRunID: fgSubmitted.RunID,
		Events:     []agentruntimestate.OfferedPresentationEvent{{CommandID: "cmd-qa-fg-working-1", Event: json.RawMessage(`{"type":"status.changed","status":"working"}`)}},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := env.service.OfferRuntimePresentationEvents(ctx, agentruntimestate.OfferPresentationEventsInput{
		LocalRunID: fgSubmitted.RunID,
		Events:     []agentruntimestate.OfferedPresentationEvent{{CommandID: "cmd-qa-fg-yield-queued", Event: json.RawMessage(`{"type":"status.changed","status":"queued","queue_ahead":2}`)}},
	}); err != nil {
		t.Fatal(err)
	}
	stored, effective, visibility := readRunQueueState(fgSubmitted.RunID)
	if !visibility.Valid || visibility.String != "foreground" || !stored.Valid || stored.Int32 != 2 || !effective.Valid || effective.Int32 != 2 {
		t.Fatalf("yielded foreground queue state = (stored=%+v effective=%+v visibility=%+v), want (2, 2, foreground)", stored, effective, visibility)
	}
	roomStatuses, err := queries.ListVisibleRoomRunStatusesForAccount(ctx, store.ListVisibleRoomRunStatusesForAccountParams{
		AccountID: accountID, RoomID: testRuntimeInboxRoom,
	})
	if err != nil || len(roomStatuses) != 1 || roomStatuses[0].VisibilityKind != "foreground" || roomStatuses[0].QueueAhead != 2 {
		t.Fatalf("yielded foreground room statuses = (%+v, %v), want foreground with queue_ahead=2", roomStatuses, err)
	}
	if _, err := env.service.OfferRuntimePresentationEvents(ctx, agentruntimestate.OfferPresentationEventsInput{
		LocalRunID: fgSubmitted.RunID,
		Events:     []agentruntimestate.OfferedPresentationEvent{{CommandID: "cmd-qa-fg-working-2", Event: json.RawMessage(`{"type":"status.changed","status":"working"}`)}},
	}); err != nil {
		t.Fatal(err)
	}
	stored, effective, visibility = readRunQueueState(fgSubmitted.RunID)
	if !visibility.Valid || visibility.String != "foreground" || stored.Valid || effective.Valid {
		t.Fatalf("resumed foreground queue state = (stored=%+v effective=%+v visibility=%+v), want (NULL, NULL, foreground)", stored, effective, visibility)
	}
	roomStatuses, err = queries.ListVisibleRoomRunStatusesForAccount(ctx, store.ListVisibleRoomRunStatusesForAccountParams{
		AccountID: accountID, RoomID: testRuntimeInboxRoom,
	})
	if err != nil || len(roomStatuses) != 1 || roomStatuses[0].QueueAhead != -1 {
		t.Fatalf("resumed foreground room statuses = (%+v, %v), want queue_ahead=-1", roomStatuses, err)
	}

	// 2. alter_ego Task runs (visibility_kind IS NULL) expose both Context-queue
	// depth and ModelQueue queue_ahead, then clear queue_ahead without mutating NULL visibility.
	const taskID, taskRoomID = "task_queue_ahead", "room_task_queue_ahead"
	insertRuntimeRoomMembership(t, env.pool, taskRoomID)
	seedTaskActivityParticipant(t, &testEnv{pool: env.pool}, taskID, taskRoomID)
	ensuredTask, err := env.service.EnsureContext(ctx, agentruntimestate.EnsureContextInput{
		Ref:             agentruntimestate.ContextRef{Kind: "alter_ego", AgentID: testRuntimeAgentID, TaskID: taskID},
		TargetResidency: "active",
	})
	if err != nil {
		t.Fatal(err)
	}
	taskSource := "meta:actor_acme_official:" + taskID
	firstTaskRun, err := env.service.SubmitTrustedTurn(ctx, agentruntimestate.SubmitTrustedTurnInput{
		ContextKey: ensuredTask.Context.ContextKey,
		Epoch:      env.epoch,
		Inputs:     []agentruntimestate.RuntimeInput{runtimeInput("task-qa-first", "trusted_turn", taskSource, "first task run")},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.service.ClaimLocalRun(ctx, agentruntimestate.ClaimLocalRunInput{
		ClaimID: "claim-task-qa-first", ContextKey: ensuredTask.Context.ContextKey, Epoch: env.epoch,
	}); err != nil {
		t.Fatal(err)
	}
	secondTaskRun, err := env.service.SubmitTrustedTurn(ctx, agentruntimestate.SubmitTrustedTurnInput{
		ContextKey: ensuredTask.Context.ContextKey,
		Epoch:      env.epoch,
		Inputs:     []agentruntimestate.RuntimeInput{runtimeInput("task-qa-second", "trusted_turn", taskSource, "second task run")},
	})
	if err != nil {
		t.Fatal(err)
	}
	_, secondEffective, secondVisibility := readRunQueueState(secondTaskRun.RunID)
	if secondVisibility.Valid || !secondEffective.Valid || secondEffective.Int32 != 1 {
		t.Fatalf("queued second alter_ego run = (effective=%+v visibility=%+v), want (1, NULL)", secondEffective, secondVisibility)
	}
	if _, err := env.service.OfferRuntimePresentationEvents(ctx, agentruntimestate.OfferPresentationEventsInput{
		LocalRunID: firstTaskRun.RunID,
		Events:     []agentruntimestate.OfferedPresentationEvent{{CommandID: "cmd-qa-task-queued", Event: json.RawMessage(`{"type":"status.changed","status":"queued","queue_ahead":3}`)}},
	}); err != nil {
		t.Fatal(err)
	}
	stored, effective, visibility = readRunQueueState(firstTaskRun.RunID)
	if visibility.Valid || !stored.Valid || stored.Int32 != 3 || !effective.Valid || effective.Int32 != 3 {
		t.Fatalf("queued active alter_ego run = (stored=%+v effective=%+v visibility=%+v), want (3, 3, NULL)", stored, effective, visibility)
	}
	taskRuns, err := queries.ListTaskRuntimePresentationRuns(ctx, store.ListTaskRuntimePresentationRunsParams{
		TaskID:      taskID,
		TenantID:    "tenant_acme",
		RoomID:      taskRoomID,
		ActiveOnly:  true,
		ResultLimit: pgtype.Int4{Int32: 10, Valid: true},
	})
	if err != nil || len(taskRuns) != 2 {
		t.Fatalf("ListTaskRuntimePresentationRuns(queued) = (%+v, %v), want 2 active runs", taskRuns, err)
	}
	taskQueueAheadByRun := make(map[string]int32, len(taskRuns))
	for _, row := range taskRuns {
		taskQueueAheadByRun[row.RunID] = row.QueueAhead
	}
	if taskQueueAheadByRun[firstTaskRun.RunID] != 3 || taskQueueAheadByRun[secondTaskRun.RunID] != 1 {
		t.Fatalf("task presentation queue_ahead = %+v, want first=3 second=1", taskQueueAheadByRun)
	}
	if _, err := env.service.OfferRuntimePresentationEvents(ctx, agentruntimestate.OfferPresentationEventsInput{
		LocalRunID: firstTaskRun.RunID,
		Events:     []agentruntimestate.OfferedPresentationEvent{{CommandID: "cmd-qa-task-working", Event: json.RawMessage(`{"type":"status.changed","status":"working"}`)}},
	}); err != nil {
		t.Fatal(err)
	}
	stored, effective, visibility = readRunQueueState(firstTaskRun.RunID)
	if visibility.Valid || stored.Valid || effective.Valid {
		t.Fatalf("working alter_ego run = (stored=%+v effective=%+v visibility=%+v), want (NULL, NULL, NULL)", stored, effective, visibility)
	}
	taskRuns, err = queries.ListTaskRuntimePresentationRuns(ctx, store.ListTaskRuntimePresentationRunsParams{
		TaskID:      taskID,
		TenantID:    "tenant_acme",
		RoomID:      taskRoomID,
		ActiveOnly:  true,
		ResultLimit: pgtype.Int4{Int32: 10, Valid: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range taskRuns {
		if row.RunID == firstTaskRun.RunID && row.QueueAhead != -1 {
			t.Fatalf("working alter_ego presentation queue_ahead = %d, want -1", row.QueueAhead)
		}
	}

	// 3. background_check run stores raw queue_ahead while agent_local_run_queue_ahead
	// suppresses it to NULL, and PromoteStartingRunToForeground clears queue_ahead
	// without altering visibility_kind.
	const bgRoomID = "room_queue_ahead_bg"
	insertRuntimeRoomMembership(t, env.pool, bgRoomID)
	bgEnv := useRuntimeRoomContext(t, env, bgRoomID)
	bgSubmitted, err := bgEnv.service.SubmitTrustedTurn(ctx, agentruntimestate.SubmitTrustedTurnInput{
		ContextKey: bgEnv.contextKey,
		Epoch:      bgEnv.epoch,
		Inputs:     []agentruntimestate.RuntimeInput{runtimeInput("input-qa-bg-check", "trusted_turn", "", "Check tasks")},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bgEnv.service.ClaimLocalRun(ctx, agentruntimestate.ClaimLocalRunInput{
		ClaimID: "claim-qa-bg-check", ContextKey: bgEnv.contextKey, Epoch: bgEnv.epoch,
	}); err != nil {
		t.Fatal(err)
	}
	updated, err := queries.SetAgentRunQueueAhead(ctx, store.SetAgentRunQueueAheadParams{
		RunID:      bgSubmitted.RunID,
		QueueAhead: pgtype.Int4{Int32: 2, Valid: true},
	})
	if err != nil || updated != 1 {
		t.Fatalf("SetAgentRunQueueAhead(bg) = (%d, %v), want (1, nil)", updated, err)
	}
	stored, effective, visibility = readRunQueueState(bgSubmitted.RunID)
	if !visibility.Valid || visibility.String != "background_check" || !stored.Valid || stored.Int32 != 2 || effective.Valid {
		t.Fatalf("background_check queued state = (stored=%+v effective=%+v visibility=%+v), want (2, NULL, background_check)", stored, effective, visibility)
	}
	cleared, err := queries.PromoteStartingRunToForeground(ctx, bgSubmitted.RunID)
	if err != nil || cleared != 1 {
		t.Fatalf("PromoteStartingRunToForeground(bg) = (%d, %v), want (1, nil)", cleared, err)
	}
	stored, effective, visibility = readRunQueueState(bgSubmitted.RunID)
	if !visibility.Valid || visibility.String != "background_check" || stored.Valid || effective.Valid {
		t.Fatalf("background_check cleared state = (stored=%+v effective=%+v visibility=%+v), want (NULL, NULL, background_check)", stored, effective, visibility)
	}
}
