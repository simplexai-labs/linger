//go:build unix

package localtools

import (
	"context"
	"crypto/rand"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
)

func TestStartTakeoverUnixSocketPrivateLifecycle(t *testing.T) {
	dir, err := os.MkdirTemp("", "lgr-bt-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	sockPath := filepath.Join(dir, "s")
	secret := rand.Text() + rand.Text()

	// Reject a regular file occupying the socket path.
	if err := os.WriteFile(sockPath, []byte("not a socket"), 0600); err != nil {
		t.Fatal(err)
	}
	if b, err := startTakeover(sockPath, secret); err == nil || b != nil {
		if b != nil && b.server != nil {
			_ = b.server.Close()
		}
		t.Fatal("expected startTakeover to reject regular file at socket path")
	}
	if err := os.Remove(sockPath); err != nil {
		t.Fatal(err)
	}

	b, err := startTakeover(sockPath, secret)
	if err != nil {
		t.Fatalf("startTakeover(%s): %v", sockPath, err)
	}
	t.Cleanup(func() {
		if b.server != nil {
			_ = b.server.Close()
		}
	})

	info, err := os.Lstat(sockPath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Fatalf("socket mode = %o, want 0600", info.Mode().Perm())
	}

	// Duplicate start against an active socket must fail.
	if dup, dupErr := startTakeover(sockPath, secret); dupErr == nil || dup != nil {
		if dup != nil && dup.server != nil {
			_ = dup.server.Close()
		}
		t.Fatal("expected duplicate startTakeover against active Unix socket to fail")
	}

	client := &http.Client{
		Transport: &http.Transport{
			DisableKeepAlives: true,
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, "unix", sockPath)
			},
		},
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://computer.invalid/browser-takeover/pending", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+secret)
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("Unix socket request failed: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
}
