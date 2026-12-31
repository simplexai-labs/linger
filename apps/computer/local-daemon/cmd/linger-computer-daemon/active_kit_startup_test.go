package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/linger/transport"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/localmodels"
)

func createStartupKitFixture(t *testing.T, toolsRoot, shaHex, version, commit string) (kitDir, pyPath, modDir, manifestSha string) {
	t.Helper()
	kitDir = filepath.Join(toolsRoot, shaHex)
	pythonRel := "python/bin/python3"
	if runtime.GOOS == "windows" {
		pythonRel = "python/python.exe"
	}
	moduleRel := "modules"
	pyPath = filepath.Join(kitDir, filepath.FromSlash(pythonRel))
	modDir = filepath.Join(kitDir, filepath.FromSlash(moduleRel))
	if err := os.MkdirAll(filepath.Dir(pyPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(modDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pyPath, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	pkgBytes, err := json.Marshal(map[string]string{"name": "@simplex/localmodels", "version": version})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(kitDir, "package.json"), pkgBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	target := localmodels.CurrentKitTarget()
	parts := strings.SplitN(target, "-", 2)
	toolJSON, err := json.Marshal(map[string]any{
		"schemaVersion": 1,
		"platform":      parts[0],
		"arch":          parts[1],
		"sourceCommit":  commit,
		"python":        pythonRel,
		"moduleDir":     moduleRel,
		"assets":        map[string]string{pythonRel: strings.Repeat("a", 64)},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(kitDir, "tool.json"), toolJSON, 0o600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(toolJSON)
	return kitDir, pyPath, modDir, hex.EncodeToString(sum[:])
}

func TestResolveStartupLocalModelsToolUsesVerifiedActiveKit(t *testing.T) {
	prevRelease := transport.ReleaseVersion
	transport.ReleaseVersion = "0.79.0"
	t.Cleanup(func() { transport.ReleaseVersion = prevRelease })

	seed := make([]byte, ed25519.SeedSize)
	for i := range seed {
		seed[i] = 0x77
	}
	priv := ed25519.NewKeyFromSeed(seed)
	pub := priv.Public().(ed25519.PublicKey)
	keyID := "startup-test-key"
	keys := map[string]ed25519.PublicKey{keyID: pub}

	base := t.TempDir()
	toolsRoot := filepath.Join(base, "tools", "localmodels")
	if err := os.MkdirAll(toolsRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	commitOld := strings.Repeat("1", 40)
	commitNew := strings.Repeat("2", 40)
	bundledSha := strings.Repeat("a", 64)
	activeSha := strings.Repeat("b", 64)

	_, bundledPy, bundledMod, _ := createStartupKitFixture(t, toolsRoot, bundledSha, "0.1.0-dev.112", commitOld)
	activeDir, activePy, activeMod, manifestSha := createStartupKitFixture(t, toolsRoot, activeSha, "0.1.0-dev.115", commitNew)

	target := localmodels.CurrentKitTarget()
	manifestObj := map[string]any{
		"schema":       2,
		"keyId":        keyID,
		"channel":      localmodels.KitChannelNext,
		"sequence":     115,
		"publishedAt":  "2026-12-06T00:00:00Z",
		"version":      "0.1.0.dev115",
		"npmVersion":   "0.1.0-dev.115",
		"sourceCommit": commitNew,
		"compatibility": map[string]any{
			"cliContract":      "3.1",
			"archiveLayout":    "npm-package-v1",
			"minLingerVersion": "0.2.2",
			"maxLingerVersion": nil,
			"minDaemonVersion": "0.79.0",
			"kitPythonMinor":   "3.12",
			"maxCatalogModels": 256,
			"diskSchemas": map[string]string{
				"runtimeIndex":  "localmodels.runtime-index/v1",
				"libraryStatus": "localmodels.library-status/v1",
				"libraryJob":    "localmodels.library-job/v1",
				"speechStatus":  "localmodels.speech-status/v1",
				"ttsStatus":     "localmodels.tts-status/v1",
			},
			"httpContracts": map[string]int{
				"speechSidecar": 1,
				"ttsSidecar":    1,
			},
		},
		"rollout": map[string]any{"percent": 100, "salt": "0.1.0.dev115"},
		"runtimeVersions": map[string]string{
			"claude": "2.1.290",
			"codex":  "0.170.0",
			"pi":     "1.3.0",
		},
		"runtimeBaselines": map[string]string{
			"claude": "2.1.282",
			"codex":  "0.166.0",
			"pi":     "1.2.0",
		},
		"kits": map[string]any{
			target: map[string]any{
				"url":            "https://downloads.example.com/kits/0.1.0.dev115/" + target + ".tgz",
				"sha256":         activeSha,
				"bytes":          102400,
				"sourceCommit":   commitNew,
				"manifestSha256": manifestSha,
			},
		},
	}
	raw, err := json.Marshal(manifestObj)
	if err != nil {
		t.Fatal(err)
	}
	sig := base64.StdEncoding.EncodeToString(ed25519.Sign(priv, raw))
	if err := localmodels.WriteActiveKitRecord(toolsRoot, localmodels.ActiveKitRecord{
		Schema:      localmodels.ActiveKitRecordSchema,
		ManifestRaw: string(raw),
		Signature:   sig,
		Target:      target,
		KitDir:      activeDir,
		UpdatedAt:   "2026-12-06T01:02:03Z",
	}); err != nil {
		t.Fatal(err)
	}

	bundledTool := &localmodels.Tool{
		Python:          bundledPy,
		ModuleDirectory: bundledMod,
		StateDirectory:  filepath.Join(base, "state"),
		BaseDirectory:   filepath.Join(base, "models"),
	}

	// 0. Unsolicited next active.json is rejected & retired under default stable policy.
	defaultHandle, defaultRes := resolveStartupLocalModelsTool(bundledTool, map[string]string{
		"LINGER_APP_VERSION": "0.2.5",
	}, startupLocalModelsOptions{retireStale: true, publicKeys: keys})
	if defaultRes.Origin != localmodels.KitOriginBundled || !defaultRes.RetiredStale || defaultRes.Reason != "active_channel_disallowed" || defaultHandle.Current().Python != bundledPy {
		t.Fatalf("expected unsolicited next active kit to retire under default stable policy, got res=%+v tool=%+v", defaultRes, defaultHandle.Current())
	}
	if _, err := os.Stat(localmodels.ActiveKitFilePath(toolsRoot)); !os.IsNotExist(err) {
		t.Fatalf("expected unsolicited next active.json to be retired")
	}

	// Re-write active.json and opt into next channel via LINGER_LOCALMODELS_UPDATE_CHANNEL.
	if err := localmodels.WriteActiveKitRecord(toolsRoot, localmodels.ActiveKitRecord{
		Schema:      localmodels.ActiveKitRecordSchema,
		ManifestRaw: string(raw),
		Signature:   sig,
		Target:      target,
		KitDir:      activeDir,
		UpdatedAt:   "2026-12-06T01:02:03Z",
	}); err != nil {
		t.Fatal(err)
	}

	// 1. Compatible Linger app version with opted-in next channel boots on verified active.json kit.
	handle, res := resolveStartupLocalModelsTool(bundledTool, map[string]string{
		"LINGER_APP_VERSION":                "0.2.5",
		"LINGER_LOCALMODELS_UPDATE_CHANNEL": localmodels.KitChannelNext,
	}, startupLocalModelsOptions{retireStale: true, publicKeys: keys})
	if res.Origin != localmodels.KitOriginActive || handle.ActiveOrigin() != localmodels.KitOriginActive {
		t.Fatalf("expected active origin, got res=%+v origin=%q", res, handle.ActiveOrigin())
	}
	if cur := handle.Current(); cur == nil || cur.Python != activePy || cur.ModuleDirectory != activeMod {
		t.Fatalf("expected active python/moduleDir, got %+v", cur)
	}

	// Desktop beta channel env also enables next active.json.
	betaHandle, betaRes := resolveStartupLocalModelsTool(bundledTool, map[string]string{
		"LINGER_APP_VERSION":    "0.2.5",
		"LINGER_UPDATE_CHANNEL": "beta",
	}, startupLocalModelsOptions{retireStale: true, publicKeys: keys})
	if betaRes.Origin != localmodels.KitOriginActive || betaHandle.Current().Python != activePy {
		t.Fatalf("expected LINGER_UPDATE_CHANNEL=beta to allow next active kit, got res=%+v", betaRes)
	}

	// 1b. Dev daemon build ("dev") fails closed to bundled without retiring active.json.
	transport.ReleaseVersion = "dev"
	devDaemonHandle, devDaemonRes := resolveStartupLocalModelsTool(bundledTool, map[string]string{
		"LINGER_APP_VERSION":                "0.2.5",
		"LINGER_LOCALMODELS_UPDATE_CHANNEL": localmodels.KitChannelNext,
	}, startupLocalModelsOptions{retireStale: true, publicKeys: keys})
	if devDaemonRes.Origin != localmodels.KitOriginBundled || devDaemonRes.RetiredStale || devDaemonHandle.Current().Python != bundledPy {
		t.Fatalf("expected dev daemon version to fail closed non-destructively, got %+v", devDaemonRes)
	}
	if _, err := os.Stat(localmodels.ActiveKitFilePath(toolsRoot)); err != nil {
		t.Fatalf("dev daemon build deleted active.json: %v", err)
	}
	transport.ReleaseVersion = "0.79.0"

	// 1c. Missing LINGER_APP_VERSION fails closed in Desktop mode (non-destructively),
	// while headless mode (allowMissingLingerVersion=true) accepts valid daemon 0.79.0.
	missingLingerHandle, missingLingerRes := resolveStartupLocalModelsTool(bundledTool, map[string]string{
		"LINGER_LOCALMODELS_UPDATE_CHANNEL": localmodels.KitChannelNext,
	}, startupLocalModelsOptions{
		retireStale: true,
		publicKeys:  keys,
	})
	if missingLingerRes.Origin != localmodels.KitOriginBundled || missingLingerRes.RetiredStale || missingLingerHandle.Current().Python != bundledPy {
		t.Fatalf("expected missing LINGER_APP_VERSION to fail closed non-destructively, got %+v", missingLingerRes)
	}
	headlessHandle, headlessRes := resolveStartupLocalModelsTool(bundledTool, map[string]string{
		"LINGER_LOCALMODELS_UPDATE_CHANNEL": localmodels.KitChannelNext,
	}, startupLocalModelsOptions{
		retireStale:               true,
		allowMissingLingerVersion: true,
		publicKeys:                keys,
	})
	if headlessRes.Origin != localmodels.KitOriginActive || headlessHandle.Current().Python != activePy {
		t.Fatalf("expected headless mode with valid daemon 0.79.0 to accept active kit, got %+v", headlessRes)
	}

	// 2. Dev override bypasses active.json without retiring it.
	devHandle, devRes := resolveStartupLocalModelsTool(bundledTool, map[string]string{
		"LINGER_LOCALMODELS_DEV_PYTHON":     bundledPy,
		"LINGER_LOCALMODELS_DEV_MODULE_DIR": bundledMod,
	}, startupLocalModelsOptions{retireStale: true, publicKeys: keys})
	if devRes.Origin != localmodels.KitOriginDev || devHandle.Current().Python != bundledPy {
		t.Fatalf("expected dev override, got res=%+v tool=%+v", devRes, devHandle.Current())
	}
	if _, err := os.Stat(localmodels.ActiveKitFilePath(toolsRoot)); err != nil {
		t.Fatalf("dev override deleted active.json: %v", err)
	}

	// 3. Untrusted production verification fails closed to bundledTool.
	prodHandle, prodRes := resolveStartupLocalModelsTool(bundledTool, map[string]string{
		"LINGER_APP_VERSION":                "0.2.5",
		"LINGER_LOCALMODELS_UPDATE_CHANNEL": localmodels.KitChannelNext,
	}, startupLocalModelsOptions{retireStale: true})
	if prodRes.Origin != localmodels.KitOriginBundled || prodHandle.Current().Python != bundledPy {
		t.Fatalf("expected untrusted active.json to fail closed to bundled, got %+v", prodRes)
	}

	// 4. Incompatible LINGER_APP_VERSION retires active.json cleanly on startup.
	incompatHandle, incompatRes := resolveStartupLocalModelsTool(bundledTool, map[string]string{
		"LINGER_APP_VERSION":                "0.2.0",
		"LINGER_LOCALMODELS_UPDATE_CHANNEL": localmodels.KitChannelNext,
	}, startupLocalModelsOptions{retireStale: true, publicKeys: keys})
	if incompatRes.Origin != localmodels.KitOriginBundled || !incompatRes.RetiredStale || incompatRes.Reason != "active_incompatible" || incompatHandle.Current().Python != bundledPy {
		t.Fatalf("expected incompatible LINGER_APP_VERSION retirement, got %+v", incompatRes)
	}
	if _, err := os.Stat(localmodels.ActiveKitFilePath(toolsRoot)); !os.IsNotExist(err) {
		t.Fatalf("expected active.json to be retired on incompatible LINGER_APP_VERSION")
	}

	// 5. Explicit CLI opt-in (RequestedChannel: "next") persists on startup even under default stable policy.
	if err := localmodels.WriteActiveKitRecord(toolsRoot, localmodels.ActiveKitRecord{
		Schema:           localmodels.ActiveKitRecordSchema,
		ManifestRaw:      string(raw),
		Signature:        sig,
		Target:           target,
		KitDir:           activeDir,
		UpdatedAt:        "2026-12-06T01:02:03Z",
		RequestedChannel: localmodels.KitChannelNext,
	}); err != nil {
		t.Fatal(err)
	}
	explicitHandle, explicitRes := resolveStartupLocalModelsTool(bundledTool, map[string]string{
		"LINGER_APP_VERSION": "0.2.5",
	}, startupLocalModelsOptions{retireStale: true, publicKeys: keys})
	if explicitRes.Origin != localmodels.KitOriginActive || explicitRes.RetiredStale || explicitHandle.Current().Python != activePy {
		t.Fatalf("expected explicit requestedChannel=next to persist under default stable policy, got res=%+v", explicitRes)
	}
}

func TestReconcileStartupLocalModelsConfigRefreshesBundledJSONAcrossUpgradeQuadrants(t *testing.T) {
	prevRelease := transport.ReleaseVersion
	transport.ReleaseVersion = "0.79.0"
	t.Cleanup(func() { transport.ReleaseVersion = prevRelease })

	seed := make([]byte, ed25519.SeedSize)
	for i := range seed {
		seed[i] = 0x79
	}
	priv := ed25519.NewKeyFromSeed(seed)
	keyID := "quadrant-test-key"
	keys := map[string]ed25519.PublicKey{keyID: priv.Public().(ed25519.PublicKey)}

	base := t.TempDir()
	toolsRoot := filepath.Join(base, "tools", "localmodels")
	if err := os.MkdirAll(toolsRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	oldBundledDir, oldPy, oldMod, _ := createStartupKitFixture(t, toolsRoot, strings.Repeat("1", 64), "0.1.0-dev.113", strings.Repeat("1", 40))
	newBundledDir, newPy, newMod, _ := createStartupKitFixture(t, toolsRoot, strings.Repeat("2", 64), "0.1.0-dev.115", strings.Repeat("2", 40))
	activeDir, activePy, activeMod, activeManifestSha := createStartupKitFixture(t, toolsRoot, strings.Repeat("3", 64), "0.1.0-dev.120", strings.Repeat("3", 40))

	stateDir, modelsDir := filepath.Join(base, "state"), filepath.Join(base, "models")
	oldBundledTool := &localmodels.Tool{Python: oldPy, ModuleDirectory: oldMod, StateDirectory: stateDir, BaseDirectory: modelsDir}
	newBundledTool := &localmodels.Tool{Python: newPy, ModuleDirectory: newMod, StateDirectory: stateDir, BaseDirectory: modelsDir}
	if err := localmodels.WriteBundledKitRecord(toolsRoot, oldBundledTool); err != nil {
		t.Fatal(err)
	}

	target := localmodels.CurrentKitTarget()
	raw, err := json.Marshal(map[string]any{
		"schema": 2, "keyId": keyID, "channel": localmodels.KitChannelNext, "sequence": 120,
		"publishedAt": "2026-12-06T00:00:00Z", "version": "0.1.0.dev120", "npmVersion": "0.1.0-dev.120",
		"sourceCommit": strings.Repeat("3", 40),
		"compatibility": map[string]any{
			"cliContract": "3.1", "archiveLayout": "npm-package-v1", "minLingerVersion": "0.2.2",
			"maxLingerVersion": nil, "minDaemonVersion": "0.79.0", "kitPythonMinor": "3.12", "maxCatalogModels": 256,
			"diskSchemas": map[string]string{
				"runtimeIndex": "localmodels.runtime-index/v1", "libraryStatus": "localmodels.library-status/v1",
				"libraryJob": "localmodels.library-job/v1", "speechStatus": "localmodels.speech-status/v1",
				"ttsStatus": "localmodels.tts-status/v1",
			},
			"httpContracts": map[string]int{"speechSidecar": 1, "ttsSidecar": 1},
		},
		"rollout":          map[string]any{"percent": 100, "salt": "0.1.0.dev120"},
		"runtimeVersions":  map[string]string{"claude": "2.1.290", "codex": "0.170.0", "pi": "1.3.0"},
		"runtimeBaselines": map[string]string{"claude": "2.1.282", "codex": "0.166.0", "pi": "1.2.0"},
		"kits": map[string]any{
			target: map[string]any{
				"url":    "https://downloads.example.com/kits/0.1.0.dev120/" + target + ".tgz",
				"sha256": strings.Repeat("3", 64), "bytes": 102400,
				"sourceCommit": strings.Repeat("3", 40), "manifestSha256": activeManifestSha,
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := localmodels.WriteActiveKitRecord(toolsRoot, localmodels.ActiveKitRecord{
		Schema: localmodels.ActiveKitRecordSchema, ManifestRaw: string(raw),
		Signature: base64.StdEncoding.EncodeToString(ed25519.Sign(priv, raw)),
		Target:    target, KitDir: activeDir, UpdatedAt: "2026-12-06T01:02:03Z",
	}); err != nil {
		t.Fatal(err)
	}

	// Shell upgraded oldBundled (dev113) -> newBundled (dev115) while active (dev120) stays newer:
	// Daemon keeps active (dev120) AND refreshes bundled.json to newBundledDir.
	handle, res := resolveStartupLocalModelsTool(newBundledTool, map[string]string{
		"LINGER_APP_VERSION":                "0.2.5",
		"LINGER_LOCALMODELS_UPDATE_CHANNEL": localmodels.KitChannelNext,
	}, startupLocalModelsOptions{retireStale: true, publicKeys: keys})
	if res.Origin != localmodels.KitOriginActive || handle.Current().Python != activePy || handle.Current().ModuleDirectory != activeMod {
		t.Fatalf("expected active dev120 preserved, got handle=%+v res=%+v", handle.Current(), res)
	}
	reconcileStartupLocalModelsConfig("", newBundledTool, res)
	if gotBundled, gotDir, err := localmodels.ReadVerifiedBundledKit(toolsRoot, nil); err != nil || gotBundled == nil || gotDir != newBundledDir || gotDir == oldBundledDir {
		t.Fatalf("expected bundled.json refreshed to newBundledDir %q, got dir=%q err=%v", newBundledDir, gotDir, err)
	}

	// Explicit BundledVersion equal to active (dev120 == dev120) retires active.json
	// without letting the older bundled.json override the caller's BundledVersion.
	equalBundledTool := &localmodels.Tool{Python: activePy, ModuleDirectory: activeMod, StateDirectory: stateDir, BaseDirectory: modelsDir}
	equalRes := localmodels.ResolveEffectiveKit(toolsRoot, equalBundledTool, localmodels.ResolveEffectiveKitOptions{
		VerifyKitManifestOptions: localmodels.VerifyKitManifestOptions{PublicKeys: keys, LingerVersion: "0.2.5", DaemonVersion: "0.79.0"},
		BundledVersion:           "0.1.0.dev120",
		UpdateChannel:            localmodels.KitChannelNext,
		RetireStale:              true,
	})
	if equalRes.Origin != localmodels.KitOriginBundled || !equalRes.RetiredStale || equalRes.Reason != "bundled_overtook_active" {
		t.Fatalf("expected equal bundled version to retire active.json, got %+v", equalRes)
	}
	if _, statErr := os.Stat(localmodels.ActiveKitFilePath(toolsRoot)); !os.IsNotExist(statErr) {
		t.Fatalf("expected active.json deleted when new_bundled == active, stat err=%v", statErr)
	}
	reconcileStartupLocalModelsConfig("", equalBundledTool, equalRes)
	if gotEqualBundled, gotEqualDir, err := localmodels.ReadVerifiedBundledKit(toolsRoot, nil); err != nil || gotEqualBundled == nil || gotEqualDir != activeDir {
		t.Fatalf("expected bundled.json refreshed to activeDir %q after equal retirement, got dir=%q err=%v", activeDir, gotEqualDir, err)
	}
}

func TestReconcileStartupLocalModelsConfigNeverOverwritesBundledJSONWhenActiveUnretired(t *testing.T) {
	base := t.TempDir()
	toolsRoot := filepath.Join(base, "tools", "localmodels")
	if err := os.MkdirAll(toolsRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	priorDir, priorPy, priorMod, _ := createStartupKitFixture(t, toolsRoot, strings.Repeat("1", 64), "0.2.0", strings.Repeat("1", 40))
	activeDir, activePy, activeMod, _ := createStartupKitFixture(t, toolsRoot, strings.Repeat("2", 64), "0.2.1", strings.Repeat("2", 40))
	priorTool := &localmodels.Tool{Python: priorPy, ModuleDirectory: priorMod}
	activeTool := &localmodels.Tool{Python: activePy, ModuleDirectory: activeMod}
	if err := localmodels.WriteBundledKitRecord(toolsRoot, priorTool); err != nil {
		t.Fatal(err)
	}

	for _, reason := range []string{"bundled_overtook_active", "active_channel_disallowed"} {
		reconcileStartupLocalModelsConfig("", activeTool, localmodels.EffectiveKitResolution{
			Tool:         activeTool,
			BundledTool:  activeTool,
			Origin:       localmodels.KitOriginBundled,
			RetiredStale: false,
			Reason:       reason,
		})
		got, gotDir, err := localmodels.ReadVerifiedBundledKit(toolsRoot, nil)
		if err != nil || got == nil || gotDir != priorDir || gotDir == activeDir {
			t.Fatalf("reason=%s with RetiredStale=false overwrote bundled.json: got dir=%q want %q err=%v", reason, gotDir, priorDir, err)
		}
	}

	// Startup path with a damaged overtaking bundled kit keeps the verified active kit running,
	// preserves active.json and bundled.json, and emits no bundled_baseline_refresh_failed warning.
	prevRelease := transport.ReleaseVersion
	transport.ReleaseVersion = "0.79.0"
	t.Cleanup(func() { transport.ReleaseVersion = prevRelease })

	seed := make([]byte, ed25519.SeedSize)
	for i := range seed {
		seed[i] = 0x81
	}
	priv := ed25519.NewKeyFromSeed(seed)
	keyID := "unverified-overtake-startup-key"
	keys := map[string]ed25519.PublicKey{keyID: priv.Public().(ed25519.PublicKey)}
	target := localmodels.CurrentKitTarget()
	activeDir2, activePy2, activeMod2, activeManifestSha2 := createStartupKitFixture(t, toolsRoot, strings.Repeat("3", 64), "0.2.1", strings.Repeat("3", 40))
	damagedDir, damagedPy, damagedMod, _ := createStartupKitFixture(t, toolsRoot, strings.Repeat("4", 64), "0.2.2", strings.Repeat("4", 40))
	if err := os.WriteFile(filepath.Join(damagedDir, "tool.json"), []byte(`{"corrupt":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(map[string]any{
		"schema": 2, "keyId": keyID, "channel": localmodels.KitChannelStable, "sequence": 201,
		"publishedAt": "2026-12-06T00:00:00Z", "version": "0.2.1", "npmVersion": "0.2.1",
		"sourceCommit": strings.Repeat("3", 40),
		"compatibility": map[string]any{
			"cliContract": "3.1", "archiveLayout": "npm-package-v1", "minLingerVersion": "0.2.2",
			"maxLingerVersion": nil, "minDaemonVersion": "0.79.0", "kitPythonMinor": "3.12", "maxCatalogModels": 256,
			"diskSchemas": map[string]string{
				"runtimeIndex": "localmodels.runtime-index/v1", "libraryStatus": "localmodels.library-status/v1",
				"libraryJob": "localmodels.library-job/v1", "speechStatus": "localmodels.speech-status/v1",
				"ttsStatus": "localmodels.tts-status/v1",
			},
			"httpContracts": map[string]int{"speechSidecar": 1, "ttsSidecar": 1},
		},
		"rollout":          map[string]any{"percent": 100, "salt": "0.2.1"},
		"runtimeVersions":  map[string]string{"claude": "2.1.290", "codex": "0.170.0", "pi": "1.3.0"},
		"runtimeBaselines": map[string]string{"claude": "2.1.282", "codex": "0.166.0", "pi": "1.2.0"},
		"kits": map[string]any{
			target: map[string]any{
				"url":    "https://downloads.example.com/kits/0.2.1/" + target + ".tgz",
				"sha256": strings.Repeat("3", 64), "bytes": 102400,
				"sourceCommit": strings.Repeat("3", 40), "manifestSha256": activeManifestSha2,
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := localmodels.WriteActiveKitRecord(toolsRoot, localmodels.ActiveKitRecord{
		Schema: localmodels.ActiveKitRecordSchema, ManifestRaw: string(raw),
		Signature: base64.StdEncoding.EncodeToString(ed25519.Sign(priv, raw)),
		Target:    target, KitDir: activeDir2, UpdatedAt: "2026-12-06T01:02:03Z",
	}); err != nil {
		t.Fatal(err)
	}

	var logBuf bytes.Buffer
	prevLogger := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logBuf, nil)))
	t.Cleanup(func() { slog.SetDefault(prevLogger) })

	damagedTool := &localmodels.Tool{Python: damagedPy, ModuleDirectory: damagedMod}
	handle, startupRes := resolveStartupLocalModelsTool(damagedTool, map[string]string{
		"LINGER_APP_VERSION": "0.2.5",
	}, startupLocalModelsOptions{retireStale: true, publicKeys: keys})
	if startupRes.Origin != localmodels.KitOriginActive || startupRes.Active == nil || startupRes.RetiredStale || startupRes.Reason != "bundled_overtake_unverified" || handle.Current().Python != activePy2 || handle.Current().ModuleDirectory != activeMod2 {
		t.Fatalf("expected startup to keep verified active kit on damaged overtaking bundled kit, got handle=%+v res=%+v", handle.Current(), startupRes)
	}
	if startupRes.BundledTool == nil || startupRes.BundledTool.Python != priorPy || startupRes.BundledTool.ModuleDirectory != priorMod {
		t.Fatalf("expected startup BundledTool to surface verified bundled.json (%q), got %+v", priorPy, startupRes.BundledTool)
	}
	if _, statErr := os.Stat(localmodels.ActiveKitFilePath(toolsRoot)); statErr != nil {
		t.Fatalf("expected active.json preserved on disk: %v", statErr)
	}
	reconcileStartupLocalModelsConfig("", damagedTool, startupRes)
	if got, gotDir, err := localmodels.ReadVerifiedBundledKit(toolsRoot, nil); err != nil || got == nil || gotDir != priorDir {
		t.Fatalf("expected bundled.json untouched (%q), got dir=%q err=%v", priorDir, gotDir, err)
	}
	if strings.Contains(logBuf.String(), "localmodels.bundled_baseline_refresh_failed") {
		t.Fatalf("unexpected bundled_baseline_refresh_failed warning on bundled_overtake_unverified: %s", logBuf.String())
	}

	// Without bundled.json, CLI --rollback against damagedTool must NOT fall back to damagedTool
	// and must keep active.json intact.
	if err := os.Remove(localmodels.BundledKitFilePath(toolsRoot)); err != nil {
		t.Fatal(err)
	}
	var cliOut bytes.Buffer
	rbCode := runLocalModelsUpdateCLIWithHooks(
		context.Background(),
		[]string{
			"--rollback", "--offline", "--json",
			"--tools-root", toolsRoot,
			"--python", damagedPy,
			"--module-dir", damagedMod,
			"--state-dir", filepath.Join(base, "state"),
			"--base-dir", filepath.Join(base, "models"),
		},
		map[string]string{"LINGER_APP_VERSION": "0.2.5"},
		&cliOut,
		localModelsUpdateCLIHooks{publicKeys: keys},
	)
	if rbCode == 0 {
		t.Fatalf("expected --rollback without verified bundled.json to fail closed instead of activating damaged kit; out=%s", cliOut.String())
	}
	if _, statErr := os.Stat(localmodels.ActiveKitFilePath(toolsRoot)); statErr != nil {
		t.Fatalf("expected active.json preserved after refused rollback: %v", statErr)
	}
}

func TestResolveStartupLocalModelsToolLogsKitSelectedOnBundledStartup(t *testing.T) {
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&buf, nil)))
	defer slog.SetDefault(prev)

	base := t.TempDir()
	toolsRoot := filepath.Join(base, "tools", "localmodels")
	bundledSHA := strings.Repeat("c", 64)
	bundledDir, bundledPy, bundledMod, _ := createStartupKitFixture(t, toolsRoot, bundledSHA, "0.2.0", strings.Repeat("d", 40))

	bundledTool := &localmodels.Tool{
		Python:          bundledPy,
		ModuleDirectory: bundledMod,
		StateDirectory:  filepath.Join(base, "state"),
		BaseDirectory:   filepath.Join(base, "models"),
	}

	_, res := resolveStartupLocalModelsTool(bundledTool, map[string]string{
		"LINGER_APP_VERSION": "0.2.5",
	}, startupLocalModelsOptions{retireStale: true})
	if res.Origin != localmodels.KitOriginBundled || res.Reason != "no_active_record" {
		t.Fatalf("unexpected bundled resolution: %+v", res)
	}
	logged := buf.String()
	for _, want := range []string{`"msg":"localmodels.kit_selected"`, `"origin":"bundled"`, `"version":"0.2.0"`, `"reason":"no_active_record"`, filepath.Base(bundledDir)} {
		if !strings.Contains(logged, want) {
			t.Fatalf("expected startup log to contain %s, got: %s", want, logged)
		}
	}
}
