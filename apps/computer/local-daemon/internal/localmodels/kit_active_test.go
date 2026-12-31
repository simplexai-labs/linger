package localmodels

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

type testKitSigner struct {
	keyID string
	pub   ed25519.PublicKey
	priv  ed25519.PrivateKey
}

func newTestKitSigner(t *testing.T, keyID string, seedByte byte) testKitSigner {
	t.Helper()
	seed := make([]byte, ed25519.SeedSize)
	for i := range seed {
		seed[i] = seedByte
	}
	priv := ed25519.NewKeyFromSeed(seed)
	return testKitSigner{
		keyID: keyID,
		pub:   priv.Public().(ed25519.PublicKey),
		priv:  priv,
	}
}

func (s testKitSigner) publicKeys() map[string]ed25519.PublicKey {
	return map[string]ed25519.PublicKey{s.keyID: s.pub}
}

func (s testKitSigner) sign(raw []byte) string {
	return base64.StdEncoding.EncodeToString(ed25519.Sign(s.priv, raw))
}

func createFakeKitDir(t *testing.T, toolsRoot, shaHex, version, sourceCommit string) (kitDir, pythonPath, moduleDir, manifestSha256 string) {
	t.Helper()
	kitDir = filepath.Join(toolsRoot, shaHex)
	pythonRel := "python/bin/python3"
	if runtime.GOOS == "windows" {
		pythonRel = "python/python.exe"
	}
	moduleRel := "modules"
	pythonPath = filepath.Join(kitDir, filepath.FromSlash(pythonRel))
	moduleDir = filepath.Join(kitDir, filepath.FromSlash(moduleRel))
	if err := os.MkdirAll(filepath.Dir(pythonPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(moduleDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pythonPath, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	pkgJSON := map[string]string{"name": "@simplex/localmodels", "version": version}
	pkgBytes, err := json.Marshal(pkgJSON)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(kitDir, "package.json"), pkgBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	target := CurrentKitTarget()
	parts := strings.SplitN(target, "-", 2)
	toolManifest := map[string]any{
		"schemaVersion": 1,
		"platform":      parts[0],
		"arch":          parts[1],
		"sourceCommit":  sourceCommit,
		"python":        pythonRel,
		"moduleDir":     moduleRel,
		"assets": map[string]string{
			pythonRel: strings.Repeat("a", 64),
		},
	}
	toolJSONBytes, err := json.Marshal(toolManifest)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(kitDir, "tool.json"), toolJSONBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(toolJSONBytes)
	manifestSha256 = hex.EncodeToString(sum[:])
	return kitDir, pythonPath, moduleDir, manifestSha256
}

func buildSignedTestManifest(t *testing.T, signer testKitSigner, channel, version, shaHex, sourceCommit, manifestSha256, minLinger string) ([]byte, string) {
	t.Helper()
	npmVer, ok := ToNpmSemver(version)
	if !ok {
		t.Fatalf("invalid test version %q", version)
	}
	target := CurrentKitTarget()
	doc := map[string]any{
		"schema":       2,
		"keyId":        signer.keyID,
		"channel":      channel,
		"sequence":     115,
		"publishedAt":  "2026-12-06T00:00:00Z",
		"version":      version,
		"npmVersion":   npmVer,
		"sourceCommit": sourceCommit,
		"compatibility": map[string]any{
			"cliContract":      "3.1",
			"archiveLayout":    "npm-package-v1",
			"minLingerVersion": minLinger,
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
		"capabilities": map[string]string{
			"library": "2.1",
			"speech":  "1.1",
			"tts":     "1.0",
		},
		"rollout": map[string]any{
			"percent": 100,
			"salt":    version,
		},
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
				"url":            "https://downloads.example.com/kits/" + version + "/" + target + ".tgz",
				"sha256":         shaHex,
				"bytes":          102400,
				"sourceCommit":   sourceCommit,
				"manifestSha256": manifestSha256,
			},
		},
	}
	raw, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return raw, signer.sign(raw)
}

func TestActiveKitWriteReadAndTamperRejection(t *testing.T) {
	signer := newTestKitSigner(t, "test-active-key", 0x33)
	toolsRoot := filepath.Join(t.TempDir(), "tools", "localmodels")
	if err := os.MkdirAll(toolsRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	shaHex := strings.Repeat("b", 64)
	commit := strings.Repeat("a", 40)
	kitDir, pyPath, modDir, manifestSha := createFakeKitDir(t, toolsRoot, shaHex, "0.1.0-dev.115", commit)
	raw, sig := buildSignedTestManifest(t, signer, KitChannelNext, "0.1.0.dev115", shaHex, commit, manifestSha, "0.2.2")

	record := ActiveKitRecord{
		Schema:      ActiveKitRecordSchema,
		ManifestRaw: string(raw),
		Signature:   sig,
		Target:      CurrentKitTarget(),
		KitDir:      kitDir,
		UpdatedAt:   "2026-12-06T01:02:03Z",
	}
	if err := WriteActiveKitRecord(toolsRoot, record); err != nil {
		t.Fatalf("WriteActiveKitRecord failed: %v", err)
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(ActiveKitFilePath(toolsRoot))
		if err != nil {
			t.Fatal(err)
		}
		if mode := info.Mode().Perm(); mode != 0o600 {
			t.Fatalf("active.json mode = %04o, want 0600", mode)
		}
	}

	verified, err := ReadVerifiedActiveKit(toolsRoot, VerifyKitManifestOptions{
		PublicKeys:    signer.publicKeys(),
		LingerVersion: "0.2.5",
		DaemonVersion: "0.79.0",
	})
	if err != nil {
		t.Fatalf("ReadVerifiedActiveKit failed: %v", err)
	}
	if verified.Python != pyPath || verified.ModuleDirectory != modDir || verified.Manifest.Version != "0.1.0.dev115" {
		t.Fatalf("unexpected verified active kit: %+v", verified)
	}

	// Path traversal rejected on WriteActiveKitRecord.
	badRec := record
	badRec.KitDir = filepath.Join(toolsRoot, "..", shaHex)
	if err := WriteActiveKitRecord(toolsRoot, badRec); err == nil {
		t.Fatal("expected WriteActiveKitRecord to reject traversal kitDir")
	}

	// Tampered tool.json fails closed.
	if err := os.WriteFile(filepath.Join(kitDir, "tool.json"), []byte(`{"tampered":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadVerifiedActiveKit(toolsRoot, VerifyKitManifestOptions{
		PublicKeys:    signer.publicKeys(),
		LingerVersion: "0.2.5",
		DaemonVersion: "0.79.0",
	}); err == nil || IsCompatibilityError(err) || !strings.Contains(err.Error(), "checksum") {
		t.Fatalf("expected ReadVerifiedActiveKit to reject tampered tool.json with checksum error, got %v", err)
	}
}

func TestActiveKitSymlinkRejection(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink creation requires elevated privileges on Windows")
	}
	signer := newTestKitSigner(t, "test-symlink-key", 0x44)
	base := t.TempDir()
	toolsRoot := filepath.Join(base, "tools", "localmodels")
	outsideRoot := filepath.Join(base, "outside")
	if err := os.MkdirAll(toolsRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(outsideRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	shaHex := strings.Repeat("d", 64)
	commit := strings.Repeat("c", 40)
	realOutside, _, _, manifestSha := createFakeKitDir(t, outsideRoot, shaHex, "0.1.0-dev.115", commit)
	symlinkKitDir := filepath.Join(toolsRoot, shaHex)
	if err := os.Symlink(realOutside, symlinkKitDir); err != nil {
		t.Fatal(err)
	}
	raw, sig := buildSignedTestManifest(t, signer, KitChannelNext, "0.1.0.dev115", shaHex, commit, manifestSha, "0.2.2")
	if err := WriteActiveKitRecord(toolsRoot, ActiveKitRecord{
		Schema:      ActiveKitRecordSchema,
		ManifestRaw: string(raw),
		Signature:   sig,
		Target:      CurrentKitTarget(),
		KitDir:      symlinkKitDir,
		UpdatedAt:   "2026-12-06T01:02:03Z",
	}); err != nil {
		t.Fatalf("WriteActiveKitRecord failed: %v", err)
	}
	if _, err := ReadVerifiedActiveKit(toolsRoot, VerifyKitManifestOptions{
		PublicKeys:    signer.publicKeys(),
		LingerVersion: "0.2.5",
		DaemonVersion: "0.79.0",
	}); err == nil || IsCompatibilityError(err) || (!strings.Contains(err.Error(), "symlink") && !strings.Contains(err.Error(), "symbolic link")) {
		t.Fatalf("expected symlinked kitDir to be rejected with symlink error, got %v", err)
	}
}

func TestResolveEffectiveKitPrecedenceAndRetirement(t *testing.T) {
	signer := newTestKitSigner(t, "test-precedence-key", 0x55)
	base := t.TempDir()
	toolsRoot := filepath.Join(base, "tools", "localmodels")
	stateDir := filepath.Join(base, "runtime", "localmodels", "state")
	modelsDir := filepath.Join(base, "runtime", "localmodels", "models")
	if err := os.MkdirAll(toolsRoot, 0o700); err != nil {
		t.Fatal(err)
	}

	commitOld := strings.Repeat("1", 40)
	commitNew := strings.Repeat("2", 40)
	bundledSha := strings.Repeat("3", 64)
	activeSha := strings.Repeat("4", 64)

	_, bundledPy, bundledMod, _ := createFakeKitDir(t, toolsRoot, bundledSha, "0.1.0-dev.112", commitOld)
	activeDir, activePy, activeMod, activeManifestSha := createFakeKitDir(t, toolsRoot, activeSha, "0.1.0-dev.115", commitNew)
	raw, sig := buildSignedTestManifest(t, signer, KitChannelNext, "0.1.0.dev115", activeSha, commitNew, activeManifestSha, "0.2.2")
	if err := WriteActiveKitRecord(toolsRoot, ActiveKitRecord{
		Schema:      ActiveKitRecordSchema,
		ManifestRaw: string(raw),
		Signature:   sig,
		Target:      CurrentKitTarget(),
		KitDir:      activeDir,
		UpdatedAt:   "2026-12-06T01:02:03Z",
	}); err != nil {
		t.Fatal(err)
	}

	bundledTool := &Tool{
		Python:          bundledPy,
		ModuleDirectory: bundledMod,
		StateDirectory:  stateDir,
		BaseDirectory:   modelsDir,
	}

	// 1. Active newer than bundled under next policy -> select active, preserve state/base dirs.
	res := ResolveEffectiveKit(toolsRoot, bundledTool, ResolveEffectiveKitOptions{
		VerifyKitManifestOptions: VerifyKitManifestOptions{
			PublicKeys:    signer.publicKeys(),
			LingerVersion: "0.2.5",
			DaemonVersion: "0.79.0",
		},
		UpdateChannel: KitChannelNext,
		RetireStale:   true,
	})
	if res.Origin != KitOriginActive || res.Tool == nil || res.Tool.Python != activePy || res.Tool.ModuleDirectory != activeMod {
		t.Fatalf("expected active kit selection, got %+v", res)
	}
	if res.Tool.StateDirectory != stateDir || res.Tool.BaseDirectory != modelsDir {
		t.Fatalf("state/base dirs not preserved: %+v", res.Tool)
	}

	// 2. Already-reconciled computer.json pointing to activeDir must NOT self-retire!
	reconciledTool := &Tool{
		Python:          activePy,
		ModuleDirectory: activeMod,
		StateDirectory:  stateDir,
		BaseDirectory:   modelsDir,
	}
	resSame := ResolveEffectiveKit(toolsRoot, reconciledTool, ResolveEffectiveKitOptions{
		VerifyKitManifestOptions: VerifyKitManifestOptions{
			PublicKeys:    signer.publicKeys(),
			LingerVersion: "0.2.5",
			DaemonVersion: "0.79.0",
		},
		UpdateChannel: KitChannelNext,
		RetireStale:   true,
	})
	if resSame.Origin != KitOriginActive || resSame.RetiredStale {
		t.Fatalf("already-reconciled active kit falsely retired: %+v", resSame)
	}
	if _, err := os.Stat(ActiveKitFilePath(toolsRoot)); err != nil {
		t.Fatalf("active.json was deleted unexpectedly: %v", err)
	}

	// 2b. Missing or dev host versions fail closed to bundled WITHOUT deleting active.json.
	resMissingLinger := ResolveEffectiveKit(toolsRoot, bundledTool, ResolveEffectiveKitOptions{
		VerifyKitManifestOptions: VerifyKitManifestOptions{
			PublicKeys:    signer.publicKeys(),
			DaemonVersion: "0.79.0",
		},
		RetireStale: true,
	})
	if resMissingLinger.Origin != KitOriginBundled || resMissingLinger.RetiredStale || resMissingLinger.Reason != "active_incompatible" {
		t.Fatalf("expected non-destructive fail-closed on missing LingerVersion, got %+v", resMissingLinger)
	}
	if _, err := os.Stat(ActiveKitFilePath(toolsRoot)); err != nil {
		t.Fatalf("missing LingerVersion unexpectedly retired active.json: %v", err)
	}
	resDevDaemon := ResolveEffectiveKit(toolsRoot, bundledTool, ResolveEffectiveKitOptions{
		VerifyKitManifestOptions: VerifyKitManifestOptions{
			PublicKeys:    signer.publicKeys(),
			LingerVersion: "0.2.5",
			DaemonVersion: "dev",
		},
		RetireStale: true,
	})
	if resDevDaemon.Origin != KitOriginBundled || resDevDaemon.RetiredStale || resDevDaemon.Reason != "active_incompatible" {
		t.Fatalf("expected non-destructive fail-closed on dev DaemonVersion, got %+v", resDevDaemon)
	}
	if _, err := os.Stat(ActiveKitFilePath(toolsRoot)); err != nil {
		t.Fatalf("dev DaemonVersion unexpectedly retired active.json: %v", err)
	}

	// 3. Incompatible active kit (Linger below minLingerVersion) -> retire and fall back.
	resIncompat := ResolveEffectiveKit(toolsRoot, bundledTool, ResolveEffectiveKitOptions{
		VerifyKitManifestOptions: VerifyKitManifestOptions{
			PublicKeys:    signer.publicKeys(),
			LingerVersion: "0.2.0",
			DaemonVersion: "0.79.0",
		},
		UpdateChannel: KitChannelNext,
		RetireStale:   true,
	})
	if resIncompat.Origin != KitOriginBundled || !resIncompat.RetiredStale || resIncompat.Reason != "active_incompatible" {
		t.Fatalf("expected incompatible retirement, got %+v", resIncompat)
	}
	if _, err := os.Stat(ActiveKitFilePath(toolsRoot)); !os.IsNotExist(err) {
		t.Fatalf("expected active.json to be retired on incompatibility")
	}

	// 4. Shell upgrade overtake (bundled >= active) -> retire when RetireStale=true.
	if err := WriteActiveKitRecord(toolsRoot, ActiveKitRecord{
		Schema:      ActiveKitRecordSchema,
		ManifestRaw: string(raw),
		Signature:   sig,
		Target:      CurrentKitTarget(),
		KitDir:      activeDir,
		UpdatedAt:   "2026-12-06T01:02:03Z",
	}); err != nil {
		t.Fatal(err)
	}
	newerBundledSha := strings.Repeat("5", 64)
	_, newerPy, newerMod, _ := createFakeKitDir(t, toolsRoot, newerBundledSha, "0.1.0-dev.120", commitNew)
	newerBundledTool := &Tool{
		Python:          newerPy,
		ModuleDirectory: newerMod,
		StateDirectory:  stateDir,
		BaseDirectory:   modelsDir,
	}
	resOvertake := ResolveEffectiveKit(toolsRoot, newerBundledTool, ResolveEffectiveKitOptions{
		VerifyKitManifestOptions: VerifyKitManifestOptions{
			PublicKeys:    signer.publicKeys(),
			LingerVersion: "0.2.5",
			DaemonVersion: "0.79.0",
		},
		UpdateChannel: KitChannelNext,
		RetireStale:   true,
	})
	if resOvertake.Origin != KitOriginBundled || !resOvertake.RetiredStale || resOvertake.Reason != "bundled_overtook_active" {
		t.Fatalf("expected bundled overtake retirement, got %+v", resOvertake)
	}
	if _, err := os.Stat(ActiveKitFilePath(toolsRoot)); !os.IsNotExist(err) {
		t.Fatalf("expected active.json to be deleted on bundled overtake")
	}
}

func TestRejectedKitsStoreAndPruneUnusedKitDirs(t *testing.T) {
	base := t.TempDir()
	toolsRoot := filepath.Join(base, "tools", "localmodels")
	stateDir := filepath.Join(base, "runtime", "localmodels", "state")
	modelsBaseDir := filepath.Join(base, "runtime", "localmodels", "models")
	toolsDataDir := filepath.Join(base, "runtime", "localmodels", "tools")
	if err := os.MkdirAll(toolsRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(stateDir, "library", "models"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(modelsBaseDir, "frontends", "speech-sv"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(toolsDataDir, "frontends", "speech"), 0o700); err != nil {
		t.Fatal(err)
	}

	// Rejected kit CRUD + deduplication.
	shaA := strings.Repeat("a", 64)
	shaB := strings.Repeat("b", 64)
	if err := RecordRejectedKit(toolsRoot, RejectedKitEntry{
		Version: "0.1.0.dev115",
		SHA256:  shaA,
		Reason:  "probe_failed",
	}); err != nil {
		t.Fatalf("RecordRejectedKit failed: %v", err)
	}
	if !IsKitRejected(toolsRoot, "0.1.0.dev115", shaA) {
		t.Fatal("expected recorded kit to be rejected")
	}
	if IsKitRejected(toolsRoot, "0.1.0.dev115", shaB) {
		t.Fatal("unexpected rejection for unrecorded sha")
	}
	if err := RecordRejectedKit(toolsRoot, RejectedKitEntry{
		Version: "0.1.0.dev115",
		SHA256:  shaA,
		Reason:  "probe_failed_again",
	}); err != nil {
		t.Fatal(err)
	}
	rec, err := ReadRejectedKits(toolsRoot)
	if err != nil || len(rec.Entries) != 1 || rec.Entries[0].Reason != "probe_failed_again" {
		t.Fatalf("unexpected rejected kits record: %+v err=%v", rec, err)
	}
	if err := ClearRejectedKit(toolsRoot, "0.1.0.dev115", shaA); err != nil {
		t.Fatal(err)
	}
	if IsKitRejected(toolsRoot, "0.1.0.dev115", shaA) {
		t.Fatal("expected kit rejection to be cleared")
	}

	// Kit GC: create 6 kit directories:
	// - activeSha: explicitly kept
	// - liveRefSha: referenced by pyvenv.cfg under toolsDataDir
	// - frontendVenvSha: referenced by <baseDir>/frontends/speech-sv/pyvenv.cfg
	// - modelRefSha: referenced by a model deployment JSON under stateDir/library/models
	// - staleOldSha, staleMidSha: oldest unreferenced (MUST be deleted)
	commit := strings.Repeat("9", 40)
	activeSha := strings.Repeat("1", 64)
	liveRefSha := strings.Repeat("2", 64)
	modelRefSha := strings.Repeat("3", 64)
	staleOldSha := strings.Repeat("4", 64)
	staleMidSha := strings.Repeat("5", 64)
	frontendVenvSha := strings.Repeat("6", 64)

	activeDir, _, _, _ := createFakeKitDir(t, toolsRoot, activeSha, "0.1.0-dev.115", commit)
	liveDir, _, _, _ := createFakeKitDir(t, toolsRoot, liveRefSha, "0.1.0-dev.114", commit)
	modelDir, _, _, _ := createFakeKitDir(t, toolsRoot, modelRefSha, "0.1.0-dev.113", commit)
	frontendDir, _, _, _ := createFakeKitDir(t, toolsRoot, frontendVenvSha, "0.1.0-dev.112", commit)
	staleOldDir, _, _, _ := createFakeKitDir(t, toolsRoot, staleOldSha, "0.1.0-dev.110", commit)
	staleMidDir, _, _, _ := createFakeKitDir(t, toolsRoot, staleMidSha, "0.1.0-dev.111", commit)

	now := time.Now()
	_ = os.Chtimes(staleOldDir, now.Add(-6*time.Hour), now.Add(-6*time.Hour))
	_ = os.Chtimes(staleMidDir, now.Add(-5*time.Hour), now.Add(-5*time.Hour))
	_ = os.Chtimes(frontendDir, now.Add(-4*time.Hour), now.Add(-4*time.Hour))
	_ = os.Chtimes(modelDir, now.Add(-3*time.Hour), now.Add(-3*time.Hour))
	_ = os.Chtimes(liveDir, now.Add(-2*time.Hour), now.Add(-2*time.Hour))
	_ = os.Chtimes(activeDir, now.Add(-1*time.Hour), now.Add(-1*time.Hour))

	if err := os.WriteFile(filepath.Join(modelsBaseDir, "frontends", "speech-sv", "pyvenv.cfg"), []byte("home = "+frontendDir+"/python/bin\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(toolsDataDir, "frontends", "speech", "pyvenv.cfg"), []byte("home = "+liveDir+"/python/bin\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stateDir, "library", "models", "qwen.json"), []byte(`{"python":"`+filepath.ToSlash(modelDir)+`/python/bin/python3"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	// Seal staleOldDir read-only on Unix to verify GC removes sealed kit dirs cleanly.
	if runtime.GOOS != "windows" {
		_ = os.Chmod(staleOldDir, 0o500)
	}

	pruneRes, err := PruneUnusedKitDirs(toolsRoot, PruneKitDirsOptions{
		KeepDirs:       []string{activeDir},
		StateDirectory: stateDir,
		ToolsDataDir:   toolsDataDir,
		MinRetained:    2,
	})
	if err != nil {
		t.Fatalf("PruneUnusedKitDirs failed: %v", err)
	}
	if len(pruneRes.Removed) != 2 {
		t.Fatalf("expected 2 stale kits removed, got removed=%v kept=%v", pruneRes.Removed, pruneRes.Kept)
	}
	for _, protected := range []string{activeDir, liveDir, modelDir, frontendDir} {
		if _, err := os.Stat(protected); err != nil {
			t.Fatalf("protected kit dir %s was deleted: %v", protected, err)
		}
	}
	for _, stale := range []string{staleOldDir, staleMidDir} {
		if _, err := os.Stat(stale); !os.IsNotExist(err) {
			t.Fatalf("expected stale kit dir %s to be deleted", stale)
		}
	}
}

func TestBundledBaselinePersistsAcrossRetirementCorruptionAndPrune(t *testing.T) {
	toolsRoot := filepath.Join(t.TempDir(), "tools", "localmodels")
	if err := os.MkdirAll(toolsRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	signer := newTestKitSigner(t, "test-bundled-key", 0x31)

	v1SHA := strings.Repeat("1", 64)
	v2SHA := strings.Repeat("2", 64)
	v3SHA := strings.Repeat("3", 64)
	v4SHA := strings.Repeat("4", 64)

	v1Dir, v1Py, v1Mod, _ := createFakeKitDir(t, toolsRoot, v1SHA, "0.1.0.dev111", strings.Repeat("a", 40))
	v2Dir, v2Py, v2Mod, v2ManifestSHA := createFakeKitDir(t, toolsRoot, v2SHA, "0.1.0.dev120", strings.Repeat("b", 40))
	v3Dir, v3Py, v3Mod, _ := createFakeKitDir(t, toolsRoot, v3SHA, "0.1.0.dev130", strings.Repeat("c", 40))
	v4Dir, _, _, _ := createFakeKitDir(t, toolsRoot, v4SHA, "0.1.0.dev140", strings.Repeat("d", 40))

	stateDir := filepath.Join(t.TempDir(), "state")
	baseDir := filepath.Join(t.TempDir(), "models")
	v1Tool := &Tool{Python: v1Py, ModuleDirectory: v1Mod, StateDirectory: stateDir, BaseDirectory: baseDir}
	v2Tool := &Tool{Python: v2Py, ModuleDirectory: v2Mod, StateDirectory: stateDir, BaseDirectory: baseDir}
	v3Tool := &Tool{Python: v3Py, ModuleDirectory: v3Mod, StateDirectory: stateDir, BaseDirectory: baseDir}

	if err := WriteBundledKitRecord(toolsRoot, v1Tool); err != nil {
		t.Fatalf("WriteBundledKitRecord: %v", err)
	}
	readBack, readDir, err := ReadVerifiedBundledKit(toolsRoot, v2Tool)
	if err != nil {
		t.Fatalf("ReadVerifiedBundledKit: %v", err)
	}
	if readDir != v1Dir || readBack.Python != v1Py || readBack.ModuleDirectory != v1Mod || readBack.StateDirectory != stateDir || readBack.BaseDirectory != baseDir {
		t.Fatalf("unexpected ReadVerifiedBundledKit result: dir=%q tool=%+v", readDir, readBack)
	}

	// Reject tampered bundled.json pointing outside verified tool.json.
	tamperedBytes := []byte(`{"schema":"linger.localmodels-bundled/v1","kitDir":"` + filepath.ToSlash(v1Dir) + `","python":"/bin/sh","moduleDirectory":"` + filepath.ToSlash(v1Mod) + `"}`)
	if err := os.WriteFile(BundledKitFilePath(toolsRoot), tamperedBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ReadVerifiedBundledKit(toolsRoot, nil); err == nil {
		t.Fatal("expected tampered bundled.json python path to fail verification")
	}
	if err := WriteBundledKitRecord(toolsRoot, v1Tool); err != nil {
		t.Fatalf("rewrite clean bundled.json: %v", err)
	}

	// 1. Valid active.json (v2) with computer.json already pointing at v2 recovers v1 as BundledTool.
	rawV2, sigV2 := buildSignedTestManifest(t, signer, KitChannelNext, "0.1.0.dev120", v2SHA, strings.Repeat("b", 40), v2ManifestSHA, "0.2.2")
	if err := WriteActiveKitRecord(toolsRoot, ActiveKitRecord{
		Schema:      ActiveKitRecordSchema,
		ManifestRaw: string(rawV2),
		Signature:   sigV2,
		Target:      CurrentKitTarget(),
		KitDir:      v2Dir,
		UpdatedAt:   "2026-12-06T00:00:00Z",
	}); err != nil {
		t.Fatalf("WriteActiveKitRecord: %v", err)
	}
	res := ResolveEffectiveKit(toolsRoot, v2Tool, ResolveEffectiveKitOptions{
		VerifyKitManifestOptions: VerifyKitManifestOptions{
			PublicKeys:    signer.publicKeys(),
			LingerVersion: "0.2.5",
			DaemonVersion: "0.79.0",
		},
		UpdateChannel: KitChannelNext,
	})
	if res.Origin != KitOriginActive || res.Tool == nil || res.Tool.Python != v2Py {
		t.Fatalf("expected active v2, got %+v", res)
	}
	if res.BundledTool == nil || res.BundledTool.Python != v1Py {
		t.Fatalf("expected BundledTool v1 recovered from bundled.json, got %+v", res.BundledTool)
	}

	// 2. Incompatible active.json (minLingerVersion > current) retires active.json and falls back to v1 (never retired v2).
	rawIncompat, sigIncompat := buildSignedTestManifest(t, signer, KitChannelNext, "0.1.0.dev120", v2SHA, strings.Repeat("b", 40), v2ManifestSHA, "0.9.0")
	if err := WriteActiveKitRecord(toolsRoot, ActiveKitRecord{
		Schema:      ActiveKitRecordSchema,
		ManifestRaw: string(rawIncompat),
		Signature:   sigIncompat,
		Target:      CurrentKitTarget(),
		KitDir:      v2Dir,
		UpdatedAt:   "2026-12-06T00:00:00Z",
	}); err != nil {
		t.Fatalf("WriteActiveKitRecord incompatible: %v", err)
	}
	resIncompat := ResolveEffectiveKit(toolsRoot, v2Tool, ResolveEffectiveKitOptions{
		VerifyKitManifestOptions: VerifyKitManifestOptions{
			PublicKeys:    signer.publicKeys(),
			LingerVersion: "0.2.5",
			DaemonVersion: "0.79.0",
		},
		UpdateChannel: KitChannelNext,
		RetireStale:   true,
	})
	if resIncompat.Origin != KitOriginBundled || !resIncompat.RetiredStale || resIncompat.Reason != "active_incompatible" {
		t.Fatalf("expected active_incompatible retirement, got %+v", resIncompat)
	}
	if resIncompat.Tool == nil || resIncompat.Tool.Python != v1Py {
		t.Fatalf("expected fallback to bundled v1 %q, got %+v", v1Py, resIncompat.Tool)
	}

	// 3. Corrupted active.json (invalid JSON) while computer.json still points at v2 fails closed to v1.
	if err := os.WriteFile(ActiveKitFilePath(toolsRoot), []byte("{corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}
	resCorrupt := ResolveEffectiveKit(toolsRoot, v2Tool, ResolveEffectiveKitOptions{
		VerifyKitManifestOptions: VerifyKitManifestOptions{
			PublicKeys:    signer.publicKeys(),
			LingerVersion: "0.2.5",
			DaemonVersion: "0.79.0",
		},
		UpdateChannel: KitChannelNext,
	})
	if resCorrupt.Origin != KitOriginBundled || resCorrupt.Reason != "active_unverified" || resCorrupt.Tool == nil || resCorrupt.Tool.Python != v1Py {
		t.Fatalf("expected fail-closed fallback to v1 on corrupt active.json, got %+v", resCorrupt)
	}

	// 4. Desktop Shell bundled upgrade to v3 (distinct from active.json v2) overtakes active.json despite old bundled.json v1.
	if err := WriteActiveKitRecord(toolsRoot, ActiveKitRecord{
		Schema:      ActiveKitRecordSchema,
		ManifestRaw: string(rawV2),
		Signature:   sigV2,
		Target:      CurrentKitTarget(),
		KitDir:      v2Dir,
		UpdatedAt:   "2026-12-06T00:00:00Z",
	}); err != nil {
		t.Fatalf("rewrite active.json v2: %v", err)
	}
	resUpgraded := ResolveEffectiveKit(toolsRoot, v3Tool, ResolveEffectiveKitOptions{
		VerifyKitManifestOptions: VerifyKitManifestOptions{
			PublicKeys:    signer.publicKeys(),
			LingerVersion: "0.2.5",
			DaemonVersion: "0.79.0",
		},
		UpdateChannel: KitChannelNext,
		RetireStale:   true,
	})
	if resUpgraded.Origin != KitOriginBundled || !resUpgraded.RetiredStale || resUpgraded.Reason != "bundled_overtook_active" || resUpgraded.Tool == nil || resUpgraded.Tool.Python != v3Py {
		t.Fatalf("expected bundled v3 to overtake active v2, got %+v", resUpgraded)
	}

	// 5. PruneUnusedKitDirs always protects bundled.json's v1 even when newer kits exist.
	now := time.Now()
	_ = os.Chtimes(v1Dir, now.Add(-4*time.Hour), now.Add(-4*time.Hour))
	_ = os.Chtimes(v2Dir, now.Add(-3*time.Hour), now.Add(-3*time.Hour))
	_ = os.Chtimes(v3Dir, now.Add(-2*time.Hour), now.Add(-2*time.Hour))
	_ = os.Chtimes(v4Dir, now.Add(-1*time.Hour), now.Add(-1*time.Hour))
	pruneRes, err := PruneUnusedKitDirs(toolsRoot, PruneKitDirsOptions{
		KeepDirs:    []string{v4Dir},
		MinRetained: 2,
	})
	if err != nil {
		t.Fatalf("PruneUnusedKitDirs: %v", err)
	}
	if _, err := os.Stat(v1Dir); err != nil {
		t.Fatalf("bundled.json kit dir v1 was pruned (removed=%v kept=%v): %v", pruneRes.Removed, pruneRes.Kept, err)
	}
	if _, err := os.Stat(v2Dir); !os.IsNotExist(err) {
		t.Fatalf("expected unreferenced older kit v2 to be pruned, stat err=%v", err)
	}
	_ = v3Dir
}

func TestResolveEffectiveKitChannelPolicyAndExplicitOptIn(t *testing.T) {
	signer := newTestKitSigner(t, "test-channel-policy-key", 0x67)
	base := t.TempDir()
	toolsRoot := filepath.Join(base, "tools", "localmodels")
	stateDir := filepath.Join(base, "runtime", "localmodels", "state")
	modelsDir := filepath.Join(base, "runtime", "localmodels", "models")
	if err := os.MkdirAll(toolsRoot, 0o700); err != nil {
		t.Fatal(err)
	}

	devBundledSHA := strings.Repeat("1", 64)
	formal020SHA := strings.Repeat("2", 64)
	formal021SHA := strings.Repeat("3", 64)
	nextRC1SHA := strings.Repeat("4", 64)

	_, devPy, devMod, _ := createFakeKitDir(t, toolsRoot, devBundledSHA, "0.1.0-dev.112", strings.Repeat("a", 40))
	_, formal020Py, formal020Mod, _ := createFakeKitDir(t, toolsRoot, formal020SHA, "0.2.0", strings.Repeat("b", 40))
	_, formal021Py, formal021Mod, _ := createFakeKitDir(t, toolsRoot, formal021SHA, "0.2.1", strings.Repeat("c", 40))
	nextDir, nextPy, nextMod, nextManifestSHA := createFakeKitDir(t, toolsRoot, nextRC1SHA, "0.2.1-rc.1", strings.Repeat("d", 40))

	devBundled := &Tool{Python: devPy, ModuleDirectory: devMod, StateDirectory: stateDir, BaseDirectory: modelsDir}
	formal020 := &Tool{Python: formal020Py, ModuleDirectory: formal020Mod, StateDirectory: stateDir, BaseDirectory: modelsDir}
	formal021 := &Tool{Python: formal021Py, ModuleDirectory: formal021Mod, StateDirectory: stateDir, BaseDirectory: modelsDir}
	reconciledNext := &Tool{Python: nextPy, ModuleDirectory: nextMod, StateDirectory: stateDir, BaseDirectory: modelsDir}

	rawNext, sigNext := buildSignedTestManifest(t, signer, KitChannelNext, "0.2.1rc1", nextRC1SHA, strings.Repeat("d", 40), nextManifestSHA, "0.2.2")
	writeActive := func(requestedChannel string) {
		t.Helper()
		if err := WriteActiveKitRecord(toolsRoot, ActiveKitRecord{
			Schema:           ActiveKitRecordSchema,
			ManifestRaw:      string(rawNext),
			Signature:        sigNext,
			Target:           CurrentKitTarget(),
			KitDir:           nextDir,
			UpdatedAt:        "2026-12-06T01:02:03Z",
			RequestedChannel: requestedChannel,
		}); err != nil {
			t.Fatalf("WriteActiveKitRecord: %v", err)
		}
	}

	// Reject unsupported requestedChannel on write.
	if err := WriteActiveKitRecord(toolsRoot, ActiveKitRecord{
		Schema:           ActiveKitRecordSchema,
		ManifestRaw:      string(rawNext),
		Signature:        sigNext,
		Target:           CurrentKitTarget(),
		KitDir:           nextDir,
		UpdatedAt:        "2026-12-06T01:02:03Z",
		RequestedChannel: "bogus",
	}); err == nil {
		t.Fatal("expected WriteActiveKitRecord to reject unsupported requestedChannel")
	}

	// 1. Unsolicited next active.json is rejected & retired under default stable policy
	// across .devN, formal 0.2.0, empty baseline, and already-reconciled computer.json.
	if err := WriteBundledKitRecord(toolsRoot, formal020); err != nil {
		t.Fatalf("WriteBundledKitRecord: %v", err)
	}
	for _, tc := range []struct {
		name     string
		tool     *Tool
		wantPy   string
		wantOrig KitOrigin
	}{
		{name: "dev_baseline", tool: devBundled, wantPy: devPy, wantOrig: KitOriginBundled},
		{name: "formal_020_baseline", tool: formal020, wantPy: formal020Py, wantOrig: KitOriginBundled},
		{name: "reconciled_active_recovers_bundled", tool: reconciledNext, wantPy: formal020Py, wantOrig: KitOriginBundled},
		{name: "empty_baseline", tool: nil, wantPy: formal020Py, wantOrig: KitOriginBundled},
	} {
		t.Run("unsolicited_next_rejected_"+tc.name, func(t *testing.T) {
			writeActive("")
			res := ResolveEffectiveKit(toolsRoot, tc.tool, ResolveEffectiveKitOptions{
				VerifyKitManifestOptions: VerifyKitManifestOptions{
					PublicKeys:    signer.publicKeys(),
					LingerVersion: "0.2.5",
					DaemonVersion: "0.79.0",
				},
				RetireStale: true,
			})
			if res.Origin != tc.wantOrig || !res.RetiredStale || res.Reason != "active_channel_disallowed" {
				t.Fatalf("got %+v, want origin=%q RetiredStale=true reason=active_channel_disallowed", res, tc.wantOrig)
			}
			if res.Tool == nil || res.Tool.Python != tc.wantPy {
				t.Fatalf("fallback tool = %+v, want python %q", res.Tool, tc.wantPy)
			}
			if _, err := os.Stat(ActiveKitFilePath(toolsRoot)); !os.IsNotExist(err) {
				t.Fatalf("expected active.json retired, stat err=%v", err)
			}
		})
	}

	// 2. Desktop beta / canary policy accepts next active.json over 0.2.0,
	// and switching Desktop back to stable immediately retires it.
	writeActive("")
	for _, desktopCh := range []string{"beta", "canary", KitChannelNext} {
		res := ResolveEffectiveKit(toolsRoot, formal020, ResolveEffectiveKitOptions{
			VerifyKitManifestOptions: VerifyKitManifestOptions{
				PublicKeys:    signer.publicKeys(),
				LingerVersion: "0.2.5",
				DaemonVersion: "0.79.0",
			},
			UpdateChannel: desktopCh,
			RetireStale:   true,
		})
		if res.Origin != KitOriginActive || res.Tool == nil || res.Tool.Python != nextPy {
			t.Fatalf("UpdateChannel=%q over 0.2.0: got %+v, want active next", desktopCh, res)
		}
	}
	resSwitchBack := ResolveEffectiveKit(toolsRoot, reconciledNext, ResolveEffectiveKitOptions{
		VerifyKitManifestOptions: VerifyKitManifestOptions{
			PublicKeys:    signer.publicKeys(),
			LingerVersion: "0.2.5",
			DaemonVersion: "0.79.0",
		},
		UpdateChannel: KitChannelStable,
		RetireStale:   true,
	})
	if resSwitchBack.Origin != KitOriginBundled || !resSwitchBack.RetiredStale || resSwitchBack.Reason != "active_channel_disallowed" || resSwitchBack.Tool == nil || resSwitchBack.Tool.Python != formal020Py {
		t.Fatalf("switching back to stable must retire next active kit and restore 0.2.0, got %+v", resSwitchBack)
	}

	// 3. Explicit CLI opt-in (RequestedChannel: "next") persists across restart on 0.2.0
	// under default stable policy, until overtaken by a newer bundled release (0.2.1).
	writeActive(KitChannelNext)
	resExplicit := ResolveEffectiveKit(toolsRoot, reconciledNext, ResolveEffectiveKitOptions{
		VerifyKitManifestOptions: VerifyKitManifestOptions{
			PublicKeys:    signer.publicKeys(),
			LingerVersion: "0.2.5",
			DaemonVersion: "0.79.0",
		},
		UpdateChannel: KitChannelStable,
		RetireStale:   true,
	})
	if resExplicit.Origin != KitOriginActive || resExplicit.RetiredStale || resExplicit.Tool == nil || resExplicit.Tool.Python != nextPy {
		t.Fatalf("explicit requestedChannel=next must survive restart under default stable policy, got %+v", resExplicit)
	}

	resOvertaken := ResolveEffectiveKit(toolsRoot, formal021, ResolveEffectiveKitOptions{
		VerifyKitManifestOptions: VerifyKitManifestOptions{
			PublicKeys:    signer.publicKeys(),
			LingerVersion: "0.2.5",
			DaemonVersion: "0.79.0",
		},
		UpdateChannel: KitChannelStable,
		RetireStale:   true,
	})
	if resOvertaken.Origin != KitOriginBundled || !resOvertaken.RetiredStale || resOvertaken.Reason != "bundled_overtook_active" || resOvertaken.Tool == nil || resOvertaken.Tool.Python != formal021Py {
		t.Fatalf("newer bundled 0.2.1 must overtake explicit 0.2.1rc1, got %+v", resOvertaken)
	}
}

func TestResolveEffectiveKitMatchesConfiguredStableDevAndUnsolicitedNext(t *testing.T) {
	signer := newTestKitSigner(t, "linger-kit-test", 0x55)
	base := t.TempDir()
	toolsRoot := filepath.Join(base, "tools", "localmodels")
	stateDir := filepath.Join(base, "runtime", "localmodels")
	modelsDir := filepath.Join(base, "runtime", "localmodels", "models")
	if err := os.MkdirAll(toolsRoot, 0o700); err != nil {
		t.Fatal(err)
	}

	stableDevSHA := strings.Repeat("5", 64)
	nextDevSHA := strings.Repeat("6", 64)
	stableDevDir, stableDevPy, stableDevMod, stableDevManifestSHA := createFakeKitDir(t, toolsRoot, stableDevSHA, "0.1.0-dev.114", strings.Repeat("e", 40))
	nextDevDir, nextDevPy, nextDevMod, nextDevManifestSHA := createFakeKitDir(t, toolsRoot, nextDevSHA, "0.1.0-dev.115", strings.Repeat("f", 40))

	stableDevTool := &Tool{Python: stableDevPy, ModuleDirectory: stableDevMod, StateDirectory: stateDir, BaseDirectory: modelsDir}
	nextDevTool := &Tool{Python: nextDevPy, ModuleDirectory: nextDevMod, StateDirectory: stateDir, BaseDirectory: modelsDir}

	// No bundled.json on disk: effectiveBundled points directly at active.KitDir (matchesConfigured == true).
	t.Run("stable_dev_stays_active_when_matches_configured", func(t *testing.T) {
		rawStable, sigStable := buildSignedTestManifest(t, signer, KitChannelStable, "0.1.0.dev114", stableDevSHA, strings.Repeat("e", 40), stableDevManifestSHA, "0.2.2")
		if err := WriteActiveKitRecord(toolsRoot, ActiveKitRecord{
			Schema:      ActiveKitRecordSchema,
			ManifestRaw: string(rawStable),
			Signature:   sigStable,
			Target:      CurrentKitTarget(),
			KitDir:      stableDevDir,
			UpdatedAt:   "2026-12-06T01:02:03Z",
		}); err != nil {
			t.Fatalf("WriteActiveKitRecord: %v", err)
		}

		res := ResolveEffectiveKit(toolsRoot, stableDevTool, ResolveEffectiveKitOptions{
			VerifyKitManifestOptions: VerifyKitManifestOptions{
				PublicKeys:    signer.publicKeys(),
				LingerVersion: "0.2.5",
				DaemonVersion: "0.79.0",
			},
			RetireStale: true,
		})
		if res.Origin != KitOriginActive || res.RetiredStale || res.Reason != "active_matches_configured" {
			t.Fatalf("got %+v, want origin=%q RetiredStale=false reason=active_matches_configured", res, KitOriginActive)
		}
		if res.Tool == nil || res.Tool.Python != stableDevPy {
			t.Fatalf("tool = %+v, want python %q", res.Tool, stableDevPy)
		}
		if _, err := os.Stat(ActiveKitFilePath(toolsRoot)); err != nil {
			t.Fatalf("expected active.json preserved for aligned stable .devN kit, stat err=%v", err)
		}
	})

	t.Run("unsolicited_next_still_retires_when_matches_configured", func(t *testing.T) {
		rawNext, sigNext := buildSignedTestManifest(t, signer, KitChannelNext, "0.1.0.dev115", nextDevSHA, strings.Repeat("f", 40), nextDevManifestSHA, "0.2.2")
		if err := WriteActiveKitRecord(toolsRoot, ActiveKitRecord{
			Schema:      ActiveKitRecordSchema,
			ManifestRaw: string(rawNext),
			Signature:   sigNext,
			Target:      CurrentKitTarget(),
			KitDir:      nextDevDir,
			UpdatedAt:   "2026-12-06T01:02:03Z",
		}); err != nil {
			t.Fatalf("WriteActiveKitRecord: %v", err)
		}

		res := ResolveEffectiveKit(toolsRoot, nextDevTool, ResolveEffectiveKitOptions{
			VerifyKitManifestOptions: VerifyKitManifestOptions{
				PublicKeys:    signer.publicKeys(),
				LingerVersion: "0.2.5",
				DaemonVersion: "0.79.0",
			},
			RetireStale: true,
		})
		if res.Origin != KitOriginBundled || !res.RetiredStale || res.Reason != "active_channel_disallowed" {
			t.Fatalf("got %+v, want origin=%q RetiredStale=true reason=active_channel_disallowed", res, KitOriginBundled)
		}
		if _, err := os.Stat(ActiveKitFilePath(toolsRoot)); !os.IsNotExist(err) {
			t.Fatalf("expected active.json retired for unsolicited next kit, stat err=%v", err)
		}
	})
}

func TestHostCompatRecordReadWrite(t *testing.T) {
	stateDir := filepath.Join(t.TempDir(), "daemon-state")
	if err := WriteHostCompatRecord(stateDir, "not-semver"); err == nil {
		t.Fatal("expected WriteHostCompatRecord to reject invalid semver")
	}
	if err := WriteHostCompatRecord(stateDir, "0.2.5"); err != nil {
		t.Fatalf("WriteHostCompatRecord failed: %v", err)
	}
	rec, err := ReadHostCompatRecord(stateDir)
	if err != nil {
		t.Fatalf("ReadHostCompatRecord failed: %v", err)
	}
	if rec.Schema != HostCompatRecordSchema || rec.LingerVersion != "0.2.5" {
		t.Fatalf("unexpected HostCompatRecord: %+v", rec)
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(HostCompatFilePath(stateDir))
		if err != nil {
			t.Fatal(err)
		}
		if mode := info.Mode().Perm(); mode != 0o600 {
			t.Fatalf("host-compat file mode = %04o, want 0600", mode)
		}
	}
}

func TestResolveEffectiveKitPreservesActiveOnUnverifiedOvertakeAndCompareError(t *testing.T) {
	signer := newTestKitSigner(t, "linger-kit-test", 0x61)
	base := t.TempDir()
	toolsRoot := filepath.Join(base, "tools", "localmodels")
	if err := os.MkdirAll(toolsRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	activeSha := strings.Repeat("a", 64)
	activeDir, activePy, activeMod, activeManifestSha := createFakeKitDir(t, toolsRoot, activeSha, "0.2.1", strings.Repeat("a", 40))
	raw, sig := buildSignedTestManifest(t, signer, KitChannelStable, "0.2.1", activeSha, strings.Repeat("a", 40), activeManifestSha, "0.2.2")
	writeActive := func() {
		t.Helper()
		if err := WriteActiveKitRecord(toolsRoot, ActiveKitRecord{
			Schema:      ActiveKitRecordSchema,
			ManifestRaw: string(raw),
			Signature:   sig,
			Target:      CurrentKitTarget(),
			KitDir:      activeDir,
			UpdatedAt:   "2026-12-06T01:02:03Z",
		}); err != nil {
			t.Fatal(err)
		}
	}
	writeActive()

	baseOpts := VerifyKitManifestOptions{
		PublicKeys:    signer.publicKeys(),
		LingerVersion: "0.2.5",
		DaemonVersion: "0.79.0",
	}

	// (a) Absent overtaking bundled kit on disk must NOT retire active.json.
	absentSha := strings.Repeat("b", 64)
	absentRes := ResolveEffectiveKit(toolsRoot, &Tool{
		Python:          filepath.Join(toolsRoot, absentSha, "python", "bin", "python3"),
		ModuleDirectory: filepath.Join(toolsRoot, absentSha, "modules"),
	}, ResolveEffectiveKitOptions{
		VerifyKitManifestOptions: baseOpts,
		BundledVersion:           "0.2.2",
		RetireStale:              true,
	})
	if absentRes.Origin != KitOriginActive || absentRes.Active == nil || absentRes.Tool == nil || absentRes.Tool.Python != activePy || absentRes.Tool.ModuleDirectory != activeMod || absentRes.RetiredStale || absentRes.Reason != "bundled_overtake_unverified" {
		t.Fatalf("expected absent overtaking bundled kit to keep active kit running, got %+v", absentRes)
	}
	if _, err := os.Stat(ActiveKitFilePath(toolsRoot)); err != nil {
		t.Fatalf("absent overtaking bundled kit deleted active.json: %v", err)
	}

	// (c) Damaged overtaking bundled kit on disk must NOT retire active.json.
	damagedSha := strings.Repeat("c", 64)
	damagedDir, damagedPy, damagedMod, _ := createFakeKitDir(t, toolsRoot, damagedSha, "0.2.2", strings.Repeat("c", 40))
	if err := os.WriteFile(filepath.Join(damagedDir, "tool.json"), []byte(`{"corrupt":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	damagedRes := ResolveEffectiveKit(toolsRoot, &Tool{
		Python:          damagedPy,
		ModuleDirectory: damagedMod,
	}, ResolveEffectiveKitOptions{
		VerifyKitManifestOptions: baseOpts,
		BundledVersion:           "0.2.2",
		RetireStale:              true,
	})
	if damagedRes.Origin != KitOriginActive || damagedRes.Active == nil || damagedRes.Tool == nil || damagedRes.Tool.Python != activePy || damagedRes.Tool.ModuleDirectory != activeMod || damagedRes.BundledTool != nil || damagedRes.RetiredStale || damagedRes.Reason != "bundled_overtake_unverified" {
		t.Fatalf("expected damaged overtaking bundled kit to keep active kit running with nil BundledTool, got %+v", damagedRes)
	}
	if _, err := os.Stat(ActiveKitFilePath(toolsRoot)); err != nil {
		t.Fatalf("damaged overtaking bundled kit deleted active.json: %v", err)
	}

	// Without bundled.json, KitUpdater.Rollback must refuse (ErrKitNoRollbackTarget) and keep active.json intact.
	noBaselineUpdater := NewKitUpdater(KitUpdaterOptions{
		ToolHandle:    NewToolHandleWithOrigin(damagedRes.Tool, damagedRes.Origin),
		BundledTool:   damagedRes.BundledTool,
		ToolsRoot:     toolsRoot,
		PublicKeys:    signer.publicKeys(),
		LingerVersion: "0.2.5",
		DaemonVersion: "0.79.0",
	})
	if _, rbErr := noBaselineUpdater.Rollback(context.Background()); !errors.Is(rbErr, ErrKitNoRollbackTarget) {
		t.Fatalf("expected ErrKitNoRollbackTarget without verified bundled.json, got %v", rbErr)
	}
	if _, err := os.Stat(ActiveKitFilePath(toolsRoot)); err != nil {
		t.Fatalf("failed rollback deleted active.json: %v", err)
	}

	// With a verified prior bundled.json, bundled_overtake_unverified must surface that verified baseline
	// as BundledTool (never damagedDir) so rollback targets priorBundled instead of the damaged kit.
	priorSha := strings.Repeat("1", 64)
	_, priorPy, priorMod, _ := createFakeKitDir(t, toolsRoot, priorSha, "0.2.0", strings.Repeat("1", 40))
	priorTool := &Tool{Python: priorPy, ModuleDirectory: priorMod}
	if err := WriteBundledKitRecord(toolsRoot, priorTool); err != nil {
		t.Fatal(err)
	}
	damagedWithBaselineRes := ResolveEffectiveKit(toolsRoot, &Tool{
		Python:          damagedPy,
		ModuleDirectory: damagedMod,
	}, ResolveEffectiveKitOptions{
		VerifyKitManifestOptions: baseOpts,
		BundledVersion:           "0.2.2",
		RetireStale:              true,
	})
	if damagedWithBaselineRes.Origin != KitOriginActive || damagedWithBaselineRes.Reason != "bundled_overtake_unverified" || damagedWithBaselineRes.BundledTool == nil || damagedWithBaselineRes.BundledTool.Python != priorPy || damagedWithBaselineRes.BundledTool.ModuleDirectory != priorMod {
		t.Fatalf("expected verified bundled.json baseline as BundledTool, got %+v", damagedWithBaselineRes.BundledTool)
	}
	withBaselineHandle := NewToolHandleWithOrigin(damagedWithBaselineRes.Tool, damagedWithBaselineRes.Origin)
	withBaselineUpdater := NewKitUpdater(KitUpdaterOptions{
		ToolHandle:    withBaselineHandle,
		BundledTool:   damagedWithBaselineRes.BundledTool,
		ToolsRoot:     toolsRoot,
		PublicKeys:    signer.publicKeys(),
		LingerVersion: "0.2.5",
		DaemonVersion: "0.79.0",
	})
	if rbStatus, rbErr := withBaselineUpdater.Rollback(context.Background()); rbErr != nil || rbStatus.State != KitUpdateStateRolledBack || withBaselineHandle.Current().Python != priorPy {
		t.Fatalf("expected rollback to verified prior bundled.json (%q), got status=%+v cur=%+v err=%v", priorPy, rbStatus, withBaselineHandle.Current(), rbErr)
	}
	// Restore active.json and clear bundled.json for subsequent checks.
	if err := os.Remove(BundledKitFilePath(toolsRoot)); err != nil {
		t.Fatal(err)
	}
	writeActive()

	// (d) npm-package-v2 overtaking bundled kit whose shared Python runtime is missing must NOT retire active.json.
	v2Sha := strings.Repeat("d", 64)
	v2Dir := filepath.Join(toolsRoot, v2Sha)
	v2Mod := filepath.Join(v2Dir, "modules")
	if err := os.MkdirAll(v2Mod, 0o700); err != nil {
		t.Fatal(err)
	}
	rtSha := strings.Repeat("e", 64)
	target := CurrentKitTarget()
	parts := strings.Split(target, "-")
	v2ToolJSON, err := json.Marshal(map[string]any{
		"schemaVersion": 2,
		"archiveLayout": SupportedKitArchiveLayoutV2,
		"platform":      parts[0],
		"arch":          parts[1],
		"sourceCommit":  strings.Repeat("d", 40),
		"python":        "python/bin/python3",
		"moduleDir":     "modules",
		"pythonRuntime": map[string]any{
			"package":        "@simplexai/localmodels-python-" + target,
			"version":        "3.12.16",
			"sha256":         rtSha,
			"bytes":          40000000,
			"manifestSha256": strings.Repeat("f", 64),
			"python":         "python/bin/python3",
		},
		"assets": map[string]string{"modules/localmodels/__init__.py": strings.Repeat("1", 64)},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(v2Dir, "tool.json"), v2ToolJSON, 0o600); err != nil {
		t.Fatal(err)
	}
	v2MissingRtRes := ResolveEffectiveKit(toolsRoot, &Tool{
		Python:          filepath.Join(toolsRoot, kitRuntimesDirName, rtSha, "python", "bin", "python3"),
		ModuleDirectory: v2Mod,
	}, ResolveEffectiveKitOptions{
		VerifyKitManifestOptions: baseOpts,
		BundledVersion:           "0.2.3",
		RetireStale:              true,
	})
	if v2MissingRtRes.Origin != KitOriginActive || v2MissingRtRes.Active == nil || v2MissingRtRes.Tool == nil || v2MissingRtRes.Tool.Python != activePy || v2MissingRtRes.Tool.ModuleDirectory != activeMod || v2MissingRtRes.RetiredStale || v2MissingRtRes.Reason != "bundled_overtake_unverified" {
		t.Fatalf("expected v2 overtaking kit with missing runtime to keep active kit running, got %+v", v2MissingRtRes)
	}
	if _, err := os.Stat(ActiveKitFilePath(toolsRoot)); err != nil {
		t.Fatalf("v2 overtaking kit with missing runtime deleted active.json: %v", err)
	}

	// (e) Verified overtaking bundled kit on disk retires active.json cleanly.
	_, verifiedPy, verifiedMod, _ := createFakeKitDir(t, toolsRoot, absentSha, "0.2.2", strings.Repeat("b", 40))
	verifiedRes := ResolveEffectiveKit(toolsRoot, &Tool{
		Python:          verifiedPy,
		ModuleDirectory: verifiedMod,
	}, ResolveEffectiveKitOptions{
		VerifyKitManifestOptions: baseOpts,
		BundledVersion:           "0.2.2",
		RetireStale:              true,
	})
	if verifiedRes.Origin != KitOriginBundled || !verifiedRes.RetiredStale || verifiedRes.Reason != "bundled_overtook_active" {
		t.Fatalf("expected verified overtaking bundled kit to retire active.json, got %+v", verifiedRes)
	}
	if _, err := os.Stat(ActiveKitFilePath(toolsRoot)); !os.IsNotExist(err) {
		t.Fatalf("expected active.json deleted after verified overtake, stat err=%v", err)
	}
}

func TestResolveEffectiveKitExplicitBundledVersionPreservesBundledJSONFallback(t *testing.T) {
	signer := newTestKitSigner(t, "linger-kit-test", 0x62)
	base := t.TempDir()
	toolsRoot := filepath.Join(base, "tools", "localmodels")
	if err := os.MkdirAll(toolsRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	oldSha := strings.Repeat("1", 64)
	activeSha := strings.Repeat("2", 64)
	_, oldPy, oldMod, _ := createFakeKitDir(t, toolsRoot, oldSha, "0.2.0", strings.Repeat("1", 40))
	activeDir, activePy, activeMod, activeManifestSha := createFakeKitDir(t, toolsRoot, activeSha, "0.2.1", strings.Repeat("2", 40))
	oldTool := &Tool{Python: oldPy, ModuleDirectory: oldMod}
	activeTool := &Tool{Python: activePy, ModuleDirectory: activeMod}
	if err := WriteBundledKitRecord(toolsRoot, oldTool); err != nil {
		t.Fatal(err)
	}

	// (a) no_active_record with BundledVersion set and bundled == nil recovers oldTool from bundled.json.
	noActive := ResolveEffectiveKit(toolsRoot, nil, ResolveEffectiveKitOptions{
		VerifyKitManifestOptions: VerifyKitManifestOptions{PublicKeys: signer.publicKeys(), LingerVersion: "0.2.5", DaemonVersion: "0.79.0"},
		BundledVersion:           "0.2.0",
		RetireStale:              true,
	})
	if noActive.Origin != KitOriginBundled || noActive.Tool == nil || noActive.Tool.Python != oldPy {
		t.Fatalf("expected bundled.json fallback on no_active_record with nil bundled, got %+v", noActive)
	}

	// (b) active_incompatible / active_channel_disallowed / active_unverified with bundled pointing at activeDir
	// and BundledVersion set must recover oldTool from bundled.json (never return activeTool).
	rawNext, sigNext := buildSignedTestManifest(t, signer, KitChannelNext, "0.2.1rc1", activeSha, strings.Repeat("2", 40), activeManifestSha, "0.2.5")
	if err := WriteActiveKitRecord(toolsRoot, ActiveKitRecord{
		Schema:      ActiveKitRecordSchema,
		ManifestRaw: string(rawNext),
		Signature:   sigNext,
		Target:      CurrentKitTarget(),
		KitDir:      activeDir,
		UpdatedAt:   "2026-12-06T01:02:03Z",
	}); err != nil {
		t.Fatal(err)
	}

	// active_incompatible (Linger 0.2.2 < minLingerVersion 0.2.5)
	incompat := ResolveEffectiveKit(toolsRoot, activeTool, ResolveEffectiveKitOptions{
		VerifyKitManifestOptions: VerifyKitManifestOptions{PublicKeys: signer.publicKeys(), LingerVersion: "0.2.2", DaemonVersion: "0.79.0"},
		BundledVersion:           "0.2.0",
		RetireStale:              false,
	})
	if incompat.Reason != "active_incompatible" || incompat.Tool == nil || incompat.Tool.Python != oldPy {
		t.Fatalf("expected bundled.json fallback on active_incompatible, got %+v", incompat)
	}

	// active_unverified (unknown key)
	unverified := ResolveEffectiveKit(toolsRoot, activeTool, ResolveEffectiveKitOptions{
		VerifyKitManifestOptions: VerifyKitManifestOptions{PublicKeys: map[string]ed25519.PublicKey{}, LingerVersion: "0.2.5", DaemonVersion: "0.79.0"},
		BundledVersion:           "0.2.0",
		RetireStale:              false,
	})
	if unverified.Reason != "active_unverified" || unverified.Tool == nil || unverified.Tool.Python != oldPy {
		t.Fatalf("expected bundled.json fallback on active_unverified, got %+v", unverified)
	}

	// active_channel_disallowed (next under stable policy)
	disallowed := ResolveEffectiveKit(toolsRoot, activeTool, ResolveEffectiveKitOptions{
		VerifyKitManifestOptions: VerifyKitManifestOptions{PublicKeys: signer.publicKeys(), LingerVersion: "0.2.5", DaemonVersion: "0.79.0"},
		BundledVersion:           "0.2.0",
		UpdateChannel:            KitChannelStable,
		RetireStale:              false,
	})
	if disallowed.Reason != "active_channel_disallowed" || disallowed.Tool == nil || disallowed.Tool.Python != oldPy {
		t.Fatalf("expected bundled.json fallback on active_channel_disallowed, got %+v", disallowed)
	}
}
