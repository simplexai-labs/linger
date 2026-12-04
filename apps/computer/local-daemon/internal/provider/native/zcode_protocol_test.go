package native

import (
	"context"
	"encoding/json"
	"io"
	"testing"
	"time"
)

func TestZCodeRequestIDNormalizesStringAndNumber(t *testing.T) {
	for _, raw := range []string{`"1"`, `1`} {
		if got := zcodeRequestID(json.RawMessage(raw)); got != "1" {
			t.Fatalf("zcodeRequestID(%s) = %q, want 1", raw, got)
		}
	}
}

func TestZCodeCommandResponseRejectsMismatchedIdentity(t *testing.T) {
	sessionID := "sess_requested"
	for _, testCase := range []struct {
		name      string
		commandID string
		sessionID *string
	}{
		{name: "command id", commandID: "other-command", sessionID: &sessionID},
		{name: "session id", commandID: "command-1", sessionID: func() *string { value := "sess_other"; return &value }()},
		{name: "missing session", commandID: "command-1"},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			raw, err := json.Marshal(map[string]any{"results": []any{map[string]any{
				"key":    map[string]any{"commandId": testCase.commandID, "sessionId": testCase.sessionID},
				"result": map[string]any{"commandId": "command-1", "status": "accepted"},
			}}})
			if err != nil {
				t.Fatal(err)
			}
			response, err := zcodeDecodeCommandResponse(raw)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := response.result("command-1", &sessionID); err == nil {
				t.Fatal("expected mismatched command identity to fail")
			}
		})
	}
}

func TestZCodeCommandResponseAcceptsMatchingIdentity(t *testing.T) {
	sessionID := "sess_requested"
	raw, err := json.Marshal(map[string]any{"results": []any{map[string]any{
		"key":    map[string]any{"commandId": "command-1", "sessionId": sessionID},
		"result": map[string]any{"commandId": "command-1", "status": "accepted"},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	response, err := zcodeDecodeCommandResponse(raw)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := response.result("command-1", &sessionID); err != nil {
		t.Fatal(err)
	}
}

func TestZCodeCommandResponseAcceptsDirectEnvelope(t *testing.T) {
	sessionID := "sess_requested"
	raw := json.RawMessage(`{"commandId":"command-1","status":"accepted","revisionAtDecision":0,"result":{"type":"inputAccepted","sessionId":"sess_requested","delivery":"guide"}}`)
	response, err := zcodeDecodeCommandResponse(raw)
	if err != nil {
		t.Fatal(err)
	}
	result, err := response.result("command-1", &sessionID)
	if err != nil {
		t.Fatal(err)
	}
	if result.Result == nil || result.Result.Delivery != "guide" {
		t.Fatalf("direct result = %+v", result)
	}
}

func TestZCodeCommandResponseRejectsMismatchedDirectIdentity(t *testing.T) {
	for _, raw := range []string{
		`{"commandId":"other-command","status":"accepted"}`,
		`{"commandId":"command-1","status":""}`,
	} {
		response, err := zcodeDecodeCommandResponse(json.RawMessage(raw))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := response.result("command-1", nil); err == nil {
			t.Fatalf("expected invalid direct result to fail: %s", raw)
		}
	}
}

func TestZCodeConnHandlerCanBeSetWhileServing(t *testing.T) {
	reader, writer := io.Pipe()
	conn := newZCodeConn(io.Discard, nil)
	served := make(chan struct{})
	go func() {
		conn.serve(reader)
		close(served)
	}()
	handled := make(chan struct{}, 1)
	conn.setHandle(func(zcodeFrame) error {
		handled <- struct{}{}
		return nil
	})
	if _, err := io.WriteString(writer, "{\"method\":\"session/event\",\"params\":{}}\n"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-handled:
	case <-time.After(time.Second):
		t.Fatal("frame handler was not called")
	}
	_ = writer.Close()
	select {
	case <-served:
	case <-time.After(time.Second):
		t.Fatal("protocol reader did not stop")
	}
}

func TestZCodeConnRoutesStringIDResponse(t *testing.T) {
	reader, writer := io.Pipe()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	conn := newZCodeConn(io.Discard, nil)
	go conn.serve(reader)
	go func() {
		_, _ = io.WriteString(writer, "{\"id\":\"1\",\"result\":{\"ok\":true}}\n")
	}()
	result, err := conn.call(ctx, "v4/connection/flow", map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	if string(result) != `{"ok":true}` {
		t.Fatalf("result = %s", result)
	}
}
