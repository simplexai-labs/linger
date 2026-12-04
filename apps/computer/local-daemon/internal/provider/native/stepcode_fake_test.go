package native

import (
	"bufio"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	stepcodeFakeEnv       = "NATIVE_STEPCODE_FAKE"
	stepcodeFakeRecordEnv = "STEPCODE_FAKE_RECORD"
	stepcodeFakeModeEnv   = "STEPCODE_FAKE_MODE"
	stepcodeFakeArgsEnv   = "STEPCODE_FAKE_ARGS"
)

func init() {
	if os.Getenv(stepcodeFakeEnv) != "" {
		args := os.Args[1:]
		for len(args) > 0 && strings.HasPrefix(args[0], "-test.") {
			args = args[1:]
		}
		if len(args) > 0 && strings.HasSuffix(args[0], "step.js") {
			args = args[1:]
		}
		if len(args) == 1 && args[0] == "--version" {
			fmt.Println("1.0.1")
			os.Exit(0)
		}
		os.Exit(runStepcodeFake(os.Getenv(stepcodeFakeModeEnv), args))
	}
}

type stepcodeFake struct {
	out    io.Writer
	record io.Writer
	mu     sync.Mutex
	mode   string
	seq    int64
	query  string
}

func (f *stepcodeFake) send(frame stepcodeFrame) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if frame.Kind == "event" {
		f.seq++
		frame.Sequence = &f.seq
		frame.ID = fmt.Sprintf("evt_%d", f.seq)
	} else if frame.Kind == "response" {
		frame.ID = "res_" + frame.ReplyTo
	}
	encoded, err := encodeStepcodeFrame(frame)
	if err != nil {
		return err
	}
	n, err := f.out.Write(encoded)
	if err == nil && n != len(encoded) {
		err = io.ErrShortWrite
	}
	return err
}

func (f *stepcodeFake) response(id, replyTo string, payload any) error {
	encoded, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	return f.send(stepcodeFrame{Kind: "response", ID: id, ReplyTo: replyTo, Payload: encoded})
}

func (f *stepcodeFake) failure(id, replyTo, code, message string) error {
	return f.send(stepcodeFrame{Kind: "response", ID: id, ReplyTo: replyTo, Error: &stepcodeError{Code: code, Message: message}})
}

func (f *stepcodeFake) event(method string, payload any) error {
	encoded, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	return f.send(stepcodeFrame{Kind: "event", ID: "evt", Method: method, Payload: encoded})
}

func (f *stepcodeFake) writeRecord(value any) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return json.NewEncoder(f.record).Encode(value)
}

func runStepcodeFake(mode string, args []string) int {
	if authPath := os.Getenv("STEPCODE_AUTH_PATH"); authPath != "" {
		if err := os.MkdirAll(filepath.Dir(authPath), 0o700); err != nil {
			fmt.Fprintln(os.Stderr, "create fake auth directory:", err)
			return 6
		}
	}
	if len(args) > 0 && strings.HasSuffix(args[0], "step.js") {
		args = args[1:]
	}
	if len(args) == 1 && args[0] == "--version" {
		fmt.Println("1.0.1")
		return 0
	}
	record, err := os.OpenFile(os.Getenv(stepcodeFakeRecordEnv), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return 3
	}
	defer record.Close()
	if err := (&stepcodeFake{record: record}).writeRecord(map[string]any{"argv": args, "env": stepcodeFakeSelectedEnv()}); err != nil {
		fmt.Fprintln(os.Stderr, "record fake launch:", err)
		return 4
	}
	f := &stepcodeFake{out: os.Stdout, record: record, mode: mode}
	if runtime.GOOS == "windows" {
		// Keep the fixture's protocol writes independent from Go test output
		// and from antivirus scans triggered by a newly created executable.
		time.Sleep(50 * time.Millisecond)
	}
	reader := bufio.NewReader(os.Stdin)
	decoder := newStepcodeDecoder(reader)
	for {
		frame, err := decoder.next()
		if err != nil {
			if err == io.EOF || err == io.ErrUnexpectedEOF {
				return 0
			}
			fmt.Fprintln(os.Stderr, "decode fake request:", err)
			return 5
		}
		_ = f.writeRecord(map[string]any{"method": frame.Method, "id": frame.ID, "payload": frame.Payload})
		if frame.Kind == "response" {
			continue
		}
		if frame.Kind != "request" {
			continue
		}
		switch frame.Method {
		case "initialize":
			_ = f.response("res_"+frame.ID, frame.ID, map[string]any{
				"runtimeVersion": "step", "selectedProtocol": 1,
				"capabilities": []string{"streaming-input", "sdk-tools", "permission-callback", "hooks", "sessions"},
				"limits":       map[string]any{"maxFrameBytes": stepcodeMaxFrame, "maxConcurrentQueries": 1},
			})
		case "runtime.supported_models":
			if f.mode == "auth-required" {
				_ = f.response("res_"+frame.ID, frame.ID, []any{
					map[string]any{"id": "step/step-5-preview", "provider": "step", "model": "step-5-preview", "displayName": "Step 5 Preview"},
				})
			} else {
				_ = f.response("res_"+frame.ID, frame.ID, []any{
					map[string]any{"id": "step/step-5-preview", "provider": "step", "model": "step-5-preview", "displayName": "Step 5 Preview"},
					map[string]any{"id": "step/step-3.7-flash", "provider": "step", "model": "step-3.7-flash", "displayName": "Step 3.7 Flash"},
				})
			}
		case "runtime.account_info":
			if f.mode == "auth-required" || f.mode == "query-auth-required" {
				_ = f.response("res_"+frame.ID, frame.ID, map[string]any{
					"llama.cpp": map[string]any{"configured": false},
					"step":      map[string]any{"configured": false},
				})
			} else {
				_ = f.response("res_"+frame.ID, frame.ID, map[string]any{
					"llama.cpp": map[string]any{"configured": false},
					"step":      map[string]any{"configured": true, "source": "stored"},
				})
			}
		case "query.start":
			if f.mode == "resume-refused" {
				_ = f.failure("res_"+frame.ID, frame.ID, "SESSION_NOT_FOUND", "session not found")
				continue
			}
			f.query = "q_1"
			_ = f.response("res_"+frame.ID, frame.ID, map[string]any{"queryId": f.query, "sessionId": "019a5f7e-7aa0-7a52-8f29-000000000001"})
			if f.mode == "cancel" {
				_ = f.event("query.message", map[string]any{"queryId": f.query, "message": map[string]any{
					"type": "stream_event", "session_id": "019a5f7e-7aa0-7a52-8f29-000000000001", "event": map[string]any{"type": "content_block_delta", "delta": map[string]any{"type": "text_delta", "text": "partial"}},
				}})
				continue
			}
			_ = f.event("query.message", map[string]any{"queryId": f.query, "message": map[string]any{
				"type": "system", "subtype": "init", "session_id": "019a5f7e-7aa0-7a52-8f29-000000000001",
				"cwd": mustGetenv("STEPCODE_FAKE_CWD"), "model": "step/step-5-preview", "permissionMode": "default",
				"tools": []string{"read_file", "run_command"}, "mcp_servers": []any{},
			}})
			if f.mode == "query-auth-required" {
				_ = f.event("query.message", map[string]any{"queryId": f.query, "message": map[string]any{
					"type": "status", "session_id": "019a5f7e-7aa0-7a52-8f29-000000000001", "status": "authentication_required",
					"detail": "Sign-in is required.",
				}})
				_ = f.event("query.message", map[string]any{"queryId": f.query, "message": map[string]any{
					"type": "result", "subtype": "error_during_execution", "is_error": true, "session_id": "019a5f7e-7aa0-7a52-8f29-000000000001",
					"errorCode": "AUTHENTICATION_REQUIRED", "errors": []string{"Sign-in is required."}, "duration_ms": 1,
				}})
				continue
			}
			f.prompt(frame.ID, decoder)
		case "query.interrupt":
			_ = f.response("res_"+frame.ID, frame.ID, map[string]any{"interrupted": true})
			_ = f.event("query.message", map[string]any{"queryId": f.query, "message": map[string]any{
				"type": "result", "subtype": "error_during_execution", "is_error": true, "errors": []string{"interrupted"},
				"duration_ms": 1, "session_id": "019a5f7e-7aa0-7a52-8f29-000000000001",
			}})
		default:
			_ = f.failure("res_"+frame.ID, frame.ID, "METHOD_NOT_FOUND", "method not found")
		}
	}
}

func (f *stepcodeFake) prompt(_ string, _ *stepcodeDecoder) {
	sessionID := "019a5f7e-7aa0-7a52-8f29-000000000001"
	if strings.HasPrefix(f.mode, "permission") {
		if err := f.send(stepcodeFrame{Kind: "request", ID: "permission-1", Method: "permission.request", Session: sessionID, Payload: json.RawMessage(`{"toolName":"run_command","input":{"command":"Write-Output should-not-run"},"toolUseId":"call-1","timeoutMs":60000}`)}); err != nil {
			return
		}
		// The adapter replies on the same connection. The main loop reads it;
		// this branch only emits the deterministic outcome after a short delay.
		time.Sleep(300 * time.Millisecond)
		if f.mode == "permission-allow" {
			f.emitPromptEvents(sessionID)
		} else if f.mode == "permission-denied-success" {
			_ = f.event("query.message", map[string]any{"queryId": f.query, "message": map[string]any{
				"type": "permission_denied", "session_id": sessionID, "tool_name": "run_command", "message": "denied",
			}})
			_ = f.event("query.message", map[string]any{"queryId": f.query, "message": map[string]any{
				"type": "result", "subtype": "success", "is_error": false, "session_id": sessionID,
				"result": "Hello world", "duration_ms": 1,
			}})
		} else {
			_ = f.event("query.message", map[string]any{"queryId": f.query, "message": map[string]any{
				"type": "permission_denied", "session_id": sessionID, "tool_name": "run_command", "message": "denied",
			}})
			_ = f.event("query.message", map[string]any{"queryId": f.query, "message": map[string]any{
				"type": "result", "subtype": "error_during_execution", "is_error": true, "errors": []string{"permission denied"}, "duration_ms": 1,
			}})
		}
		time.Sleep(300 * time.Millisecond)
		return
	}
	f.emitPromptEvents(sessionID)
}

func (f *stepcodeFake) emitPromptEvents(sessionID string) {
	_ = f.event("query.message", map[string]any{"queryId": f.query, "message": map[string]any{
		"type": "stream_event", "session_id": sessionID, "event": map[string]any{"type": "content_block_delta", "delta": map[string]any{"type": "thinking_delta", "thinking": "thinking"}},
	}})
	_ = f.event("query.message", map[string]any{"queryId": f.query, "message": map[string]any{
		"type": "stream_event", "session_id": sessionID, "event": map[string]any{"type": "content_block_delta", "delta": map[string]any{"type": "text_delta", "text": "Hello"}},
	}})
	assistant := map[string]any{
		"id": "msg_1", "role": "assistant", "model": "step/step-5-preview", "stopReason": "toolUse",
		"content": []any{
			map[string]any{"type": "thinking", "thinking": "thinking"},
			map[string]any{"type": "text", "text": "Hello"},
			map[string]any{"type": "tool_use", "id": "call-1", "name": "run_command", "input": map[string]any{"command": "Get-Date"}},
		},
		"usage": map[string]any{"input_tokens": 21, "output_tokens": 7, "cache_read_input_tokens": 13, "cache_creation_input_tokens": 5},
	}
	for range 2 {
		_ = f.event("query.message", map[string]any{"queryId": f.query, "message": map[string]any{
			"type": "assistant", "session_id": sessionID, "message": assistant,
		}})
	}
	_ = f.event("query.message", map[string]any{"queryId": f.query, "message": map[string]any{
		"type": "user", "session_id": sessionID, "message": map[string]any{"role": "user", "content": []any{
			map[string]any{"type": "tool_result", "tool_use_id": "call-1", "content": "tool output", "is_error": false},
		}},
	}})
	finalAssistant := map[string]any{
		"id": "msg_2", "role": "assistant", "model": "step/step-5-preview", "stopReason": "stop",
		"content": []any{map[string]any{"type": "text", "text": " world"}},
		"usage":   map[string]any{"input_tokens": 2, "output_tokens": 1},
	}
	_ = f.event("query.message", map[string]any{"queryId": f.query, "message": map[string]any{
		"type": "assistant", "session_id": sessionID, "message": finalAssistant,
	}})
	_ = f.event("query.message", map[string]any{"queryId": f.query, "message": map[string]any{
		"type": "result", "subtype": "success", "is_error": false, "session_id": sessionID,
		"result": "Hello world", "duration_ms": 12, "num_turns": 2,
	}})
	// The real host keeps its session alive until the client closes stdin.
	time.Sleep(250 * time.Millisecond)
}

func stepcodeFakeSelectedEnv() map[string]string {
	out := map[string]string{}
	for _, entry := range os.Environ() {
		key, value, ok := strings.Cut(entry, "=")
		if !ok {
			continue
		}
		if strings.HasPrefix(key, "STEP") || key == "ELECTRON_RUN_AS_NODE" {
			out[key] = value
		}
	}
	return out
}

func mustGetenv(key string) string { return os.Getenv(key) }

func stepcodeFixtureInvocation(t *testing.T, mode, cwd string) (Invocation, string) {
	t.Helper()
	dir := stepcodeTestTempDir(t)
	executable := stepcodeWriteFakeExecutable(t, dir)
	bundle := stepcodeWriteFakeBundle(t, dir)
	record := dir + "/requests.jsonl"
	sourceHome := dir + `\home`
	sourceStepcode := sourceHome + `\.stepcode`
	if err := os.MkdirAll(sourceStepcode, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{
		"auth.json":       `{"token":"source-token"}`,
		"step-login.json": `{"version":1,"accessToken":"source-token"}`,
		"config.toml":     "[approval]\npreset = 'ask'\n",
	} {
		if err := os.WriteFile(filepath.Join(sourceStepcode, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	env := map[string]string{
		stepcodeFakeEnv: "1", stepcodeFakeModeEnv: mode, stepcodeFakeRecordEnv: record,
		"HOME":                   sourceHome,
		"STEPCODE_FAKE_CWD":      cwd,
		"STEP_PERMISSION_PRESET": "full-access", "STEP_APPROVAL_MODE": "auto",
		"STEP_NON_INTERACTIVE_APPROVAL": "allow", "STEP_NON_INTERACTIVE_DENIAL": "continue", "STEP_AUTOPILOT": "1",
	}
	return StepcodeInvocationWithBundle(executable, bundle, env), record
}

func stepcodeTestTempDir(t *testing.T) string {
	t.Helper()
	base := os.Getenv("STEPCODE_TEST_TEMP")
	if base == "" {
		base = os.TempDir()
	}
	if err := os.MkdirAll(base, 0o700); err != nil {
		t.Fatal(err)
	}
	dir, err := os.MkdirTemp(base, "stepcode-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func stepcodeWriteFakeExecutable(t *testing.T, dir string) string {
	t.Helper()
	if os.PathSeparator != '\\' {
		t.Skip("Windows fixture executable is required")
	}
	// A regular file is enough for stat; the test binary is the real child.
	path := dir + `\StepCode.exe`
	if err := os.WriteFile(path, []byte("fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func stepcodeWriteFakeBundle(t *testing.T, dir string) string {
	t.Helper()
	path := dir + `\resources\server\node_modules\@step-harness\web\dist\bundle\step.js`
	if err := os.MkdirAll(dir+`\resources\server\node_modules\@step-harness\web\dist\bundle`, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func stepcodeRunInvocation(inv Invocation) Invocation {
	program, _ := os.Executable()
	out := inv
	out.Program = program
	return out
}

func stepcodeProbeInvocation(t *testing.T, inv Invocation) Invocation {
	t.Helper()
	dir := stepcodeTestTempDir(t)
	executable := stepcodeWriteFakeExecutable(t, dir)
	bundle := stepcodeWriteFakeBundle(t, dir)
	program, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	out := StepcodeInvocationWithBundle(executable, bundle, stepcodeEnvironmentMap(inv))
	out.Program = program
	return out
}

func stepcodeFixtureRequests(t *testing.T, path string) []map[string]any {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	var requests []map[string]any
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		var request map[string]any
		if err := json.Unmarshal(scanner.Bytes(), &request); err != nil {
			t.Fatal(err)
		}
		requests = append(requests, request)
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	return requests
}

func stepcodeMethodRequests(requests []map[string]any, method string) []map[string]any {
	var out []map[string]any
	for _, request := range requests {
		if request["method"] == method {
			out = append(out, request)
		}
	}
	return out
}

func stepcodeFrameBytes(t *testing.T, frame stepcodeFrame) []byte {
	t.Helper()
	encoded, err := encodeStepcodeFrame(frame)
	if err != nil {
		t.Fatal(err)
	}
	return encoded
}

func stepcodeTestFrame(t *testing.T, value any) stepcodeFrame {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return stepcodeFrame{Payload: encoded}
}

func stepcodeUint32(value uint32) []byte {
	out := make([]byte, 4)
	binary.BigEndian.PutUint32(out, value)
	return out
}

func stepcodeAssertEnv(t *testing.T, env map[string]string, want map[string]string) {
	t.Helper()
	for key, value := range want {
		if env[key] != value {
			t.Fatalf("environment %s = %q, want %q", key, env[key], value)
		}
	}
}

func stepcodeRecordArgv(record []map[string]any) []string {
	if len(record) == 0 {
		return nil
	}
	var out []string
	for _, value := range record[0]["argv"].([]any) {
		out = append(out, value.(string))
	}
	return out
}

func stepcodeRecordEnv(record []map[string]any) map[string]string {
	if len(record) == 0 {
		return nil
	}
	out := map[string]string{}
	for key, value := range record[0]["env"].(map[string]any) {
		out[key] = value.(string)
	}
	return out
}

func stepcodeContainsArg(args []string, flag, value string) bool {
	for index := 0; index+1 < len(args); index++ {
		if args[index] == flag && args[index+1] == value {
			return true
		}
	}
	return false
}

func stepcodeDrain(t *testing.T, run *Run) ([]Event, Outcome) {
	t.Helper()
	var events []Event
	timeout := time.After(15 * time.Second)
	for {
		select {
		case event, ok := <-run.Events:
			if !ok {
				outcome, ok := <-run.Outcome
				if !ok {
					t.Fatal("Stepcode outcome closed without a value")
				}
				return events, outcome
			}
			events = append(events, event)
		case <-timeout:
			t.Fatal("Stepcode run did not finish")
		}
	}
}
