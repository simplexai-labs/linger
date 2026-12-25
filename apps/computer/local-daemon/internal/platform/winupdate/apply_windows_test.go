//go:build windows

package winupdate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

func boolPtr(v bool) *bool    { return &v }
func strPtr(v string) *string { return &v }

func setupDirs(t *testing.T, nested bool) (parent, installDir, wrapperDir, stagedDir string) {
	t.Helper()
	parent = filepath.Join(t.TempDir(), "Programs")
	installDir = filepath.Join(parent, "Linger")
	if err := os.MkdirAll(filepath.Join(installDir, "resources", "cli"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(installDir, "Linger.exe"), []byte("old-flat-linger"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(installDir, "ffmpeg.dll"), []byte("old-dll"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(installDir, UninstallerFileName), []byte("nsis-uninstaller"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(installDir, StopMarkerRelPath), []byte("stop"), 0o644); err != nil {
		t.Fatal(err)
	}

	if nested {
		wrapperDir = filepath.Join(parent, ".Linger-update-0.17.0")
		stagedDir = filepath.Join(wrapperDir, "Linger")
	} else {
		stagedDir = filepath.Join(parent, ".Linger-update-0.17.0")
	}
	if err := os.MkdirAll(filepath.Join(stagedDir, "resources", "app"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(stagedDir, "resources", "launcher"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stagedDir, "Linger.exe"), []byte("new-electron-0.17.0"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stagedDir, "resources", "launcher", "Linger.exe"), []byte("thin-launcher-0.17.0"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stagedDir, "resources", "app", "marker.txt"), []byte("v0.17.0"), 0o644); err != nil {
		t.Fatal(err)
	}
	return parent, installDir, wrapperDir, stagedDir
}

func createTestRegistryKey(t *testing.T, installLocation *string, displayVersion string) string {
	t.Helper()
	keyPath := fmt.Sprintf(`Software\LingerTest\WinUpdate-%s`, uuid.NewString())
	key, _, err := registry.CreateKey(registry.CURRENT_USER, keyPath, registry.ALL_ACCESS)
	if err != nil {
		t.Fatalf("create test registry key: %v", err)
	}
	defer key.Close()
	if installLocation != nil {
		if err := key.SetStringValue("InstallLocation", *installLocation); err != nil {
			t.Fatalf("set InstallLocation: %v", err)
		}
	}
	if err := key.SetStringValue("DisplayVersion", displayVersion); err != nil {
		t.Fatalf("set DisplayVersion: %v", err)
	}
	t.Cleanup(func() {
		_ = registry.DeleteKey(registry.CURRENT_USER, keyPath)
		_ = registry.DeleteKey(registry.CURRENT_USER, `Software\LingerTest`)
	})
	return keyPath
}

func readTestRegistryVersion(t *testing.T, keyPath string) string {
	t.Helper()
	key, err := registry.OpenKey(registry.CURRENT_USER, keyPath, registry.QUERY_VALUE)
	if err != nil {
		t.Fatalf("open test registry key: %v", err)
	}
	defer key.Close()
	v, _, err := key.GetStringValue("DisplayVersion")
	if err != nil {
		t.Fatalf("read DisplayVersion: %v", err)
	}
	return v
}

func TestApplyHappyPathSingleHopFlatToVersionedAndRegistryUpdate(t *testing.T) {
	_, installDir, wrapperDir, stagedDir := setupDirs(t, true)
	regKey := createTestRegistryKey(t, strPtr(installDir), "0.16.0")
	logDir := t.TempDir()
	logPath := filepath.Join(logDir, "update-apply-0.17.0.log")
	downloadsDir := t.TempDir()
	resultPath := filepath.Join(downloadsDir, ApplyResultFileName)
	archivePath := filepath.Join(downloadsDir, "Linger-0.17.0-windows-x64.zip")
	// Seed a stale failure receipt and the retained signed archive to verify success clears both.
	if err := os.WriteFile(resultPath, []byte(`{"schema":1,"version":"0.17.0"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(archivePath, []byte("signed-zip-bytes"), 0o600); err != nil {
		t.Fatal(err)
	}

	var relaunched []string
	deps := defaultApplyDeps()
	deps.relaunchFn = func(exePath, _ string) error {
		relaunched = append(relaunched, exePath)
		return nil
	}

	err := apply(context.Background(), Request{
		InstallDir:  installDir,
		StagedDir:   stagedDir,
		Version:     "0.17.0",
		RegistryKey: regKey,
		LogPath:     logPath,
		ResultPath:  resultPath,
		ArchivePath: archivePath,
	}, deps)
	if err != nil {
		t.Fatalf("apply failed: %v", err)
	}

	// Active version lives under installDir\app-0.17.0\Linger.exe.
	targetAppDir := filepath.Join(installDir, "app-0.17.0")
	gotVersionedExe, err := os.ReadFile(filepath.Join(targetAppDir, "Linger.exe"))
	if err != nil || string(gotVersionedExe) != "new-electron-0.17.0" {
		t.Fatalf("expected versioned Electron exe, got %q (err=%v)", string(gotVersionedExe), err)
	}

	// Outer Linger.exe was swapped to the thin launcher.
	gotOuterExe, err := os.ReadFile(filepath.Join(installDir, "Linger.exe"))
	if err != nil || string(gotOuterExe) != "thin-launcher-0.17.0" {
		t.Fatalf("expected outer thin launcher, got %q (err=%v)", string(gotOuterExe), err)
	}

	// current.json atomically points to app-0.17.0.
	ptrBytes, err := os.ReadFile(filepath.Join(installDir, CurrentPointerFileName))
	if err != nil {
		t.Fatalf("read current.json: %v", err)
	}
	ptr, err := ParseCurrentPointer(ptrBytes)
	if err != nil || ptr.Version != "0.17.0" || ptr.Dir != "app-0.17.0" {
		t.Fatalf("unexpected current.json: %+v (err=%v)", ptr, err)
	}

	// Legacy uninstaller & compatibility markers preserved.
	gotUninstaller, err := os.ReadFile(filepath.Join(installDir, UninstallerFileName))
	if err != nil || string(gotUninstaller) != "nsis-uninstaller" {
		t.Fatalf("uninstaller not preserved: %q (err=%v)", string(gotUninstaller), err)
	}
	if _, err := os.Stat(filepath.Join(installDir, StopMarkerRelPath)); err != nil {
		t.Fatalf("stop marker missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(append([]string{installDir}, LegacyInstallerScriptRelParts...)...)); err != nil {
		t.Fatalf("compat installer stub missing: %v", err)
	}

	// Unlocked legacy flat DLLs were swept best-effort.
	if _, err := os.Lstat(filepath.Join(installDir, "ffmpeg.dll")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected legacy ffmpeg.dll to be swept, err=%v", err)
	}

	// Empty wrapper, retained archive, and stale failure receipt cleared.
	if _, err := os.Lstat(wrapperDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected wrapper dir %s to be removed, err=%v", wrapperDir, err)
	}
	if _, err := os.Lstat(archivePath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected signed archive %s to be removed on success, err=%v", archivePath, err)
	}
	if _, err := os.Lstat(resultPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected stale failure receipt cleared, err=%v", err)
	}

	if got := readTestRegistryVersion(t, regKey); got != "0.17.0" {
		t.Fatalf("DisplayVersion = %q, want 0.17.0", got)
	}
	if len(relaunched) != 1 || relaunched[0] != filepath.Join(targetAppDir, "Linger.exe") {
		t.Fatalf("relaunched = %v, want [%s]", relaunched, filepath.Join(targetAppDir, "Linger.exe"))
	}
	logBytes, err := os.ReadFile(logPath)
	if err != nil || !strings.Contains(string(logBytes), "apply completed version=0.17.0 dir=app-0.17.0") {
		t.Fatalf("expected diagnostic log in %s, got %q (err=%v)", logPath, string(logBytes), err)
	}
}

func TestApplySucceedsImmediatelyWhileLegacyFileInsideInstallDirIsLocked(t *testing.T) {
	_, installDir, _, stagedDir := setupDirs(t, true)
	// Hold an open handle inside legacy resources\cli (simulating Chrome/Edge
	// Native Messaging host or AV scanner locking a file inside installDir).
	lockedFile := filepath.Join(installDir, "resources", "cli", "linger-computer.exe")
	if err := os.WriteFile(lockedFile, []byte("locked-host"), 0o644); err != nil {
		t.Fatal(err)
	}
	held, err := os.Open(lockedFile)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()

	var relaunched []string
	deps := defaultApplyDeps()
	deps.relaunchFn = func(exePath, _ string) error {
		relaunched = append(relaunched, exePath)
		return nil
	}

	err = apply(context.Background(), Request{
		InstallDir:   installDir,
		StagedDir:    stagedDir,
		Version:      "0.17.0",
		SkipRegistry: true,
	}, deps)
	if err != nil {
		t.Fatalf("versioned apply must succeed even while legacy file inside installDir is locked: %v", err)
	}
	if _, err := os.Stat(filepath.Join(installDir, "app-0.17.0", "Linger.exe")); err != nil {
		t.Fatalf("new versioned exe missing: %v", err)
	}
	if len(relaunched) != 1 || relaunched[0] != filepath.Join(installDir, "app-0.17.0", "Linger.exe") {
		t.Fatalf("expected direct launch of new versioned exe, got %v", relaunched)
	}
}

func TestApplyDefersOuterLauncherSwapWhenLegacyExeLocked(t *testing.T) {
	_, installDir, _, stagedDir := setupDirs(t, true)
	var relaunched []string
	deps := defaultApplyDeps()
	deps.launcherSwapTimeout = 60 * time.Millisecond
	deps.retryInterval = 20 * time.Millisecond
	deps.relaunchFn = func(exePath, _ string) error {
		relaunched = append(relaunched, exePath)
		return nil
	}
	deps.renameFn = func(from, to string) error {
		if strings.EqualFold(from, filepath.Join(installDir, "Linger.exe")) {
			return windows.ERROR_SHARING_VIOLATION
		}
		return os.Rename(from, to)
	}

	err := apply(context.Background(), Request{
		InstallDir:   installDir,
		StagedDir:    stagedDir,
		Version:      "0.17.0",
		SkipRegistry: true,
	}, deps)
	if err != nil {
		t.Fatalf("apply should succeed and defer outer launcher swap when old Linger.exe is locked, got: %v", err)
	}
	pendingBytes, err := os.ReadFile(filepath.Join(installDir, PendingLauncherSwapFileName))
	if err != nil {
		t.Fatalf("expected %s to be written, err=%v", PendingLauncherSwapFileName, err)
	}
	var swap PendingLauncherSwap
	if err := json.Unmarshal(pendingBytes, &swap); err != nil {
		t.Fatalf("parse pending swap: %v", err)
	}
	if swap.Schema != PendingLauncherSwapSchema || swap.Version != "0.17.0" || swap.SHA256 == "" {
		t.Fatalf("unexpected pending swap payload: %+v", swap)
	}
	// Legacy flat runtime files MUST stay intact while outer Linger.exe is
	// still the flat Electron binary so a subsequent launch does not crash
	// with STATUS_DLL_NOT_FOUND before startup GC completes the swap.
	if _, statErr := os.Stat(filepath.Join(installDir, "ffmpeg.dll")); statErr != nil {
		t.Fatalf("expected legacy ffmpeg.dll to stay intact while pending-launcher-swap.json is deferred, err=%v", statErr)
	}
	if _, statErr := os.Stat(filepath.Join(installDir, "resources", "cli")); statErr != nil {
		t.Fatalf("expected legacy resources/cli to stay intact while pending-launcher-swap.json is deferred, err=%v", statErr)
	}
	if len(relaunched) != 1 || relaunched[0] != filepath.Join(installDir, "app-0.17.0", "Linger.exe") {
		t.Fatalf("expected direct launch of new versioned exe, got %v", relaunched)
	}
}

func TestApplySkipsLegacyFlatSweepWhenSourceLauncherUnavailable(t *testing.T) {
	_, installDir, _, stagedDir := setupDirs(t, true)
	expectedTargetDir := filepath.Join(installDir, "app-0.17.0")
	var relaunched []string
	deps := defaultApplyDeps()
	deps.relaunchFn = func(exePath, _ string) error {
		relaunched = append(relaunched, exePath)
		return nil
	}
	deps.renameFn = func(from, to string) error {
		if err := os.Rename(from, to); err != nil {
			return err
		}
		// Simulate an antivirus scan lock / quarantine making the promoted
		// source thin launcher unreadable right before syncOuterLauncher runs,
		// so syncOuterLauncher returns zero launcherSyncResult{} without
		// writing pending-launcher-swap.json.
		if strings.EqualFold(to, expectedTargetDir) {
			sourceLauncher := filepath.Join(append([]string{to}, LauncherRelParts...)...)
			_ = os.Remove(sourceLauncher)
		}
		return nil
	}

	err := apply(context.Background(), Request{
		InstallDir:   installDir,
		StagedDir:    stagedDir,
		Version:      "0.17.0",
		SkipRegistry: true,
	}, deps)
	if err != nil {
		t.Fatalf("apply should complete when source thin launcher fails post-promotion, got: %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(installDir, PendingLauncherSwapFileName)); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("expected no pending-launcher-swap.json when sourceLauncher verification failed, statErr=%v", statErr)
	}
	outerBytes, readErr := os.ReadFile(filepath.Join(installDir, "Linger.exe"))
	if readErr != nil || string(outerBytes) != "old-flat-linger" {
		t.Fatalf("expected legacy flat outer Linger.exe to remain untouched, got %q (err=%v)", string(outerBytes), readErr)
	}
	// Because outerConfirmed is false, cleanupAfterApply MUST skip sweeping
	// legacy flat runtime files so outer flat Linger.exe remains runnable.
	if _, statErr := os.Stat(filepath.Join(installDir, "ffmpeg.dll")); statErr != nil {
		t.Fatalf("expected legacy ffmpeg.dll to stay intact when outer thin launcher is unconfirmed, err=%v", statErr)
	}
	if _, statErr := os.Stat(filepath.Join(installDir, "resources", "cli")); statErr != nil {
		t.Fatalf("expected legacy resources/cli to stay intact when outer thin launcher is unconfirmed, err=%v", statErr)
	}
	if len(relaunched) != 1 || relaunched[0] != filepath.Join(expectedTargetDir, "Linger.exe") {
		t.Fatalf("expected direct launch of new versioned exe, got %v", relaunched)
	}
}

func TestApplyWritesStructuredFailureReceiptAndPreservesStagedOnPromoteError(t *testing.T) {
	_, installDir, _, stagedDir := setupDirs(t, true)
	downloadsDir := t.TempDir()
	resultPath := filepath.Join(downloadsDir, ApplyResultFileName)
	archivePath := filepath.Join(downloadsDir, "Linger-0.17.0-windows-x64.zip")
	if err := os.WriteFile(archivePath, []byte("signed-zip-bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(t.TempDir(), "update-apply-0.17.0.log")
	var relaunched []string

	deps := defaultApplyDeps()
	deps.promoteTimeout = 80 * time.Millisecond
	deps.retryInterval = 20 * time.Millisecond
	deps.relaunchFn = func(exePath, _ string) error {
		relaunched = append(relaunched, exePath)
		return nil
	}
	deps.findLockingProcessesFn = func(_ []string) ([]LockingProcess, error) {
		return []LockingProcess{{PID: 4242, AppName: "Google Chrome"}}, nil
	}
	deps.renameFn = func(from, to string) error {
		return &os.PathError{Op: "rename", Path: from, Err: windows.ERROR_SHARING_VIOLATION}
	}

	archiveHash := strings.Repeat("a", 64)
	treeHash, err := ComputeStagedTreeSHA256(stagedDir, verifyStagedEntryNoReparse)
	if err != nil {
		t.Fatalf("ComputeStagedTreeSHA256 failed: %v", err)
	}
	err = apply(context.Background(), Request{
		InstallDir:       installDir,
		StagedDir:        stagedDir,
		Version:          "0.17.0",
		SkipRegistry:     true,
		LogPath:          logPath,
		ResultPath:       resultPath,
		ArchivePath:      archivePath,
		StagedSHA256:     strings.ToUpper(archiveHash),
		StagedTreeSHA256: strings.ToUpper(treeHash),
	}, deps)
	if err == nil {
		t.Fatal("expected promote error")
	}

	// Staged dir and signed archive must remain intact for 0-byte retry.
	if _, statErr := os.Stat(filepath.Join(stagedDir, "Linger.exe")); statErr != nil {
		t.Fatalf("stagedDir must be preserved on failure: %v", statErr)
	}
	if _, statErr := os.Stat(archivePath); statErr != nil {
		t.Fatalf("archivePath must be preserved on failure: %v", statErr)
	}
	// Structured failure receipt must record locking process, errorCode, archivePath, and staged digests verbatim.
	rawReceipt, readErr := os.ReadFile(resultPath)
	if readErr != nil {
		t.Fatalf("read failure receipt: %v", readErr)
	}
	var receipt ApplyResult
	if err := json.Unmarshal(rawReceipt, &receipt); err != nil {
		t.Fatalf("unmarshal failure receipt: %v", err)
	}
	if receipt.Schema != ApplyResultSchema || receipt.Version != "0.17.0" || receipt.Stage != "promote_staged" || receipt.ErrorCode != "locked" {
		t.Fatalf("unexpected receipt: %+v", receipt)
	}
	if !strings.EqualFold(receipt.ArchivePath, archivePath) {
		t.Fatalf("expected ArchivePath %q, got %q", archivePath, receipt.ArchivePath)
	}
	if receipt.StagedSHA256 != archiveHash || receipt.StagedTreeSHA256 != treeHash {
		t.Fatalf("expected staged digests (%s, %s), got (%s, %s)", archiveHash, treeHash, receipt.StagedSHA256, receipt.StagedTreeSHA256)
	}
	if len(receipt.LockingProcesses) != 1 || receipt.LockingProcesses[0].AppName != "Google Chrome" {
		t.Fatalf("expected Google Chrome in lockingProcesses, got %+v", receipt.LockingProcesses)
	}
	if len(relaunched) != 1 || relaunched[0] != filepath.Join(installDir, "Linger.exe") {
		t.Fatalf("expected relaunch of existing app, got %v", relaunched)
	}
}

func TestApplyPointerWriteFailureAndRollbackFailureWritesPromotedReceiptAndRetriesInPlace(t *testing.T) {
	_, installDir, _, stagedDir := setupDirs(t, true)
	resultPath := filepath.Join(t.TempDir(), ApplyResultFileName)
	logPath := filepath.Join(t.TempDir(), "update-apply-0.17.0.log")
	archiveHash := strings.Repeat("a", 64)
	treeHash, err := ComputeStagedTreeSHA256(stagedDir, verifyStagedEntryNoReparse)
	if err != nil {
		t.Fatalf("ComputeStagedTreeSHA256 failed: %v", err)
	}
	expectedPromotedDir := filepath.Join(installDir, "app-0.17.0")
	var relaunched []string

	deps := defaultApplyDeps()
	deps.rollbackTimeout = 60 * time.Millisecond
	deps.retryInterval = 20 * time.Millisecond
	deps.relaunchFn = func(exePath, _ string) error {
		relaunched = append(relaunched, exePath)
		return nil
	}
	deps.findLockingProcessesFn = func(_ []string) ([]LockingProcess, error) {
		return []LockingProcess{{PID: 5150, AppName: "Windows Defender"}}, nil
	}
	deps.atomicWriteFn = func(targetPath string, data []byte) error {
		if strings.EqualFold(filepath.Base(targetPath), CurrentPointerFileName) {
			return &os.PathError{Op: "replace", Path: targetPath, Err: windows.ERROR_SHARING_VIOLATION}
		}
		return atomicWriteFileWindows(targetPath, data)
	}
	deps.renameFn = func(from, to string) error {
		// Allow initial promotion (stagedDir -> app-0.17.0), then fail rollback
		// (app-0.17.0 -> stagedDir) as if Defender locked the promoted directory.
		if strings.EqualFold(from, expectedPromotedDir) && strings.EqualFold(to, stagedDir) {
			return &os.PathError{Op: "rename", Path: from, Err: windows.ERROR_SHARING_VIOLATION}
		}
		return os.Rename(from, to)
	}

	err = apply(context.Background(), Request{
		InstallDir:       installDir,
		StagedDir:        stagedDir,
		Version:          "0.17.0",
		SkipRegistry:     true,
		LogPath:          logPath,
		ResultPath:       resultPath,
		StagedSHA256:     archiveHash,
		StagedTreeSHA256: treeHash,
	}, deps)
	if err == nil {
		t.Fatal("expected write_pointer error")
	}

	// Original stagedDir was promoted and rollback failed, so payload survives at app-0.17.0.
	if _, statErr := os.Stat(stagedDir); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("expected original stagedDir to have moved, statErr=%v", statErr)
	}
	if _, statErr := os.Stat(filepath.Join(expectedPromotedDir, "Linger.exe")); statErr != nil {
		t.Fatalf("expected promoted app-0.17.0 to survive rollback failure: %v", statErr)
	}
	if len(relaunched) != 1 || relaunched[0] != filepath.Join(installDir, "Linger.exe") {
		t.Fatalf("expected relaunch of existing app after pointer failure, got %v", relaunched)
	}

	// Receipt must record actual surviving path (app-0.17.0) and rollbackFailed=true.
	rawReceipt, readErr := os.ReadFile(resultPath)
	if readErr != nil {
		t.Fatalf("read failure receipt: %v", readErr)
	}
	var receipt ApplyResult
	if err := json.Unmarshal(rawReceipt, &receipt); err != nil {
		t.Fatalf("unmarshal failure receipt: %v", err)
	}
	if receipt.Stage != "write_pointer" || !receipt.RollbackFailed || receipt.RollbackError == "" {
		t.Fatalf("expected write_pointer rollbackFailed receipt, got %+v", receipt)
	}
	if !strings.EqualFold(receipt.StagedDir, expectedPromotedDir) {
		t.Fatalf("receipt.StagedDir = %q, want %q", receipt.StagedDir, expectedPromotedDir)
	}
	if receipt.StagedSHA256 != archiveHash || receipt.StagedTreeSHA256 != treeHash {
		t.Fatalf("expected digests (%s, %s), got (%s, %s)", archiveHash, treeHash, receipt.StagedSHA256, receipt.StagedTreeSHA256)
	}

	// Passing an already-promoted app-* directory inside installDir as stagedDir
	// is rejected; retries always extract a fresh sibling .Linger-update-* stage
	// which ChooseTargetAppDir promotes to a disambiguated app-0.17.0-<ts> dir.
	if err := apply(context.Background(), Request{
		InstallDir:   installDir,
		StagedDir:    receipt.StagedDir,
		Version:      "0.17.0",
		SkipRegistry: true,
	}, defaultApplyDeps()); err == nil {
		t.Fatal("expected stagedDir inside installDir to be rejected")
	}

	// Freshly re-extracted sibling stage retries cleanly into a collision-safe
	// app-0.17.0-<ts> directory, writes current.json, and clears the receipt.
	if err := os.MkdirAll(filepath.Join(stagedDir, "resources", "launcher"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stagedDir, "Linger.exe"), []byte("new-electron-exe"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stagedDir, "resources", "launcher", "Linger.exe"), []byte("thin-launcher-exe"), 0o755); err != nil {
		t.Fatal(err)
	}
	freshTreeHash, hashErr := ComputeStagedTreeSHA256(stagedDir, verifyStagedEntryNoReparse)
	if hashErr != nil {
		t.Fatal(hashErr)
	}
	var retryRelaunched []string
	retryDeps := defaultApplyDeps()
	retryDeps.relaunchFn = func(exePath, _ string) error {
		retryRelaunched = append(retryRelaunched, exePath)
		return nil
	}
	if err := apply(context.Background(), Request{
		InstallDir:       installDir,
		StagedDir:        stagedDir,
		Version:          "0.17.0",
		SkipRegistry:     true,
		LogPath:          logPath,
		ResultPath:       resultPath,
		StagedSHA256:     archiveHash,
		StagedTreeSHA256: freshTreeHash,
	}, retryDeps); err != nil {
		t.Fatalf("fresh sibling retry after rollback failure failed: %v", err)
	}

	ptrBytes, err := os.ReadFile(filepath.Join(installDir, CurrentPointerFileName))
	if err != nil {
		t.Fatalf("read current.json after retry: %v", err)
	}
	ptr, err := ParseCurrentPointer(ptrBytes)
	if err != nil || ptr.Version != "0.17.0" || (ptr.Dir != "app-0.17.0" && !strings.HasPrefix(ptr.Dir, "app-0.17.0-")) {
		t.Fatalf("unexpected current.json after retry: %+v (err=%v)", ptr, err)
	}
	if _, statErr := os.Stat(resultPath); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("expected failure receipt to be cleared on successful retry, statErr=%v", statErr)
	}
	if len(retryRelaunched) != 1 || !strings.EqualFold(retryRelaunched[0], filepath.Join(installDir, ptr.Dir, "Linger.exe")) {
		t.Fatalf("expected relaunch of promoted 0.17.0 exe, got %v", retryRelaunched)
	}
}

func TestApplyPointerWriteFailureWithSuccessfulRollbackKeepsStagedDir(t *testing.T) {
	_, installDir, _, stagedDir := setupDirs(t, true)
	resultPath := filepath.Join(t.TempDir(), ApplyResultFileName)

	deps := defaultApplyDeps()
	deps.relaunchFn = func(_, _ string) error { return nil }
	deps.atomicWriteFn = func(targetPath string, data []byte) error {
		if strings.EqualFold(filepath.Base(targetPath), CurrentPointerFileName) {
			return &os.PathError{Op: "replace", Path: targetPath, Err: windows.ERROR_SHARING_VIOLATION}
		}
		return atomicWriteFileWindows(targetPath, data)
	}

	err := apply(context.Background(), Request{
		InstallDir:   installDir,
		StagedDir:    stagedDir,
		Version:      "0.17.0",
		SkipRegistry: true,
		ResultPath:   resultPath,
	}, deps)
	if err == nil {
		t.Fatal("expected write_pointer error")
	}

	if _, statErr := os.Stat(filepath.Join(stagedDir, "Linger.exe")); statErr != nil {
		t.Fatalf("expected stagedDir to be restored by rollback: %v", statErr)
	}
	rawReceipt, err := os.ReadFile(resultPath)
	if err != nil {
		t.Fatalf("read receipt: %v", err)
	}
	var receipt ApplyResult
	if err := json.Unmarshal(rawReceipt, &receipt); err != nil {
		t.Fatalf("unmarshal receipt: %v", err)
	}
	if receipt.RollbackFailed || receipt.RollbackError != "" {
		t.Fatalf("expected rollbackFailed=false when rollback succeeds, got %+v", receipt)
	}
	if !strings.EqualFold(receipt.StagedDir, stagedDir) {
		t.Fatalf("receipt.StagedDir = %q, want %q", receipt.StagedDir, stagedDir)
	}
}

func TestApplyRejectsTamperedStagedTreeBeforePromotion(t *testing.T) {
	_, installDir, _, stagedDir := setupDirs(t, true)
	resultPath := filepath.Join(t.TempDir(), ApplyResultFileName)
	archiveHash := strings.Repeat("a", 64)
	expectedTreeHash, err := ComputeStagedTreeSHA256(stagedDir, verifyStagedEntryNoReparse)
	if err != nil {
		t.Fatalf("ComputeStagedTreeSHA256 failed: %v", err)
	}
	// Tamper with staged Linger.exe after preflight digest was captured.
	if err := os.WriteFile(filepath.Join(stagedDir, "Linger.exe"), []byte("tampered-binary"), 0o755); err != nil {
		t.Fatal(err)
	}

	var relaunched []string
	deps := defaultApplyDeps()
	deps.relaunchFn = func(exePath, _ string) error {
		relaunched = append(relaunched, exePath)
		return nil
	}

	err = apply(context.Background(), Request{
		InstallDir:       installDir,
		StagedDir:        stagedDir,
		Version:          "0.17.0",
		SkipRegistry:     true,
		ResultPath:       resultPath,
		StagedSHA256:     archiveHash,
		StagedTreeSHA256: expectedTreeHash,
	}, deps)
	if err == nil {
		t.Fatal("expected staged tree integrity mismatch error")
	}
	if _, statErr := os.Stat(filepath.Join(installDir, "app-0.17.0")); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("tampered staged directory must not be promoted, statErr=%v", statErr)
	}
	rawReceipt, err := os.ReadFile(resultPath)
	if err != nil {
		t.Fatalf("read failure receipt: %v", err)
	}
	var receipt ApplyResult
	if err := json.Unmarshal(rawReceipt, &receipt); err != nil {
		t.Fatalf("unmarshal failure receipt: %v", err)
	}
	if receipt.Stage != "verify_staged" || receipt.StagedDir != "" {
		t.Fatalf("expected verify_staged receipt with empty StagedDir, got %+v", receipt)
	}
	if len(relaunched) != 1 || !strings.EqualFold(relaunched[0], filepath.Join(installDir, "Linger.exe")) {
		t.Fatalf("expected relaunch of existing app after integrity mismatch, got %v", relaunched)
	}
}

func TestApplyWritesReceiptAndRestoresPreviousPointerOnRelaunchFailure(t *testing.T) {
	_, installDir, _, stagedDir := setupDirs(t, true)
	resultPath := filepath.Join(t.TempDir(), ApplyResultFileName)
	archiveHash := strings.Repeat("a", 64)
	treeHash, err := ComputeStagedTreeSHA256(stagedDir, verifyStagedEntryNoReparse)
	if err != nil {
		t.Fatalf("ComputeStagedTreeSHA256 failed: %v", err)
	}

	// Seed an active previous versioned installation pointer (app-0.16.7).
	prevAppDir := filepath.Join(installDir, "app-0.16.7")
	if err := os.MkdirAll(prevAppDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(prevAppDir, "Linger.exe"), []byte("prev-electron"), 0o755); err != nil {
		t.Fatal(err)
	}
	prevPtrBytes, err := MarshalCurrentPointer("0.16.7", "app-0.16.7")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(installDir, CurrentPointerFileName), prevPtrBytes, 0o644); err != nil {
		t.Fatal(err)
	}

	expectedNewExe := filepath.Join(installDir, "app-0.17.0", "Linger.exe")
	outerLauncher := filepath.Join(installDir, "Linger.exe")
	var relaunched []string
	deps := defaultApplyDeps()
	deps.findLockingProcessesFn = func(_ []string) ([]LockingProcess, error) {
		return []LockingProcess{{PID: 7001, AppName: "Windows Defender"}}, nil
	}
	deps.relaunchFn = func(exePath, _ string) error {
		relaunched = append(relaunched, exePath)
		if strings.EqualFold(exePath, expectedNewExe) {
			return &os.PathError{Op: "start", Path: exePath, Err: windows.ERROR_ACCESS_DENIED}
		}
		return nil
	}

	err = apply(context.Background(), Request{
		InstallDir:       installDir,
		StagedDir:        stagedDir,
		Version:          "0.17.0",
		SkipRegistry:     true,
		ResultPath:       resultPath,
		StagedSHA256:     archiveHash,
		StagedTreeSHA256: treeHash,
	}, deps)
	if err == nil {
		t.Fatal("expected relaunch error")
	}

	// Previous current.json must be restored so the outer launcher boots 0.16.7.
	gotPtrBytes, err := os.ReadFile(filepath.Join(installDir, CurrentPointerFileName))
	if err != nil {
		t.Fatalf("read restored current.json: %v", err)
	}
	gotPtr, err := ParseCurrentPointer(gotPtrBytes)
	if err != nil || gotPtr.Version != "0.16.7" || gotPtr.Dir != "app-0.16.7" {
		t.Fatalf("expected restored current.json -> app-0.16.7, got %+v (err=%v)", gotPtr, err)
	}

	// Recovery receipt must be written for relaunch_new pointing at app-0.17.0.
	rawReceipt, err := os.ReadFile(resultPath)
	if err != nil {
		t.Fatalf("read relaunch failure receipt: %v", err)
	}
	var receipt ApplyResult
	if err := json.Unmarshal(rawReceipt, &receipt); err != nil {
		t.Fatalf("unmarshal relaunch failure receipt: %v", err)
	}
	if receipt.Stage != "relaunch_new" || !receipt.RollbackFailed {
		t.Fatalf("expected relaunch_new receipt with rollbackFailed=true, got %+v", receipt)
	}
	if !strings.EqualFold(receipt.StagedDir, filepath.Join(installDir, "app-0.17.0")) {
		t.Fatalf("receipt.StagedDir = %q, want app-0.17.0", receipt.StagedDir)
	}
	if len(relaunched) != 2 || !strings.EqualFold(relaunched[0], expectedNewExe) || !strings.EqualFold(relaunched[1], outerLauncher) {
		t.Fatalf("expected relaunch attempt of new exe then fallback outer launcher, got %v", relaunched)
	}
}

func TestApplyFirstHopRelaunchFailureRestoresFlatExeRemovesPointerAndPreservesArchive(t *testing.T) {
	_, installDir, _, stagedDir := setupDirs(t, true)
	regKey := createTestRegistryKey(t, strPtr(installDir), "0.16.0")
	downloadsDir := t.TempDir()
	resultPath := filepath.Join(downloadsDir, ApplyResultFileName)
	archivePath := filepath.Join(downloadsDir, "Linger-0.17.0-windows-x64.zip")
	if err := os.WriteFile(archivePath, []byte("signed-zip-bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	archiveHash := strings.Repeat("a", 64)
	treeHash, err := ComputeStagedTreeSHA256(stagedDir, verifyStagedEntryNoReparse)
	if err != nil {
		t.Fatalf("ComputeStagedTreeSHA256 failed: %v", err)
	}

	expectedNewExe := filepath.Join(installDir, "app-0.17.0", "Linger.exe")
	outerExe := filepath.Join(installDir, "Linger.exe")
	var relaunched []string
	var relaunchedOuterBytes []byte
	deps := defaultApplyDeps()
	deps.findLockingProcessesFn = func(_ []string) ([]LockingProcess, error) {
		return []LockingProcess{{PID: 7002, AppName: "Windows Defender"}}, nil
	}
	deps.relaunchFn = func(exePath, _ string) error {
		relaunched = append(relaunched, exePath)
		if strings.EqualFold(exePath, expectedNewExe) {
			return &os.PathError{Op: "start", Path: exePath, Err: windows.ERROR_ACCESS_DENIED}
		}
		// Capture the exact outer Linger.exe bytes on disk at fallback relaunch time.
		relaunchedOuterBytes, _ = os.ReadFile(exePath)
		return nil
	}

	err = apply(context.Background(), Request{
		InstallDir:       installDir,
		StagedDir:        stagedDir,
		Version:          "0.17.0",
		RegistryKey:      regKey,
		ResultPath:       resultPath,
		ArchivePath:      archivePath,
		StagedSHA256:     archiveHash,
		StagedTreeSHA256: treeHash,
	}, deps)
	if err == nil {
		t.Fatal("expected first-hop relaunch error")
	}

	// First-hop rollback must remove current.json, restore the flat Electron Linger.exe
	// BEFORE relaunching it, keep legacy flat runtime files (ffmpeg.dll) intact, keep
	// DisplayVersion at 0.16.0, and preserve archivePath for 0-byte authenticated retry.
	if _, statErr := os.Lstat(filepath.Join(installDir, CurrentPointerFileName)); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("expected first-hop current.json to be removed after relaunch failure, statErr=%v", statErr)
	}
	if string(relaunchedOuterBytes) != "old-flat-linger" {
		t.Fatalf("expected restored flat Linger.exe at fallback relaunch, got %q", string(relaunchedOuterBytes))
	}
	gotOuterExe, err := os.ReadFile(outerExe)
	if err != nil || string(gotOuterExe) != "old-flat-linger" {
		t.Fatalf("expected restored flat Linger.exe on disk, got %q (err=%v)", string(gotOuterExe), err)
	}
	if _, statErr := os.Stat(filepath.Join(installDir, "ffmpeg.dll")); statErr != nil {
		t.Fatalf("legacy flat ffmpeg.dll must remain intact after first-hop relaunch failure: %v", statErr)
	}
	if _, statErr := os.Stat(archivePath); statErr != nil {
		t.Fatalf("signed archive must remain intact after first-hop relaunch failure: %v", statErr)
	}
	if got := readTestRegistryVersion(t, regKey); got != "0.16.0" {
		t.Fatalf("DisplayVersion = %q, want 0.16.0 (must not advance on relaunch failure)", got)
	}

	rawReceipt, err := os.ReadFile(resultPath)
	if err != nil {
		t.Fatalf("read first-hop relaunch failure receipt: %v", err)
	}
	var receipt ApplyResult
	if err := json.Unmarshal(rawReceipt, &receipt); err != nil {
		t.Fatalf("unmarshal receipt: %v", err)
	}
	if receipt.Stage != "relaunch_new" || !receipt.RollbackFailed {
		t.Fatalf("expected relaunch_new receipt with rollbackFailed=true, got %+v", receipt)
	}
	if !strings.EqualFold(receipt.ArchivePath, archivePath) {
		t.Fatalf("receipt.ArchivePath = %q, want %q", receipt.ArchivePath, archivePath)
	}
	if !strings.EqualFold(receipt.StagedDir, filepath.Join(installDir, "app-0.17.0")) {
		t.Fatalf("receipt.StagedDir = %q, want app-0.17.0", receipt.StagedDir)
	}
	if len(relaunched) != 2 || !strings.EqualFold(relaunched[0], expectedNewExe) || !strings.EqualFold(relaunched[1], outerExe) {
		t.Fatalf("expected relaunch attempt of new exe then restored flat exe, got %v", relaunched)
	}
}

func TestApplyRelaunchFailureWithStaleOrCorruptPriorPointerSelectsVerifiedOlderDirOrSkipsThinLoop(t *testing.T) {
	t.Run("repairs corrupt prior current.json to verified older app-* directory", func(t *testing.T) {
		_, installDir, _, stagedDir := setupDirs(t, true)
		resultPath := filepath.Join(t.TempDir(), ApplyResultFileName)
		treeHash, err := ComputeStagedTreeSHA256(stagedDir, verifyStagedEntryNoReparse)
		if err != nil {
			t.Fatal(err)
		}
		// Seed a valid older app-0.16.7 directory alongside a corrupt current.json
		// (or one pointing to a removed app-0.15.0 directory).
		olderDir := filepath.Join(installDir, "app-0.16.7")
		if err := os.MkdirAll(olderDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(olderDir, "Linger.exe"), []byte("older-0.16.7"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(installDir, CurrentPointerFileName), []byte(`{"schema":1,"version":"0.15.0","dir":"app-0.15.0"}`), 0o644); err != nil {
			t.Fatal(err)
		}

		expectedNewExe := filepath.Join(installDir, "app-0.17.0", "Linger.exe")
		outerLauncher := filepath.Join(installDir, "Linger.exe")
		var relaunched []string
		deps := defaultApplyDeps()
		deps.relaunchFn = func(exePath, _ string) error {
			relaunched = append(relaunched, exePath)
			if strings.EqualFold(exePath, expectedNewExe) {
				return &os.PathError{Op: "start", Path: exePath, Err: windows.ERROR_ACCESS_DENIED}
			}
			return nil
		}

		if err := apply(context.Background(), Request{
			InstallDir:       installDir,
			StagedDir:        stagedDir,
			Version:          "0.17.0",
			SkipRegistry:     true,
			ResultPath:       resultPath,
			StagedTreeSHA256: treeHash,
		}, deps); err == nil {
			t.Fatal("expected relaunch error")
		}

		// current.json must be repaired to validated app-0.16.7, NOT restored to stale app-0.15.0.
		ptrBytes, err := os.ReadFile(filepath.Join(installDir, CurrentPointerFileName))
		if err != nil {
			t.Fatalf("read repaired current.json: %v", err)
		}
		ptr, err := ParseCurrentPointer(ptrBytes)
		if err != nil || ptr.Version != "0.16.7" || ptr.Dir != "app-0.16.7" {
			t.Fatalf("expected repaired current.json -> app-0.16.7, got %+v (err=%v)", ptr, err)
		}
		if len(relaunched) != 2 || !strings.EqualFold(relaunched[0], expectedNewExe) || !strings.EqualFold(relaunched[1], outerLauncher) {
			t.Fatalf("expected relaunch attempt of new exe then outer launcher, got %v", relaunched)
		}
	})

	t.Run("launches verified older app-* exe directly when pointer restore write fails", func(t *testing.T) {
		_, installDir, _, stagedDir := setupDirs(t, true)
		resultPath := filepath.Join(t.TempDir(), ApplyResultFileName)
		treeHash, err := ComputeStagedTreeSHA256(stagedDir, verifyStagedEntryNoReparse)
		if err != nil {
			t.Fatal(err)
		}
		olderDir := filepath.Join(installDir, "app-0.16.7")
		if err := os.MkdirAll(olderDir, 0o755); err != nil {
			t.Fatal(err)
		}
		olderExe := filepath.Join(olderDir, "Linger.exe")
		if err := os.WriteFile(olderExe, []byte("older-0.16.7"), 0o755); err != nil {
			t.Fatal(err)
		}
		prevPtrBytes, _ := MarshalCurrentPointer("0.16.7", "app-0.16.7")
		if err := os.WriteFile(filepath.Join(installDir, CurrentPointerFileName), prevPtrBytes, 0o644); err != nil {
			t.Fatal(err)
		}

		expectedNewExe := filepath.Join(installDir, "app-0.17.0", "Linger.exe")
		pointerWrites := 0
		var relaunched []string
		deps := defaultApplyDeps()
		deps.atomicWriteFn = func(targetPath string, data []byte) error {
			if strings.EqualFold(filepath.Base(targetPath), CurrentPointerFileName) {
				pointerWrites++
				if pointerWrites >= 2 {
					return &os.PathError{Op: "replace", Path: targetPath, Err: windows.ERROR_SHARING_VIOLATION}
				}
			}
			return atomicWriteFileWindows(targetPath, data)
		}
		deps.relaunchFn = func(exePath, _ string) error {
			relaunched = append(relaunched, exePath)
			if strings.EqualFold(exePath, expectedNewExe) {
				return &os.PathError{Op: "start", Path: exePath, Err: windows.ERROR_ACCESS_DENIED}
			}
			return nil
		}

		if err := apply(context.Background(), Request{
			InstallDir:       installDir,
			StagedDir:        stagedDir,
			Version:          "0.17.0",
			SkipRegistry:     true,
			ResultPath:       resultPath,
			StagedTreeSHA256: treeHash,
		}, deps); err == nil {
			t.Fatal("expected relaunch error")
		}
		if len(relaunched) != 2 || !strings.EqualFold(relaunched[0], expectedNewExe) || !strings.EqualFold(relaunched[1], olderExe) {
			t.Fatalf("expected direct fallback relaunch of %s when pointer restore fails, got %v", olderExe, relaunched)
		}
	})

	t.Run("does not invoke thin launcher into failed version when no older app-* directory exists", func(t *testing.T) {
		_, installDir, _, stagedDir := setupDirs(t, true)
		resultPath := filepath.Join(t.TempDir(), ApplyResultFileName)
		treeHash, err := ComputeStagedTreeSHA256(stagedDir, verifyStagedEntryNoReparse)
		if err != nil {
			t.Fatal(err)
		}
		// Outer Linger.exe is already the thin launcher and current.json points to a removed dir.
		if err := os.WriteFile(filepath.Join(installDir, "Linger.exe"), []byte("thin-launcher-0.17.0"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(installDir, CurrentPointerFileName), []byte(`{corrupt`), 0o644); err != nil {
			t.Fatal(err)
		}

		expectedNewExe := filepath.Join(installDir, "app-0.17.0", "Linger.exe")
		var relaunched []string
		deps := defaultApplyDeps()
		deps.relaunchFn = func(exePath, _ string) error {
			relaunched = append(relaunched, exePath)
			return &os.PathError{Op: "start", Path: exePath, Err: windows.ERROR_ACCESS_DENIED}
		}

		if err := apply(context.Background(), Request{
			InstallDir:       installDir,
			StagedDir:        stagedDir,
			Version:          "0.17.0",
			SkipRegistry:     true,
			ResultPath:       resultPath,
			StagedTreeSHA256: treeHash,
		}, deps); err == nil {
			t.Fatal("expected relaunch error")
		}
		if _, statErr := os.Lstat(filepath.Join(installDir, CurrentPointerFileName)); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("expected current.json removed when no valid older dir exists, statErr=%v", statErr)
		}
		if len(relaunched) != 1 || !strings.EqualFold(relaunched[0], expectedNewExe) {
			t.Fatalf("must not invoke thin launcher into failed version; got relaunches=%v", relaunched)
		}
	})
}

func TestApplyDirectSiblingLayoutAndSkipRegistry(t *testing.T) {
	_, installDir, _, stagedDir := setupDirs(t, false)
	err := Apply(context.Background(), Request{
		InstallDir:   installDir,
		StagedDir:    stagedDir,
		Version:      "0.17.0-rc.1",
		SkipRegistry: true,
		Relaunch:     boolPtr(false),
	})
	if err != nil {
		t.Fatalf("Apply direct sibling failed: %v", err)
	}
	gotExe, err := os.ReadFile(filepath.Join(installDir, "app-0.17.0-rc.1", "Linger.exe"))
	if err != nil || string(gotExe) != "new-electron-0.17.0" {
		t.Fatalf("expected versioned Linger.exe, got %q (err=%v)", string(gotExe), err)
	}
}

func TestWinUpdateHelperSleep(t *testing.T) {
	if os.Getenv("GO_WANT_WINUPDATE_SLEEP") != "1" {
		return
	}
	time.Sleep(400 * time.Millisecond)
	os.Exit(0)
}

func TestApplyWaitsForRealParentProcessExit(t *testing.T) {
	_, installDir, _, stagedDir := setupDirs(t, true)
	cmd := exec.Command(os.Args[0], "-test.run=^TestWinUpdateHelperSleep$")
	cmd.Env = append(os.Environ(), "GO_WANT_WINUPDATE_SLEEP=1")
	if err := cmd.Start(); err != nil {
		t.Fatalf("start helper child: %v", err)
	}
	var waitOnce sync.Once
	reap := func() {
		waitOnce.Do(func() {
			_ = cmd.Wait()
		})
	}
	defer reap()

	started := time.Now()
	err := Apply(context.Background(), Request{
		ParentPID:    cmd.Process.Pid,
		InstallDir:   installDir,
		StagedDir:    stagedDir,
		Version:      "0.17.0",
		SkipRegistry: true,
		Relaunch:     boolPtr(false),
	})
	elapsed := time.Since(started)
	reap()

	if err != nil {
		t.Fatalf("Apply with ParentPID failed: %v", err)
	}
	if elapsed < 250*time.Millisecond {
		t.Fatalf("expected Apply to wait for child process exit, returned in %s", elapsed)
	}
}

func TestApplyRegistryGuards(t *testing.T) {
	t.Run("updates DisplayVersion when InstallLocation has trailing backslash, mixed case, and quotes", func(t *testing.T) {
		_, installDir, _, stagedDir := setupDirs(t, true)
		formatted := fmt.Sprintf(` "%s\" `, strings.ToUpper(installDir))
		regKey := createTestRegistryKey(t, strPtr(formatted), "0.16.0")

		err := Apply(context.Background(), Request{
			InstallDir:  installDir,
			StagedDir:   stagedDir,
			Version:     "0.17.0",
			RegistryKey: regKey,
			Relaunch:    boolPtr(false),
		})
		if err != nil {
			t.Fatalf("Apply failed: %v", err)
		}
		if got := readTestRegistryVersion(t, regKey); got != "0.17.0" {
			t.Fatalf("DisplayVersion = %q, want 0.17.0", got)
		}
	})

	t.Run("does not overwrite DisplayVersion when InstallLocation mismatches", func(t *testing.T) {
		_, installDir, _, stagedDir := setupDirs(t, true)
		otherLocation := filepath.Join(t.TempDir(), "OtherInstall")
		regKey := createTestRegistryKey(t, strPtr(otherLocation), "0.16.0")

		err := Apply(context.Background(), Request{
			InstallDir:  installDir,
			StagedDir:   stagedDir,
			Version:     "0.17.0",
			RegistryKey: regKey,
			Relaunch:    boolPtr(false),
		})
		if err != nil {
			t.Fatalf("Apply failed: %v", err)
		}
		if got := readTestRegistryVersion(t, regKey); got != "0.16.0" {
			t.Fatalf("DisplayVersion was overwritten despite InstallLocation mismatch: got %q", got)
		}
	})
}

func TestApplySecurityRejections(t *testing.T) {
	_, installDir, wrapperDir, stagedDir := setupDirs(t, true)
	missingLauncherStage := filepath.Join(filepath.Dir(installDir), ".Linger-update-0.18.0", "Linger")
	if err := os.MkdirAll(missingLauncherStage, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(missingLauncherStage, "Linger.exe"), []byte("exe"), 0o755); err != nil {
		t.Fatal(err)
	}
	wrongVersionPromoted := filepath.Join(installDir, "app-0.16.0")
	if err := os.MkdirAll(filepath.Join(wrongVersionPromoted, "resources", "launcher"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wrongVersionPromoted, "Linger.exe"), []byte("exe"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wrongVersionPromoted, "resources", "launcher", "Linger.exe"), []byte("launcher"), 0o755); err != nil {
		t.Fatal(err)
	}
	nestedPromoted := filepath.Join(installDir, "nested", "app-0.17.0")
	if err := os.MkdirAll(filepath.Join(nestedPromoted, "resources", "launcher"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nestedPromoted, "Linger.exe"), []byte("exe"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nestedPromoted, "resources", "launcher", "Linger.exe"), []byte("launcher"), 0o755); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name string
		req  Request
	}{
		{
			name: "UNC installDir",
			req: Request{
				InstallDir: `\\server\share\Linger`,
				StagedDir:  `\\server\share\.Linger-update-0.17.0\Linger`,
				Version:    "0.17.0",
			},
		},
		{
			name: "relative path",
			req: Request{
				InstallDir: `Linger`,
				StagedDir:  `.Linger-update-0.17.0\Linger`,
				Version:    "0.17.0",
			},
		},
		{
			name: "missing bundled thin launcher",
			req: Request{
				InstallDir: installDir,
				StagedDir:  missingLauncherStage,
				Version:    "0.18.0",
			},
		},
		{
			name: "promoted dir inside installDir with mismatched version",
			req: Request{
				InstallDir: installDir,
				StagedDir:  wrongVersionPromoted,
				Version:    "0.17.0",
			},
		},
		{
			name: "nested app dir inside installDir",
			req: Request{
				InstallDir: installDir,
				StagedDir:  nestedPromoted,
				Version:    "0.17.0",
			},
		},
		{
			name: "resultPath inside installDir",
			req: Request{
				InstallDir: installDir,
				StagedDir:  stagedDir,
				Version:    "0.17.0",
				ResultPath: filepath.Join(installDir, ApplyResultFileName),
			},
		},
		{
			name: "resultPath inside wrapperDir",
			req: Request{
				InstallDir: installDir,
				StagedDir:  stagedDir,
				Version:    "0.17.0",
				ResultPath: filepath.Join(wrapperDir, ApplyResultFileName),
			},
		},
		{
			name: "archivePath inside installDir",
			req: Request{
				InstallDir:  installDir,
				StagedDir:   stagedDir,
				Version:     "0.17.0",
				ArchivePath: filepath.Join(installDir, "Linger-0.17.0.zip"),
			},
		},
		{
			name: "archivePath inside wrapperDir",
			req: Request{
				InstallDir:  installDir,
				StagedDir:   stagedDir,
				Version:     "0.17.0",
				ArchivePath: filepath.Join(wrapperDir, "Linger-0.17.0.zip"),
			},
		},
	}

	for _, tc := range cases {
		tc.req.SkipRegistry = true
		tc.req.Relaunch = boolPtr(false)
		if err := Apply(context.Background(), tc.req); err == nil {
			t.Errorf("%s: expected rejection, got nil", tc.name)
		}
	}
}

func TestApplyConfigFileRemovesFileAndRejectsUnknownFields(t *testing.T) {
	_, installDir, _, stagedDir := setupDirs(t, true)
	cfgDir := t.TempDir()
	t.Chdir(t.TempDir())

	badCfg := filepath.Join(cfgDir, "bad.json")
	if err := os.WriteFile(badCfg, []byte(`{"installDir":"C:\\x","unknownField":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := ApplyConfigFile(context.Background(), badCfg); err == nil {
		t.Fatal("expected ApplyConfigFile to reject unknown field")
	}
	if _, err := os.Lstat(badCfg); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected bad config file to be removed, err=%v", err)
	}

	goodCfg := filepath.Join(cfgDir, "good.json")
	payload, err := json.Marshal(Request{
		InstallDir:   installDir,
		StagedDir:    stagedDir,
		Version:      "0.17.0",
		SkipRegistry: true,
		Relaunch:     boolPtr(false),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(goodCfg, payload, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := ApplyConfigFile(context.Background(), goodCfg); err != nil {
		t.Fatalf("ApplyConfigFile failed: %v", err)
	}
	if _, err := os.Lstat(goodCfg); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected good config file to be removed, err=%v", err)
	}
	gotExe, err := os.ReadFile(filepath.Join(installDir, "app-0.17.0", "Linger.exe"))
	if err != nil || string(gotExe) != "new-electron-0.17.0" {
		t.Fatalf("expected versioned Linger.exe, got %q (err=%v)", string(gotExe), err)
	}
}
