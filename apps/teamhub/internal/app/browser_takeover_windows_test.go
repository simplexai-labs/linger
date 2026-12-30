//go:build windows

package app

import (
	"crypto/rand"
	"encoding/hex"
	"net/http"
	"testing"

	"github.com/Microsoft/go-winio"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/config"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/pairedphone"
	httpapi "github.com/simplexai-labs/linger/contracts-go/teamhubpublic"
	"golang.org/x/sys/windows"
)

func testWindowsOwnerPipeDescriptor(t *testing.T) string {
	t.Helper()
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil || user == nil || user.User.Sid == nil {
		t.Fatalf("resolve current user SID: %v", err)
	}
	sid := user.User.Sid.String()
	return "O:" + sid + "D:P(A;;GA;;;" + sid + ")"
}

func TestTakeoverWindowsNamedPipeAuthenticatedBridge(t *testing.T) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		t.Fatal(err)
	}
	pipePath := `\\.\pipe\linger-bt-` + hex.EncodeToString(raw[:])
	secret := rand.Text() + rand.Text()
	cfg := config.MobileConfig{
		BrowserTakeoverSocket: pipePath,
		BrowserTakeoverSecret: secret,
	}

	listener, err := winio.ListenPipe(pipePath, &winio.PipeConfig{
		SecurityDescriptor: testWindowsOwnerPipeDescriptor(t),
		InputBufferSize:    65536,
		OutputBufferSize:   65536,
	})
	if err != nil {
		t.Fatalf("ListenPipe(%s): %v", pipePath, err)
	}
	server := http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+cfg.BrowserTakeoverSecret {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		switch r.URL.Path {
		case "/browser-takeover":
			_, _ = w.Write([]byte(`{"takeover":null}`))
		case "/live-viewport/frame":
			w.Header().Set("Content-Type", "image/jpeg")
			w.Header().Set("ETag", `"vp-1"`)
			w.Header().Set("X-Frame-Width", "320")
			w.Header().Set("X-Frame-Height", "240")
			_, _ = w.Write([]byte{0xff, 0xd8, 0xff, 0xd9})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })

	req := takeoverRequest{
		PhoneID:   "phone",
		SessionID: "connection",
		RoomID:    "room",
		Runs:      []pairedphone.TakeoverRun{{RunID: "run"}},
	}
	result, status, _ := callTakeover(t.Context(), cfg, req)
	if status != http.StatusOK || result.(*httpapi.BrowserTakeoverState).Takeover != nil {
		t.Fatalf("callTakeover over Windows Named Pipe = (%v, %d), want (nil takeover, 200)", result, status)
	}

	frame, frameStatus := callLiveViewportFrame(t.Context(), cfg, liveViewportFrameBridgeRequest{
		PhoneID:           "phone",
		SessionID:         "connection",
		RoomID:            "room",
		ViewportSessionID: "vp_1",
		MaxWidth:          640,
		Quality:           70,
		Runs:              []pairedphone.TakeoverRun{{RunID: "run"}},
	})
	if frameStatus != http.StatusOK || frame == nil || frame.ETag != `"vp-1"` || len(frame.JPEG) != 4 {
		t.Fatalf("callLiveViewportFrame over Windows Named Pipe = (%+v, %d), want 200 with frame", frame, frameStatus)
	}

	// Non-matching pipe names must fail closed without dialing.
	badCfg := cfg
	badCfg.BrowserTakeoverSocket = `\\.\pipe\unrelated-service`
	if _, badStatus, _ := callTakeover(t.Context(), badCfg, req); badStatus != http.StatusServiceUnavailable {
		t.Fatalf("unexpected status for non-matching pipe name: %d, want 503", badStatus)
	}

	// Wrong secret must be rejected by the bridge.
	wrongSecret := cfg
	wrongSecret.BrowserTakeoverSecret = rand.Text() + rand.Text()
	if _, forbiddenStatus, _ := callTakeover(t.Context(), wrongSecret, req); forbiddenStatus != http.StatusForbidden {
		t.Fatalf("unexpected status for wrong secret: %d, want 403", forbiddenStatus)
	}
}
