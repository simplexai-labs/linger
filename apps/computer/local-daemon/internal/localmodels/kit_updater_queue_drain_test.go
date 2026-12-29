package localmodels

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/kitpolicy"
)

type fakeUnifiedQueueDrainer struct {
	beginCalls   atomic.Int32
	statusCalls  atomic.Int32
	recoverCalls atomic.Int32
	lastMode     atomic.Value
	readyOnPoll  int32
	beginErr     error
	statusErr    error
}

func (f *fakeUnifiedQueueDrainer) BeginDrain(_ context.Context, mode string) (bool, error) {
	f.beginCalls.Add(1)
	f.lastMode.Store(mode)
	if f.beginErr != nil {
		return false, f.beginErr
	}
	return f.readyOnPoll == 0, nil
}

func (f *fakeUnifiedQueueDrainer) DrainStatus(_ context.Context) (bool, error) {
	n := f.statusCalls.Add(1)
	if f.statusErr != nil {
		return false, f.statusErr
	}
	return f.readyOnPoll > 0 && n >= f.readyOnPoll, nil
}

func (f *fakeUnifiedQueueDrainer) RecoverAfterFailedSwap(_ context.Context) error {
	f.recoverCalls.Add(1)
	return nil
}

func TestKitUpdaterDrainUnifiedQueueBarrierAndTimeoutRecovery(t *testing.T) {
	drainer := &fakeUnifiedQueueDrainer{readyOnPoll: 2}
	u := &KitUpdater{
		ctx:             t.Context(),
		queueDrainer:    drainer,
		jobPollInterval: 5 * time.Millisecond,
		now:             time.Now,
	}

	drainStarted := false
	if err := u.drainUnifiedQueueBeforeSwap(t.Context(), time.Now().Add(2*time.Second), &drainStarted); err != nil {
		t.Fatalf("drainUnifiedQueueBeforeSwap: %v", err)
	}
	if !drainStarted || drainer.beginCalls.Load() != 1 || drainer.statusCalls.Load() != 2 {
		t.Fatalf("unexpected drain calls: started=%v begin=%d status=%d", drainStarted, drainer.beginCalls.Load(), drainer.statusCalls.Load())
	}
	if got := drainer.lastMode.Load(); got != QueueDrainModeDeferUntilIdle {
		t.Fatalf("drain mode = %v, want %q", got, QueueDrainModeDeferUntilIdle)
	}
	if u.Status().State != KitUpdateStateWaitingForJobs {
		t.Fatalf("status state = %q, want %q", u.Status().State, KitUpdateStateWaitingForJobs)
	}

	// Timeout returns jobs_busy_timeout and recovery restores serving.
	stuckDrainer := &fakeUnifiedQueueDrainer{readyOnPoll: 999}
	u2 := &KitUpdater{
		ctx:             t.Context(),
		queueDrainer:    stuckDrainer,
		jobPollInterval: 5 * time.Millisecond,
		now:             time.Now,
	}
	started2 := false
	err := u2.drainUnifiedQueueBeforeSwap(t.Context(), time.Now().Add(20*time.Millisecond), &started2)
	if err == nil || errorCodeFor(err, "") != "jobs_busy_timeout" {
		t.Fatalf("stuck drain err = %v, want jobs_busy_timeout", err)
	}
	u2.recoverUnifiedQueueAfterFailedSwap()
	if stuckDrainer.recoverCalls.Load() != 1 {
		t.Fatalf("recoverCalls = %d, want 1", stuckDrainer.recoverCalls.Load())
	}
}

func TestKitUpdaterRollbackWithoutTargetDoesNotDrainQueue(t *testing.T) {
	drainer := &fakeUnifiedQueueDrainer{readyOnPoll: 0}
	root := t.TempDir()
	handle := NewToolHandle(&Tool{Python: "/bin/false", ModuleDirectory: root})
	u := NewKitUpdater(KitUpdaterOptions{
		ToolHandle:       handle,
		ToolsRoot:        root,
		QueueDrainer:     drainer,
		JobWaitTimeout:   time.Second,
		JobPollInterval:  5 * time.Millisecond,
		DisableAutoCheck: true,
	})
	defer u.Close()

	_, err := u.Rollback(t.Context())
	if !errors.Is(err, ErrKitNoRollbackTarget) {
		t.Fatalf("Rollback err = %v, want ErrKitNoRollbackTarget", err)
	}
	if drainer.beginCalls.Load() != 0 {
		t.Fatalf("BeginDrain called %d times on no-target rollback, want 0", drainer.beginCalls.Load())
	}
}

func TestQueueClientDrainerHTTPRoundTrip(t *testing.T) {
	var statusPolls atomic.Int32
	var gotAdminAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/queue/drain":
			gotAdminAuth = r.Header.Get("Authorization")
			var body struct{ Mode string }
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body.Mode != QueueDrainModeDeferUntilIdle {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			w.WriteHeader(http.StatusAccepted)
			_, _ = w.Write([]byte(`{"draining":true,"canExitDrained":false}`))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/queue/status":
			// Poll 1 happens inside BeginDrain (verifying QUIESCING), poll 2 inside
			// DrainStatus #1 (not yet idle), poll 3 inside DrainStatus #2 (drained!).
			ready := statusPolls.Add(1) >= 3
			_, _ = w.Write([]byte(`{"schema":"localmodels.unified-queue-status/v1","lifecycle":"QUIESCING","canExitDrained":` + map[bool]string{true: "true", false: "false"}[ready] + `}`))
		}
	}))
	defer srv.Close()

	client, err := NewQueueClient(QueueClientConfig{BaseURL: srv.URL, ExecutionKey: "exec", AdminKey: "admin-key"})
	if err != nil {
		t.Fatalf("NewQueueClient: %v", err)
	}
	var recovered atomic.Int32
	drainer := &QueueClientDrainer{
		Client: client,
		Recover: func(context.Context) error {
			recovered.Add(1)
			return nil
		},
	}
	drained, err := drainer.BeginDrain(t.Context(), QueueDrainModeDeferUntilIdle)
	if err != nil || drained {
		t.Fatalf("BeginDrain = (%v, %v), want (false, nil)", drained, err)
	}
	if gotAdminAuth != "Bearer admin-key" {
		t.Fatalf("Drain auth = %q, want Bearer admin-key", gotAdminAuth)
	}
	if drained, err = drainer.DrainStatus(t.Context()); err != nil || drained {
		t.Fatalf("DrainStatus #1 = (%v, %v), want (false, nil)", drained, err)
	}
	if drained, err = drainer.DrainStatus(t.Context()); err != nil || !drained {
		t.Fatalf("DrainStatus #2 = (%v, %v), want (true, nil)", drained, err)
	}
	if err := drainer.RecoverAfterFailedSwap(t.Context()); err != nil || recovered.Load() != 1 {
		t.Fatalf("RecoverAfterFailedSwap = (%v, count=%d)", err, recovered.Load())
	}

	// Misconfigured QueueClientDrainer (nil client or nil recover) must fail closed.
	if _, err := (&QueueClientDrainer{}).BeginDrain(t.Context(), QueueDrainModeDeferUntilIdle); err == nil {
		t.Fatal("expected nil client BeginDrain to fail")
	}
	if _, err := (&QueueClientDrainer{Client: client}).BeginDrain(t.Context(), QueueDrainModeDeferUntilIdle); err == nil {
		t.Fatal("expected nil recover BeginDrain to fail")
	}
	if err := (&QueueClientDrainer{Client: client}).RecoverAfterFailedSwap(t.Context()); err == nil {
		t.Fatal("expected nil recover RecoverAfterFailedSwap to fail")
	}

	// Non-QUIESCING lifecycle (e.g. restarted queue in READY) must fail DrainStatus fail-closed!
	restartedSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"schema":"localmodels.unified-queue-status/v1","lifecycle":"READY","canExitDrained":true}`))
	}))
	defer restartedSrv.Close()
	restartedClient, err := NewQueueClient(QueueClientConfig{BaseURL: restartedSrv.URL, ExecutionKey: "exec", AdminKey: "admin"})
	if err != nil {
		t.Fatalf("NewQueueClient restarted: %v", err)
	}
	restartedDrainer := &QueueClientDrainer{Client: restartedClient, Recover: func(context.Context) error { return nil }}
	if _, err := restartedDrainer.DrainStatus(t.Context()); !errors.Is(err, ErrQueueNotQuiescing) {
		t.Fatalf("DrainStatus on READY queue err = %v, want ErrQueueNotQuiescing", err)
	}

	// DORMANT queue acknowledging drain with canExitDrained=true MUST fail BeginDrain fail-closed!
	dormantSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v1/queue/drain" {
			w.WriteHeader(http.StatusAccepted)
			_, _ = w.Write([]byte(`{"draining":true,"canExitDrained":true}`))
			return
		}
		_, _ = w.Write([]byte(`{"schema":"localmodels.unified-queue-status/v1","lifecycle":"DORMANT","canExitDrained":true}`))
	}))
	defer dormantSrv.Close()
	dormantClient, err := NewQueueClient(QueueClientConfig{BaseURL: dormantSrv.URL, ExecutionKey: "exec", AdminKey: "admin"})
	if err != nil {
		t.Fatalf("NewQueueClient dormant: %v", err)
	}
	dormantDrainer := &QueueClientDrainer{Client: dormantClient, Recover: func(context.Context) error { return nil }}
	if drained, err := dormantDrainer.BeginDrain(t.Context(), QueueDrainModeDeferUntilIdle); drained || !errors.Is(err, ErrQueueNotQuiescing) {
		t.Fatalf("BeginDrain on DORMANT queue = (%v, %v), want (false, ErrQueueNotQuiescing)", drained, err)
	}

	// Drain response with draining=false MUST fail BeginDrain even when canExitDrained=true!
	notDrainingSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"draining":false,"canExitDrained":true}`))
	}))
	defer notDrainingSrv.Close()
	notDrainingClient, err := NewQueueClient(QueueClientConfig{BaseURL: notDrainingSrv.URL, ExecutionKey: "exec", AdminKey: "admin"})
	if err != nil {
		t.Fatalf("NewQueueClient notDraining: %v", err)
	}
	notDrainingDrainer := &QueueClientDrainer{Client: notDrainingClient, Recover: func(context.Context) error { return nil }}
	if drained, err := notDrainingDrainer.BeginDrain(t.Context(), QueueDrainModeDeferUntilIdle); drained || !errors.Is(err, ErrQueueNotQuiescing) {
		t.Fatalf("BeginDrain with draining=false = (%v, %v), want (false, ErrQueueNotQuiescing)", drained, err)
	}
}

type blockingDrainStatusDrainer struct {
	fakeUnifiedQueueDrainer
}

func (b *blockingDrainStatusDrainer) DrainStatus(ctx context.Context) (bool, error) {
	<-ctx.Done()
	return false, ctx.Err()
}

func TestKitUpdaterDrainRPCInheritsSharedDeadline(t *testing.T) {
	drainer := &blockingDrainStatusDrainer{fakeUnifiedQueueDrainer: fakeUnifiedQueueDrainer{readyOnPoll: 99}}
	u := &KitUpdater{
		ctx:             t.Context(),
		queueDrainer:    drainer,
		jobPollInterval: 5 * time.Millisecond,
		now:             time.Now,
	}
	started := false
	start := time.Now()
	err := u.drainUnifiedQueueBeforeSwap(t.Context(), time.Now().Add(40*time.Millisecond), &started)
	if err == nil || errorCodeFor(err, "") != "jobs_busy_timeout" {
		t.Fatalf("blocking DrainStatus err = %v, want jobs_busy_timeout", err)
	}
	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Fatalf("drain RPC did not inherit shared deadline: elapsed=%v", elapsed)
	}
}

func TestKitUpdaterRollbackActiveKitWithoutPreviousOrBundledDoesNotDrainQueue(t *testing.T) {
	env := setupKitUpdaterTestEnv(t, "0.1.0.dev111")
	v115 := buildRunnableKitArchive(t, "0.1.0.dev115", strings.Repeat("5", 40), fakeKitPythonConfig{})
	raw115, sig115 := signKitManifestForArchive(t, env.signer, KitChannelNext, 115, v115, nil, nil)
	target := CurrentKitTarget()
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/cli/localmodels/channels/next/manifest.json":
			_, _ = w.Write(raw115)
		case "/cli/localmodels/channels/next/manifest.json.sig":
			_, _ = w.Write([]byte(sig115))
		case "/cli/localmodels/" + v115.version + "/" + target + ".tgz":
			_, _ = w.Write(v115.archiveBytes)
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()

	// Install v115 so active.json exists with Previous == nil.
	installer := NewKitUpdater(KitUpdaterOptions{
		ToolHandle:         env.handle,
		BundledTool:        env.bundled,
		ToolsRoot:          env.toolsRoot,
		StateDirectory:     env.stateDir,
		BaseDirectory:      env.baseDir,
		LingerVersion:      "0.2.5",
		DaemonVersion:      "0.75.0",
		UpdateChannel:      KitChannelNext,
		PublicKeys:         env.signer.publicKeys(),
		HTTPClient:         newRoutedTLSClient(ts),
		DisableNpmFallback: true,
		DisableAutoCheck:   true,
	})
	if st, err := installer.Apply(t.Context(), KitApplyOptions{}); err != nil || st.CurrentVersion != "0.1.0.dev115" {
		installer.Close()
		t.Fatalf("Apply v115: st=%+v err=%v", st, err)
	}
	installer.Close()

	// Remove bundled baseline so active.json exists (Previous == nil) with NO rollback destination.
	_ = os.Remove(filepath.Join(env.toolsRoot, "bundled.json"))
	_ = os.RemoveAll(filepath.Dir(env.bundled.ModuleDirectory))

	drainer := &fakeUnifiedQueueDrainer{readyOnPoll: 0}
	u := NewKitUpdater(KitUpdaterOptions{
		ToolHandle:       env.handle,
		ToolsRoot:        env.toolsRoot,
		StateDirectory:   env.stateDir,
		BaseDirectory:    env.baseDir,
		PublicKeys:       env.signer.publicKeys(),
		QueueDrainer:     drainer,
		JobWaitTimeout:   time.Second,
		JobPollInterval:  5 * time.Millisecond,
		DisableAutoCheck: true,
	})
	defer u.Close()

	_, err := u.Rollback(t.Context())
	if !errors.Is(err, ErrKitNoRollbackTarget) {
		t.Fatalf("Rollback with active kit and no previous/bundled err = %v, want ErrKitNoRollbackTarget", err)
	}
	if drainer.beginCalls.Load() != 0 {
		t.Fatalf("BeginDrain called %d times when active kit has no rollback target, want 0", drainer.beginCalls.Load())
	}
}

func TestKitUpdaterApplyFailedSwapRecoversDrainedQueue(t *testing.T) {
	env := setupKitUpdaterTestEnv(t, "0.1.0.dev111")
	v0210 := buildRunnableKitArchive(t, "0.2.10", strings.Repeat("5", 40), fakeKitPythonConfig{})
	raw0210, sig0210 := signKitManifestForArchive(t, env.signer, KitChannelNext, 210, v0210, nil, nil)
	target := CurrentKitTarget()
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/cli/localmodels/channels/next/manifest.json":
			_, _ = w.Write(raw0210)
		case "/cli/localmodels/channels/next/manifest.json.sig":
			_, _ = w.Write([]byte(sig0210))
		case "/cli/localmodels/" + v0210.version + "/" + target + ".tgz":
			_, _ = w.Write(v0210.archiveBytes)
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()

	drainer := &fakeUnifiedQueueDrainer{readyOnPoll: 1}
	u := NewKitUpdater(KitUpdaterOptions{
		ToolHandle:         env.handle,
		BundledTool:        env.bundled,
		ToolsRoot:          env.toolsRoot,
		StateDirectory:     env.stateDir,
		BaseDirectory:      env.baseDir,
		LingerVersion:      "0.2.5",
		DaemonVersion:      "0.75.0",
		UpdateChannel:      KitChannelNext,
		PublicKeys:         env.signer.publicKeys(),
		HTTPClient:         newRoutedTLSClient(ts),
		QueueDrainer:       drainer,
		JobWaitTimeout:     2 * time.Second,
		JobPollInterval:    5 * time.Millisecond,
		DisableNpmFallback: true,
		DisableAutoCheck:   true,
		PrepareInference: func(context.Context, string, string) (*kitpolicy.Prepared, error) {
			return nil, errors.New("simulated incompatible inference check")
		},
	})
	defer u.Close()

	_, err := u.Apply(t.Context(), KitApplyOptions{})
	if err == nil {
		t.Fatal("expected Apply to fail on PrepareInference error")
	}
	if drainer.beginCalls.Load() != 1 || drainer.statusCalls.Load() != 1 {
		t.Fatalf("drain calls = (begin=%d, status=%d), want (1, 1)", drainer.beginCalls.Load(), drainer.statusCalls.Load())
	}
	if drainer.recoverCalls.Load() != 1 {
		t.Fatalf("recoverCalls = %d, want 1 after failed Apply swap", drainer.recoverCalls.Load())
	}
}

func TestKitUpdaterApplyUnifiedDrainsQueueAndRecoversOnFailedSwap(t *testing.T) {
	priv := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{0x42}, ed25519.SeedSize))
	pub := priv.Public().(ed25519.PublicKey)

	env := setupKitUpdaterTestEnv(t, "0.1.0.dev111")
	rt := buildRunnableV2RuntimeArchive(t, "3.12.16", fakeKitPythonConfig{ToolVersion: "0.1.0.dev186"})
	kit := buildRunnableV2ThinKitArchive(t, "0.1.0.dev186", strings.Repeat("e", 40), rt, fakeKitPythonConfig{ToolVersion: "0.1.0.dev186"})

	stageDir := t.TempDir()
	rtArchivePath := filepath.Join(stageDir, "python.tgz")
	kitArchivePath := filepath.Join(stageDir, "kit.tgz")
	if err := os.WriteFile(rtArchivePath, rt.archiveBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(kitArchivePath, kit.archiveBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	manifestRaw, sig := buildSignedDesktopAppManifestForKit(t, priv, "0.2.8", "stable", "0.2.5", kit, nil)

	drainer := &fakeUnifiedQueueDrainer{readyOnPoll: 1}
	updater := NewKitUpdater(KitUpdaterOptions{
		ToolHandle:                env.handle,
		BundledTool:               env.bundled,
		BundledVersion:            "0.1.0.dev111",
		ToolsRoot:                 env.toolsRoot,
		StateDirectory:            env.stateDir,
		BaseDirectory:             env.baseDir,
		LingerVersion:             "0.2.8",
		DesktopPublicKey:          pub,
		QueueDrainer:              drainer,
		DisableAutoCheck:          true,
		DisableAutoUpdate:         true,
		DisableBackgroundPrefetch: true,
		JobPollInterval:           5 * time.Millisecond,
		JobWaitTimeout:            2 * time.Second,
		PrepareInference: func(context.Context, string, string) (*kitpolicy.Prepared, error) {
			return nil, errors.New("simulated unified activation failure")
		},
	})
	defer updater.Close()

	res := updater.ApplyUnified(t.Context(), ApplyUnifiedKitRequest{
		AppManifestRaw:       manifestRaw,
		AppManifestSignature: sig,
		Target:               CurrentKitTarget(),
		KitArchivePath:       kitArchivePath,
		PythonArchivePath:    rtArchivePath,
	})
	if res.OK {
		t.Fatalf("expected ApplyUnified to fail, got %+v", res)
	}
	if drainer.beginCalls.Load() != 1 || drainer.statusCalls.Load() != 1 {
		t.Fatalf("unified drain calls = (begin=%d, status=%d), want (1, 1)", drainer.beginCalls.Load(), drainer.statusCalls.Load())
	}
	if drainer.recoverCalls.Load() != 1 {
		t.Fatalf("unified recoverCalls = %d, want 1 after failed swap", drainer.recoverCalls.Load())
	}
}

type lateSuccessDrainer struct {
	fakeUnifiedQueueDrainer
	advanceClock func()
}

func (l *lateSuccessDrainer) BeginDrain(_ context.Context, _ string) (bool, error) {
	l.beginCalls.Add(1)
	l.advanceClock()
	return true, nil
}

func TestKitUpdaterDrainRejectsLateSuccessPastDeadline(t *testing.T) {
	now := time.Now()
	drainer := &lateSuccessDrainer{
		advanceClock: func() {
			now = now.Add(5 * time.Second)
		},
	}
	u := &KitUpdater{
		ctx:             t.Context(),
		queueDrainer:    drainer,
		jobPollInterval: 5 * time.Millisecond,
		now:             func() time.Time { return now },
	}
	started := false
	err := u.drainUnifiedQueueBeforeSwap(t.Context(), now.Add(50*time.Millisecond), &started)
	if err == nil || errorCodeFor(err, "") != "jobs_busy_timeout" {
		t.Fatalf("late successful drain err = %v, want jobs_busy_timeout", err)
	}
}

func TestKitUpdaterRollbackMissingBundledModuleDirWithSharedPythonDoesNotDrain(t *testing.T) {
	env := setupKitUpdaterTestEnv(t, "0.1.0.dev111")
	v115 := buildRunnableKitArchive(t, "0.1.0.dev115", strings.Repeat("5", 40), fakeKitPythonConfig{})
	raw115, sig115 := signKitManifestForArchive(t, env.signer, KitChannelNext, 115, v115, nil, nil)
	target := CurrentKitTarget()
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/cli/localmodels/channels/next/manifest.json":
			_, _ = w.Write(raw115)
		case "/cli/localmodels/channels/next/manifest.json.sig":
			_, _ = w.Write([]byte(sig115))
		case "/cli/localmodels/" + v115.version + "/" + target + ".tgz":
			_, _ = w.Write(v115.archiveBytes)
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()

	installer := NewKitUpdater(KitUpdaterOptions{
		ToolHandle:         env.handle,
		BundledTool:        env.bundled,
		ToolsRoot:          env.toolsRoot,
		StateDirectory:     env.stateDir,
		BaseDirectory:      env.baseDir,
		LingerVersion:      "0.2.5",
		DaemonVersion:      "0.75.0",
		UpdateChannel:      KitChannelNext,
		PublicKeys:         env.signer.publicKeys(),
		HTTPClient:         newRoutedTLSClient(ts),
		DisableNpmFallback: true,
		DisableAutoCheck:   true,
	})
	if st, err := installer.Apply(t.Context(), KitApplyOptions{}); err != nil || st.CurrentVersion != "0.1.0.dev115" {
		installer.Close()
		t.Fatalf("Apply v115: st=%+v err=%v", st, err)
	}
	installer.Close()

	// Keep Python executable intact (simulating a shared v2 runtime) while removing
	// the bundled kit's ModuleDirectory and bundled.json.
	if err := os.RemoveAll(env.bundled.ModuleDirectory); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(filepath.Join(env.toolsRoot, "bundled.json"))

	drainer := &fakeUnifiedQueueDrainer{readyOnPoll: 0}
	u := NewKitUpdater(KitUpdaterOptions{
		ToolHandle:       env.handle,
		BundledTool:      env.bundled,
		ToolsRoot:        env.toolsRoot,
		StateDirectory:   env.stateDir,
		BaseDirectory:    env.baseDir,
		PublicKeys:       env.signer.publicKeys(),
		QueueDrainer:     drainer,
		JobWaitTimeout:   time.Second,
		JobPollInterval:  5 * time.Millisecond,
		DisableAutoCheck: true,
	})
	defer u.Close()

	_, err := u.Rollback(t.Context())
	if !errors.Is(err, ErrKitNoRollbackTarget) {
		t.Fatalf("Rollback with missing bundled ModuleDirectory err = %v, want ErrKitNoRollbackTarget", err)
	}
	if drainer.beginCalls.Load() != 0 {
		t.Fatalf("BeginDrain called %d times when bundled ModuleDirectory missing, want 0", drainer.beginCalls.Load())
	}
}

type cancelDuringDrainDrainer struct {
	fakeUnifiedQueueDrainer
	onBegin func()
}

func (c *cancelDuringDrainDrainer) BeginDrain(_ context.Context, _ string) (bool, error) {
	c.beginCalls.Add(1)
	if c.onBegin != nil {
		c.onBegin()
	}
	return true, nil
}

func TestKitUpdaterDrainCancellationBeforeAndDuringSuccessfulRPC(t *testing.T) {
	// 1. Already-cancelled context must NOT invoke BeginDrain or set drainStarted.
	preCanceled, cancelPre := context.WithCancel(t.Context())
	cancelPre()
	d1 := &fakeUnifiedQueueDrainer{readyOnPoll: 0}
	u1 := &KitUpdater{
		ctx:             t.Context(),
		queueDrainer:    d1,
		jobPollInterval: 5 * time.Millisecond,
		now:             time.Now,
	}
	started1 := false
	err := u1.drainUnifiedQueueBeforeSwap(preCanceled, time.Now().Add(time.Second), &started1)
	if err == nil || errorCodeFor(err, "") != "canceled" {
		t.Fatalf("pre-canceled drain err = %v, want canceled", err)
	}
	if started1 || d1.beginCalls.Load() != 0 {
		t.Fatalf("pre-canceled drain mutated state: started=%v beginCalls=%d, want (false, 0)", started1, d1.beginCalls.Load())
	}

	// 2. Context cancelled DURING a successful BeginDrain RPC must still fail as canceled!
	opCtx, cancelOp := context.WithCancel(t.Context())
	d2 := &cancelDuringDrainDrainer{onBegin: cancelOp}
	u2 := &KitUpdater{
		ctx:             t.Context(),
		queueDrainer:    d2,
		jobPollInterval: 5 * time.Millisecond,
		now:             time.Now,
	}
	started2 := false
	err = u2.drainUnifiedQueueBeforeSwap(opCtx, time.Now().Add(time.Second), &started2)
	if err == nil || errorCodeFor(err, "") != "canceled" {
		t.Fatalf("mid-RPC canceled drain err = %v, want canceled", err)
	}
	if !started2 || d2.beginCalls.Load() != 1 {
		t.Fatalf("mid-RPC canceled drain state: started=%v beginCalls=%d, want (true, 1)", started2, d2.beginCalls.Load())
	}
}

func TestKitUpdaterCommitRollbackRevalidatesBundledModuleDir(t *testing.T) {
	env := setupKitUpdaterTestEnv(t, "0.1.0.dev111")
	v115 := buildRunnableKitArchive(t, "0.1.0.dev115", strings.Repeat("5", 40), fakeKitPythonConfig{})
	raw115, sig115 := signKitManifestForArchive(t, env.signer, KitChannelNext, 115, v115, nil, nil)
	target := CurrentKitTarget()
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/cli/localmodels/channels/next/manifest.json":
			_, _ = w.Write(raw115)
		case "/cli/localmodels/channels/next/manifest.json.sig":
			_, _ = w.Write([]byte(sig115))
		case "/cli/localmodels/" + v115.version + "/" + target + ".tgz":
			_, _ = w.Write(v115.archiveBytes)
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()

	installer := NewKitUpdater(KitUpdaterOptions{
		ToolHandle:         env.handle,
		BundledTool:        env.bundled,
		ToolsRoot:          env.toolsRoot,
		StateDirectory:     env.stateDir,
		BaseDirectory:      env.baseDir,
		LingerVersion:      "0.2.5",
		DaemonVersion:      "0.75.0",
		UpdateChannel:      KitChannelNext,
		PublicKeys:         env.signer.publicKeys(),
		HTTPClient:         newRoutedTLSClient(ts),
		DisableNpmFallback: true,
		DisableAutoCheck:   true,
	})
	if st, err := installer.Apply(t.Context(), KitApplyOptions{}); err != nil || st.CurrentVersion != "0.1.0.dev115" {
		installer.Close()
		t.Fatalf("Apply v115: st=%+v err=%v", st, err)
	}
	installer.Close()

	// Remove bundled localmodels package dir between preflight and commit while keeping Python binary intact.
	if err := os.RemoveAll(filepath.Join(env.bundled.ModuleDirectory, "localmodels")); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(filepath.Join(env.toolsRoot, "bundled.json"))

	u := NewKitUpdater(KitUpdaterOptions{
		ToolHandle:       env.handle,
		BundledTool:      env.bundled,
		ToolsRoot:        env.toolsRoot,
		StateDirectory:   env.stateDir,
		BaseDirectory:    env.baseDir,
		PublicKeys:       env.signer.publicKeys(),
		DisableAutoCheck: true,
	})
	defer u.Close()

	_, err := u.commitRollbackLocked(t.Context())
	if !errors.Is(err, ErrKitNoRollbackTarget) {
		t.Fatalf("commitRollbackLocked with removed bundled package err = %v, want ErrKitNoRollbackTarget", err)
	}
}

func TestKitUpdaterRollbackPreflightPassesThenBundledRemovedBeforeCommitRecoversDrainedQueue(t *testing.T) {
	env := setupKitUpdaterTestEnv(t, "0.1.0.dev111")
	v115 := buildRunnableKitArchive(t, "0.1.0.dev115", strings.Repeat("5", 40), fakeKitPythonConfig{})
	raw115, sig115 := signKitManifestForArchive(t, env.signer, KitChannelNext, 115, v115, nil, nil)
	target := CurrentKitTarget()
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/cli/localmodels/channels/next/manifest.json":
			_, _ = w.Write(raw115)
		case "/cli/localmodels/channels/next/manifest.json.sig":
			_, _ = w.Write([]byte(sig115))
		case "/cli/localmodels/" + v115.version + "/" + target + ".tgz":
			_, _ = w.Write(v115.archiveBytes)
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()

	installer := NewKitUpdater(KitUpdaterOptions{
		ToolHandle:         env.handle,
		BundledTool:        env.bundled,
		ToolsRoot:          env.toolsRoot,
		StateDirectory:     env.stateDir,
		BaseDirectory:      env.baseDir,
		LingerVersion:      "0.2.5",
		DaemonVersion:      "0.75.0",
		UpdateChannel:      KitChannelNext,
		PublicKeys:         env.signer.publicKeys(),
		HTTPClient:         newRoutedTLSClient(ts),
		DisableNpmFallback: true,
		DisableAutoCheck:   true,
	})
	if st, err := installer.Apply(t.Context(), KitApplyOptions{}); err != nil || st.CurrentVersion != "0.1.0.dev115" {
		installer.Close()
		t.Fatalf("Apply v115: st=%+v err=%v", st, err)
	}
	installer.Close()

	// Full Rollback() interleaving: preflight succeeds while bundled package exists,
	// BeginDrain fires and removes bundled localmodels + bundled.json before commit,
	// commitRollbackLocked fails with ErrKitNoRollbackTarget, and recovery runs!
	drainer := &cancelDuringDrainDrainer{
		onBegin: func() {
			_ = os.RemoveAll(filepath.Join(env.bundled.ModuleDirectory, "localmodels"))
			_ = os.Remove(filepath.Join(env.toolsRoot, "bundled.json"))
		},
	}
	u := NewKitUpdater(KitUpdaterOptions{
		ToolHandle:       env.handle,
		BundledTool:      env.bundled,
		ToolsRoot:        env.toolsRoot,
		StateDirectory:   env.stateDir,
		BaseDirectory:    env.baseDir,
		PublicKeys:       env.signer.publicKeys(),
		QueueDrainer:     drainer,
		JobWaitTimeout:   time.Second,
		JobPollInterval:  5 * time.Millisecond,
		DisableAutoCheck: true,
	})
	defer u.Close()

	_, err := u.Rollback(t.Context())
	if !errors.Is(err, ErrKitNoRollbackTarget) {
		t.Fatalf("Rollback with mid-drain bundled removal err = %v, want ErrKitNoRollbackTarget", err)
	}
	if drainer.beginCalls.Load() != 1 || drainer.recoverCalls.Load() != 1 {
		t.Fatalf("expected (begin=1, recover=1), got (%d, %d)", drainer.beginCalls.Load(), drainer.recoverCalls.Load())
	}
}
