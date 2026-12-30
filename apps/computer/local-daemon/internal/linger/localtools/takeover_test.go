package localtools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/gorilla/websocket"
)

type handoffFixture struct {
	writes int
	lost   bool
	focus  string
}

func (f *handoffFixture) input(context.Context, string, float64, float64, float64, float64, string) error {
	f.writes++
	return nil
}
func (f *handoffFixture) frame(context.Context) (takeoverFrame, error) {
	return takeoverFrame{Image: []byte("same frame"), Width: 1024, Height: 768, Focus: f.focus}, nil
}
func (f *handoffFixture) validate(context.Context) error {
	if f.lost {
		return errTakeoverPageLost
	}
	return nil
}

func testHandoff(t *testing.T) (*takeoverBridge, *handoffFixture, takeoverRequest) {
	t.Helper()
	page := &handoffFixture{}
	run := takeoverRun{RunID: "run", ContextKey: "scope", AgentID: "agent", TenantID: "tenant", OwnerActorID: "owner", ComputerID: "computer"}
	h := &handoff{ctx: t.Context(), run: run, id: "id", status: "pending", done: make(chan struct{}), page: page, expires: time.Now().Add(time.Minute)}
	return &takeoverBridge{current: h, secret: "private"}, page, takeoverRequest{PhoneID: "one", SessionID: "session", RoomID: "room", ID: h.id, Runs: []takeoverRun{run}, Command: &takeoverCommand{Action: "claim"}}
}

func TestTakeoverScope(t *testing.T) {
	b, _, r := testHandoff(t)
	raw, _ := json.Marshal(r)
	w := httptest.NewRecorder()
	b.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/browser-takeover", bytes.NewReader(raw)))
	if w.Code != 403 {
		t.Fatal("accepted unauthenticated request")
	}
	run := r.Runs[0]
	r.Runs[0].RunID = "old"
	if _, code := b.handle(t.Context(), r); code != 403 {
		t.Fatal("accepted previous Run")
	}
	r.Runs[0] = run
	var wg sync.WaitGroup
	results := make(chan int, 2)
	for _, phone := range []string{"one", "two"} {
		wg.Go(func() {
			req := r
			req.PhoneID = phone
			_, code := b.handle(t.Context(), req)
			results <- code
		})
	}
	wg.Wait()
	if first, second := <-results, <-results; !(first == 200 && second == 409 || first == 409 && second == 200) {
		t.Fatalf("simultaneous claims: %d, %d", first, second)
	}
}

func TestTakeoverConsumeFrame(t *testing.T) {
	b, page, r := testHandoff(t)
	call := func(want int) {
		t.Helper()
		if _, code := b.handle(t.Context(), r); code != want {
			t.Fatalf("%s: %d, want %d", r.Command.Action, code, want)
		}
	}
	call(200)
	h := b.current
	r.Command = &takeoverCommand{Lease: h.lease, Action: "frame"}
	r.SessionID = "new"
	call(403)
	r.SessionID = "session"
	call(200)
	call(200)
	r.Command.Action = "text"
	r.Command.Text = "example"
	call(409)
	r.Command.Version = 1
	call(200)
	call(409)
	if page.writes != 1 {
		t.Fatal("replayed input")
	}
	h.last = time.Now().Add(-16 * time.Second)
	r.Command.Action = "frame"
	call(403)
	r.Command = &takeoverCommand{Action: "claim"}
	call(200)
	r.Command = &takeoverCommand{Action: "return", Lease: h.lease}
	call(200)
	call(410)
	b.revoke()
	if h.status != "returned" || h.page != nil || h.lease != "" {
		t.Fatal("revocation replaced a confirmed return")
	}
}

func TestTakeoverFocusChangesVersionEvenWithIdenticalImage(t *testing.T) {
	b, page, r := testHandoff(t)
	if _, code := b.handle(t.Context(), r); code != 200 {
		t.Fatal("claim failed")
	}
	r.Command = &takeoverCommand{Lease: b.current.lease, Action: "frame"}
	for _, step := range []struct {
		focus   string
		version uint64
	}{{"", 1}, {"first", 2}, {"first", 2}, {"second", 3}, {"", 4}} {
		page.focus = step.focus
		reply, code := b.handle(t.Context(), r)
		frame, ok := reply.(takeoverFrame)
		if code != 200 || !ok || frame.Version != step.version || frame.Focus != step.focus {
			t.Fatalf("wrong focus or version for frame %d", step.version)
		}
		encoded, _ := json.Marshal(frame)
		if !bytes.Contains(encoded, []byte(`"focus":"`+step.focus+`"`)) {
			t.Fatal("a blank focus must be distinguishable from an older daemon")
		}
	}
	r.Command = &takeoverCommand{Lease: b.current.lease, Action: "text", Text: "one", Version: 3}
	if _, code := b.handle(t.Context(), r); code != 409 || page.writes != 0 {
		t.Fatal("accepted an input for a previous editor")
	}
}

func TestTakeoverRevocation(t *testing.T) {
	for _, mode := range []string{"cancelled", "expired", "lost"} {
		t.Run(mode, func(t *testing.T) {
			b, page, r := testHandoff(t)
			_, _ = b.handle(t.Context(), r)
			h := b.current
			r.Command = &takeoverCommand{Action: "return", Lease: h.lease}
			switch mode {
			case "cancelled":
				b.revoke()
			case "expired":
				h.expires = time.Now()
			case "lost":
				page.lost = true
			}
			if _, code := b.handle(t.Context(), r); code != 410 || h.status != mode || h.page != nil {
				t.Fatalf("status %d after %s", code, mode)
			}
			select {
			case <-h.done:
			default:
				t.Fatal("reporter still blocked")
			}
		})
	}
}

func TestTakeoverWaitingAndIdleControlAreIndependent(t *testing.T) {
	b, page, r := testHandoff(t)
	h := b.current
	h.desktop = make(chan struct{}, 1)
	h.expires = time.Now().Add(phoneWaitLimit - 3*time.Hour)
	if _, code := b.handle(t.Context(), r); code != 200 || !h.hasDesktop {
		t.Fatal("late claim failed")
	}
	lease := h.lease
	h.lastInput = time.Now().Add(-phoneIdleLimit)
	h.last = time.Now()
	r.Command = &takeoverCommand{Action: "frame", Lease: lease}
	if _, code := b.handle(t.Context(), r); code != 403 || h.hasDesktop || h.status != "pending" || h.page != page {
		t.Fatal("idle control should release the desktop, not the page")
	}
	r.Command = &takeoverCommand{Action: "claim"}
	if _, code := b.handle(t.Context(), r); code != 200 || h.lease == lease {
		t.Fatal("cannot reclaim the page")
	}
	b.revoke()
	if len(h.desktop) != 0 {
		t.Fatal("cancelled handoff still holds desktop")
	}
}

func TestTakeoverHeartbeatKeepsOneJSONResponse(t *testing.T) {
	rec := httptest.NewRecorder()
	heartbeat := responseHeartbeat(rec)
	for range 3 {
		if err := heartbeat(); err != nil {
			t.Fatal(err)
		}
	}
	if !rec.Flushed || rec.Header().Get("Content-Type") != "application/json" {
		t.Fatal("idle response wasn't flushed")
	}
	_, _ = rec.WriteString(`{"id":1,"result":"returned"}`)
	var result struct{ Result string }
	if json.Unmarshal(rec.Body.Bytes(), &result) != nil || result.Result != "returned" {
		t.Fatal("heartbeat changed the response")
	}
}

type disconnectingPage struct {
	*handoffFixture
	disconnect context.CancelFunc
}

func (p *disconnectingPage) frame(ctx context.Context) (takeoverFrame, error) {
	p.disconnect()
	if ctx.Err() != nil {
		return takeoverFrame{}, errTakeoverPageLost
	}
	return p.handoffFixture.frame(ctx)
}

func TestTakeoverSurvivesRouteChangeDuringFrame(t *testing.T) {
	b, page, r := testHandoff(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	h := b.current
	h.page = &disconnectingPage{page, cancel}
	if _, code := b.handle(ctx, r); code != 200 {
		t.Fatal("claim failed")
	}
	r.Command = &takeoverCommand{Action: "frame", Lease: h.lease}
	if _, code := b.handle(ctx, r); code != 200 || h.status != "controlled" {
		t.Fatal("disconnect destroyed the tab")
	}
	if _, code := b.handle(ctx, r); code != 409 {
		t.Fatal("dispatched after disconnect")
	}
	h.last = time.Now().Add(-phoneConnectionLimit)
	r.SessionID = "lan"
	r.Command = &takeoverCommand{Action: "claim"}
	if _, code := b.handle(t.Context(), r); code != 200 || h.session != "lan" {
		t.Fatal("reclaim failed")
	}
}

func TestTakeoverNoticeWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, _, r := testHandoff(t)
		h := b.current
		h.expires = time.Now().Add(time.Hour)
		b.current = nil
		wait := func(previous string) <-chan string {
			result := make(chan string, 1)
			go func() {
				req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/browser-takeover/wait", nil)
				req.Header.Set("Authorization", "Bearer "+b.secret)
				req.Header.Set("X-Previous-Takeover", previous)
				rec := httptest.NewRecorder()
				b.ServeHTTP(rec, req)
				result <- rec.Body.String()
			}()
			synctest.Wait()
			if len(result) != 0 {
				t.Fatal("listener did not block")
			}
			return result
		}
		first := wait("")
		b.mu.Lock()
		b.current = h
		b.notifyPending()
		b.mu.Unlock()
		check := func(ch <-chan string) {
			t.Helper()
			synctest.Wait()
			select {
			case body := <-ch:
				var notice map[string]string
				if json.Unmarshal([]byte(body), &notice) != nil || len(notice) != 2 || notice["id"] != h.id || notice["runId"] != h.run.RunID {
					t.Fatal("invalid pending notice")
				}
			default:
				t.Fatal("listener missed a notification")
			}
		}
		check(first)
		next := wait(h.id)
		_, _ = b.handle(t.Context(), r)
		r.Command = &takeoverCommand{Action: "release", Lease: h.lease}
		_, _ = b.handle(t.Context(), r)
		check(next)
		fallback := wait(h.id)
		time.Sleep(time.Minute)
		check(fallback)
	})
}

func TestTakeoverNoticeOriginOptInCompatibility(t *testing.T) {
	b, _, _ := testHandoff(t)
	b.mu.Lock()
	h := b.current
	h.origin = "https://github.com"
	h.appName = "Google Chrome"
	b.mu.Unlock()

	for _, path := range []string{"/browser-takeover/pending", "/browser-takeover/wait"} {
		t.Run("legacy_"+path, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, path, nil)
			req.Header.Set("Authorization", "Bearer "+b.secret)
			rec := httptest.NewRecorder()
			b.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200", rec.Code)
			}
			var legacy struct {
				ID    string `json:"id"`
				RunID string `json:"runId"`
			}
			dec := json.NewDecoder(bytes.NewReader(rec.Body.Bytes()))
			dec.DisallowUnknownFields()
			if err := dec.Decode(&legacy); err != nil {
				t.Fatalf("legacy strict decode failed: %v (body=%s)", err, rec.Body.String())
			}
			if legacy.ID != h.id || legacy.RunID != h.run.RunID {
				t.Fatalf("legacy caller notice = %+v, want {id:%q runId:%q}", legacy, h.id, h.run.RunID)
			}
		})
		t.Run("optin_"+path, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, path, nil)
			req.Header.Set("Authorization", "Bearer "+b.secret)
			req.Header.Set("X-Takeover-Notice-Origin", "1")
			rec := httptest.NewRecorder()
			b.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200", rec.Code)
			}
			var notice map[string]string
			if err := json.Unmarshal(rec.Body.Bytes(), &notice); err != nil {
				t.Fatal(err)
			}
			if len(notice) != 4 || notice["id"] != h.id || notice["runId"] != h.run.RunID ||
				notice["origin"] != "https://github.com" || notice["appName"] != "Google Chrome" {
				t.Fatalf("opted-in caller notice = %v, want id/runId/origin/appName", notice)
			}
		})
	}
}

func TestTakeoverStateHasCoverRequiresOptInHeader(t *testing.T) {
	b, m, op, run := testLiveViewportFixture(t)
	m.desktopBusyFn = func(context.Context) bool { return true }
	page := &handoffFixture{focus: "ed1"}
	h := &handoff{
		ctx:                t.Context(),
		run:                op.takeoverRunKey(),
		id:                 "to_compat_1",
		kind:               "login_required",
		origin:             "https://github.com",
		status:             "pending",
		expires:            time.Now().Add(time.Minute),
		done:               make(chan struct{}),
		page:               page,
		sessionID:          op.viewportSessionID,
		source:             liveViewportSourceDesktopWindow,
		appName:            "Calculator",
		bundleID:           "com.apple.calculator",
		allowBlindKeyboard: true,
		coverJPEG:          []byte{0xff, 0xd8, 0xff, 0xd9},
	}
	b.mu.Lock()
	b.current = h
	b.mu.Unlock()

	takeoverPayload, err := json.Marshal(takeoverRequest{
		PhoneID:   "phone_1",
		SessionID: "sess_1",
		RoomID:    "room_1",
		Runs:      []takeoverRun{run},
	})
	if err != nil {
		t.Fatal(err)
	}
	viewportPayload, err := json.Marshal(liveViewportRequest{
		PhoneID:   "phone_1",
		SessionID: "sess_1",
		RoomID:    "room_1",
		Runs:      []takeoverRun{run},
	})
	if err != nil {
		t.Fatal(err)
	}

	t.Run("legacy_browser_takeover_strict_decode", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/browser-takeover", bytes.NewReader(takeoverPayload))
		req.Header.Set("Authorization", "Bearer "+b.secret)
		rec := httptest.NewRecorder()
		b.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", rec.Code)
		}
		var legacy struct {
			Takeover *struct {
				ID        string    `json:"id"`
				Origin    string    `json:"origin"`
				Kind      string    `json:"kind"`
				Status    string    `json:"status"`
				ExpiresAt time.Time `json:"expiresAt"`
				TaskID    string    `json:"taskId"`
			} `json:"takeover"`
		}
		dec := json.NewDecoder(bytes.NewReader(rec.Body.Bytes()))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&legacy); err != nil {
			t.Fatalf("legacy /browser-takeover strict decode failed: %v (body=%s)", err, rec.Body.String())
		}
		if legacy.Takeover == nil || legacy.Takeover.ID != h.id {
			t.Fatalf("legacy /browser-takeover = %+v, want id %q", legacy.Takeover, h.id)
		}
	})

	t.Run("legacy_live_viewport_strict_decode", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/live-viewport", bytes.NewReader(viewportPayload))
		req.Header.Set("Authorization", "Bearer "+b.secret)
		rec := httptest.NewRecorder()
		b.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", rec.Code)
		}
		type legacyTakeover struct {
			ID        string    `json:"id"`
			Origin    string    `json:"origin"`
			Kind      string    `json:"kind"`
			Status    string    `json:"status"`
			ExpiresAt time.Time `json:"expiresAt"`
			TaskID    string    `json:"taskId"`
			HasCover  bool      `json:"hasCover"`
		}
		type legacyViewport struct {
			Mode                    string          `json:"mode"`
			SessionID               string          `json:"sessionId"`
			RunID                   string          `json:"runId"`
			TaskID                  string          `json:"taskId"`
			AgentActorID            string          `json:"agentActorId"`
			Source                  string          `json:"source"`
			AppName                 string          `json:"appName"`
			BundleID                string          `json:"bundleId"`
			Summary                 string          `json:"summary"`
			Paused                  bool            `json:"paused"`
			PauseBudgetRemainingSec int             `json:"pauseBudgetRemainingSec"`
			CanPause                bool            `json:"canPause"`
			CanObserveFrame         bool            `json:"canObserveFrame"`
			CanTakeover             bool            `json:"canTakeover"`
			Takeover                *legacyTakeover `json:"takeover"`
		}
		var legacy struct {
			Viewport  *legacyViewport  `json:"viewport"`
			Viewports []legacyViewport `json:"viewports"`
		}
		dec := json.NewDecoder(bytes.NewReader(rec.Body.Bytes()))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&legacy); err != nil {
			t.Fatalf("legacy /live-viewport strict decode failed: %v (body=%s)", err, rec.Body.String())
		}
		if legacy.Viewport == nil || legacy.Viewport.Takeover == nil || !legacy.Viewport.Takeover.HasCover {
			t.Fatalf("legacy /live-viewport missing expected takeover/hasCover: %+v", legacy.Viewport)
		}
	})

	t.Run("optin_includes_hasCover_and_desktop_fields", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/browser-takeover", bytes.NewReader(takeoverPayload))
		req.Header.Set("Authorization", "Bearer "+b.secret)
		req.Header.Set("X-Takeover-Has-Cover", "1")
		req.Header.Set("X-Takeover-Desktop-Fields", "1")
		rec := httptest.NewRecorder()
		b.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", rec.Code)
		}
		var body struct {
			Takeover map[string]any `json:"takeover"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if body.Takeover["hasCover"] != true ||
			body.Takeover["source"] != liveViewportSourceDesktopWindow ||
			body.Takeover["appName"] != "Calculator" ||
			body.Takeover["bundleId"] != "com.apple.calculator" ||
			body.Takeover["allowBlindKeyboard"] != true ||
			body.Takeover["desktopBusy"] != true {
			t.Fatalf("opted-in /browser-takeover missing desktop fields: %#v", body.Takeover)
		}

		vReq := httptest.NewRequest(http.MethodPost, "/live-viewport", bytes.NewReader(viewportPayload))
		vReq.Header.Set("Authorization", "Bearer "+b.secret)
		vReq.Header.Set("X-Takeover-Desktop-Fields", "1")
		vRec := httptest.NewRecorder()
		b.ServeHTTP(vRec, vReq)
		if vRec.Code != http.StatusOK {
			t.Fatalf("live-viewport status = %d, want 200", vRec.Code)
		}
		var vBody liveViewportResponse
		if err := json.Unmarshal(vRec.Body.Bytes(), &vBody); err != nil {
			t.Fatal(err)
		}
		if vBody.Viewport == nil || !vBody.Viewport.AllowBlindKeyboard || !vBody.Viewport.DesktopBusy ||
			vBody.Viewport.Takeover == nil || vBody.Viewport.Takeover.Source != liveViewportSourceDesktopWindow ||
			vBody.Viewport.Takeover.AppName != "Calculator" || vBody.Viewport.Takeover.BundleID != "com.apple.calculator" ||
			!vBody.Viewport.Takeover.AllowBlindKeyboard || !vBody.Viewport.Takeover.DesktopBusy {
			t.Fatalf("opted-in /live-viewport missing desktop fields: %+v", vBody.Viewport)
		}
	})

	t.Run("frame_inputBlocked_requires_optin_header", func(t *testing.T) {
		b.mu.Lock()
		h.page = &blockedFrameFixture{handoffFixture: handoffFixture{focus: "ed1"}, blocked: "window_not_front"}
		b.mu.Unlock()
		claimPayload, _ := json.Marshal(takeoverRequest{
			PhoneID: "phone_1", SessionID: "sess_1", RoomID: "room_1", ID: h.id, Runs: []takeoverRun{run},
			Command: &takeoverCommand{Action: "claim"},
		})
		claimReq := httptest.NewRequest(http.MethodPost, "/browser-takeover", bytes.NewReader(claimPayload))
		claimReq.Header.Set("Authorization", "Bearer "+b.secret)
		claimRec := httptest.NewRecorder()
		b.ServeHTTP(claimRec, claimReq)
		if claimRec.Code != http.StatusOK {
			t.Fatalf("claim status = %d, want 200", claimRec.Code)
		}
		var claimed struct {
			Lease string `json:"lease"`
		}
		if err := json.Unmarshal(claimRec.Body.Bytes(), &claimed); err != nil {
			t.Fatal(err)
		}

		framePayload, _ := json.Marshal(takeoverRequest{
			PhoneID: "phone_1", SessionID: "sess_1", RoomID: "room_1", ID: h.id, Runs: []takeoverRun{run},
			Command: &takeoverCommand{Action: "frame", Lease: claimed.Lease},
		})
		// Legacy caller without X-Takeover-Desktop-Fields must omit inputBlocked.
		legacyReq := httptest.NewRequest(http.MethodPost, "/browser-takeover", bytes.NewReader(framePayload))
		legacyReq.Header.Set("Authorization", "Bearer "+b.secret)
		legacyRec := httptest.NewRecorder()
		b.ServeHTTP(legacyRec, legacyReq)
		if legacyRec.Code != http.StatusOK {
			t.Fatalf("legacy frame status = %d, want 200", legacyRec.Code)
		}
		var legacyFrame struct {
			Image   string `json:"image"`
			Width   int    `json:"width"`
			Height  int    `json:"height"`
			Version uint64 `json:"version"`
			Focus   string `json:"focus"`
		}
		dec := json.NewDecoder(bytes.NewReader(legacyRec.Body.Bytes()))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&legacyFrame); err != nil {
			t.Fatalf("legacy frame strict decode failed: %v (body=%s)", err, legacyRec.Body.String())
		}

		// Opted-in caller receives inputBlocked.
		optReq := httptest.NewRequest(http.MethodPost, "/browser-takeover", bytes.NewReader(framePayload))
		optReq.Header.Set("Authorization", "Bearer "+b.secret)
		optReq.Header.Set("X-Takeover-Desktop-Fields", "1")
		optRec := httptest.NewRecorder()
		b.ServeHTTP(optRec, optReq)
		if optRec.Code != http.StatusOK {
			t.Fatalf("opt-in frame status = %d, want 200", optRec.Code)
		}
		var optFrame takeoverFrame
		if err := json.Unmarshal(optRec.Body.Bytes(), &optFrame); err != nil {
			t.Fatal(err)
		}
		if optFrame.InputBlocked != "window_not_front" {
			t.Fatalf("opted-in frame inputBlocked = %q, want window_not_front", optFrame.InputBlocked)
		}
	})
}

type blockedFrameFixture struct {
	handoffFixture
	blocked string
}

func (f *blockedFrameFixture) frame(ctx context.Context) (takeoverFrame, error) {
	fr, err := f.handoffFixture.frame(ctx)
	fr.InputBlocked = f.blocked
	return fr, err
}

type continuousKeyFixture struct {
	handoffFixture
	mu        sync.Mutex
	keepReady bool
	nextFocus string
	texts     []string
}

func (f *continuousKeyFixture) keyInputKeepFocus(_ context.Context, action, text string) (string, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.writes++
	f.texts = append(f.texts, action+":"+text)
	return f.nextFocus, f.keepReady, nil
}

func TestTakeoverContinuousKeyboardAdvancesVersionAndPreventsReplay(t *testing.T) {
	b, _, r := testHandoff(t)
	page := &continuousKeyFixture{
		handoffFixture: handoffFixture{focus: "ed1"},
		keepReady:      true,
		nextFocus:      "ed1",
	}
	b.current.page = page

	if _, code := b.handle(t.Context(), r); code != 200 {
		t.Fatalf("claim failed: %d", code)
	}
	lease := b.current.lease
	r.Command = &takeoverCommand{Lease: lease, Action: "frame"}
	reply, code := b.handle(t.Context(), r)
	frame, ok := reply.(takeoverFrame)
	if code != 200 || !ok || frame.Version != 1 || frame.Focus != "ed1" {
		t.Fatalf("unexpected initial frame: code=%d reply=%#v", code, reply)
	}

	// First text advances version to 2 and keeps the handoff ready on the same focus.
	r.Command = &takeoverCommand{Lease: lease, Action: "text", Text: "138", Version: 1}
	reply, code = b.handle(t.Context(), r)
	inRes, ok := reply.(takeoverInputResult)
	if code != 200 || !ok || inRes.Version != 2 || inRes.Focus != "ed1" {
		t.Fatalf("first text reply: code=%d reply=%#v", code, reply)
	}

	// Replaying version 1 must still be rejected with 409.
	if _, code = b.handle(t.Context(), r); code != 409 {
		t.Fatalf("replayed text version 1: got %d, want 409", code)
	}

	// Consecutive text using version 2 succeeds immediately without a frame poll.
	r.Command = &takeoverCommand{Lease: lease, Action: "text", Text: "985", Version: 2}
	reply, code = b.handle(t.Context(), r)
	inRes, ok = reply.(takeoverInputResult)
	if code != 200 || !ok || inRes.Version != 3 || inRes.Focus != "ed1" {
		t.Fatalf("second text reply: code=%d reply=%#v", code, reply)
	}

	// Pointer gestures (tap/drag/scroll) must still require a fresh frame even
	// while continuous keyboard typing is active on version 3.
	tapX, tapY := 0.5, 0.5
	r.Command = &takeoverCommand{Lease: lease, Action: "tap", Version: 3, X: &tapX, Y: &tapY}
	if _, code = b.handle(t.Context(), r); code != 409 {
		t.Fatalf("tap during keyboard-only ready state got %d, want 409", code)
	}

	// When a keystroke blurs focus (keepReady=false), ready resets to false.
	page.mu.Lock()
	page.keepReady = false
	page.nextFocus = ""
	page.mu.Unlock()
	r.Command = &takeoverCommand{Lease: lease, Action: "enter", Version: 3}
	reply, code = b.handle(t.Context(), r)
	if code != 200 {
		t.Fatalf("enter reply: code=%d reply=%#v", code, reply)
	}
	if _, isInputRes := reply.(takeoverInputResult); isInputRes {
		t.Fatalf("blurring enter must not return a continuation version: %#v", reply)
	}
	r.Command = &takeoverCommand{Lease: lease, Action: "text", Text: "after", Version: 3}
	if _, code = b.handle(t.Context(), r); code != 409 {
		t.Fatalf("text after focus blur got %d, want 409", code)
	}

	// Coordinate tap still clears ready and requires a fresh frame.
	page.mu.Lock()
	page.keepReady = true
	page.nextFocus = "ed1"
	page.mu.Unlock()
	r.Command = &takeoverCommand{Lease: lease, Action: "frame"}
	reply, code = b.handle(t.Context(), r)
	frame, ok = reply.(takeoverFrame)
	if code != 200 || !ok {
		t.Fatalf("frame before tap failed: %d", code)
	}
	x, y := 0.5, 0.5
	r.Command = &takeoverCommand{Lease: lease, Action: "tap", Version: frame.Version, X: &x, Y: &y}
	if _, code = b.handle(t.Context(), r); code != 200 {
		t.Fatalf("tap failed: %d", code)
	}
	if _, code = b.handle(t.Context(), r); code != 409 {
		t.Fatalf("second tap without frame got %d, want 409", code)
	}
}

type blockingFramePage struct {
	mu           sync.Mutex
	image        []byte
	focus        string
	frameStart   chan struct{}
	frameUnblock chan struct{}
	taps         int
}

func (p *blockingFramePage) frame(ctx context.Context) (takeoverFrame, error) {
	p.mu.Lock()
	start := p.frameStart
	unblock := p.frameUnblock
	p.mu.Unlock()
	if start != nil {
		close(start)
	}
	if unblock != nil {
		select {
		case <-unblock:
		case <-ctx.Done():
			return takeoverFrame{}, errTakeoverPageLost
		}
	}
	p.mu.Lock()
	img := append([]byte(nil), p.image...)
	focus := p.focus
	p.mu.Unlock()
	return takeoverFrame{Image: img, Width: 800, Height: 600, Focus: focus}, nil
}

func (p *blockingFramePage) input(context.Context, string, float64, float64, float64, float64, string) error {
	p.mu.Lock()
	p.taps++
	p.mu.Unlock()
	return nil
}

func (p *blockingFramePage) validate(context.Context) error { return nil }

func TestTakeoverSlowFrameDoesNotBlockBridgeAndPreservesSameImageTap(t *testing.T) {
	b, _, r := testHandoff(t)
	opCtx, opCancel := context.WithCancel(t.Context())
	defer opCancel()
	b.current.opCtx = opCtx
	b.current.opCancel = opCancel
	b.current.coverJPEG = []byte("cover")
	b.current.coverWidth = 100
	b.current.coverHeight = 80
	page := &blockingFramePage{image: []byte("img-v1"), focus: "f1"}
	b.current.page = page

	if _, code := b.handle(t.Context(), r); code != 200 {
		t.Fatalf("claim failed: %d", code)
	}
	lease := b.current.lease

	// Initial frame establishes version 1.
	frameReq := r
	frameReq.Command = &takeoverCommand{Lease: lease, Action: "frame"}
	reply, code := b.handle(t.Context(), frameReq)
	firstFrame := reply.(takeoverFrame)
	if code != 200 || firstFrame.Version != 1 {
		t.Fatalf("initial frame: code=%d version=%d", code, firstFrame.Version)
	}

	// Start a slow periodic frame that returns the exact same image.
	page.mu.Lock()
	page.frameStart = make(chan struct{})
	page.frameUnblock = make(chan struct{})
	page.mu.Unlock()

	frameDone := make(chan int, 1)
	go func() {
		_, c := b.handle(t.Context(), frameReq)
		frameDone <- c
	}()
	<-page.frameStart

	// While frame is blocked in CDP I/O, bridge metadata queries must NOT block.
	pollDone := make(chan int, 1)
	go func() {
		statusReq := r
		statusReq.Command = nil
		_, c := b.handle(t.Context(), statusReq)
		pollDone <- c
	}()
	select {
	case c := <-pollDone:
		if c != 200 {
			t.Fatalf("status poll during slow frame: %d", c)
		}
	case <-time.After(time.Second):
		t.Fatal("status poll blocked behind slow frame screenshot")
	}

	// A concurrent tap on version 1 waits on h.opMu and succeeds once the
	// identical frame completes.
	x, y := 0.5, 0.5
	tapReq := r
	tapReq.Command = &takeoverCommand{Lease: lease, Action: "tap", Version: 1, X: &x, Y: &y}
	tapWaiting := make(chan struct{})
	b.mu.Lock()
	b.testBeforeOpLock = func() {
		select {
		case <-tapWaiting:
		default:
			close(tapWaiting)
		}
	}
	b.mu.Unlock()
	tapDone := make(chan int, 1)
	go func() {
		_, c := b.handle(t.Context(), tapReq)
		tapDone <- c
	}()
	<-tapWaiting
	b.mu.Lock()
	b.testBeforeOpLock = nil
	b.mu.Unlock()
	close(page.frameUnblock)
	if c := <-frameDone; c != 200 {
		t.Fatalf("slow identical frame: %d", c)
	}
	if c := <-tapDone; c != 200 {
		t.Fatalf("tap during identical frame got %d, want 200", c)
	}

	// Re-arm on version 1 (wait: after tap, pull frame -> version 2), then start
	// a slow frame returning a CHANGED image: tap on stale version must get 409.
	page.mu.Lock()
	page.frameStart = nil
	page.frameUnblock = nil
	page.mu.Unlock()
	reply, code = b.handle(t.Context(), frameReq)
	v2 := reply.(takeoverFrame).Version
	if code != 200 {
		t.Fatalf("frame after tap failed: %d", code)
	}

	page.mu.Lock()
	page.image = []byte("img-v2-changed")
	page.frameStart = make(chan struct{})
	page.frameUnblock = make(chan struct{})
	page.mu.Unlock()
	go func() {
		_, c := b.handle(t.Context(), frameReq)
		frameDone <- c
	}()
	<-page.frameStart
	tapWaiting2 := make(chan struct{})
	b.mu.Lock()
	b.testBeforeOpLock = func() {
		select {
		case <-tapWaiting2:
		default:
			close(tapWaiting2)
		}
	}
	b.mu.Unlock()
	tapReq.Command = &takeoverCommand{Lease: lease, Action: "tap", Version: v2, X: &x, Y: &y}
	go func() {
		_, c := b.handle(t.Context(), tapReq)
		tapDone <- c
	}()
	<-tapWaiting2
	b.mu.Lock()
	b.testBeforeOpLock = nil
	b.mu.Unlock()
	close(page.frameUnblock)
	if c := <-frameDone; c != 200 {
		t.Fatalf("changed frame failed: %d", c)
	}
	if c := <-tapDone; c != 409 {
		t.Fatalf("tap during changed frame got %d, want 409", c)
	}

	// Revoke during a blocked frame must return immediately and cancel the frame.
	page.mu.Lock()
	page.frameStart = make(chan struct{})
	page.frameUnblock = make(chan struct{})
	page.mu.Unlock()
	go func() {
		_, c := b.handle(t.Context(), frameReq)
		frameDone <- c
	}()
	<-page.frameStart
	revokeDone := make(chan struct{})
	go func() {
		b.revoke()
		close(revokeDone)
	}()
	select {
	case <-revokeDone:
	case <-time.After(time.Second):
		t.Fatal("revoke blocked behind slow frame")
	}
	if c := <-frameDone; c != 410 {
		t.Fatalf("revoked frame got %d, want 410", c)
	}
	b.mu.Lock()
	status := b.current.status
	b.mu.Unlock()
	if status != "cancelled" {
		t.Fatalf("status after revoke = %q, want cancelled", status)
	}
}

func TestTakeoverBridgeReturns409OnSameSizeLayoutShift(t *testing.T) {
	jpegB64 := makeTestTakeoverJPEG(t)
	var mu sync.Mutex
	layoutShifted := false
	mouseCalls := 0

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		socket, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer socket.Close()
		for {
			var command struct {
				ID                uint64
				Method, SessionID string
				Params            json.RawMessage
			}
			if socket.ReadJSON(&command) != nil {
				return
			}
			var result any
			switch command.Method {
			case "Target.getTargets":
				result = map[string]any{"targetInfos": []any{map[string]any{"type": "page", "targetId": "tab", "url": "https://app.example", "attached": true}}}
			case "Page.getFrameTree":
				result = map[string]any{"frameTree": map[string]any{"frame": map[string]string{"id": "tab", "loaderId": "doc1", "url": "https://app.example", "securityOrigin": "https://app.example"}}}
			case "Page.getLayoutMetrics":
				result = map[string]any{
					"cssVisualViewport": map[string]any{"clientWidth": 600, "clientHeight": 400, "scale": 1},
					"cssContentSize":    map[string]any{"width": 600, "height": 800},
				}
			case "Page.createIsolatedWorld":
				result = map[string]any{"executionContextId": 7}
			case "Page.captureScreenshot":
				result = map[string]any{"data": jpegB64}
			case "Runtime.evaluate":
				var params struct{ Expression string }
				_ = json.Unmarshal(command.Params, &params)
				val := 1.0
				mu.Lock()
				shifted := layoutShifted
				mu.Unlock()
				if strings.Contains(params.Expression, "linger-editor") {
					val = 0
				} else if strings.Contains(params.Expression, "state.rects.get") && shifted {
					val = 0
				}
				result = map[string]any{"result": map[string]any{"type": "number", "value": val}}
			case "Input.dispatchMouseEvent":
				mu.Lock()
				mouseCalls++
				mu.Unlock()
				result = map[string]any{}
			case "Emulation.clearDeviceMetricsOverride", "Emulation.setFocusEmulationEnabled":
				result = map[string]any{}
			default:
				t.Errorf("unexpected CDP method %s", command.Method)
				return
			}
			if socket.WriteJSON(map[string]any{"id": command.ID, "sessionId": command.SessionID, "result": result}) != nil {
				return
			}
		}
	}))
	defer server.Close()

	ws, _, err := websocket.DefaultDialer.DialContext(t.Context(), "ws"+strings.TrimPrefix(server.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	page := &takeoverPage{origin: "https://app.example", targetID: "tab", sessionID: "session", ws: ws, viewportWidth: 600}
	defer page.close()

	b, _, r := testHandoff(t)
	b.current.page = page

	claimRes, code := b.handle(t.Context(), r)
	if code != 200 {
		t.Fatalf("claim failed: %d", code)
	}
	lease := claimRes.(map[string]string)["lease"]

	r.Command = &takeoverCommand{Lease: lease, Action: "frame"}
	frameRes, code := b.handle(t.Context(), r)
	if code != 200 {
		t.Fatalf("initial frame failed: %d", code)
	}
	v1 := frameRes.(takeoverFrame).Version

	// Simulate same-size element displacement / fixed overlay before tap: bridge must return 409 without dispatching mouse input.
	mu.Lock()
	layoutShifted = true
	mu.Unlock()
	x, y := 0.5, 0.5
	r.Command = &takeoverCommand{Lease: lease, Action: "tap", Version: v1, X: &x, Y: &y}
	if _, code = b.handle(t.Context(), r); code != 409 {
		t.Fatalf("tap after same-size layout shift got HTTP %d, want 409", code)
	}
	mu.Lock()
	gotMouse := mouseCalls
	mu.Unlock()
	if gotMouse != 0 {
		t.Fatalf("expected 0 mouse events on 409, got %d", gotMouse)
	}

	// Fetching a fresh frame re-arms layout and allows the subsequent tap.
	mu.Lock()
	layoutShifted = false
	mu.Unlock()
	r.Command = &takeoverCommand{Lease: lease, Action: "frame"}
	frameRes, code = b.handle(t.Context(), r)
	if code != 200 {
		t.Fatalf("refresh frame failed: %d", code)
	}
	v2 := frameRes.(takeoverFrame).Version
	r.Command = &takeoverCommand{Lease: lease, Action: "tap", Version: v2, X: &x, Y: &y}
	if _, code = b.handle(t.Context(), r); code != 200 {
		t.Fatalf("tap after fresh frame got HTTP %d, want 200", code)
	}
	mu.Lock()
	gotMouse = mouseCalls
	mu.Unlock()
	if gotMouse != 2 {
		t.Fatalf("expected mousePressed + mouseReleased (2 calls), got %d", gotMouse)
	}
}

type failingRestoreHandoffPage struct {
	fakeHandoffPage
}

func (f *failingRestoreHandoffPage) restoreViewport(context.Context) error {
	return errors.New("viewport restore failed")
}

func TestExpiredInactiveHandoffFinishesExpiredNotLostOrPending(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		drive func(b *takeoverBridge, h *handoff)
	}{
		{
			name: "releaseInactiveWithOpLock",
			drive: func(b *takeoverBridge, h *handoff) {
				h.opMu.Lock()
				b.releaseInactiveWithOpLock(h)
				h.opMu.Unlock()
			},
		},
		{
			name: "lifecycleSnapshot",
			drive: func(b *takeoverBridge, _ *handoff) {
				snap := b.lifecycleSnapshot(0, false)
				if snap.Active != nil {
					t.Errorf("expired handoff still reported active: %+v", snap.Active)
				}
			},
		},
		{
			name: "decisionStatus",
			drive: func(b *takeoverBridge, h *handoff) {
				w := postBridge(b, "/browser-takeover/decision-status", takeoverDecisionStatusRequest{
					ID: h.id, RunID: h.run.RunID,
				}, true)
				if w.Code != http.StatusGone || !strings.Contains(w.Body.String(), `"expired"`) {
					t.Errorf("decision-status = (%d, %q), want 410 expired", w.Code, w.Body.String())
				}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			b := &takeoverBridge{secret: strings.Repeat("s", 32)}
			pendingCh := make(chan struct{})
			b.pending = pendingCh
			h := &handoff{
				ctx:       t.Context(),
				run:       takeoverRun{RunID: "run_exp", ContextKey: "ctx_1", TenantID: "t1", OwnerActorID: "u1", ComputerID: "c1", AgentID: "a1"},
				id:        "to_exp_" + tc.name,
				origin:    "https://example.com",
				kind:      "login_required",
				status:    "controlled",
				lease:     "lease_1",
				last:      time.Now().Add(-phoneConnectionLimit - time.Second),
				lastInput: time.Now().Add(-phoneIdleLimit - time.Second),
				expires:   time.Now().Add(-time.Second),
				done:      make(chan struct{}),
				page:      &failingRestoreHandoffPage{},
			}
			b.current = h

			tc.drive(b, h)

			b.mu.Lock()
			gotStatus := h.status
			ev, hasEnded := b.findEndedLocked(h.id)
			b.mu.Unlock()
			if gotStatus != "expired" || !hasEnded || ev.Status != "expired" {
				t.Fatalf("status=%q ended=(%v,%+v), want expired", gotStatus, hasEnded, ev)
			}
			select {
			case <-pendingCh:
				t.Fatal("expired handoff unexpectedly fired notifyPending")
			default:
			}
		})
	}
}

type blockingRestorePage struct {
	handoffFixture
	entered    chan struct{}
	release    chan struct{}
	restoreErr error
}

func (p *blockingRestorePage) setPhoneViewport(context.Context) error { return nil }

func (p *blockingRestorePage) restoreViewport(ctx context.Context) error {
	close(p.entered)
	select {
	case <-p.release:
		return p.restoreErr
	case <-ctx.Done():
		return ctx.Err()
	}
}

func TestExpiryCrossingDuringRestoreViewportAndOpMuWait(t *testing.T) {
	t.Run("restoreViewport_crosses_expires", func(t *testing.T) {
		for _, retErr := range []error{nil, errors.New("restore failed")} {
			name := "ok"
			if retErr != nil {
				name = "err"
			}
			t.Run(name, func(t *testing.T) {
				b := &takeoverBridge{secret: strings.Repeat("s", 32)}
				pendingCh := make(chan struct{})
				b.pending = pendingCh
				page := &blockingRestorePage{
					entered:    make(chan struct{}),
					release:    make(chan struct{}),
					restoreErr: retErr,
				}
				h := &handoff{
					ctx:       t.Context(),
					run:       takeoverRun{RunID: "run_cross_" + name, ContextKey: "ctx_1", TenantID: "t1", OwnerActorID: "u1", ComputerID: "c1", AgentID: "a1"},
					id:        "to_cross_" + name,
					origin:    "https://example.com",
					kind:      "login_required",
					status:    "controlled",
					lease:     "lease_1",
					last:      time.Now().Add(-phoneConnectionLimit - time.Second),
					lastInput: time.Now().Add(-phoneIdleLimit - time.Second),
					expires:   time.Now().Add(40 * time.Millisecond),
					done:      make(chan struct{}),
					page:      page,
				}
				b.current = h

				done := make(chan struct{})
				go func() {
					defer close(done)
					h.opMu.Lock()
					b.releaseInactiveWithOpLock(h)
					h.opMu.Unlock()
				}()

				<-page.entered
				time.Sleep(60 * time.Millisecond)
				close(page.release)
				<-done

				b.mu.Lock()
				gotStatus := h.status
				ev, hasEnded := b.findEndedLocked(h.id)
				b.mu.Unlock()
				if gotStatus != "expired" || !hasEnded || ev.Status != "expired" {
					t.Fatalf("status=%q ended=(%v,%+v), want expired", gotStatus, hasEnded, ev)
				}
				select {
				case <-pendingCh:
					t.Fatal("expired handoff unexpectedly fired notifyPending")
				default:
				}
			})
		}
	})

	t.Run("decisionStatus_waits_on_opMu_across_expires", func(t *testing.T) {
		reachedOpLock := make(chan struct{})
		b := &takeoverBridge{
			secret: strings.Repeat("s", 32),
			testBeforeOpLock: func() {
				close(reachedOpLock)
			},
		}
		var validateCalled atomic.Bool
		h := &handoff{
			ctx:            t.Context(),
			run:            takeoverRun{RunID: "run_opmu_exp", ContextKey: "ctx_1", TenantID: "t1", OwnerActorID: "u1", ComputerID: "c1", AgentID: "a1"},
			id:             "to_opmu_exp",
			origin:         "https://example.com",
			kind:           "login_required",
			status:         "pending",
			expires:        time.Now().Add(150 * time.Millisecond),
			done:           make(chan struct{}),
			nonInteractive: true,
			validateFn: func(ctx context.Context) error {
				validateCalled.Store(true)
				return ctx.Err()
			},
		}
		b.current = h

		// Hold h.opMu until serveDecisionStatus confirms it passed the pre-opMu
		// expiry check and reached h.opMu.Lock(), then wait past h.expires.
		h.opMu.Lock()
		respCh := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			respCh <- postBridge(b, "/browser-takeover/decision-status", takeoverDecisionStatusRequest{
				ID: h.id, RunID: h.run.RunID,
			}, true)
		}()
		select {
		case <-reachedOpLock:
		case <-time.After(2 * time.Second):
			h.opMu.Unlock()
			t.Fatal("serveDecisionStatus did not reach h.opMu.Lock() before expiry")
		}
		if rem := time.Until(h.expires); rem > 0 {
			time.Sleep(rem + 25*time.Millisecond)
		}
		h.opMu.Unlock()

		w := <-respCh
		if !validateCalled.Load() {
			t.Fatal("serveDecisionStatus exited before reaching post-opMu path")
		}
		if w.Code != http.StatusGone || !strings.Contains(w.Body.String(), `"expired"`) {
			t.Fatalf("decision-status after opMu crossed expires = (%d, %q), want 410 expired", w.Code, w.Body.String())
		}
	})
}
