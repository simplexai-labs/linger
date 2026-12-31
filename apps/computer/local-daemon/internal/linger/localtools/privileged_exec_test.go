//go:build darwin || linux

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

func TestValidatePrivilegedExecCommandPolicy(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()

	valid := [][]string{
		{"networksetup", "-setdnsservers", "Wi-Fi", "1.1.1.1", "8.8.8.8"},
		{"/usr/bin/apt-get", "install", "-y", "ffmpeg"},
		{"/usr/sbin/installer", "-pkg", "/tmp/pkg.pkg", "-target", "/"},
		{"systemctl", "restart", "nginx"},
	}
	for _, argv := range valid {
		if err := ValidatePrivilegedExecCommand(argv, dir); err != nil {
			t.Errorf("ValidatePrivilegedExecCommand(%v) unexpected error: %v", argv, err)
		}
	}

	blocked := [][]string{
		nil,
		{},
		{"sh", "-c", "id"},
		{"/bin/bash", "-c", "id"},
		{"zsh", "-c", "id"},
		{"python3", "-c", "print(1)"},
		{"/usr/bin/python3.12", "script.py"},
		{"node", "-e", "1+1"},
		{"perl", "-e", "1"},
		{"ruby", "-e", "1"},
		{"osascript", "-e", "beep"},
		{"tccutil", "reset", "All"},
		{"sudo", "id"},
		{"/usr/bin/env", "id"},
		{"xargs", "id"},
		{"find", "/", "-exec", "id", ";"},
		{"cat", "/Users/alice/.linger/config.json"},
		{"cat", "/Users/alice/.linger-canary/config.json"},
		{"cat", "/Users/alice/Library/Application Support/Linger/state.db"},
		{"cat", "/Users/alice/linger/computer/x/../state/secret"},
		{"cat", "--file=/Users/alice/linger/computer/x/../state/secret"},
		{"cat", "/Users/alice/teamhub-commands.json"},
		{"echo", "bad\x00arg"},
	}
	for _, argv := range blocked {
		if err := ValidatePrivilegedExecCommand(argv, dir); err == nil {
			t.Errorf("ValidatePrivilegedExecCommand(%v) = nil, want error", argv)
		}
	}

	if err := ValidatePrivilegedExecCommand([]string{"cat", "secret"}, "/Users/alice/linger/computer/x/../state"); err == nil {
		t.Error("normalized blocked cwd should be rejected")
	}
	if err := ValidatePrivilegedExecCommand([]string{"cat", "../state/secret"}, "/Users/alice/linger/computer/x"); err == nil {
		t.Error("relative path resolving into blocked Linger path should be rejected")
	}
	if err := validatePrivilegedExecDaemonPaths([]string{"cat", "/custom/state/sub/../secret"}, "/tmp", "/custom/state", "/tmp/bt.sock"); err == nil {
		t.Error("configured StateDirectory path should be rejected")
	}
	if err := validatePrivilegedExecDaemonPaths([]string{"cat", "/tmp/bt.sock"}, "/tmp", "/custom/state", "/tmp/bt.sock"); err == nil {
		t.Error("configured TakeoverPath should be rejected")
	}
	if err := ValidatePrivilegedExecCommand([]string{"networksetup", "-listallnetworkservices"}, "relative/dir"); err == nil {
		t.Error("relative cwd should be rejected")
	}
}

func TestValidatePrivilegedPasswordBytesRejectsControlAndOversized(t *testing.T) {
	t.Parallel()
	for _, bad := range [][]byte{
		nil,
		[]byte(""),
		[]byte("   \t  "),
		[]byte("abc\x00def"),
		[]byte("abc\ndef"),
		[]byte("abc\rdef"),
		bytes.Repeat([]byte("a"), privilegedExecMaxPasswordBytes+1),
	} {
		if err := validatePrivilegedPasswordBytes(bad); err == nil {
			t.Errorf("validatePrivilegedPasswordBytes(%q) = nil, want error", string(bad))
		}
	}
	if err := validatePrivilegedPasswordBytes([]byte("correct-horse-99!")); err != nil {
		t.Fatalf("unexpected error for valid password: %v", err)
	}
}

func TestByteSecretScrubberAcrossChunkBoundaries(t *testing.T) {
	t.Parallel()
	secret := []byte("S3cr3t/P@ss+word!")
	scrubber := newByteSecretScrubber(secret)
	defer scrubber.Zero()

	b64 := base64.StdEncoding.EncodeToString(secret)
	b64url := base64.RawURLEncoding.EncodeToString(secret)
	urlEsc := string(urlEscapeBytes(secret))
	input := "raw=" + string(secret) + " b64=" + b64 + " url64=" + b64url + " pct=" + urlEsc + " end"

	// Feed 2 bytes at a time to exercise every possible chunk boundary split.
	var out bytes.Buffer
	for i := 0; i < len(input); i += 2 {
		end := min(i+2, len(input))
		out.Write(scrubber.WriteChunk([]byte(input[i:end])))
	}
	out.Write(scrubber.Flush())

	got := out.String()
	for _, forbidden := range []string{string(secret), b64, b64url, urlEsc} {
		if strings.Contains(got, forbidden) {
			t.Errorf("scrubbed output leaked %q: %q", forbidden, got)
		}
	}
	want := "raw=[REDACTED] b64=[REDACTED] url64=[REDACTED] pct=[REDACTED] end"
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestServePrivilegedExecEndToEndWithMockSudoAskpass(t *testing.T) {
	tmpDir := t.TempDir()
	kLog := filepath.Join(tmpDir, "sudo_k.log")
	mockSudo := filepath.Join(tmpDir, "mock-sudo")

	// Simulates POSIX/macOS sudo -k -A with default passwd_tries=3:
	// - "nopasswd-cmd" bypasses SUDO_ASKPASS and reads stdin to confirm zero password leakage.
	// - "child-auth-prose-fail" authenticates successfully, then prints "incorrect password"
	//   and "authentication failure" on stderr before exiting 1 (must classify as exec_failed).
	// - "sleep-long" tests timeout SIGKILL.
	// - Wrong password triggers a 2nd SUDO_ASKPASS invocation (which aborts and marks retry).
	script := `#!/bin/sh
if [ "$1" = "-k" ] && [ $# -eq 1 ]; then
  echo "k-cleanup" >> "` + kLog + `"
  exit 0
fi
if [ "$1" != "-k" ] || [ "$2" != "-A" ] || [ "$3" != "--" ]; then
  echo "unexpected sudo flags: $*" >&2
  exit 2
fi
shift 3
if [ "$1" = "nopasswd-cmd" ]; then
  stdin_data="$(cat)"
  echo "nopasswd stdin_len=${#stdin_data} lc_all=$LC_ALL lang=$LANG"
  exit 0
fi
if [ -z "$SUDO_ASKPASS" ] || [ ! -x "$SUDO_ASKPASS" ]; then
  echo "missing executable SUDO_ASKPASS" >&2
  exit 2
fi
attempt=1
authed=0
while [ "$attempt" -le 3 ]; do
  pw="$("$SUDO_ASKPASS")"
  rc=$?
  if [ "$rc" -ne 0 ]; then
    echo "sudo: no password was provided" >&2
    exit 1
  fi
  if [ "$pw" = "correct-horse-99!" ]; then
    authed=1
    break
  fi
  attempt=$((attempt + 1))
done
if [ "$authed" -ne 1 ]; then
  echo "localized-auth-fail-non-english" >&2
  exit 1
fi
if [ "$1" = "child-auth-prose-fail" ]; then
  echo "psql: FATAL: password authentication failure; incorrect password" >&2
  exit 1
fi
if [ "$1" = "sleep-long" ]; then
  sleep 10
  exit 0
fi
if [ "$1" = "burst-24k" ]; then
  awk 'BEGIN{for(i=1;i<=384;i++) printf "OUT-%04d-0123456789abcdef0123456789abcdef0123456789abcdef\n", i; print "OUT-TAIL-MARKER"}'
  awk 'BEGIN{for(i=1;i<=128;i++) printf "ERR-%04d-0123456789abcdef0123456789abcdef0123456789abcdef\n", i; print "ERR-TAIL-MARKER"}' >&2
  exit 0
fi
# Verify dangerous env vars were stripped, LC_ALL=C forced, stdin is /dev/null,
# and password echoes are scrubbed on both stdout and stderr.
stdin_data="$(cat)"
echo "argv=$* stdin_len=${#stdin_data} lc_all=$LC_ALL teamhub=$TEAMHUB_TOKEN dyld=$DYLD_INSERT_LIBRARIES leaked=$pw"
echo "stderr-b64=$(printf '%s' "$pw" | base64)" >&2
exit 0
`
	if err := os.WriteFile(mockSudo, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}

	t.Setenv("TEAMHUB_TOKEN", "should-not-leak")
	t.Setenv("DYLD_INSERT_LIBRARIES", "/tmp/evil.dylib")
	t.Setenv("LC_ALL", "zh_CN.UTF-8")

	const computerID = "comp_local_mac_1"
	bridge := &takeoverBridge{
		secret:                   "0123456789abcdef0123456789abcdef",
		privilegedExecSudoPath:   mockSudo,
		privilegedExecComputerID: computerID,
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

	argv := []string{"networksetup", "-setdnsservers", "Wi-Fi", "1.1.1.1"}
	digest := PrivilegedExecCommandDigest(computerID, argv, tmpDir)

	// 1. Mismatched computer_id -> 409 COMPUTER_MISMATCH.
	recWrongHost := sendReq(map[string]any{
		"decision_id":          "dec_wrong_host",
		"computer_id":          "comp_other_host",
		"argv":                 argv,
		"cwd":                  tmpDir,
		"command_digest":       PrivilegedExecCommandDigest("comp_other_host", argv, tmpDir),
		"requires_password":    false,
		"exec_timeout_seconds": 10,
	})
	if recWrongHost.Code != http.StatusConflict || !strings.Contains(recWrongHost.Body.String(), "COMPUTER_MISMATCH") {
		t.Fatalf("wrong computer_id HTTP %d body=%s, want 409 COMPUTER_MISMATCH", recWrongHost.Code, recWrongHost.Body.String())
	}

	// 2. Password containing newline -> 400 INVALID_REQUEST.
	recNewlinePW := sendReq(map[string]any{
		"decision_id":          "dec_nl",
		"computer_id":          computerID,
		"argv":                 argv,
		"cwd":                  tmpDir,
		"command_digest":       digest,
		"requires_password":    true,
		"password_b64":         base64.StdEncoding.EncodeToString([]byte("line1\nline2")),
		"exec_timeout_seconds": 10,
	})
	if recNewlinePW.Code != http.StatusBadRequest {
		t.Fatalf("newline password HTTP %d, want 400: %s", recNewlinePW.Code, recNewlinePW.Body.String())
	}

	// 3. Wrong password -> structurally detected auth_failed regardless of stderr locale/prose.
	recWrong := sendReq(map[string]any{
		"decision_id":          "dec_1",
		"computer_id":          computerID,
		"argv":                 argv,
		"cwd":                  tmpDir,
		"command_digest":       digest,
		"requires_password":    true,
		"password_b64":         base64.StdEncoding.EncodeToString([]byte("wrong-pw-123")),
		"exec_timeout_seconds": 10,
	})
	if recWrong.Code != http.StatusOK {
		t.Fatalf("wrong password HTTP %d: %s", recWrong.Code, recWrong.Body.String())
	}
	var wrongRes privilegedExecResponse
	if err := json.Unmarshal(recWrong.Body.Bytes(), &wrongRes); err != nil {
		t.Fatal(err)
	}
	if wrongRes.Outcome != "auth_failed" || wrongRes.ErrorCode != "INVALID_PASSWORD" {
		t.Fatalf("expected structural auth_failed, got %+v", wrongRes)
	}

	// 4. Correct password + child exits 1 printing "incorrect password" -> exec_failed (NEVER auth_failed!).
	childFailArgv := []string{"child-auth-prose-fail"}
	recChildFail := sendReq(map[string]any{
		"decision_id":          "dec_child_fail",
		"computer_id":          computerID,
		"argv":                 childFailArgv,
		"cwd":                  tmpDir,
		"command_digest":       PrivilegedExecCommandDigest(computerID, childFailArgv, tmpDir),
		"requires_password":    true,
		"password_b64":         base64.StdEncoding.EncodeToString([]byte("correct-horse-99!")),
		"exec_timeout_seconds": 10,
	})
	if recChildFail.Code != http.StatusOK {
		t.Fatalf("child fail HTTP %d: %s", recChildFail.Code, recChildFail.Body.String())
	}
	var childFailRes privilegedExecResponse
	if err := json.Unmarshal(recChildFail.Body.Bytes(), &childFailRes); err != nil {
		t.Fatal(err)
	}
	if childFailRes.Outcome != "exec_failed" || childFailRes.ErrorCode != "EXEC_FAILED" {
		t.Fatalf("expected exec_failed for child auth prose failure, got %+v", childFailRes)
	}

	// 5. NOPASSWD rule: askpass never invoked, child stdin is /dev/null (0 bytes), zero password leaked.
	noPassArgv := []string{"nopasswd-cmd"}
	recNoPass := sendReq(map[string]any{
		"decision_id":          "dec_nopasswd",
		"computer_id":          computerID,
		"argv":                 noPassArgv,
		"cwd":                  tmpDir,
		"command_digest":       PrivilegedExecCommandDigest(computerID, noPassArgv, tmpDir),
		"requires_password":    true,
		"password_b64":         base64.StdEncoding.EncodeToString([]byte("secret-never-sent")),
		"exec_timeout_seconds": 10,
	})
	if recNoPass.Code != http.StatusOK {
		t.Fatalf("nopasswd HTTP %d: %s", recNoPass.Code, recNoPass.Body.String())
	}
	var noPassRes privilegedExecResponse
	if err := json.Unmarshal(recNoPass.Body.Bytes(), &noPassRes); err != nil {
		t.Fatal(err)
	}
	if noPassRes.Outcome != "succeeded" || !strings.Contains(noPassRes.Output, "stdin_len=0") || !strings.Contains(noPassRes.Output, "lc_all=C") {
		t.Fatalf("unexpected nopasswd result: %+v", noPassRes)
	}

	// 6. Digest mismatch -> 409 COMMAND_DIGEST_MISMATCH.
	recBadDigest := sendReq(map[string]any{
		"decision_id":          "dec_2",
		"computer_id":          computerID,
		"argv":                 argv,
		"cwd":                  tmpDir,
		"command_digest":       strings.Repeat("a", 64),
		"requires_password":    true,
		"password_b64":         base64.StdEncoding.EncodeToString([]byte("correct-horse-99!")),
		"exec_timeout_seconds": 10,
	})
	if recBadDigest.Code != http.StatusConflict {
		t.Fatalf("digest mismatch HTTP %d, want 409: %s", recBadDigest.Code, recBadDigest.Body.String())
	}

	// 7. Correct password -> succeeded, scrubbed stdout+stderr, LC_ALL=C, stdin /dev/null, defer sudo -k ran.
	recOK := sendReq(map[string]any{
		"decision_id":          "dec_3",
		"computer_id":          computerID,
		"argv":                 argv,
		"cwd":                  tmpDir,
		"command_digest":       digest,
		"requires_password":    true,
		"password_b64":         base64.StdEncoding.EncodeToString([]byte("correct-horse-99!")),
		"exec_timeout_seconds": 10,
	})
	if recOK.Code != http.StatusOK {
		t.Fatalf("success HTTP %d: %s", recOK.Code, recOK.Body.String())
	}
	var okRes privilegedExecResponse
	if err := json.Unmarshal(recOK.Body.Bytes(), &okRes); err != nil {
		t.Fatal(err)
	}
	if okRes.Outcome != "succeeded" || okRes.ExitCode != 0 {
		t.Fatalf("expected succeeded exit 0, got %+v", okRes)
	}
	if strings.Contains(okRes.Output, "correct-horse-99!") ||
		strings.Contains(okRes.Output, base64.StdEncoding.EncodeToString([]byte("correct-horse-99!"))) {
		t.Fatalf("password leaked into output: %q", okRes.Output)
	}
	if strings.Contains(okRes.Output, "should-not-leak") || strings.Contains(okRes.Output, "evil.dylib") {
		t.Fatalf("protected env leaked into child: %q", okRes.Output)
	}
	if !strings.Contains(okRes.Output, "leaked=[REDACTED]") || !strings.Contains(okRes.Output, "stdin_len=0") || !strings.Contains(okRes.Output, "lc_all=C") {
		t.Fatalf("expected redacted marker, stdin_len=0, and lc_all=C in output: %q", okRes.Output)
	}
	kBytes, err := os.ReadFile(kLog)
	if err != nil || !strings.Contains(string(kBytes), "k-cleanup") {
		t.Fatalf("expected defer sudo -k cleanup, log=%q err=%v", string(kBytes), err)
	}

	// 8. Fast-exiting command emitting >24 KiB on stdout + stderr drains completely without truncation.
	burstArgv := []string{"burst-24k"}
	recBurst := sendReq(map[string]any{
		"decision_id":          "dec_burst",
		"computer_id":          computerID,
		"argv":                 burstArgv,
		"cwd":                  tmpDir,
		"command_digest":       PrivilegedExecCommandDigest(computerID, burstArgv, tmpDir),
		"requires_password":    true,
		"password_b64":         base64.StdEncoding.EncodeToString([]byte("correct-horse-99!")),
		"exec_timeout_seconds": 10,
	})
	if recBurst.Code != http.StatusOK {
		t.Fatalf("burst HTTP %d: %s", recBurst.Code, recBurst.Body.String())
	}
	var burstRes privilegedExecResponse
	if err := json.Unmarshal(recBurst.Body.Bytes(), &burstRes); err != nil {
		t.Fatal(err)
	}
	if burstRes.Outcome != "succeeded" || burstRes.ExitCode != 0 {
		t.Fatalf("burst outcome = %+v, want succeeded/0", burstRes)
	}
	if !strings.Contains(burstRes.Output, "OUT-0001-") || !strings.Contains(burstRes.Output, "OUT-TAIL-MARKER") {
		t.Fatalf("fast-exiting >24 KiB stdout was truncated prematurely: len=%d tail=%q", len(burstRes.Output), burstRes.Output[max(0, len(burstRes.Output)-200):])
	}

	// 9. Timeout kills process group and returns exec_timeout.
	slowArgv := []string{"sleep-long"}
	recTimeout := sendReq(map[string]any{
		"decision_id":          "dec_4",
		"computer_id":          computerID,
		"argv":                 slowArgv,
		"cwd":                  tmpDir,
		"command_digest":       PrivilegedExecCommandDigest(computerID, slowArgv, tmpDir),
		"requires_password":    true,
		"password_b64":         base64.StdEncoding.EncodeToString([]byte("correct-horse-99!")),
		"exec_timeout_seconds": 5,
	})
	if recTimeout.Code != http.StatusOK {
		t.Fatalf("timeout HTTP %d: %s", recTimeout.Code, recTimeout.Body.String())
	}
	var timeoutRes privilegedExecResponse
	if err := json.Unmarshal(recTimeout.Body.Bytes(), &timeoutRes); err != nil {
		t.Fatal(err)
	}
	if timeoutRes.Outcome != "exec_timeout" || timeoutRes.ErrorCode != "EXEC_TIMEOUT" {
		t.Fatalf("expected exec_timeout, got %+v", timeoutRes)
	}
}

func TestPrivilegedExecFailClosedAndBufferAndCleanupSafety(t *testing.T) {
	t.Parallel()
	// 1. Fail closed when bridge has no ComputerID configured.
	unconfigured := &takeoverBridge{secret: "0123456789abcdef0123456789abcdef"}
	dir := t.TempDir()
	argv := []string{"/usr/bin/true"}
	body, err := json.Marshal(map[string]any{
		"decision_id":          "dec_unconfigured",
		"computer_id":          "comp_any",
		"argv":                 argv,
		"cwd":                  dir,
		"command_digest":       PrivilegedExecCommandDigest("comp_any", argv, dir),
		"requires_password":    false,
		"exec_timeout_seconds": 5,
	})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/privileged-exec", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+unconfigured.secret)
	rec := httptest.NewRecorder()
	unconfigured.ServeHTTP(rec, req)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "COMPUTER_MISMATCH") {
		t.Fatalf("unconfigured bridge HTTP %d body=%s, want 409 COMPUTER_MISMATCH", rec.Code, rec.Body.String())
	}

	// 2. boundedScrubbedBuffer preserves valid text after an early non-UTF-8 byte.
	buf := newBoundedScrubbedBuffer(16)
	buf.Append([]byte{0xff, 'o', 'k', '!', ' ', 'h', 'e', 'l', 'l', 'o', ' ', 'w', 'o', 'r', 0xe4, 0xb8, 0xad})
	got := buf.String()
	if !strings.Contains(got, "ok! hello wor") || !strings.Contains(got, "[output truncated]") {
		t.Fatalf("boundedScrubbedBuffer dropped valid text after non-UTF-8 byte: %q", got)
	}

	// 3. askpassSession.Cleanup never deadlocks even when called immediately with no reader.
	for i := 0; i < 20; i++ {
		pw := []byte("ephemeral-pw")
		sess, err := startAskpassSession(pw)
		if err != nil {
			t.Fatal(err)
		}
		sess.Cleanup()
	}

	// 4. resolveSanitizedExecutable ignores binaries only present in ambient PATH.
	fakeBin := filepath.Join(dir, "ambient-only-tool")
	if err := os.WriteFile(fakeBin, []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := resolveSanitizedExecutable("ambient-only-tool"); err == nil {
		t.Fatal("resolveSanitizedExecutable should not resolve binaries outside sanitized system PATH")
	}
}
