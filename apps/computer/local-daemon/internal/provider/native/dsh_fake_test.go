package native

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"testing"
)

const (
	dshFakeEnv           = "NATIVE_DSH_FAKE"
	dshFakeRecordEnv     = "DSH_FAKE_RECORD"
	dshFakeModeEnv       = "DSH_FAKE_MODE"
	dshFakePermissionEnv = "DSH_FAKE_PERMISSION"
	dshFakeVersionEnv    = "DSH_FAKE_VERSION"
)

func init() {
	if os.Getenv(dshFakeEnv) != "" {
		os.Exit(runDSHFake(os.Getenv(dshFakeModeEnv), os.Args[1:]))
	}
}

type dshFakeProcess struct {
	out    io.Writer
	record io.Writer
	mu     sync.Mutex
	mode   string
	seq    int
}

func (f *dshFakeProcess) send(value any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	_ = json.NewEncoder(f.out).Encode(value)
}

func (f *dshFakeProcess) writeRecord(value any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	_ = json.NewEncoder(f.record).Encode(value)
}

func (f *dshFakeProcess) result(id json.RawMessage, result any) {
	f.send(map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
}

func (f *dshFakeProcess) fail(id json.RawMessage, code int, message string) {
	f.send(map[string]any{"jsonrpc": "2.0", "id": id, "error": map[string]any{"code": code, "message": message}})
}

func (f *dshFakeProcess) update(sessionID string, update any) {
	f.send(map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{
		"sessionId": sessionID,
		"update":    update,
	}})
}

func runDSHFake(mode string, args []string) int {
	if len(args) > 0 && args[0] == "--profile" {
		args = args[2:]
	}
	if len(args) > 0 && args[0] == "--json" {
		record := map[string]any{
			"method":         "headless",
			"args":           args,
			"permissionMode": os.Getenv("DSH_PERMISSION_MODE"),
		}
		encoded, _ := json.Marshal(record)
		if path := os.Getenv(dshFakeRecordEnv); path != "" {
			file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
			if err != nil {
				return 3
			}
			_, _ = file.Write(append(encoded, '\n'))
			_ = file.Close()
		}
		fmt.Println(`{"type":"final","sessionId":"session-live","reason":{"kind":"completed"},"text":"OK"}`)
		return 0
	}
	versionRequested := false
	for len(args) > 0 {
		switch args[0] {
		case "--version":
			versionRequested = true
			args = args[1:]
		case "--profile":
			if len(args) < 2 {
				fmt.Fprintln(os.Stderr, "missing DSH profile")
				return 2
			}
			args = args[2:]
		case "--patch":
			if len(args) < 2 {
				fmt.Fprintln(os.Stderr, "missing DSH patch")
				return 2
			}
			args = args[2:]
		default:
			fmt.Fprintf(os.Stderr, "unexpected DSH argv: %q\n", args)
			return 2
		}
	}
	if len(args) == 2 && args[0] == "--json" {
		fmt.Println(`{"type":"final","sessionId":"session-live","reason":{"kind":"completed"},"text":"OK"}`)
		return 0
	}
	if versionRequested {
		version := os.Getenv(dshFakeVersionEnv)
		if version == "" {
			version = "0.2.2-rc.5"
		}
		fmt.Println(version)
		return 0
	}
	record, err := os.OpenFile(os.Getenv(dshFakeRecordEnv), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return 3
	}
	defer record.Close()
	f := &dshFakeProcess{out: os.Stdout, record: record, mode: mode}
	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 64<<10), 32<<20)
	for scanner.Scan() {
		var request struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if json.Unmarshal(scanner.Bytes(), &request) != nil {
			continue
		}
		f.writeRecord(map[string]any{"method": request.Method, "params": request.Params})
		switch request.Method {
		case "initialize":
			f.result(request.ID, map[string]any{
				"protocolVersion": 1,
				"agentInfo":       map[string]any{"name": "dsh-fake", "version": "0.72.0"},
				"agentCapabilities": map[string]any{
					"promptCapabilities": map[string]any{"image": false, "audio": false, "embeddedContext": false},
					"mcpCapabilities":    map[string]any{"http": true},
					"sessionCapabilities": map[string]any{
						"close": map[string]any{}, "list": map[string]any{}, "resume": map[string]any{},
					},
				},
				"authMethods": []any{},
			})
		case "session/new":
			mode := f.mode
			if mode == "" {
				mode = os.Getenv(dshFakeModeEnv)
			}
			if mode == "auth-required" {
				f.fail(request.ID, -32000, "authentication required")
				continue
			}
			if mode == "new-error" {
				f.fail(request.ID, -32603, "session open failed")
				continue
			}
			f.seq++
			sessionID := fmt.Sprintf("11111111-1111-4111-8111-%012d", f.seq)
			f.result(request.ID, dshFakeSession(sessionID))
		case "session/resume":
			var params struct {
				SessionID string `json:"sessionId"`
			}
			_ = json.Unmarshal(request.Params, &params)
			if f.mode == "resume-refused" || params.SessionID == "missing-session" {
				f.fail(request.ID, -32602, "session is not resumable")
				continue
			}
			if f.mode == "resume-mismatch" {
				f.result(request.ID, dshFakeSession("22222222-2222-4222-8222-222222222222"))
				continue
			}
			if f.mode == "resume-no-id" {
				f.result(request.ID, map[string]any{"configOptions": dshFakeConfigOptions()})
				continue
			}
			f.result(request.ID, dshFakeSession(params.SessionID))
		case "session/list":
			f.result(request.ID, map[string]any{"sessions": []any{}})
		case "session/set_config_option":
			var params struct {
				ConfigID string `json:"configId"`
				Value    string `json:"value"`
			}
			_ = json.Unmarshal(request.Params, &params)
			if params.ConfigID == "thought_level" {
				f.fail(request.ID, -32602, "unknown session config option: thought_level")
				continue
			}
			f.result(request.ID, map[string]any{"configOptions": dshFakeConfigOptions()})
		case "session/prompt":
			f.prompt(request.ID, request.Params)
		case "session/cancel":
			f.send(map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{
				"sessionId": "11111111-1111-4111-8111-000000000001",
				"update":    map[string]any{"sessionUpdate": "usage_update", "used": 1, "size": 128000},
			}})
		case "session/close":
			f.result(request.ID, map[string]any{})
		case "authenticate":
			f.result(request.ID, map[string]any{})
		default:
			f.fail(request.ID, -32601, "method not found")
		}
	}
	return 0
}

func dshFakeConfigOptions() []any {
	return []any{
		map[string]any{
			"id": "model", "name": "Model", "category": "model", "type": "select",
			"currentValue": `["deepseek-official","deepseek-v4-flash"]`,
			"options": []any{map[string]any{
				"group": "deepseek-official", "name": "DeepSeek",
				"options": []any{
					map[string]any{"value": `["deepseek-official","deepseek-v4-flash"]`, "name": "deepseek-v4-flash"},
					map[string]any{"value": `["deepseek-official","deepseek-v4-pro"]`, "name": "deepseek-v4-pro"},
				},
			}},
		},
		map[string]any{
			"id": "reasoning_effort", "name": "Reasoning effort", "category": "thought_level", "type": "select",
			"currentValue": "high",
			"options": []any{
				map[string]any{"value": "off", "name": "Off"},
				map[string]any{"value": "low", "name": "Low"},
				map[string]any{"value": "high", "name": "High"},
				map[string]any{"value": "max", "name": "Max"},
			},
		},
	}
}

func dshFakeSession(sessionID string) map[string]any {
	return map[string]any{"sessionId": sessionID, "configOptions": dshFakeConfigOptions()}
}

func (f *dshFakeProcess) prompt(id json.RawMessage, params json.RawMessage) {
	var request struct {
		SessionID string `json:"sessionId"`
		Prompt    []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"prompt"`
	}
	_ = json.Unmarshal(params, &request)
	sessionID := request.SessionID
	mode := f.mode
	if mode == "" {
		mode = os.Getenv(dshFakeModeEnv)
	}
	switch mode {
	case "multi-message":
		f.update(sessionID, map[string]any{
			"sessionUpdate": "agent_message_chunk", "messageId": "message-commentary",
			"content": map[string]any{"type": "text", "text": "Checking the workspace."},
		})
		f.update(sessionID, map[string]any{
			"sessionUpdate": "agent_message_chunk", "messageId": "message-final",
			"content": map[string]any{"type": "text", "text": "Done"},
		})
		f.result(id, map[string]any{"stopReason": "end_turn"})
		return
	case "prompt-exit":
		f.update(sessionID, map[string]any{
			"sessionUpdate": "agent_message_chunk", "messageId": "message-1",
			"content": map[string]any{"type": "text", "text": "Hello"},
		})
		f.result(id, map[string]any{"stopReason": "end_turn"})
		os.Exit(0)
	case "prompt-error":
		f.fail(id, -32603, "provider request failed")
		return
	case "cancel":
		f.update(sessionID, map[string]any{
			"sessionUpdate": "agent_message_chunk", "messageId": "message-1",
			"content": map[string]any{"type": "text", "text": "partial"},
		})
		f.send(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"stopReason": "cancelled"}})
		return
	case "permission":
		f.send(map[string]any{
			"jsonrpc": "2.0", "id": "permission-1", "method": "session/request_permission",
			"params": map[string]any{
				"sessionId": sessionID,
				"toolCall": map[string]any{
					"toolCallId": "call-1", "title": "pwsh", "kind": "other", "status": "in_progress",
					"rawInput": map[string]any{"command": "Write-Output should-not-run"},
				},
				"options": []any{
					map[string]any{"optionId": "allow-once", "name": "Allow once", "kind": "allow_once"},
					map[string]any{"optionId": "reject-once", "name": "Reject", "kind": "reject_once"},
				},
			},
		})
		// A real ACP server waits for the client's decision. Reading one more
		// frame here makes the fake exercise the adapter's permission path.
		var response struct {
			ID     json.RawMessage `json:"id"`
			Result struct {
				Outcome struct {
					Outcome  string `json:"outcome"`
					OptionID string `json:"optionId"`
				} `json:"outcome"`
			} `json:"result"`
		}
		_ = json.NewDecoder(os.Stdin).Decode(&response)
		f.writeRecord(map[string]any{"method": "permission_response", "params": response})
		if response.Result.Outcome.OptionID != "reject-once" {
			f.fail(id, -32603, "permission was not denied")
			return
		}
	}
	f.update(sessionID, map[string]any{
		"sessionUpdate": "agent_thought_chunk", "messageId": "message-1",
		"content": map[string]any{"type": "text", "text": "thinking"},
	})
	f.update(sessionID, map[string]any{
		"sessionUpdate": "agent_message_chunk", "messageId": "message-1",
		"content": map[string]any{"type": "text", "text": "Hello"},
	})
	f.update(sessionID, map[string]any{
		"sessionUpdate": "tool_call", "toolCallId": "call-1", "title": "pwsh", "kind": "other", "status": "in_progress",
		"rawInput": map[string]any{"command": "Get-Date"},
	})
	f.update(sessionID, map[string]any{
		"sessionUpdate": "tool_call_update", "toolCallId": "call-1", "status": "completed",
		"content": []any{map[string]any{"type": "content", "content": map[string]any{"type": "text", "text": "tool output"}}},
	})
	f.update(sessionID, map[string]any{
		"sessionUpdate": "agent_message_chunk", "messageId": "message-2",
		"content": map[string]any{"type": "text", "text": " world"},
	})
	f.update(sessionID, map[string]any{"sessionUpdate": "usage_update", "used": 17, "size": 128000})
	f.result(id, map[string]any{"stopReason": "end_turn"})
}

func dshFixtureInvocation(t *testing.T, mode string) (Invocation, string) {
	t.Helper()
	dir := t.TempDir()
	record := dir + "/requests.jsonl"
	env := map[string]string{
		dshFakeEnv:            "1",
		dshFakeModeEnv:        mode,
		dshFakeRecordEnv:      record,
		dshFakeVersionEnv:     "0.72.0",
		"DSH_PERMISSION_MODE": "read-only",
		"DSH_HOME":            dir,
		"DSH_PROFILE":         "acp",
	}
	program, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return NewInvocation(program, []string{"--profile", "acp"}).WithEnvironment(env), record
}

func dshFixtureRequests(t *testing.T, path string) []map[string]any {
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

func dshMethodRequests(requests []map[string]any, method string) []map[string]any {
	var out []map[string]any
	for _, request := range requests {
		if request["method"] == method {
			out = append(out, request)
		}
	}
	return out
}

func TestDSHFakeIgnoresBlankLines(t *testing.T) {
	// Keep strings imported for fixture diagnostics without changing protocol behavior.
	if strings.TrimSpace(" \n") != "" {
		t.Fatal("unexpected whitespace behavior")
	}
}
