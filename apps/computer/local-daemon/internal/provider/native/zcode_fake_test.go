package native

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/platform/privatefs"
)

const (
	zcodeFakeEnv       = "NATIVE_ZCODE_FAKE"
	zcodeFakeModeEnv   = "ZCODE_FAKE_MODE"
	zcodeFakeRecordEnv = "ZCODE_FAKE_RECORD"
)

type zcodeFakeServer struct {
	out    io.Writer
	record io.Writer
	mu     sync.Mutex
	mode   string
	seq    int
	flowed bool
}

func (f *zcodeFakeServer) send(value any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	_ = json.NewEncoder(f.out).Encode(value)
}

func (f *zcodeFakeServer) recordRequest(id json.RawMessage, method string, params json.RawMessage) {
	f.mu.Lock()
	defer f.mu.Unlock()
	_ = json.NewEncoder(f.record).Encode(map[string]any{"id": id, "method": method, "params": params})
}

func (f *zcodeFakeServer) result(id json.RawMessage, result any) {
	f.send(map[string]any{"id": id, "result": result})
}

func (f *zcodeFakeServer) fail(id json.RawMessage, code int, message string) {
	f.send(map[string]any{"id": id, "error": map[string]any{"code": code, "message": message}})
}

func (f *zcodeFakeServer) event(sessionID string, event map[string]any) {
	f.send(map[string]any{"method": "session/event", "params": map[string]any{"sessionId": sessionID, "eventSeq": f.seq, "events": []any{event}}})
}

func (f *zcodeFakeServer) sessionEvent(sessionID, kind string, payload any) {
	if f.mode == "half-frame" || f.mode == "sticky" {
		return
	}
	f.seq++
	f.event(sessionID, map[string]any{
		"eventId": fmt.Sprintf("evt-%d", f.seq), "sessionId": sessionID, "turnId": "turn-1",
		"seq": f.seq, "timestamp": time.Now().UnixMilli(), "type": kind, "payload": payload,
	})
}

func (f *zcodeFakeServer) frame(sessionID string, frame map[string]any) {
	f.send(map[string]any{"method": "v4/conversation/frame", "params": frame})
}

func (f *zcodeFakeServer) emitNormal(sessionID string) {
	if f.mode == "guide" || f.mode == "guide-rejected" {
		f.sessionEvent(sessionID, "turn.started", map[string]any{"turnId": "turn-1", "executionKind": "agent"})
		time.Sleep(time.Second)
		f.sessionEvent(sessionID, "turn.completed", map[string]any{"status": "success", "durationMs": 10})
		return
	}
	f.sessionEvent(sessionID, "turn.started", map[string]any{"turnId": "turn-1", "executionKind": "agent"})
	f.sessionEvent(sessionID, "part.delta", map[string]any{"messageId": "message-1", "partId": "part-1", "field": "reasoning", "delta": "thinking"})
	f.sessionEvent(sessionID, "part.delta", map[string]any{"messageId": "message-1", "partId": "part-2", "field": "text", "delta": "Hello"})
	f.sessionEvent(sessionID, "tool.updated", map[string]any{"toolCallId": "call-1", "toolName": "pwsh", "kind": "started", "input": map[string]any{"command": "Get-Date"}})
	if f.mode == "permission" || f.mode == "permission-resolve-failed" || f.mode == "permission-reverse" {
		if f.mode == "permission-reverse" {
			f.send(map[string]any{"id": "server-permission", "method": "interaction/requestPermission", "params": map[string]any{"requestId": "interaction-1", "toolCallId": "call-1", "toolName": "pwsh", "options": []any{map[string]any{"optionId": "allow-once", "kind": "allowOnce"}, map[string]any{"optionId": "deny", "kind": "deny"}}}})
		}
		f.sessionEvent(sessionID, "permission.requested", map[string]any{"requestId": "interaction-1", "toolCallId": "call-1", "toolName": "pwsh", "options": []any{map[string]any{"optionId": "allow-once", "kind": "allowOnce"}, map[string]any{"optionId": "deny", "kind": "deny"}}})
	}
	f.sessionEvent(sessionID, "tool.updated", map[string]any{"toolCallId": "call-1", "toolName": "pwsh", "kind": "result", "result": "tool output"})
	f.sessionEvent(sessionID, "part.delta", map[string]any{"messageId": "message-2", "partId": "part-3", "field": "text", "delta": " world"})
	f.sessionEvent(sessionID, "model.request.metrics", map[string]any{"requestId": "request-1", "providerId": "zai", "modelId": "glm-5.4", "durationMs": 10, "inputTokens": 100, "outputTokens": 20, "reasoningTokens": 5, "cacheReadTokens": 10, "cacheWriteTokens": 5})
	terminal, status := "turn.completed", "success"
	payload := map[string]any{"status": status, "durationMs": 10}
	if f.mode == "cancel" {
		time.Sleep(5 * time.Second)
		terminal, status = "turn.failed", "interrupted"
		payload["status"] = status
	}
	if f.mode == "turn-failed" {
		terminal = "turn.failed"
		payload = map[string]any{"status": "failed", "errorCode": "model_service_error", "error": "provider refused the request", "durationMs": 10}
	}
	f.sessionEvent(sessionID, terminal, payload)
}

func runZCodeFake(mode string) int {
	for len(os.Args) > 1 && strings.HasSuffix(os.Args[1], "zcode.cjs") {
		os.Args = append(os.Args[:1], os.Args[2:]...)
	}
	if len(os.Args) > 1 && os.Args[1] == "--version" {
		fmt.Println("0.18.3")
		return 0
	}
	for _, arg := range os.Args[1:] {
		if (arg == "--version" || arg == "login") && strings.Contains(strings.Join(os.Args[1:], " "), "app-server") {
			fmt.Fprintln(os.Stderr, "app-server must not be passed to version or login")
			return 2
		}
	}
	for len(os.Args) > 1 && (os.Args[1] == "app-server" || os.Args[1] == "--stdio" || os.Args[1] == "--surface" || os.Args[1] == "terminal") {
		os.Args = append(os.Args[:1], os.Args[2:]...)
	}
	record, err := os.OpenFile(os.Getenv(zcodeFakeRecordEnv), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return 3
	}
	defer record.Close()
	f := &zcodeFakeServer{out: os.Stdout, record: record, mode: mode}
	if mode == "normal" || mode == "guide" || mode == "permission" || mode == "cancel" || mode == "turn-failed" {
		dataRoot := os.Getenv("ZCODE_DATA_BASE_DIR")
		if dataRoot != "" {
			if err := os.MkdirAll(filepath.Join(dataRoot, ".zcode", "cli", "db"), 0o700); err != nil {
				return 3
			}
			if err := os.WriteFile(filepath.Join(dataRoot, ".zcode", "cli", "db", "db.sqlite"), []byte("fixture"), 0o600); err != nil {
				return 3
			}
		}
	}
	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 64<<10), zcodeMaxFrameBytes)
	for scanner.Scan() {
		var request struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
			Result json.RawMessage `json:"result"`
		}
		if json.Unmarshal(scanner.Bytes(), &request) != nil {
			continue
		}
		f.recordRequest(request.ID, request.Method, request.Params)
		if len(request.Result) > 0 {
			f.mu.Lock()
			_ = json.NewEncoder(f.record).Encode(map[string]any{"id": request.ID, "method": "", "result": request.Result})
			f.mu.Unlock()
		}
		if request.Method == "" {
			continue
		}
		var params map[string]any
		_ = json.Unmarshal(request.Params, &params)
		switch request.Method {
		case "v4/connection/flow":
			f.mu.Lock()
			f.flowed = true
			f.mu.Unlock()
			f.result(request.ID, map[string]any{})
		case "v4/command":
			f.command(request.ID, params)
		case "session/subscribe":
			sessionID := fmt.Sprint(params["sessionId"])
			f.result(request.ID, map[string]any{"sessionId": sessionID, "eventSeq": 0, "events": []any{}})
		case "session/read":
			snapshot := zcodeFakeSnapshot(fmt.Sprint(params["sessionId"]))
			if f.mode == "permission" || f.mode == "permission-resolve-failed" || f.mode == "permission-reverse" {
				snapshot["projection"].(map[string]any)["pendingPermissions"] = []any{map[string]any{
					"requestId": "interaction-1", "toolCallId": "call-1", "toolName": "pwsh",
					"input":   map[string]any{"command": "Get-Date"},
					"options": []any{map[string]any{"optionId": "allow-once", "kind": "allowOnce"}, map[string]any{"optionId": "deny", "kind": "deny"}},
				}}
			}
			f.result(request.ID, snapshot)
			if mode == "half-frame" || mode == "sticky" {
				go func() {
					time.Sleep(250 * time.Millisecond)
					if mode == "half-frame" {
						_, _ = io.WriteString(f.out, "{\"method\":\"session/event\",\"params\":")
						_ = os.Stdout.Sync()
						os.Exit(0)
					}
					encoded, _ := json.Marshal(map[string]any{"method": "startup/storageState", "params": map[string]any{"schemaVersion": 1}})
					_, _ = io.WriteString(f.out, string(encoded)+"\n"+string(encoded)+"\n")
					_ = os.Stdout.Sync()
					os.Exit(0)
				}()
			}
		case "session/resume":
			if mode == "resume-refused" || params["sessionId"] == "missing-session" {
				f.fail(request.ID, -32603, "project.session-lineage-invalid")
				continue
			}
			f.result(request.ID, zcodeFakeSnapshot(fmt.Sprint(params["sessionId"])))
			if mode == "guide" || mode == "guide-rejected" {
				go f.emitNormal(fmt.Sprint(params["sessionId"]))
			}
		case "session/stop":
			f.result(request.ID, map[string]any{"completed": true})
		default:
			f.fail(request.ID, -32601, "method not found")
		}
	}
	return 0
}

func (f *zcodeFakeServer) command(id json.RawMessage, params map[string]any) {
	kind := fmt.Sprint(params["type"])
	payload, _ := params["payload"].(map[string]any)
	commandID := fmt.Sprint(params["commandId"])
	commandResult := func(result map[string]any) {
		if f.mode == "direct-envelope" || f.mode == "direct-probe-preferences" {
			f.result(id, result)
			return
		}
		key := map[string]any{"sessionId": params["sessionId"], "commandId": commandID}
		if f.mode == "command-key-mismatch" {
			key["commandId"] = "other-command"
		}
		if f.mode == "command-session-mismatch" {
			key["sessionId"] = "sess_other"
		}
		f.result(id, map[string]any{"results": []any{map[string]any{
			"key": key, "result": result,
		}}})
	}
	switch kind {
	case "createSession":
		f.mu.Lock()
		flowed := f.flowed
		f.mu.Unlock()
		if !flowed {
			commandResult(map[string]any{"commandId": commandID, "status": "rejected", "reasonCode": "flow_required", "revisionAtDecision": 0})
			return
		}
		if f.mode == "auth-required" {
			commandResult(map[string]any{"commandId": commandID, "status": "failed", "reasonCode": "fault.authentication.required", "revisionAtDecision": 0})
			return
		}
		f.seq++
		sessionID := fmt.Sprintf("sess_fake_%012d", f.seq)
		result := map[string]any{"type": "createSession", "sessionId": sessionID}
		f.send(map[string]any{"id": "server-runtime-prefs", "method": "session/requestRuntimePreferences", "params": map[string]any{"sessionId": sessionID, "scope": "runtime-materialization"}})
		commandResult(map[string]any{"commandId": commandID, "status": "accepted", "revisionAtDecision": 0, "result": result})
	case "sendText":
		sessionID := fmt.Sprint(params["sessionId"])
		delivery := fmt.Sprint(payload["requestedDelivery"])
		if f.mode == "guide-rejected" && delivery == "guide" || delivery != "guide" && delivery != "startNow" {
			commandResult(map[string]any{"commandId": commandID, "status": "rejected", "reasonCode": "fault.command.notAccepted", "revisionAtDecision": 0})
			return
		}
		if f.mode == "resume-send-mismatch" {
			commandResult(map[string]any{"commandId": commandID, "status": "accepted", "revisionAtDecision": 1, "result": map[string]any{"type": "inputAccepted", "sessionId": "sess_other", "delivery": delivery, "inputId": "resume-1"}})
			return
		}
		commandResult(map[string]any{"commandId": commandID, "status": "accepted", "revisionAtDecision": 1, "result": map[string]any{"type": "inputAccepted", "delivery": delivery, "inputId": "resume-1"}})
		if delivery == "guide" {
			f.sessionEvent(sessionID, "turn.steerQueued", map[string]any{"inputId": "guide-1", "delivery": "guide"})
		} else if f.mode == "normal" || f.mode == "direct-envelope" || f.mode == "guide" || f.mode == "guide-rejected" || f.mode == "permission" || f.mode == "permission-resolve-failed" || f.mode == "permission-reverse" || f.mode == "cancel" || f.mode == "turn-failed" {
			go f.emitNormal(sessionID)
		}
	case "resolveInteraction":
		if f.mode == "permission-resolve-failed" {
			commandResult(map[string]any{"commandId": commandID, "status": "failed", "reasonCode": "fault.command.executionFailed", "message": "permission resolution failed", "revisionAtDecision": 1})
			return
		}
		commandResult(map[string]any{"commandId": commandID, "status": "accepted", "revisionAtDecision": 1, "result": map[string]any{"type": "resolveInteraction", "sessionId": params["sessionId"], "resolvedBy": map[string]any{"clientId": "fake"}}})
	default:
		f.fail(id, -32601, "unsupported command")
	}
}

func zcodeFakeSnapshot(sessionID string) map[string]any {
	messages := []any{}
	if os.Getenv("ZCODE_FAKE_HISTORY") == "1" {
		messages = append(messages, map[string]any{
			"info":  map[string]any{"messageId": "old-message", "sessionId": sessionID, "role": "assistant"},
			"parts": []any{map[string]any{"type": "text", "messageId": "old-message", "text": "OLD_HISTORY_MUST_NOT_REPLAY"}},
		})
	}
	return map[string]any{
		"protocol": map[string]any{"name": "ZCode Protocol", "version": 1},
		"session":  map[string]any{"sessionId": sessionID, "title": "fake", "mode": "build", "status": "idle", "workspace": map[string]any{"workspacePath": os.Getenv("ZCODE_FAKE_WORKSPACE"), "workspaceKey": os.Getenv("ZCODE_FAKE_WORKSPACE")}},
		"runtime":  map[string]any{"stateRevision": 1, "eventSeq": 0},
		"settings": map[string]any{
			"model": map[string]any{"available": []any{
				map[string]any{"ref": map[string]any{"providerId": "zai", "modelId": "glm-5.4"}, "label": "GLM 5.4", "contextWindow": 200000, "reasoning": map[string]any{"levels": []any{map[string]any{"value": "high", "label": "High"}}, "defaultLevel": "high"}},
				map[string]any{"ref": map[string]any{"providerId": "zai", "modelId": "glm-5.3"}, "label": "GLM 5.3"},
			}},
			"thoughtLevel": map[string]any{"enabled": true, "current": "high", "available": []any{map[string]any{"value": "high", "label": "High"}}},
			"mode":         map[string]any{"current": "build"},
		},
		"projection": map[string]any{"sessionId": sessionID, "status": "idle", "mode": "build", "contextWindow": 200000, "pendingPermissions": []any{}, "activeToolCalls": []any{}},
		"messages":   messages, "slashCommands": []any{},
	}
}

func zcodeFixtureInvocation(t *testing.T, mode string) (Invocation, string) {
	t.Helper()
	t.Setenv("PATH", filepath.Dir(os.Args[0])+string(os.PathListSeparator)+os.Getenv("PATH"))
	dir := t.TempDir()
	record := dir + `/requests.jsonl`
	program, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	entry := filepath.Join(filepath.Dir(program), "resources", "glm", "zcode.cjs")
	if err := os.MkdirAll(filepath.Dir(entry), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(entry, []byte("fixture\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	childEnv := map[string]string{
		fixtureEnvKey: "zcode", zcodeFakeEnv: "1", zcodeFakeModeEnv: mode, zcodeFakeRecordEnv: record,
		"PATH": dir + string(os.PathListSeparator) + os.Getenv("PATH"), "SystemRoot": os.Getenv("SystemRoot"), "WINDIR": os.Getenv("WINDIR"),
		"ZCODE_BUILTIN_PROVIDER_CONFIG_FILE":     dir + `/builtin.json`,
		"ZCODE_PERSONAL_PROVIDER_CONFIG_FILE":    dir + `/fixture-home/personal.json`,
		"ZCODE_FAKE_DEBUG":                       "1",
		"ZCODE_PERSONAL_PROVIDER_CONFIG_FIXTURE": "1",
	}
	if err := zcodeEnsurePrivateDir(filepath.Join(dir, "fixture-home")); err != nil {
		t.Fatal(err)
	}
	if err := privatefs.WriteFile(filepath.Join(dir, "fixture-home", "personal.json"), []byte(`{"fixture":true}`), false); err != nil {
		t.Fatal(err)
	}
	inv := NewInvocation(program, []string{entry, "app-server", "--stdio", "--surface", "terminal"}).WithEnvironment(childEnv)
	return inv, record
}

func zcodeFixtureRequests(t *testing.T, path string) []map[string]any {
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

func zcodeMethodRequests(requests []map[string]any, method string) []map[string]any {
	var out []map[string]any
	for _, request := range requests {
		if request["method"] == method {
			out = append(out, request)
		}
	}
	return out
}

func TestZCodeFakeIgnoresBlankLines(t *testing.T) {
	if strings.TrimSpace(" \n") != "" {
		t.Fatal("unexpected whitespace behavior")
	}
}
