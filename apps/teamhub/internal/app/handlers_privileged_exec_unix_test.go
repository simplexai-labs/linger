//go:build unix

package app

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/simplexai-labs/linger/apps/teamhub/internal/config"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/typedcard"
)

func TestCallPrivilegedExecBridgeOverPrivateUnixSocket(t *testing.T) {
	dir, err := os.MkdirTemp("", "pe-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sockPath := filepath.Join(dir, "bridge.sock")
	cfg := config.MobileConfig{
		BrowserTakeoverSocket: sockPath,
		BrowserTakeoverSecret: rand.Text() + rand.Text(),
	}
	listener, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(sockPath, 0600); err != nil {
		t.Fatal(err)
	}

	var gotPassword []byte
	var gotComputerID string
	server := http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+cfg.BrowserTakeoverSecret || r.URL.Path != "/privileged-exec" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		var body struct {
			DecisionID    string   `json:"decision_id"`
			ComputerID    string   `json:"computer_id"`
			Argv          []string `json:"argv"`
			Cwd           string   `json:"cwd"`
			CommandDigest string   `json:"command_digest"`
			PasswordB64   string   `json:"password_b64"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		gotComputerID = body.ComputerID
		if body.ComputerID == "comp_wrong" {
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"code":"COMPUTER_MISMATCH","message":"mismatch"}`))
			return
		}
		if body.ComputerID == "comp_drop" {
			// Simulate post-write connection drop before HTTP response.
			hj, ok := w.(http.Hijacker)
			if ok {
				if conn, _, err := hj.Hijack(); err == nil {
					_ = conn.Close()
					return
				}
			}
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		decoded, err := base64.StdEncoding.DecodeString(body.PasswordB64)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		gotPassword = decoded
		if string(decoded) == "wrong" {
			_ = json.NewEncoder(w).Encode(localPrivilegedExecBridgeResponse{
				Outcome:   "auth_failed",
				ExitCode:  1,
				ErrorCode: "INVALID_PASSWORD",
			})
			return
		}
		_ = json.NewEncoder(w).Encode(localPrivilegedExecBridgeResponse{
			Outcome:       "succeeded",
			ExitCode:      0,
			DurationMS:    125,
			Output:        "DNS updated",
			OutputPreview: "DNS updated",
		})
	})}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })

	argv := []string{"networksetup", "-setdnsservers", "Wi-Fi", "1.1.1.1"}
	claim := typedcard.PrivilegedExecClaim{
		DecisionID:         "decision_1",
		ComputerID:         "comp_1",
		Argv:               argv,
		Cwd:                "/Users/alice",
		CommandDigest:      typedcard.PrivilegedExecCommandDigest("comp_1", argv, "/Users/alice"),
		RequiresPassword:   true,
		ExecTimeoutSeconds: 10,
	}

	pw := []byte("my-admin-pw!")
	res := callPrivilegedExecBridge(t.Context(), cfg, claim, pw)
	if res.HTTPStatus != http.StatusOK || res.Resp == nil || res.Resp.Outcome != "succeeded" || res.Resp.Output != "DNS updated" || res.PostWriteUncertain {
		t.Fatalf("unexpected bridge response: %+v", res)
	}
	if gotComputerID != "comp_1" {
		t.Fatalf("bridge received computer_id %q, want comp_1", gotComputerID)
	}
	if !bytes.Equal(gotPassword, []byte("my-admin-pw!")) {
		t.Fatalf("bridge received password %q, want %q", string(gotPassword), "my-admin-pw!")
	}

	resWrong := callPrivilegedExecBridge(t.Context(), cfg, claim, []byte("wrong"))
	if resWrong.HTTPStatus != http.StatusOK || resWrong.Resp == nil || resWrong.Resp.Outcome != "auth_failed" {
		t.Fatalf("expected auth_failed, got %+v", resWrong)
	}

	// Explicit 409 COMPUTER_MISMATCH is pre-exec (NOT post-write uncertain).
	wrongHostClaim := claim
	wrongHostClaim.ComputerID = "comp_wrong"
	resMismatch := callPrivilegedExecBridge(t.Context(), cfg, wrongHostClaim, pw)
	if resMismatch.HTTPStatus != http.StatusConflict || resMismatch.BridgeErrorCode != "COMPUTER_MISMATCH" || resMismatch.PostWriteUncertain {
		t.Fatalf("expected pre-exec COMPUTER_MISMATCH, got %+v", resMismatch)
	}

	// Post-write connection drop must be classified as PostWriteUncertain (never rolled back).
	dropClaim := claim
	dropClaim.ComputerID = "comp_drop"
	resDrop := callPrivilegedExecBridge(t.Context(), cfg, dropClaim, pw)
	if !resDrop.PostWriteUncertain {
		t.Fatalf("expected PostWriteUncertain=true on post-write drop, got %+v", resDrop)
	}

	// Pre-connect dial failure (missing socket) must NOT be classified as PostWriteUncertain.
	missingCfg := cfg
	missingCfg.BrowserTakeoverSocket = filepath.Join(dir, "missing.sock")
	resMissing := callPrivilegedExecBridge(t.Context(), missingCfg, claim, pw)
	if resMissing.PostWriteUncertain || resMissing.Resp != nil {
		t.Fatalf("expected pre-connect failure with PostWriteUncertain=false, got %+v", resMissing)
	}
}

func TestCallPrivilegedExecBridgePreservesInvalidCommandDetails(t *testing.T) {
	t.Parallel()
	dir, err := os.MkdirTemp("", "th-pe-bridge-*")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(dir) }()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	sockPath := filepath.Join(dir, "bt.sock")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	if err := os.Chmod(sockPath, 0o600); err != nil {
		t.Fatal(err)
	}

	const secret = "0123456789abcdef0123456789abcdef"
	srv := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"code":"INVALID_COMMAND","message":"arguments targeting Linger daemon state or socket path are forbidden"}`))
		}),
	}
	go func() { _ = srv.Serve(ln) }()
	defer func() { _ = srv.Close() }()

	res := callPrivilegedExecBridge(
		t.Context(),
		config.MobileConfig{
			BrowserTakeoverSocket: sockPath,
			BrowserTakeoverSecret: secret,
		},
		typedcard.PrivilegedExecClaim{
			DecisionID:         "dec_invalid_cmd",
			ComputerID:         "comp_1",
			Argv:               []string{"cat", "/custom/state/secret"},
			Cwd:                "/tmp",
			CommandDigest:      typedcard.PrivilegedExecCommandDigest("comp_1", []string{"cat", "/custom/state/secret"}, "/tmp"),
			RequiresPassword:   false,
			ExecTimeoutSeconds: 10,
		},
		nil,
	)
	if res.HTTPStatus != http.StatusBadRequest || res.BridgeErrorCode != "INVALID_COMMAND" {
		t.Fatalf("got status=%d code=%q, want 400 INVALID_COMMAND", res.HTTPStatus, res.BridgeErrorCode)
	}
	if !strings.Contains(res.BridgeErrorMessage, "daemon state") || res.PostWriteUncertain {
		t.Fatalf("unexpected bridge result: %+v", res)
	}
}
