package native

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/process"
)

const workBuddyHarnessID = "workbuddy"

var workBuddyBrowserOpen = openWorkBuddyLoginPage

// workBuddyOpenSession authenticates each new WorkBuddy ACP process before
// opening its session. Only an explicit Configure may open the official login
// page; discovery and Room turns fail cleanly when browser authentication is needed.
func workBuddyOpenSession(allowBrowser bool) func(context.Context, *acpConn, map[string]string, func() (json.RawMessage, error)) (json.RawMessage, error) {
	return func(ctx context.Context, conn *acpConn, _ map[string]string, open func() (json.RawMessage, error)) (json.RawMessage, error) {
		authCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		authFlowErr := make(chan error, 1)
		failAuth := func(err error) {
			select {
			case authFlowErr <- err:
			default:
			}
			cancel()
		}
		var openOnce sync.Once
		_, err := conn.callObserved(authCtx, "authenticate", map[string]any{"methodId": "external"}, func(frame acpFrame) {
			if frame.Method != "_codebuddy.ai/authUrl" {
				return
			}
			if !allowBrowser {
				failAuth(&acpError{Code: acpAuthRequired, Message: "WorkBuddy sign-in is required"})
				return
			}
			target, ok := workBuddyLoginURL(frame)
			if !ok {
				failAuth(errors.New("WorkBuddy returned an invalid sign-in URL"))
				return
			}
			openOnce.Do(func() {
				openBrowser := workBuddyBrowserOpen
				go func() {
					if openErr := openBrowser(authCtx, target); openErr != nil {
						failAuth(fmt.Errorf("WorkBuddy could not open its official sign-in page: %w", openErr))
					}
				}()
			})
		})
		select {
		case flowErr := <-authFlowErr:
			return nil, flowErr
		default:
		}
		if err != nil {
			return nil, err
		}
		return open()
	}
}

// workBuddyLoginURL accepts only the official WorkBuddy browser-login
// notification. In particular, an arbitrary local ACP manifest cannot turn this
// curated authentication hook into an open-URL primitive.
func workBuddyLoginURL(frame acpFrame) (string, bool) {
	if frame.Method != "_codebuddy.ai/authUrl" {
		return "", false
	}
	var params struct {
		AuthURL string `json:"authUrl"`
	}
	if json.Unmarshal(frame.Params, &params) != nil {
		return "", false
	}
	raw := strings.TrimSpace(params.AuthURL)
	if raw == "" || len(raw) > 4096 || strings.ContainsAny(raw, "\r\n\x00") {
		return "", false
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host != "www.workbuddy.cn" || u.Path != "/login" || u.User != nil || u.Fragment != "" {
		return "", false
	}
	query := u.Query()
	if query.Get("platform") != "workbuddy" || len(query["state"]) != 1 || strings.TrimSpace(query.Get("state")) == "" {
		return "", false
	}
	return raw, true
}

func openWorkBuddyLoginPage(ctx context.Context, target string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	inv, args, err := workBuddyBrowserInvocation(runtime.GOOS, os.Getenv("SYSTEMROOT"), target)
	if err != nil {
		return err
	}
	// The browser must outlive both the launcher and the authentication context.
	// StartDirectChild permits that breakaway on Windows without changing Unix
	// process-group ownership for other provider children.
	cmd := ownedCommand(context.Background(), inv, args...)
	if err := process.StartDirectChild(cmd); err != nil {
		return err
	}
	go func() {
		_ = cmd.Wait()
		process.Release(cmd)
	}()
	return nil
}

func workBuddyBrowserInvocation(goos, systemRoot, target string) (Invocation, []string, error) {
	switch goos {
	case "darwin":
		return NewInvocation("/usr/bin/open", nil), []string{target}, nil
	case "linux":
		return NewInvocation("xdg-open", nil), []string{target}, nil
	case "windows":
		if systemRoot == "" {
			systemRoot = `C:\Windows`
		}
		program := filepath.Join(systemRoot, "System32", "rundll32.exe")
		return NewInvocation(program, nil), []string{"url.dll,FileProtocolHandler", target}, nil
	default:
		return Invocation{}, nil, errors.New("automatic WorkBuddy sign-in is unsupported on this platform")
	}
}
