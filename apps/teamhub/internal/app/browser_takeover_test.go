package app

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	httpapi "github.com/simplexai-labs/linger/contracts-go/teamhubpublic"
)

func TestBrowserTakeoverRejectsCookieAndSpoofedHeaders(t *testing.T) {
	for _, tc := range []struct {
		name    string
		path    string
		handler func(*App, *gin.Context)
	}{
		{"state", "/v0/rooms/r/browser-takeover", (*App).browserTakeover},
		{"cover", "/v0/rooms/r/browser-takeover/to_1/cover", (*App).getBrowserTakeoverCover},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Set("request_id", "test")
			c.Request = httptest.NewRequest(http.MethodGet, tc.path, nil)
			c.Request.Header.Set("X-Phone-Id", "phone")
			c.Request.Header.Set("X-Session-Id", "session")
			tc.handler(&App{}, c)
			if w.Code != http.StatusForbidden || w.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("unexpected response: %d, cache control %q", w.Code, w.Header().Get("Cache-Control"))
			}
		})
	}
}

func TestBrowserInputNeedsLeaseAndVersion(t *testing.T) {
	lease, version, x, y, bad := "lease", 1, 0.0, 1.0, 1.01
	force := true
	for _, tc := range []struct {
		command httpapi.BrowserTakeoverCommand
		ok      bool
	}{
		{httpapi.BrowserTakeoverCommand{Action: "claim"}, true},
		{httpapi.BrowserTakeoverCommand{Action: "claim", ForceForeground: &force}, true},
		{httpapi.BrowserTakeoverCommand{Action: "frame"}, false},
		{httpapi.BrowserTakeoverCommand{Action: "release"}, false},
		{httpapi.BrowserTakeoverCommand{Action: "refocus"}, false},
		{httpapi.BrowserTakeoverCommand{Action: "refocus", Lease: &lease}, true},
		{httpapi.BrowserTakeoverCommand{Action: "return"}, true},
		{httpapi.BrowserTakeoverCommand{Action: "cancel"}, true},
		{httpapi.BrowserTakeoverCommand{Action: "return", Lease: &lease}, true},
		{httpapi.BrowserTakeoverCommand{Action: "cancel", Lease: &lease}, true},
		{httpapi.BrowserTakeoverCommand{Action: "frame", Lease: &lease}, true},
		{httpapi.BrowserTakeoverCommand{Action: "enter", Lease: &lease}, false},
		{httpapi.BrowserTakeoverCommand{Action: "enter", Lease: &lease, Version: &version}, true},
		{httpapi.BrowserTakeoverCommand{Action: "escape", Lease: &lease}, false},
		{httpapi.BrowserTakeoverCommand{Action: "escape", Lease: &lease, Version: &version}, true},
		{httpapi.BrowserTakeoverCommand{Action: "tap", X: &x, Y: &bad, Lease: &lease, Version: &version}, false},
		{httpapi.BrowserTakeoverCommand{Action: "tap", X: &x, Y: &y, Lease: &lease, Version: &version}, true},
		{httpapi.BrowserTakeoverCommand{Action: "scroll", X: &x, Y: &y, Lease: &lease, Version: &version}, false},
		{httpapi.BrowserTakeoverCommand{Action: "drag", X: &x, Y: &y, ToX: &y, ToY: &x, Lease: &lease, Version: &version}, true},
		{httpapi.BrowserTakeoverCommand{Action: "script", Lease: &lease, Version: &version}, false},
	} {
		if validTakeoverCommand(tc.command) != tc.ok {
			t.Errorf("unexpected eligibility for %s", tc.command.Action)
		}
	}
}
