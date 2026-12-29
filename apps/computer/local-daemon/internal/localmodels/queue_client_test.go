package localmodels

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestNewQueueClientSecurityValidation(t *testing.T) {
	if _, err := NewQueueClient(QueueClientConfig{BaseURL: "https://example.com", ExecutionKey: "exec"}); !errors.Is(err, ErrQueueNonLoopback) {
		t.Fatalf("non-loopback HTTPS error = %v, want ErrQueueNonLoopback", err)
	}
	if _, err := NewQueueClient(QueueClientConfig{BaseURL: "http://192.168.1.10:8080", ExecutionKey: "exec"}); !errors.Is(err, ErrQueueNonLoopback) {
		t.Fatalf("non-loopback IP error = %v, want ErrQueueNonLoopback", err)
	}
	if _, err := NewQueueClient(QueueClientConfig{BaseURL: "http://127.0.0.1:8080"}); err == nil {
		t.Fatal("expected error when both keys missing")
	}
	if _, err := NewQueueClient(QueueClientConfig{BaseURL: "http://127.0.0.1:8080", ExecutionKey: "same", AdminKey: "same"}); err == nil {
		t.Fatal("expected error when ExecutionKey == AdminKey")
	}

	// Exec-only client must fail closed on Drain.
	execOnly, err := NewQueueClient(QueueClientConfig{BaseURL: "http://127.0.0.1:8080", ExecutionKey: "exec-only"})
	if err != nil {
		t.Fatalf("NewQueueClient execOnly: %v", err)
	}
	if _, err := execOnly.Drain(t.Context(), QueueDrainModeDeferUntilIdle); !errors.Is(err, ErrQueueAdminKeyMissing) {
		t.Fatalf("Drain without AdminKey error = %v, want ErrQueueAdminKeyMissing", err)
	}
}

func TestQueueClientValidationAndWireFidelity(t *testing.T) {
	var (
		gotAuth        string
		gotSessionKey  string
		gotExecTimeout string
		gotContentLen  int64
		gotRawBody     []byte
		gotRawPath     string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/queue/invoke":
			gotAuth = r.Header.Get("Authorization")
			gotSessionKey = r.Header.Get("X-Queue-Session-Key")
			gotExecTimeout = r.Header.Get("X-Queue-Execution-Timeout-Seconds")
			gotContentLen = r.ContentLength
			gotRawBody, _ = io.ReadAll(r.Body)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"callId":"call/with/slash","status":"succeeded","output":{"ok":true}}`))
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.EscapedPath(), "/v1/queue/calls/"):
			gotRawPath = r.URL.EscapedPath()
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"callId":"call/with/slash","model":"local/qwen4","status":"succeeded","scheduling":{"tier":"realtime","priority":0},"effectiveScheduling":{"tier":"realtime","priority":0},"queuePosition":null,"queueAhead":null,"blockingParentCallId":null,"completion":{"callId":"call/with/slash","status":"succeeded","output":{"ok":true}},"createdAt":1.0,"admittedAt":1.1,"finishedAt":1.2}`))
		case r.Method == http.MethodGet && r.URL.Path == "/redirect":
			http.Redirect(w, r, "http://127.0.0.1:9999/other", http.StatusFound)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	client, err := NewQueueClient(QueueClientConfig{
		BaseURL:      srv.URL,
		ExecutionKey: "exec-secret",
		AdminKey:     "admin-secret",
	})
	if err != nil {
		t.Fatalf("NewQueueClient: %v", err)
	}

	// Submit must forbid blockingParentCallId.
	if _, err := client.Submit(t.Context(), QueueModelCall{
		CallID:               "sub-1",
		Model:                "local/qwen4",
		Input:                json.RawMessage(`{}`),
		Origin:               QueueCallOrigin{Source: "pi.chat", RequestRef: "r1"},
		Scheduling:           QueueScheduling{Tier: QueueTierInteractive, Priority: 10},
		BlockingParentCallID: "parent-1",
	}, QueueCallOptions{}); err == nil {
		t.Fatal("expected Submit to reject blockingParentCallId")
	}

	// SessionKey with reserved "__" prefix must be rejected locally.
	if _, err := client.Invoke(t.Context(), QueueModelCall{
		CallID:     "c1",
		Model:      "local/qwen4",
		Input:      json.RawMessage(`null`),
		Origin:     QueueCallOrigin{Source: "permission_judge", RequestRef: "r1"},
		Scheduling: QueueScheduling{Tier: QueueTierRealtime, Priority: 0},
	}, QueueCallOptions{SessionKey: "__internal"}); err == nil {
		t.Fatal("expected reserved sessionKey prefix to fail")
	}

	// Invoke with priority=0, input=null, embedded '/' in callId, session key, and execution timeout.
	res, err := client.Invoke(t.Context(), QueueModelCall{
		CallID:     "call/with/slash",
		Model:      "local/qwen4",
		Input:      json.RawMessage(`null`),
		Origin:     QueueCallOrigin{Source: "permission_judge", RequestRef: "req-1"},
		Scheduling: QueueScheduling{Tier: QueueTierRealtime, Priority: 0},
	}, QueueCallOptions{
		SessionKey:       "sess-alpha",
		ExecutionTimeout: 12500 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("Invoke: %v", err)
	}
	if res.Status != "succeeded" || string(res.Output) != `{"ok":true}` {
		t.Fatalf("unexpected invoke result: %+v", res)
	}
	if gotAuth != "Bearer exec-secret" {
		t.Fatalf("Authorization = %q, want Bearer exec-secret", gotAuth)
	}
	if gotSessionKey != "sess-alpha" {
		t.Fatalf("X-Queue-Session-Key = %q, want sess-alpha", gotSessionKey)
	}
	if gotExecTimeout != "12.5" {
		t.Fatalf("X-Queue-Execution-Timeout-Seconds = %q, want 12.5", gotExecTimeout)
	}
	if gotContentLen != int64(len(gotRawBody)) || gotContentLen <= 0 {
		t.Fatalf("ContentLength = %d, body len = %d", gotContentLen, len(gotRawBody))
	}
	var decoded map[string]any
	if err := json.Unmarshal(gotRawBody, &decoded); err != nil {
		t.Fatalf("unmarshal sent body: %v", err)
	}
	if _, hasInput := decoded["input"]; !hasInput || decoded["input"] != nil {
		t.Fatalf("expected explicit input:null, got %s", string(gotRawBody))
	}
	sched := decoded["scheduling"].(map[string]any)
	if _, hasPrio := sched["priority"]; !hasPrio || sched["priority"].(float64) != 0 {
		t.Fatalf("expected explicit priority:0, got %s", string(gotRawBody))
	}

	// Get must preserve single-segment escaping for embedded '/' in callId.
	snap, err := client.Get(t.Context(), "call/with/slash")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if gotRawPath != "/v1/queue/calls/call%2Fwith%2Fslash" {
		t.Fatalf("escaped path = %q, want /v1/queue/calls/call%%2Fwith%%2Fslash", gotRawPath)
	}
	if !snap.IsTerminal() || snap.Completion == nil || snap.Completion.Status != QueueStatusSucceeded {
		t.Fatalf("unexpected snapshot: %+v", snap)
	}

	// Redirect refusal: 302 must fail closed without following.
	if err := client.doJSON(t.Context(), http.MethodGet, "/redirect", "", "exec-secret", nil, nil, nil); err == nil {
		t.Fatal("expected redirect error")
	} else {
		var qe *QueueError
		if !errors.As(err, &qe) || qe.HTTPStatus != http.StatusFound {
			t.Fatalf("redirect err = %v, want QueueError(302)", err)
		}
	}
}

func TestQueueClientSSEStreamingAndEdgeCases(t *testing.T) {
	largeText := strings.Repeat("a", 128*1024) // > 64 KiB default bufio.Scanner limit!
	var mode atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch mode.Load() {
		case 0: // Healthy multi-chunk CRLF + large chunk + [DONE]
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			flusher := w.(http.Flusher)
			_, _ = w.Write([]byte(": keepalive\r\n\r\ndata: {\"delta\":\"hi\"}\r\n\r\n"))
			flusher.Flush()
			_, _ = fmt.Fprintf(w, "data: {\"delta\":%q}\n\ndata: [DONE]\n\n", largeText)
			flusher.Flush()
		case 1: // Mid-stream event: error (unknown)
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("event: error\ndata: {\"code\":\"unknown\",\"message\":\"lost backend\"}\n\n"))
		case 2: // Unexpected EOF before [DONE]
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("data: {\"delta\":\"partial\"}\n\n"))
		case 3: // Pre-stream HTTP 409 JSON error
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"error":{"code":"call_conflict","message":"different payload"}}`))
		}
	}))
	defer srv.Close()

	client, err := NewQueueClient(QueueClientConfig{BaseURL: srv.URL, ExecutionKey: "exec"})
	if err != nil {
		t.Fatalf("NewQueueClient: %v", err)
	}
	call := QueueModelCall{
		CallID:     "stream-1",
		Model:      "local/qwen4",
		Input:      json.RawMessage(`{"prompt":"hi"}`),
		Origin:     QueueCallOrigin{Source: "pi.chat", RequestRef: "req-1"},
		Scheduling: QueueScheduling{Tier: QueueTierInteractive, Priority: 10},
	}

	// Case 0: large event >128KiB + CRLF + [DONE].
	var chunks []string
	if err := client.Stream(t.Context(), call, QueueCallOptions{}, func(raw json.RawMessage) error {
		var obj struct{ Delta string }
		if err := json.Unmarshal(raw, &obj); err != nil {
			return err
		}
		chunks = append(chunks, obj.Delta)
		return nil
	}); err != nil {
		t.Fatalf("Stream case 0: %v", err)
	}
	if len(chunks) != 2 || chunks[0] != "hi" || len(chunks[1]) != len(largeText) {
		t.Fatalf("unexpected chunks: count=%d len0=%d len1=%d", len(chunks), len(chunks[0]), len(chunks[1]))
	}

	// Case 1: event: error with code=unknown sets Uncertain=true.
	mode.Store(1)
	err = client.Stream(t.Context(), call, QueueCallOptions{}, func(json.RawMessage) error { return nil })
	var qe *QueueError
	if !errors.As(err, &qe) || qe.Code != "unknown" || !qe.Uncertain {
		t.Fatalf("Stream case 1 err = %v, want QueueError(code=unknown, Uncertain=true)", err)
	}

	// Case 2: unexpected EOF before [DONE] MUST fail with ErrQueueUnexpectedEOF.
	mode.Store(2)
	if err := client.Stream(t.Context(), call, QueueCallOptions{}, func(json.RawMessage) error { return nil }); !errors.Is(err, ErrQueueUnexpectedEOF) {
		t.Fatalf("Stream case 2 err = %v, want ErrQueueUnexpectedEOF", err)
	}

	// Unterminated "data: [DONE]" without trailing blank line MUST also return ErrQueueUnexpectedEOF.
	if err := consumeQueueSSE(strings.NewReader("data: [DONE]"), nil); !errors.Is(err, ErrQueueUnexpectedEOF) {
		t.Fatalf("unterminated [DONE] err = %v, want ErrQueueUnexpectedEOF", err)
	}
	if err := consumeQueueSSE(strings.NewReader("data: [DONE]\n"), nil); !errors.Is(err, ErrQueueUnexpectedEOF) {
		t.Fatalf("single-newline [DONE] err = %v, want ErrQueueUnexpectedEOF", err)
	}
	// Oversized comment line must fail before unbounded buffering.
	oversizedComment := ":" + strings.Repeat("x", MaxQueueJSONBodyBytes+1024) + "\n\n"
	if err := consumeQueueSSE(strings.NewReader(oversizedComment), nil); err == nil {
		t.Fatal("expected oversized SSE comment line to fail")
	}

	// Unicode model/origin up to 256 runes must pass local validation (matching Python len(str)).
	unicodeModel := strings.Repeat("\u6a21", 200) // 600 UTF-8 bytes, 200 runes <= 256
	if err := ValidateQueueModelCall(QueueModelCall{
		CallID:     "unicode-1",
		Model:      unicodeModel,
		Input:      json.RawMessage(`{}`),
		Origin:     QueueCallOrigin{Source: "pi.chat", RequestRef: strings.Repeat("\u53c2", 200)},
		Scheduling: QueueScheduling{Tier: QueueTierInteractive, Priority: 10},
	}, false); err != nil {
		t.Fatalf("Unicode <=256 runes failed validation: %v", err)
	}

	// Case 3: pre-stream 409 JSON error.
	mode.Store(3)
	err = client.Stream(t.Context(), call, QueueCallOptions{}, func(json.RawMessage) error { return nil })
	if !errors.As(err, &qe) || qe.HTTPStatus != http.StatusConflict || qe.Code != "call_conflict" {
		t.Fatalf("Stream case 3 err = %v, want QueueError(409 call_conflict)", err)
	}
}

func TestQueueClientCancelAndWaitAndDispatchErrorShapes(t *testing.T) {
	var polls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/queue/calls/run-1/cancel":
			_, _ = w.Write([]byte(`{"callId":"run-1","canceled":true}`))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/queue/calls/run-1":
			n := polls.Add(1)
			if n < 3 {
				_, _ = w.Write([]byte(`{"callId":"run-1","model":"local/qwen4","status":"running","scheduling":{"tier":"interactive","priority":10},"effectiveScheduling":{"tier":"interactive","priority":10},"createdAt":1.0}`))
				return
			}
			_, _ = w.Write([]byte(`{"callId":"run-1","model":"local/qwen4","status":"canceled","scheduling":{"tier":"interactive","priority":10},"effectiveScheduling":{"tier":"interactive","priority":10},"completion":{"callId":"run-1","status":"canceled","error":"user_stop"},"createdAt":1.0,"finishedAt":2.0}`))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/queue/calls/unknown-1/cancel":
			_, _ = w.Write([]byte(`{"callId":"unknown-1","canceled":true}`))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/queue/calls/unknown-1":
			_, _ = w.Write([]byte(`{"callId":"unknown-1","model":"local/qwen4","status":"unknown","scheduling":{"tier":"interactive","priority":10},"effectiveScheduling":{"tier":"interactive","priority":10},"completion":{"callId":"unknown-1","status":"unknown","error":"engine_unconfirmed"},"createdAt":1.0,"finishedAt":2.0}`))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/queue/calls/missing-404/cancel":
			_, _ = w.Write([]byte(`{"callId":"missing-404","canceled":false}`))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/queue/calls/missing-404":
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":{"code":"not_found","message":"unknown callId"}}`))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/queue/dispatch":
			if r.Header.Get("X-Queue-Ticket") == "replayed" {
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(`{"error":{"code":"ticket_replayed","message":"already consumed"}}`))
				return
			}
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte(`{"ok":false,"output":null,"error":"backend_crashed"}`))
		}
	}))
	defer srv.Close()

	client, err := NewQueueClient(QueueClientConfig{BaseURL: srv.URL, ExecutionKey: "exec", AdminKey: "admin"})
	if err != nil {
		t.Fatalf("NewQueueClient: %v", err)
	}

	snap, err := client.CancelAndWait(t.Context(), "run-1", 5*time.Millisecond)
	if err != nil {
		t.Fatalf("CancelAndWait: %v", err)
	}
	if snap.Status != string(QueueStatusCanceled) || polls.Load() < 3 {
		t.Fatalf("unexpected CancelAndWait result: status=%q polls=%d", snap.Status, polls.Load())
	}

	// "unknown" terminal status MUST return ErrQueueStopUnconfirmed so quarantined attempts are never treated as safely stopped.
	unkSnap, err := client.CancelAndWait(t.Context(), "unknown-1", 5*time.Millisecond)
	if !errors.Is(err, ErrQueueStopUnconfirmed) || unkSnap.Status != string(QueueStatusUnknown) {
		t.Fatalf("CancelAndWait(unknown) = (%+v, %v), want ErrQueueStopUnconfirmed", unkSnap, err)
	}

	// HTTP 404 MUST be preserved as QueueError(404) instead of synthesizing a fake canceled snapshot.
	var qe *QueueError
	if _, err := client.CancelAndWait(t.Context(), "missing-404", 5*time.Millisecond); !errors.As(err, &qe) || qe.HTTPStatus != http.StatusNotFound {
		t.Fatalf("CancelAndWait(missing-404) err = %v, want QueueError(404)", err)
	}

	call := QueueModelCall{
		CallID:     "d-1",
		Model:      "local/qwen4",
		Input:      json.RawMessage(`{}`),
		Origin:     QueueCallOrigin{Source: "pi.chat", RequestRef: "r1"},
		Scheduling: QueueScheduling{Tier: QueueTierInteractive, Priority: 10},
	}
	if _, err := client.DispatchWithTicket(t.Context(), "replayed", call, QueueCallOptions{}); !errors.As(err, &qe) || qe.HTTPStatus != http.StatusForbidden || qe.Code != "ticket_replayed" {
		t.Fatalf("replayed ticket err = %v, want 403 ticket_replayed", err)
	}
	res, err := client.DispatchWithTicket(t.Context(), "valid-but-failed", call, QueueCallOptions{})
	if !errors.As(err, &qe) || qe.HTTPStatus != http.StatusBadGateway || res.OK || res.Error != "backend_crashed" {
		t.Fatalf("flat dispatch failure = (%+v, %v), want 502 backend_crashed", res, err)
	}
}

// TestQueueClientLivePythonServerContract boots the real WS3 Python QueueHTTPServer
// when the sibling simplex-localmodels WS3 checkout is present locally, verifying
// exact wire-level compatibility between Go QueueClient and Python http_api.py.
func TestQueueClientLivePythonServerContract(t *testing.T) {
	ws3Dir := os.Getenv("LINGER_WS3_QUEUE_DIR")
	if ws3Dir == "" {
		ws3Dir = filepath.Clean("/Users/leo/linger-project/worktrees/simplex-localmodels/feat-ws3-unified-queue")
	}
	pythonBin := os.Getenv("LINGER_WS3_PYTHON")
	if pythonBin == "" {
		pythonBin = "/Users/leo/linger-project/simplex-localmodels/.venv/bin/python"
	}
	if _, err := os.Stat(filepath.Join(ws3Dir, "localmodels", "model_queue", "http_api.py")); err != nil {
		t.Skipf("sibling WS3 simplex-localmodels checkout not found at %s: %v", ws3Dir, err)
	}
	if _, err := os.Stat(pythonBin); err != nil {
		pythonBin = "python3"
	}

	script := `
import json, sys, threading, time
sys.path.insert(0, sys.argv[1])
from localmodels.model_queue.adapters import (
    AdapterCapabilities, AdapterRegistry, ExecutionResult, ExecutionStopReceipt, ModelRegistration,
)
from localmodels.model_queue.http_api import QueueHTTPServer
from localmodels.model_queue.scheduler import UnifiedModelQueue

class FakeAdapter:
    def capabilities(self):
        return AdapterCapabilities(serving_slots=2, supports_streaming=True, supports_cancel=True)
    def execute(self, ctx):
        ctx.on_send_started()
        req_id = ctx.headers.request_id
        att_id = ctx.headers.attempt_id
        if isinstance(ctx.call.input, dict) and ctx.call.input.get("slow"):
            deadline = time.monotonic() + 5.0
            while time.monotonic() < deadline and not ctx.is_canceled():
                time.sleep(0.02)
            if ctx.is_canceled():
                return ExecutionResult(
                    ok=False,
                    error="canceled",
                    stop_receipt=ExecutionStopReceipt(
                        execution_stopped=True, confirmation_supported=True, reason="canceled",
                        request_id=req_id, attempt_id=att_id,
                    ),
                )
        if ctx.streaming:
            ctx.on_chunk({"delta": "hello"})
            ctx.on_chunk({"delta": " world"})
        return ExecutionResult(
            ok=True,
            output={"echo": ctx.call.input, "callId": ctx.call.call_id},
            stop_receipt=ExecutionStopReceipt(
                execution_stopped=True, confirmation_supported=True, reason="completed",
                request_id=req_id, attempt_id=att_id,
            ),
        )
    def cancel(self, request_id, *, attempt_id=None, engine_epoch=None):
        return True
    def wait_stopped(self, request_id, *, attempt_id=None, engine_epoch=None, timeout_s=5.0):
        return ExecutionStopReceipt(
            execution_stopped=True, confirmation_supported=True, reason="canceled",
            request_id=request_id, attempt_id=attempt_id or "",
        )

reg = AdapterRegistry()
reg.register(ModelRegistration(
    model_id="local/qwen4", engine_instance_id="fake-1", backend="fake",
    adapter=FakeAdapter(), static_concurrency_cap=2, background_concurrency_cap=1,
))
q = UnifiedModelQueue(reg)
q.start()
srv = QueueHTTPServer(q, execution_key="exec-live-secret", admin_key="admin-live-secret", port=0)
port = srv.server_address[1]
t = threading.Thread(target=srv.serve_forever, daemon=True)
t.start()
print(json.dumps({"port": port}), flush=True)
try:
    sys.stdin.readline()
finally:
    srv.shutdown()
    q.close()
`
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, pythonBin, "-u", "-c", script, ws3Dir)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatalf("stdin pipe: %v", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("stdout pipe: %v", err)
	}
	stderrPipe, err := cmd.StderrPipe()
	if err != nil {
		t.Fatalf("stderr pipe: %v", err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start live WS3 python server: %v", err)
	}
	stderrDone := make(chan string, 1)
	go func() {
		raw, _ := io.ReadAll(stderrPipe)
		stderrDone <- string(raw)
	}()
	waited := false
	defer func() {
		_ = stdin.Close()
		if !waited {
			if waitErr := cmd.Wait(); waitErr != nil {
				t.Errorf("live WS3 python server exited with error: %v (stderr: %s)", waitErr, <-stderrDone)
			}
		}
	}()

	line, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil {
		_ = stdin.Close()
		waited = true
		_ = cmd.Wait()
		t.Fatalf("read server port: %v (stderr: %s)", err, <-stderrDone)
	}
	var info struct{ Port int }
	if err := json.Unmarshal([]byte(line), &info); err != nil || info.Port <= 0 {
		t.Fatalf("invalid server banner %q: %v", line, err)
	}

	baseURL := fmt.Sprintf("http://127.0.0.1:%d", info.Port)
	client, err := NewQueueClient(QueueClientConfig{
		BaseURL:      baseURL,
		ExecutionKey: "exec-live-secret",
		AdminKey:     "admin-live-secret",
	})
	if err != nil {
		t.Fatalf("NewQueueClient: %v", err)
	}

	// 1. Healthz & Status
	hz, err := client.Healthz(ctx)
	if err != nil || !hz.OK {
		t.Fatalf("Healthz = (%+v, %v)", hz, err)
	}
	st, err := client.Status(ctx)
	if err != nil || st.Schema != "localmodels.unified-queue-status/v1" {
		t.Fatalf("Status = (%+v, %v)", st, err)
	}

	// 2. Invoke (priority=0 + session key + execution timeout) + idempotent replay + 409 conflict
	call := QueueModelCall{
		CallID:     "go-live/call-1",
		Model:      "local/qwen4",
		Input:      json.RawMessage(`{"msg":"ping"}`),
		Origin:     QueueCallOrigin{Source: "permission_judge", RequestRef: "review-1"},
		Scheduling: QueueScheduling{Tier: QueueTierRealtime, Priority: 0},
	}
	opts := QueueCallOptions{SessionKey: "go-sess-1", ExecutionTimeout: 5 * time.Second}
	inv, err := client.Invoke(ctx, call, opts)
	if err != nil || inv.Status != "succeeded" {
		t.Fatalf("Invoke = (%+v, %v)", inv, err)
	}
	// Idempotent reuse succeeds; mismatched payload returns 409 call_conflict.
	inv2, err := client.Invoke(ctx, call, opts)
	if err != nil || inv2.Status != "succeeded" {
		t.Fatalf("Idempotent Invoke = (%+v, %v)", inv2, err)
	}
	conflictCall := call
	conflictCall.Input = json.RawMessage(`{"msg":"different"}`)
	var qe *QueueError
	if _, err := client.Invoke(ctx, conflictCall, opts); !errors.As(err, &qe) || qe.HTTPStatus != http.StatusConflict || qe.Code != "call_conflict" {
		t.Fatalf("conflict Invoke err = %v, want 409 call_conflict", err)
	}

	// 3. Stream (real SSE chunks + [DONE])
	var deltas []string
	streamCall := QueueModelCall{
		CallID:     "go-live-stream-1",
		Model:      "local/qwen4",
		Input:      json.RawMessage(`{"msg":"stream"}`),
		Origin:     QueueCallOrigin{Source: "pi.chat", RequestRef: "run-1"},
		Scheduling: QueueScheduling{Tier: QueueTierInteractive, Priority: 10},
	}
	if err := client.Stream(ctx, streamCall, QueueCallOptions{}, func(raw json.RawMessage) error {
		var obj struct{ Delta string }
		if err := json.Unmarshal(raw, &obj); err != nil {
			return err
		}
		deltas = append(deltas, obj.Delta)
		return nil
	}); err != nil {
		t.Fatalf("Stream: %v", err)
	}
	if strings.Join(deltas, "") != "hello world" {
		t.Fatalf("Stream deltas = %v, want [hello, ' world']", deltas)
	}

	// 4. Submit slow call -> CancelAndWait confirms terminal canceled!
	slowCall := QueueModelCall{
		CallID:     "go-live-slow-1",
		Model:      "local/qwen4",
		Input:      json.RawMessage(`{"slow":true}`),
		Origin:     QueueCallOrigin{Source: "pi.compact", RequestRef: "cmp-1"},
		Scheduling: QueueScheduling{Tier: QueueTierStandard, Priority: 20},
	}
	if _, err := client.Submit(ctx, slowCall, QueueCallOptions{}); err != nil {
		t.Fatalf("Submit slowCall: %v", err)
	}
	termSnap, err := client.CancelAndWait(ctx, slowCall.CallID, 20*time.Millisecond)
	if err != nil || termSnap.Status != string(QueueStatusCanceled) {
		t.Fatalf("CancelAndWait = (%+v, %v), want canceled", termSnap, err)
	}

	// 5. Cancel-before-submit tombstone prevents resurrection (409 call_canceled).
	if rcpt, err := client.Cancel(ctx, "pre-canceled-1"); err != nil || !rcpt.Canceled {
		t.Fatalf("Cancel-before-submit = (%+v, %v)", rcpt, err)
	}
	if _, err := client.Submit(ctx, QueueModelCall{
		CallID:     "pre-canceled-1",
		Model:      "local/qwen4",
		Input:      json.RawMessage(`{}`),
		Origin:     QueueCallOrigin{Source: "pi.compact", RequestRef: "cmp-2"},
		Scheduling: QueueScheduling{Tier: QueueTierStandard, Priority: 20},
	}, QueueCallOptions{}); !errors.As(err, &qe) || qe.HTTPStatus != http.StatusConflict || qe.Code != "call_canceled" {
		t.Fatalf("Submit pre-canceled err = %v, want 409 call_canceled", err)
	}

	// 6. Admin Drain("defer_until_idle") -> canExitDrained=true; new root submit gets 503 queue_draining!
	drainRes, err := client.Drain(ctx, QueueDrainModeDeferUntilIdle)
	if err != nil || !drainRes.Draining || !drainRes.CanExitDrained {
		t.Fatalf("Drain = (%+v, %v)", drainRes, err)
	}
	if _, err := client.Submit(ctx, QueueModelCall{
		CallID:     "post-drain-1",
		Model:      "local/qwen4",
		Input:      json.RawMessage(`{}`),
		Origin:     QueueCallOrigin{Source: "pi.compact", RequestRef: "cmp-3"},
		Scheduling: QueueScheduling{Tier: QueueTierStandard, Priority: 20},
	}, QueueCallOptions{}); !errors.As(err, &qe) || qe.HTTPStatus != http.StatusServiceUnavailable || qe.Code != "queue_draining" {
		t.Fatalf("Submit post-drain err = %v, want 503 queue_draining", err)
	}
}
