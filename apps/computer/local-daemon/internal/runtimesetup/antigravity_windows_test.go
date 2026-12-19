//go:build windows

package runtimesetup

import (
	"context"
	"fmt"
	"net"
	"net/url"
	"os"
	"testing"
	"time"
)

// The test binary stands in for agy.exe. Only the login subcommand exposes
// a loopback callback without an interactive terminal.
func TestMain(m *testing.M) {
	if os.Getenv(browserCaptureEnvKey) == "" {
		os.Exit(m.Run())
	}
	if len(os.Args) != 2 || os.Args[1] != "login" {
		os.Exit(2)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		os.Exit(3)
	}
	redirect := "http://" + listener.Addr().String() + "/auth/callback"
	fmt.Println("https://accounts.google.com/o/oauth2/auth?redirect_uri=" + url.QueryEscape(redirect))
	conn, err := listener.Accept()
	if err != nil {
		os.Exit(4)
	}
	_ = conn.Close()
	_ = listener.Close()
	os.Exit(0)
}

func TestAntigravityWindowsBrowserLogin(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	session, err := startOAuthFlow(ctx, "antigravity", exe, "", map[string]string{"HOME": t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer session.Stop()
	if session.Method != "browser" || session.AcceptsCode || session.SubmitCode != nil {
		t.Fatal("Windows sign-in must wait for the browser callback without asking for a code")
	}
	auth, err := url.Parse(session.AuthURL)
	if err != nil {
		t.Fatal(err)
	}
	callback, err := url.Parse(auth.Query().Get("redirect_uri"))
	if err != nil || callback.Hostname() != "127.0.0.1" || callback.Path != "/auth/callback" {
		t.Fatal("missing loopback callback")
	}
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", callback.Host)
	if err != nil {
		t.Fatal(err)
	}
	_ = conn.Close()
	if err := session.Wait(); err != nil {
		t.Fatal(err)
	}
}
