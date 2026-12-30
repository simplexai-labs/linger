package app

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/config"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/mobilegateway"
	httpapi "github.com/simplexai-labs/linger/contracts-go/teamhubpublic"
)

func TestLiveViewportRejectsCookieAndSpoofedHeaders(t *testing.T) {
	for _, tc := range []struct {
		name    string
		method  string
		path    string
		handler func(*App, *gin.Context)
	}{
		{"discovery", http.MethodGet, "/v0/rooms/r/live-viewport", (*App).getLiveViewport},
		{"frame", http.MethodGet, "/v0/rooms/r/live-viewport/vp_1/frame", (*App).getLiveViewportFrame},
		{"control", http.MethodPost, "/v0/rooms/r/live-viewport/vp_1/control", (*App).controlLiveViewport},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Set("request_id", "test")
			c.Request = httptest.NewRequest(tc.method, tc.path, nil)
			c.Request.Header.Set("X-Phone-Id", "phone")
			c.Request.Header.Set("X-Session-Id", "session")
			tc.handler(&App{}, c)
			if w.Code != http.StatusForbidden || w.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("unexpected response: %d, cache control %q", w.Code, w.Header().Get("Cache-Control"))
			}
		})
	}
}

func TestLiveViewportRejectsPhoneWithoutConnectionID(t *testing.T) {
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Set("request_id", "test")
	ctx := mobilegateway.WithPhoneID(mobilegateway.WithPhoneSession(t.Context(), []byte("digest")), "phone_1")
	c.Request = httptest.NewRequest(http.MethodGet, "/v0/rooms/r/live-viewport", nil).WithContext(ctx)
	(&App{}).getLiveViewport(c)
	if w.Code != http.StatusForbidden || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("unexpected response without Noise connection ID: %d", w.Code)
	}
}

func TestLiveViewportBridgeConfigured(t *testing.T) {
	if liveViewportBridgeConfigured(config.MobileConfig{}) {
		t.Fatal("empty config must not be configured")
	}
	if liveViewportBridgeConfigured(config.MobileConfig{BrowserTakeoverSocket: "/tmp/s", BrowserTakeoverSecret: "short"}) {
		t.Fatal("short secret must not be configured")
	}
	if !liveViewportBridgeConfigured(config.MobileConfig{
		BrowserTakeoverSocket: "/tmp/s",
		BrowserTakeoverSecret: "0123456789abcdef0123456789abcdef",
	}) {
		t.Fatal("valid socket and secret must be configured")
	}
}

func TestLiveViewportFrameParamValidation(t *testing.T) {
	intPtr := func(v int) *int { return &v }
	strPtr := func(v string) *string { return &v }
	for _, tc := range []struct {
		name   string
		params httpapi.GetLiveViewportFrameParams
		want   bool
	}{
		{"defaults", httpapi.GetLiveViewportFrameParams{}, true},
		{"standard", httpapi.GetLiveViewportFrameParams{MaxWidth: intPtr(960), Quality: intPtr(70), IfNoneMatch: strPtr(`"vp-1"`)}, true},
		{"min bounds", httpapi.GetLiveViewportFrameParams{MaxWidth: intPtr(240), Quality: intPtr(30), SinceVersion: intPtr(1)}, true},
		{"max bounds", httpapi.GetLiveViewportFrameParams{MaxWidth: intPtr(1280), Quality: intPtr(90), SinceVersion: intPtr(42)}, true},
		{"width too small", httpapi.GetLiveViewportFrameParams{MaxWidth: intPtr(100)}, false},
		{"width too large", httpapi.GetLiveViewportFrameParams{MaxWidth: intPtr(4096)}, false},
		{"quality too low", httpapi.GetLiveViewportFrameParams{Quality: intPtr(10)}, false},
		{"quality too high", httpapi.GetLiveViewportFrameParams{Quality: intPtr(100)}, false},
		{"sinceVersion zero", httpapi.GetLiveViewportFrameParams{SinceVersion: intPtr(0)}, false},
		{"sinceVersion negative", httpapi.GetLiveViewportFrameParams{SinceVersion: intPtr(-1)}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, _, _, _, ok := parseLiveViewportFrameParams(tc.params)
			if ok != tc.want {
				t.Errorf("parseLiveViewportFrameParams(%+v) = %v, want %v", tc.params, ok, tc.want)
			}
		})
	}
}

func TestLiveViewportControlRequestValidation(t *testing.T) {
	for _, tc := range []struct {
		body string
		want bool
	}{
		{`{"action":"pause"}`, true},
		{`{"action":"resume"}`, true},
		{`{"action":"stop"}`, false},
		{`{}`, false},
		{`{"action":"pause","extra":1}`, false},
	} {
		_, ok := decodeLiveViewportControlRequest(strings.NewReader(tc.body))
		if ok != tc.want {
			t.Errorf("decodeLiveViewportControlRequest(%s) = %v, want %v", tc.body, ok, tc.want)
		}
	}
}

func TestPrepareLiveViewportResponseNormalization(t *testing.T) {
	t.Run("legacy single viewport normalized once", func(t *testing.T) {
		a := &App{}
		resp := &httpapi.LiveViewportResponse{
			Viewport: &httpapi.LiveViewportState{
				SessionId: "vp_1",
				Takeover:  &httpapi.BrowserTakeover{Id: "to_legacy"},
			},
		}
		a.prepareLiveViewportResponse(resp)
		if len(resp.Viewports) != 1 || resp.Viewport == nil {
			t.Fatalf("expected 1 normalized viewport, got %+v", resp)
		}
		if resp.Viewport.Takeover == nil || resp.Viewports[0].Takeover == nil || resp.Viewport.Takeover.Id != "to_legacy" {
			t.Fatalf("viewport normalization failed: %+v", resp)
		}
	})

	t.Run("empty array produces nil viewport", func(t *testing.T) {
		a := &App{}
		resp := &httpapi.LiveViewportResponse{}
		a.prepareLiveViewportResponse(resp)
		if resp.Viewport != nil || resp.Viewports == nil || len(resp.Viewports) != 0 {
			t.Fatalf("expected nil viewport and empty slice, got %+v", resp)
		}
	})
}
