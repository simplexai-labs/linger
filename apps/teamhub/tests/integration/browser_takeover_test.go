package integration_test

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/simplexai-labs/linger/apps/teamhub/internal/agentruntimestate"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/mobilegateway"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/mobilepush"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/pairedphone"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/store"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/typedcard"
)

func pairTakeoverPhone(t *testing.T, env runtimeStateTestEnv) (*pairedphone.Service, store.ListBrowserTakeoverRunsParams) {
	t.Helper()
	ctx := t.Context()
	if _, err := env.pool.Exec(ctx, `
		INSERT INTO local_computers(computer_id,display_name,status,owner_tenant_id,owner_actor_id)
		VALUES('computer_acme_alice','Browser Computer','online','tenant_acme','actor_acme_alice')
	`); err != nil {
		t.Fatal(err)
	}
	phones := pairedphone.New(env.pool)
	const account = "account_alice"
	invite, err := phones.CreateInvite(ctx, account)
	if err != nil {
		t.Fatal(err)
	}
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	phone, err := phones.Pair(ctx, mobilegateway.PairRequest{Invite: invite.Token, Platform: "ios", PublicKey: key})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = phones.Approve(ctx, account, phone.ID); err != nil {
		t.Fatal(err)
	}
	args := store.ListBrowserTakeoverRunsParams{PhoneID: phone.ID, AccountID: account, RoomID: testRuntimeInboxRoom}
	if err := env.pool.QueryRow(ctx, "SELECT session_id FROM paired_phones WHERE id=$1", phone.ID).Scan(&args.SessionID); err != nil {
		t.Fatal(err)
	}
	return phones, args
}

func TestBrowserTakeoverRechecksRunAndPhone(t *testing.T) {
	allowParallelIntegrationTest(t)
	env := newRuntimeStateTestEnv(t)
	ctx := t.Context()
	phones, args := pairTakeoverPhone(t, env)
	account := args.AccountID
	submitted, err := env.service.SubmitTrustedTurn(ctx, agentruntimestate.SubmitTrustedTurnInput{
		ContextKey: env.contextKey, Epoch: env.epoch,
		Inputs: []agentruntimestate.RuntimeInput{runtimeInput("browser-input", "trusted_turn", "", "work")},
	})
	if err != nil {
		t.Fatal(err)
	}
	check := func(params store.ListBrowserTakeoverRunsParams, want int) {
		t.Helper()
		runs, err := phones.BrowserTakeoverRuns(ctx, params.AccountID, params.SessionID, params.PhoneID, params.RoomID)
		if err != nil || len(runs) != want {
			t.Fatalf("authorized %d Runs, want %d: %v", len(runs), want, err)
		}
		if want > 0 && (runs[0].RunID != submitted.RunID || runs[0].ContextKey != env.contextKey || runs[0].AgentID != testRuntimeAgentID) {
			t.Fatal("wrong execution context")
		}
	}
	var delivered atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Handle mobilepush.Handle `json:"handle"`
			Grant  string            `json:"grant"`
			Kind   string            `json:"kind"`
		}
		decoder := json.NewDecoder(r.Body)
		decoder.DisallowUnknownFields()
		if decoder.Decode(&req) != nil || req.Kind != "verification" || req.Handle.HostID != "host" || req.Handle.RoomID != testRuntimeInboxRoom || !strings.HasPrefix(req.Handle.EventID, "verification_") || strings.Contains(req.Handle.EventID, submitted.RunID) {
			t.Error("invalid or overbroad push payload")
		}
		delivered.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	present := false
	worker := mobilepush.NewWorker(env.pool, "host", server.Client(), slog.Default(), func(accountID, roomID string) bool {
		return present && accountID == account && roomID == testRuntimeInboxRoom
	})
	alerts := worker.VerificationAlerts(server.URL, func(string, string) bool { return false })
	requestID := "first"
	alert := func(pending bool, want int32) {
		t.Helper()
		if err := alerts.BrowserTakeover(ctx, requestID, submitted.RunID, func() bool { return pending }); err != nil {
			t.Fatal(err)
		}
		if got := delivered.Load(); got != want {
			t.Fatalf("delivered %d alerts, want %d", got, want)
		}
	}
	check(args, 0)
	alert(true, 0)
	if _, err := env.service.ClaimLocalRun(ctx, agentruntimestate.ClaimLocalRunInput{ClaimID: "browser-run", ContextKey: env.contextKey, Epoch: env.epoch}); err != nil {
		t.Fatal(err)
	}
	check(args, 1)
	alert(true, 0)
	if err := phones.SetPushGrant(ctx, args.PhoneID, "test", server.URL); err != nil {
		t.Fatal(err)
	}
	alert(false, 0)
	present = true
	alert(true, 0)
	present = false
	alert(true, 1)
	alert(true, 1)
	// A second phone approved while the same request is pending gets
	// its own alert. The first phone must not get a second one.
	secondInvite, err := phones.CreateInvite(ctx, account)
	if err != nil {
		t.Fatal(err)
	}
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	second, err := phones.Pair(ctx, mobilegateway.PairRequest{Invite: secondInvite.Token, Platform: "ios", PublicKey: key})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := phones.Approve(ctx, account, second.ID); err != nil {
		t.Fatal(err)
	}
	if err := phones.SetPushGrant(ctx, second.ID, "second", server.URL); err != nil {
		t.Fatal(err)
	}
	alert(true, 2)
	alert(true, 2)
	// A detached phone remains a Room push target, but cannot claim a
	// browser or receive verification alerts until it has a live session.
	if _, err := env.pool.Exec(ctx, "UPDATE paired_phones SET session_id=NULL WHERE id=$1", second.ID); err != nil {
		t.Fatal(err)
	}
	targets, err := store.New(env.pool).ListPushTargetsForRoom(ctx, store.ListPushTargetsForRoomParams{TenantID: "tenant_acme", RoomID: args.RoomID})
	if err != nil || len(targets) != 2 {
		t.Fatalf("got %d push targets, want both phones: %v", len(targets), err)
	}
	requestID = "next"
	if err := phones.SetPushPreferences(ctx, args.PhoneID, pairedphone.PushPreferences{}); err != nil {
		t.Fatal(err)
	}
	alert(true, 2)
	if err := phones.SetPushPreferences(ctx, args.PhoneID, pairedphone.PushPreferences{Decisions: true, WhenActive: true}); err != nil {
		t.Fatal(err)
	}
	present = true
	alert(true, 3)
	wrong := args
	wrong.RoomID = "other"
	check(wrong, 0)
	wrong = args
	wrong.SessionID = "other"
	check(wrong, 0)
	if err := phones.Remove(ctx, account, args.PhoneID); err != nil {
		t.Fatal(err)
	}
	check(args, 0)
	requestID = "after-remove"
	alert(true, 3)
}

func TestBrowserTakeoverThreadChecksParentMembership(t *testing.T) {
	allowParallelIntegrationTest(t)
	env := newRuntimeStateTestEnv(t)
	ctx := t.Context()
	_, args := pairTakeoverPhone(t, env)
	const thread = "room_takeover_thread"
	insertRuntimeStatusMessageFixture(t, env.pool, args.RoomID, "message_thread_root", "root")
	createThreadRoomFixture(t, env.pool, args.RoomID, thread, "message_thread_root")
	submitted, err := env.service.SubmitTrustedTurn(ctx, agentruntimestate.SubmitTrustedTurnInput{
		ContextKey: env.contextKey, Epoch: env.epoch,
		Inputs: []agentruntimestate.RuntimeInput{runtimeInput("thread-input", "trusted_turn", "thread:"+thread, "work")},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.service.ClaimLocalRun(ctx, agentruntimestate.ClaimLocalRunInput{ClaimID: "thread-run", ContextKey: env.contextKey, Epoch: env.epoch}); err != nil {
		t.Fatal(err)
	}
	q := store.New(env.pool)
	alert, err := q.GetBrowserTakeoverAlertRoom(ctx, submitted.RunID)
	if err != nil || alert.RoomID != thread {
		t.Fatalf("alert Room=%q, want Thread: %v", alert.RoomID, err)
	}
	assertTakeoverCount(t, env, args, 0)
	args.RoomID = thread
	assertTakeoverCount(t, env, args, 1)
	if _, err := env.pool.Exec(ctx, "DELETE FROM room_members WHERE room_id=$1 AND actor_id='actor_acme_alice'", testRuntimeInboxRoom); err != nil {
		t.Fatal(err)
	}
	assertTakeoverCount(t, env, args, 0)
}

func assertTakeoverCount(t *testing.T, env runtimeStateTestEnv, args store.ListBrowserTakeoverRunsParams, want int) {
	t.Helper()
	runs, err := store.New(env.pool).ListBrowserTakeoverRuns(t.Context(), args)
	if err != nil || len(runs) != want {
		t.Fatalf("got %d Runs for %s, want %d: %v", len(runs), args.RoomID, want, err)
	}
}

func TestBrowserTakeoverOriginRequiresWorkRoomMembership(t *testing.T) {
	allowParallelIntegrationTest(t)
	env := newRuntimeStateTestEnv(t)
	ctx := t.Context()
	_, args := pairTakeoverPhone(t, env)
	const task = "task_browser"
	const origin = "room_browser_origin"
	insertRuntimeRoomMembership(t, env.pool, origin)
	insertDirectInboxTask(t, env, task, true, true)
	if _, err := env.pool.Exec(ctx, `INSERT INTO work_item_room_links(work_item_id,tenant_id,link_type,room_id,linked_by_actor_id) VALUES($1,'tenant_acme','origin',$2,'actor_acme_alice')`, task, origin); err != nil {
		t.Fatal(err)
	}
	alter, err := env.service.EnsureContext(ctx, agentruntimestate.EnsureContextInput{
		Ref: agentruntimestate.ContextRef{Kind: "alter_ego", AgentID: testRuntimeAgentID, TaskID: task}, TargetResidency: "active",
	})
	if err != nil {
		t.Fatal(err)
	}
	contextKey := alter.Context.ContextKey
	if _, err := env.service.SubmitTrustedTurn(ctx, agentruntimestate.SubmitTrustedTurnInput{
		ContextKey: contextKey, Epoch: env.epoch,
		Inputs: []agentruntimestate.RuntimeInput{runtimeInput("task-input", "trusted_turn", "meta:actor_acme_official:"+task, "work")},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := env.service.ClaimLocalRun(ctx, agentruntimestate.ClaimLocalRunInput{ClaimID: "task-run", ContextKey: contextKey, Epoch: env.epoch}); err != nil {
		t.Fatal(err)
	}
	args.RoomID = origin
	assertTakeoverCount(t, env, args, 1)
	if _, err := env.pool.Exec(ctx, "DELETE FROM room_members WHERE room_id=$1 AND actor_id='actor_acme_alice'", testRuntimeInboxRoom); err != nil {
		t.Fatal(err)
	}
	assertTakeoverCount(t, env, args, 0)
}

type fakeBrowserTakeoverSettler struct {
	mu        sync.Mutex
	settleFn  func(ctx context.Context, takeoverID, runID, action string) (typedcard.BrowserTakeoverSettleOutcome, error)
	inspectFn func(ctx context.Context, takeoverID, runID string) (typedcard.BrowserTakeoverStatus, error)
}

func (f *fakeBrowserTakeoverSettler) SettleBrowserTakeover(ctx context.Context, takeoverID, runID, action string) (typedcard.BrowserTakeoverSettleOutcome, error) {
	f.mu.Lock()
	fn := f.settleFn
	f.mu.Unlock()
	if fn == nil {
		return typedcard.BrowserTakeoverSettleOutcome{}, typedcard.ErrBrowserTakeoverUnavailable
	}
	return fn(ctx, takeoverID, runID, action)
}

func (f *fakeBrowserTakeoverSettler) InspectBrowserTakeover(ctx context.Context, takeoverID, runID string) (typedcard.BrowserTakeoverStatus, error) {
	f.mu.Lock()
	fn := f.inspectFn
	f.mu.Unlock()
	if fn == nil {
		return typedcard.BrowserTakeoverStatus{}, typedcard.ErrBrowserTakeoverUnavailable
	}
	return fn(ctx, takeoverID, runID)
}

func queryBrowserTakeoverCardState(t *testing.T, env *testEnv, decisionID string) (status, outcome string, version int64) {
	t.Helper()
	err := env.pool.QueryRow(t.Context(), `
		SELECT d.status, coalesce(d.result->>'outcome_code', ''), mc.version
		FROM decisions d
		JOIN message_cards mc ON mc.message_id = d.message_id
		WHERE d.id = $1
	`, decisionID).Scan(&status, &outcome, &version)
	if err != nil {
		t.Fatalf("query browser_takeover card %s: %v", decisionID, err)
	}
	return status, outcome, version
}

func TestBrowserTakeoverDecisionRequiresBridgeSettler(t *testing.T) {
	allowParallelIntegrationTest(t)
	env, alice, _, roomID := newAgentCLIIdentity(t)
	bob := seedPeerHuman(t, env)
	if code, body := putRoomMember(t, env, alice, roomID, "actor_acme_bob", "member"); code != http.StatusOK {
		t.Fatalf("add Bob: %d %s", code, body)
	}

	ctx := t.Context()
	cards := typedcard.New(env.pool)
	decisionID, err := cards.EnsureBrowserTakeoverDecision(
		ctx, acmeTenant, roomID, "actor_acme_official", "actor_acme_alice", "", "",
		typedcard.BrowserTakeoverDecision{
			TakeoverID:   "to_no_bridge_1",
			AgentActorID: "actor_acme_official",
			RunID:        "run_no_bridge",
			Origin:       "https://github.com/login",
			Kind:         "login_required",
			Source:       "agent_browser",
			AppName:      "Google Chrome",
			CanTakeover:  true,
		},
		time.Now().Add(5*time.Minute),
	)
	if err != nil {
		t.Fatalf("ensure takeover card: %v", err)
	}

	// Without a bridge configured, HTTP POST /v0/decisions/{id} must fail
	// closed with 503 for both done and skipped without modifying the card,
	// while still enforcing 403/400/409 validation rules first.
	for _, decision := range []string{"done", "skipped"} {
		code, _, body := env.request(alice, http.MethodPost, "/v0/decisions/"+decisionID, map[string]any{
			"expected_version": 1, "decision": decision,
		}, "takeover-no-bridge-"+decision)
		if code != http.StatusServiceUnavailable {
			t.Fatalf("no-bridge %s status=%d want 503 body=%s", decision, code, body)
		}
		status, outcome, version := queryBrowserTakeoverCardState(t, env, decisionID)
		if status != "pending" || outcome != "" || version != 1 {
			t.Fatalf("card mutated without bridge (%s): status=%q outcome=%q version=%d", decision, status, outcome, version)
		}
	}

	// Identity (403), version (409), and format (400) checks remain enforced.
	if code, _, body := env.request(bob, http.MethodPost, "/v0/decisions/"+decisionID, map[string]any{
		"expected_version": 1, "decision": "done",
	}, "takeover-bob-forbidden"); code != http.StatusForbidden {
		t.Fatalf("non-decider status=%d want 403 body=%s", code, body)
	}
	if code, _, body := env.request(alice, http.MethodPost, "/v0/decisions/"+decisionID, map[string]any{
		"expected_version": 99, "decision": "done",
	}, "takeover-bad-version"); code != http.StatusConflict {
		t.Fatalf("version mismatch status=%d want 409 body=%s", code, body)
	}
	if code, _, body := env.request(alice, http.MethodPost, "/v0/decisions/"+decisionID, map[string]any{
		"expected_version": 1, "decision": "approve",
	}, "takeover-bad-decision"); code != http.StatusBadRequest {
		t.Fatalf("invalid decision status=%d want 400 body=%s", code, body)
	}

	// Unreachable configured settler also leaves the card pending at version 1.
	settler := &fakeBrowserTakeoverSettler{}
	cards.SetBrowserTakeoverSettler(settler)
	if _, err := cards.DecideDecision(ctx, "account_alice", decisionID, typedcard.DecisionAnswerCommand{
		ExpectedVersion: 1, Decision: "done",
	}); !errors.Is(err, typedcard.ErrBrowserTakeoverUnavailable) {
		t.Fatalf("unreachable settler err=%v, want ErrBrowserTakeoverUnavailable", err)
	}
	if status, outcome, version := queryBrowserTakeoverCardState(t, env, decisionID); status != "pending" || outcome != "" || version != 1 {
		t.Fatalf("card mutated on unreachable bridge: status=%q outcome=%q version=%d", status, outcome, version)
	}

	// Already-ended bridge response writes the true authoritative terminal state (lost).
	settler.settleFn = func(_ context.Context, _, _, _ string) (typedcard.BrowserTakeoverSettleOutcome, error) {
		return typedcard.BrowserTakeoverSettleOutcome{
			Status:       typedcard.OutcomeCodeLost,
			AlreadyEnded: true,
		}, nil
	}
	res, err := cards.DecideDecision(ctx, "account_alice", decisionID, typedcard.DecisionAnswerCommand{
		ExpectedVersion: 1, Decision: "done",
	})
	if err != nil || res.Status != http.StatusOK {
		t.Fatalf("already-ended bridge settle failed: (%+v, %v)", res, err)
	}
	if status, outcome, version := queryBrowserTakeoverCardState(t, env, decisionID); status != "expired" || outcome != typedcard.OutcomeCodeLost || version != 2 {
		t.Fatalf("card after already-ended lost = (%q, %q, v%d), want (expired, lost, v2)", status, outcome, version)
	}
}

func TestBrowserTakeoverDecisionSettlementAcrossDeadlineOrderings(t *testing.T) {
	allowParallelIntegrationTest(t)
	env, _, _, roomID := newAgentCLIIdentity(t)
	ctx := t.Context()

	createCard := func(takeoverID string) (*typedcard.Service, *fakeBrowserTakeoverSettler, string) {
		t.Helper()
		cards := typedcard.New(env.pool)
		settler := &fakeBrowserTakeoverSettler{}
		cards.SetBrowserTakeoverSettler(settler)
		decisionID, err := cards.EnsureBrowserTakeoverDecision(
			ctx, acmeTenant, roomID, "actor_acme_official", "actor_acme_alice", "", "",
			typedcard.BrowserTakeoverDecision{
				TakeoverID:   takeoverID,
				AgentActorID: "actor_acme_official",
				RunID:        "run_" + takeoverID,
				Origin:       "https://github.com/login",
				Kind:         "login_required",
				Source:       "agent_browser",
				AppName:      "Google Chrome",
				CanTakeover:  true,
			},
			time.Now().Add(5*time.Minute),
		)
		if err != nil {
			t.Fatalf("ensure card %s: %v", takeoverID, err)
		}
		return cards, settler, decisionID
	}

	expireDeadlineNow := func(decisionID string) {
		t.Helper()
		if _, err := env.pool.Exec(ctx, `UPDATE decisions SET expires_at=clock_timestamp()-interval '2 seconds' WHERE id=$1`, decisionID); err != nil {
			t.Fatalf("backdate expires_at for %s: %v", decisionID, err)
		}
	}

	t.Run("decide commits across deadline before expire and lifecycle", func(t *testing.T) {
		cards, settler, decisionID := createCard("to_order_decide_first")
		settler.settleFn = func(_ context.Context, _, _, _ string) (typedcard.BrowserTakeoverSettleOutcome, error) {
			expireDeadlineNow(decisionID)
			return typedcard.BrowserTakeoverSettleOutcome{Status: typedcard.OutcomeCodeReturned}, nil
		}
		res, err := cards.DecideDecision(ctx, "account_alice", decisionID, typedcard.DecisionAnswerCommand{
			ExpectedVersion: 1, Decision: "done",
		})
		if err != nil || res.Status != http.StatusOK {
			t.Fatalf("DecideDecision across deadline failed: (%+v, %v)", res, err)
		}
		var payload struct {
			Card struct {
				Status      string `json:"status"`
				OutcomeCode string `json:"outcome_code"`
				Version     int64  `json:"version"`
			} `json:"card"`
		}
		decode(t, res.Body, &payload)
		if payload.Card.Status != "answered" || payload.Card.OutcomeCode != typedcard.OutcomeCodeReturned || payload.Card.Version != 2 {
			t.Fatalf("unexpected 200 payload: %+v", payload.Card)
		}
		if expired, _, err := cards.ExpireDecision(ctx, decisionID); err != nil || expired {
			t.Fatalf("ExpireDecision after commit = (%v, %v), want (false, nil)", expired, err)
		}
		if err := cards.SettleBrowserTakeoverDecision(ctx, "to_order_decide_first", "", typedcard.OutcomeCodeReturned, false); err != nil {
			t.Fatalf("lifecycle settle after commit: %v", err)
		}
		if status, outcome, version := queryBrowserTakeoverCardState(t, env, decisionID); status != "answered" || outcome != typedcard.OutcomeCodeReturned || version != 2 {
			t.Fatalf("final state = (%q, %q, v%d), want (answered, returned, v2)", status, outcome, version)
		}
	})

	t.Run("expire runs first while bridge already returned then decide converges", func(t *testing.T) {
		cards, settler, decisionID := createCard("to_order_expire_first")
		settler.inspectFn = func(_ context.Context, _, _ string) (typedcard.BrowserTakeoverStatus, error) {
			return typedcard.BrowserTakeoverStatus{Known: true, Active: false, Status: typedcard.OutcomeCodeReturned}, nil
		}
		settler.settleFn = func(_ context.Context, _, _, _ string) (typedcard.BrowserTakeoverSettleOutcome, error) {
			expireDeadlineNow(decisionID)
			expired, _, err := cards.ExpireDecision(ctx, decisionID)
			if err != nil || !expired {
				t.Errorf("ExpireDecision during in-flight settle = (%v, %v), want (true, nil)", expired, err)
			}
			return typedcard.BrowserTakeoverSettleOutcome{Status: typedcard.OutcomeCodeReturned}, nil
		}
		res, err := cards.DecideDecision(ctx, "account_alice", decisionID, typedcard.DecisionAnswerCommand{
			ExpectedVersion: 1, Decision: "done",
		})
		if err != nil || res.Status != http.StatusOK {
			t.Fatalf("DecideDecision convergence failed: (%+v, %v)", res, err)
		}
		if err := cards.SettleBrowserTakeoverDecision(ctx, "to_order_expire_first", "", typedcard.OutcomeCodeReturned, false); err != nil {
			t.Fatalf("lifecycle settle: %v", err)
		}
		if status, outcome, version := queryBrowserTakeoverCardState(t, env, decisionID); status != "answered" || outcome != typedcard.OutcomeCodeReturned || version != 2 {
			t.Fatalf("final state = (%q, %q, v%d), want (answered, returned, v2)", status, outcome, version)
		}
	})

	t.Run("lifecycle settles first across deadline then decide and expire are idempotent", func(t *testing.T) {
		cards, settler, decisionID := createCard("to_order_lifecycle_first")
		settler.settleFn = func(_ context.Context, _, _, _ string) (typedcard.BrowserTakeoverSettleOutcome, error) {
			expireDeadlineNow(decisionID)
			if err := cards.SettleBrowserTakeoverDecision(ctx, "to_order_lifecycle_first", "", typedcard.OutcomeCodeReturned, false); err != nil {
				t.Errorf("lifecycle settle during in-flight decide: %v", err)
			}
			return typedcard.BrowserTakeoverSettleOutcome{Status: typedcard.OutcomeCodeReturned}, nil
		}
		res, err := cards.DecideDecision(ctx, "account_alice", decisionID, typedcard.DecisionAnswerCommand{
			ExpectedVersion: 1, Decision: "done",
		})
		if err != nil || res.Status != http.StatusOK {
			t.Fatalf("DecideDecision convergence after lifecycle failed: (%+v, %v)", res, err)
		}
		if expired, _, err := cards.ExpireDecision(ctx, decisionID); err != nil || expired {
			t.Fatalf("ExpireDecision after lifecycle = (%v, %v), want (false, nil)", expired, err)
		}
		if status, outcome, version := queryBrowserTakeoverCardState(t, env, decisionID); status != "answered" || outcome != typedcard.OutcomeCodeReturned || version != 2 {
			t.Fatalf("final state = (%q, %q, v%d), want (answered, returned, v2)", status, outcome, version)
		}
	})

	t.Run("conflicting expiry rejects reconcile with ErrConflict instead of returning mismatched 200", func(t *testing.T) {
		cards, settler, decisionID := createCard("to_order_conflict")
		settler.inspectFn = func(_ context.Context, _, _ string) (typedcard.BrowserTakeoverStatus, error) {
			return typedcard.BrowserTakeoverStatus{Known: false}, nil
		}
		settler.settleFn = func(_ context.Context, _, _, _ string) (typedcard.BrowserTakeoverSettleOutcome, error) {
			expireDeadlineNow(decisionID)
			if expired, _, err := cards.ExpireDecision(ctx, decisionID); err != nil || !expired {
				t.Errorf("ExpireDecision = (%v, %v), want (true, nil)", expired, err)
			}
			return typedcard.BrowserTakeoverSettleOutcome{Status: typedcard.OutcomeCodeReturned}, nil
		}
		if _, err := cards.DecideDecision(ctx, "account_alice", decisionID, typedcard.DecisionAnswerCommand{
			ExpectedVersion: 1, Decision: "done",
		}); !errors.Is(err, typedcard.ErrConflict) {
			t.Fatalf("conflicting reconcile err=%v, want ErrConflict", err)
		}
		if status, outcome, version := queryBrowserTakeoverCardState(t, env, decisionID); status != "expired" || outcome != typedcard.OutcomeCodeExpired || version != 2 {
			t.Fatalf("final state = (%q, %q, v%d), want (expired, expired, v2)", status, outcome, version)
		}
	})

	t.Run("expire snoozes while bridge reports takeover still active", func(t *testing.T) {
		cards, settler, decisionID := createCard("to_order_active_snooze")
		settler.inspectFn = func(_ context.Context, _, _ string) (typedcard.BrowserTakeoverStatus, error) {
			return typedcard.BrowserTakeoverStatus{Known: true, Active: true, Status: "controlled"}, nil
		}
		expireDeadlineNow(decisionID)
		expired, retryAfter, err := cards.ExpireDecision(ctx, decisionID)
		if err != nil || expired || retryAfter <= 0 {
			t.Fatalf("ExpireDecision while active = (%v, %v, %v), want (false, >0, nil)", expired, retryAfter, err)
		}
		if status, outcome, version := queryBrowserTakeoverCardState(t, env, decisionID); status != "pending" || outcome != "" || version != 1 {
			t.Fatalf("state while active = (%q, %q, v%d), want (pending, '', v1)", status, outcome, version)
		}
	})

	t.Run("expire retries on bridge timeout and settles returned once after recovery", func(t *testing.T) {
		cards, settler, decisionID := createCard("to_order_bridge_timeout_retry")
		var inspectCalls atomic.Int32
		settler.inspectFn = func(_ context.Context, _, _ string) (typedcard.BrowserTakeoverStatus, error) {
			if inspectCalls.Add(1) == 1 {
				return typedcard.BrowserTakeoverStatus{}, typedcard.ErrBrowserTakeoverUnavailable
			}
			return typedcard.BrowserTakeoverStatus{Known: true, Active: false, Status: typedcard.OutcomeCodeReturned}, nil
		}
		expireDeadlineNow(decisionID)

		// First attempt hits transient bridge error: must return error so River
		// retries and must leave the card pending at version 1.
		expired, retryAfter, err := cards.ExpireDecision(ctx, decisionID)
		if !errors.Is(err, typedcard.ErrBrowserTakeoverUnavailable) || expired || retryAfter != 0 {
			t.Fatalf("first ExpireDecision = (%v, %v, %v), want (false, 0, ErrBrowserTakeoverUnavailable)", expired, retryAfter, err)
		}
		if status, outcome, version := queryBrowserTakeoverCardState(t, env, decisionID); status != "pending" || outcome != "" || version != 1 {
			t.Fatalf("state after transient bridge timeout = (%q, %q, v%d), want (pending, '', v1)", status, outcome, version)
		}

		// Recovery retry settles returned and advances version strictly once.
		expired, retryAfter, err = cards.ExpireDecision(ctx, decisionID)
		if err != nil || !expired || retryAfter != 0 {
			t.Fatalf("retry ExpireDecision = (%v, %v, %v), want (true, 0, nil)", expired, retryAfter, err)
		}
		if status, outcome, version := queryBrowserTakeoverCardState(t, env, decisionID); status != "answered" || outcome != typedcard.OutcomeCodeReturned || version != 2 {
			t.Fatalf("state after recovery = (%q, %q, v%d), want (answered, returned, v2)", status, outcome, version)
		}

		// Subsequent lifecycle replay and expiry calls must be idempotent no-ops.
		if err := cards.SettleBrowserTakeoverDecision(ctx, "to_order_bridge_timeout_retry", "", typedcard.OutcomeCodeReturned, false); err != nil {
			t.Fatalf("lifecycle settle after recovery: %v", err)
		}
		if expired, _, err := cards.ExpireDecision(ctx, decisionID); err != nil || expired {
			t.Fatalf("second ExpireDecision after recovery = (%v, %v), want (false, nil)", expired, err)
		}
		if status, outcome, version := queryBrowserTakeoverCardState(t, env, decisionID); status != "answered" || outcome != typedcard.OutcomeCodeReturned || version != 2 {
			t.Fatalf("final state = (%q, %q, v%d), want (answered, returned, v2)", status, outcome, version)
		}
	})

	t.Run("expire returns both initial and locked query failures for retry", func(t *testing.T) {
		cards, settler, decisionID := createCard("to_order_query_failures")
		settler.inspectFn = func(_ context.Context, _, _ string) (typedcard.BrowserTakeoverStatus, error) {
			return typedcard.BrowserTakeoverStatus{Known: true, Active: false, Status: typedcard.OutcomeCodeReturned}, nil
		}
		expireDeadlineNow(decisionID)

		// Query 1 failure (initial peek query): must return error instead of
		// treating empty status as already-settled.
		cancelledCtx, cancel := context.WithCancel(ctx)
		cancel()
		if expired, _, err := cards.ExpireDecision(cancelledCtx, decisionID); err == nil || expired {
			t.Fatalf("initial query failure = (%v, %v), want (false, non-nil err)", expired, err)
		}
		if status, outcome, version := queryBrowserTakeoverCardState(t, env, decisionID); status != "pending" || outcome != "" || version != 1 {
			t.Fatalf("state after initial query failure = (%q, %q, v%d), want (pending, '', v1)", status, outcome, version)
		}

		// Query 2 failure (locked FOR UPDATE query inside tx): hold a row lock on
		// decisions in another transaction without holding the room advisory lock
		// so ExpireDecision passes the initial peek, inspect, and room lock, then
		// hits context.DeadlineExceeded on FOR UPDATE.
		blockerTx, err := env.pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin blocker tx: %v", err)
		}
		var lockedID string
		if err := blockerTx.QueryRow(ctx, `SELECT id FROM decisions WHERE id=$1 FOR UPDATE`, decisionID).Scan(&lockedID); err != nil {
			_ = blockerTx.Rollback(ctx)
			t.Fatalf("lock decision row: %v", err)
		}
		shortCtx, shortCancel := context.WithTimeout(ctx, 120*time.Millisecond)
		expired, _, lockErr := cards.ExpireDecision(shortCtx, decisionID)
		shortCancel()
		_ = blockerTx.Rollback(ctx)
		if lockErr == nil || expired {
			t.Fatalf("locked query failure = (%v, %v), want (false, non-nil err)", expired, lockErr)
		}
		if status, outcome, version := queryBrowserTakeoverCardState(t, env, decisionID); status != "pending" || outcome != "" || version != 1 {
			t.Fatalf("state after locked query failure = (%q, %q, v%d), want (pending, '', v1)", status, outcome, version)
		}

		// After the lock clears, retrying ExpireDecision succeeds and settles once.
		expired, _, err = cards.ExpireDecision(ctx, decisionID)
		if err != nil || !expired {
			t.Fatalf("retry after query failures = (%v, %v), want (true, nil)", expired, err)
		}
		if status, outcome, version := queryBrowserTakeoverCardState(t, env, decisionID); status != "answered" || outcome != typedcard.OutcomeCodeReturned || version != 2 {
			t.Fatalf("state after retry = (%q, %q, v%d), want (answered, returned, v2)", status, outcome, version)
		}
	})
}

func TestBrowserTakeoverCardDoesNotSatisfyRunReplyDelivered(t *testing.T) {
	allowParallelIntegrationTest(t)
	env := newRuntimeStateTestEnv(t)
	ctx := t.Context()

	submitted, err := env.service.SubmitTrustedTurn(ctx, agentruntimestate.SubmitTrustedTurnInput{
		ContextKey: env.contextKey,
		Epoch:      env.epoch,
		Inputs:     []agentruntimestate.RuntimeInput{runtimeInput("takeover-reply-check", "trusted_turn", "room:"+testRuntimeInboxRoom, "work")},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.service.ClaimLocalRun(ctx, agentruntimestate.ClaimLocalRunInput{
		ClaimID:    "takeover-reply-claim",
		ContextKey: env.contextKey,
		Epoch:      env.epoch,
	}); err != nil {
		t.Fatal(err)
	}

	cards := typedcard.New(env.pool)
	decisionID, err := cards.EnsureBrowserTakeoverDecision(
		ctx,
		"tenant_acme",
		testRuntimeInboxRoom,
		"actor_acme_official",
		"actor_acme_alice",
		submitted.RunID,
		"",
		typedcard.BrowserTakeoverDecision{
			TakeoverID:   "to_reply_guard_1",
			AgentActorID: "actor_acme_official",
			RunID:        submitted.RunID,
			Origin:       "https://github.com/login",
			Kind:         "login_required",
			Source:       "agent_browser",
			AppName:      "Google Chrome",
			CanTakeover:  true,
		},
		time.Now().Add(5*time.Minute),
	)
	if err != nil || decisionID == "" {
		t.Fatalf("EnsureBrowserTakeoverDecision = (%q, %v)", decisionID, err)
	}

	q := store.New(env.pool)
	// Test both the local_run_id IS NULL path (as inserted by EnsureBrowserTakeoverDecision)
	// and the local_run_id = run_id path.
	for _, tc := range []struct {
		name      string
		bindRunID bool
	}{
		{"null_local_run_id", false},
		{"matching_local_run_id", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.bindRunID {
				if _, err := env.pool.Exec(ctx, `UPDATE messages SET local_run_id=$1 WHERE id=(SELECT message_id FROM decisions WHERE id=$2)`, submitted.RunID, decisionID); err != nil {
					t.Fatal(err)
				}
			} else {
				if _, err := env.pool.Exec(ctx, `UPDATE messages SET local_run_id=NULL WHERE id=(SELECT message_id FROM decisions WHERE id=$1)`, decisionID); err != nil {
					t.Fatal(err)
				}
			}
			replied, err := q.GetAgentLocalRunReplyDelivered(ctx, store.GetAgentLocalRunReplyDeliveredParams{
				ContextKey: env.contextKey,
				RunID:      submitted.RunID,
			})
			if err != nil {
				t.Fatalf("GetAgentLocalRunReplyDelivered: %v", err)
			}
			if replied {
				t.Fatalf("browser_takeover decision card must not mark Run reply delivered (%s)", tc.name)
			}
			inboxes, err := q.ListAgentLocalRunReplyInboxes(ctx, store.ListAgentLocalRunReplyInboxesParams{
				ContextKey: env.contextKey,
				RunID:      submitted.RunID,
			})
			if err != nil {
				t.Fatalf("ListAgentLocalRunReplyInboxes: %v", err)
			}
			if len(inboxes) != 0 {
				t.Fatalf("browser_takeover decision card must not satisfy reply inboxes (%s): %v", tc.name, inboxes)
			}
		})
	}
}
