//go:build windows

package localtools

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"net"
	"net/http"
	"runtime"
	"testing"
	"unsafe"

	"github.com/Microsoft/go-winio"
)

func TestStartTakeoverWindowsNamedPipe(t *testing.T) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		t.Fatal(err)
	}
	pipePath := `\\.\pipe\linger-bt-` + hex.EncodeToString(raw[:])
	secret := rand.Text() + rand.Text()

	// Invalid pipe names and short secrets must fail closed.
	for _, bad := range []struct {
		path, secret string
	}{
		{`\\.\pipe\unrelated-service`, secret},
		{`/tmp/linger-bt.sock`, secret},
		{pipePath, "too-short"},
	} {
		if b, err := startTakeover(bad.path, bad.secret); err == nil || b != nil {
			if b != nil && b.server != nil {
				_ = b.server.Close()
			}
			t.Fatalf("startTakeover(%q, len=%d) unexpectedly succeeded", bad.path, len(bad.secret))
		}
	}

	b, err := startTakeover(pipePath, secret)
	if err != nil {
		t.Fatalf("startTakeover(%s): %v", pipePath, err)
	}
	t.Cleanup(func() {
		if b.server != nil {
			_ = b.server.Close()
		}
	})

	// A second listener on the same active Named Pipe must fail closed.
	if dup, dupErr := startTakeover(pipePath, secret); dupErr == nil || dup != nil {
		if dup != nil && dup.server != nil {
			_ = dup.server.Close()
		}
		t.Fatal("expected duplicate Named Pipe startTakeover to fail")
	}

	client := &http.Client{
		Transport: &http.Transport{
			DisableKeepAlives: true,
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return winio.DialPipeContext(ctx, pipePath)
			},
		},
	}

	// Authenticated request succeeds.
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://computer.invalid/browser-takeover/pending", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+secret)
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("authenticated Named Pipe request failed: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("authenticated status = %d, want 200", resp.StatusCode)
	}

	// Unauthenticated request is rejected.
	badReq, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://computer.invalid/browser-takeover/pending", nil)
	if err != nil {
		t.Fatal(err)
	}
	badReq.Header.Set("Authorization", "Bearer wrong-secret")
	badResp, err := client.Do(badReq)
	if err != nil {
		t.Fatalf("unauthenticated Named Pipe request failed: %v", err)
	}
	_ = badResp.Body.Close()
	if badResp.StatusCode != http.StatusForbidden {
		t.Fatalf("unauthenticated status = %d, want 403", badResp.StatusCode)
	}
}

func TestWin32SendInputStructSizeMatchesWindowsABI(t *testing.T) {
	if runtime.GOARCH == "amd64" || runtime.GOARCH == "arm64" {
		if got := unsafe.Sizeof(win32InputMouse{}); got != 40 {
			t.Fatalf("sizeof(win32InputMouse) = %d, want 40 on 64-bit Windows", got)
		}
		if got := unsafe.Sizeof(win32InputKeyboard{}); got != 40 {
			t.Fatalf("sizeof(win32InputKeyboard) = %d, want 40 on 64-bit Windows", got)
		}
	}
}
