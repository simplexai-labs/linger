package native

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	customACPFakeEnv       = "NATIVE_CUSTOM_ACP_FAKE"
	customACPFakeRecordEnv = "CUSTOM_ACP_FAKE_RECORD"
	customACPFakeMetaEnv   = "CUSTOM_ACP_FAKE_META"
	customACPFakePIDEnv    = "CUSTOM_ACP_FAKE_PID_FILE"
	customACPFakeGateEnv   = "CUSTOM_ACP_FAKE_GATE"
)

func init() {
	if mode := os.Getenv(customACPFakeEnv); mode != "" {
		os.Exit(runCustomACPFake(mode, os.Args[1:]))
	}
}

type customACPFake struct {
	mode      string
	out       sync.Mutex
	record    *os.File
	answers   chan map[string]any
	closed    chan struct{}
	cancelCh  chan customACPCancelEvent
	cancelErr sync.Mutex
	canceled  bool
}

type customACPCancelEvent struct {
	hasID bool
	id    json.RawMessage
}

func (f *customACPFake) send(value any) {
	encoded, _ := json.Marshal(value)
	f.out.Lock()
	defer f.out.Unlock()
	_, _ = os.Stdout.Write(append(encoded, '\n'))
}

func (f *customACPFake) result(id json.RawMessage, result any) {
	f.send(map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
}

func (f *customACPFake) fail(id json.RawMessage, code int, message string) {
	f.send(map[string]any{"jsonrpc": "2.0", "id": id, "error": map[string]any{"code": code, "message": message}})
}

func (f *customACPFake) update(sessionID string, update map[string]any) {
	f.send(map[string]any{
		"jsonrpc": "2.0",
		"method":  "session/update",
		"params":  map[string]any{"sessionId": sessionID, "update": update},
	})
}

func runCustomACPFake(mode string, args []string) int {
	if pidFile := os.Getenv(customACPFakePIDEnv); pidFile != "" {
		_ = os.WriteFile(pidFile, []byte(strconv.Itoa(os.Getpid())+"\n"), 0o600)
	}
	if metaFile := os.Getenv(customACPFakeMetaEnv); metaFile != "" {
		envSnapshot := map[string]string{}
		for _, entry := range os.Environ() {
			if key, val, ok := strings.Cut(entry, "="); ok {
				envSnapshot[key] = val
			}
		}
		cwd, _ := os.Getwd()
		encoded, _ := json.Marshal(map[string]any{
			"args": args,
			"cwd":  cwd,
			"env":  envSnapshot,
			"pid":  os.Getpid(),
		})
		_ = os.WriteFile(metaFile, encoded, 0o600)
	}
	f := &customACPFake{
		mode:     mode,
		answers:  make(chan map[string]any, 4),
		closed:   make(chan struct{}),
		cancelCh: make(chan customACPCancelEvent, 4),
	}
	if recordFile := os.Getenv(customACPFakeRecordEnv); recordFile != "" {
		f.record, _ = os.OpenFile(recordFile, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
		defer func() {
			if f.record != nil {
				_ = f.record.Close()
			}
		}()
	}

	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 1<<20), 1<<20)
	for scanner.Scan() {
		line := append([]byte(nil), scanner.Bytes()...)
		var rawMap map[string]json.RawMessage
		if json.Unmarshal(line, &rawMap) != nil {
			close(f.closed)
			return 3
		}
		_, hasID := rawMap["id"]
		var frame struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params map[string]any  `json:"params"`
			Result map[string]any  `json:"result"`
		}
		if json.Unmarshal(line, &frame) != nil {
			close(f.closed)
			return 3
		}
		if f.record != nil {
			rec, _ := json.Marshal(map[string]any{
				"method": frame.Method,
				"hasId":  hasID,
				"id":     frame.ID,
				"params": frame.Params,
			})
			_, _ = f.record.Write(append(rec, '\n'))
		}
		if frame.Method == "" {
			f.answers <- frame.Result
			continue
		}
		f.handle(frame.ID, hasID, frame.Method, frame.Params)
	}
	close(f.closed)
	return 0
}

func (f *customACPFake) handle(id json.RawMessage, hasID bool, method string, params map[string]any) {
	switch method {
	case "initialize":
		if f.mode == "init-hang" {
			<-f.closed
			return
		}
		if f.mode == "bad-protocol" {
			f.result(id, map[string]any{"protocolVersion": 99, "agentInfo": map[string]any{"name": "FakeOpenCode", "version": "0.0.1"}})
			return
		}
		f.result(id, map[string]any{
			"protocolVersion": 1,
			"agentInfo":       map[string]any{"name": "FakeOpenCode", "version": "1.2.3"},
			"agentCapabilities": map[string]any{
				"loadSession": true,
				"sessionCapabilities": map[string]any{
					"list":   map[string]any{},
					"resume": map[string]any{},
				},
			},
		})
	case "session/new", "session/load", "session/resume":
		if f.mode == "auth-required" {
			f.fail(id, acpAuthRequired, "Authentication required")
			return
		}
		sessionID := "custom-session-1"
		if existing, ok := params["sessionId"].(string); ok && existing != "" {
			sessionID = existing
		}
		f.result(id, map[string]any{
			"sessionId": sessionID,
			"configOptions": []any{
				map[string]any{"id": "model", "category": "model", "currentValue": "default-model"},
				map[string]any{"id": "mode", "category": "mode", "currentValue": "build"},
			},
		})
	case "session/set_config_option":
		value, _ := params["value"].(string)
		if f.mode == "model-not-offered" || value == "bad-model" {
			f.fail(id, -32602, "Unknown model: "+value)
			return
		}
		f.result(id, map[string]any{"configOptions": []any{}})
	case "session/prompt":
		sessionID, _ := params["sessionId"].(string)
		go f.runPrompt(id, sessionID)
	case "session/cancel":
		// Mimic opencode acp: reject session/cancel with an "id" as -32601.
		if f.mode == "cancel-notification-only" && hasID {
			f.fail(id, -32601, "Method not found: session/cancel is notification-only")
		} else if hasID && f.mode != "cancel-hang" {
			f.result(id, map[string]any{})
		}
		select {
		case f.cancelCh <- customACPCancelEvent{hasID: hasID, id: id}:
		default:
		}
	default:
		if hasID {
			f.fail(id, -32601, fmt.Sprintf("method not found: %s", method))
		}
	}
}

func (f *customACPFake) runPrompt(id json.RawMessage, sessionID string) {
	if gate := os.Getenv(customACPFakeGateEnv); gate != "" {
		_ = os.WriteFile(gate+".started", []byte(strconv.Itoa(os.Getpid())), 0o600)
	}
	switch f.mode {
	case "cancel-notification-only":
		f.update(sessionID, map[string]any{
			"sessionUpdate": "agent_message_chunk",
			"content":       map[string]any{"type": "text", "text": "working..."},
		})
		select {
		case ev := <-f.cancelCh:
			if !ev.hasID {
				f.result(id, map[string]any{"stopReason": "cancelled"})
				return
			}
			// Wait for stream close if caller sent a request instead of notification.
			<-f.closed
		case <-f.closed:
		}
		return
	case "cancel-request":
		f.update(sessionID, map[string]any{
			"sessionUpdate": "agent_message_chunk",
			"content":       map[string]any{"type": "text", "text": "waiting cancel..."},
		})
		select {
		case <-f.cancelCh:
			f.result(id, map[string]any{"stopReason": "cancelled"})
		case <-f.closed:
		}
		return
	case "cancel-hang":
		f.update(sessionID, map[string]any{
			"sessionUpdate": "agent_message_chunk",
			"content":       map[string]any{"type": "text", "text": "hanging..."},
		})
		// Intentionally ignore cancel and stdin EOF to prove process-tree kill & reap.
		time.Sleep(time.Minute)
		return
	case "turn-with-usage":
		f.update(sessionID, map[string]any{
			"sessionUpdate": "agent_message_chunk",
			"content":       map[string]any{"type": "text", "text": "Hello with usage"},
		})
		f.result(id, map[string]any{
			"stopReason": "end_turn",
			"usage": map[string]any{
				"inputTokens":      10,
				"outputTokens":     5,
				"thoughtTokens":    2,
				"cachedReadTokens": 3,
			},
		})
		return
	default:
		// Full streaming turn WITHOUT usage (proves custom ACP does not fail when usage is omitted).
		f.update(sessionID, map[string]any{
			"sessionUpdate": "agent_thought_chunk",
			"content":       map[string]any{"type": "text", "text": "Checking files"},
		})
		f.update(sessionID, map[string]any{
			"sessionUpdate": "plan",
			"entries":       []any{map[string]any{"content": "Inspect workspace", "status": "in_progress"}},
		})
		f.update(sessionID, map[string]any{
			"sessionUpdate": "tool_call",
			"toolCallId":    "tc-1",
			"name":          "bash",
			"title":         "ls",
			"kind":          "execute",
			"status":        "pending",
			"rawInput":      map[string]any{"command": "ls"},
		})
		f.send(map[string]any{
			"jsonrpc": "2.0",
			"id":      701,
			"method":  "session/request_permission",
			"params": map[string]any{
				"sessionId": sessionID,
				"toolCall": map[string]any{
					"toolCallId": "tc-1",
					"name":       "bash",
					"kind":       "execute",
					"rawInput":   map[string]any{"command": "ls"},
				},
				"options": []any{
					map[string]any{"optionId": "deny", "kind": "reject_once"},
					map[string]any{"optionId": "allow", "kind": "allow_once"},
				},
			},
		})
		select {
		case <-f.answers:
		case <-f.closed:
			return
		}
		f.update(sessionID, map[string]any{
			"sessionUpdate": "tool_call_update",
			"toolCallId":    "tc-1",
			"status":        "completed",
			"content":       []any{map[string]any{"type": "content", "content": map[string]any{"type": "text", "text": "README.md"}}},
		})
		f.update(sessionID, map[string]any{
			"sessionUpdate": "agent_message_chunk",
			"content":       map[string]any{"type": "text", "text": "Found "},
		})
		f.update(sessionID, map[string]any{
			"sessionUpdate": "agent_message_chunk",
			"content":       map[string]any{"type": "text", "text": "README.md"},
		})
		f.result(id, map[string]any{"stopReason": "end_turn"})
	}
}
