package app

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/agentruntimestate"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/config"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/roomagent"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/store"
	"github.com/simplexai-labs/linger/contracts-go/nodeservicesinternal"
	httpapi "github.com/simplexai-labs/linger/contracts-go/teamhubpublic"
)

type fakeSystemTelemetryGateway struct {
	roomagent.LocalComputerManagement
	snapshotFn func(ctx context.Context, target roomagent.SystemTelemetryTarget) (nodeservicesinternal.SystemTelemetryEnvelope, error)
	streamFn   func(ctx context.Context, target roomagent.SystemTelemetryTarget) (*http.Response, error)
}

func (f *fakeSystemTelemetryGateway) GetLocalComputerSystemTelemetry(ctx context.Context, target roomagent.SystemTelemetryTarget) (nodeservicesinternal.SystemTelemetryEnvelope, error) {
	return f.snapshotFn(ctx, target)
}

func (f *fakeSystemTelemetryGateway) StreamLocalComputerSystemTelemetry(ctx context.Context, target roomagent.SystemTelemetryTarget) (*http.Response, error) {
	return f.streamFn(ctx, target)
}

type syncResponseRecorder struct {
	mu  sync.Mutex
	rec *httptest.ResponseRecorder
}

func newSyncResponseRecorder() *syncResponseRecorder {
	return &syncResponseRecorder{rec: httptest.NewRecorder()}
}

func (s *syncResponseRecorder) Header() http.Header {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.rec.Header()
}

func (s *syncResponseRecorder) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.rec.Write(p)
}

func (s *syncResponseRecorder) WriteHeader(statusCode int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rec.WriteHeader(statusCode)
}

func (s *syncResponseRecorder) Flush() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rec.Flush()
}

func (s *syncResponseRecorder) BodyString() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.rec.Body.String()
}

func testTelemetryContextWithWriter(t *testing.T, w http.ResponseWriter, method, tenantID, computerID, actorID, spaceID string) (*gin.Context, context.CancelFunc) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(w)
	ctx, cancel := context.WithCancel(context.Background())
	req := httptest.NewRequest(method, "/v0/tenants/"+tenantID+"/local-computers/"+computerID+"/system-telemetry", nil).WithContext(ctx)
	c.Request = req
	c.Params = gin.Params{
		{Key: "tenantId", Value: tenantID},
		{Key: "computerId", Value: computerID},
	}
	c.Set("request_id", "telemetry-test")
	c.Set(principalKey, principal{
		Session: store.GetActiveSessionRow{
			ID:            "session_1",
			AccountID:     "account_1",
			HumanTenantID: spaceID,
			HumanActorID:  actorID,
		},
	})
	return c, cancel
}

func testTelemetryContext(t *testing.T, method, tenantID, computerID, actorID, spaceID string) (*gin.Context, *httptest.ResponseRecorder, context.CancelFunc) {
	t.Helper()
	recorder := httptest.NewRecorder()
	c, cancel := testTelemetryContextWithWriter(t, recorder, method, tenantID, computerID, actorID, spaceID)
	return c, recorder, cancel
}

func TestAuthorizeSystemTelemetryEnforcesTenantOwnershipAndOnlineStatus(t *testing.T) {
	now := time.Now().UTC()
	fresh := now.Add(-10 * time.Second)
	stale := now.Add(-5 * time.Minute)
	gateway := &fakeSystemTelemetryGateway{}
	a := &App{
		logger:         slog.New(slog.NewTextHandler(io.Discard, nil)),
		localComputers: gateway,
	}

	onlineComputer := agentruntimestate.LocalComputer{
		ComputerID:  "computer_1",
		DisplayName: "Studio",
		Status:      "online",
		LastSeenAt:  &fresh,
		Owner:       agentruntimestate.LocalComputerOwner{TenantID: "tenant_1", OwnerActorID: "actor_owner"},
	}

	cases := []struct {
		name       string
		tenantID   string
		actorID    string
		spaceID    string
		computer   agentruntimestate.LocalComputer
		lookupErr  error
		wantOK     bool
		wantStatus int
		wantCode   string
	}{
		{
			name:     "owner of online computer succeeds",
			tenantID: "tenant_1", actorID: "actor_owner", spaceID: "tenant_1",
			computer: onlineComputer, wantOK: true,
		},
		{
			name:     "non-owner tenant member is forbidden",
			tenantID: "tenant_1", actorID: "actor_other", spaceID: "tenant_1",
			computer: onlineComputer, wantOK: false, wantStatus: http.StatusForbidden, wantCode: "SYSTEM_TELEMETRY_FORBIDDEN",
		},
		{
			name:     "cross-tenant computer is not found",
			tenantID: "tenant_2", actorID: "actor_owner", spaceID: "tenant_2",
			computer: onlineComputer, wantOK: false, wantStatus: http.StatusNotFound, wantCode: "LOCAL_COMPUTER_NOT_FOUND",
		},
		{
			name:     "viewer outside tenant space gets 404",
			tenantID: "tenant_1", actorID: "actor_owner", spaceID: "tenant_other",
			computer: onlineComputer, wantOK: false, wantStatus: http.StatusNotFound, wantCode: "NOT_FOUND",
		},
		{
			name:     "offline computer returns LOCAL_COMPUTER_OFFLINE",
			tenantID: "tenant_1", actorID: "actor_owner", spaceID: "tenant_1",
			computer: agentruntimestate.LocalComputer{
				ComputerID: "computer_1", DisplayName: "Studio", Status: "online", LastSeenAt: &stale,
				Owner: agentruntimestate.LocalComputerOwner{TenantID: "tenant_1", OwnerActorID: "actor_owner"},
			},
			wantOK: false, wantStatus: http.StatusServiceUnavailable, wantCode: "LOCAL_COMPUTER_OFFLINE",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, rec, cancel := testTelemetryContext(t, http.MethodGet, tc.tenantID, "computer_1", tc.actorID, tc.spaceID)
			defer cancel()
			_, _, ok := a.authorizeSystemTelemetryWithLookup(c, func(context.Context, string) (agentruntimestate.LocalComputer, error) {
				return tc.computer, tc.lookupErr
			})
			if ok != tc.wantOK {
				t.Fatalf("ok = %v, want %v (status=%d body=%s)", ok, tc.wantOK, rec.Code, rec.Body.String())
			}
			if !tc.wantOK {
				if rec.Code != tc.wantStatus {
					t.Fatalf("status = %d, want %d (body=%s)", rec.Code, tc.wantStatus, rec.Body.String())
				}
				if !strings.Contains(rec.Body.String(), `"`+tc.wantCode+`"`) {
					t.Fatalf("body = %s, want error code %q", rec.Body.String(), tc.wantCode)
				}
			}
		})
	}
}

func TestServeSystemTelemetrySnapshotAndUnsupportedError(t *testing.T) {
	now := time.Now().UTC()
	fresh := now.Add(-5 * time.Second)
	computer := agentruntimestate.LocalComputer{
		ComputerID: "computer_1", DisplayName: "Studio", Status: "online", LastSeenAt: &fresh,
		Owner: agentruntimestate.LocalComputerOwner{TenantID: "tenant_1", OwnerActorID: "actor_owner"},
	}

	inFlight := 2
	gw := &fakeSystemTelemetryGateway{
		snapshotFn: func(_ context.Context, target roomagent.SystemTelemetryTarget) (nodeservicesinternal.SystemTelemetryEnvelope, error) {
			if target.ComputerID != "computer_1" || target.OwnerActorID != "actor_owner" {
				t.Fatalf("unexpected target: %+v", target)
			}
			return nodeservicesinternal.SystemTelemetryEnvelope{
				ComputerId: "computer_1",
				Revision:   4,
				ObservedAt: now,
				Snapshot: nodeservicesinternal.SystemTelemetrySnapshot{
					Schema:      "localmodels.stack-view/v1",
					GeneratedAt: now.Format(time.RFC3339),
					Source:      nodeservicesinternal.SystemTelemetrySourceLive,
					InFlight:    &inFlight,
				},
			}, nil
		},
	}
	a := &App{logger: slog.New(slog.NewTextHandler(io.Discard, nil)), localComputers: gw}
	c, rec, cancel := testTelemetryContext(t, http.MethodGet, "tenant_1", "computer_1", "actor_owner", "tenant_1")
	defer cancel()

	a.serveSystemTelemetrySnapshot(c, computer, gw)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var view httpapi.SystemTelemetryView
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatalf("decode view: %v", err)
	}
	if !view.ViewerIsOwner || view.Computer.Status != httpapi.SystemTelemetryComputerOnline || view.Revision != 4 || view.Snapshot.InFlight == nil || *view.Snapshot.InFlight != 2 {
		t.Fatalf("unexpected view: %+v", view)
	}

	// Unsupported daemon returns 409 SYSTEM_TELEMETRY_UNSUPPORTED.
	gwUnsupported := &fakeSystemTelemetryGateway{
		snapshotFn: func(context.Context, roomagent.SystemTelemetryTarget) (nodeservicesinternal.SystemTelemetryEnvelope, error) {
			return nodeservicesinternal.SystemTelemetryEnvelope{}, roomagent.ErrSystemTelemetryUnsupported
		},
	}
	c2, rec2, cancel2 := testTelemetryContext(t, http.MethodGet, "tenant_1", "computer_1", "actor_owner", "tenant_1")
	defer cancel2()
	a.serveSystemTelemetrySnapshot(c2, computer, gwUnsupported)
	if rec2.Code != http.StatusConflict || !strings.Contains(rec2.Body.String(), `"SYSTEM_TELEMETRY_UNSUPPORTED"`) {
		t.Fatalf("expected 409 SYSTEM_TELEMETRY_UNSUPPORTED, got %d %s", rec2.Code, rec2.Body.String())
	}
}

func TestServeSystemTelemetryStreamHeadersProjectionAndClientDisconnect(t *testing.T) {
	now := time.Now().UTC()
	fresh := now.Add(-5 * time.Second)
	computer := agentruntimestate.LocalComputer{
		ComputerID: "computer_1", DisplayName: "Studio", Status: "online", LastSeenAt: &fresh,
		Owner: agentruntimestate.LocalComputerOwner{TenantID: "tenant_1", OwnerActorID: "actor_owner"},
	}

	pr, pw := io.Pipe()
	upstreamCanceled := make(chan struct{})
	gw := &fakeSystemTelemetryGateway{
		streamFn: func(ctx context.Context, _ roomagent.SystemTelemetryTarget) (*http.Response, error) {
			go func() {
				<-ctx.Done()
				close(upstreamCanceled)
				_ = pr.Close()
			}()
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
				Body:       pr,
			}, nil
		},
	}

	a := &App{
		cfg:            config.Config{SSEHeartbeatInterval: 15 * time.Second},
		logger:         slog.New(slog.NewTextHandler(io.Discard, nil)),
		localComputers: gw,
	}
	rec := newSyncResponseRecorder()
	c, cancel := testTelemetryContextWithWriter(t, rec, http.MethodGet, "tenant_1", "computer_1", "actor_owner", "tenant_1")

	done := make(chan struct{})
	go func() {
		defer close(done)
		a.serveSystemTelemetryStream(c, computer, gw)
	}()

	_, _ = io.WriteString(pw, "event: telemetry.snapshot\ndata: {\"computer_id\":\"computer_1\",\"revision\":9,\"observed_at\":\"2026-11-26T10:00:00Z\",\"snapshot\":{\"schema\":\"localmodels.stack-view/v1\",\"generated_at\":\"2026-11-26T10:00:00Z\",\"source\":\"live\",\"in_flight\":3}}\n\n")

	// Wait briefly for frame to be written, then cancel client context.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(rec.BodyString(), "event: telemetry.snapshot") {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("stream handler did not exit promptly after client disconnect")
	}
	select {
	case <-upstreamCanceled:
	case <-time.After(2 * time.Second):
		t.Fatal("upstream stream context was not canceled on client disconnect")
	}

	if got := rec.Header().Get("Content-Type"); got != "text/event-stream" {
		t.Fatalf("Content-Type = %q, want text/event-stream", got)
	}
	if got := rec.Header().Get("X-Accel-Buffering"); got != "no" {
		t.Fatalf("X-Accel-Buffering = %q, want no", got)
	}
	if got := rec.Header().Get("Cache-Control"); !strings.Contains(got, "no-cache") {
		t.Fatalf("Cache-Control = %q, want no-cache", got)
	}
	body := rec.BodyString()
	if !strings.Contains(body, `"viewer_is_owner":true`) || !strings.Contains(body, `"revision":9`) || !strings.Contains(body, `"in_flight":3`) {
		t.Fatalf("unexpected SSE body: %s", body)
	}
}

func TestServeSystemTelemetrySnapshotKeepsComputerOnlineUnderClientClockSkew(t *testing.T) {
	cases := []struct {
		name           string
		initialLastAge time.Duration
		observedOffset time.Duration
	}{
		{
			name:           "ahead skewed client clock",
			initialLastAge: 5 * time.Second,
			observedOffset: 2 * time.Second,
		},
		{
			name:           "behind skewed client clock",
			initialLastAge: 2 * time.Minute,
			observedOffset: -2 * time.Minute,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			before := time.Now().UTC()
			initialLastSeen := before.Add(-tc.initialLastAge)
			observedAt := before.Add(tc.observedOffset).Truncate(time.Second)
			computer := agentruntimestate.LocalComputer{
				ComputerID: "computer_1", DisplayName: "Studio", Status: "online", LastSeenAt: &initialLastSeen,
				Owner: agentruntimestate.LocalComputerOwner{TenantID: "tenant_1", OwnerActorID: "actor_owner"},
			}
			gw := &fakeSystemTelemetryGateway{
				snapshotFn: func(_ context.Context, _ roomagent.SystemTelemetryTarget) (nodeservicesinternal.SystemTelemetryEnvelope, error) {
					return nodeservicesinternal.SystemTelemetryEnvelope{
						ComputerId: "computer_1",
						Revision:   7,
						ObservedAt: observedAt,
						Snapshot: nodeservicesinternal.SystemTelemetrySnapshot{
							Schema:      "localmodels.stack-view/v1",
							GeneratedAt: observedAt.Format(time.RFC3339),
							Source:      nodeservicesinternal.SystemTelemetrySourceLive,
						},
					}, nil
				},
			}
			a := &App{logger: slog.New(slog.NewTextHandler(io.Discard, nil)), localComputers: gw}
			c, rec, cancel := testTelemetryContext(t, http.MethodGet, "tenant_1", "computer_1", "actor_owner", "tenant_1")
			defer cancel()

			a.serveSystemTelemetrySnapshot(c, computer, gw)
			after := time.Now().UTC()

			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
			}
			var view httpapi.SystemTelemetryView
			if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
				t.Fatalf("decode view: %v", err)
			}
			if view.Computer.Status != httpapi.SystemTelemetryComputerOnline {
				t.Fatalf("computer.status = %q, want %q", view.Computer.Status, httpapi.SystemTelemetryComputerOnline)
			}
			if !view.ObservedAt.Equal(observedAt) {
				t.Fatalf("observed_at = %v, want %v", view.ObservedAt, observedAt)
			}
			if view.Computer.LastSeenAt == nil || view.Computer.LastSeenAt.Before(before) || view.Computer.LastSeenAt.After(after) {
				t.Fatalf("computer.last_seen_at = %v, want within [%v, %v]", view.Computer.LastSeenAt, before, after)
			}
		})
	}
}

func TestServeSystemTelemetryStreamKeepsComputerOnlineAfterFreshnessWindowAndUnderClockSkew(t *testing.T) {
	cases := []struct {
		name           string
		observedOffset time.Duration
	}{
		{
			name:           "ahead skewed client clock",
			observedOffset: 2 * time.Second,
		},
		{
			name:           "behind skewed client clock",
			observedOffset: -2 * time.Minute,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			before := time.Now().UTC()
			initialLastSeen := before.Add(-2 * time.Minute)
			observedAt := before.Add(tc.observedOffset).Truncate(time.Second)
			computer := agentruntimestate.LocalComputer{
				ComputerID: "computer_1", DisplayName: "Studio", Status: "online", LastSeenAt: &initialLastSeen,
				Owner: agentruntimestate.LocalComputerOwner{TenantID: "tenant_1", OwnerActorID: "actor_owner"},
			}

			pr, pw := io.Pipe()
			gw := &fakeSystemTelemetryGateway{
				streamFn: func(ctx context.Context, _ roomagent.SystemTelemetryTarget) (*http.Response, error) {
					go func() {
						<-ctx.Done()
						_ = pr.Close()
					}()
					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
						Body:       pr,
					}, nil
				},
			}

			a := &App{
				cfg:            config.Config{SSEHeartbeatInterval: 15 * time.Second},
				logger:         slog.New(slog.NewTextHandler(io.Discard, nil)),
				localComputers: gw,
			}
			rec := newSyncResponseRecorder()
			c, cancel := testTelemetryContextWithWriter(t, rec, http.MethodGet, "tenant_1", "computer_1", "actor_owner", "tenant_1")

			done := make(chan struct{})
			go func() {
				defer close(done)
				a.serveSystemTelemetryStream(c, computer, gw)
			}()

			observed := observedAt.Format(time.RFC3339)
			_, _ = io.WriteString(pw, "event: telemetry.snapshot\ndata: {\"computer_id\":\"computer_1\",\"revision\":12,\"observed_at\":\""+observed+"\",\"snapshot\":{\"schema\":\"localmodels.stack-view/v1\",\"generated_at\":\""+observed+"\",\"source\":\"live\",\"in_flight\":1}}\n\n")

			deadline := time.Now().Add(2 * time.Second)
			for time.Now().Before(deadline) {
				if strings.Contains(rec.BodyString(), `"revision":12`) {
					break
				}
				time.Sleep(10 * time.Millisecond)
			}
			after := time.Now().UTC()
			cancel()

			select {
			case <-done:
			case <-time.After(2 * time.Second):
				t.Fatal("stream handler did not exit promptly after client disconnect")
			}

			var dataLine string
			for line := range strings.SplitSeq(rec.BodyString(), "\n") {
				if payload, ok := strings.CutPrefix(line, "data: "); ok {
					dataLine = payload
					break
				}
			}
			if dataLine == "" {
				t.Fatalf("missing SSE data line in body: %s", rec.BodyString())
			}
			var view httpapi.SystemTelemetryView
			if err := json.Unmarshal([]byte(dataLine), &view); err != nil {
				t.Fatalf("decode SSE view: %v", err)
			}
			if view.Computer.Status != httpapi.SystemTelemetryComputerOnline {
				t.Fatalf("computer.status = %q, want %q", view.Computer.Status, httpapi.SystemTelemetryComputerOnline)
			}
			if !view.ObservedAt.Equal(observedAt) {
				t.Fatalf("observed_at = %v, want %v", view.ObservedAt, observedAt)
			}
			if view.Computer.LastSeenAt == nil || view.Computer.LastSeenAt.Before(before) || view.Computer.LastSeenAt.After(after) {
				t.Fatalf("computer.last_seen_at = %v, want within [%v, %v]", view.Computer.LastSeenAt, before, after)
			}
		})
	}
}

func TestProjectSystemTelemetryViewPreservesDirectPiAndV11Fields(t *testing.T) {
	now := time.Now().UTC()
	fresh := now.Add(-5 * time.Second)
	computer := agentruntimestate.LocalComputer{
		ComputerID:  "computer_1",
		DisplayName: "Windows RTX",
		Status:      "online",
		LastSeenAt:  &fresh,
		Owner:       agentruntimestate.LocalComputerOwner{TenantID: "tenant_1", OwnerActorID: "actor_owner"},
	}

	specPct := float32(76.5)
	expertPct := float32(93.2)
	pciePct := float32(11.4)
	cachedTokens := float32(4096)
	maxTokens := float32(32768)
	busySlotsPerDecode := float32(1.5)
	specDrafts := float32(40)
	specDraftTokens := float32(160)
	specAcceptedTokens := float32(122)
	taskID := 99
	libID := "qwen3.8-27b"
	spillBytes := int64(2147483648)
	slots := []nodeservicesinternal.SystemTelemetrySlot{
		{
			Id:     0,
			IdTask: &taskID,
			Busy:   true,
		},
	}
	components := []nodeservicesinternal.SystemTelemetryComponent{
		{
			Id:        "library:qwen3.8-27b",
			LibraryId: &libID,
			LiveSlots: &slots,
			Perf: &nodeservicesinternal.SystemTelemetryPerf{
				SpecDecodeAcceptancePct: &specPct,
				ExpertCacheHitPct:       &expertPct,
				PcieSharePct:            &pciePct,
				Counters: &nodeservicesinternal.SystemTelemetryCounters{
					PromptTokensCached:       &cachedTokens,
					NTokensMax:               &maxTokens,
					NBusySlotsPerDecode:      &busySlotsPerDecode,
					SpecDecodeDrafts:         &specDrafts,
					SpecDecodeDraftTokens:    &specDraftTokens,
					SpecDecodeAcceptedTokens: &specAcceptedTokens,
					SpecDecodeAcceptancePct:  &specPct,
					ExpertCacheHitPct:        &expertPct,
					PcieSharePct:             &pciePct,
				},
			},
		},
	}
	gpus := []nodeservicesinternal.SystemTelemetryGpu{
		{
			Index:                0,
			Name:                 "NVIDIA RTX 4090",
			TotalBytes:           25769803776,
			UsedBytes:            12884901888,
			WddmSharedSpillBytes: &spillBytes,
		},
	}
	gpuLoad := []nodeservicesinternal.SystemTelemetryGpuLoad{
		{
			Index:                0,
			Basis:                nodeservicesinternal.TelemetryBasisLive,
			WddmSharedSpillBytes: &spillBytes,
		},
	}
	envelope := nodeservicesinternal.SystemTelemetryEnvelope{
		ComputerId: "computer_1",
		Revision:   3,
		ObservedAt: now,
		Snapshot: nodeservicesinternal.SystemTelemetrySnapshot{
			Schema:                  "localmodels.stack-view/v1",
			GeneratedAt:             now.Format(time.RFC3339),
			Source:                  nodeservicesinternal.SystemTelemetrySourceLive,
			Gateway:                 nil,
			Components:              &components,
			Gpus:                    &gpus,
			GpuLoad:                 &gpuLoad,
			SpecDecodeAcceptancePct: &nodeservicesinternal.SystemTelemetryFigure{Basis: nodeservicesinternal.TelemetryBasisLive, Value: &specPct},
			ExpertCacheHitPct:       &nodeservicesinternal.SystemTelemetryFigure{Basis: nodeservicesinternal.TelemetryBasisLive, Value: &expertPct},
			PcieSharePct:            &nodeservicesinternal.SystemTelemetryFigure{Basis: nodeservicesinternal.TelemetryBasisLive, Value: &pciePct},
		},
	}

	view, err := projectSystemTelemetryView(computer, envelope, now)
	if err != nil {
		t.Fatalf("projectSystemTelemetryView failed: %v", err)
	}
	if view.Snapshot.Gateway != nil {
		t.Fatalf("expected nil gateway for Direct-Pi, got %+v", view.Snapshot.Gateway)
	}
	if view.Snapshot.Components == nil || len(*view.Snapshot.Components) != 1 {
		t.Fatalf("expected 1 component, got %+v", view.Snapshot.Components)
	}
	gotComp := (*view.Snapshot.Components)[0]
	if gotComp.LibraryId == nil || *gotComp.LibraryId != libID {
		t.Fatalf("unexpected component.library_id: %v", gotComp.LibraryId)
	}
	if gotComp.LiveSlots == nil || len(*gotComp.LiveSlots) != 1 || (*gotComp.LiveSlots)[0].IdTask == nil || *(*gotComp.LiveSlots)[0].IdTask != taskID {
		t.Fatalf("unexpected live_slots[0].id_task: %+v", gotComp.LiveSlots)
	}
	gotPerf := gotComp.Perf
	if gotPerf == nil || gotPerf.SpecDecodeAcceptancePct == nil || *gotPerf.SpecDecodeAcceptancePct != specPct {
		t.Fatalf("unexpected perf.spec_decode_acceptance_pct: %+v", gotPerf)
	}
	if gotPerf.ExpertCacheHitPct == nil || *gotPerf.ExpertCacheHitPct != expertPct {
		t.Fatalf("unexpected perf.expert_cache_hit_pct: %+v", gotPerf)
	}
	if gotPerf.PcieSharePct == nil || *gotPerf.PcieSharePct != pciePct {
		t.Fatalf("unexpected perf.pcie_share_pct: %+v", gotPerf)
	}
	if gotPerf.Counters == nil || gotPerf.Counters.SpecDecodeAcceptancePct == nil || *gotPerf.Counters.SpecDecodeAcceptancePct != specPct ||
		gotPerf.Counters.PromptTokensCached == nil || *gotPerf.Counters.PromptTokensCached != cachedTokens ||
		gotPerf.Counters.SpecDecodeAcceptedTokens == nil || *gotPerf.Counters.SpecDecodeAcceptedTokens != specAcceptedTokens {
		t.Fatalf("unexpected perf.counters v1.1 fields: %+v", gotPerf.Counters)
	}
	if view.Snapshot.SpecDecodeAcceptancePct == nil || view.Snapshot.SpecDecodeAcceptancePct.Value == nil || *view.Snapshot.SpecDecodeAcceptancePct.Value != specPct {
		t.Fatalf("unexpected top-level spec_decode_acceptance_pct: %+v", view.Snapshot.SpecDecodeAcceptancePct)
	}
	if view.Snapshot.ExpertCacheHitPct == nil || view.Snapshot.ExpertCacheHitPct.Value == nil || *view.Snapshot.ExpertCacheHitPct.Value != expertPct {
		t.Fatalf("unexpected top-level expert_cache_hit_pct: %+v", view.Snapshot.ExpertCacheHitPct)
	}
	if view.Snapshot.PcieSharePct == nil || view.Snapshot.PcieSharePct.Value == nil || *view.Snapshot.PcieSharePct.Value != pciePct {
		t.Fatalf("unexpected top-level pcie_share_pct: %+v", view.Snapshot.PcieSharePct)
	}
	if view.Snapshot.Gpus == nil || len(*view.Snapshot.Gpus) != 1 || (*view.Snapshot.Gpus)[0].WddmSharedSpillBytes == nil || *(*view.Snapshot.Gpus)[0].WddmSharedSpillBytes != spillBytes {
		t.Fatalf("unexpected gpus[0].wddm_shared_spill_bytes: %+v", view.Snapshot.Gpus)
	}
	if view.Snapshot.GpuLoad == nil || len(*view.Snapshot.GpuLoad) != 1 {
		t.Fatalf("expected 1 gpu_load entry, got %+v", view.Snapshot.GpuLoad)
	}
	if gotSpill := (*view.Snapshot.GpuLoad)[0].WddmSharedSpillBytes; gotSpill == nil || *gotSpill != spillBytes {
		t.Fatalf("unexpected wddm_shared_spill_bytes: %v", gotSpill)
	}
}
