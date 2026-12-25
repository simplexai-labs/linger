package main

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/platform/winupdate"
)

func setupFakeVersionedInstall(t *testing.T, versions []string, activeVersion string) (string, string) {
	t.Helper()
	installDir := t.TempDir()
	launcherExe := filepath.Join(installDir, "Linger.exe")
	if err := os.WriteFile(launcherExe, []byte("MZ"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, ver := range versions {
		vDir := filepath.Join(installDir, "app-"+ver)
		scriptDir := filepath.Join(vDir, "resources", "app", "dist", "installer")
		if err := os.MkdirAll(scriptDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(vDir, "Linger.exe"), []byte("MZ-electron"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(scriptDir, "installer.js"), []byte("// installer"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if activeVersion != "" {
		ptr, err := winupdate.MarshalCurrentPointer(activeVersion, "app-"+activeVersion)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(installDir, winupdate.CurrentPointerFileName), ptr, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return installDir, launcherExe
}

func makeMapEnv(m map[string]string) ([]string, envLookup) {
	var list []string
	for k, v := range m {
		list = append(list, k+"="+v)
	}
	return list, func(key string) (string, bool) {
		v, ok := m[key]
		return v, ok
	}
}

func TestBuildLaunchPlanNormalGUIDetached(t *testing.T) {
	installDir, launcherExe := setupFakeVersionedInstall(t, []string{"0.2.8", "0.2.9"}, "0.2.9")
	appData := t.TempDir()
	lingerData := filepath.Join(appData, "Linger")
	if err := os.MkdirAll(lingerData, 0o755); err != nil {
		t.Fatal(err)
	}
	environ, getenv := makeMapEnv(map[string]string{"APPDATA": appData})

	plan, err := buildLaunchPlan(
		launcherExe,
		[]string{"--background"},
		environ,
		getenv,
		readPointerNoReparse,
		validateVersionedTargetNoReparse,
		isRegularFileNoReparse,
		isDirectoryNoReparse,
	)
	if err != nil {
		t.Fatalf("buildLaunchPlan failed: %v", err)
	}
	wantExe := filepath.Join(installDir, "app-0.2.9", "Linger.exe")
	if plan.program != wantExe {
		t.Fatalf("program = %q, want %q", plan.program, wantExe)
	}
	if plan.mode != modeDetachedGUI {
		t.Fatalf("mode = %v, want modeDetachedGUI", plan.mode)
	}
	if !slices.Equal(plan.args, []string{"--background"}) {
		t.Fatalf("args = %v, want [--background]", plan.args)
	}
	if plan.workDir != lingerData {
		t.Fatalf("workDir = %q, want %q (outside installDir)", plan.workDir, lingerData)
	}
}

func TestBuildLaunchPlanSyncForQuitAndRunAsNode(t *testing.T) {
	installDir, launcherExe := setupFakeVersionedInstall(t, []string{"0.2.9"}, "0.2.9")
	wantExe := filepath.Join(installDir, "app-0.2.9", "Linger.exe")

	// --quit must run synchronously.
	environ, getenv := makeMapEnv(map[string]string{})
	plan, err := buildLaunchPlan(
		launcherExe,
		[]string{"--quit", "--keep-services"},
		environ,
		getenv,
		readPointerNoReparse,
		validateVersionedTargetNoReparse,
		isRegularFileNoReparse,
		isDirectoryNoReparse,
	)
	if err != nil {
		t.Fatalf("--quit plan failed: %v", err)
	}
	if plan.mode != modeSyncPassthrough || plan.program != wantExe {
		t.Fatalf("--quit plan mismatch: %+v", plan)
	}

	// ELECTRON_RUN_AS_NODE=1 running smoke script must run synchronously against versioned Linger.exe.
	smokeEnv, smokeGet := makeMapEnv(map[string]string{"ELECTRON_RUN_AS_NODE": "1"})
	plan, err = buildLaunchPlan(
		launcherExe,
		[]string{filepath.Join(t.TempDir(), "windows-pi-smoke.mjs")},
		smokeEnv,
		smokeGet,
		readPointerNoReparse,
		validateVersionedTargetNoReparse,
		isRegularFileNoReparse,
		isDirectoryNoReparse,
	)
	if err != nil {
		t.Fatalf("smoke plan failed: %v", err)
	}
	if plan.mode != modeSyncPassthrough || plan.program != wantExe {
		t.Fatalf("smoke plan mismatch: %+v", plan)
	}
}

func TestBuildLaunchPlanRedirectsLegacyRootInstallerScriptToSharedNode(t *testing.T) {
	installDir, launcherExe := setupFakeVersionedInstall(t, []string{"0.2.9"}, "0.2.9")
	lingerHome := t.TempDir()
	sharedNodeV22 := filepath.Join(lingerHome, "desktop", "node", "v22.12.0", "node.exe")
	sharedNodeV26 := filepath.Join(lingerHome, "desktop", "node", "v26.6.0", "node.exe")
	for _, p := range []string{sharedNodeV22, sharedNodeV26} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("MZ-node"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	legacyScript := filepath.Join(installDir, "resources", "app", "dist", "installer", "installer.js")
	environ, getenv := makeMapEnv(map[string]string{
		"ELECTRON_RUN_AS_NODE": "1",
		"LINGER_HOME":          lingerHome,
	})
	plan, err := buildLaunchPlan(
		launcherExe,
		[]string{legacyScript, "--instance", "desktop", "--stop"},
		environ,
		getenv,
		readPointerNoReparse,
		validateVersionedTargetNoReparse,
		isRegularFileNoReparse,
		isDirectoryNoReparse,
	)
	if err != nil {
		t.Fatalf("legacy redirect plan failed: %v", err)
	}
	if plan.mode != modeSyncPassthrough {
		t.Fatalf("expected sync mode, got %v", plan.mode)
	}
	if plan.program != sharedNodeV26 {
		t.Fatalf("program = %q, want highest shared node %q", plan.program, sharedNodeV26)
	}
	wantScript := filepath.Join(installDir, "app-0.2.9", "resources", "app", "dist", "installer", "installer.js")
	if len(plan.args) != 4 || plan.args[0] != wantScript {
		t.Fatalf("args = %v, want redirected script %q", plan.args, wantScript)
	}
	for _, entry := range plan.env {
		if entry == "ELECTRON_RUN_AS_NODE=1" {
			t.Fatalf("expected ELECTRON_RUN_AS_NODE stripped when launching shared node.exe")
		}
	}
}

func TestBuildLaunchPlanRedirectsLegacyRootInstallerScriptToElectronWhenSharedNodeMissing(t *testing.T) {
	installDir, launcherExe := setupFakeVersionedInstall(t, []string{"0.2.9"}, "0.2.9")
	emptyHome := t.TempDir()
	legacyScript := filepath.Join(installDir, "resources", "app", "dist", "installer", "installer.js")
	environ, getenv := makeMapEnv(map[string]string{
		"ELECTRON_RUN_AS_NODE": "1",
		"LINGER_HOME":          emptyHome,
		"USERPROFILE":          emptyHome,
	})
	plan, err := buildLaunchPlan(
		launcherExe,
		[]string{legacyScript, "--instance", "desktop", "--stop"},
		environ,
		getenv,
		readPointerNoReparse,
		validateVersionedTargetNoReparse,
		isRegularFileNoReparse,
		isDirectoryNoReparse,
	)
	if err != nil {
		t.Fatalf("electron fallback redirect plan failed: %v", err)
	}
	wantExe := filepath.Join(installDir, "app-0.2.9", "Linger.exe")
	if plan.mode != modeSyncPassthrough || plan.program != wantExe {
		t.Fatalf("expected sync Electron fallback %q, got %+v", wantExe, plan)
	}
	wantScript := filepath.Join(installDir, "app-0.2.9", "resources", "app", "dist", "installer", "installer.js")
	if len(plan.args) != 4 || plan.args[0] != wantScript {
		t.Fatalf("args = %v, want rewritten versioned script %q (not root stub)", plan.args, wantScript)
	}
	if !slices.Contains(plan.env, "ELECTRON_RUN_AS_NODE=1") {
		t.Fatalf("expected ELECTRON_RUN_AS_NODE=1 preserved for Electron fallback")
	}
}

func TestBuildLaunchPlanFailsWhenLegacyRootRedirectTargetMissing(t *testing.T) {
	installDir, launcherExe := setupFakeVersionedInstall(t, []string{"0.2.9"}, "0.2.9")
	versionedScript := filepath.Join(installDir, "app-0.2.9", "resources", "app", "dist", "installer", "installer.js")
	if err := os.Remove(versionedScript); err != nil {
		t.Fatal(err)
	}
	legacyScript := filepath.Join(installDir, "resources", "app", "dist", "installer", "installer.js")
	environ, getenv := makeMapEnv(map[string]string{
		"ELECTRON_RUN_AS_NODE": "1",
		"LINGER_HOME":          t.TempDir(),
		"USERPROFILE":          t.TempDir(),
	})
	if _, err := buildLaunchPlan(
		launcherExe,
		[]string{legacyScript, "--instance", "desktop", "--stop"},
		environ,
		getenv,
		readPointerNoReparse,
		validateVersionedTargetNoReparse,
		isRegularFileNoReparse,
		isDirectoryNoReparse,
	); err == nil {
		t.Fatalf("expected error when versioned installer.js is missing rather than executing root stub")
	}
}

func TestBuildLaunchPlanFallsBackToHighestSemverWhenPointerMissing(t *testing.T) {
	installDir, launcherExe := setupFakeVersionedInstall(t, []string{"0.2.8", "0.2.9-canary.12", "0.2.9"}, "")
	environ, getenv := makeMapEnv(map[string]string{})
	plan, err := buildLaunchPlan(
		launcherExe,
		nil,
		environ,
		getenv,
		readPointerNoReparse,
		validateVersionedTargetNoReparse,
		isRegularFileNoReparse,
		isDirectoryNoReparse,
	)
	if err != nil {
		t.Fatalf("fallback plan failed: %v", err)
	}
	wantExe := filepath.Join(installDir, "app-0.2.9", "Linger.exe")
	if plan.program != wantExe {
		t.Fatalf("fallback program = %q, want %q", plan.program, wantExe)
	}
}
