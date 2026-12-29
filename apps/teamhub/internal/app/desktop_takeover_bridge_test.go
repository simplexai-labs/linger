//go:build unix

package app

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	httpapi "github.com/simplexai-labs/linger/contracts-go/teamhubpublic"

	"github.com/simplexai-labs/linger/apps/teamhub/internal/config"
)

func TestTakeoverBridgeStructuredErrorPassthrough(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "th-bt-err-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(dir, "bt.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	if err := os.Chmod(sock, 0o600); err != nil {
		t.Fatal(err)
	}

	var nextStatus int
	var nextBody string
	srv := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(nextStatus)
			if nextBody != "" {
				_, _ = w.Write([]byte(nextBody))
			}
		}),
	}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })

	cfg := config.MobileConfig{
		BrowserTakeoverSocket: sock,
		BrowserTakeoverSecret: strings.Repeat("s", 40),
	}

	cases := []struct {
		name       string
		status     int
		body       string
		defaultErr string
		wantCode   string
	}{
		{"409A_window_not_front", http.StatusConflict, `{"code":"WINDOW_NOT_FRONT","message":"raw"}`, "BROWSER_TAKEOVER_CONFLICT", "WINDOW_NOT_FRONT"},
		{"409A_secure_input", http.StatusConflict, `{"code":"SECURE_INPUT_BLOCKED"}`, "BROWSER_TAKEOVER_CONFLICT", "SECURE_INPUT_BLOCKED"},
		{"409A_system_prompt", http.StatusConflict, `{"code":"SYSTEM_PROMPT_BLOCKED"}`, "BROWSER_TAKEOVER_CONFLICT", "SYSTEM_PROMPT_BLOCKED"},
		{"409A_elevated", http.StatusConflict, `{"code":"ELEVATED_WINDOW_BLOCKED"}`, "BROWSER_TAKEOVER_CONFLICT", "ELEVATED_WINDOW_BLOCKED"},
		{"409A_desktop_active", http.StatusConflict, `{"code":"DESKTOP_USER_ACTIVE"}`, "LIVE_VIEWPORT_CONTROL_CONFLICT", "DESKTOP_USER_ACTIVE"},
		{"409A_in_flight", http.StatusConflict, `{"code":"AGENT_ACTION_IN_FLIGHT"}`, "LIVE_VIEWPORT_CONTROL_CONFLICT", "AGENT_ACTION_IN_FLIGHT"},
		{"409A_busy", http.StatusConflict, `{"code":"TAKEOVER_BUSY"}`, "LIVE_VIEWPORT_CONTROL_CONFLICT", "TAKEOVER_BUSY"},
		{"409B_locked", http.StatusConflict, `{"code":"DESKTOP_LOCKED"}`, "BROWSER_TAKEOVER_CONFLICT", "DESKTOP_LOCKED"},
		{"409B_accessibility", http.StatusConflict, `{"code":"ACCESSIBILITY_PERMISSION_REQUIRED"}`, "BROWSER_TAKEOVER_CONFLICT", "ACCESSIBILITY_PERMISSION_REQUIRED"},
		{"409_unknown_fallback", http.StatusConflict, `{"code":"RAW_INTERNAL_ERR"}`, "BROWSER_TAKEOVER_CONFLICT", "BROWSER_TAKEOVER_CONFLICT"},
		{"409_empty_legacy_fallback", http.StatusConflict, "", "BROWSER_TAKEOVER_CONFLICT", "BROWSER_TAKEOVER_CONFLICT"},
		{"410_window_closed", http.StatusGone, `{"code":"WINDOW_CLOSED"}`, "BROWSER_TAKEOVER_GONE", "WINDOW_CLOSED"},
		{"410_unknown_fallback", http.StatusGone, `{"code":"SOMETHING_ELSE"}`, "BROWSER_TAKEOVER_GONE", "BROWSER_TAKEOVER_GONE"},
	}

	app := &App{}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			nextStatus = tc.status
			nextBody = tc.body
			var out httpapi.BrowserTakeoverResult
			status, bridgeErr := takeoverExchangeWithError(context.Background(), cfg, http.MethodPost, "/browser-takeover", strings.NewReader(`{}`), &out, "", "")
			if status != tc.status {
				t.Fatalf("status=%d, want %d", status, tc.status)
			}
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Set("request_id", "req_test")
			app.writeTakeoverBridgeError(c, status, bridgeErr, tc.defaultErr, "default message")
			if w.Code != tc.status {
				t.Fatalf("written status=%d, want %d", w.Code, tc.status)
			}
			var payload struct {
				Error struct {
					Code    string `json:"code"`
					Message string `json:"message"`
				} `json:"error"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &payload); err != nil {
				t.Fatalf("unmarshal error body: %v (%s)", err, w.Body.String())
			}
			if payload.Error.Code != tc.wantCode {
				t.Fatalf("code=%q, want %q", payload.Error.Code, tc.wantCode)
			}
			if strings.Contains(payload.Error.Message, "raw") {
				t.Fatalf("raw daemon error message leaked: %q", payload.Error.Message)
			}
		})
	}
}

func TestTakeoverLifecycleSkipsCardForObserveUpgrade(t *testing.T) {
	ensured := 0
	consumer := &takeoverLifecycleConsumer{
		ensureCard: func(context.Context, takeoverLifecycleActive) error {
			ensured++
			return nil
		},
	}
	consumer.mergeSnapshot(takeoverLifecycleSnapshot{
		Sequence: 1,
		Active: &takeoverLifecycleActive{
			ID:                    "to_obs_1",
			RunID:                 "run_1",
			Kind:                  "user_requested",
			Source:                "desktop_window",
			AppName:               "Calculator",
			Status:                "controlled",
			CanTakeover:           true,
			OriginatedFromObserve: true,
			ExpiresAt:             time.Now().Add(time.Minute),
		},
	})
	if consumer.pendingActive != nil {
		t.Fatalf("observe-originated takeover should not enqueue chat decision card: %+v", consumer.pendingActive)
	}
	if !consumer.flushPending(context.Background()) || ensured != 0 {
		t.Fatalf("expected zero ensured cards for observe-originated takeover, got %d", ensured)
	}
}
