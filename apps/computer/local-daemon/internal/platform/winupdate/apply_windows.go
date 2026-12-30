//go:build windows

// Package winupdate promotes a pre-staged Windows Desktop installation into a
// versioned app-<version> directory, atomically advances current.json, syncs
// the outer thin launcher, and relaunches Linger without ever renaming
// installDir as a whole.
package winupdate

import (
	"bytes"
	"context"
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
	oldDirPrefix    = ".linger-old-"
	maxConfigBytes  = 1 << 20
)

var dirPrefixPattern = regexp.MustCompile(`^\.[A-Za-z0-9._-]{1,62}-$`)
var versionPattern = regexp.MustCompile(`^\d+\.\d+\.\d+(?:-[0-9A-Za-z]+(?:[.-][0-9A-Za-z]+)*)?$`)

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
	renameFn                    func(oldpath, newpath string) error
	chdirFn                     func(dir string) error
	relaunchFn                  func(exePath, dir string) error
	findLockingProcessesFn      func(paths []string) ([]LockingProcess, error)
	atomicWriteFn               func(targetPath string, data []byte) error
	computeTreeHashFn           func(rootDir string) (string, error)
	nowFn                       func() time.Time
	parentWaitTimeout           time.Duration
	verifyTimeout               time.Duration
	promoteTimeout              time.Duration
	launcherSwapTimeout         time.Duration
	firstHopLauncherSwapTimeout time.Duration
	rollbackTimeout             time.Duration
	retryInterval               time.Duration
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
		computeTreeHashFn: func(rootDir string) (string, error) {
			return ComputeStagedTreeSHA256(rootDir, verifyDirNoReparse, openRegularFileForReadNoReparse)
		},
		nowFn:                       time.Now,
		parentWaitTimeout:           15 * time.Second,
		verifyTimeout:               5 * time.Second,
		promoteTimeout:              15 * time.Second,
		launcherSwapTimeout:         3 * time.Second,
		firstHopLauncherSwapTimeout: 15 * time.Second,
		rollbackTimeout:             10 * time.Second,
		retryInterval:               200 * time.Millisecond,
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
// updates HKCU DisplayVersion, sweeps legacy flat files best-effort once the
// outer launcher is confirmed replaced, and relaunches the new version.
func Apply(ctx context.Context, req Request) error {
	return apply(ctx, req, defaultApplyDeps())
}

type priorPointerSnapshot struct {
	hadPriorPointer bool
	prevVersionDir  string
	prevVersion     string
	prevResolveErr  error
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

	if err := waitForParentExit(ctx, req.ParentPID, deps.parentWaitTimeout, logger); err != nil {
		logger.printf("parent wait aborted: %v", err)
		writeApplyFailureReceipt(validated, deps, logger, "wait_parent", err, nil, validated.stagedDir, nil, false)
		return err
	}

	pointerPath := filepath.Join(validated.installDir, CurrentPointerFileName)
	prior := snapshotPriorPointer(validated.installDir, pointerPath)
	firstHop := !prior.hadPriorPointer && prior.prevResolveErr != nil

	// Re-verify the full staged directory tree digest inside the detached
	// helper immediately before promotion so any local tampering after
	// Desktop's fast preflight is rejected.
	if err := verifyStagedTreeDigest(ctx, validated, deps, logger, relaunchDir); err != nil {
		return err
	}

	targetDirName, targetAppDir, err := promoteStagedDirectory(ctx, validated, deps, logger, prior, relaunchDir)
	if err != nil {
		return err
	}

	if err := advanceCurrentPointer(validated, deps, logger, pointerPath, targetDirName, targetAppDir, relaunchDir); err != nil {
		return err
	}

	launcherSync := syncOuterLauncher(ctx, validated.installDir, targetAppDir, firstHop, deps, logger)

	// On a first-hop flat->versioned quit-time apply (relaunch=false), leaving
	// the legacy flat Linger.exe in place would strand the install on the old
	// binary: the next Start Menu launch would run flat Linger.exe, skip
	// versioned startup GC, and discard staged-update.json because stagedDir
	// was moved into an orphaned app-<version> folder. Fail closed and roll
	// back current.json and stagedDir instead of reporting success.
	if firstHop && !validated.relaunch && !launcherSync.outerConfirmed {
		syncErr := launcherSync.err
		if syncErr == nil {
			syncErr = errors.New("outer thin launcher swap did not complete")
		}
		logger.printf("first-hop quit-time apply cannot leave flat Linger.exe unswapped; rolling back: %v", syncErr)
		if removeErr := os.Remove(pointerPath); removeErr != nil && !isNotExist(removeErr) {
			logger.printf("remove %s during first-hop launcher rollback failed: %v", CurrentPointerFileName, removeErr)
		}
		lockers := launcherSync.lockers
		rollbackErr := rollbackPromote(deps, targetAppDir, validated.stagedDir, logger)
		if rollbackErr != nil {
			rollbackLockers := probeAndLogLockingProcesses(logger, deps.findLockingProcessesFn, "rollback_promote", collectLockProbeFiles(targetAppDir, defaultMaxLockProbeFiles))
			if len(lockers) == 0 {
				lockers = rollbackLockers
			}
			writeApplyFailureReceipt(validated, deps, logger, "launcher_swap", syncErr, lockers, targetAppDir, rollbackErr, true)
		} else {
			writeApplyFailureReceipt(validated, deps, logger, "launcher_swap", syncErr, lockers, validated.stagedDir, nil, false)
		}
		return fmt.Errorf("sync outer launcher on quit-time update: %w", syncErr)
	}

	if validated.relaunch {
		if err := relaunchOrRollback(ctx, validated, deps, logger, pointerPath, targetAppDir, prior, launcherSync, relaunchDir); err != nil {
			return err
		}
	}

	ensureLegacyUninstallerCompat(validated.installDir, logger)
	if !validated.skipRegistry {
		updateUninstallDisplayVersion(validated.registryKey, validated.installDir, validated.version, logger)
	}
	cleanupAfterApply(validated, launcherSync, logger)
	logger.printf("apply completed version=%s dir=%s", validated.version, targetDirName)
	return nil
}

func writeApplyFailureReceipt(
	validated validatedRequest,
	deps applyDeps,
	logger *applyLogger,
	stage string,
	applyErr error,
	lockers []LockingProcess,
	retainedDir string,
	rollbackErr error,
	rollbackFailed bool,
) {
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

func relaunchExistingApp(validated validatedRequest, deps applyDeps, logger *applyLogger, relaunchDir, reason string) {
	if !validated.relaunch {
		return
	}
	if relaunchErr := deps.relaunchFn(filepath.Join(validated.installDir, "Linger.exe"), relaunchDir); relaunchErr != nil {
		logger.printf("relaunch existing app after %s failed: %v", reason, relaunchErr)
	}
}

func discardCorruptStagedDir(validated validatedRequest, logger *applyLogger) {
	if err := os.RemoveAll(validated.stagedDir); err != nil && !isNotExist(err) {
		logger.printf("remove rejected staged dir %s failed: %v", validated.stagedDir, err)
	}
	if validated.wrapperDir != "" {
		if err := os.Remove(validated.wrapperDir); err != nil && !isNotExist(err) {
			logger.printf("remove rejected wrapper dir %s skipped: %v", validated.wrapperDir, err)
		}
	}
}

func isTransientStagedReadLockError(err error) bool {
	return errors.Is(err, windows.ERROR_SHARING_VIOLATION) ||
		errors.Is(err, windows.ERROR_LOCK_VIOLATION) ||
		errors.Is(err, windows.ERROR_ACCESS_DENIED)
}

func computeStagedTreeWithRetry(
	ctx context.Context,
	stagedDir string,
	deps applyDeps,
	logger *applyLogger,
) (string, error) {
	computeFn := deps.computeTreeHashFn
	if computeFn == nil {
		computeFn = func(rootDir string) (string, error) {
			return ComputeStagedTreeSHA256(rootDir, verifyDirNoReparse, openRegularFileForReadNoReparse)
		}
	}
	timeout := deps.verifyTimeout
	if timeout < 0 {
		timeout = 0
	}
	wait := deps.retryInterval
	if wait <= 0 {
		wait = 50 * time.Millisecond
	}
	const maxBackoff = time.Second
	deadline := time.Now().Add(timeout)
	for attempt := 1; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		digest, err := computeFn(stagedDir)
		if err == nil || !isTransientStagedReadLockError(err) {
			return digest, err
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return "", err
		}
		sleepFor := wait
		if sleepFor > remaining {
			sleepFor = remaining
		}
		logger.printf("verify staged tree digest hit transient lock (attempt %d): %v; retrying in %s", attempt, err, sleepFor)
		timer := time.NewTimer(sleepFor)
		select {
		case <-ctx.Done():
			timer.Stop()
			return "", ctx.Err()
		case <-timer.C:
		}
		wait *= 2
		if wait > maxBackoff {
			wait = maxBackoff
		}
	}
}

func verifyStagedTreeDigest(
	ctx context.Context,
	validated validatedRequest,
	deps applyDeps,
	logger *applyLogger,
	relaunchDir string,
) error {
	if validated.stagedTreeSHA256 == "" {
		return nil
	}
	actualTreeHash, hashErr := computeStagedTreeWithRetry(ctx, validated.stagedDir, deps, logger)
	if hashErr != nil {
		if errors.Is(hashErr, context.Canceled) || errors.Is(hashErr, context.DeadlineExceeded) {
			logger.printf("verify staged tree digest aborted: %v", hashErr)
			return hashErr
		}
		if isTransientStagedReadLockError(hashErr) {
			logger.printf("verify staged tree digest blocked by transient lock; preserving stagedDir for retry: %v", hashErr)
			probeFiles := prependFailingProbeFile(
				validated.stagedDir,
				hashErr,
				collectLockProbeFiles(validated.stagedDir, defaultMaxLockProbeFiles),
				defaultMaxLockProbeFiles,
			)
			lockers := probeAndLogLockingProcesses(logger, deps.findLockingProcessesFn, "verify_staged", probeFiles)
			writeApplyFailureReceipt(validated, deps, logger, "verify_staged", hashErr, lockers, validated.stagedDir, nil, false)
			relaunchExistingApp(validated, deps, logger, relaunchDir, "staged integrity lock")
			return fmt.Errorf("verify staged update tree: %w", hashErr)
		}
		logger.printf("verify staged tree digest failed: %v", hashErr)
		discardCorruptStagedDir(validated, logger)
		writeApplyFailureReceipt(validated, deps, logger, "verify_staged", hashErr, nil, "", nil, false)
		relaunchExistingApp(validated, deps, logger, relaunchDir, "staged integrity check failure")
		return fmt.Errorf("verify staged update tree: %w", hashErr)
	}
	if actualTreeHash != validated.stagedTreeSHA256 {
		mismatchErr := fmt.Errorf("staged tree sha256 mismatch: expected %s, got %s", validated.stagedTreeSHA256, actualTreeHash)
		logger.printf("%v", mismatchErr)
		discardCorruptStagedDir(validated, logger)
		writeApplyFailureReceipt(validated, deps, logger, "verify_staged", mismatchErr, nil, "", nil, false)
		relaunchExistingApp(validated, deps, logger, relaunchDir, "staged integrity mismatch")
		return mismatchErr
	}
	return nil
}

func promoteStagedDirectory(
	ctx context.Context,
	validated validatedRequest,
	deps applyDeps,
	logger *applyLogger,
	prior priorPointerSnapshot,
	relaunchDir string,
) (string, string, error) {
	var protectedDirs []string
	if prior.prevResolveErr == nil && prior.prevVersionDir != "" {
		protectedDirs = append(protectedDirs, prior.prevVersionDir)
	}
	targetDirName, targetAppDir, allocErr := ChooseTargetAppDir(validated.installDir, validated.version, deps.nowFn(), protectedDirs...)
	if allocErr != nil {
		logger.printf("choose target app directory failed: %v", allocErr)
		writeApplyFailureReceipt(validated, deps, logger, "allocate_target", allocErr, nil, validated.stagedDir, nil, false)
		relaunchExistingApp(validated, deps, logger, relaunchDir, "target directory allocation failure")
		return "", "", allocErr
	}
	// Same-volume atomic rename of stagedDir into installDir\app-<version>.
	// Because installDir itself is never renamed, open file handles inside
	// previous version folders or legacy flat resources cannot block promotion.
	if err := renameWithRetry(ctx, deps.renameFn, validated.stagedDir, targetAppDir, deps.promoteTimeout, deps.retryInterval); err != nil {
		logger.printf("promote stagedDir -> %s failed: %v", targetAppDir, err)
		lockers := probeAndLogLockingProcesses(logger, deps.findLockingProcessesFn, "promote_staged", collectLockProbeFiles(validated.stagedDir, defaultMaxLockProbeFiles))
		writeApplyFailureReceipt(validated, deps, logger, "promote_staged", err, lockers, validated.stagedDir, nil, false)
		relaunchExistingApp(validated, deps, logger, relaunchDir, "promote failure")
		return "", "", fmt.Errorf("promote staged update: %w", err)
	}
	logger.printf("promoted staged update into %s", targetAppDir)
	return targetDirName, targetAppDir, nil
}

func snapshotPriorPointer(installDir, pointerPath string) priorPointerSnapshot {
	_, statErr := os.Lstat(pointerPath)
	validateFallbackTarget := func(versionDir, exePath string) bool {
		if err := verifyDirNoReparse(versionDir); err != nil {
			return false
		}
		return verifyRegularFileNoReparse(exePath) == nil
	}
	prevDir, prevVer, prevErr := ResolveActiveVersionDir(
		installDir,
		func(p string) ([]byte, error) { return readRegularFileNoReparse(p, maxPointerBytes) },
		validateFallbackTarget,
	)
	return priorPointerSnapshot{
		hadPriorPointer: statErr == nil,
		prevVersionDir:  prevDir,
		prevVersion:     prevVer,
		prevResolveErr:  prevErr,
	}
}

func advanceCurrentPointer(
	validated validatedRequest,
	deps applyDeps,
	logger *applyLogger,
	pointerPath, targetDirName, targetAppDir, relaunchDir string,
) error {
	handlePointerFailure := func(applyErr error, lockers []LockingProcess, reason string) {
		rollbackErr := rollbackPromote(deps, targetAppDir, validated.stagedDir, logger)
		if rollbackErr != nil {
			rollbackLockers := probeAndLogLockingProcesses(logger, deps.findLockingProcessesFn, "rollback_promote", collectLockProbeFiles(targetAppDir, defaultMaxLockProbeFiles))
			if len(lockers) == 0 {
				lockers = rollbackLockers
			}
			writeApplyFailureReceipt(validated, deps, logger, "write_pointer", applyErr, lockers, targetAppDir, rollbackErr, true)
		} else {
			writeApplyFailureReceipt(validated, deps, logger, "write_pointer", applyErr, lockers, validated.stagedDir, nil, false)
		}
		relaunchExistingApp(validated, deps, logger, relaunchDir, reason)
	}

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
	return nil
}

// relaunchOrRollback launches the newly promoted version directly so startup
// succeeds even when the outer thin launcher swap was deferred. If launching
// the new binary fails, it restores a validated previous pointer and outer
// launcher and relaunches the verified previous app so the user is never
// stranded or looped back into the failed executable.
func relaunchOrRollback(
	ctx context.Context,
	validated validatedRequest,
	deps applyDeps,
	logger *applyLogger,
	pointerPath, targetAppDir string,
	prior priorPointerSnapshot,
	launcherSync launcherSyncResult,
	relaunchDir string,
) error {
	exePath := filepath.Join(targetAppDir, "Linger.exe")
	err := deps.relaunchFn(exePath, relaunchDir)
	if err == nil {
		logger.printf("relaunched %s", exePath)
		return nil
	}

	logger.printf("relaunch new app failed: %v", err)
	lockers := probeAndLogLockingProcesses(logger, deps.findLockingProcessesFn, "relaunch_new", []string{exePath})
	outerRestored := true
	if launcherSync.displacedExe != "" {
		if restoreErr := restoreDisplacedOuterLauncher(ctx, validated.installDir, launcherSync.displacedExe, deps, logger); restoreErr != nil {
			outerRestored = false
		}
	}

	fallbackExe := ""
	if prior.prevResolveErr == nil {
		prevDirName := filepath.Base(prior.prevVersionDir)
		if prevPtrData, marshalErr := MarshalCurrentPointer(prior.prevVersion, prevDirName); marshalErr != nil {
			logger.printf("marshal fallback %s for %s failed: %v", CurrentPointerFileName, prevDirName, marshalErr)
			fallbackExe = filepath.Join(prior.prevVersionDir, "Linger.exe")
		} else if restoreErr := deps.atomicWriteFn(pointerPath, prevPtrData); restoreErr != nil {
			logger.printf("restore previous %s -> %s after relaunch failure failed: %v", CurrentPointerFileName, prevDirName, restoreErr)
			// current.json may still point at the failed version; launch the
			// verified previous version directly so the thin launcher cannot
			// select the failed executable.
			fallbackExe = filepath.Join(prior.prevVersionDir, "Linger.exe")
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
		if launcherSync.outerAlreadyThin || prior.hadPriorPointer || !outerRestored {
			// Outer Linger.exe is a thin launcher (or flat restore failed)
			// and no older app-* directory exists; invoking it would fall
			// back to the highest SemVer directory (the exact failed exe).
			logger.printf("skipping fallback relaunch: no valid prior runnable installation exists")
		} else {
			fallbackExe = filepath.Join(validated.installDir, "Linger.exe")
		}
	}

	writeApplyFailureReceipt(validated, deps, logger, "relaunch_new", err, lockers, targetAppDir, nil, true)
	if fallbackExe != "" {
		if relaunchErr := deps.relaunchFn(fallbackExe, relaunchDir); relaunchErr != nil {
			logger.printf("relaunch previous app %s after relaunch new app failure failed: %v", fallbackExe, relaunchErr)
		}
	}
	return fmt.Errorf("relaunch updated app: %w", err)
}

func cleanupAfterApply(validated validatedRequest, launcherSync launcherSyncResult, logger *applyLogger) {
	if launcherSync.displacedExe != "" {
		if err := os.Remove(launcherSync.displacedExe); err != nil && !isNotExist(err) {
			logger.printf("remove displaced legacy exe %s deferred to startup GC: %v", filepath.Base(launcherSync.displacedExe), err)
		}
	}
	// Never sweep legacy flat DLLs/PAKs/resources until outer Linger.exe is
	// positively confirmed to be the thin launcher: if the swap was deferred
	// or sourceLauncher verification/hashing failed transiently, outer
	// Linger.exe may still be the legacy flat Electron binary, which would
	// crash with STATUS_DLL_NOT_FOUND without its flat runtime files.
	if !launcherSync.outerConfirmed {
		logger.printf("deferring legacy flat file cleanup until outer thin launcher is confirmed replaced")
	} else {
		sweepLegacyFlatFiles(validated.installDir, logger)
	}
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
	outerAlreadyThin bool
	outerConfirmed   bool
	err              error
	lockers          []LockingProcess
}

func syncOuterLauncher(
	ctx context.Context,
	installDir, targetAppDir string,
	firstHop bool,
	deps applyDeps,
	logger *applyLogger,
) launcherSyncResult {
	sourceLauncher := filepath.Join(append([]string{targetAppDir}, LauncherRelParts...)...)
	if err := verifyRegularFileNoReparse(sourceLauncher); err != nil {
		logger.printf("bundled thin launcher missing at %s: %v", sourceLauncher, err)
		return launcherSyncResult{err: fmt.Errorf("verify bundled thin launcher: %w", err)}
	}
	sourceHash, err := FileSHA256Hex(sourceLauncher)
	if err != nil {
		logger.printf("hash bundled thin launcher failed: %v", err)
		return launcherSyncResult{err: fmt.Errorf("hash bundled thin launcher: %w", err)}
	}
	destLauncher := filepath.Join(installDir, "Linger.exe")

	if existingHash, err := FileSHA256Hex(destLauncher); err == nil && strings.EqualFold(existingHash, sourceHash) {
		logger.printf("outer thin launcher already up to date (sha256=%s)", sourceHash[:12])
		return launcherSyncResult{outerAlreadyThin: true, outerConfirmed: true}
	}

	tempLauncher := filepath.Join(installDir, fmt.Sprintf(".Linger-launcher-new-%s.exe", randomHex(6)))
	if err := copyFileRegular(sourceLauncher, tempLauncher); err != nil {
		logger.printf("stage outer thin launcher failed (idle startup GC will retry): %v", err)
		return launcherSyncResult{err: fmt.Errorf("stage outer thin launcher: %w", err)}
	}

	swapTimeout := deps.launcherSwapTimeout
	if firstHop && deps.firstHopLauncherSwapTimeout > 0 {
		swapTimeout = deps.firstHopLauncherSwapTimeout
	}

	displaced := filepath.Join(installDir, fmt.Sprintf("%s%d", LegacyExePrefix, deps.nowFn().UnixMilli()))
	if err := renameWithRetry(ctx, deps.renameFn, destLauncher, displaced, swapTimeout, deps.retryInterval); err != nil {
		if !isNotExist(err) {
			_ = os.Remove(tempLauncher)
			logger.printf("move previous outer Linger.exe aside failed (idle startup GC will retry): %v", err)
			lockers := probeAndLogLockingProcesses(logger, deps.findLockingProcessesFn, "launcher_swap", []string{destLauncher})
			return launcherSyncResult{
				err:     fmt.Errorf("move previous outer Linger.exe aside: %w", err),
				lockers: lockers,
			}
		}
		displaced = ""
	}

	if err := renameWithRetry(ctx, deps.renameFn, tempLauncher, destLauncher, swapTimeout, deps.retryInterval); err != nil {
		_ = os.Remove(tempLauncher)
		if displaced != "" {
			if restoreErr := deps.renameFn(displaced, destLauncher); restoreErr != nil {
				logger.printf("restore displaced outer Linger.exe failed: %v", restoreErr)
			}
		}
		logger.printf("promote outer thin launcher failed (idle startup GC will retry): %v", err)
		lockers := probeAndLogLockingProcesses(logger, deps.findLockingProcessesFn, "launcher_swap", []string{destLauncher})
		return launcherSyncResult{
			err:     fmt.Errorf("promote outer thin launcher: %w", err),
			lockers: lockers,
		}
	}

	logger.printf("synced outer thin launcher (sha256=%s)", sourceHash[:12])
	return launcherSyncResult{displacedExe: displaced, outerConfirmed: true}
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
			if writeErr := os.WriteFile(installerPath, []byte(LegacyInstallerStubContent), 0o600); writeErr != nil {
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
	SweepLegacyResourcesApp(installDir, verifyDirNoReparse, func(relPath string, rmErr error) {
		logger.printf("legacy cleanup %s deferred: %v", relPath, rmErr)
	})
}

type validatedRequest struct {
	installDir       string
	stagedDir        string
	wrapperDir       string
	version          string
	registryKey      string
	skipRegistry     bool
	relaunch         bool
	logPath          string
	resultPath       string
	archivePath      string
	stagedSHA256     string
	stagedTreeSHA256 string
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

func hasStagedPrefixWith(name, lowerPrefix string) bool {
	return strings.HasPrefix(strings.ToLower(name), lowerPrefix) && len(name) > len(lowerPrefix)
}

func validateRequest(req Request) (validatedRequest, error) {
	if !versionPattern.MatchString(req.Version) {
		return validatedRequest{}, fmt.Errorf("invalid update version %q", req.Version)
	}
	validatedStagedPrefix, err := validateDirPrefix(req.StagedDirPrefix, stagedDirPrefix, "stagedDirPrefix")
	if err != nil {
		return validatedRequest{}, err
	}
	if _, err := validateDirPrefix(req.OldDirPrefix, oldDirPrefix, "oldDirPrefix"); err != nil {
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
	if pathWithin(stagedDir, installDir) {
		return validatedRequest{}, errors.New("stagedDir must not reside inside installDir")
	}
	if !strings.EqualFold(filepath.VolumeName(installDir), filepath.VolumeName(stagedDir)) {
		return validatedRequest{}, errors.New("installDir and stagedDir must share the same volume")
	}

	parentDir := filepath.Dir(installDir)
	stagedParent := filepath.Dir(stagedDir)
	var wrapperDir string
	switch {
	case strings.EqualFold(stagedParent, parentDir) && hasStagedPrefixWith(filepath.Base(stagedDir), lowerStagedPrefix):
		wrapperDir = ""
	case strings.EqualFold(filepath.Dir(stagedParent), parentDir) && hasStagedPrefixWith(filepath.Base(stagedParent), lowerStagedPrefix):
		wrapperDir = stagedParent
	default:
		return validatedRequest{}, fmt.Errorf("stagedDir must live inside a sibling %s* folder beside installDir", validatedStagedPrefix)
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
		wrapperDir:       wrapperDir,
		version:          req.Version,
		registryKey:      regKey,
		skipRegistry:     req.SkipRegistry,
		relaunch:         relaunch,
		logPath:          logPath,
		resultPath:       resultPath,
		archivePath:      archivePath,
		stagedSHA256:     strings.ToLower(strings.TrimSpace(req.StagedSHA256)),
		stagedTreeSHA256: strings.ToLower(strings.TrimSpace(req.StagedTreeSHA256)),
	}, nil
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
