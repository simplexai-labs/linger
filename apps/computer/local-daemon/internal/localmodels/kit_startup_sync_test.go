package localmodels

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const testEngineVersion = "0.2.20-poly.1"

func readStartupState(t *testing.T, u *KitUpdater) appSyncState {
	t.Helper()
	path := filepath.Join(u.toolsRoot, "app-sync-state.json")
	var state appSyncState
	if !readRegularBoundedJSON(path, 4096, &state) {
		t.Fatal("missing app sync state")
	}
	checkPrivateState(t, path)
	return state
}

func checkPrivateState(t *testing.T, path string) {
	t.Helper()
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || (runtime.GOOS != "windows" && info.Mode().Perm() != 0o600) {
		t.Fatalf("expected private regular file %s, got %v, %v", filepath.Base(path), info, err)
	}
}

func waitForStartupRestore(t *testing.T, lib *Library) {
	t.Helper()
	waitFor(t, "startup restore to settle", func() bool {
		lib.mu.Lock()
		defer lib.mu.Unlock()
		return len(lib.restoreCancels) == 0
	})
}

func TestStartupSyncNoModels(t *testing.T) {
	for _, mode := range []string{"byok", "subscription"} {
		t.Run(mode, func(t *testing.T) {
			fake, lib, updater, hits := setupPhase2LibraryAndUpdater(t, `{"capabilities":{"engineUpgrade":"1.1"}}`, status())
			fake.write("model-source.json", map[string]any{"mode": mode})
			before := recordedCalls(fake)
			lib.StartStartupRestore(t.Context(), RestoreOptions{KitUpdater: updater})
			waitForStartupRestore(t, lib)
			if state := readStartupState(t, updater); state.LastSyncedAppVersion != updater.lingerVersion || state.LastAttemptedAppVersion != "" {
				t.Fatalf("unexpected fresh-install state %+v", state)
			}
			updater.lingerVersion = "0.3.0"
			lib.StartStartupRestore(t.Context(), RestoreOptions{KitUpdater: updater})
			waitForStartupRestore(t, lib)
			if hits.Load() != 0 || !slices.Equal(before, recordedCalls(fake)) {
				t.Fatalf("unexpected requests %d or CLI calls %v", hits.Load(), recordedCalls(fake))
			}
		})
	}
}

func TestStartupSyncVersionTransitions(t *testing.T) {
	for _, evidence := range []string{"record", "resume", "corrupt_state"} {
		t.Run(evidence, func(t *testing.T) {
			fake, _, u, hits := setupPhase2LibraryAndUpdater(t, "", status())
			if evidence == "record" {
				writeDiskModelRecord(t, fake.state, "model.json", model(testModel, "idle"))
			} else if err := WriteResumeLocalModels(fake.state, nil); err != nil {
				t.Fatal(err)
			}
			if evidence == "corrupt_state" {
				if err := os.WriteFile(filepath.Join(u.toolsRoot, "app-sync-state.json"), []byte("{"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			u.syncKitOnStartup(t.Context())
			u.syncKitOnStartup(t.Context())
			state := readStartupState(t, u)
			if hits.Load() != 1 || state.LastSyncedAppVersion != u.lingerVersion || state.LastAttemptedAppVersion != u.lingerVersion || state.LastSyncedAt == "" {
				t.Fatalf("legacy upgrade requested %d times, state %+v", hits.Load(), state)
			}
			u.lingerVersion = "0.3.0"
			u.syncKitOnStartup(t.Context())
			if hits.Load() != 2 || readStartupState(t, u).LastSyncedAppVersion != "0.3.0" {
				t.Fatal("new app version did not sync exactly once")
			}
		})
	}
}

func TestStartupManifestTimeoutFailsOpenOnce(t *testing.T) {
	fake, lib, u, _ := setupPhase2LibraryAndUpdater(t, "", status(model(testModel, "idle")))
	prepareStoppedModel(t, fake)
	var hits atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		<-r.Context().Done()
	}))
	defer server.Close()
	u.httpClient = newRoutedTLSClient(server)
	u.disableNpmFallback = false
	start := time.Now()
	lib.StartStartupRestore(t.Context(), RestoreOptions{KitUpdater: u})
	waitFor(t, "load after slow manifest", func() bool {
		return strings.Contains(strings.Join(recordedCalls(fake), "\n"), "load "+testModel)
	})
	if elapsed := time.Since(start); elapsed < 2400*time.Millisecond || elapsed > 4*time.Second {
		t.Fatalf("load started after %v", elapsed)
	}
	waitForStartupRestore(t, lib)
	if _, exists := ReadResumeLocalModels(fake.state); exists {
		t.Fatal("restore failed to finish")
	}
	// Recreate the updater to exercise the durable offline guard.
	restarted := NewKitUpdater(KitUpdaterOptions{ToolHandle: lib.ToolHandle(), ToolsRoot: u.toolsRoot, Library: lib, LingerVersion: u.lingerVersion, HTTPClient: newRoutedTLSClient(server)})
	defer restarted.Close()
	restarted.syncKitOnStartup(t.Context())
	state := readStartupState(t, u)
	if hits.Load() != 1 || state.LastAttemptedAppVersion != u.lingerVersion || state.LastSyncedAppVersion != "" || u.Status().State == KitUpdateStateFailed {
		t.Fatalf("offline boot requests %d, state %+v", hits.Load(), state)
	}
}

func TestStartupManifestBudgetBoundsUnresponsiveTransport(t *testing.T) {
	_, _, updater, _ := setupPhase2LibraryAndUpdater(t, "", status())
	release := make(chan struct{})
	defer close(release)
	updater.httpClient = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		<-release
		return nil, r.Context().Err()
	})}
	start := time.Now()
	result := updater.boundedStartupSync(t.Context())
	if elapsed := time.Since(start); result.outcome != prefetchPhase1Canceled || elapsed < 2400*time.Millisecond || elapsed > 4*time.Second {
		t.Fatalf("unresponsive manifest returned %s after %v", result.outcome, elapsed)
	}
}

func prepareStoppedModel(t *testing.T, fake *fakeTool) {
	t.Helper()
	writeDiskModelRecord(t, fake.state, "model.json", model(testModel, "idle"))
	if err := WriteResumeLocalModels(fake.state, []string{testModel}); err != nil {
		t.Fatal(err)
	}
	fake.script("load", fakeScript{
		Lines:       []fakeLine{{Line: resultLine(testModel)}},
		StatusAfter: mustJSONBytes(t, status(model(testModel, "loaded"))),
	})
}

func successfulEngineUpgrade() fakeScript {
	return fakeScript{Lines: []fakeLine{
		{Line: json.RawMessage(`{"schema":"localmodels.library-upgrade-event/v1","event":"model_done","ok":true,"status":"upgraded"}`)},
		{Line: json.RawMessage(`{"schema":"localmodels.library-upgrade-event/v1","event":"result","ok":true}`)},
	}}
}

func TestStartupApplyStagedBeforeSingleLoad(t *testing.T) {
	for _, tc := range []struct {
		name, capability string
		staged           bool
		receipt          string
		wantUpgrade      bool
	}{
		{"offline_apply", "1.1", true, "", true},
		{"legacy_zero_cost", "1.0", true, "", true},
		{"legacy_receipt", "1.0", false, testEngineVersion, false},
		{"disk_cost", "1.0", true, testEngineVersion, false},
		{"missing_cost", "1.0", true, testEngineVersion, false},
		{"explicitly_not_ready", "1.0", true, testEngineVersion, false},
		{"partial_zero_cost", "1.0", true, "", false},
		{"no_weight_reuse", "1.0", true, "", false},
		{"unstaged", "1.0", false, "", false},
		{"wrong_target", "1.0", false, "older", false},
		{"unsupported", "0.0", true, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := modelWithEngineUpdate(testModel, "idle", true, "")
			if tc.staged {
				update := row["engine_update"].(map[string]any)
				update["download_bytes"], update["disk_delta_bytes"] = 0, 0
				switch tc.name {
				case "explicitly_not_ready":
					update["staged_ready"] = false
				case "disk_cost":
					update["disk_delta_bytes"] = 120000000
					update["staged_ready"] = true
				case "partial_zero_cost", "missing_cost":
					delete(update, "disk_delta_bytes")
				case "no_weight_reuse":
					update["reuses_weights"] = false
				}
			}
			caps := fmt.Sprintf(`{"capabilities":{"engineUpgrade":%q}}`, tc.capability)
			if tc.name == "unsupported" {
				caps = `{"capabilities":{"engineUpgrade":false}}`
			}
			fake, lib, u, hits := setupPhase2LibraryAndUpdater(t, caps, status(row))
			u.syncKitOnStartup(t.Context())
			prepareStoppedModel(t, fake)
			fake.script("upgrade", successfulEngineUpgrade())
			lib.setStagedEngine(testModel, tc.receipt)
			lib.StartStartupRestore(t.Context(), RestoreOptions{KitUpdater: u})
			waitForStartupRestore(t, lib)
			calls := strings.Join(recordedCalls(fake), "\n")
			upgrade := strings.Index(calls, "upgrade --model "+testModel)
			load := strings.Index(calls, "load "+testModel)
			if (upgrade >= 0) != tc.wantUpgrade || upgrade >= load || strings.Count(calls, "load "+testModel) != 1 || hits.Load() != 0 {
				t.Fatalf("unexpected startup sequence, HTTP requests %d, calls %s", hits.Load(), calls)
			}
			if tc.capability == "1.1" && !strings.Contains(calls, "--apply-staged --only-unloaded --cached-facts --base-dir") {
				t.Fatalf("missing offline flags in %s", calls)
			}
			if tc.capability != "1.1" && strings.Contains(calls, "--apply-staged") {
				t.Fatalf("unexpected flags in %s", calls)
			}
			if lib.stagedEngines()[testModel].TargetVersion != "" {
				t.Fatal("stale or applied receipt survived")
			}
		})
	}
}

func TestStartupSyncAfterPrefetch(t *testing.T) {
	for _, stall := range []bool{false, true} {
		t.Run(fmt.Sprintf("archive_stall_%t", stall), func(t *testing.T) {
			idle := modelWithEngineUpdate(testModel, "idle", true, "")
			fake, oldLib, old, _ := setupPhase2LibraryAndUpdater(t, `{"version":"0.2.2","capabilities":{"engineUpgrade":"1.0"}}`, status(idle))
			prepareStoppedModel(t, fake)
			old.syncKitOnStartup(t.Context())
			costs := idle["engine_update"].(map[string]any)
			costs["download_bytes"], costs["disk_delta_bytes"] = 0, 0
			fake.script("upgrade-stage", fakeScript{StatusAfter: mustJSONBytes(t, status(idle)), Lines: []fakeLine{
				{Line: json.RawMessage(`{"schema":"localmodels.library-upgrade-event/v1","event":"stage_done","ok":true}`)},
				{Line: json.RawMessage(`{"schema":"localmodels.library-upgrade-event/v1","event":"result","ok":true}`)},
			}})
			old.TriggerAppUpdatePrefetch(t.Context(), "0.2.15", "app_bundle")
			if !strings.Contains(strings.Join(recordedCalls(fake), "\n"), "upgrade --model "+testModel+" --stage-only") || oldLib.stagedEngines()[testModel].TargetVersion != testEngineVersion {
				t.Fatal("pre-restart staging did not finish")
			}
			checkPrivateState(t, filepath.Join(fake.state, "staged-engines.json"))
			old.Close()
			oldLib.Close()

			lib := newLibrary(t, fake, &recorder{}, time.Millisecond)
			signer := newTestKitSigner(t, "startup", 77)
			rt := makeFakePrefetchRuntime(t, "3.12.16-r20260325.1a2b3c4d", "")
			doc := status(idle)
			doc["tool_version"] = "0.2.5"
			kit := buildPrefetchV2ThinKit(t, "0.2.5", strings.Repeat("d", 40), rt, "1.1", string(mustJSONBytes(t, doc)))
			manifest, sig := signV2KitManifestForArchive(t, signer, KitChannelStable, 305, kit, func(m map[string]any) {
				m["compatibility"].(map[string]any)["minLingerVersion"] = "0.2.15"
				m["compatibility"].(map[string]any)["minDaemonVersion"] = "0.70.0"
			})
			loaded := status(model(testModel, "loaded"))
			loaded["tool_version"] = "0.2.5"
			fake.write("loaded_status.json", loaded)
			var archives atomic.Int32
			ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.ContentLength != 0 || r.URL.RawQuery != "" || r.UserAgent() != kitHTTPUserAgent ||
					r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" || strings.Contains(fmt.Sprint(r.Header)+r.URL.String(), "0.2.15") {
					t.Errorf("unexpected startup HTTP request to %s", r.URL.Path)
				}
				switch r.URL.Path {
				case "/cli/localmodels/channels/v4/stable/manifest.json":
					_, _ = w.Write(manifest)
				case "/cli/localmodels/channels/v4/stable/manifest.json.sig":
					_, _ = w.Write([]byte(sig))
				case "/cli/localmodels/" + kit.version + "/" + CurrentKitTarget() + ".tgz":
					archives.Add(1)
					if stall {
						<-r.Context().Done()
						return
					}
					_, _ = w.Write(kit.archiveBytes)
				case "/cli/localmodels/python/" + rt.version + "/" + CurrentKitTarget() + ".tgz":
					archives.Add(1)
					_, _ = w.Write(rt.archiveBytes)
				default:
					t.Errorf("unexpected URL %s", r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			defer ts.Close()
			u := NewKitUpdater(KitUpdaterOptions{
				ToolHandle: lib.ToolHandle(), BundledTool: old.bundledTool, ToolsRoot: old.toolsRoot, Library: lib,
				LingerVersion: "0.2.14", DaemonVersion: "0.80.0", PublicKeys: signer.publicKeys(),
				HTTPClient: newRoutedTLSClient(ts), DisableNpmFallback: true, DisableAutoCheck: true,
			})
			defer u.Close()
			if result := u.boundedStartupSync(t.Context()); result.outcome != prefetchPhase1Incompatible || archives.Load() != 0 {
				t.Fatalf("kit accepted before app update: %+v", result)
			}
			u.lingerVersion = "0.2.15"
			start := time.Now()
			lib.StartStartupRestore(t.Context(), RestoreOptions{KitUpdater: u})
			if stall {
				waitFor(t, "bounded sync to yield to restore", func() bool {
					return strings.Contains(strings.Join(recordedCalls(fake), "\n"), "upgrade --model "+testModel+" --base-dir")
				})
				if elapsed := time.Since(start); elapsed > startupSyncTimeout {
					t.Fatalf("startup sync exceeded its wall clock cap: %v", elapsed)
				}
			}
			waitForStartupRestore(t, lib)
			state := readStartupState(t, u)
			if stall {
				if elapsed := time.Since(start); elapsed < startupApplyTimeout || elapsed > startupSyncTimeout+4*time.Second || archives.Load() == 0 || state.LastSyncedAppVersion != "0.2.14" ||
					state.LastAttemptedAppVersion != "0.2.15" || u.Status().State == KitUpdateStateFailed || !strings.Contains(strings.Join(recordedCalls(fake), "\n"), "load "+testModel) {
					t.Fatalf("failed to restore on the old kit after %v, state %+v", elapsed, state)
				}
				return
			}
			if state.LastSyncedAppVersion != "0.2.15" || lib.currentTool().VersionFromDisk() != "0.2.5" || archives.Load() != 2 {
				t.Fatalf("kit was not applied, state %+v, updater %+v", state, u.Status())
			}
			raw, err := os.ReadFile(filepath.Join(fake.state, "upgrade_calls.log"))
			calls := strings.Split(strings.TrimSpace(string(raw)), "\n")
			if err != nil || len(calls) != 2 || !strings.Contains(calls[0], "upgrade --model "+testModel+" --apply-staged --only-unloaded --cached-facts") ||
				!strings.Contains(calls[1], "library load "+testModel) || lib.stagedEngines()[testModel].TargetVersion != "" {
				t.Fatalf("expected a single load after applying the staged engine, got %v, %v", calls, err)
			}
			if row := modelState(*lib.Snapshot(), testModel); row == nil || row.State != "loaded" || row.EngineUpdate != nil {
				t.Fatalf("unexpected final status %+v", row)
			}
		})
	}
}

func TestColdVersionedEngineBeforeRestore(t *testing.T) {
	for _, reject := range []bool{false, true} {
		t.Run(fmt.Sprintf("rejected_%t", reject), func(t *testing.T) {
			row := modelWithEngineUpdate(testModel, "idle", true, "")
			row["engine_update"].(map[string]any)["staged_ready"] = true
			fake, initial, _, _ := maintenanceLibrary(t, "1.1", row)
			initial.Close()
			prepareStoppedModel(t, fake)
			facts := filepath.Join(fake.state, "facts")
			if err := os.MkdirAll(facts, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := writeFileAtomic(facts, "local.json", []byte("{}")); err != nil {
				t.Fatal(err)
			}
			fake.script("upgrade", successfulEngineUpgrade())
			lib := newLibrary(t, fake, &recorder{}, time.Millisecond)
			if reject {
				lib.recordEngineOutcome(engineTarget{testModel, testEngineVersion}, engineRejected)
			}
			if lib.Snapshot() != nil {
				t.Fatal("expected a cold library")
			}
			u := NewKitUpdater(KitUpdaterOptions{ToolHandle: lib.ToolHandle(), Library: lib, ToolsRoot: t.TempDir()})
			defer u.Close()
			if _, err := lib.RestoreOnStartup(t.Context(), RestoreOptions{KitUpdater: u}); err != nil {
				t.Fatal(err)
			}
			calls := strings.Join(recordedCalls(fake), "\n")
			check := strings.Index(calls, "--facts "+filepath.Join(fake.state, "facts", "local.json"))
			upgrade := strings.Index(calls, "upgrade --model "+testModel+" --apply-staged --only-unloaded --cached-facts")
			load := strings.Index(calls, "load "+testModel)
			if check < 0 || check >= load || strings.Count(calls, "load "+testModel) != 1 ||
				reject && upgrade >= 0 || !reject && (upgrade <= check || upgrade >= load) {
				t.Fatalf("wrong cold restore order, rejected=%t: %s", reject, calls)
			}
		})
	}
}

func TestStartupAutomaticUpdatePreference(t *testing.T) {
	for _, tc := range []struct {
		name            string
		environment     map[string]string
		disable, optOut bool
	}{
		{name: "default"},
		{name: "manual updates only", optOut: true},
		{name: "environment", environment: map[string]string{KitAutoUpdateEnvVar: "0"}},
		{name: "disabled by host", disable: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := modelWithEngineUpdate(testModel, "idle", true, "")
			row["engine_update"].(map[string]any)["staged_ready"] = true
			fake, lib, old, hits := setupPhase2LibraryAndUpdater(t, `{"capabilities":{"engineUpgrade":"1.1"}}`, status(row))
			prepareStoppedModel(t, fake)
			fake.script("upgrade", successfulEngineUpgrade())
			lib.setStagedEngine(testModel, testEngineVersion)
			old.saveAppSyncState(appSyncState{LastSyncedAppVersion: "0.2.13"})
			if tc.optOut {
				if _, err := old.SetAutoUpdateEnabled(false); err != nil {
					t.Fatal(err)
				}
			}
			old.Close()
			u := NewKitUpdater(KitUpdaterOptions{
				ToolHandle: lib.ToolHandle(), BundledTool: old.bundledTool, ToolsRoot: old.toolsRoot, Library: lib,
				LingerVersion: "0.2.14", DaemonVersion: "0.80.0", StateDirectory: fake.state, HTTPClient: old.httpClient,
				DisableNpmFallback: true, DisableAutoCheck: true, Environment: tc.environment, DisableAutoUpdate: tc.disable,
			})
			defer u.Close()
			lib.StartStartupRestore(t.Context(), RestoreOptions{KitUpdater: u})
			waitForStartupRestore(t, lib)
			calls := strings.Join(recordedCalls(fake), "\n")
			if strings.Count(calls, "load "+testModel) != 1 {
				t.Fatalf("expected one normal restore, got %s", calls)
			}
			state := readStartupState(t, u)
			if tc.name == "default" {
				if !u.Status().AutoUpdateEnabled || hits.Load() != 1 || state.LastSyncedAppVersion != u.lingerVersion || len(upgrades(fake)) != 1 ||
					!strings.Contains(calls, "--apply-staged --only-unloaded --cached-facts") {
					t.Fatalf("default startup made %d requests, state %+v, calls %s", hits.Load(), state, calls)
				}
				return
			}
			u.TriggerAppUpdatePrefetch(t.Context(), "0.2.15", "desktop_shell")
			if u.Status().AutoUpdateEnabled || hits.Load() != 0 || state.LastSyncedAppVersion != "0.2.13" || state.LastAttemptedAppVersion != "" ||
				len(upgrades(fake)) != 0 || lib.stagedEngines()[testModel].TargetVersion != testEngineVersion {
				t.Fatalf("manual updates only made %d requests, state %+v, calls %s", hits.Load(), state, calls)
			}
		})
	}
}

func TestStartupOptOutBeforeActivationStillRestoresModel(t *testing.T) {
	fake, lib, u, _ := startupRecoveryFixture(t)
	lib.setStagedEngine(testModel, testEngineVersion)
	u.prepareComputerConfig = func(string, string) (func() error, func(), error) {
		if _, err := u.SetAutoUpdateEnabled(false); err != nil {
			t.Error(err)
		}
		return func() error {
			t.Error("canceled startup reached the config write")
			return nil
		}, func() {}, nil
	}
	lib.StartStartupRestore(t.Context(), RestoreOptions{KitUpdater: u})
	waitForStartupRestore(t, lib)
	state := readStartupState(t, u)
	if u.Status().AutoUpdateEnabled || u.Status().AutoUpdated || lib.ToolHandle().ActiveOrigin() != KitOriginBundled ||
		state.LastSyncedAppVersion != "" || state.LastAttemptedAppVersion != u.lingerVersion {
		t.Fatalf("startup opt-out failed: state %+v, status %+v", state, u.Status())
	}
	calls := strings.Join(recordedCalls(fake), "\n")
	if strings.Count(calls, "load "+testModel) != 1 || len(upgrades(fake)) != 0 || lib.stagedEngines()[testModel].TargetVersion != testEngineVersion {
		t.Fatalf("expected only the normal load with staged files retained, got %s", calls)
	}
}
