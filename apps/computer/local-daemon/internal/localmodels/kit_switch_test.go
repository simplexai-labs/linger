package localmodels

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/computerconfig"
	wire "github.com/simplexai-labs/linger/contracts-go/runnergateway"
)

func TestKitCommitCannotInterruptStagedStatus(t *testing.T) {
	row := modelWithEngineUpdate(testModel, "idle", true, "")
	update := row["engine_update"].(map[string]any)
	update["download_bytes"], update["disk_delta_bytes"] = 0, 0
	fake, lib, u, _ := setupPhase2LibraryAndUpdater(t, `{"version":"0.2.2","capabilities":{"engineUpgrade":"1.0"}}`, status(row))
	prepareStoppedModel(t, fake)
	fake.script("upgrade", successfulEngineUpgrade())
	fake.write("status-wait", true)
	release := sync.OnceFunc(func() { _ = os.Remove(filepath.Join(fake.state, "status-wait")) })
	defer release()
	_, stop := lib.stopState()
	prior := lib.currentTool()
	candidate := newFakeTool(t)
	view := verifiedKitStatus{commits: lib.commits, specGen: lib.specGen}
	done := make(chan struct{})
	go func() {
		defer close(done)
		lib.applyStagedBeforeLoad(t.Context(), testModel)
	}()
	waitFor(t, "legacy status", func() bool {
		_, err := os.Stat(filepath.Join(fake.state, "status-entered"))
		return err == nil
	})
	err := u.commitVerifiedKit(t.Context(), &candidate.tool, view, stop)
	release()
	<-done
	if err == nil || lib.currentTool().ModuleDirectory != prior.ModuleDirectory || len(upgrades(fake)) != 1 {
		t.Fatal("the tool changed underneath a pre-load status and apply")
	}
	lib.lifecycleMu.Lock()
	err = u.commitVerifiedKit(t.Context(), &candidate.tool, view, stop)
	lib.lifecycleMu.Unlock()
	if err == nil {
		t.Fatal("commit entered the restore lifecycle before load")
	}
}

func TestKitBlockedGatewayAllowsAuthoritativeRestore(t *testing.T) {
	fake := newFakeTool(t)
	writeDiskModelRecord(t, fake.state, "model.json", map[string]any{"id": testModel, "state": "loaded", "pi_model": testPiModel})
	if err := WriteResumeLocalModels(fake.state, []string{testModel}); err != nil {
		t.Fatal(err)
	}
	fake.write("status.json", status(model(testModel, "loaded")))
	lib := newLibrary(t, fake, &recorder{}, time.Second)
	entered := make(chan struct{})
	gate := make(chan struct{})
	release := sync.OnceFunc(func() { close(gate) })
	defer release()
	delivered := make(chan string, 8)
	lib.publish = func(s wire.LocalModelsSnapshot) {
		if s.ToolVersion == "blocked" {
			close(entered)
			<-gate
		}
		delivered <- s.ToolVersion
	}
	publish := func(version string) {
		lib.publishMu.Lock()
		defer lib.publishMu.Unlock()
		lib.queueSnapshotLocked(wire.LocalModelsSnapshot{ToolVersion: version})
	}
	publish("blocked")
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("initial Gateway notification was not dispatched")
	}
	// The fresh status must replace this pending delivery.
	publish("superseded")
	done := make(chan bool, 1)
	go func() {
		res, err := lib.RestoreOnStartup(t.Context(), RestoreOptions{})
		done <- err == nil && len(res.AlreadyHealthy) == 1 && len(recordedCalls(fake)) > 0
	}()
	select {
	case ok := <-done:
		if !ok {
			t.Fatal("restore did not confirm the loaded engine by status")
		}
	case <-time.After(4 * time.Second):
		release()
		<-done
		t.Fatal("a blocked Gateway send delayed the authoritative restore refresh")
	}
	release()
	for _, version := range []string{"blocked", "0.9.0"} {
		select {
		case got := <-delivered:
			if got != version {
				t.Fatalf("got snapshot %q before %q", got, version)
			}
		case <-time.After(time.Second):
			t.Fatalf("missing snapshot %q", version)
		}
	}
}

func diskRestoreProfile(t *testing.T) (*fakeTool, *Library, DirectPiModelSpec) {
	t.Helper()
	fake := newFakeTool(t)
	lib := newLibrary(t, fake, &recorder{}, time.Second)
	lib.backgroundRefresh = func() {} // Inspect the profile before the next full refresh.
	spec := DirectPiModelSpec{
		Provider: "localmodels-lib-test", Model: "test", PiModel: "localmodels-lib-test/test",
		API: "openai-completions", BaseURL: startHealthServer(t).URL + "/v1",
	}
	writeDiskModelRecord(t, fake.state, "model.json", map[string]any{
		"id": testModel, "state": "loaded", "pi_spec": spec,
	})
	return fake, lib, spec
}

// The candidate has its own status gate so the active tool can still
// refresh or serve a model selection while verification is in flight.
func pauseKitProbe(t *testing.T, lib *Library, fail bool) func() {
	t.Helper()
	candidate := newFakeTool(t)
	candidate.write("status-wait", true)
	candidate.write("status.json", status(model("candidate:Q4", "idle")))
	if fail {
		candidate.write("status-exit", 1)
	}
	_, gen := lib.stopState()
	u := &KitUpdater{library: lib, toolHandle: lib.ToolHandle(), liveVerifyTimeout: 15 * time.Second, now: time.Now}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		view, err := u.probeKit(ctx, &candidate.tool, gen)
		if err == nil {
			err = u.commitVerifiedKit(ctx, &candidate.tool, view, gen)
		}
		done <- err
	}()
	release := sync.OnceFunc(func() {
		defer cancel()
		if !fail {
			cancel()
		}
		_ = os.Remove(filepath.Join(candidate.state, "status-wait"))
		if err := <-done; err == nil {
			t.Error("invalid candidate was accepted")
		}
	})
	t.Cleanup(release)
	waitFor(t, "candidate status", func() bool {
		_, err := os.Stat(filepath.Join(candidate.state, "status-entered"))
		return err == nil
	})
	return release
}

func TestKitProbePreservesConcurrentDiskRestore(t *testing.T) {
	fake, lib, live := diskRestoreProfile(t)
	release := pauseKitProbe(t, lib, false)
	result, err := lib.RestoreOnStartup(t.Context(), RestoreOptions{})
	if err != nil || !reflect.DeepEqual(result.AlreadyHealthy, []string{testModel}) {
		t.Fatalf("restore failed during the probe: %+v, %v", result, err)
	}
	instance := lib.LoadedPiModel(live.PiModel)
	release()
	if lib.Snapshot() != nil || len(recordedCalls(fake)) != 0 || lib.ToolHandle().ActiveOrigin() != KitOriginBundled {
		t.Fatal("a canceled candidate disturbed the cold library")
	}
	if instance == nil || lib.LoadedPiModel(live.PiModel) != instance || !managedPiMatchesLocalSpec(fake.state, live) {
		t.Fatal("disk restore lost its serving endpoint or profile")
	}
	if got, ok := lib.PiSpecForModel(live.PiModel); !ok || got.BaseURL != live.BaseURL {
		t.Fatal("disk restore lost its registered provider")
	}
}

func TestKitProbePreservesConcurrentProfileChanges(t *testing.T) {
	for _, operation := range []string{"refresh", "one-shot", "apply"} {
		t.Run(operation, func(t *testing.T) {
			fake := newFakeTool(t)
			lib := newLibrary(t, fake, &recorder{}, time.Second)
			source := NewModelSource(ModelSourceOptions{StateDirectory: fake.state, Library: lib, Tool: &fake.tool})
			defer source.Close()
			lib.withPiSettingsSync = source.WithPiSettingsSync
			const prior = "localmodels-lib-a/a"
			a := withFakeEndpoint(model("a:Q4", "loaded"), newFakeInferenceServer(t).URL, "a:Q4")
			a["pi_model"] = prior
			b := withFakeEndpoint(model(testModel, "loaded"), newFakeInferenceServer(t).URL, testModel)
			fake.write("status.json", status(a, b))
			var observed atomic.Int32
			lib.publish = func(snapshot wire.LocalModelsSnapshot) {
				if len(snapshot.Models) != 2 || snapshot.ToolVersion != "0.9.0" {
					t.Errorf("unexpected publication during verification: %+v", snapshot)
				}
				observed.Add(1)
			}
			if !lib.Refresh(t.Context()).Available || len(lib.Specs()) != 2 {
				t.Fatal("missing prior providers")
			}
			selectModel := func(model string) {
				t.Helper()
				if _, selected, err := SyncLocalPiProfile(fake.state, lib.Specs(), model); err != nil || !sameLocalPiModel(selected, model) {
					t.Fatalf("profile selection failed: %q, %v", selected, err)
				}
				if err := WriteModelSourceState(fake.state, storedModelSourceFile{Mode: "local", Runtime: "pi", RuntimeModel: model}); err != nil {
					t.Fatal(err)
				}
			}
			selectModel(prior)
			lib.waitForSnapshotDelivery(t.Context())
			release := pauseKitProbe(t, lib, operation == "refresh")
			want := NormalizeLocalPiModel(testPiModel)
			switch operation {
			case "refresh":
				want = prior
				if !lib.Refresh(t.Context()).Available {
					t.Fatal("prior kit refresh failed")
				}
			case "one-shot":
				selectModel(want)
			case "apply":
				selected, err := source.Apply(t.Context(), ModelSourceApply{Mode: "local", LocalModelID: testModel})
				if err != nil || !sameLocalPiModel(selected.RuntimeModel, want) {
					t.Fatalf("source selection failed: %q, %v", selected.RuntimeModel, err)
				}
			}
			lib.waitForSnapshotDelivery(t.Context())
			count, specs := observed.Load(), lib.Specs()
			release()
			lib.waitForSnapshotDelivery(t.Context())
			dir := ManagedPiDir(fake.state)
			settings := readManagedPiSettings(dir)
			if lib.ToolHandle().ActiveOrigin() != KitOriginBundled || observed.Load() != count || len(specs) != 2 ||
				!reflect.DeepEqual(lib.Specs(), specs) || len(readManagedPiModels(dir)) != 2 {
				t.Fatal("failed verification modified the live providers or catalog")
			}
			overlay := ReadOverlay(fake.state)
			if !sameLocalPiModel(settings.DefaultProvider+"/"+settings.DefaultModel, want) ||
				overlay == nil || !sameLocalPiModel(overlay.RuntimeModel, want) {
				t.Fatalf("verification changed the selected model, expected %q", want)
			}
		})
	}
}

func testConfigWriter(write func(string, string) error) PrepareKitConfig {
	return func(python, module string) (func() error, func(), error) {
		return func() error { return write(python, module) }, func() {}, nil
	}
}

func bundledComputerConfig(t *testing.T, u *KitUpdater) (string, func(*Tool) error) {
	t.Helper()
	prior := u.bundledTool
	u.toolHandle.SwapWithOrigin(prior, KitOriginBundled)
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(dir, "computer.json")
	doc := map[string]any{
		"runner_id": "test", "display_name": "test", "state_directory": t.TempDir(),
		"gateway": map[string]string{"url": "wss://example.test/ws", "token_env": "TEST_TOKEN"},
		"local_models": map[string]string{"python": prior.Python, "module_directory": prior.ModuleDirectory,
			"state_directory": prior.StateDirectory, "base_directory": prior.BaseDirectory},
	}
	if err := os.WriteFile(config, mustJSONBytes(t, doc), 0o600); err != nil {
		t.Fatal(err)
	}
	claims := []byte(`{"runner_id":"test","tenant_owners":[{"tenant_id":"tenant","owner_actor_id":"owner"}]}`)
	env := map[string]string{"TEST_TOKEN": "sr1." + base64.RawURLEncoding.EncodeToString(claims) + ".sig"}
	reload := func(tool *Tool) error {
		cfg, err := computerconfig.Load(config, env)
		if err == nil {
			tool.Python, tool.ModuleDirectory = cfg.LocalModels.Python, cfg.LocalModels.ModuleDirectory
		}
		return err
	}
	return config, reload
}

func TestKitResolutionWaitsForFinalAdmission(t *testing.T) {
	_, _, u, _ := startupRecoveryFixture(t)
	config, reload := bundledComputerConfig(t, u)
	prior := u.toolHandle.Current()
	entered, release := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	u.prepareComputerConfig = func(python, module string) (func() error, func(), error) {
		write, unlock, err := computerconfig.PrepareLocalModelsToolUpdate(config, python, module)
		close(entered)
		<-release
		return write, unlock, err
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan prefetchPhase1Result, 1)
	go func() { done <- u.runPrefetchPhase1(ctx, u.lingerVersion, "startup", make(chan struct{}, 1)) }()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("configuration preparation did not start")
	}
	if _, err := os.Stat(ActiveKitFilePath(u.toolsRoot)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("active pointer was visible before admission: %v", err)
	}
	configured := &Tool{}
	if err := reload(configured); err != nil || configured.ModuleDirectory != prior.ModuleDirectory {
		t.Fatalf("pending configuration escaped preparation: %v", err)
	}
	resolved := make(chan EffectiveKitResolution, 1)
	go func() {
		resolved <- ResolveEffectiveKit(u.toolsRoot, configured, ResolveEffectiveKitOptions{
			VerifyKitManifestOptions: u.verifyManifestOptions(), ReloadConfigured: reload,
		})
	}()
	select {
	case result := <-resolved:
		t.Fatalf("one-shot resolution escaped activation lock: %s", result.Reason)
	case <-time.After(100 * time.Millisecond):
	}
	cancel()
	unblock()
	<-done
	result := <-resolved
	if result.Err != nil || result.Origin != KitOriginBundled || result.Tool.ModuleDirectory != prior.ModuleDirectory {
		t.Fatalf("unexpected one-shot resolution after canceled activation: %s, %v", result.Reason, result.Err)
	}
}

func TestKitActivationRejectsUnreadablePriorRecord(t *testing.T) {
	_, _, u, _ := startupRecoveryFixture(t)
	path := ActiveKitFilePath(u.toolsRoot)
	// Reading a directory fails even when the test process can bypass mode bits.
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	var wrote bool
	u.prepareComputerConfig = testConfigWriter(func(string, string) error { wrote = true; return nil })
	st, err := u.activateStagedKit(t.Context(), &verifiedKitCandidate{manifest: KitManifestV2{Version: "0.2.5"}}, unpackedKitResult{}, false)
	info, statErr := os.Stat(path)
	if err == nil || st.ErrorCode != "active_read_failed" || statErr != nil || !info.IsDir() || wrote || u.toolHandle.ActiveOrigin() != KitOriginBundled {
		t.Fatalf("prior read failure modified serving state: code %s, error %v, stat %v", st.ErrorCode, err, statErr)
	}
}

func TestKitConfigRecoveryReportsBothFailures(t *testing.T) {
	_, _, u, _ := startupRecoveryFixture(t)
	restoreErr := errors.New("restore pointer")
	writeErr := errors.New("write configuration")
	u.writeActiveKitRecord = func(_ string, rec ActiveKitRecord) error {
		if rec.Signature == "prior" {
			return restoreErr
		}
		return nil
	}
	prior := &VerifiedActiveKit{Record: ActiveKitRecord{Signature: "prior"}}
	err := u.persistKit(t.Context(), &ActiveKitRecord{Signature: "next"}, prior, func() error { return writeErr })
	if !errors.Is(err, writeErr) || !errors.Is(err, restoreErr) {
		t.Fatalf("lost recovery error: %v", err)
	}
}

func TestKitRollbackInterruptsOldStatus(t *testing.T) {
	fake, lib, u, _ := startupRecoveryFixture(t)
	if r := u.runPrefetchPhase1(t.Context(), u.lingerVersion, "startup", make(chan struct{}, 1)); r.outcome != prefetchPhase1Applied {
		t.Fatalf("failed to activate fixture: %v", r.outcome)
	}
	fake.write("live-status-wait", true)
	defer os.Remove(filepath.Join(fake.state, "live-status-wait"))
	lib.statusTimeout = 30 * time.Second
	done := make(chan struct{})
	go func() { defer close(done); lib.Refresh(t.Context()) }()
	waitFor(t, "active kit status read", func() bool {
		_, err := os.Stat(filepath.Join(fake.state, "live-status-entered"))
		return err == nil
	})
	u.liveVerifyTimeout = 3 * time.Second
	start := time.Now()
	if _, err := u.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	<-done
	if snap := lib.Snapshot(); time.Since(start) > 5*time.Second || snap == nil || snap.ToolVersion != "0.2.2" || u.toolHandle.ActiveOrigin() != KitOriginBundled {
		t.Fatalf("rollback left an obsolete status or waited on the prior read: %+v after %v", snap, time.Since(start))
	}
}

func TestKitVoiceWorkDuringProbeRejectsFinalAdmission(t *testing.T) {
	for _, kind := range []string{sidecarKindSpeech, sidecarKindTts} {
		t.Run(kind, func(t *testing.T) {
			fake, lib, u, _ := startupRecoveryFixture(t)
			fake.write("live-status-wait", true)
			gate := filepath.Join(fake.state, "live-status-wait")
			defer os.Remove(gate)
			done := make(chan prefetchPhase1Result, 1)
			go func() { done <- u.runPrefetchPhase1(t.Context(), u.lingerVersion, "startup", make(chan struct{}, 1)) }()
			waitFor(t, "candidate verification", func() bool {
				_, err := os.Stat(filepath.Join(fake.state, "live-status-entered"))
				return err == nil
			})
			// Keep the child alive past the initial action reply. Only the
			// shared handle connects this old-tool job to the updater.
			fake.write("voice-gate", true)
			release := sync.OnceFunc(func() { _ = os.Remove(filepath.Join(fake.state, "voice-gate")) })
			defer release()
			fake.write(kind+"-download-script.json", fakeScript{Lines: []fakeLine{
				{Line: []byte(fmt.Sprintf(`{"schema":"localmodels.%s-event/v1","event":"progress","model":"voice","step":"download","done_bytes":1,"total_bytes":2}`, kind))},
				{WaitFile: "voice-gate", Line: []byte(fmt.Sprintf(`{"schema":"localmodels.%s-event/v1","event":"result","ok":true}`, kind))},
			}})
			deadline := time.Now().Add(5 * time.Second)
			if kind == sidecarKindSpeech {
				s := NewSpeech(SpeechOptions{ToolHandle: lib.ToolHandle(), Environment: fakeSpeechEnv(), JobDirectory: t.TempDir()})
				t.Cleanup(s.Close)
				if ref, answered := s.Act(t.Context(), SpeechAction{Name: SpeechActionDownload, Model: "voice"}, deadline); ref != nil || !answered {
					t.Fatalf("speech child was not accepted: %+v", ref)
				}
			} else {
				tts := NewTts(TtsOptions{ToolHandle: lib.ToolHandle(), Environment: fakeSpeechEnv(), JobDirectory: t.TempDir()})
				t.Cleanup(tts.Close)
				if ref, answered := tts.Act(t.Context(), TtsAction{Name: TtsActionDownload, Model: "voice"}, deadline); ref != nil || !answered {
					t.Fatalf("TTS child was not accepted: %+v", ref)
				}
			}
			if err := os.Remove(gate); err != nil {
				t.Fatal(err)
			}
			result := <-done
			if result.outcome == prefetchPhase1Applied || lib.ToolHandle().ActiveOrigin() != KitOriginBundled || u.activeJobCount() == 0 {
				t.Fatal("candidate activated during old-kit voice use")
			}
			if _, err := os.Stat(ActiveKitFilePath(u.toolsRoot)); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("unexpected pointer: %v", err)
			}
			release()
			waitFor(t, "voice child exit", func() bool { return u.activeJobCount() == 0 })
		})
	}
}

func TestKitActivationPreservesDiskRegistration(t *testing.T) {
	for _, stage := range []string{"before_admission", "writing_pointer"} {
		t.Run(stage, func(t *testing.T) {
			testKitDiskRegistration(t, stage)
		})
	}
}

func testKitDiskRegistration(t *testing.T, stage string) {
	fake, lib, u, _ := startupRecoveryFixture(t)
	lib.backgroundRefresh = func() {}
	live := DirectPiModelSpec{
		Provider: "localmodels-lib-restored", Model: "restored", PiModel: "localmodels-lib-restored/restored",
		API: "openai-completions", BaseURL: startHealthServer(t).URL + "/v1",
	}
	entered, release := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	verified := make(chan struct{})
	signalHealth := sync.OnceFunc(func() { close(verified) })
	lib.healthCheck = func(ctx context.Context, url string) bool {
		healthy := gatewayAnswers(ctx, url)
		if healthy {
			signalHealth()
		}
		return healthy
	}
	if stage == "before_admission" {
		u.prepareComputerConfig = func(_, _ string) (func() error, func(), error) {
			close(entered)
			<-release
			return nil, func() {}, nil
		}
	} else {
		u.writeActiveKitRecord = func(root string, record ActiveKitRecord) error {
			close(entered)
			<-release
			return WriteActiveKitRecord(root, record)
		}
	}
	done := make(chan prefetchPhase1Result, 1)
	go func() { done <- u.runPrefetchPhase1(t.Context(), u.lingerVersion, "startup", make(chan struct{}, 1)) }()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("activation did not reach the pointer write")
	}
	writeDiskModelRecord(t, fake.state, "model.json", map[string]any{
		"id": testModel, "state": "loaded", "pi_spec": live,
	})
	// Gateway welcome uses the same disk registration as startup restore,
	// without holding the lifecycle lock for the whole restore.
	registered := make(chan struct{})
	go func() {
		defer close(registered)
		if stage == "before_admission" {
			result, err := lib.RestoreOnStartup(t.Context(), RestoreOptions{})
			if err != nil || !reflect.DeepEqual(result.AlreadyHealthy, []string{testModel}) {
				t.Errorf("restore failed: %+v, %v", result, err)
			}
		} else {
			lib.BootstrapDiskFastPath(t.Context())
		}
	}()
	select {
	case <-verified:
	case <-time.After(3 * time.Second):
		t.Fatal("restore did not verify the live endpoint")
	}
	if stage == "before_admission" {
		<-registered
	} else {
		select {
		case <-registered:
			t.Error("disk registration escaped the active pointer write")
		case <-time.After(150 * time.Millisecond):
		}
	}
	unblock()
	result := <-done
	<-registered
	if result.outcome != prefetchPhase1Applied {
		t.Fatalf("activation failed: %s", result.outcome)
	}
	if got, ok := lib.PiSpecForModel(live.PiModel); !ok || got.BaseURL != live.BaseURL {
		t.Error("commit erased the disk-restored provider from the library")
	}
	if !managedPiMatchesLocalSpec(fake.state, live) {
		t.Error("commit erased the disk-restored provider from models.json")
	}
}

func TestKitActivationRejectsMissingReferencedManifest(t *testing.T) {
	_, _, u, _ := startupRecoveryFixture(t)
	if r := u.runPrefetchPhase1(t.Context(), u.lingerVersion, "startup", make(chan struct{}, 1)); r.outcome != prefetchPhase1Applied {
		t.Fatalf("activate prior kit: %v", r.outcome)
	}
	active, err := ReadVerifiedActiveKit(u.toolsRoot, u.verifyManifestOptions())
	if err != nil {
		t.Fatal(err)
	}
	path := ActiveKitFilePath(u.toolsRoot)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(active.KitDir, "tool.json")); err != nil {
		t.Fatal(err)
	}
	gen := u.toolHandle.Generation()
	st, err := u.activateStagedKit(t.Context(), &verifiedKitCandidate{manifest: KitManifestV2{Version: "0.2.6"}}, unpackedKitResult{}, false)
	after, readErr := os.ReadFile(path)
	if err == nil || st.ErrorCode != "active_read_failed" || readErr != nil || !reflect.DeepEqual(before, after) || u.toolHandle.Generation() != gen {
		t.Fatalf("missing tool.json treated as absent pointer: %s, %v, pointer read %v", st.ErrorCode, err, readErr)
	}
}

func TestKitDetachedVoiceDuringProbeRejectsAdmission(t *testing.T) {
	for _, kind := range []string{sidecarKindSpeech, sidecarKindTts} {
		for _, mode := range []string{"starting", "corrupt", "unreadable", "live_pid"} {
			t.Run(kind+"/"+mode, func(t *testing.T) {
				fake, lib, u, _ := startupRecoveryFixture(t)
				fake.write("live-status-wait", true)
				gate := filepath.Join(fake.state, "live-status-wait")
				defer os.Remove(gate)
				done := make(chan prefetchPhase1Result, 1)
				go func() { done <- u.runPrefetchPhase1(t.Context(), u.lingerVersion, "startup", make(chan struct{}, 1)) }()
				waitFor(t, "candidate verification", func() bool {
					_, err := os.Stat(filepath.Join(fake.state, "live-status-entered"))
					return err == nil
				})
				writeUnsettledVoiceRuntime(t, fake.state, kind, mode)
				if err := os.Remove(gate); err != nil {
					t.Fatal(err)
				}
				result := <-done
				if result.outcome == prefetchPhase1Applied || lib.ToolHandle().ActiveOrigin() != KitOriginBundled {
					t.Fatal("candidate activated with an unsettled detached voice runtime")
				}
				if _, err := os.Stat(ActiveKitFilePath(u.toolsRoot)); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("unexpected pointer: %v", err)
				}
			})
		}
	}
}

func TestKitFirstActivationPreservesBundledConfiguration(t *testing.T) {
	for _, failure := range []string{"admission", "active_write", "config_write"} {
		t.Run(failure, func(t *testing.T) {
			fake, _, u, _ := startupRecoveryFixture(t)
			config, reload := bundledComputerConfig(t, u)
			prior := u.toolHandle.Current()
			var writes int
			u.prepareComputerConfig = testConfigWriter(func(python, module string) error {
				writes++
				if failure == "config_write" {
					if _, err := ReadVerifiedActiveKit(u.toolsRoot, u.verifyManifestOptions()); err != nil {
						t.Errorf("config write preceded the durable active pointer: %v", err)
					}
					return errors.New("injected config failure")
				}
				if writes > 1 {
					return errors.New("configuration recovery unavailable")
				}
				return computerconfig.UpdateLocalModelsTool(config, python, module)
			})
			if failure == "active_write" {
				u.writeActiveKitRecord = func(string, ActiveKitRecord) error { return errors.New("injected pointer failure") }
			}
			fake.write("live-status-wait", true)
			gate := filepath.Join(fake.state, "live-status-wait")
			defer os.Remove(gate)
			done := make(chan prefetchPhase1Result, 1)
			go func() { done <- u.runPrefetchPhase1(t.Context(), u.lingerVersion, "startup", make(chan struct{}, 1)) }()
			waitFor(t, "candidate verification", func() bool {
				_, err := os.Stat(filepath.Join(fake.state, "live-status-entered"))
				return err == nil
			})
			if failure == "admission" {
				release, err := u.toolHandle.reserveVoice(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				defer release()
			}
			if err := os.Remove(gate); err != nil {
				t.Fatal(err)
			}
			if result := <-done; result.outcome == prefetchPhase1Applied || u.toolHandle.ActiveOrigin() != KitOriginBundled {
				t.Fatal("failed activation replaced the serving kit")
			}
			wantWrites := 0
			if failure == "config_write" {
				wantWrites = 1
			}
			if writes != wantWrites {
				t.Errorf("unexpected configuration writes during %s failure: %d", failure, writes)
			}
			if _, err := os.Stat(ActiveKitFilePath(u.toolsRoot)); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("unexpected active pointer after failure: %v", err)
			}
			if failure == "admission" {
				if _, err := os.Stat(BundledKitFilePath(u.toolsRoot)); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("bundled seed written before admission: %v", err)
				}
			} else {
				seed, _, err := ReadVerifiedBundledKit(u.toolsRoot, prior)
				if err != nil || seed.ModuleDirectory != prior.ModuleDirectory {
					t.Fatalf("original bundled seed missing: %v", err)
				}
			}
			got := ResolveEffectiveKit(u.toolsRoot, prior, ResolveEffectiveKitOptions{
				VerifyKitManifestOptions: u.verifyManifestOptions(), ReloadConfigured: reload,
			})
			if got.Err != nil || got.Origin != KitOriginBundled || got.Tool.ModuleDirectory != prior.ModuleDirectory {
				t.Errorf("locked reload treated the rejected kit as bundled: %s, %v", got.Reason, got.Err)
			}
		})
	}
}

func TestKitLocalApplyKeepsConcurrentDiskRegistration(t *testing.T) {
	fake, lib, u, _ := startupRecoveryFixture(t)
	const selected = "a:Q4"
	server := newFakeInferenceServer(t)
	row := withFakeEndpoint(model(selected, "loaded"), server.URL, selected)
	row["pi_model"] = "localmodels-lib-a/a"
	doc := status(row)
	doc["tool_version"] = "0.2.2"
	fake.write("status.json", doc)
	if !lib.Refresh(t.Context()).Available || len(lib.Specs()) != 1 {
		t.Fatal("missing prior provider")
	}
	a := lib.Specs()[0]
	doc["tool_version"] = "0.2.5"
	fake.write("live_status.json", doc)
	source := NewModelSource(ModelSourceOptions{StateDirectory: fake.state, Library: lib, ToolHandle: lib.ToolHandle()})
	defer source.Close()
	lib.withPiSettingsSync = source.WithPiSettingsSync
	entered, resume := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(resume) })
	defer release()
	var once sync.Once
	lib.healthCheck = func(_ context.Context, url string) bool {
		if !strings.HasPrefix(url, server.URL) {
			return true
		}
		if source.settingsSyncMu.TryRLock() {
			source.settingsSyncMu.RUnlock()
			return true
		}
		once.Do(func() { close(entered); <-resume })
		return true
	}
	applied := make(chan error, 1)
	go func() {
		_, err := source.Apply(t.Context(), ModelSourceApply{Mode: "local", LocalModelID: selected})
		applied <- err
	}()
	select {
	case <-entered:
	case err := <-applied:
		t.Fatalf("selection exited before the cached health check: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("selection did not reach cached health check")
	}
	if r := u.runPrefetchPhase1(t.Context(), u.lingerVersion, "startup", make(chan struct{}, 1)); r.outcome != prefetchPhase1Applied {
		t.Fatalf("activation failed: %s", r.outcome)
	}
	b := DirectPiModelSpec{Provider: "localmodels-lib-restored", Model: "restored", PiModel: "localmodels-lib-restored/restored", API: "openai-completions", BaseURL: startHealthServer(t).URL + "/v1"}
	writeDiskModelRecord(t, fake.state, "restored.json", map[string]any{"id": "restored:Q4", "state": "loaded", "pi_spec": b})
	lib.BootstrapDiskFastPath(t.Context())
	if len(lib.Specs()) != 2 || !source.settingsSyncMissed.Load() {
		t.Fatal("concurrent disk registration failed to reach the live catalog")
	}
	release()
	if err := <-applied; err != nil {
		t.Fatal(err)
	}
	if len(lib.Specs()) != 2 || !managedPiMatchesLocalSpec(fake.state, a) || !managedPiMatchesLocalSpec(fake.state, b) || source.settingsSyncMissed.Load() {
		t.Fatalf("selection lost a provider: memory %d, disk %d, missed %t", len(lib.Specs()), len(readManagedPiModels(ManagedPiDir(fake.state))), source.settingsSyncMissed.Load())
	}
	settings := readManagedPiSettings(ManagedPiDir(fake.state))
	if !sameLocalPiModel(settings.DefaultProvider+"/"+settings.DefaultModel, a.PiModel) {
		t.Fatal("concurrent registration replaced the user's selection")
	}
}

func TestLocalApplyKeepsRegistrationsDuringDiskScan(t *testing.T) {
	_, lib, a := diskRestoreProfile(t)
	b := DirectPiModelSpec{
		Provider: "localmodels-lib-b", Model: "b", PiModel: "localmodels-lib-b/b",
		API: "openai-completions", BaseURL: startHealthServer(t).URL + "/v1",
	}
	// The selection has read only A when Gateway finishes registering B.
	lib.healthCheck = func(ctx context.Context, _ string) bool {
		if !lib.ensureDiskPiProfileSynced(ctx, nil, b, 0) {
			t.Fatal("concurrent disk registration failed")
		}
		return true
	}
	if _, preferred, ok := lib.FastLoadedSpecsForApply(t.Context(), testModel); !ok || preferred != a.PiModel {
		t.Fatal("selection failed")
	}
	if _, found := lib.PiSpecForModel(b.PiModel); !found {
		t.Fatal("disk scan replaced a more recent registration")
	}
}
