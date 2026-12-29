//go:build unix

package app

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/simplexai-labs/linger/apps/teamhub/internal/config"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/pairedphone"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/typedcard"
	httpapi "github.com/simplexai-labs/linger/contracts-go/teamhubpublic"
)

func TestLiveViewportBridgeExchange(t *testing.T) {
	dir, err := os.MkdirTemp("", "lv-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	path := filepath.Join(dir, "gateway")
	cfg := config.MobileConfig{
		BrowserTakeoverSocket: path,
		BrowserTakeoverSecret: rand.Text() + rand.Text(),
	}
	l, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}

	server := http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+cfg.BrowserTakeoverSecret {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		switch r.URL.Path {
		case "/live-viewport":
			var req liveViewportBridgeRequest
			if json.NewDecoder(r.Body).Decode(&req) != nil || len(req.Runs) != 1 || req.Runs[0].AgentActorID != "actor_agent_1" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"viewport":{"mode":"observing","sessionId":"vp_1","runId":"run_1","agentActorId":"actor_agent_1","source":"agent_browser","appName":"Google Chrome","paused":false,"pauseBudgetRemainingSec":600,"canPause":true,"canObserveFrame":true,"canTakeover":false},"viewports":[{"mode":"observing","sessionId":"vp_1","runId":"run_1","agentActorId":"actor_agent_1","source":"agent_browser","appName":"Google Chrome","paused":false,"pauseBudgetRemainingSec":600,"canPause":true,"canObserveFrame":true,"canTakeover":false}]}`))
		case "/browser-takeover/cover":
			var req takeoverCoverBridgeRequest
			if json.NewDecoder(r.Body).Decode(&req) != nil || req.ID == "" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			switch req.ID {
			case "to_not_modified":
				w.Header().Set("ETag", `"cover-abc"`)
				w.WriteHeader(http.StatusNotModified)
			case "to_missing":
				w.WriteHeader(http.StatusNotFound)
			case "to_gone":
				w.WriteHeader(http.StatusGone)
			default:
				w.Header().Set("Content-Type", "image/jpeg")
				w.Header().Set("ETag", `"cover-xyz"`)
				w.Header().Set("X-Frame-Width", "960")
				w.Header().Set("X-Frame-Height", "640")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte{0xff, 0xd8, 0xff, 0xd9})
			}
		case "/browser-takeover/decision-settle":
			var req takeoverDecisionSettleBridgeRequest
			if json.NewDecoder(r.Body).Decode(&req) != nil || req.ID == "" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			switch req.ID {
			case "to_controlled":
				w.WriteHeader(http.StatusConflict)
			case "to_ended_lost":
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusGone)
				_, _ = w.Write([]byte(`{"status":"lost","stoppedByUser":false}`))
			default:
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"status":"returned"}`))
			}
		case "/browser-takeover/decision-status":
			var req takeoverDecisionStatusBridgeRequest
			if json.NewDecoder(r.Body).Decode(&req) != nil || req.ID == "" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			switch req.ID {
			case "to_active":
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"active":true,"status":"pending"}`))
			case "to_ended_returned":
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusGone)
				_, _ = w.Write([]byte(`{"status":"returned","stoppedByUser":false}`))
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		case "/live-viewport/frame":
			var req liveViewportFrameBridgeRequest
			if json.NewDecoder(r.Body).Decode(&req) != nil || req.ViewportSessionID == "" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			switch req.ViewportSessionID {
			case "vp_gone":
				w.WriteHeader(http.StatusGone)
			case "vp_conflict":
				w.WriteHeader(http.StatusConflict)
			case "vp_not_modified":
				w.Header().Set("ETag", `"vp-1-abc"`)
				w.WriteHeader(http.StatusNotModified)
			default:
				w.Header().Set("Content-Type", "image/jpeg")
				w.Header().Set("ETag", `"vp-2-def"`)
				w.Header().Set("X-Frame-Width", "960")
				w.Header().Set("X-Frame-Height", "600")
				w.Header().Set("X-Frame-Version", "2")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte{0xff, 0xd8, 0xff, 0xd9})
			}
		case "/live-viewport/control":
			var req liveViewportControlBridgeRequest
			if json.NewDecoder(r.Body).Decode(&req) != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if req.ViewportSessionID == "vp_exhausted" {
				w.WriteHeader(http.StatusConflict)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"paused":true,"pauseBudgetRemainingSec":595}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})}
	go func() { _ = server.Serve(l) }()
	t.Cleanup(func() { _ = server.Close() })

	runs := []pairedphone.TakeoverRun{{
		RunID:        "run_1",
		ContextKey:   "scope",
		TenantID:     "tenant",
		OwnerActorID: "owner",
		ComputerID:   "comp",
		AgentID:      "agent",
		AgentActorID: "actor_agent_1",
	}}

	state, status := callLiveViewportState(t.Context(), cfg, liveViewportBridgeRequest{
		PhoneID: "phone", SessionID: "conn", RoomID: "room", Runs: runs,
	})
	if status != http.StatusOK || state == nil || state.Viewport == nil || state.Viewport.SessionId != "vp_1" || state.Viewport.AgentActorId != "actor_agent_1" || len(state.Viewports) != 1 {
		t.Fatalf("unexpected live viewport state: (%d, %+v)", status, state)
	}

	cover, status := callTakeoverCover(t.Context(), cfg, takeoverCoverBridgeRequest{
		PhoneID: "phone", SessionID: "conn", RoomID: "room", ID: "to_1", Runs: runs,
	})
	if status != http.StatusOK || cover == nil || len(cover.JPEG) != 4 || cover.ETag != `"cover-xyz"` || cover.Width != "960" || cover.Height != "640" {
		t.Fatalf("unexpected takeover cover: (%d, %+v)", status, cover)
	}
	coverNM, status := callTakeoverCover(t.Context(), cfg, takeoverCoverBridgeRequest{
		PhoneID: "phone", SessionID: "conn", RoomID: "room", ID: "to_not_modified", Runs: runs, IfNoneMatch: `"cover-abc"`,
	})
	if status != http.StatusNotModified || coverNM == nil || coverNM.ETag != `"cover-abc"` {
		t.Fatalf("unexpected takeover cover 304: (%d, %+v)", status, coverNM)
	}
	if _, status := callTakeoverCover(t.Context(), cfg, takeoverCoverBridgeRequest{
		PhoneID: "phone", SessionID: "conn", RoomID: "room", ID: "to_missing", Runs: runs,
	}); status != http.StatusNotFound {
		t.Fatalf("missing cover status = %d, want 404", status)
	}
	if _, status := callTakeoverCover(t.Context(), cfg, takeoverCoverBridgeRequest{
		PhoneID: "phone", SessionID: "conn", RoomID: "room", ID: "to_gone", Runs: runs,
	}); status != http.StatusGone {
		t.Fatalf("gone cover status = %d, want 410", status)
	}

	outcome, err := callTakeoverDecisionSettle(t.Context(), cfg, takeoverDecisionSettleBridgeRequest{
		ID: "to_1", RunID: "run_1", Action: "return",
	})
	if err != nil || outcome.Status != typedcard.OutcomeCodeReturned || outcome.AlreadyEnded {
		t.Fatalf("unexpected decision settle: (%+v, %v)", outcome, err)
	}
	if _, err := callTakeoverDecisionSettle(t.Context(), cfg, takeoverDecisionSettleBridgeRequest{
		ID: "to_controlled", RunID: "run_1", Action: "return",
	}); !errors.Is(err, typedcard.ErrConflict) {
		t.Fatalf("controlled settle err = %v, want ErrConflict", err)
	}
	ended, err := callTakeoverDecisionSettle(t.Context(), cfg, takeoverDecisionSettleBridgeRequest{
		ID: "to_ended_lost", RunID: "run_1", Action: "return",
	})
	if err != nil || !ended.AlreadyEnded || ended.Status != typedcard.OutcomeCodeLost {
		t.Fatalf("ended settle = (%+v, %v), want AlreadyEnded lost", ended, err)
	}

	activeStatus, err := callTakeoverDecisionStatus(t.Context(), cfg, takeoverDecisionStatusBridgeRequest{
		ID: "to_active", RunID: "run_1",
	})
	if err != nil || !activeStatus.Known || !activeStatus.Active || activeStatus.Status != "pending" {
		t.Fatalf("active decision status = (%+v, %v)", activeStatus, err)
	}
	endedStatus, err := callTakeoverDecisionStatus(t.Context(), cfg, takeoverDecisionStatusBridgeRequest{
		ID: "to_ended_returned", RunID: "run_1",
	})
	if err != nil || !endedStatus.Known || endedStatus.Active || endedStatus.Status != typedcard.OutcomeCodeReturned {
		t.Fatalf("ended decision status = (%+v, %v)", endedStatus, err)
	}
	unknownStatus, err := callTakeoverDecisionStatus(t.Context(), cfg, takeoverDecisionStatusBridgeRequest{
		ID: "to_unknown", RunID: "run_1",
	})
	if err != nil || unknownStatus.Known {
		t.Fatalf("unknown decision status = (%+v, %v), want Known=false", unknownStatus, err)
	}

	frame, status := callLiveViewportFrame(t.Context(), cfg, liveViewportFrameBridgeRequest{
		PhoneID: "phone", SessionID: "conn", RoomID: "room", ViewportSessionID: "vp_1", Runs: runs, MaxWidth: 960, Quality: 70,
	})
	if status != http.StatusOK || frame == nil || len(frame.JPEG) != 4 || frame.ETag != `"vp-2-def"` || frame.Width != "960" || frame.Height != "600" || frame.Version != "2" {
		t.Fatalf("unexpected live viewport frame: (%d, %+v)", status, frame)
	}

	nm, status := callLiveViewportFrame(t.Context(), cfg, liveViewportFrameBridgeRequest{
		PhoneID: "phone", SessionID: "conn", RoomID: "room", ViewportSessionID: "vp_not_modified", Runs: runs, IfNoneMatch: `"vp-1-abc"`,
	})
	if status != http.StatusNotModified || nm == nil || nm.ETag != `"vp-1-abc"` {
		t.Fatalf("unexpected 304 response: (%d, %+v)", status, nm)
	}

	if _, status := callLiveViewportFrame(t.Context(), cfg, liveViewportFrameBridgeRequest{
		PhoneID: "phone", SessionID: "conn", RoomID: "room", ViewportSessionID: "vp_gone", Runs: runs,
	}); status != http.StatusGone {
		t.Fatalf("ended session status = %d, want 410", status)
	}
	if _, status := callLiveViewportFrame(t.Context(), cfg, liveViewportFrameBridgeRequest{
		PhoneID: "phone", SessionID: "conn", RoomID: "room", ViewportSessionID: "vp_conflict", Runs: runs,
	}); status != http.StatusConflict {
		t.Fatalf("conflict status = %d, want 409", status)
	}

	ctrl, status, _ := callLiveViewportControl(t.Context(), cfg, liveViewportControlBridgeRequest{
		PhoneID: "phone", SessionID: "conn", RoomID: "room", ViewportSessionID: "vp_1", Runs: runs, Action: "pause",
	})
	if status != http.StatusOK || ctrl == nil || !ctrl.Paused || ctrl.PauseBudgetRemainingSec != 595 {
		t.Fatalf("unexpected control response: (%d, %+v)", status, ctrl)
	}

	if _, status, _ := callLiveViewportControl(t.Context(), cfg, liveViewportControlBridgeRequest{
		PhoneID: "phone", SessionID: "conn", RoomID: "room", ViewportSessionID: "vp_exhausted", Runs: runs, Action: "pause",
	}); status != http.StatusConflict {
		t.Fatalf("exhausted control status = %d, want 409", status)
	}
}

func startFakeLifecycleBridge(t *testing.T, handler http.Handler) config.MobileConfig {
	t.Helper()
	dir, err := os.MkdirTemp("", "lv-lc-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sockPath := filepath.Join(dir, "bridge")
	cfg := config.MobileConfig{
		BrowserTakeoverSocket: sockPath,
		BrowserTakeoverSecret: rand.Text() + rand.Text(),
	}
	l, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(sockPath, 0o600); err != nil {
		t.Fatal(err)
	}
	server := http.Server{Handler: handler}
	go func() { _ = server.Serve(l) }()
	t.Cleanup(func() { _ = server.Close() })
	return cfg
}

func TestBrowserTakeoverLifecycleRestartZeroSequenceBlocksWithoutSpinning(t *testing.T) {
	var mu sync.Mutex
	var currentSeq uint64 // restarted daemon starts at 0
	var ended []takeoverLifecycleEnded
	var waitHeaders []string
	notify := make(chan struct{})
	zeroBlocked := make(chan struct{}, 1)

	cfg := startFakeLifecycleBridge(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != takeoverLifecycleWaitPath && r.URL.Path != takeoverLifecyclePath {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		rawPrev := r.Header.Get("X-Previous-Sequence")
		prevSeq, parseErr := strconv.ParseUint(rawPrev, 10, 64)
		hasPrev := rawPrev != "" && parseErr == nil

		mu.Lock()
		waitHeaders = append(waitHeaders, rawPrev)
		if r.URL.Path == takeoverLifecycleWaitPath && hasPrev && prevSeq == currentSeq {
			ch := notify
			if prevSeq == 0 {
				select {
				case zeroBlocked <- struct{}{}:
				default:
				}
			}
			mu.Unlock()
			select {
			case <-ch:
			case <-r.Context().Done():
				return
			}
			mu.Lock()
		}
		snap := takeoverLifecycleSnapshot{
			Sequence:    currentSeq,
			EndedEvents: append([]takeoverLifecycleEnded(nil), ended...),
		}
		if len(ended) > 0 {
			last := ended[len(ended)-1]
			snap.Ended = &last
		}
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(snap)
	}))

	settledCh := make(chan pendingTakeoverSettlement, 4)
	consumer := &takeoverLifecycleConsumer{
		cfg:          cfg,
		syncedSeq:    7, // old daemon had advanced to sequence 7 before restart
		hasSynced:    true,
		initialRetry: 10 * time.Millisecond,
		maxRetry:     50 * time.Millisecond,
		settleCard: func(_ context.Context, ev pendingTakeoverSettlement) error {
			settledCh <- ev
			return nil
		},
	}

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		consumer.run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})

	// After receiving sequence 0 from the restarted daemon, the consumer must
	// adopt 0 and send X-Previous-Sequence: 0 so the wait blocks cleanly.
	select {
	case <-zeroBlocked:
	case <-time.After(2 * time.Second):
		t.Fatal("consumer never blocked with X-Previous-Sequence: 0 after daemon restart")
	}

	// Ensure no tight empty-poll spinning happens while idle at seq 0.
	time.Sleep(150 * time.Millisecond)
	mu.Lock()
	headersWhileIdle := append([]string(nil), waitHeaders...)
	mu.Unlock()
	if len(headersWhileIdle) != 2 || headersWhileIdle[0] != "7" || headersWhileIdle[1] != "0" {
		t.Fatalf("unexpected wait headers while idle after restart: %v, want [7 0]", headersWhileIdle)
	}

	// Emit event 1 and verify immediate wakeup and settlement.
	mu.Lock()
	currentSeq = 1
	ended = append(ended, takeoverLifecycleEnded{Sequence: 1, ID: "to_after_restart", RunID: "run_1", Status: typedcard.OutcomeCodeReturned})
	close(notify)
	notify = make(chan struct{})
	mu.Unlock()

	select {
	case ev := <-settledCh:
		if ev.ID != "to_after_restart" || ev.Status != typedcard.OutcomeCodeReturned {
			t.Fatalf("settled unexpected event: %+v", ev)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for event 1 settlement after daemon restart")
	}
}

func TestBrowserTakeoverLifecycleRetainsFailedSettlementsAcrossSecondEndAndRecovers(t *testing.T) {
	var mu sync.Mutex
	var currentSeq uint64 = 1
	ended := []takeoverLifecycleEnded{
		{Sequence: 1, ID: "to_A", RunID: "run_a", Status: typedcard.OutcomeCodeReturned},
	}
	notify := make(chan struct{})

	cfg := startFakeLifecycleBridge(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rawPrev := r.Header.Get("X-Previous-Sequence")
		prevSeq, parseErr := strconv.ParseUint(rawPrev, 10, 64)
		hasPrev := rawPrev != "" && parseErr == nil

		mu.Lock()
		if r.URL.Path == takeoverLifecycleWaitPath && hasPrev && prevSeq == currentSeq {
			ch := notify
			mu.Unlock()
			select {
			case <-ch:
			case <-r.Context().Done():
				return
			}
			mu.Lock()
		}
		var out []takeoverLifecycleEnded
		for _, ev := range ended {
			if !hasPrev || prevSeq > currentSeq || ev.Sequence > prevSeq {
				out = append(out, ev)
			}
		}
		snap := takeoverLifecycleSnapshot{
			Sequence:    currentSeq,
			EndedEvents: out,
		}
		if len(ended) > 0 {
			last := ended[len(ended)-1]
			snap.Ended = &last
		}
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(snap)
	}))

	var dbFailing atomic.Bool
	dbFailing.Store(true)
	firstFailureSeen := make(chan struct{}, 1)
	settledMu := sync.Mutex{}
	settled := map[string]pendingTakeoverSettlement{}
	allSettled := make(chan struct{}, 1)

	consumer := &takeoverLifecycleConsumer{
		cfg:          cfg,
		initialRetry: 15 * time.Millisecond,
		maxRetry:     30 * time.Millisecond,
		settleCard: func(_ context.Context, ev pendingTakeoverSettlement) error {
			if dbFailing.Load() {
				select {
				case firstFailureSeen <- struct{}{}:
				default:
				}
				return errors.New("temporary database outage")
			}
			settledMu.Lock()
			settled[ev.ID] = ev
			count := len(settled)
			settledMu.Unlock()
			if count == 2 {
				select {
				case allSettled <- struct{}{}:
				default:
				}
			}
			return nil
		},
	}

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		consumer.run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})

	select {
	case <-firstFailureSeen:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for initial DB settlement failure")
	}

	// While DB is down and A is retained, takeover B ends lost (seq 2).
	mu.Lock()
	currentSeq = 2
	ended = append(ended, takeoverLifecycleEnded{Sequence: 2, ID: "to_B", RunID: "run_b", Status: typedcard.OutcomeCodeLost})
	close(notify)
	notify = make(chan struct{})
	mu.Unlock()

	// Recover DB and assert BOTH A (returned) and B (lost) settle cleanly.
	time.Sleep(40 * time.Millisecond)
	dbFailing.Store(false)

	select {
	case <-allSettled:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for both A and B to settle after DB recovery")
	}

	settledMu.Lock()
	gotA := settled["to_A"]
	gotB := settled["to_B"]
	settledMu.Unlock()
	if gotA.Status != typedcard.OutcomeCodeReturned {
		t.Fatalf("to_A settled status = %q, want returned", gotA.Status)
	}
	if gotB.Status != typedcard.OutcomeCodeLost {
		t.Fatalf("to_B settled status = %q, want lost", gotB.Status)
	}
}

func TestBrowserTakeoverLifecycleRetainsFailedActiveCardEnsureUntilDBRecovers(t *testing.T) {
	cfg := startFakeLifecycleBridge(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rawPrev := r.Header.Get("X-Previous-Sequence")
		if r.URL.Path == takeoverLifecycleWaitPath && rawPrev == "1" {
			<-r.Context().Done()
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(takeoverLifecycleSnapshot{
			Sequence: 1,
			Active: &takeoverLifecycleActive{
				ID:          "to_active_retry",
				RunID:       "run_active_retry",
				Origin:      "https://github.com/login",
				Kind:        "login_required",
				Source:      "agent_browser",
				AppName:     "Google Chrome",
				Status:      "pending",
				CanTakeover: true,
				ExpiresAt:   time.Now().Add(5 * time.Minute),
			},
		})
	}))

	var attempts atomic.Int32
	var successes atomic.Int32
	createdCh := make(chan string, 2)
	consumer := &takeoverLifecycleConsumer{
		cfg:          cfg,
		initialRetry: 15 * time.Millisecond,
		maxRetry:     30 * time.Millisecond,
		ensureCard: func(_ context.Context, active takeoverLifecycleActive) error {
			if attempts.Add(1) == 1 {
				return errors.New("temporary database outage")
			}
			successes.Add(1)
			createdCh <- active.ID
			return nil
		},
	}

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		consumer.run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})

	select {
	case id := <-createdCh:
		if id != "to_active_retry" {
			t.Fatalf("created unexpected takeover ID %q", id)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for active card ensure retry to succeed")
	}

	// Cursor must advance to 1 once ensure succeeds so the card is not recreated.
	time.Sleep(80 * time.Millisecond)
	if got := successes.Load(); got != 1 {
		t.Fatalf("ensureCard succeeded %d times, want 1 (no duplicate creation)", got)
	}
}

func TestBrowserTakeoverDirectSettleDBFailureQueuesRetryWithoutDaemonReplay(t *testing.T) {
	var dbErr atomic.Pointer[error]
	outage := errors.New("db write failed")
	dbErr.Store(&outage)

	var settleAttempts atomic.Int32
	var settledMu sync.Mutex
	settled := map[string]pendingTakeoverSettlement{}
	recoveredCh := make(chan struct{}, 1)

	a := &App{
		browserTakeoverSettleCard: func(_ context.Context, takeoverID, deciderActorID, terminalState string, stoppedByUser bool) error {
			settleAttempts.Add(1)
			if errPtr := dbErr.Load(); errPtr != nil {
				return *errPtr
			}
			settledMu.Lock()
			settled[takeoverID] = pendingTakeoverSettlement{
				ID:             takeoverID,
				DeciderActorID: deciderActorID,
				Status:         terminalState,
				StoppedByUser:  stoppedByUser,
			}
			settledMu.Unlock()
			select {
			case recoveredCh <- struct{}{}:
			default:
			}
			return nil
		},
	}

	// Direct return DB failure must return error (not swallow) and queue retry.
	if err := a.settleTakeoverCardAfterCommand(t.Context(), "to_direct_1", "actor_alice", httpapi.BrowserTakeoverReturn); err == nil {
		t.Fatal("expected DB error from settleTakeoverCardAfterCommand")
	}
	a.enqueuePendingTakeoverSettlement(pendingTakeoverSettlement{
		ID:             "to_direct_1",
		DeciderActorID: "actor_alice",
		Status:         typedcard.OutcomeCodeReturned,
	})

	cfg := startFakeLifecycleBridge(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"sequence":1}`))
	}))

	consumer := &takeoverLifecycleConsumer{
		cfg:                    cfg,
		drainDirectSettlements: a.drainPendingTakeoverSettlements,
		wakeCh:                 a.takeoverWakeChannel(),
		initialRetry:           15 * time.Millisecond,
		maxRetry:               30 * time.Millisecond,
		settleCard: func(ctx context.Context, ev pendingTakeoverSettlement) error {
			return a.browserTakeoverSettleCard(ctx, ev.ID, ev.DeciderActorID, ev.Status, ev.StoppedByUser)
		},
	}

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		consumer.run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})

	time.Sleep(40 * time.Millisecond)
	dbErr.Store(nil)

	select {
	case <-recoveredCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for queued direct settlement recovery")
	}

	settledMu.Lock()
	got := settled["to_direct_1"]
	settledMu.Unlock()
	if got.Status != typedcard.OutcomeCodeReturned || got.DeciderActorID != "actor_alice" {
		t.Fatalf("unexpected recovered direct settlement: %+v", got)
	}
	if settleAttempts.Load() < 2 {
		t.Fatalf("expected retry attempts after initial failure, got %d", settleAttempts.Load())
	}
}

func TestTakeoverDecisionGoneMalformedBodyReturnsUnavailableAndRetriesTrueOutcome(t *testing.T) {
	var statusCalls, settleCalls atomic.Int32
	cfg := startFakeLifecycleBridge(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/browser-takeover/decision-status":
			n := statusCalls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusGone)
			if n == 1 {
				// Truncated 410 JSON body must not be coerced to expired.
				_, _ = w.Write([]byte(`{"status":"ret`))
				return
			}
			_, _ = w.Write([]byte(`{"status":"returned","stoppedByUser":false}`))
		case "/browser-takeover/decision-settle":
			n := settleCalls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusGone)
			if n == 1 {
				_, _ = w.Write([]byte(`{"status":"can`))
				return
			}
			_, _ = w.Write([]byte(`{"status":"cancelled","stoppedByUser":true}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))

	// Status: truncated 410 -> bridge unavailable, retry -> true terminal outcome "returned".
	if _, err := callTakeoverDecisionStatus(t.Context(), cfg, takeoverDecisionStatusBridgeRequest{
		ID: "to_trunc_1", RunID: "run_1",
	}); !errors.Is(err, errBrowserTakeoverBridgeUnavailable) {
		t.Fatalf("first status err = %v, want errBrowserTakeoverBridgeUnavailable", err)
	}
	gotStatus, err := callTakeoverDecisionStatus(t.Context(), cfg, takeoverDecisionStatusBridgeRequest{
		ID: "to_trunc_1", RunID: "run_1",
	})
	if err != nil {
		t.Fatalf("second status err = %v", err)
	}
	if !gotStatus.Known || gotStatus.Active || gotStatus.Status != typedcard.OutcomeCodeReturned || gotStatus.StoppedByUser {
		t.Fatalf("second status = %+v, want known inactive returned", gotStatus)
	}

	// Settle: truncated 410 -> bridge unavailable, retry -> true terminal outcome "cancelled" + stoppedByUser.
	if _, err := callTakeoverDecisionSettle(t.Context(), cfg, takeoverDecisionSettleBridgeRequest{
		ID: "to_trunc_2", RunID: "run_1", Action: "return",
	}); !errors.Is(err, errBrowserTakeoverBridgeUnavailable) {
		t.Fatalf("first settle err = %v, want errBrowserTakeoverBridgeUnavailable", err)
	}
	gotSettle, err := callTakeoverDecisionSettle(t.Context(), cfg, takeoverDecisionSettleBridgeRequest{
		ID: "to_trunc_2", RunID: "run_1", Action: "return",
	})
	if err != nil {
		t.Fatalf("second settle err = %v", err)
	}
	if !gotSettle.AlreadyEnded || gotSettle.Status != typedcard.OutcomeCodeCancelled || !gotSettle.StoppedByUser {
		t.Fatalf("second settle = %+v, want AlreadyEnded cancelled stoppedByUser=true", gotSettle)
	}
}
