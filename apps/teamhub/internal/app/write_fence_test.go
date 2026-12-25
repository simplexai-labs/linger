package app

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/config"
)

func TestWriteFenceMiddlewareRejectsNonProbesAndAllowsExemptRoutes(t *testing.T) {
	gin.SetMode(gin.TestMode)
	fenceFile := filepath.Join(t.TempDir(), "upgrade-write-fence")

	a := &App{
		cfg: config.Config{
			WriteFenceFile: fenceFile,
		},
	}

	engine := gin.New()
	engine.Use(func(c *gin.Context) {
		c.Set("request_id", "req_test_fence")
		c.Next()
	})
	engine.Use(a.writeFenceMiddleware())
	engine.GET("/healthz", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"status": "ok"})
	})
	engine.HEAD("/healthz", func(c *gin.Context) {
		c.Status(http.StatusOK)
	})
	engine.POST("/v0/local/identity", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})
	engine.GET("/readyz", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"status": "ready"})
	})
	var writes atomic.Int32
	engine.POST("/v0/rooms/room_1/messages", func(c *gin.Context) {
		writes.Add(1)
		c.JSON(http.StatusCreated, gin.H{"ok": true})
	})

	if err := os.WriteFile(fenceFile, []byte(`{"appVersion":"0.1.11-v2test.4"}`), 0o600); err != nil {
		t.Fatalf("create fence file: %v", err)
	}

	// Non-probe write request must be rejected with 503 + Retry-After + service_upgrading
	// before executing the route handler.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v0/rooms/room_1/messages", http.NoBody)
	engine.ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("fenced POST status = %d, want %d", rec.Code, http.StatusServiceUnavailable)
	}
	if got := rec.Header().Get("Retry-After"); got != "5" {
		t.Fatalf("fenced Retry-After = %q, want %q", got, "5")
	}
	if writes.Load() != 0 {
		t.Fatalf("fenced handler executed %d times, want 0", writes.Load())
	}
	var payload struct {
		Error struct {
			Code      string `json:"code"`
			Message   string `json:"message"`
			RequestID string `json:"request_id"`
			Retryable *bool  `json:"retryable"`
		} `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode fenced error JSON: %v", err)
	}
	if payload.Error.Code != "service_upgrading" {
		t.Fatalf("error.code = %q, want %q", payload.Error.Code, "service_upgrading")
	}
	if payload.Error.Retryable == nil || !*payload.Error.Retryable {
		t.Fatalf("error.retryable = %v, want true", payload.Error.Retryable)
	}
	if payload.Error.RequestID != "req_test_fence" {
		t.Fatalf("error.request_id = %q, want %q", payload.Error.RequestID, "req_test_fence")
	}

	// /readyz is NOT exempt and must also return 503 while fenced.
	readyRec := httptest.NewRecorder()
	engine.ServeHTTP(readyRec, httptest.NewRequest(http.MethodGet, "/readyz", http.NoBody))
	if readyRec.Code != http.StatusServiceUnavailable {
		t.Fatalf("fenced /readyz status = %d, want %d", readyRec.Code, http.StatusServiceUnavailable)
	}

	// Exempt probes MUST succeed while fenced.
	for _, probe := range []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/healthz"},
		{http.MethodHead, "/healthz"},
		{http.MethodPost, "/v0/local/identity"},
	} {
		probeRec := httptest.NewRecorder()
		engine.ServeHTTP(probeRec, httptest.NewRequest(probe.method, probe.path, http.NoBody))
		if probeRec.Code != http.StatusOK {
			t.Fatalf("exempt %s %s status = %d, want %d", probe.method, probe.path, probeRec.Code, http.StatusOK)
		}
	}

	// Removing the fence file immediately unblocks writes.
	if err := os.Remove(fenceFile); err != nil {
		t.Fatalf("remove fence file: %v", err)
	}
	unblockedRec := httptest.NewRecorder()
	engine.ServeHTTP(unblockedRec, httptest.NewRequest(http.MethodPost, "/v0/rooms/room_1/messages", http.NoBody))
	if unblockedRec.Code != http.StatusCreated {
		t.Fatalf("unfenced POST status = %d, want %d", unblockedRec.Code, http.StatusCreated)
	}
	if writes.Load() != 1 {
		t.Fatalf("unfenced handler executed %d times, want 1", writes.Load())
	}
}

func TestWaitForWriteFenceDefersUntilClearedAndRespectsContextCancel(t *testing.T) {
	t.Run("starts workers once fence file is removed", func(t *testing.T) {
		fenceFile := filepath.Join(t.TempDir(), "upgrade-write-fence")
		if err := os.WriteFile(fenceFile, []byte("1"), 0o600); err != nil {
			t.Fatal(err)
		}
		var started atomic.Bool
		done := make(chan bool, 1)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		go func() {
			done <- waitForWriteFence(ctx, ctx, fenceFile, 10*time.Millisecond, func() error {
				started.Store(true)
				return nil
			}, nil)
		}()

		time.Sleep(40 * time.Millisecond)
		if started.Load() {
			t.Fatal("workers started while write fence file was still present")
		}

		if err := os.Remove(fenceFile); err != nil {
			t.Fatal(err)
		}
		select {
		case ok := <-done:
			if !ok || !started.Load() {
				t.Fatalf("expected deferred workers to start after fence removal (ok=%v started=%v)", ok, started.Load())
			}
		case <-time.After(time.Second):
			t.Fatal("timed out waiting for deferred workers after fence removal")
		}
	})

	t.Run("cancels cleanly without starting workers on ctx.Done", func(t *testing.T) {
		fenceFile := filepath.Join(t.TempDir(), "upgrade-write-fence")
		if err := os.WriteFile(fenceFile, []byte("1"), 0o600); err != nil {
			t.Fatal(err)
		}
		var started atomic.Bool
		done := make(chan bool, 1)
		ctx, cancel := context.WithCancel(context.Background())

		go func() {
			done <- waitForWriteFence(ctx, context.Background(), fenceFile, 10*time.Millisecond, func() error {
				started.Store(true)
				return nil
			}, nil)
		}()

		time.Sleep(30 * time.Millisecond)
		cancel()

		select {
		case ok := <-done:
			if ok || started.Load() {
				t.Fatalf("expected cancel without starting workers (ok=%v started=%v)", ok, started.Load())
			}
		case <-time.After(time.Second):
			t.Fatal("timed out waiting for deferred worker waiter to cancel")
		}
	})
}

func TestWaitForWriteFenceWithRetrySucceedsAfterTransientErrors(t *testing.T) {
	fenceFile := filepath.Join(t.TempDir(), "upgrade-write-fence")
	if err := os.WriteFile(fenceFile, []byte("1"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(fenceFile); err != nil {
		t.Fatal(err)
	}

	var attempts atomic.Int32
	var retryDelays []time.Duration
	var mu sync.Mutex
	var fatalCalled atomic.Bool

	policy := writeFenceRetryPolicy{
		maxAttempts:  5,
		initialDelay: 5 * time.Millisecond,
		maxDelay:     12 * time.Millisecond,
	}
	ok := waitForWriteFenceWithRetry(
		context.Background(), context.Background(), fenceFile, 5*time.Millisecond, policy,
		func() error {
			if attempts.Add(1) < 4 {
				return errors.New("transient db error")
			}
			return nil
		},
		func(_, _ int, nextDelay time.Duration, _ error) {
			mu.Lock()
			retryDelays = append(retryDelays, nextDelay)
			mu.Unlock()
		},
		func(_ int, _ error) {
			fatalCalled.Store(true)
		},
	)
	if !ok {
		t.Fatal("waitForWriteFenceWithRetry returned false, want true")
	}
	if got := attempts.Load(); got != 4 {
		t.Fatalf("attempts = %d, want 4", got)
	}
	if fatalCalled.Load() {
		t.Fatal("onFatal was called despite retry succeeding")
	}
	wantDelays := []time.Duration{5 * time.Millisecond, 10 * time.Millisecond, 12 * time.Millisecond}
	if len(retryDelays) != len(wantDelays) {
		t.Fatalf("retryDelays = %v, want %v", retryDelays, wantDelays)
	}
	for i, want := range wantDelays {
		if retryDelays[i] != want {
			t.Fatalf("retryDelays[%d] = %v, want %v", i, retryDelays[i], want)
		}
	}
}

func TestWaitForWriteFenceWithRetryCancelsDuringBackoffWithoutFatal(t *testing.T) {
	fenceFile := filepath.Join(t.TempDir(), "upgrade-write-fence")
	ctx, cancel := context.WithCancel(context.Background())
	var attempts atomic.Int32
	var fatalCalled atomic.Bool

	done := make(chan bool, 1)
	go func() {
		done <- waitForWriteFenceWithRetry(
			ctx, context.Background(), fenceFile, 5*time.Millisecond,
			writeFenceRetryPolicy{maxAttempts: 4, initialDelay: 500 * time.Millisecond, maxDelay: time.Second},
			func() error {
				if attempts.Add(1) == 1 {
					cancel()
				}
				return errors.New("transient error")
			},
			nil,
			func(_ int, _ error) {
				fatalCalled.Store(true)
			},
		)
	}()

	select {
	case ok := <-done:
		if ok {
			t.Fatal("waitForWriteFenceWithRetry returned true on cancel, want false")
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for backoff cancel")
	}
	if fatalCalled.Load() {
		t.Fatal("onFatal must not run when canceled")
	}
}

func TestDeferredWorkersRetryAndExhaustionHealthEndpoints(t *testing.T) {
	gin.SetMode(gin.TestMode)

	newTestEngine := func(a *App) *gin.Engine {
		engine := gin.New()
		engine.Use(func(c *gin.Context) {
			c.Set("request_id", "req_test_deferred")
			c.Next()
		})
		engine.GET("/healthz", a.healthz)
		engine.GET("/readyz", a.readyz)
		return engine
	}

	t.Run("retry then succeed transitions from pending to ready", func(t *testing.T) {
		fenceFile := filepath.Join(t.TempDir(), "upgrade-write-fence")
		if err := os.WriteFile(fenceFile, []byte("1"), 0o600); err != nil {
			t.Fatal(err)
		}
		workerCtx, cancelWorkers := context.WithCancel(context.Background())
		defer cancelWorkers()
		var fatalCalls atomic.Int32
		a := &App{
			cfg:                    config.Config{WriteFenceFile: fenceFile},
			workerContext:          workerCtx,
			stopWorkers:            cancelWorkers,
			writeFencePollInterval: 5 * time.Millisecond,
			writeFenceRetryPolicy: writeFenceRetryPolicy{
				maxAttempts:  4,
				initialDelay: 5 * time.Millisecond,
				maxDelay:     15 * time.Millisecond,
			},
			onWorkerFatal: func(error) {
				fatalCalls.Add(1)
			},
		}
		engine := newTestEngine(a)

		var attempts atomic.Int32
		a.startDeferredWorkers(context.Background(), fenceFile, func() error {
			if attempts.Add(1) < 3 {
				return errors.New("db temporarily busy")
			}
			return nil
		})

		// While fenced/pending, /readyz reports 503 WORKERS_START_PENDING.
		readyRec := httptest.NewRecorder()
		engine.ServeHTTP(readyRec, httptest.NewRequest(http.MethodGet, "/readyz", http.NoBody))
		if readyRec.Code != http.StatusServiceUnavailable {
			t.Fatalf("pending /readyz status = %d, want %d", readyRec.Code, http.StatusServiceUnavailable)
		}
		var readyErr struct {
			Error struct {
				Code string `json:"code"`
			} `json:"error"`
		}
		if err := json.Unmarshal(readyRec.Body.Bytes(), &readyErr); err != nil {
			t.Fatalf("decode /readyz body: %v", err)
		}
		if readyErr.Error.Code != "WORKERS_START_PENDING" {
			t.Fatalf("pending /readyz error.code = %q, want %q", readyErr.Error.Code, "WORKERS_START_PENDING")
		}

		if err := os.Remove(fenceFile); err != nil {
			t.Fatal(err)
		}
		a.workerWG.Wait()

		if got := attempts.Load(); got != 3 {
			t.Fatalf("deferred worker attempts = %d, want 3", got)
		}
		if got := a.deferredWorkersState.Load(); got != deferredWorkersReady {
			t.Fatalf("deferredWorkersState = %d, want deferredWorkersReady (%d)", got, deferredWorkersReady)
		}
		if got := fatalCalls.Load(); got != 0 {
			t.Fatalf("onWorkerFatal calls = %d, want 0", got)
		}
	})

	t.Run("exhausted retries marks healthz and readyz 503 and triggers fatal callback", func(t *testing.T) {
		fenceFile := filepath.Join(t.TempDir(), "upgrade-write-fence")
		if err := os.WriteFile(fenceFile, []byte("1"), 0o600); err != nil {
			t.Fatal(err)
		}
		workerCtx, cancelWorkers := context.WithCancel(context.Background())
		defer cancelWorkers()
		wantErr := errors.New("persistent database failure")
		fatalCh := make(chan error, 1)
		a := &App{
			cfg:                    config.Config{WriteFenceFile: fenceFile},
			workerContext:          workerCtx,
			stopWorkers:            cancelWorkers,
			writeFencePollInterval: 5 * time.Millisecond,
			writeFenceRetryPolicy: writeFenceRetryPolicy{
				maxAttempts:  3,
				initialDelay: 5 * time.Millisecond,
				maxDelay:     10 * time.Millisecond,
			},
			onWorkerFatal: func(err error) {
				fatalCh <- err
			},
		}
		engine := newTestEngine(a)

		var attempts atomic.Int32
		a.startDeferredWorkers(context.Background(), fenceFile, func() error {
			attempts.Add(1)
			return wantErr
		})

		if err := os.Remove(fenceFile); err != nil {
			t.Fatal(err)
		}
		a.workerWG.Wait()

		if got := attempts.Load(); got != 3 {
			t.Fatalf("deferred worker attempts = %d, want 3", got)
		}
		if got := a.deferredWorkersState.Load(); got != deferredWorkersFailed {
			t.Fatalf("deferredWorkersState = %d, want deferredWorkersFailed (%d)", got, deferredWorkersFailed)
		}
		select {
		case gotErr := <-fatalCh:
			if !errors.Is(gotErr, wantErr) {
				t.Fatalf("onWorkerFatal err = %v, want %v", gotErr, wantErr)
			}
		default:
			t.Fatal("expected onWorkerFatal callback to fire on exhausted retries")
		}

		for _, path := range []string{"/healthz", "/readyz"} {
			rec := httptest.NewRecorder()
			engine.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, http.NoBody))
			if rec.Code != http.StatusServiceUnavailable {
				t.Fatalf("%s status = %d, want %d (body=%s)", path, rec.Code, http.StatusServiceUnavailable, rec.Body.String())
			}
			var body struct {
				Error struct {
					Code string `json:"code"`
				} `json:"error"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatalf("decode %s body: %v", path, err)
			}
			if body.Error.Code != "WORKERS_START_FAILED" {
				t.Fatalf("%s error.code = %q, want %q", path, body.Error.Code, "WORKERS_START_FAILED")
			}
		}
	})
}
