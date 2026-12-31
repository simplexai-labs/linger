//go:build darwin

package localtools

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBuildBackgroundLaunchdPlistEscapesXML(t *testing.T) {
	t.Parallel()
	raw, err := buildBackgroundLaunchdPlist(
		"com.linger.pe.test",
		"/tmp/dir & <test>",
		map[string]string{
			"LC_ALL":       "C",
			"SUDO_ASKPASS": "/tmp/a'b\"c/askpass",
		},
		[]string{"/bin/sh", "/tmp/run.sh", "arg & <tag>", "quote'\"val"},
	)
	if err != nil {
		t.Fatalf("buildBackgroundLaunchdPlist: %v", err)
	}
	s := string(raw)
	for _, want := range []string{
		"<string>Background</string>",
		"<key>StandardInPath</key>\n  <string>/dev/null</string>",
		"<key>AbandonProcessGroup</key>\n  <false/>",
		"<key>ExitTimeOut</key>\n  <integer>1</integer>",
		"/tmp/dir &amp; &lt;test&gt;",
		"arg &amp; &lt;tag&gt;",
		"quote&#39;&#34;val",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("plist missing expected fragment %q:\n%s", want, s)
		}
	}

	// Non-XML-1.0 control bytes and invalid UTF-8 must fail closed instead of
	// being silently rewritten to U+FFFD (which would break CommandDigest binding).
	if _, err := buildBackgroundLaunchdPlist("com.linger.pe.ctrl", "/tmp", map[string]string{}, []string{"/usr/bin/id", "bad\x1barg"}); err == nil {
		t.Error("expected error for ASCII ESC (0x1b) outside XML 1.0 Char range")
	}
	if _, err := buildBackgroundLaunchdPlist("com.linger.pe.utf8", "/tmp", map[string]string{}, []string{"/usr/bin/id", string([]byte{0xff, 0xfe})}); err == nil {
		t.Error("expected error for invalid UTF-8 sequence in plist argv")
	}
}

func TestDarwinBackgroundSessionIsolatesSudoFromAqua(t *testing.T) {
	// Exercises real launchctl bootstrap into user/<uid> (Background session)
	// with a mock sudo binary (no root/system changes), verifying:
	//  1. launchctl managername inside the job is "Background" (bypasses pam_tid.so).
	//  2. Wrong password returns structural auth_failed.
	//  3. Correct password preserves XML-special argv, scrubs password on both
	//     stdout and stderr over FIFOs (never written to disk), and runs sudo -k.
	//  4. Timeout kills the background job cleanly, including a SIGTERM-ignoring
	//     child holding stdout open, with zero -race conflicts against scrubber.Zero().
	tmpDir := t.TempDir()
	kLog := filepath.Join(tmpDir, "sudo_k.log")
	mockSudo := filepath.Join(tmpDir, "mock-sudo")

	script := `#!/bin/sh
if [ "$1" = "-k" ] && [ $# -eq 1 ]; then
  echo "k" >> "` + kLog + `"
  exit 0
fi
if [ "$1" != "-k" ] || [ "$2" != "-A" ] || [ "$3" != "--" ]; then
  echo "bad flags: $*" >&2
  exit 2
fi
shift 3
attempt=1
authed=0
while [ "$attempt" -le 3 ]; do
  pw="$("$SUDO_ASKPASS")"
  rc=$?
  if [ "$rc" -ne 0 ]; then
    echo "sudo: no password was provided" >&2
    exit 1
  fi
  if [ "$pw" = "bg-secret-pass!" ]; then
    authed=1
    break
  fi
  attempt=$((attempt + 1))
done
if [ "$authed" -ne 1 ]; then
  exit 1
fi
if [ "$1" = "sleep-bg-stubborn" ]; then
  trap '' TERM
  echo "before-timeout leaked=$pw"
  (trap '' TERM; i=0; while [ "$i" -lt 250 ]; do echo "flood-$i-$pw"; i=$((i+1)); sleep 0.1; done) &
  sleep 25
  exit 0
fi
mgr="$(/bin/launchctl managername 2>/dev/null || echo unknown)"
stdin_data="$(cat)"
echo "mgr=$mgr stdin_len=${#stdin_data} arg2=$2 leaked=$pw"
echo "stderr-leaked=$pw" >&2
exit 0
`
	if err := os.WriteFile(mockSudo, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}

	const computerID = "comp_darwin_bg_1"
	bridge := &takeoverBridge{
		secret:                        "0123456789abcdef0123456789abcdef",
		privilegedExecSudoPath:        mockSudo,
		privilegedExecComputerID:      computerID,
		privilegedExecForceBackground: true,
	}

	sendReq := func(payload map[string]any) *httptest.ResponseRecorder {
		body, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, "/privileged-exec", bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+bridge.secret)
		rec := httptest.NewRecorder()
		bridge.ServeHTTP(rec, req)
		return rec
	}

	argv := []string{"/usr/bin/id", "<xml&'\"arg>"}
	digest := PrivilegedExecCommandDigest(computerID, argv, tmpDir)

	// 1. Wrong password -> auth_failed structurally.
	recWrong := sendReq(map[string]any{
		"decision_id":          "dec_bg_wrong",
		"computer_id":          computerID,
		"argv":                 argv,
		"cwd":                  tmpDir,
		"command_digest":       digest,
		"requires_password":    true,
		"password_b64":         base64.StdEncoding.EncodeToString([]byte("wrong-bg-pass")),
		"exec_timeout_seconds": 10,
	})
	var respWrong privilegedExecResponse
	if err := json.Unmarshal(recWrong.Body.Bytes(), &respWrong); err != nil {
		t.Fatalf("decode wrong response: %v body=%s", err, recWrong.Body.String())
	}
	if respWrong.Outcome != "auth_failed" || respWrong.ErrorCode != "INVALID_PASSWORD" {
		t.Fatalf("wrong password = %+v, want auth_failed/INVALID_PASSWORD", respWrong)
	}

	// 2. Correct password -> Background session + verbatim XML argv + scrubbed output.
	recOK := sendReq(map[string]any{
		"decision_id":          "dec_bg_ok",
		"computer_id":          computerID,
		"argv":                 argv,
		"cwd":                  tmpDir,
		"command_digest":       digest,
		"requires_password":    true,
		"password_b64":         base64.StdEncoding.EncodeToString([]byte("bg-secret-pass!")),
		"exec_timeout_seconds": 10,
	})
	var respOK privilegedExecResponse
	if err := json.Unmarshal(recOK.Body.Bytes(), &respOK); err != nil {
		t.Fatalf("decode ok response: %v body=%s", err, recOK.Body.String())
	}
	if respOK.Outcome != "succeeded" || respOK.ExitCode != 0 {
		t.Fatalf("ok response = %+v, want succeeded/0", respOK)
	}
	if !strings.Contains(respOK.Output, "mgr=Background") {
		t.Errorf("expected launchd Background session, got output: %q", respOK.Output)
	}
	if !strings.Contains(respOK.Output, "stdin_len=0") {
		t.Errorf("expected /dev/null stdin, got output: %q", respOK.Output)
	}
	if !strings.Contains(respOK.Output, "arg2=<xml&'\"arg>") {
		t.Errorf("expected verbatim XML-escaped argv, got output: %q", respOK.Output)
	}
	if strings.Contains(respOK.Output, "bg-secret-pass!") || strings.Contains(respOK.OutputPreview, "bg-secret-pass!") {
		t.Errorf("password leaked in scrubbed output: %+v", respOK)
	}
	kData, err := os.ReadFile(kLog)
	if err != nil || len(bytes.TrimSpace(kData)) == 0 {
		t.Errorf("expected sudo -k cleanup invocation, err=%v data=%q", err, string(kData))
	}

	// 3. Timeout with SIGTERM-ignoring child holding stdout open cancels FIFO
	// readers via cancel pipe before scrubber.Zero() runs (verified under -race).
	sleepArgv := []string{"sleep-bg-stubborn"}
	recTimeout := sendReq(map[string]any{
		"decision_id":          "dec_bg_timeout",
		"computer_id":          computerID,
		"argv":                 sleepArgv,
		"cwd":                  tmpDir,
		"command_digest":       PrivilegedExecCommandDigest(computerID, sleepArgv, tmpDir),
		"requires_password":    true,
		"password_b64":         base64.StdEncoding.EncodeToString([]byte("bg-secret-pass!")),
		"exec_timeout_seconds": 1,
	})
	var respTimeout privilegedExecResponse
	if err := json.Unmarshal(recTimeout.Body.Bytes(), &respTimeout); err != nil {
		t.Fatalf("decode timeout response: %v", err)
	}
	if respTimeout.Outcome != "exec_timeout" || respTimeout.ExitCode != 124 {
		t.Fatalf("timeout response = %+v, want exec_timeout/124", respTimeout)
	}
	if strings.Contains(respTimeout.Output, "bg-secret-pass!") {
		t.Fatalf("password leaked during timeout output capture: %q", respTimeout.Output)
	}
}
