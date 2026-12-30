package localtools

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"image/color"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/linger/mcpproxy"
)

type fakeHandoffPage struct {
	setViewportCalls     int
	restoreViewportCalls int
}

func (f *fakeHandoffPage) frame(context.Context) (takeoverFrame, error) {
	return takeoverFrame{}, nil
}
func (f *fakeHandoffPage) input(context.Context, string, float64, float64, float64, float64, string) error {
	return nil
}
func (f *fakeHandoffPage) validate(context.Context) error { return nil }
func (f *fakeHandoffPage) setPhoneViewport(context.Context) error {
	f.setViewportCalls++
	return nil
}
func (f *fakeHandoffPage) restoreViewport(context.Context) error {
	f.restoreViewportCalls++
	return nil
}

func getBridge(b *takeoverBridge, path, prevSeq string, auth bool) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	if auth {
		req.Header.Set("Authorization", "Bearer "+b.secret)
	}
	if prevSeq != "" {
		req.Header.Set("X-Previous-Sequence", prevSeq)
	}
	w := httptest.NewRecorder()
	b.ServeHTTP(w, req)
	return w
}

func TestTakeoverEndedHistoryPreservesMultipleOutcomesAndZeroSeqWait(t *testing.T) {
	t.Parallel()
	b, _, _, run := testLiveViewportFixture(t)

	// X-Previous-Sequence: 0 must block when bridge lifecycleSeq == 0 and wake
	// immediately when event 1 arrives.
	waitDone := make(chan takeoverLifecycleSnapshot, 1)
	go func() {
		req := httptest.NewRequest(http.MethodGet, "/browser-takeover/lifecycle/wait", nil)
		req.Header.Set("Authorization", "Bearer "+b.secret)
		req.Header.Set("X-Previous-Sequence", "0")
		w := httptest.NewRecorder()
		b.ServeHTTP(w, req)
		var snap takeoverLifecycleSnapshot
		_ = json.Unmarshal(w.Body.Bytes(), &snap)
		waitDone <- snap
	}()
	select {
	case snap := <-waitDone:
		t.Fatalf("wait with X-Previous-Sequence: 0 returned early while seq=0: %+v", snap)
	case <-time.After(80 * time.Millisecond):
	}

	// Takeover A ends returned (seq 1); Takeover B ends lost (seq 2).
	hA := &handoff{
		ctx: t.Context(), run: normalizeRunKey(run), id: "to_A",
		origin: "https://github.com", kind: "login_required", status: "pending",
		expires: time.Now().Add(5 * time.Minute), done: make(chan struct{}), page: &fakeHandoffPage{},
	}
	b.mu.Lock()
	b.current = hA
	b.finishHandoffLocked(hA, "returned", false)
	b.mu.Unlock()

	select {
	case snap := <-waitDone:
		if snap.Sequence != 1 || len(snap.EndedEvents) != 1 || snap.EndedEvents[0].ID != "to_A" || snap.EndedEvents[0].Status != "returned" {
			t.Fatalf("unexpected wakeup snapshot: %+v", snap)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for seq=1 wakeup")
	}

	hB := &handoff{
		ctx: t.Context(), run: normalizeRunKey(run), id: "to_B",
		origin: "https://github.com", kind: "verification", status: "pending",
		expires: time.Now().Add(5 * time.Minute), done: make(chan struct{}), page: &fakeHandoffPage{},
	}
	b.mu.Lock()
	b.current = hB
	b.finishHandoffLocked(hB, "lost", false)
	b.mu.Unlock()

	// A reconnecting consumer with seq=0 (or stale seq=7 from pre-restart)
	// receives BOTH ended events in chronological order.
	for _, prev := range []string{"", "0", "7"} {
		req := httptest.NewRequest(http.MethodGet, "/browser-takeover/lifecycle", nil)
		req.Header.Set("Authorization", "Bearer "+b.secret)
		if prev != "" {
			req.Header.Set("X-Previous-Sequence", prev)
		}
		w := httptest.NewRecorder()
		b.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("lifecycle prev=%q status=%d", prev, w.Code)
		}
		var snap takeoverLifecycleSnapshot
		if err := json.Unmarshal(w.Body.Bytes(), &snap); err != nil {
			t.Fatal(err)
		}
		if snap.Sequence != 2 || len(snap.EndedEvents) != 2 ||
			snap.EndedEvents[0].ID != "to_A" || snap.EndedEvents[0].Status != "returned" ||
			snap.EndedEvents[1].ID != "to_B" || snap.EndedEvents[1].Status != "lost" {
			t.Fatalf("lifecycle prev=%q returned %+v, want [to_A:returned, to_B:lost]", prev, snap)
		}
	}

	// Querying decision-settle or decision-status for A after B ended must
	// still return A's true outcome ("returned"), never "expired".
	settleA := postBridge(b, "/browser-takeover/decision-settle", takeoverDecisionSettleRequest{
		ID: "to_A", RunID: run.RunID, Action: "return",
	}, true)
	if settleA.Code != http.StatusGone || !strings.Contains(settleA.Body.String(), `"returned"`) {
		t.Fatalf("decision-settle to_A = (%d, %q), want 410 returned", settleA.Code, settleA.Body.String())
	}
	statusA := postBridge(b, "/browser-takeover/decision-status", takeoverDecisionStatusRequest{ID: "to_A", RunID: run.RunID}, true)
	if statusA.Code != http.StatusGone || !strings.Contains(statusA.Body.String(), `"returned"`) {
		t.Fatalf("decision-status to_A = (%d, %q), want 410 returned", statusA.Code, statusA.Body.String())
	}
	statusB := postBridge(b, "/browser-takeover/decision-status", takeoverDecisionStatusRequest{ID: "to_B", RunID: run.RunID}, true)
	if statusB.Code != http.StatusGone || !strings.Contains(statusB.Body.String(), `"lost"`) {
		t.Fatalf("decision-status to_B = (%d, %q), want 410 lost", statusB.Code, statusB.Body.String())
	}
}

func TestTakeoverDecisionStatusPreservesFinalOutcomeAfterExpiryAndStoppedByUser(t *testing.T) {
	t.Parallel()
	b, _, _, run := testLiveViewportFixture(t)

	// Scenario 1: Last takeover finishes returned and no takeover B replaces
	// b.current. Even after its original deadline passes and its context cancels,
	// decision-status and decision-settle must still report returned (never expired).
	ctxA, cancelA := context.WithCancel(t.Context())
	hA := &handoff{
		ctx: ctxA, run: normalizeRunKey(run), id: "to_last_returned",
		origin: "https://github.com", kind: "login_required", status: "pending",
		expires: time.Now().Add(5 * time.Minute), done: make(chan struct{}), page: &fakeHandoffPage{},
	}
	b.mu.Lock()
	b.current = hA
	b.finishHandoffLocked(hA, "returned", false)
	hA.expires = time.Now().Add(-time.Minute)
	b.mu.Unlock()
	cancelA()

	statusA := postBridge(b, "/browser-takeover/decision-status", takeoverDecisionStatusRequest{
		ID: "to_last_returned", RunID: run.RunID,
	}, true)
	if statusA.Code != http.StatusGone {
		t.Fatalf("decision-status after expiry code = %d, want 410", statusA.Code)
	}
	var bodyA struct {
		Status        string `json:"status"`
		StoppedByUser bool   `json:"stoppedByUser"`
	}
	if err := json.Unmarshal(statusA.Body.Bytes(), &bodyA); err != nil {
		t.Fatalf("decode statusA: %v", err)
	}
	if bodyA.Status != "returned" || bodyA.StoppedByUser {
		t.Fatalf("decision-status after expiry = %+v, want {Status:returned StoppedByUser:false}", bodyA)
	}

	settleA := postBridge(b, "/browser-takeover/decision-settle", takeoverDecisionSettleRequest{
		ID: "to_last_returned", RunID: run.RunID, Action: "return",
	}, true)
	if settleA.Code != http.StatusGone || !strings.Contains(settleA.Body.String(), `"returned"`) {
		t.Fatalf("decision-settle after expiry = (%d, %q), want 410 returned", settleA.Code, settleA.Body.String())
	}

	// Scenario 2: Last takeover is stopped by user (revoke) and remains in
	// b.current across its deadline. decision-status must preserve stoppedByUser=true.
	ctxStop, cancelStop := context.WithCancel(t.Context())
	hStop := &handoff{
		ctx: ctxStop, run: normalizeRunKey(run), id: "to_last_stopped",
		origin: "https://github.com", kind: "verification", status: "pending",
		expires: time.Now().Add(5 * time.Minute), done: make(chan struct{}), page: &fakeHandoffPage{},
	}
	b.mu.Lock()
	b.current = hStop
	b.mu.Unlock()
	b.revoke()
	b.mu.Lock()
	hStop.expires = time.Now().Add(-time.Minute)
	b.mu.Unlock()
	cancelStop()

	statusStop := postBridge(b, "/browser-takeover/decision-status", takeoverDecisionStatusRequest{
		ID: "to_last_stopped", RunID: run.RunID,
	}, true)
	if statusStop.Code != http.StatusGone {
		t.Fatalf("decision-status stopped code = %d, want 410", statusStop.Code)
	}
	var bodyStop struct {
		Status        string `json:"status"`
		StoppedByUser bool   `json:"stoppedByUser"`
	}
	if err := json.Unmarshal(statusStop.Body.Bytes(), &bodyStop); err != nil {
		t.Fatalf("decode statusStop: %v", err)
	}
	if bodyStop.Status != "cancelled" || !bodyStop.StoppedByUser {
		t.Fatalf("decision-status stopped = %+v, want {Status:cancelled StoppedByUser:true}", bodyStop)
	}
}

func TestUserChromeBlockerOfferStaticCoverAndLeaselessSettle(t *testing.T) {
	t.Parallel()
	b, m, op, run := testLiveViewportFixture(t)
	op.spec.WorkingDirectory = t.TempDir()
	op.ctx = t.Context()

	coverFrame := makeTestJPEG(t, 1000, 625, color.RGBA{R: 220, G: 60, B: 80, A: 255})
	var failCover atomic.Bool
	client, _ := newTestMCPClient(t, func(method string, _ json.RawMessage) (json.RawMessage, error) {
		if failCover.Load() {
			return nil, errors.New("screenshot failed")
		}
		return json.Marshal(map[string]any{
			"content": []map[string]string{
				{"type": "image", "mimeType": "image/jpeg", "data": base64.StdEncoding.EncodeToString(coverFrame)},
			},
		})
	})
	session := &userChromeSession{client: client}
	chrome := &browserConnection{BrowserExecutable: "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome"}
	op.browser = client
	op.userChromeSession = session
	op.recordViewportUserChromeSession(chrome, session)
	op.pages.observe(json.RawMessage(`{"content":[{"type":"text","text":"### Page\n- Page URL: https://www.xiaohongshu.com/notification\n- Page Title: Xiaohongshu"}]}`))

	// Mismatched origin must fail closed.
	if _, ok := op.offerTakeover(t.Context(), json.RawMessage(`{"kind":"login_required","url":"https://evil.example/login"}`)); ok {
		t.Fatal("expected mismatched origin to be rejected")
	}

	// Hold desktopLane to prove user_chrome blocker never blocks on desktopLane.
	_, releaseDesktop, err := m.holdLane(t.Context(), desktopLane)
	if err != nil {
		t.Fatal(err)
	}
	defer releaseDesktop()

	offerResultCh := make(chan json.RawMessage, 1)
	go func() {
		res, ok := op.offerTakeover(t.Context(), json.RawMessage(`{"kind":"login_required","url":"https://www.xiaohongshu.com"}`))
		if !ok {
			offerResultCh <- nil
			return
		}
		offerResultCh <- res
	}()

	// Wait until lifecycle reports active user_chrome non-interactive handoff with cover.
	var active *takeoverLifecycleActive
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		w := getBridge(b, "/browser-takeover/lifecycle", "", true)
		var snap takeoverLifecycleSnapshot
		if w.Code == http.StatusOK && json.Unmarshal(w.Body.Bytes(), &snap) == nil && snap.Active != nil {
			active = snap.Active
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if active == nil {
		t.Fatal("timed out waiting for user_chrome lifecycle active handoff")
	}
	if active.Source != liveViewportSourceUserChrome || active.CanTakeover || !active.HasCover || active.Origin != "https://www.xiaohongshu.com" {
		t.Fatalf("unexpected lifecycle active: %+v", active)
	}

	// GET /live-viewport reports mode=takeover, source=user_chrome, canTakeover=false, hasCover=true.
	wLV := postBridge(b, "/live-viewport", liveViewportRequest{
		PhoneID: "phone_1", SessionID: "sess_1", RoomID: "room_1", Runs: []takeoverRun{run},
	}, true)
	var lvResp liveViewportResponse
	if err := json.Unmarshal(wLV.Body.Bytes(), &lvResp); err != nil {
		t.Fatal(err)
	}
	if lvResp.Viewport == nil || lvResp.Viewport.Mode != liveViewportModeTakeover ||
		lvResp.Viewport.Source != liveViewportSourceUserChrome || lvResp.Viewport.CanTakeover ||
		lvResp.Viewport.Takeover == nil || !lvResp.Viewport.Takeover.HasCover {
		t.Fatalf("unexpected live-viewport takeover state: %+v", lvResp.Viewport)
	}

	// Legacy GET /browser-takeover hides non-interactive handoff so old claim pollers do not trigger 409.
	wLegacy := postBridge(b, "/browser-takeover", takeoverRequest{
		PhoneID: "phone_1", SessionID: "sess_1", RoomID: "room_1", Runs: []takeoverRun{run},
	}, true)
	if wLegacy.Code != http.StatusOK || !strings.Contains(wLegacy.Body.String(), `"takeover":null`) {
		t.Fatalf("legacy poll for non-interactive handoff = (%d, %q), want 200 takeover:null", wLegacy.Code, wLegacy.Body.String())
	}

	// Interactive claim must be rejected with 409 Conflict.
	wClaim := postBridge(b, "/browser-takeover", takeoverRequest{
		PhoneID: "phone_1", SessionID: "sess_1", RoomID: "room_1", ID: active.ID, Runs: []takeoverRun{run},
		Command: &takeoverCommand{Action: "claim"},
	}, true)
	if wClaim.Code != http.StatusConflict {
		t.Fatalf("claim on user_chrome blocker = %d, want 409", wClaim.Code)
	}

	// Cover endpoint returns the static JPEG and supports ETag 304.
	wCover := postBridge(b, "/browser-takeover/cover", takeoverCoverRequest{
		PhoneID: "phone_1", SessionID: "sess_1", RoomID: "room_1", ID: active.ID, Runs: []takeoverRun{run},
	}, true)
	if wCover.Code != http.StatusOK || wCover.Header().Get("Content-Type") != "image/jpeg" || wCover.Header().Get("X-Frame-Width") != "960" {
		t.Fatalf("cover = (%d, %q, w=%q)", wCover.Code, wCover.Header().Get("Content-Type"), wCover.Header().Get("X-Frame-Width"))
	}
	wCover304 := postBridge(b, "/browser-takeover/cover", takeoverCoverRequest{
		PhoneID: "phone_1", SessionID: "sess_1", RoomID: "room_1", ID: active.ID, Runs: []takeoverRun{run},
		IfNoneMatch: wCover.Header().Get("ETag"),
	}, true)
	if wCover304.Code != http.StatusNotModified {
		t.Fatalf("cover 304 = %d, want 304", wCover304.Code)
	}

	// Settle via decision-settle ("return") wakes Agent and preserves op.userChromeSession.
	wSettle := postBridge(b, "/browser-takeover/decision-settle", takeoverDecisionSettleRequest{
		ID: active.ID, RunID: run.RunID, Action: "return",
	}, true)
	if wSettle.Code != http.StatusOK || !strings.Contains(wSettle.Body.String(), `"returned"`) {
		t.Fatalf("decision-settle return = (%d, %q), want 200 returned", wSettle.Code, wSettle.Body.String())
	}
	select {
	case res := <-offerResultCh:
		if !strings.Contains(string(res), `"takeover":"returned"`) || !strings.Contains(string(res), "ui.page()") {
			t.Fatalf("unexpected offerTakeover returned payload: %s", res)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for user_chrome offerTakeover to resume")
	}
	if op.userChromeSession != session || op.browser != client {
		t.Fatal("user_chrome session must stay open across blocker handoff")
	}

	// Cover capture failure degrades cleanly to hasCover=false and settles via leaseless cancel.
	failCover.Store(true)
	offerCancelCh := make(chan json.RawMessage, 1)
	go func() {
		res, ok := op.offerTakeover(t.Context(), json.RawMessage(`{"kind":"verification","url":"https://www.xiaohongshu.com"}`))
		if !ok {
			offerCancelCh <- nil
			return
		}
		offerCancelCh <- res
	}()
	var active2 *takeoverLifecycleActive
	deadline2 := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline2) {
		w := getBridge(b, "/browser-takeover/lifecycle", "", true)
		var snap takeoverLifecycleSnapshot
		if w.Code == http.StatusOK && json.Unmarshal(w.Body.Bytes(), &snap) == nil && snap.Active != nil {
			active2 = snap.Active
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if active2 == nil || active2.HasCover || active2.CanTakeover || active2.Source != liveViewportSourceUserChrome {
		t.Fatalf("expected degraded hasCover=false user_chrome card, got %+v", active2)
	}
	wCancel := postBridge(b, "/browser-takeover", takeoverRequest{
		PhoneID: "phone_1", SessionID: "sess_1", RoomID: "room_1", ID: active2.ID, Runs: []takeoverRun{run},
		Command: &takeoverCommand{Action: "cancel"},
	}, true)
	if wCancel.Code != http.StatusOK {
		t.Fatalf("leaseless cancel on user_chrome = %d, want 200", wCancel.Code)
	}
	select {
	case res := <-offerCancelCh:
		if !strings.Contains(string(res), `"takeover":"cancelled"`) {
			t.Fatalf("unexpected cancelled payload: %s", res)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for cancelled offerTakeover")
	}

	// Owner disconnect before decision-settle(return) fails closed to 410 lost.
	op.mu.Lock()
	op.takeoverStopped = false
	op.chromeBlocked = ""
	op.mu.Unlock()
	offerLostCh := make(chan json.RawMessage, 1)
	go func() {
		res, ok := op.offerTakeover(t.Context(), json.RawMessage(`{"kind":"captcha","url":"https://www.xiaohongshu.com"}`))
		if !ok {
			offerLostCh <- nil
			return
		}
		offerLostCh <- res
	}()
	var active3 *takeoverLifecycleActive
	deadline3 := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline3) {
		w := getBridge(b, "/browser-takeover/lifecycle", "", true)
		var snap takeoverLifecycleSnapshot
		if w.Code == http.StatusOK && json.Unmarshal(w.Body.Bytes(), &snap) == nil && snap.Active != nil {
			active3 = snap.Active
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if active3 == nil {
		t.Fatal("timed out waiting for third user_chrome handoff")
	}
	session.disconnectedByOwner.Store(true)
	wLost := postBridge(b, "/browser-takeover/decision-settle", takeoverDecisionSettleRequest{
		ID: active3.ID, RunID: run.RunID, Action: "return",
	}, true)
	if wLost.Code != http.StatusGone || !strings.Contains(wLost.Body.String(), `"lost"`) {
		t.Fatalf("decision-settle after owner disconnect = (%d, %q), want 410 lost", wLost.Code, wLost.Body.String())
	}
	select {
	case res := <-offerLostCh:
		if !strings.Contains(string(res), `"takeover":"lost"`) {
			t.Fatalf("unexpected lost payload: %s", res)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for lost offerTakeover")
	}
}

func TestUserChromeBlockerLostOnClientExitOrRelayClose(t *testing.T) {
	prevTick := takeoverAwaitTickNanos.Swap(int64(25 * time.Millisecond))
	t.Cleanup(func() { takeoverAwaitTickNanos.Store(prevTick) })

	startPending := func(t *testing.T) (*takeoverBridge, *Manager, *operation, takeoverRun, *mcpClient, chan json.RawMessage, string) {
		t.Helper()
		b, m, op, run := testLiveViewportFixture(t)
		op.spec.WorkingDirectory = t.TempDir()
		op.ctx = t.Context()
		coverFrame := makeTestJPEG(t, 640, 400, color.RGBA{R: 180, G: 80, B: 40, A: 255})
		client, _ := newTestMCPClient(t, func(method string, _ json.RawMessage) (json.RawMessage, error) {
			return json.Marshal(map[string]any{
				"content": []map[string]string{
					{"type": "image", "mimeType": "image/jpeg", "data": base64.StdEncoding.EncodeToString(coverFrame)},
				},
			})
		})
		session := &userChromeSession{client: client}
		chrome := &browserConnection{BrowserExecutable: "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome"}
		op.browser = client
		op.userChromeSession = session
		op.recordViewportUserChromeSession(chrome, session)
		op.pages.observe(json.RawMessage(`{"content":[{"type":"text","text":"### Page\n- Page URL: https://www.xiaohongshu.com/login\n- Page Title: Login"}]}`))

		ch := make(chan json.RawMessage, 1)
		go func() {
			res, ok := op.offerTakeover(t.Context(), json.RawMessage(`{"kind":"login_required","url":"https://www.xiaohongshu.com"}`))
			if !ok {
				ch <- nil
				return
			}
			ch <- res
		}()
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			w := getBridge(b, "/browser-takeover/lifecycle", "", true)
			var snap takeoverLifecycleSnapshot
			if w.Code == http.StatusOK && json.Unmarshal(w.Body.Bytes(), &snap) == nil && snap.Active != nil {
				return b, m, op, run, client, ch, snap.Active.ID
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal("timed out waiting for pending user_chrome blocker")
		return nil, nil, nil, run, nil, nil, ""
	}

	// 1. Relay closed with NO user action -> auto-transitions to lost.
	t.Run("auto lost on relayClosed without user action", func(t *testing.T) {
		b, _, _, run, client, ch, id := startPending(t)
		client.setRelayClosed()
		select {
		case res := <-ch:
			if !strings.Contains(string(res), `"takeover":"lost"`) {
				t.Fatalf("expected auto lost on relayClosed, got %s", res)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for auto-lost on relayClosed")
		}
		wSt := postBridge(b, "/browser-takeover/decision-status", takeoverDecisionStatusRequest{ID: id, RunID: run.RunID}, true)
		if wSt.Code != http.StatusGone || !strings.Contains(wSt.Body.String(), `"lost"`) {
			t.Fatalf("decision-status after auto-lost = (%d, %q), want 410 lost", wSt.Code, wSt.Body.String())
		}
	})

	// 2. MCP child exits with NO user action -> auto-transitions immediately to lost.
	t.Run("auto lost on client exit without user action", func(t *testing.T) {
		_, _, _, _, client, ch, _ := startPending(t)
		_ = client.close()
		select {
		case res := <-ch:
			if !strings.Contains(string(res), `"takeover":"lost"`) {
				t.Fatalf("expected auto lost on client exit, got %s", res)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for auto-lost on client exit")
		}
	})

	// 3. Relay closed before tick -> decision-settle(return) returns 410 lost.
	t.Run("decision-settle return fails closed with 410 lost on relayClosed", func(t *testing.T) {
		takeoverAwaitTickNanos.Store(int64(time.Hour))
		defer takeoverAwaitTickNanos.Store(int64(25 * time.Millisecond))
		b, _, _, run, client, ch, id := startPending(t)
		client.setRelayClosed()
		w := postBridge(b, "/browser-takeover/decision-settle", takeoverDecisionSettleRequest{
			ID: id, RunID: run.RunID, Action: "return",
		}, true)
		if w.Code != http.StatusGone || !strings.Contains(w.Body.String(), `"lost"`) {
			t.Fatalf("decision-settle on relayClosed = (%d, %q), want 410 lost", w.Code, w.Body.String())
		}
		select {
		case res := <-ch:
			if !strings.Contains(string(res), `"takeover":"lost"`) {
				t.Fatalf("expected takeover=lost, got %s", res)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for lost result")
		}
	})

	// 4. Relay closed before tick -> leaseless POST /browser-takeover(return) returns 410 lost.
	t.Run("leaseless browser-takeover return fails closed with 410 lost on relayClosed", func(t *testing.T) {
		takeoverAwaitTickNanos.Store(int64(time.Hour))
		defer takeoverAwaitTickNanos.Store(int64(25 * time.Millisecond))
		b, _, _, run, client, ch, id := startPending(t)
		client.setRelayClosed()
		w := postBridge(b, "/browser-takeover", takeoverRequest{
			PhoneID: "phone_1", SessionID: "sess_1", RoomID: "room_1", ID: id, Runs: []takeoverRun{run},
			Command: &takeoverCommand{Action: "return"},
		}, true)
		if w.Code != http.StatusGone {
			t.Fatalf("leaseless return on relayClosed = %d, want 410", w.Code)
		}
		select {
		case res := <-ch:
			if !strings.Contains(string(res), `"takeover":"lost"`) {
				t.Fatalf("expected takeover=lost, got %s", res)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for lost result")
		}
		wSt := postBridge(b, "/browser-takeover/decision-status", takeoverDecisionStatusRequest{ID: id, RunID: run.RunID}, true)
		if wSt.Code != http.StatusGone || !strings.Contains(wSt.Body.String(), `"lost"`) {
			t.Fatalf("decision-status after leaseless return lost = (%d, %q), want 410 lost", wSt.Code, wSt.Body.String())
		}
	})
}

func TestUserChromeReportBlockerBypassesOccupiedDesktopLane(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "windows" {
		t.Skip("report_blocker phone fast-path applies to darwin and windows")
	}
	b, m, op, run := testLiveViewportFixture(t)
	op.spec.WorkingDirectory = t.TempDir()
	op.ctx = t.Context()
	op.phoneReports = true
	op.userChrome = &browserConnection{BrowserExecutable: "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome"}

	coverFrame := makeTestJPEG(t, 640, 400, color.RGBA{R: 40, G: 130, B: 210, A: 255})
	browserClient, _ := newTestMCPClient(t, func(method string, _ json.RawMessage) (json.RawMessage, error) {
		return json.Marshal(map[string]any{
			"content": []map[string]string{
				{"type": "image", "mimeType": "image/jpeg", "data": base64.StdEncoding.EncodeToString(coverFrame)},
			},
		})
	})
	session := &userChromeSession{client: browserClient}
	op.browser = browserClient
	op.userChromeSession = session
	op.recordViewportUserChromeSession(op.userChrome, session)
	op.pages.observe(json.RawMessage(`{"content":[{"type":"text","text":"### Page\n- Page URL: https://www.xiaohongshu.com/explore\n- Page Title: Explore"}]}`))

	cuaClient, _ := newTestMCPClient(t, func(string, json.RawMessage) (json.RawMessage, error) {
		return nil, errors.New("cua driver should not be invoked for user_chrome report_blocker")
	})
	cua := &cuaSession{op: op, client: cuaClient}
	op.cua = cua

	// Pre-occupy desktopLane so any code path trying to acquire desktopLane blocks forever.
	_, releaseDesktop, err := m.holdLane(t.Context(), desktopLane)
	if err != nil {
		t.Fatal(err)
	}
	defer releaseDesktop()

	// 1. Pause gate is STILL honored before returning pending.
	op.pauseGate.SetPaused(true)
	pausedCtx, pausedCancel := context.WithTimeout(t.Context(), 120*time.Millisecond)
	defer pausedCancel()
	if _, err := cua.call(pausedCtx, "report_blocker", json.RawMessage(`{"kind":"login_required","url":"https://www.xiaohongshu.com"}`)); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected paused report_blocker to wait on pauseGate, got %v", err)
	}
	op.pauseGate.SetPaused(false)

	// 2. Retired Cua session validation is STILL preserved before returning pending.
	retiredCua := &cuaSession{op: op, client: cuaClient, lost: true}
	if _, err := retiredCua.call(t.Context(), "report_blocker", json.RawMessage(`{"kind":"login_required","url":"https://www.xiaohongshu.com"}`)); !errors.Is(err, errDriverGone) {
		t.Fatalf("expected retired cuaSession to return errDriverGone, got %v", err)
	}

	// 3. Wire real ui_exec runtime (with computer endpoint bound to cua.call) and
	// invoke v.reportBlocker while desktopLane stays held -> card emits and settles
	// cleanly on both "return" (done) and "cancel" (skip).
	nodePath, err := exec.LookPath("node")
	if err != nil {
		t.Fatal(err)
	}
	pwEntry, err := filepath.Abs("../../../../node_modules/@playwright/mcp/cli.js")
	if err != nil {
		t.Fatal(err)
	}

	identity := mcpproxy.OperationIdentity{OperationID: t.Name(), ExecutionLeaseID: "lease-1", RuntimeType: "codex"}
	op.identity = identity
	m.options = Options{NodePath: nodePath, PlaywrightEntry: pwEntry}
	set, err := mcpproxy.Open(t.Context(), nil, identity)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = set.Close() })

	compTools := []tool{{Name: "report_blocker", InputSchema: reportBlockerSchema()}}
	compSrv, err := openToolServer(t.Context(), identity, compTools, cua.call, mcpproxy.LocalToolTimeout)
	if err != nil {
		t.Fatal(err)
	}
	if err := set.AddLocal(mcpproxy.LocalBinding{
		Name: "computer", URL: compSrv.url, ToolNames: []string{"report_blocker"},
		WaitReady: compSrv.waitReady, Close: compSrv.server.Close,
	}); err != nil {
		t.Fatal(err)
	}
	browserTools := []tool{{Name: "browser_snapshot", InputSchema: schema(map[string]any{})}}
	browserSrv, err := openToolServer(t.Context(), identity, browserTools, func(context.Context, string, json.RawMessage) (json.RawMessage, error) {
		return json.RawMessage(`{"content":[{"type":"text","text":"### Page\n- Page URL: https://www.xiaohongshu.com/explore\n- Page Title: Explore\n### Snapshot\n- heading \"Sign in\" [ref=e1]"}]}`), nil
	}, mcpproxy.LocalToolTimeout)
	if err != nil {
		t.Fatal(err)
	}
	if err := set.AddLocal(mcpproxy.LocalBinding{
		Name: "browser", URL: browserSrv.url, ToolNames: []string{"browser_snapshot"},
		WaitReady: browserSrv.waitReady, Close: browserSrv.server.Close,
	}); err != nil {
		t.Fatal(err)
	}
	if err := m.BindUI(t.Context(), op.spec, identity, set); err != nil {
		t.Fatal(err)
	}
	clearReview, err := set.RegisterToolReviewer(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer clearReview()

	var cfg struct {
		Servers map[string]struct {
			URL string `json:"url"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal(set.Config(), &cfg); err != nil {
		t.Fatal(err)
	}
	uiURL := cfg.Servers["computer"].URL
	if uiURL == "" {
		t.Fatal("missing bound ui_exec endpoint")
	}
	callUIExec := func(seq uint64, code string) json.RawMessage {
		body, _ := json.Marshal(map[string]any{
			"jsonrpc": "2.0", "id": seq, "method": "tools/call",
			"params": map[string]any{"name": "ui_exec", "arguments": map[string]any{"code": code}},
		})
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, uiURL, bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		resp, reqErr := http.DefaultClient.Do(req)
		if reqErr != nil {
			t.Fatalf("ui_exec request failed: %v", reqErr)
		}
		defer resp.Body.Close()
		var envelope struct {
			Result json.RawMessage `json:"result"`
		}
		if decErr := json.NewDecoder(resp.Body).Decode(&envelope); decErr != nil {
			t.Fatalf("decode ui_exec response: %v", decErr)
		}
		return envelope.Result
	}

	for i, tc := range []struct {
		action     string
		wantStatus string
	}{
		{"return", "returned"},
		{"cancel", "cancelled"},
	} {
		op.mu.Lock()
		op.takeoverStopped = false
		op.chromeBlocked = ""
		op.mu.Unlock()
		execDone := make(chan json.RawMessage, 1)
		go func(seq uint64) {
			execDone <- callUIExec(seq, `let v = await ui.page(); return await v.reportBlocker("login_required");`)
		}(uint64(i + 1))

		var active *takeoverLifecycleActive
		dl := time.Now().Add(5 * time.Second)
		for time.Now().Before(dl) {
			w := getBridge(b, "/browser-takeover/lifecycle", "", true)
			var snap takeoverLifecycleSnapshot
			if w.Code == http.StatusOK && json.Unmarshal(w.Body.Bytes(), &snap) == nil && snap.Active != nil {
				active = snap.Active
				break
			}
			time.Sleep(15 * time.Millisecond)
		}
		if active == nil {
			t.Fatalf("case %s: timed out waiting for user_chrome card while desktopLane was held", tc.action)
		}
		if active.Source != liveViewportSourceUserChrome || !active.HasCover || active.CanTakeover {
			t.Fatalf("case %s: unexpected active card %+v", tc.action, active)
		}
		wSettle := postBridge(b, "/browser-takeover/decision-settle", takeoverDecisionSettleRequest{
			ID: active.ID, RunID: run.RunID, Action: tc.action,
		}, true)
		if wSettle.Code != http.StatusOK || !strings.Contains(wSettle.Body.String(), `"`+tc.wantStatus+`"`) {
			t.Fatalf("case %s: settle = (%d, %q), want 200 %s", tc.action, wSettle.Code, wSettle.Body.String(), tc.wantStatus)
		}
		select {
		case res := <-execDone:
			if !strings.Contains(string(res), `"takeover":"`+tc.wantStatus+`"`) {
				t.Fatalf("case %s: ui_exec result = %s, want takeover=%s", tc.action, res, tc.wantStatus)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("case %s: timed out waiting for ui_exec to return", tc.action)
		}
	}
}
