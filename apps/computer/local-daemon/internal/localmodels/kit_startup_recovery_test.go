package localmodels

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	wire "github.com/simplexai-labs/linger/contracts-go/runnergateway"
)

func startupRecoveryFixture(t *testing.T) (*fakeTool, *Library, *KitUpdater, *atomic.Int32) {
	t.Helper()
	prior := modelWithEngineUpdate(testModel, "idle", true, "")
	prior["engine_update"].(map[string]any)["staged_ready"] = true
	oldStatus := status(prior)
	oldStatus["tool_version"] = "0.2.2"
	fake, lib, u, _ := setupPhase2LibraryAndUpdater(t, `{"version":"0.2.2","capabilities":{"engineUpgrade":"1.1"}}`, oldStatus)
	prepareStoppedModel(t, fake)
	signer := newTestKitSigner(t, "recovery", 77)
	rt := makeFakePrefetchRuntime(t, "3.12.16-r20260325.1a2b3c4d", "")
	candidate := modelWithEngineUpdate(testModel, "idle", true, "")
	candidate["engine_update"].(map[string]any)["staged_ready"] = false
	next := status(candidate)
	next["tool_version"] = "0.2.5"
	kit := buildPrefetchV2ThinKit(t, "0.2.5", strings.Repeat("e", 40), rt, "1.1", string(mustJSONBytes(t, next)))
	manifest, sig := signV2KitManifestForArchive(t, signer, KitChannelStable, 305, kit, func(doc map[string]any) {
		doc["compatibility"].(map[string]any)["minLingerVersion"] = "0.2.10"
		doc["compatibility"].(map[string]any)["minDaemonVersion"] = "0.70.0"
	})
	var hits atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		switch r.URL.Path {
		case "/cli/localmodels/channels/v4/stable/manifest.json":
			_, _ = w.Write(manifest)
		case "/cli/localmodels/channels/v4/stable/manifest.json.sig":
			_, _ = w.Write([]byte(sig))
		case "/cli/localmodels/" + kit.version + "/" + CurrentKitTarget() + ".tgz":
			_, _ = w.Write(kit.archiveBytes)
		case "/cli/localmodels/python/" + rt.version + "/" + CurrentKitTarget() + ".tgz":
			_, _ = w.Write(rt.archiveBytes)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	u.publicKeys = signer.publicKeys()
	u.httpClient = newRoutedTLSClient(server)
	return fake, lib, u, &hits
}

func TestStartupSlowConfigCannotHoldRestore(t *testing.T) {
	fake, lib, u, _ := startupRecoveryFixture(t)
	// The fake bundled CLI reads a local script while activation is suspended.
	fake.script("upgrade", successfulEngineUpgrade())
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	u.prepareComputerConfig = func(string, string) (func() error, func(), error) {
		once.Do(func() { close(entered); <-release })
		return func() error {
			t.Error("expired preparation wrote configuration")
			return nil
		}, func() {}, nil
	}
	start := time.Now()
	lib.StartStartupRestore(t.Context(), RestoreOptions{KitUpdater: u})
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("activation did not reach config")
	}
	for !strings.Contains(strings.Join(recordedCalls(fake), "\n"), "load "+testModel) {
		if time.Since(start) > startupSyncTimeout {
			t.Fatal("startup restore stalled behind a timed-out configuration write")
		}
		time.Sleep(10 * time.Millisecond)
	}
	unblock()
	waitForStartupRestore(t, lib)
	u.Close()
	if u.toolHandle.ActiveOrigin() != KitOriginBundled {
		t.Fatal("late configuration result activated an expired candidate")
	}
	if _, err := os.Stat(ActiveKitFilePath(u.toolsRoot)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("late active record survived: %v", err)
	}
}

func TestStartupCancellationAfterCommitKeepsVerifiedKit(t *testing.T) {
	for _, phase := range []string{"pi_sync", "publish"} {
		t.Run(phase, func(t *testing.T) {
			_, lib, u, _ := startupRecoveryFixture(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var published atomic.Int32
			lib.withPiSettingsSync = func(fn func()) {
				if phase == "pi_sync" {
					cancel()
				}
				fn()
			}
			lib.publish = func(s wire.LocalModelsSnapshot) {
				published.Add(1)
				if phase == "publish" {
					cancel()
				}
			}
			u.runPrefetchPhase1(ctx, u.lingerVersion, "startup", make(chan struct{}, 1))
			lib.waitForSnapshotDelivery(t.Context())
			if ctx.Err() == nil || published.Load() != 1 || u.toolHandle.ActiveOrigin() != KitOriginActive ||
				lib.Snapshot() == nil || lib.Snapshot().ToolVersion != "0.2.5" {
				t.Fatalf("cancellation after commit undid the verified kit: origin %s, publications %d", u.toolHandle.ActiveOrigin(), published.Load())
			}
			if _, err := os.Stat(ActiveKitFilePath(u.toolsRoot)); err != nil {
				t.Fatalf("verified kit record missing after publication: %v", err)
			}
		})
	}
}

func TestStartupRecoveryAfterOfflineAttempt(t *testing.T) {
	for _, available := range []bool{true, false} {
		t.Run(map[bool]string{true: "apply", false: "up_to_date"}[available], func(t *testing.T) {
			_, _, u, hits := startupRecoveryFixture(t)
			u.autoCheckEnabled = true
			online := u.httpClient
			var requests atomic.Int32
			now := time.Now()
			u.now = func() time.Time { return now }
			u.httpClient = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				requests.Add(1)
				return nil, errors.New("offline")
			})}
			u.syncKitOnStartup(t.Context())
			u.syncKitOnStartup(t.Context())
			if requests.Load() != 1 || readStartupState(t, u).LastSyncedAppVersion != "" {
				t.Fatal("offline boot was retried or marked synced")
			}
			u.backgroundCheckOnce(t.Context())
			attempts := requests.Load()
			u.backgroundCheckOnce(t.Context())
			if attempts != 2 || requests.Load() != attempts {
				t.Fatalf("failed catch-up ignored backoff: %d requests", requests.Load())
			}
			now = now.Add(time.Hour)
			u.httpClient = online
			if !available {
				ts := httptest.NewTLSServer(http.NotFoundHandler())
				defer ts.Close()
				u.httpClient = newRoutedTLSClient(ts)
			}
			u.backgroundCheckOnce(t.Context())
			if state := readStartupState(t, u); state.LastSyncedAppVersion != u.lingerVersion || state.LastSyncedAt == "" {
				t.Fatalf("periodic check failed to catch up: %+v", state)
			}
			if available && (u.toolHandle.Current().VersionFromDisk() != "0.2.5" || hits.Load() != 4) {
				t.Fatalf("missing or repeated catch-up activation: %+v requests %d", u.Status(), hits.Load())
			}
		})
	}
}

func TestStartupStopDuringSettlementStartsMaintenance(t *testing.T) {
	fake, old, u, _ := setupPhase2LibraryAndUpdater(t, "", status())
	old.Close()
	release := holdInstallerLock(t, installerLockPath(&fake.tool))
	defer release()
	lib := newLibrary(t, fake, &recorder{}, time.Millisecond)
	entered := make(chan struct{})
	lib.testInstallerBusy = sync.OnceFunc(func() { close(entered) })
	u.library = lib
	u.autoCheckEnabled = true
	u.initialDelay = time.Hour
	defer u.Close()
	lib.StartStartupRestore(t.Context(), RestoreOptions{KitUpdater: u})
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("installer settlement did not start")
	}
	stop := lib.beginStopAll()
	defer stop()
	waitFor(t, "updater to start after canceled settlement", func() bool { u.mu.Lock(); defer u.mu.Unlock(); return u.started })
	if _, err := os.Stat(filepath.Join(u.toolsRoot, "app-sync-state.json")); !os.IsNotExist(err) {
		t.Fatal("interrupted restore ran a startup sync")
	}
}

func TestStartupTransportCannotPinOperationOrClose(t *testing.T) {
	for _, phase := range []string{"manifest", "archive"} {
		t.Run(phase, func(t *testing.T) {
			_, _, u, _ := startupRecoveryFixture(t)
			started, release := make(chan struct{}), make(chan struct{})
			defer close(release)
			online := u.httpClient.Transport
			var once sync.Once
			u.httpClient = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				if phase == "manifest" || strings.HasSuffix(req.URL.Path, ".tgz") {
					once.Do(func() { close(started) })
					<-release
					return nil, errors.New("late transport error")
				}
				return online.RoundTrip(req)
			})}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			done := make(chan prefetchPhase1Result, 1)
			go func() { done <- u.boundedStartupSync(ctx) }()
			select {
			case <-started:
			case <-time.After(5 * time.Second):
				t.Fatal("request did not start")
			}
			if u.isOpBusy() {
				t.Fatalf("stalled %s held exclusive admission", phase)
			}
			if _, err := u.Rollback(t.Context()); !errors.Is(err, ErrKitNoRollbackTarget) {
				t.Fatalf("manual rollback pinned by stalled %s: %v", phase, err)
			}
			closed := make(chan struct{})
			go func() { u.Close(); close(closed) }()
			select {
			case <-closed:
			case <-time.After(time.Second):
				t.Fatalf("Close pinned by %s", phase)
			}
			if result := <-done; result.outcome != prefetchPhase1Canceled {
				t.Fatalf("unexpected result: %+v", result)
			}
		})
	}
}

func TestKitSwitchFencesSourceAndIdleUnloads(t *testing.T) {
	fake, lib, _, advance := maintenanceLibrary(t, "1.1", model(testModel, "loaded"))
	fake.script("unload", fakeScript{
		Lines:       []fakeLine{{Line: resultLine(testModel)}},
		StatusAfter: statusJSON(model(testModel, "idle")),
	})
	advance(lib.idleUnloadTTL)
	_, gen := lib.stopState()
	release, err := lib.beginKitSwitch(t.Context(), gen)
	if err != nil {
		t.Fatal(err)
	}
	finish := sync.OnceFunc(release)
	defer finish()
	lib.sweepIdleModels()
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	lib.UnloadAllLoaded(ctx)
	if !errors.Is(ctx.Err(), context.DeadlineExceeded) || strings.Contains(strings.Join(recordedCalls(fake), "\n"), "unload ") {
		t.Fatalf("unload escaped migration admission: %v", recordedCalls(fake))
	}
	finish()
	lib.UnloadAllLoaded(t.Context())
	if strings.Count(strings.Join(recordedCalls(fake), "\n"), "unload ") != 1 {
		t.Fatalf("unload did not resume after migration: %v", recordedCalls(fake))
	}
}

func TestKitSwitchCannotEnterSpawnGap(t *testing.T) {
	for _, verb := range []string{ActionLoad, ActionDownload} {
		t.Run(verb, func(t *testing.T) {
			fake := newFakeTool(t)
			fake.write("status.json", status(model(testModel, "idle")))
			lib := newLibrary(t, fake, &recorder{}, time.Millisecond)
			fake.write("first-event", true)
			unblock := sync.OnceFunc(func() { _ = os.Remove(filepath.Join(fake.state, "first-event")) })
			defer unblock()
			fake.script(verb, fakeScript{Lines: []fakeLine{{Line: resultLine(testModel), WaitFile: "first-event"}}})
			done := make(chan bool, 1)
			go func() {
				refusal, answered := lib.Act(t.Context(), Action{Name: verb, Model: testModel}, time.Now().Add(15*time.Second))
				done <- answered && refusal == nil
			}()
			waitFor(t, "child before first event", func() bool {
				return strings.Contains(strings.Join(recordedCalls(fake), "\n"), verb+" "+testModel)
			})
			_, gen := lib.stopState()
			if release, err := lib.beginKitSwitch(t.Context(), gen); err == nil {
				release()
				t.Fatal("migration began while the old tool was running before its first event")
			}
			if count := lib.ActiveJobCount(); count != 1 {
				t.Fatalf("spawned job count = %d", count)
			}
			unblock()
			if !<-done {
				t.Fatal("job did not report acceptance")
			}
			waitFor(t, "launch reservation released", func() bool { return lib.ActiveJobCount() == 0 })
		})
	}
}

func TestPrefetchDropsLateArchiveAfterManualOperation(t *testing.T) {
	_, _, u, _ := startupRecoveryFixture(t)
	online := u.httpClient.Transport
	started, release := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	var once sync.Once
	u.httpClient = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if strings.HasSuffix(req.URL.Path, ".tgz") {
			once.Do(func() { close(started); <-release })
		}
		return online.RoundTrip(req)
	})}
	done := make(chan prefetchPhase1Result, 1)
	go func() { done <- u.runPrefetchPhase1(t.Context(), u.lingerVersion, "periodic", nil) }()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("archive download did not start")
	}
	if _, err := u.Rollback(t.Context()); !errors.Is(err, ErrKitNoRollbackTarget) {
		t.Fatalf("rollback was blocked during staging: %v", err)
	}
	unblock()
	if got := <-done; got.outcome != prefetchPhase1Busy || u.toolHandle.ActiveOrigin() != KitOriginBundled {
		t.Fatalf("stale download activated after a newer operation: %+v", got)
	}
}

func TestStartupSlowObserversDoNotDelayRestore(t *testing.T) {
	for _, phase := range []string{"pi", "publish", "runtime"} {
		t.Run(phase, func(t *testing.T) {
			fake, lib, u, _ := startupRecoveryFixture(t)
			fake.script("upgrade", successfulEngineUpgrade())
			fake.write("loaded_status.json", status(model(testModel, "loaded")))
			release, entered := make(chan struct{}), make(chan struct{})
			unblock := sync.OnceFunc(func() { close(release) })
			defer unblock()
			var blocked atomic.Bool
			stall := func() {
				if blocked.CompareAndSwap(false, true) {
					close(entered)
					<-release
				}
			}
			switch phase {
			case "pi":
				lib.withPiSettingsSync = func(fn func()) { stall(); fn() }
			case "publish":
				lib.publish = func(wire.LocalModelsSnapshot) { stall() }
			case "runtime":
				lib.mu.Lock()
				loaded := "previously-loaded"
				lib.loaded = &loaded
				lib.mu.Unlock()
				lib.runtimeChanged = stall
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			synced := make(chan struct{})
			go func() { defer close(synced); u.boundedStartupSync(ctx) }()
			select {
			case <-entered:
			case <-time.After(5 * time.Second):
				t.Fatal("activation missed the slow observer")
			}
			cancel()
			<-synced
			// Restore receives the daemon's longer-lived context after the
			// startup budget expires. It must reach the load before release.
			restored := make(chan struct{})
			go func() {
				defer close(restored)
				_, _ = lib.RestoreOnStartup(t.Context(), RestoreOptions{})
			}()
			deadline := time.Now().Add(5 * time.Second)
			for {
				log, _ := os.ReadFile(filepath.Join(fake.state, "upgrade_calls.log"))
				if strings.Contains(string(log), "library load "+testModel) ||
					strings.Contains(strings.Join(recordedCalls(fake), "\n"), "load "+testModel) {
					break
				}
				if time.Now().After(deadline) {
					unblock()
					<-restored
					t.Fatal("restore waited for the expired activation's observer")
				}
				time.Sleep(10 * time.Millisecond)
			}
			unblock()
			<-restored
		})
	}
}
