//go:build windows

// Package winupdate promotes a pre-staged Windows Desktop installation into a
// versioned app-<version> directory, atomically advances current.json, syncs
// the outer thin launcher, and relaunches Linger without ever renaming
// installDir as a whole.
package winupdate

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const (
	// DefaultRegistryKey is the per-user uninstall registry key written by
	// apps/desktop/packaging/win/installer.nsi.
	DefaultRegistryKey = `Software\Microsoft\Windows\CurrentVersion\Uninstall\Linger`
	// UninstallerFileName is the NSIS uninstaller placed beside Linger.exe.
	UninstallerFileName = "Uninstall Linger.exe"
	// StopMarkerRelPath is the relative path of STOP_MARKER written by
	// apps/desktop/packaging/win/installer.nsi.
	StopMarkerRelPath = `resources\stops-services`

	stagedDirPrefix = ".linger-update-"
	oldDirPrefix    = ".Linger-old-"
	maxConfigBytes  = 1 << 20

	legacyInstallerStubContent = "// Forwarded by Linger thin launcher to the active app-<version> installer.\n"
)

var (
	versionPattern   = regexp.MustCompile(`^\d+\.\d+\.\d+(-[0-9A-Za-z][0-9A-Za-z.-]*)?$`)
	dirPrefixPattern = regexp.MustCompile(`^\.[A-Za-z0-9._-]{1,62}-$`)
)

// Request describes a pre-staged Windows Desktop update to apply after the
// running application exits.
type Request struct {
	ParentPID        int    `json:"parentPid,omitempty"`
	InstallDir       string `json:"installDir"`
	StagedDir        string `json:"stagedDir"`
	Version          string `json:"version"`
	RegistryKey      string `json:"registryKey,omitempty"`
	SkipRegistry     bool   `json:"skipRegistry,omitempty"`
	Relaunch         *bool  `json:"relaunch,omitempty"`
	LogPath          string `json:"logPath,omitempty"`
	ResultPath       string `json:"resultPath,omitempty"`
	ArchivePath      string `json:"archivePath,omitempty"`
	StagedSHA256     string `json:"stagedSha256,omitempty"`
	StagedTreeSHA256 string `json:"stagedTreeSha256,omitempty"`
	StagedDirPrefix  string `json:"stagedDirPrefix,omitempty"`
	OldDirPrefix     string `json:"oldDirPrefix,omitempty"`
}

type applyDeps struct {
	renameFn               func(oldpath, newpath string) error
	chdirFn                func(dir string) error
	relaunchFn             func(exePath, dir string) error
	findLockingProcessesFn func(paths []string) ([]LockingProcess, error)
	atomicWriteFn          func(targetPath string, data []byte) error
	nowFn                  func() time.Time
	parentWaitTimeout      time.Duration
	promoteTimeout         time.Duration
	launcherSwapTimeout    time.Duration
	rollbackTimeout        time.Duration
	retryInterval          time.Duration
	// workDir is this helper's cwd and the relaunched app's; it lies outside
	// installDir so neither the helper nor the relaunched app holds a directory
	// handle on installDir.
	workDir string
	// workDirErr is why the helper could not move into workDir.
	workDirErr error
}

func defaultApplyDeps() applyDeps {
	return applyDeps{
		renameFn:               os.Rename,
		chdirFn:                os.Chdir,
		relaunchFn:             launchDetached,
		findLockingProcessesFn: FindLockingProcesses,
		atomicWriteFn:          atomicWriteFileWindows,
		nowFn:                  time.Now,
		parentWaitTimeout:      15 * time.Second,
		promoteTimeout:         15 * time.Second,
		launcherSwapTimeout:    3 * time.Second,
		rollbackTimeout:        10 * time.Second,
		retryInterval:          200 * time.Millisecond,
	}
}

// ApplyConfigFile reads a JSON Request from configPath, deletes configPath
// best-effort, and applies the update.
func ApplyConfigFile(ctx context.Context, configPath string) error {
	return applyConfigFile(ctx, configPath, defaultApplyDeps())
}

func applyConfigFile(ctx context.Context, configPath string, deps applyDeps) error {
	cleanPath, err := validateLocalPath(configPath, "config path")
	if err != nil {
		return err
	}
	if err := verifyDirChainNoReparse(filepath.Dir(cleanPath)); err != nil {
		return fmt.Errorf("config directory unsafe: %w", err)
	}
	// Leave any inherited cwd inside installDir before promoting files or
	// launching the updated executable.
	deps.workDir = filepath.Dir(cleanPath)
	deps.workDirErr = deps.chdirFn(deps.workDir)
	data, err := readRegularFileNoReparse(cleanPath, maxConfigBytes)
	if err != nil {
		return fmt.Errorf("read update config: %w", err)
	}
	defer func() { _ = os.Remove(cleanPath) }()

	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var req Request
	if err := decoder.Decode(&req); err != nil {
		return fmt.Errorf("decode update config: %w", err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		return errors.New("update config must contain one JSON object")
	}
	return apply(ctx, req, deps)
}

// Apply waits for ParentPID to exit, promotes StagedDir into
// InstallDir\app-<version>, atomically writes current.json, syncs the outer
// thin launcher (deferring if locked during flat->versioned first hop),
// updates HKCU DisplayVersion, sweeps legacy flat files best-effort, and
// relaunches the new version.
func Apply(ctx context.Context, req Request) error {
	return apply(ctx, req, defaultApplyDeps())
}

func apply(ctx context.Context, req Request, deps applyDeps) error {
	validated, err := validateRequest(req)
	if err != nil {
		return err
	}
	logger := openApplyLogger(validated.logPath)
	defer logger.close()

	logger.printf("starting versioned apply version=%s installDir=%s stagedDir=%s parentPid=%d",
		validated.version, validated.installDir, validated.stagedDir, req.ParentPID)
	relaunchDir := deps.workDir
	if deps.workDirErr != nil {
		logger.printf("change working directory to %s failed: %v", deps.workDir, deps.workDirErr)
		relaunchDir = ""
	}

	writeFailureReceipt := func(stage string, applyErr error, lockers []LockingProcess, retainedDir string, rollbackErr error, rollbackFailed bool) {
		if validated.resultPath == "" {
			return
		}
		var rollbackErrMsg string
		if rollbackErr != nil {
			rollbackErrMsg = rollbackErr.Error()
		}
		receipt := ApplyResult{
			Schema:           ApplyResultSchema,
			Version:          validated.version,
			Stage:            stage,
			ErrorCode:        classifyApplyError(applyErr, lockers),
			Error:            applyErr.Error(),
			LockingProcesses: lockers,
			OccurredAt:       deps.nowFn().UTC().Format(time.RFC3339),
			LogPath:          validated.logPath,
			StagedDir:        retainedDir,
			ArchivePath:      validated.archivePath,
			StagedSHA256:     validated.stagedSHA256,
			StagedTreeSHA256: validated.stagedTreeSHA256,
			RollbackFailed:   rollbackFailed,
			RollbackError:    rollbackErrMsg,
		}
		data, marshalErr := MarshalApplyResult(receipt)
		if marshalErr != nil {
			logger.printf("marshal apply failure receipt failed: %v", marshalErr)
			return
		}
		if err := os.MkdirAll(filepath.Dir(validated.resultPath), 0o700); err != nil {
			logger.printf("prepare apply failure receipt dir failed: %v", err)
			return
		}
		if writeErr := deps.atomicWriteFn(validated.resultPath, data); writeErr != nil {
			logger.printf("write apply failure receipt %s failed: %v", validated.resultPath, writeErr)
			return
		}
		logger.printf("wrote apply failure receipt %s stage=%s code=%s stagedDir=%s rollbackFailed=%v", validated.resultPath, stage, receipt.ErrorCode, retainedDir, rollbackFailed)
	}

	relaunchExisting := func(reason string) {
		if !validated.relaunch {
			return
		}
		if relaunchErr := deps.relaunchFn(filepath.Join(validated.installDir, "Linger.exe"), relaunchDir); relaunchErr != nil {
			logger.printf("relaunch existing app after %s failed: %v", reason, relaunchErr)
		}
	}

	if err := waitForParentExit(ctx, req.ParentPID, deps.parentWaitTimeout, logger); err != nil {
		logger.printf("parent wait aborted: %v", err)
		writeFailureReceipt("wait_parent", err, nil, validated.stagedDir, nil, validated.alreadyPromoted)
		return err
	}

	// Re-verify the full staged directory tree digest inside the detached
	// helper right before promotion (or pointer advancement on already-promoted
	// retries) so any local tampering after Desktop's preflight is rejected.
	if validated.stagedTreeSHA256 != "" {
		actualTreeHash, hashErr := ComputeStagedTreeSHA256(validated.stagedDir, verifyStagedEntryNoReparse)
		if hashErr != nil {
			logger.printf("verify staged tree digest failed: %v", hashErr)
			writeFailureReceipt("verify_staged", hashErr, nil, "", nil, false)
			relaunchExisting("staged integrity check failure")
			return fmt.Errorf("verify staged update tree: %w", hashErr)
		}
		if actualTreeHash != validated.stagedTreeSHA256 {
			mismatchErr := fmt.Errorf("staged tree sha256 mismatch: expected %s, got %s", validated.stagedTreeSHA256, actualTreeHash)
			logger.printf("%v", mismatchErr)
			writeFailureReceipt("verify_staged", mismatchErr, nil, "", nil, false)
			relaunchExisting("staged integrity mismatch")
			return mismatchErr
		}
	}

	var targetDirName, targetAppDir string
	if validated.alreadyPromoted {
		targetDirName = filepath.Base(validated.stagedDir)
		targetAppDir = validated.stagedDir
		logger.printf("reusing previously promoted update directory %s", targetAppDir)
	} else {
		var allocErr error
		targetDirName, targetAppDir, allocErr = ChooseTargetAppDir(validated.installDir, validated.version, deps.nowFn())
		if allocErr != nil {
			logger.printf("choose target app directory failed: %v", allocErr)
			writeFailureReceipt("allocate_target", allocErr, nil, validated.stagedDir, nil, false)
			relaunchExisting("target directory allocation failure")
			return allocErr
		}

		// Same-volume atomic rename of stagedDir into installDir\app-<version>.
		// Because installDir itself is never renamed, open file handles inside
		// previous version folders or legacy flat resources cannot block promotion.
		if err := renameWithRetry(ctx, deps.renameFn, validated.stagedDir, targetAppDir, deps.promoteTimeout, deps.retryInterval); err != nil {
			logger.printf("promote stagedDir -> %s failed: %v", targetAppDir, err)
			lockers := probeAndLogLockingProcesses(logger, deps.findLockingProcessesFn, "promote_staged", collectLockProbeFiles(validated.stagedDir, defaultMaxLockProbeFiles))
			writeFailureReceipt("promote_staged", err, lockers, validated.stagedDir, nil, false)
			relaunchExisting("promote failure")
			return fmt.Errorf("promote staged update: %w", err)
		}
		logger.printf("promoted staged update into %s", targetAppDir)
	}

	handlePointerFailure := func(applyErr error, lockers []LockingProcess, reason string) {
		if validated.alreadyPromoted {
			writeFailureReceipt("write_pointer", applyErr, lockers, targetAppDir, nil, true)
			relaunchExisting(reason)
			return
		}
		rollbackErr := rollbackPromote(deps, targetAppDir, validated.stagedDir, logger)
		if rollbackErr != nil {
			rollbackLockers := probeAndLogLockingProcesses(logger, deps.findLockingProcessesFn, "rollback_promote", collectLockProbeFiles(targetAppDir, defaultMaxLockProbeFiles))
			if len(lockers) == 0 {
				lockers = rollbackLockers
			}
			writeFailureReceipt("write_pointer", applyErr, lockers, targetAppDir, rollbackErr, true)
		} else {
			writeFailureReceipt("write_pointer", applyErr, lockers, validated.stagedDir, nil, false)
		}
		relaunchExisting(reason)
	}

	pointerPath := filepath.Join(validated.installDir, CurrentPointerFileName)
	_, priorPointerStatErr := os.Lstat(pointerPath)
	hadPriorPointer := priorPointerStatErr == nil
	validateFallbackTarget := func(versionDir, exePath string) bool {
		if strings.EqualFold(filepath.Base(versionDir), targetDirName) {
			return false
		}
		if err := verifyDirNoReparse(versionDir); err != nil {
			return false
		}
		return verifyRegularFileNoReparse(exePath) == nil
	}
	prevVersionDir, prevVersion, prevResolveErr := ResolveActiveVersionDir(
		validated.installDir,
		func(p string) ([]byte, error) { return readRegularFileNoReparse(p, maxPointerBytes) },
		validateFallbackTarget,
	)
	pointerData, err := MarshalCurrentPointer(validated.version, targetDirName)
	if err != nil {
		logger.printf("marshal current pointer failed: %v", err)
		handlePointerFailure(err, nil, "pointer marshal failure")
		return err
	}
	if err := deps.atomicWriteFn(pointerPath, pointerData); err != nil {
		logger.printf("write current pointer %s failed: %v", pointerPath, err)
		lockers := probeAndLogLockingProcesses(logger, deps.findLockingProcessesFn, "write_pointer", []string{pointerPath})
		handlePointerFailure(err, lockers, "pointer write failure")
		return fmt.Errorf("write current version pointer: %w", err)
	}
	logger.printf("updated %s -> %s", CurrentPointerFileName, targetDirName)

	// Install or sync the outer thin launcher Linger.exe. If an external
	// process still holds the legacy flat Linger.exe during first-hop
	// migration, defer the swap cleanly to pending-launcher-swap.json instead
	// of rolling back the already-promoted version. Keep any displaced outer
	// executable intact until relaunch succeeds so relaunch failures can
	// restore the previous launcher (especially the flat Electron Linger.exe
	// on first-hop migration).
	launcherSync := syncOuterLauncher(ctx, validated.installDir, targetAppDir, targetDirName, validated.version, deps, logger)

	// Relaunch the newly promoted version directly so startup succeeds even if
	// the outer thin launcher swap was deferred. If launching the new binary
	// fails, restore a validated previous pointer and outer launcher, persist a
	// recovery receipt, and relaunch the verified previous app so the user is
	// never stranded or looped back into the failed executable.
	if validated.relaunch {
		exePath := filepath.Join(targetAppDir, "Linger.exe")
		if err := deps.relaunchFn(exePath, relaunchDir); err != nil {
			logger.printf("relaunch new app failed: %v", err)
			lockers := probeAndLogLockingProcesses(logger, deps.findLockingProcessesFn, "relaunch_new", []string{exePath})
			if launcherSync.wrotePendingSwap {
				_ = os.Remove(filepath.Join(validated.installDir, PendingLauncherSwapFileName))
			}
			outerRestored := true
			if launcherSync.displacedExe != "" {
				if restoreErr := restoreDisplacedOuterLauncher(ctx, validated.installDir, launcherSync.displacedExe, deps, logger); restoreErr != nil {
					outerRestored = false
				}
			}
			fallbackExe := ""
			if prevResolveErr == nil {
				prevDirName := filepath.Base(prevVersionDir)
				if prevPtrData, marshalErr := MarshalCurrentPointer(prevVersion, prevDirName); marshalErr != nil {
					logger.printf("marshal fallback %s for %s failed: %v", CurrentPointerFileName, prevDirName, marshalErr)
					fallbackExe = filepath.Join(prevVersionDir, "Linger.exe")
				} else if restoreErr := deps.atomicWriteFn(pointerPath, prevPtrData); restoreErr != nil {
					logger.printf("restore previous %s -> %s after relaunch failure failed: %v", CurrentPointerFileName, prevDirName, restoreErr)
					// current.json may still point at the failed version; launch
					// the verified previous version directly so the thin launcher
					// cannot select the failed executable.
					fallbackExe = filepath.Join(prevVersionDir, "Linger.exe")
				} else {
					logger.printf("restored validated %s -> %s after relaunch failure", CurrentPointerFileName, prevDirName)
					fallbackExe = filepath.Join(validated.installDir, "Linger.exe")
				}
			} else {
				// No valid prior versioned app-* directory exists (first-hop flat
				// install or stale/corrupt pointer with no older versioned dir).
				if removeErr := os.Remove(pointerPath); removeErr != nil && !isNotExist(removeErr) {
					logger.printf("remove %s after relaunch failure failed: %v", CurrentPointerFileName, removeErr)
				}
				if launcherSync.outerAlreadyThin || hadPriorPointer || !outerRestored {
					// Outer Linger.exe is a thin launcher (or flat restore failed)
					// and no older app-* directory exists; invoking it would fall
					// back to the highest SemVer directory (the exact failed exe).
					logger.printf("skipping fallback relaunch: no valid prior runnable installation exists")
				} else {
					fallbackExe = filepath.Join(validated.installDir, "Linger.exe")
				}
			}
			writeFailureReceipt("relaunch_new", err, lockers, targetAppDir, nil, true)
			if fallbackExe != "" {
				if relaunchErr := deps.relaunchFn(fallbackExe, relaunchDir); relaunchErr != nil {
					logger.printf("relaunch previous app %s after relaunch new app failure failed: %v", fallbackExe, relaunchErr)
				}
			}
			return fmt.Errorf("relaunch updated app: %w", err)
		}
		logger.printf("relaunched %s", exePath)
	}

	// Keep pre-versioned Uninstall Linger.exe working on first-hop migrated
	// installations before the user ever runs a newer setup.exe.
	ensureLegacyUninstallerCompat(validated.installDir, logger)

	// Best-effort HKCU DisplayVersion update once promotion and relaunch have
	// succeeded, when the existing uninstall key matches installDir.
	if !validated.skipRegistry {
		updateUninstallDisplayVersion(validated.registryKey, validated.installDir, validated.version, logger)
	}

	// Non-blocking cleanup now that promotion, pointer update, and relaunch
	// have succeeded.
	if launcherSync.displacedExe != "" {
		if err := os.Remove(launcherSync.displacedExe); err != nil && !isNotExist(err) {
			logger.printf("remove displaced legacy exe %s deferred to startup GC: %v", filepath.Base(launcherSync.displacedExe), err)
		}
	}
	sweepLegacyFlatFiles(validated.installDir, logger)
	if validated.wrapperDir != "" {
		if err := os.Remove(validated.wrapperDir); err != nil && !isNotExist(err) {
			logger.printf("cleanup wrapper %s skipped: %v", validated.wrapperDir, err)
		}
	}
	if validated.archivePath != "" {
		if err := os.Remove(validated.archivePath); err != nil && !isNotExist(err) {
			logger.printf("cleanup signed archive %s skipped: %v", validated.archivePath, err)
		}
	}
	if validated.resultPath != "" {
		if err := os.Remove(validated.resultPath); err != nil && !isNotExist(err) {
			logger.printf("clear previous failure receipt skipped: %v", err)
		}
	}
	logger.printf("apply completed version=%s dir=%s", validated.version, targetDirName)
	return nil
}

func verifyStagedEntryNoReparse(entryPath string, isDir bool) error {
	if isDir {
		return verifyDirNoReparse(entryPath)
	}
	return verifyRegularFileNoReparse(entryPath)
}

func rollbackPromote(deps applyDeps, targetAppDir, stagedDir string, logger *applyLogger) error {
	if err := renameWithRetry(context.Background(), deps.renameFn, targetAppDir, stagedDir, deps.rollbackTimeout, deps.retryInterval); err != nil {
		logger.printf("rollback %s -> %s failed: %v", targetAppDir, stagedDir, err)
		return err
	}
	logger.printf("rolled back %s -> %s", targetAppDir, stagedDir)
	return nil
}

func classifyApplyError(err error, lockers []LockingProcess) string {
	if errors.Is(err, windows.ERROR_DISK_FULL) || errors.Is(err, windows.ERROR_HANDLE_DISK_FULL) {
		return "disk_full"
	}
	if len(lockers) > 0 || errors.Is(err, windows.ERROR_SHARING_VIOLATION) || errors.Is(err, windows.ERROR_LOCK_VIOLATION) {
		return "locked"
	}
	if errors.Is(err, windows.ERROR_ACCESS_DENIED) {
		return "permission"
	}
	return "unknown"
}

func probeAndLogLockingProcesses(
	logger *applyLogger,
	findFn func(paths []string) ([]LockingProcess, error),
	stage string,
	paths []string,
) []LockingProcess {
	if findFn == nil || len(paths) == 0 {
		return nil
	}
	procs, err := findFn(paths)
	if err != nil {
		logger.printf("restart manager (%s) unavailable: %v", stage, err)
		return nil
	}
	logger.printf("restart manager (%s): %s", stage, FormatLockingProcesses(procs))
	return procs
}

type launcherSyncResult struct {
	displacedExe     string
	wrotePendingSwap bool
	outerAlreadyThin bool
}

func syncOuterLauncher(
	ctx context.Context,
	installDir, targetAppDir, targetDirName, version string,
	deps applyDeps,
	logger *applyLogger,
) launcherSyncResult {
	sourceLauncher := filepath.Join(append([]string{targetAppDir}, LauncherRelParts...)...)
	if err := verifyRegularFileNoReparse(sourceLauncher); err != nil {
		logger.printf("bundled thin launcher missing at %s: %v", sourceLauncher, err)
		return launcherSyncResult{}
	}
	sourceHash, err := FileSHA256Hex(sourceLauncher)
	if err != nil {
		logger.printf("hash bundled thin launcher failed: %v", err)
		return launcherSyncResult{}
	}
	destLauncher := filepath.Join(installDir, "Linger.exe")
	pendingPath := filepath.Join(installDir, PendingLauncherSwapFileName)

	if existingHash, err := FileSHA256Hex(destLauncher); err == nil && strings.EqualFold(existingHash, sourceHash) {
		_ = os.Remove(pendingPath)
		logger.printf("outer thin launcher already up to date (sha256=%s)", sourceHash[:12])
		return launcherSyncResult{outerAlreadyThin: true}
	}

	tempLauncher := filepath.Join(installDir, fmt.Sprintf(".Linger-launcher-new-%s.exe", randomHex(6)))
	if err := copyFileRegular(sourceLauncher, tempLauncher); err != nil {
		logger.printf("stage outer thin launcher failed: %v", err)
		writePendingLauncherSwap(deps, pendingPath, version, targetDirName, sourceHash, logger)
		return launcherSyncResult{wrotePendingSwap: true}
	}

	displaced := filepath.Join(installDir, fmt.Sprintf("%s%d", LegacyExePrefix, deps.nowFn().UnixMilli()))
	if err := renameWithRetry(ctx, deps.renameFn, destLauncher, displaced, deps.launcherSwapTimeout, deps.retryInterval); err != nil {
		if !isNotExist(err) {
			_ = os.Remove(tempLauncher)
			logger.printf("move previous outer Linger.exe aside failed (deferring): %v", err)
			probeAndLogLockingProcesses(logger, deps.findLockingProcessesFn, "launcher_swap", []string{destLauncher})
			writePendingLauncherSwap(deps, pendingPath, version, targetDirName, sourceHash, logger)
			return launcherSyncResult{wrotePendingSwap: true}
		}
		displaced = ""
	}

	if err := renameWithRetry(ctx, deps.renameFn, tempLauncher, destLauncher, deps.launcherSwapTimeout, deps.retryInterval); err != nil {
		_ = os.Remove(tempLauncher)
		if displaced != "" {
			if restoreErr := deps.renameFn(displaced, destLauncher); restoreErr != nil {
				logger.printf("restore displaced outer Linger.exe failed: %v", restoreErr)
			}
		}
		logger.printf("promote outer thin launcher failed (deferring): %v", err)
		writePendingLauncherSwap(deps, pendingPath, version, targetDirName, sourceHash, logger)
		return launcherSyncResult{wrotePendingSwap: true}
	}

	_ = os.Remove(pendingPath)
	logger.printf("synced outer thin launcher (sha256=%s)", sourceHash[:12])
	return launcherSyncResult{displacedExe: displaced}
}

func restoreDisplacedOuterLauncher(
	ctx context.Context,
	installDir, displacedLegacyExe string,
	deps applyDeps,
	logger *applyLogger,
) error {
	destLauncher := filepath.Join(installDir, "Linger.exe")
	aside := filepath.Join(installDir, fmt.Sprintf(".Linger-launcher-rollback-%s.exe", randomHex(6)))
	if err := renameWithRetry(ctx, deps.renameFn, destLauncher, aside, deps.launcherSwapTimeout, deps.retryInterval); err != nil && !isNotExist(err) {
		logger.printf("move thin launcher aside for first-hop rollback failed: %v", err)
		return err
	}
	if err := renameWithRetry(ctx, deps.renameFn, displacedLegacyExe, destLauncher, deps.launcherSwapTimeout, deps.retryInterval); err != nil {
		logger.printf("restore displaced flat Linger.exe failed: %v", err)
		_ = deps.renameFn(aside, destLauncher)
		return err
	}
	_ = os.Remove(aside)
	logger.printf("restored displaced flat Linger.exe after first-hop relaunch failure")
	return nil
}

func writePendingLauncherSwap(
	deps applyDeps,
	pendingPath, version, targetDirName, sha256Hex string,
	logger *applyLogger,
) {
	data, err := MarshalPendingLauncherSwap(PendingLauncherSwap{
		Schema:    PendingLauncherSwapSchema,
		Version:   version,
		SourceRel: filepath.Join(append([]string{targetDirName}, LauncherRelParts...)...),
		SHA256:    sha256Hex,
	})
	if err != nil {
		logger.printf("marshal pending launcher swap failed: %v", err)
		return
	}
	if err := deps.atomicWriteFn(pendingPath, data); err != nil {
		logger.printf("write %s failed: %v", PendingLauncherSwapFileName, err)
		return
	}
	logger.printf("recorded deferred outer launcher swap in %s", PendingLauncherSwapFileName)
}

func ensureLegacyUninstallerCompat(installDir string, logger *applyLogger) {
	stopMarker := filepath.Join(installDir, StopMarkerRelPath)
	if _, err := os.Lstat(stopMarker); isNotExist(err) {
		if err := ensureRelativeSubdirsNoReparse(installDir, filepath.Dir(StopMarkerRelPath)); err == nil {
			if writeErr := os.WriteFile(stopMarker, nil, 0o600); writeErr != nil {
				logger.printf("write compat stop marker skipped: %v", writeErr)
			}
		}
	}

	installerRel := filepath.Join(LegacyInstallerScriptRelParts...)
	installerPath := filepath.Join(installDir, installerRel)
	if _, err := os.Lstat(installerPath); isNotExist(err) {
		if err := ensureRelativeSubdirsNoReparse(installDir, filepath.Dir(installerRel)); err == nil {
			if writeErr := os.WriteFile(installerPath, []byte(legacyInstallerStubContent), 0o600); writeErr != nil {
				logger.printf("write compat installer stub skipped: %v", writeErr)
			}
		}
	}
}

func sweepLegacyFlatFiles(installDir string, logger *applyLogger) {
	entries, err := os.ReadDir(installDir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		name := entry.Name()
		if !IsLegacyFlatRootCleanupCandidate(name) {
			continue
		}
		target := filepath.Join(installDir, name)
		if rmErr := os.RemoveAll(target); rmErr != nil && !isNotExist(rmErr) {
			logger.printf("legacy cleanup %s deferred: %v", name, rmErr)
		}
	}
	resourcesDir := filepath.Join(installDir, "resources")
	if err := verifyDirNoReparse(resourcesDir); err != nil {
		return
	}
	for _, sub := range LegacyFlatResourceSubdirs {
		target := filepath.Join(resourcesDir, sub)
		if rmErr := os.RemoveAll(target); rmErr != nil && !isNotExist(rmErr) {
			logger.printf("legacy cleanup resources/%s deferred: %v", sub, rmErr)
		}
	}
}

func copyFileRegular(src, dst string) error {
	in, err := openRegularFileForReadNoReparse(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(out, in)
	syncErr := out.Sync()
	closeErr := out.Close()
	if copyErr != nil || syncErr != nil || closeErr != nil {
		_ = os.Remove(dst)
		return errors.Join(copyErr, syncErr, closeErr)
	}
	return nil
}

func atomicWriteFileWindows(targetPath string, data []byte) error {
	dir := filepath.Dir(targetPath)
	tmpPath := filepath.Join(dir, fmt.Sprintf(".%s.tmp-%s", filepath.Base(targetPath), randomHex(6)))
	file, err := os.OpenFile(tmpPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, writeErr := file.Write(data)
	syncErr := file.Sync()
	closeErr := file.Close()
	if writeErr != nil || syncErr != nil || closeErr != nil {
		_ = os.Remove(tmpPath)
		return errors.Join(writeErr, syncErr, closeErr)
	}
	srcPtr, err := windows.UTF16PtrFromString(tmpPath)
	if err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	dstPtr, err := windows.UTF16PtrFromString(targetPath)
	if err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if err := windows.MoveFileEx(srcPtr, dstPtr, windows.MOVEFILE_REPLACE_EXISTING|windows.MOVEFILE_WRITE_THROUGH); err != nil {
		_ = os.Remove(tmpPath)
		return &os.PathError{Op: "replace", Path: targetPath, Err: err}
	}
	return nil
}

func randomHex(n int) string {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(buf)
}

type validatedRequest struct {
	installDir       string
	stagedDir        string
	parentDir        string
	wrapperDir       string
	alreadyPromoted  bool
	version          string
	registryKey      string
	skipRegistry     bool
	relaunch         bool
	logPath          string
	resultPath       string
	archivePath      string
	stagedSHA256     string
	stagedTreeSHA256 string
	stagedDirPrefix  string
	oldDirPrefix     string
}

func validateRequest(req Request) (validatedRequest, error) {
	if !versionPattern.MatchString(req.Version) {
		return validatedRequest{}, fmt.Errorf("invalid update version %q", req.Version)
	}
	validatedStagedPrefix, err := validateDirPrefix(req.StagedDirPrefix, stagedDirPrefix, "stagedDirPrefix")
	if err != nil {
		return validatedRequest{}, err
	}
	validatedOldPrefix, err := validateDirPrefix(req.OldDirPrefix, oldDirPrefix, "oldDirPrefix")
	if err != nil {
		return validatedRequest{}, err
	}
	lowerStagedPrefix := strings.ToLower(validatedStagedPrefix)
	installDir, err := validateLocalPath(req.InstallDir, "installDir")
	if err != nil {
		return validatedRequest{}, err
	}
	stagedDir, err := validateLocalPath(req.StagedDir, "stagedDir")
	if err != nil {
		return validatedRequest{}, err
	}
	if filepath.Dir(installDir) == installDir {
		return validatedRequest{}, errors.New("installDir must not be a volume root")
	}
	if filepath.Dir(stagedDir) == stagedDir {
		return validatedRequest{}, errors.New("stagedDir must not be a volume root")
	}
	if strings.EqualFold(installDir, stagedDir) {
		return validatedRequest{}, errors.New("installDir and stagedDir must be distinct")
	}
	if pathWithin(installDir, stagedDir) {
		return validatedRequest{}, errors.New("installDir must not reside inside stagedDir")
	}
	if !strings.EqualFold(filepath.VolumeName(installDir), filepath.VolumeName(stagedDir)) {
		return validatedRequest{}, errors.New("installDir and stagedDir must share the same volume")
	}

	parentDir := filepath.Dir(installDir)
	stagedParent := filepath.Dir(stagedDir)
	var wrapperDir string
	alreadyPromoted := false
	switch {
	case !pathWithin(stagedDir, installDir) && strings.EqualFold(stagedParent, parentDir) && hasStagedPrefix(filepath.Base(stagedDir), lowerStagedPrefix):
		wrapperDir = ""
	case !pathWithin(stagedDir, installDir) && strings.EqualFold(filepath.Dir(stagedParent), parentDir) && hasStagedPrefix(filepath.Base(stagedParent), lowerStagedPrefix):
		wrapperDir = stagedParent
	case strings.EqualFold(stagedParent, installDir):
		base := filepath.Base(stagedDir)
		ver, ok := ExtractVersionFromAppDir(base)
		if !ok || ver != req.Version {
			return validatedRequest{}, errors.New("stagedDir inside installDir must be a direct app-<version> directory matching the target version")
		}
		wrapperDir = ""
		alreadyPromoted = true
	default:
		return validatedRequest{}, fmt.Errorf("stagedDir must live inside a sibling %s* folder beside installDir or an app-<version> directory inside installDir", validatedStagedPrefix)
	}

	if err := verifyDirChainNoReparse(installDir); err != nil {
		return validatedRequest{}, fmt.Errorf("installDir unsafe: %w", err)
	}
	if err := verifyRegularFileNoReparse(filepath.Join(installDir, "Linger.exe")); err != nil {
		return validatedRequest{}, fmt.Errorf("installed Linger.exe invalid: %w", err)
	}
	if err := verifyDirChainNoReparse(stagedDir); err != nil {
		return validatedRequest{}, fmt.Errorf("stagedDir unsafe: %w", err)
	}
	if err := verifyRegularFileNoReparse(filepath.Join(stagedDir, "Linger.exe")); err != nil {
		return validatedRequest{}, fmt.Errorf("staged Linger.exe invalid: %w", err)
	}
	stagedLauncher := filepath.Join(append([]string{stagedDir}, LauncherRelParts...)...)
	if err := verifyRegularFileNoReparse(stagedLauncher); err != nil {
		return validatedRequest{}, fmt.Errorf("staged thin launcher invalid: %w", err)
	}

	regKey := strings.TrimSpace(req.RegistryKey)
	if !req.SkipRegistry {
		if regKey == "" {
			regKey = DefaultRegistryKey
		}
		if strings.HasPrefix(regKey, `\`) || strings.HasPrefix(regKey, `/`) || strings.Contains(regKey, "..") {
			return validatedRequest{}, errors.New("registryKey must be a relative HKCU subkey")
		}
	}

	var logPath string
	if strings.TrimSpace(req.LogPath) != "" {
		cleanedLog, err := validateLocalPath(req.LogPath, "logPath")
		if err != nil {
			return validatedRequest{}, err
		}
		if pathWithin(cleanedLog, installDir) || pathWithin(cleanedLog, stagedDir) || (wrapperDir != "" && pathWithin(cleanedLog, wrapperDir)) {
			return validatedRequest{}, errors.New("logPath must lie outside installDir and stagedDir")
		}
		logPath = cleanedLog
	}

	var resultPath string
	if strings.TrimSpace(req.ResultPath) != "" {
		cleanedResult, err := validateLocalPath(req.ResultPath, "resultPath")
		if err != nil {
			return validatedRequest{}, err
		}
		if pathWithin(cleanedResult, installDir) || pathWithin(cleanedResult, stagedDir) || (wrapperDir != "" && pathWithin(cleanedResult, wrapperDir)) {
			return validatedRequest{}, errors.New("resultPath must lie outside installDir and stagedDir")
		}
		resultPath = cleanedResult
	}

	var archivePath string
	if strings.TrimSpace(req.ArchivePath) != "" {
		cleanedArchive, err := validateLocalPath(req.ArchivePath, "archivePath")
		if err != nil {
			return validatedRequest{}, err
		}
		if pathWithin(cleanedArchive, installDir) || pathWithin(cleanedArchive, stagedDir) || (wrapperDir != "" && pathWithin(cleanedArchive, wrapperDir)) {
			return validatedRequest{}, errors.New("archivePath must lie outside installDir and stagedDir")
		}
		archivePath = cleanedArchive
	}

	relaunch := true
	if req.Relaunch != nil {
		relaunch = *req.Relaunch
	}

	return validatedRequest{
		installDir:       installDir,
		stagedDir:        stagedDir,
		parentDir:        parentDir,
		wrapperDir:       wrapperDir,
		alreadyPromoted:  alreadyPromoted,
		version:          req.Version,
		registryKey:      regKey,
		skipRegistry:     req.SkipRegistry,
		relaunch:         relaunch,
		logPath:          logPath,
		resultPath:       resultPath,
		archivePath:      archivePath,
		stagedSHA256:     strings.ToLower(strings.TrimSpace(req.StagedSHA256)),
		stagedTreeSHA256: strings.ToLower(strings.TrimSpace(req.StagedTreeSHA256)),
		stagedDirPrefix:  lowerStagedPrefix,
		oldDirPrefix:     validatedOldPrefix,
	}, nil
}

func validateDirPrefix(raw, fallback, field string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return fallback, nil
	}
	if strings.Contains(trimmed, "..") || !dirPrefixPattern.MatchString(trimmed) {
		return "", fmt.Errorf("%s must match ^\\.[A-Za-z0-9._-]{1,62}-$ without parent traversal", field)
	}
	return trimmed, nil
}

func hasStagedPrefix(name, prefix string) bool {
	return strings.HasPrefix(strings.ToLower(name), prefix) && len(name) > len(prefix)
}

func pathWithin(candidate, root string) bool {
	if strings.EqualFold(candidate, root) {
		return true
	}
	prefix := root
	if !strings.HasSuffix(prefix, `\`) {
		prefix += `\`
	}
	return len(candidate) > len(prefix) && strings.EqualFold(candidate[:len(prefix)], prefix)
}

// validateLocalPath ensures raw is an absolute local Windows drive path (e.g.
// C:\path), rejecting UNC paths, device paths, relative paths, and NTFS ADS
// colons.
func validateLocalPath(raw, field string) (string, error) {
	if strings.TrimSpace(raw) == "" {
		return "", fmt.Errorf("%s is required", field)
	}
	if strings.HasPrefix(raw, `\\`) || strings.HasPrefix(raw, `//`) {
		return "", fmt.Errorf("%s must be a local filesystem path", field)
	}
	clean := filepath.Clean(raw)
	vol := filepath.VolumeName(clean)
	if len(vol) != 2 || vol[1] != ':' || !isASCIIAlpha(vol[0]) || !filepath.IsAbs(clean) {
		return "", fmt.Errorf("%s must be an absolute local drive path", field)
	}
	rest := strings.TrimPrefix(clean, vol)
	if strings.Contains(rest, ":") {
		return "", fmt.Errorf("%s must not contain alternate data streams", field)
	}
	return clean, nil
}

func isASCIIAlpha(b byte) bool {
	return (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z')
}

// verifyDirChainNoReparse checks every directory from the volume root down to
// dir, rejecting symlinks, junctions, and other reparse points without keeping
// handles open after return.
func verifyDirChainNoReparse(dir string) error {
	var chain []string
	cur := dir
	for {
		chain = append(chain, cur)
		next := filepath.Dir(cur)
		if next == cur {
			break
		}
		cur = next
	}
	for i := len(chain) - 1; i >= 0; i-- {
		if err := verifyDirNoReparse(chain[i]); err != nil {
			return err
		}
	}
	return nil
}

func verifyDirNoReparse(dir string) error {
	info, err := statNoReparse(dir)
	if err != nil {
		return err
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return fmt.Errorf("reparse point rejected: %s", dir)
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY == 0 {
		return fmt.Errorf("expected directory: %s", dir)
	}
	return nil
}

func verifyRegularFileNoReparse(filePath string) error {
	info, err := statNoReparse(filePath)
	if err != nil {
		return err
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return fmt.Errorf("reparse point rejected: %s", filePath)
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY != 0 {
		return fmt.Errorf("expected regular file: %s", filePath)
	}
	return nil
}

func statNoReparse(target string) (windows.ByHandleFileInformation, error) {
	name, err := windows.UTF16PtrFromString(target)
	if err != nil {
		return windows.ByHandleFileInformation{}, err
	}
	handle, err := windows.CreateFile(
		name,
		windows.FILE_READ_ATTRIBUTES,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT,
		0,
	)
	if err != nil {
		return windows.ByHandleFileInformation{}, &os.PathError{Op: "stat", Path: target, Err: err}
	}
	defer windows.CloseHandle(handle)
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(handle, &info); err != nil {
		return windows.ByHandleFileInformation{}, err
	}
	return info, nil
}

func readRegularFileNoReparse(filePath string, limit int64) ([]byte, error) {
	file, err := openRegularFileForReadNoReparse(filePath)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("file exceeds %d byte limit", limit)
	}
	return data, nil
}

func openRegularFileForReadNoReparse(filePath string) (*os.File, error) {
	name, err := windows.UTF16PtrFromString(filePath)
	if err != nil {
		return nil, err
	}
	handle, err := windows.CreateFile(
		name,
		windows.GENERIC_READ|windows.FILE_READ_ATTRIBUTES,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_FLAG_OPEN_REPARSE_POINT,
		0,
	)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: filePath, Err: err}
	}
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(handle, &info); err != nil {
		_ = windows.CloseHandle(handle)
		return nil, err
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		_ = windows.CloseHandle(handle)
		return nil, fmt.Errorf("reparse point rejected: %s", filePath)
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY != 0 {
		_ = windows.CloseHandle(handle)
		return nil, fmt.Errorf("expected regular file: %s", filePath)
	}
	return os.NewFile(uintptr(handle), filePath), nil
}

func waitForParentExit(ctx context.Context, pid int, timeout time.Duration, logger *applyLogger) error {
	if pid <= 0 {
		return nil
	}
	handle, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(pid))
	if errors.Is(err, windows.ERROR_INVALID_PARAMETER) {
		return nil
	}
	if err != nil {
		logger.printf("open parent pid=%d returned %v; proceeding", pid, err)
		return nil //nolint:nilerr // proceed if PID cannot be opened
	}
	defer windows.CloseHandle(handle)

	deadline := time.Now().Add(timeout)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			logger.printf("parent pid=%d did not exit within %s; proceeding", pid, timeout)
			return nil
		}
		slice := remaining
		if slice > 250*time.Millisecond {
			slice = 250 * time.Millisecond
		}
		ms := uint32((slice + time.Millisecond - 1) / time.Millisecond)
		if ms == 0 {
			ms = 1
		}
		event, waitErr := windows.WaitForSingleObject(handle, ms)
		switch event {
		case windows.WAIT_OBJECT_0:
			logger.printf("parent pid=%d exited", pid)
			return nil
		case uint32(windows.WAIT_TIMEOUT):
			continue
		default:
			logger.printf("wait parent pid=%d returned event=%d err=%v; proceeding", pid, event, waitErr)
			return nil
		}
	}
}

func ensureRelativeSubdirsNoReparse(root, relDir string) error {
	if relDir == "." || relDir == "" {
		return nil
	}
	cur := root
	for _, part := range strings.Split(filepath.Clean(relDir), string(filepath.Separator)) {
		if part == "" || part == "." {
			continue
		}
		cur = filepath.Join(cur, part)
		if err := os.Mkdir(cur, 0o750); err != nil && !errors.Is(err, os.ErrExist) {
			return err
		}
		if err := verifyDirNoReparse(cur); err != nil {
			return err
		}
	}
	return nil
}


func renameWithRetry(
	ctx context.Context,
	renameFn func(string, string) error,
	from, to string,
	timeout, interval time.Duration,
) error {
	deadline := time.Now().Add(timeout)
	if interval <= 0 {
		interval = 50 * time.Millisecond
	}
	var lastErr error
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		err := renameFn(from, to)
		if err == nil {
			return nil
		}
		lastErr = err
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return lastErr
		}
		wait := interval
		if wait > remaining {
			wait = remaining
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

func updateUninstallDisplayVersion(regKey, installDir, version string, logger *applyLogger) {
	key, err := registry.OpenKey(registry.CURRENT_USER, regKey, registry.QUERY_VALUE|registry.SET_VALUE)
	if err != nil {
		if !errors.Is(err, registry.ErrNotExist) {
			logger.printf("open uninstall registry key failed: %v", err)
		}
		return
	}
	defer key.Close()

	location, _, err := key.GetStringValue("InstallLocation")
	if err != nil {
		logger.printf("skipping registry update: InstallLocation unreadable: %v", err)
		return
	}
	trimmed := strings.TrimSpace(strings.Trim(strings.TrimSpace(location), `"`))
	if trimmed == "" {
		logger.printf("skipping registry update: InstallLocation is empty")
		return
	}
	if !strings.EqualFold(filepath.Clean(trimmed), installDir) {
		logger.printf("skipping registry update: InstallLocation mismatch")
		return
	}
	if err := key.SetStringValue("DisplayVersion", version); err != nil {
		logger.printf("write DisplayVersion failed: %v", err)
		return
	}
	logger.printf("updated DisplayVersion to %s", version)
}

// launchDetached starts exePath in dir rather than its own folder so the app
// and its detached children do not hold installDir as cwd; an empty dir falls
// back to exePath's folder.
func launchDetached(exePath, dir string) error {
	if dir == "" {
		dir = filepath.Dir(exePath)
	}
	cmd := exec.Command(exePath)
	cmd.Dir = dir
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags: windows.CREATE_NEW_PROCESS_GROUP | windows.DETACHED_PROCESS,
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}

type applyLogger struct {
	file *os.File
}

func openApplyLogger(logPath string) *applyLogger {
	if logPath == "" {
		return &applyLogger{}
	}
	if err := os.MkdirAll(filepath.Dir(logPath), 0o700); err != nil {
		return &applyLogger{}
	}
	file, err := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return &applyLogger{}
	}
	return &applyLogger{file: file}
}

func (l *applyLogger) printf(format string, args ...any) {
	if l == nil || l.file == nil {
		return
	}
	line := fmt.Sprintf("%s %s\n", time.Now().UTC().Format(time.RFC3339Nano), fmt.Sprintf(format, args...))
	_, _ = l.file.WriteString(line)
}

func (l *applyLogger) close() {
	if l == nil || l.file == nil {
		return
	}
	_ = l.file.Close()
}

func isNotExist(err error) bool {
	return errors.Is(err, os.ErrNotExist) || errors.Is(err, windows.ERROR_FILE_NOT_FOUND) || errors.Is(err, windows.ERROR_PATH_NOT_FOUND)
}
