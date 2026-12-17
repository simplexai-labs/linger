package localmodels

import (
	"context"
	"errors"
	"fmt"

	wire "github.com/simplexai-labs/linger/contracts-go/runnergateway"
)

// beginKitSwitch closes foreground admission in the same critical section as
// the final job count. The lifecycle mutex protects only the transition,
// never migration, config writes, verification, publication or pruning.
func (l *Library) beginKitSwitch(ctx context.Context, gen uint64) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, &liveVerifyAbortError{code: "canceled", err: err}
	}
	if l == nil {
		return func() {}, nil
	}
	if !l.lifecycleMu.TryLock() {
		return nil, &liveVerifyAbortError{code: "library_busy", err: errors.New("local model lifecycle is busy")}
	}
	defer l.lifecycleMu.Unlock()
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, &liveVerifyAbortError{code: "canceled", err: err}
	}
	if l.closed || l.stoppingCount > 0 || l.stopGen != gen {
		return nil, &liveVerifyAbortError{code: "library_stopping", err: errors.New("local models library is stopping")}
	}
	if l.kitSwitchDone != nil || l.activeJobCountLocked() > 0 {
		return nil, &liveVerifyAbortError{code: "library_busy", err: errors.New("local model job started before activation")}
	}
	l.kitSwitchDone = make(chan struct{})
	return func() {
		l.mu.Lock()
		close(l.kitSwitchDone)
		l.kitSwitchDone = nil
		l.mu.Unlock()
	}, nil
}

// Callers either hold lifecycleMu or retry launch admission after waking.
func (l *Library) waitForKitSwitch(ctx context.Context) error {
	l.mu.Lock()
	done := l.kitSwitchDone
	l.mu.Unlock()
	if done == nil {
		return ctx.Err()
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-l.ctx.Done():
		return errLibraryClosed
	case <-done:
		return ctx.Err()
	}
}

// A probe owns its parsed catalog until the final admission check. It
// never writes a Pi profile or publishes a candidate through the handle.
type verifiedKitStatus struct {
	record     ActiveKitRecord
	previous   *VerifiedActiveKit
	snapshot   wire.LocalModelsSnapshot
	specs      []DirectPiModelSpec
	ready      map[engineTarget]bool
	settled    bool
	commits    uint64
	specGen    uint64
	diskRegGen uint64
}

func (u *KitUpdater) probeKit(ctx context.Context, tool *Tool, stopGen uint64) (verifiedKitStatus, error) {
	var view verifiedKitStatus
	l := u.library
	if err := ctx.Err(); err != nil {
		return view, &liveVerifyAbortError{code: "canceled", err: err}
	}
	if l == nil && tool.BaseDirectory == "" {
		return view, nil
	}
	if !tool.installed() {
		return view, fmt.Errorf("%s: localmodels tool is not installed", CodeToolNotInstalled)
	}
	env, dir := u.environment, ""
	previousCount := 0
	if l != nil {
		env, dir = l.environment, l.jobDirectory
		view.settled = l.settled()
		l.mu.Lock()
		view.commits = l.commits
		view.specGen = l.specGen
		view.diskRegGen = l.diskRegGen
		if l.current != nil && l.current.Available {
			previousCount = len(l.current.Models)
		}
		l.mu.Unlock()
	}
	verifyCtx, cancel := context.WithTimeout(ctx, u.liveVerifyTimeout)
	defer cancel()
	stdout, _, exit, err := tool.runBuffered(verifyCtx, env, dir, "kit-live-verify", maxStatusOutputBytes, tool.arguments(Action{Name: ActionRefresh}), nil)
	if stopping, gen := l.stopState(); stopping || gen != stopGen {
		return view, &liveVerifyAbortError{code: "library_stopping", err: errors.New("local models library is stopping")}
	}
	if err := ctx.Err(); err != nil {
		return view, &liveVerifyAbortError{code: "canceled", err: err}
	}
	if verifyCtx.Err() != nil {
		return view, fmt.Errorf("candidate status timed out: %w", verifyCtx.Err())
	}
	if err != nil {
		return view, fmt.Errorf("candidate status failed: %w", err)
	}
	if exit != 0 {
		return view, fmt.Errorf("candidate status exited %d", exit)
	}
	view.ready = make(map[engineTarget]bool)
	snapshot, parsed, err := mapStatusWithStaging(stdout, u.now(), view.ready)
	if err != nil {
		return view, fmt.Errorf("candidate status failed mapping: %w", err)
	}
	if previousCount > 0 && len(snapshot.Models) == 0 {
		return view, fmt.Errorf("candidate library returned 0 models (previously %d)", previousCount)
	}
	tool.CacheVersion(snapshot.ToolVersion)
	populateHostModelsDir(&snapshot, tool)
	view.snapshot = snapshot
	view.specs = l.applyCachedThinkingControls(specsFromSnapshot(tool.StateDirectory, snapshot, parsed))
	return view, nil
}

// PrepareKitConfig reserves the config file and returns its atomic write.
// Preparation must leave the serving paths intact until write is called.
type PrepareKitConfig func(python, module string) (write func() error, release func(), err error)

// Wait for setup.lock before closing Library launch admission. Resolution
// and retirement share the activation lock through any pointer recovery.
func (u *KitUpdater) withKitConfig(ctx context.Context, tool *Tool, expected *VerifiedActiveKit, commit func(writeConfig func() error) error) error {
	unlock, err := acquireKitFileLock(ctx, u.toolsRoot, activeKitLockName)
	if err != nil {
		return &kitUpdaterError{code: "lock_failed", message: err.Error(), err: err}
	}
	defer unlock()
	var write func() error
	if u.prepareComputerConfig != nil {
		var release func()
		write, release, err = u.prepareComputerConfig(tool.Python, tool.ModuleDirectory)
		if err != nil {
			return &kitUpdaterError{code: "config_update_failed", message: err.Error(), err: err}
		}
		defer release()
	}
	if err := ctx.Err(); err != nil {
		return &liveVerifyAbortError{code: "canceled", err: err}
	}
	active, err := ReadVerifiedActiveKit(u.toolsRoot, u.verifyManifestOptions())
	if err != nil && !errors.Is(err, errActivePointerNotFound) {
		return &kitUpdaterError{code: "active_read_failed", message: err.Error(), err: err}
	}
	if (active == nil) != (expected == nil) || active != nil && active.Record.Signature != expected.Record.Signature {
		return &liveVerifyAbortError{code: "active_changed", err: errors.New("serving kit changed during verification")}
	}
	return commit(write)
}

func (u *KitUpdater) setActivePointer(record *ActiveKitRecord) error {
	if record == nil {
		if err := ClearActiveKitRecord(u.toolsRoot); err != nil {
			return &kitUpdaterError{code: "active_clear_failed", message: err.Error(), err: err}
		}
		return nil
	}
	return u.writeActiveKitRecord(u.toolsRoot, *record)
}

// Only admitted switches reach this point. Publish the pointer before the
// config so even a crash cannot turn an uncommitted kit into a bundled seed.
// The rollback seed comes from configuration because the live handle can
// include a one-shot Python or module override.
func (u *KitUpdater) persistKit(ctx context.Context, next *ActiveKitRecord, prior *VerifiedActiveKit, writeConfig func() error) error {
	var restore *ActiveKitRecord
	if prior != nil {
		restore = &prior.Record
	} else if err := WriteBundledKitRecord(u.toolsRoot, u.bundledTool); err != nil {
		return &kitUpdaterError{code: "bundled_write_failed", message: err.Error(), err: err}
	}
	if err := ctx.Err(); err != nil {
		return &liveVerifyAbortError{code: "canceled", err: err}
	}
	// On rollback to the bundle, keep the active pointer until the config
	// once again names the bundle. A crash must never promote the outgoing
	// active kit to the bundled baseline.
	if next == nil && writeConfig != nil {
		if err := writeConfig(); err != nil {
			return &kitUpdaterError{code: "config_update_failed", message: err.Error(), err: err}
		}
		return u.setActivePointer(nil)
	}
	if err := u.setActivePointer(next); err != nil {
		return err
	}
	if writeConfig == nil {
		return nil
	}
	if err := writeConfig(); err != nil {
		failure := &kitUpdaterError{code: "config_update_failed", message: err.Error(), err: err}
		if recoverErr := u.setActivePointer(restore); recoverErr != nil {
			return errors.Join(failure, fmt.Errorf("restore serving kit pointer: %w", recoverErr))
		}
		return failure
	}
	return nil
}

func (u *KitUpdater) commitVerifiedKit(ctx context.Context, tool *Tool, view verifiedKitStatus, stopGen uint64) error {
	l := u.library
	var pub refreshPublication
	var generation uint64
	commit := func(writeConfig func() error) error {
		if l != nil {
			if !l.refreshMu.TryLock() {
				return &liveVerifyAbortError{code: "library_busy", err: errors.New("a foreground refresh owns the library")}
			}
			defer l.refreshMu.Unlock()
		}
		release, err := u.beginKitSwitch(ctx, stopGen)
		if err != nil {
			return err
		}
		defer release()
		if l != nil {
			l.publishMu.Lock()
			defer l.publishMu.Unlock()
			l.mu.Lock()
			changed := l.closed || l.stopGen != stopGen || l.commits != view.commits || l.specGen != view.specGen
			l.mu.Unlock()
			if changed {
				return &liveVerifyAbortError{code: "library_busy", err: errors.New("library changed during kit verification")}
			}
		}
		if err := ctx.Err(); err != nil {
			return &liveVerifyAbortError{code: "canceled", err: err}
		}
		if err := u.persistKit(ctx, &view.record, view.previous, writeConfig); err != nil {
			return err
		}
		if l == nil {
			u.toolHandle.SwapWithOrigin(tool, KitOriginActive)
			return nil
		}
		l.mu.Lock()
		defer l.mu.Unlock()
		// The launch gate now excludes disk registrations. Preserve endpoints
		// verified while the private status read was in flight.
		l.specs = l.mergeDiskRegistrationsLocked(view.specs, view.diskRegGen)
		clear(l.diskRegistrations)
		l.specGen++
		generation = l.specGen
		l.engines.pendingReady = view.ready
		u.toolHandle.SwapWithOrigin(tool, KitOriginActive)
		pub = l.commitRefreshLocked(view.snapshot, view.settled, false)
		return nil
	}
	if err := u.withKitConfig(ctx, tool, view.previous, commit); err != nil {
		return err
	}
	if l != nil {
		l.syncRefreshProfile(tool.StateDirectory, stopGen, generation)
		l.notifyRefresh(pub)
	}
	return nil
}
