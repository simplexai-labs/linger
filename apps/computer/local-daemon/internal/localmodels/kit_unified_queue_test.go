package localmodels

import (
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
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/kitpolicy"
)

func python3Path(t *testing.T) string {
	t.Helper()
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not installed")
	}
	return py
}

// writeFakeWS3ModelServer writes a minimal Python localmodels.model_server
// script that starts a real loopback HTTP server, emits the READY JSON line on
// stdout, supports /v1/runtimes, /v1/management/status, /v1/queue/drain (admin
// management_token only), and /v1/queue/status, and exits cleanly on stdin EOF.
func writeFakeWS3ModelServer(t *testing.T, moduleRoot string, readyExtras string, statusJSON string) {
	t.Helper()
	pkg := filepath.Join(moduleRoot, "localmodels")
	if err := os.MkdirAll(pkg, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pkg, "__init__.py"), []byte(""), 0600); err != nil {
		t.Fatal(err)
	}
	// Mark management + lifecycle ownership so Library keeps standby ModelServer alive.
	if err := os.WriteFile(filepath.Join(pkg, "model_management.py"), []byte("# stub\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pkg, "model_lifecycle.py"), []byte("# stub\n"), 0600); err != nil {
		t.Fatal(err)
	}
	script := fmt.Sprintf(`
import http.server, json, os, socketserver, sys, threading

TOKEN = "a" * 43
MGMT_TOKEN = "b" * 43
READY_EXTRAS = %s
STATUS_JSON = %q
state = {"draining": False, "drain_calls": 0, "status_polls": 0}
lock = threading.Lock()

class Handler(http.server.BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"

    def log_message(self, fmt, *args):
        pass

    def _send(self, code, body):
        data = json.dumps(body).encode("utf-8")
        self.send_response(code)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)

    def do_GET(self):
        auth = self.headers.get("Authorization", "")
        if self.path == "/v1/models":
            if auth != "Bearer " + TOKEN:
                return self._send(401, {"error": "unauthorized"})
            return self._send(200, {"data": []})
        if self.path == "/v1/runtimes":
            if auth != "Bearer " + TOKEN:
                return self._send(401, {"error": "unauthorized"})
            return self._send(200, {"schema": "localmodels.runtimes/v1", "models": []})
        if self.path == "/v1/library/status":
            if auth != "Bearer " + MGMT_TOKEN:
                return self._send(401, {"error": "unauthorized"})
            return self._send(200, json.loads(STATUS_JSON))
        if self.path == "/v1/queue/status":
            if auth not in ("Bearer " + TOKEN, "Bearer " + MGMT_TOKEN):
                return self._send(401, {"error": "unauthorized"})
            with lock:
                state["status_polls"] += 1
                draining = state["draining"]
                polls = state["status_polls"]
            if draining:
                active = 1 if polls <= 2 else 0
                return self._send(200, {
                    "lifecycle": "QUIESCING",
                    "runningCalls": active,
                    "queuedCalls": 0,
                    "canExitDrained": active == 0,
                })
            return self._send(200, {
                "lifecycle": "ACTIVE",
                "runningCalls": 0,
                "queuedCalls": 0,
                "canExitDrained": True,
            })
        return self._send(404, {"error": "not_found"})

    def do_POST(self):
        auth = self.headers.get("Authorization", "")
        length = int(self.headers.get("Content-Length", "0"))
        if length > 0:
            self.rfile.read(length)
        if self.path == "/v1/queue/drain":
            if auth != "Bearer " + MGMT_TOKEN:
                return self._send(403, {"error": "forbidden"})
            with lock:
                state["draining"] = True
                state["drain_calls"] += 1
            return self._send(202, {"draining": True, "canExitDrained": False})
        return self._send(404, {"error": "not_found"})

class Server(socketserver.ThreadingMixIn, http.server.HTTPServer):
    daemon_threads = True

srv = Server(("127.0.0.1", 0), Handler)
port = srv.server_address[1]
t = threading.Thread(target=srv.serve_forever, daemon=True)
t.start()
ready = {
    "schema": "localmodels.model-server/v1",
    "port": port,
    "token": TOKEN,
    "management_token": MGMT_TOKEN,
    "private_status": True,
    "chat": True,
    "audio": False,
    "capacity": False,
}
ready.update(READY_EXTRAS)
print(json.dumps(ready), flush=True)
try:
    sys.stdin.read()
except Exception:
    pass
srv.shutdown()
`, readyExtras, statusJSON)
	if err := os.WriteFile(filepath.Join(pkg, "model_server.py"), []byte(script), 0600); err != nil {
		t.Fatal(err)
	}
}

func minimalKitStatusJSON() string {
	return `{"schema":"localmodels.library-status/v1","tool_version":"0.2.10","observed_at":"2026-10-28T00:00:00Z","host":{"platform":"darwin","arch":"arm64","total_ram_bytes":17179869184},"pools":[],"models":[]}`
}

func writeLocalKitOverlay(t *testing.T, stateDir string) {
	t.Helper()
	if err := os.MkdirAll(stateDir, 0700); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(storedModelSourceFile{
		Schema:  modelSourceSchema,
		Mode:    "local",
		Runtime: "pi",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stateDir, "model-source.json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
}

func TestKitProcessUnifiedQueueHandshakeAndFailClosedManagementToken(t *testing.T) {
	py := python3Path(t)

	t.Run("advertises unified_queue true with valid distinct management_token", func(t *testing.T) {
		home := t.TempDir()
		modDir := filepath.Join(home, "mod")
		writeFakeWS3ModelServer(t, modDir, `{"unified_queue": True}`, minimalKitStatusJSON())
		tool := &Tool{
			Python:          py,
			ModuleDirectory: modDir,
			StateDirectory:  filepath.Join(home, "state"),
			BaseDirectory:   filepath.Join(home, "models"),
		}
		writeLocalKitOverlay(t, tool.StateDirectory)
		var mu sync.Mutex
		var transitions []bool
		lib := New(Options{
			Tool:          tool,
			IdleUnloadTTL: -1,
			Environment:   map[string]string{"PATH": os.Getenv("PATH")},
			OnUnifiedQueueChanged: func(active bool) {
				mu.Lock()
				transitions = append(transitions, active)
				mu.Unlock()
			},
		})
		t.Cleanup(lib.Close)

		if snap := lib.Refresh(t.Context()); !snap.Available {
			t.Fatalf("refresh failed: %+v", snap.Reason)
		}
		if !lib.UnifiedQueueActive() {
			t.Fatal("expected UnifiedQueueActive() == true after WS3 READY handshake")
		}
		client := lib.liveKitClient()
		if client == nil || !client.UnifiedQueue() {
			t.Fatalf("liveKitClient = %v, want UnifiedQueue() == true", client)
		}
		qc, err := client.QueueClient()
		if err != nil {
			t.Fatalf("QueueClient(): %v", err)
		}
		status, err := qc.Status(t.Context())
		if err != nil || status.Lifecycle != "ACTIVE" {
			t.Fatalf("queue status = (%+v, %v), want ACTIVE", status, err)
		}

		// Close stops the supervised ModelServer and notifies active -> false.
		lib.Close()
		if lib.UnifiedQueueActive() {
			t.Fatal("expected UnifiedQueueActive() == false after Close")
		}
		mu.Lock()
		gotTransitions := append([]bool(nil), transitions...)
		mu.Unlock()
		if len(gotTransitions) < 2 || !gotTransitions[0] || gotTransitions[len(gotTransitions)-1] {
			t.Fatalf("transitions = %v, want [true, false]", gotTransitions)
		}
	})

	t.Run("control-only Kit (unified_queue true, chat false) never activates local queue delegation", func(t *testing.T) {
		home := t.TempDir()
		modDir := filepath.Join(home, "mod")
		writeFakeWS3ModelServer(t, modDir, `{"unified_queue": True, "chat": False}`, minimalKitStatusJSON())
		tool := &Tool{
			Python:          py,
			ModuleDirectory: modDir,
			StateDirectory:  filepath.Join(home, "state"),
			BaseDirectory:   filepath.Join(home, "models"),
		}
		writeLocalKitOverlay(t, tool.StateDirectory)
		var sawTrue atomic.Bool
		lib := New(Options{
			Tool:          tool,
			IdleUnloadTTL: -1,
			Environment:   map[string]string{"PATH": os.Getenv("PATH")},
			OnUnifiedQueueChanged: func(active bool) {
				if active {
					sawTrue.Store(true)
				}
			},
		})
		t.Cleanup(lib.Close)

		if snap := lib.Refresh(t.Context()); !snap.Available {
			t.Fatalf("refresh failed: %+v", snap.Reason)
		}
		client := lib.liveKitClient()
		if client == nil || !client.UnifiedQueue() {
			t.Fatalf("liveKitClient = %v, want UnifiedQueue() == true for drain support", client)
		}
		if client.ChatEnabled() {
			t.Fatal("expected ChatEnabled() == false for control-only Kit")
		}
		if lib.UnifiedQueueActive() {
			t.Fatal("control-only Kit (chat=false) must NOT activate UnifiedQueueActive()")
		}
		if sawTrue.Load() {
			t.Fatal("control-only Kit (chat=false) must NOT emit OnUnifiedQueueChanged(true)")
		}
	})

	t.Run("legacy Kit without unified_queue stays inactive and QueueDrainer is a clean no-op", func(t *testing.T) {
		home := t.TempDir()
		modDir := filepath.Join(home, "mod")
		writeFakeWS3ModelServer(t, modDir, `{}`, minimalKitStatusJSON())
		tool := &Tool{
			Python:          py,
			ModuleDirectory: modDir,
			StateDirectory:  filepath.Join(home, "state"),
			BaseDirectory:   filepath.Join(home, "models"),
		}
		writeLocalKitOverlay(t, tool.StateDirectory)
		lib := New(Options{
			Tool:          tool,
			IdleUnloadTTL: -1,
			Environment:   map[string]string{"PATH": os.Getenv("PATH")},
		})
		t.Cleanup(lib.Close)

		if snap := lib.Refresh(t.Context()); !snap.Available {
			t.Fatalf("refresh failed: %+v", snap.Reason)
		}
		if lib.UnifiedQueueActive() {
			t.Fatal("legacy Kit must not report UnifiedQueueActive() == true")
		}
		if _, err := lib.liveKitClient().QueueClient(); err == nil {
			t.Fatal("legacy Kit client must refuse QueueClient()")
		}
		drainer := lib.QueueDrainer()
		canExit, err := drainer.BeginDrain(t.Context(), "quiesce")
		if err != nil || !canExit {
			t.Fatalf("legacy BeginDrain = (%v, %v), want (true, nil)", canExit, err)
		}
		canExit, err = drainer.DrainStatus(t.Context())
		if err != nil || !canExit {
			t.Fatalf("legacy DrainStatus = (%v, %v), want (true, nil)", canExit, err)
		}
		if err := drainer.RecoverAfterFailedSwap(t.Context()); err != nil {
			t.Fatalf("legacy RecoverAfterFailedSwap = %v, want nil", err)
		}
	})

	t.Run("fails closed when unified_queue is true without distinct management_token", func(t *testing.T) {
		home := t.TempDir()
		modDir := filepath.Join(home, "mod")
		// Remove model_management.py & model_lifecycle.py so prepareKitProcess
		// does not abort on management_auth; unified_queue must still fail closed.
		writeFakeWS3ModelServer(t, modDir, `{"unified_queue": True, "management_token": "a" * 43}`, minimalKitStatusJSON())
		_ = os.Remove(filepath.Join(modDir, "localmodels", "model_management.py"))
		_ = os.Remove(filepath.Join(modDir, "localmodels", "model_lifecycle.py"))
		tool := &Tool{
			Python:          py,
			ModuleDirectory: modDir,
			StateDirectory:  filepath.Join(home, "state"),
			BaseDirectory:   filepath.Join(home, "models"),
		}
		if err := os.MkdirAll(tool.StateDirectory, 0700); err != nil {
			t.Fatal(err)
		}
		lib := New(Options{
			Tool:          tool,
			IdleUnloadTTL: -1,
			Environment:   map[string]string{"PATH": os.Getenv("PATH")},
		})
		t.Cleanup(lib.Close)
		_, gen := lib.toolHandle.Snapshot()
		client, err := lib.modelClient(t.Context(), tool, gen)
		if err == nil || client != nil {
			t.Fatalf("modelClient = (%v, %v), want fail-closed error on invalid unified_queue management_token", client, err)
		}
		if lib.UnifiedQueueActive() {
			t.Fatal("unified_queue MUST fail closed when management_token equals inference token")
		}
	})
}

func TestLibraryQueueDrainerDrainsPollsRecoversAndFailsClosedOnMidDrainExit(t *testing.T) {
	py := python3Path(t)
	home := t.TempDir()
	modDir := filepath.Join(home, "mod")
	writeFakeWS3ModelServer(t, modDir, `{"unified_queue": True}`, minimalKitStatusJSON())
	tool := &Tool{
		Python:          py,
		ModuleDirectory: modDir,
		StateDirectory:  filepath.Join(home, "state"),
		BaseDirectory:   filepath.Join(home, "models"),
	}
	writeLocalKitOverlay(t, tool.StateDirectory)
	lib := New(Options{
		Tool:          tool,
		IdleUnloadTTL: -1,
		Environment:   map[string]string{"PATH": os.Getenv("PATH")},
	})
	t.Cleanup(lib.Close)
	if snap := lib.Refresh(t.Context()); !snap.Available {
		t.Fatalf("refresh failed: %+v", snap.Reason)
	}
	firstClient := lib.liveKitClient()
	if firstClient == nil || !firstClient.UnifiedQueue() {
		t.Fatalf("expected WS3 client, got %v", firstClient)
	}

	drainer := lib.QueueDrainer()
	// 1. BeginDrain hits POST /v1/queue/drain using management_token -> canExit=false initially.
	canExit, err := drainer.BeginDrain(t.Context(), "quiesce")
	if err != nil || canExit {
		t.Fatalf("BeginDrain = (%v, %v), want (false, nil)", canExit, err)
	}
	// 2. First DrainStatus poll sees active=1 -> canExit=false; second sees active=0 -> true.
	canExit, err = drainer.DrainStatus(t.Context())
	if err != nil || canExit {
		t.Fatalf("first DrainStatus = (%v, %v), want (false, nil)", canExit, err)
	}
	canExit, err = drainer.DrainStatus(t.Context())
	if err != nil || !canExit {
		t.Fatalf("second DrainStatus = (%v, %v), want (true, nil)", canExit, err)
	}

	// 3. Failed swap recovery stops the drained ModelServer and respawns a fresh SERVING one.
	if err := drainer.RecoverAfterFailedSwap(t.Context()); err != nil {
		t.Fatalf("RecoverAfterFailedSwap: %v", err)
	}
	secondClient := lib.liveKitClient()
	if secondClient == nil || secondClient == firstClient || !secondClient.UnifiedQueue() {
		t.Fatalf("expected fresh WS3 ModelServer after failed-swap recovery; first=%p second=%p", firstClient, secondClient)
	}
	qc, err := secondClient.QueueClient()
	if err != nil {
		t.Fatalf("second QueueClient: %v", err)
	}
	st, err := qc.Status(t.Context())
	if err != nil || st.Lifecycle != "ACTIVE" {
		t.Fatalf("recovered queue status = (%+v, %v), want ACTIVE", st, err)
	}

	// 4. Mid-drain ModelServer death fails closed with ErrQueueNotQuiescing.
	if _, err := drainer.BeginDrain(t.Context(), "quiesce"); err != nil {
		t.Fatalf("second BeginDrain: %v", err)
	}
	lib.kitGate <- struct{}{}
	lib.kitProcess.kill()
	<-lib.kitProcess.done
	<-lib.kitGate
	// Wait briefly for clearActiveKitClientIfDone.
	deadline := time.Now().Add(2 * time.Second)
	for lib.liveKitClient() != nil && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if _, err := drainer.DrainStatus(t.Context()); !errors.Is(err, ErrQueueNotQuiescing) {
		t.Fatalf("DrainStatus after mid-drain exit = %v, want ErrQueueNotQuiescing", err)
	}
}

func TestRefreshForKitSwapRetiresStaleDrainedModelServerWithZeroModels(t *testing.T) {
	py := python3Path(t)
	home := t.TempDir()
	modDir := filepath.Join(home, "mod")
	writeFakeWS3ModelServer(t, modDir, `{"unified_queue": True}`, minimalKitStatusJSON())
	tool := &Tool{
		Python:          py,
		ModuleDirectory: modDir,
		StateDirectory:  filepath.Join(home, "state"),
		BaseDirectory:   filepath.Join(home, "models"),
	}
	writeLocalKitOverlay(t, tool.StateDirectory)
	lib := New(Options{
		Tool:          tool,
		IdleUnloadTTL: -1,
		Environment:   map[string]string{"PATH": os.Getenv("PATH")},
	})
	t.Cleanup(lib.Close)
	if snap := lib.Refresh(t.Context()); !snap.Available {
		t.Fatalf("initial refresh failed: %+v", snap.Reason)
	}
	oldProc := lib.kitProcess
	if oldProc == nil {
		t.Fatal("expected supervised kitProcess")
	}

	// Swap ToolHandle generation (simulating Kit upgrade with 0 loaded models).
	lib.toolHandle.Swap(tool)
	if err := lib.refreshForKitSwap(t.Context(), t.Context(), tool, kitpolicy.Current(), true, 0, 0, func() {}, nil); err != nil {
		t.Fatalf("refreshForKitSwap = %v", err)
	}
	select {
	case <-oldProc.done:
	case <-time.After(3 * time.Second):
		t.Fatal("stale drained ModelServer was not retired after refreshForKitSwap")
	}
}

func TestKitClientQueueClientUsesManagementTokenForDrainOnly(t *testing.T) {
	execToken := strings.Repeat("e", 43)
	adminToken := strings.Repeat("a", 43)
	var sawStatusAuth, sawDrainAuth atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/queue/status":
			sawStatusAuth.Store(r.Header.Get("Authorization"))
			_ = json.NewEncoder(w).Encode(map[string]any{"lifecycle": "ACTIVE", "runningCalls": 0, "queuedCalls": 0, "canExitDrained": true})
		case "/v1/queue/drain":
			sawDrainAuth.Store(r.Header.Get("Authorization"))
			w.WriteHeader(http.StatusAccepted)
			_ = json.NewEncoder(w).Encode(map[string]any{"draining": true, "canExitDrained": true})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	client, err := NewKitClient(srv.URL, execToken)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	client.management = adminToken
	client.unifiedQueue = true

	qc, err := client.QueueClient()
	if err != nil {
		t.Fatalf("QueueClient: %v", err)
	}
	if _, err := qc.Status(t.Context()); err != nil {
		t.Fatalf("Status: %v", err)
	}
	if _, err := qc.Drain(t.Context(), "quiesce"); err != nil {
		t.Fatalf("Drain: %v", err)
	}
	if got := sawStatusAuth.Load(); got != "Bearer "+execToken {
		t.Fatalf("status Authorization = %v, want exec token", got)
	}
	if got := sawDrainAuth.Load(); got != "Bearer "+adminToken {
		t.Fatalf("drain Authorization = %v, want management_token", got)
	}
}

func TestLibraryQueueDrainerGenerationVerificationAndSafeRecovery(t *testing.T) {
	execToken := strings.Repeat("e", 43)
	adminToken := strings.Repeat("a", 43)

	t.Run("no-op drain fails closed if WS3 ModelServer starts before commit", func(t *testing.T) {
		lib := New(Options{IdleUnloadTTL: -1})
		t.Cleanup(lib.Close)
		drainer := lib.QueueDrainer().(*libraryQueueDrainer)
		canExit, err := drainer.BeginDrain(t.Context(), QueueDrainModeDeferUntilIdle)
		if err != nil || !canExit {
			t.Fatalf("BeginDrain = (%v, %v), want (true, nil)", canExit, err)
		}
		if err := drainer.VerifyDrainedForCommit(); err != nil {
			t.Fatalf("VerifyDrainedForCommit while absent: %v", err)
		}
		// Now a WS3 ModelServer appears before commit.
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
		}))
		defer srv.Close()
		ws3Client, err := NewKitClient(srv.URL, execToken)
		if err != nil {
			t.Fatal(err)
		}
		defer ws3Client.Close()
		ws3Client.management = adminToken
		ws3Client.unifiedQueue = true
		lib.setActiveKitClient(ws3Client)

		if err := drainer.VerifyDrainedForCommit(); !errors.Is(err, ErrQueueNotQuiescing) {
			t.Fatalf("VerifyDrainedForCommit after WS3 appeared = %v, want ErrQueueNotQuiescing", err)
		}
		if _, err := drainer.DrainStatus(t.Context()); !errors.Is(err, ErrQueueNotQuiescing) {
			t.Fatalf("DrainStatus after WS3 appeared = %v, want ErrQueueNotQuiescing", err)
		}
	})

	t.Run("rejected drain preserves still-serving ModelServer on recovery", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if r.URL.Path == "/v1/queue/drain" {
				w.WriteHeader(http.StatusServiceUnavailable)
				_ = json.NewEncoder(w).Encode(map[string]any{"error": "busy"})
				return
			}
			w.WriteHeader(http.StatusNotFound)
		}))
		defer srv.Close()
		lib := New(Options{IdleUnloadTTL: -1})
		t.Cleanup(lib.Close)
		client, err := NewKitClient(srv.URL, execToken)
		if err != nil {
			t.Fatal(err)
		}
		defer client.Close()
		client.management = adminToken
		client.unifiedQueue = true
		lib.setActiveKitClient(client)

		drainer := lib.QueueDrainer().(*libraryQueueDrainer)
		if _, err := drainer.BeginDrain(t.Context(), QueueDrainModeDeferUntilIdle); err == nil {
			t.Fatal("expected rejected BeginDrain error")
		}
		// Recovery MUST be a clean no-op leaving the still-serving client untouched.
		if err := drainer.RecoverAfterFailedSwap(t.Context()); err != nil {
			t.Fatalf("RecoverAfterFailedSwap after rejected drain = %v, want nil", err)
		}
		if lib.liveKitClient() != client {
			t.Fatal("still-serving ModelServer was unexpectedly torn down after rejected drain")
		}
	})

	t.Run("quiescing server with active inference is never killed during recovery timeout", func(t *testing.T) {
		var canExitFlag atomic.Bool
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/v1/queue/drain":
				w.WriteHeader(http.StatusAccepted)
				_ = json.NewEncoder(w).Encode(map[string]any{"draining": true, "canExitDrained": false})
			case "/v1/queue/status":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"lifecycle":      "QUIESCING",
					"runningCalls":   1,
					"queuedCalls":    0,
					"canExitDrained": canExitFlag.Load(),
				})
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()
		lib := New(Options{IdleUnloadTTL: -1})
		t.Cleanup(lib.Close)
		client, err := NewKitClient(srv.URL, execToken)
		if err != nil {
			t.Fatal(err)
		}
		defer client.Close()
		client.management = adminToken
		client.unifiedQueue = true
		doneCh := make(chan struct{})
		client.done = doneCh
		defer close(doneCh)
		lib.setActiveKitClient(client)

		drainer := lib.QueueDrainer().(*libraryQueueDrainer)
		canExit, err := drainer.BeginDrain(t.Context(), QueueDrainModeDeferUntilIdle)
		if err != nil || canExit {
			t.Fatalf("BeginDrain = (%v, %v), want (false, nil)", canExit, err)
		}
		// Short recovery deadline while inference is still active MUST NOT kill client!
		rctx, cancel := context.WithTimeout(t.Context(), 80*time.Millisecond)
		defer cancel()
		_ = drainer.RecoverAfterFailedSwap(rctx)
		if lib.liveKitClient() != client {
			t.Fatal("active inference ModelServer was killed before canExitDrained became true")
		}
	})

	t.Run("lost drain 202 reply records uncertain phase and recycles quiescing server while sparing active server", func(t *testing.T) {
		for _, tc := range []struct {
			name                   string
			activeProbesBeforeFlip int // <0 means stay ACTIVE forever; 0 means immediately QUIESCING; >0 means delayed flip
			initialLifecycle       string
			delayFirstProbe        time.Duration
			wantStopped            bool
		}{
			{name: "still active server spared", activeProbesBeforeFlip: -1, initialLifecycle: "ACTIVE", wantStopped: false},
			{name: "quiescing server recycled", activeProbesBeforeFlip: 0, initialLifecycle: "ACTIVE", wantStopped: true},
			{name: "delayed drain acceptance caught and recycled", activeProbesBeforeFlip: 2, initialLifecycle: "ACTIVE", wantStopped: true},
			{
				name:                   "stale ACTIVE response crossing confirm deadline still triggers post-deadline probe and recycles",
				activeProbesBeforeFlip: 1,
				initialLifecycle:       "ACTIVE",
				delayFirstProbe:        320 * time.Millisecond,
				wantStopped:            true,
			},
			{
				name:                   "unrecognized lifecycle past confirm deadline keeps polling instead of abandoning recovery",
				activeProbesBeforeFlip: 1,
				initialLifecycle:       "STARTING",
				delayFirstProbe:        320 * time.Millisecond,
				wantStopped:            true,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				var statusPolls atomic.Int32
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path == "/v1/queue/drain" {
						// Simulate server accepting or ignoring drain then dropping the
						// TCP connection before the HTTP response reaches local-daemon.
						if hj, ok := w.(http.Hijacker); ok {
							conn, _, err := hj.Hijack()
							if err == nil {
								_ = conn.Close()
								return
							}
						}
						return
					}
					if r.URL.Path == "/v1/queue/status" {
						poll := int(statusPolls.Add(1))
						if poll == 1 && tc.delayFirstProbe > 0 {
							// Probe started BEFORE uncertainGraceUntil, but its stale
							// reply arrives AFTER uncertainGraceUntil while the server flipped
							// to QUIESCING within the confirmation window.
							time.Sleep(tc.delayFirstProbe)
						}
						quiescing := tc.activeProbesBeforeFlip >= 0 && poll > tc.activeProbesBeforeFlip
						lifecycle := tc.initialLifecycle
						if quiescing {
							lifecycle = "QUIESCING"
						}
						w.Header().Set("Content-Type", "application/json")
						_ = json.NewEncoder(w).Encode(map[string]any{
							"lifecycle":      lifecycle,
							"runningCalls":   0,
							"queuedCalls":    0,
							"canExitDrained": quiescing,
						})
						return
					}
					w.WriteHeader(http.StatusNotFound)
				}))
				defer srv.Close()

				lib := New(Options{IdleUnloadTTL: -1})
				t.Cleanup(lib.Close)
				client, err := NewKitClient(srv.URL, execToken)
				if err != nil {
					t.Fatal(err)
				}
				defer client.Close()
				client.management = adminToken
				client.unifiedQueue = true
				doneCh := make(chan struct{})
				client.done = doneCh

				// Install a fake kitProcess entry whose done channel closes as soon as
				// stop() closes its stdin pipe, mirroring a real ModelServer child.
				inR, inW, err := os.Pipe()
				if err != nil {
					t.Fatal(err)
				}
				go func() {
					_, _ = io.Copy(io.Discard, inR)
					close(doneCh)
				}()
				t.Cleanup(func() {
					_ = inW.Close()
					_ = inR.Close()
				})
				outR, outW, err := os.Pipe()
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() {
					_ = outR.Close()
					_ = outW.Close()
				})
				lib.kitGate <- struct{}{}
				lib.kitProcess = &kitProcess{client: client, input: inW, pipe: outR, done: doneCh}
				lib.setActiveKitClient(client)
				<-lib.kitGate

				drainer := lib.QueueDrainer().(*libraryQueueDrainer)
				drainer.uncertainConfirmWindow = 250 * time.Millisecond
				drainer.pollInterval = 20 * time.Millisecond
				if _, err := drainer.BeginDrain(t.Context(), QueueDrainModeDeferUntilIdle); err == nil {
					t.Fatal("expected transport error from hijacked /v1/queue/drain")
				}
				_ = drainer.RecoverAfterFailedSwap(t.Context())
				gotStopped := lib.liveKitClient() != client
				if gotStopped != tc.wantStopped {
					t.Fatalf("server stopped = %v, want %v (activeProbesBeforeFlip=%d, polls=%d)",
						gotStopped, tc.wantStopped, tc.activeProbesBeforeFlip, statusPolls.Load())
				}
			})
		}
	})

	t.Run("refreshForKitSwap and swapAndRetireForRollback fail closed before retiring undrained replacement", func(t *testing.T) {
		py := python3Path(t)
		home := t.TempDir()
		modDir := filepath.Join(home, "mod")
		writeFakeWS3ModelServer(t, modDir, `{"unified_queue": True}`, minimalKitStatusJSON())
		tool := &Tool{
			Python:          py,
			ModuleDirectory: modDir,
			StateDirectory:  filepath.Join(home, "state"),
			BaseDirectory:   filepath.Join(home, "models"),
		}
		writeLocalKitOverlay(t, tool.StateDirectory)
		lib := New(Options{
			Tool:          tool,
			IdleUnloadTTL: -1,
			Environment:   map[string]string{"PATH": os.Getenv("PATH")},
		})
		t.Cleanup(lib.Close)
		if snap := lib.Refresh(t.Context()); !snap.Available {
			t.Fatalf("initial refresh failed: %+v", snap.Reason)
		}
		proc := lib.kitProcess
		if proc == nil {
			t.Fatal("expected supervised kitProcess")
		}
		verifyMismatch := func() error { return ErrQueueNotQuiescing }

		swapped := false
		if err := lib.refreshForKitSwap(t.Context(), t.Context(), tool, kitpolicy.Current(), true, 0, 0, func() {
			swapped = true
			lib.toolHandle.Swap(tool)
		}, verifyMismatch); !errors.Is(err, ErrQueueNotQuiescing) {
			t.Fatalf("refreshForKitSwap = %v, want ErrQueueNotQuiescing", err)
		}
		if swapped {
			t.Fatal("refreshForKitSwap invoked onVerified despite failed drain verification")
		}
		select {
		case <-proc.done:
			t.Fatal("refreshForKitSwap retired undrained ModelServer")
		default:
		}

		rolledBack := false
		if err := lib.swapAndRetireForRollback(verifyMismatch, func() {
			rolledBack = true
			lib.toolHandle.Swap(tool)
		}); !errors.Is(err, ErrQueueNotQuiescing) {
			t.Fatalf("swapAndRetireForRollback = %v, want ErrQueueNotQuiescing", err)
		}
		if rolledBack {
			t.Fatal("swapAndRetireForRollback invoked swapFn despite failed drain verification")
		}
		select {
		case <-proc.done:
			t.Fatal("swapAndRetireForRollback retired undrained ModelServer")
		default:
		}
	})

	t.Run("automatic rollback drains live WS3 candidate outside lifecycleMu and fails closed when candidate stays busy", func(t *testing.T) {
		for _, tc := range []struct {
			name        string
			stayBusy    bool
			wantSwapped bool
			wantStopped bool
		}{
			{name: "drains candidate before restoring previous tool", stayBusy: false, wantSwapped: true, wantStopped: true},
			{name: "fails closed without killing busy candidate", stayBusy: true, wantSwapped: false, wantStopped: false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				prevTool := &Tool{Python: "/prev/python", ModuleDirectory: "/prev/mod"}
				candTool := &Tool{Python: "/cand/python", ModuleDirectory: "/cand/mod"}
				handle := NewToolHandle(candTool)
				lib := New(Options{ToolHandle: handle, IdleUnloadTTL: -1})
				t.Cleanup(lib.Close)

				var drainCalls, statusPolls, lifecycleHeldDuringRPC atomic.Int32
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					// Verify lifecycleMu is NOT held during ANY drain or recovery HTTP RPC!
					if lib.lifecycleMu.TryLock() {
						lib.lifecycleMu.Unlock()
					} else {
						lifecycleHeldDuringRPC.Add(1)
					}
					w.Header().Set("Content-Type", "application/json")
					switch r.URL.Path {
					case "/v1/queue/drain":
						drainCalls.Add(1)
						w.WriteHeader(http.StatusAccepted)
						_ = json.NewEncoder(w).Encode(map[string]any{"draining": true, "canExitDrained": false})
					case "/v1/queue/status":
						poll := statusPolls.Add(1)
						canExit := !tc.stayBusy && poll >= 2
						running := 1
						if canExit {
							running = 0
						}
						_ = json.NewEncoder(w).Encode(map[string]any{
							"lifecycle":      "QUIESCING",
							"runningCalls":   running,
							"queuedCalls":    0,
							"canExitDrained": canExit,
						})
					default:
						w.WriteHeader(http.StatusNotFound)
					}
				}))
				defer srv.Close()

				client, err := NewKitClient(srv.URL, execToken)
				if err != nil {
					t.Fatal(err)
				}
				defer client.Close()
				client.management = adminToken
				client.unifiedQueue = true
				client.chat = true
				doneCh := make(chan struct{})
				client.done = doneCh
				inR, inW, err := os.Pipe()
				if err != nil {
					t.Fatal(err)
				}
				go func() {
					_, _ = io.Copy(io.Discard, inR)
					close(doneCh)
				}()
				t.Cleanup(func() {
					_ = inW.Close()
					_ = inR.Close()
				})
				outR, outW, err := os.Pipe()
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() {
					_ = outR.Close()
					_ = outW.Close()
				})
				lib.kitGate <- struct{}{}
				lib.kitProcess = &kitProcess{generation: handle.Generation(), client: client, input: inW, pipe: outR, done: doneCh}
				lib.setActiveKitClient(client)
				<-lib.kitGate

				updater := NewKitUpdater(KitUpdaterOptions{
					ToolHandle:       handle,
					Library:          lib,
					QueueDrainer:     lib.QueueDrainer(),
					JobWaitTimeout:   180 * time.Millisecond,
					JobPollInterval:  20 * time.Millisecond,
					DisableAutoCheck: true,
				})
				t.Cleanup(updater.Close)

				// Simulate commitActivationLocked holding lifecycleMu and verify
				// lifecycleMu is unlocked during BOTH drain AND failed-rollback recovery RPCs.
				lib.lifecycleMu.Lock()
				swappedBack := false
				err = updater.drainCandidateAndSwapBackForRollback(
					func(fn func() error) error {
						lib.lifecycleMu.Unlock()
						defer lib.lifecycleMu.Lock()
						return fn()
					},
					func() {
						swappedBack = true
						handle.SwapWithOrigin(prevTool, KitOriginBundled)
					},
				)
				lib.lifecycleMu.Unlock()

				if drainCalls.Load() == 0 {
					t.Fatal("expected POST /v1/queue/drain on live WS3 candidate")
				}
				if got := lifecycleHeldDuringRPC.Load(); got != 0 {
					t.Fatalf("lifecycleMu was held during %d drain/recovery HTTP RPCs, want 0", got)
				}
				if tc.wantSwapped && err != nil {
					t.Fatalf("drainCandidateAndSwapBackForRollback = %v, want nil", err)
				}
				if !tc.wantSwapped && err == nil {
					t.Fatal("expected error when busy candidate cannot drain")
				}
				if swappedBack != tc.wantSwapped {
					t.Fatalf("swappedBack = %v, want %v", swappedBack, tc.wantSwapped)
				}
				gotStopped := lib.liveKitClient() != client
				if gotStopped != tc.wantStopped {
					t.Fatalf("candidate stopped = %v, want %v", gotStopped, tc.wantStopped)
				}
			})
		}
	})
}
