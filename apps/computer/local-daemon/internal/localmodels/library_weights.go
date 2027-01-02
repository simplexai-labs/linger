package localmodels

import (
	"context"
	"encoding/json"
	"log/slog"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/provider/redact"
	wire "github.com/simplexai-labs/linger/contracts-go/runnergateway"
)

type weightUpdateOverlay struct {
	revision      string
	progress      *wire.LocalModelDownloadProgress
	alreadyStaged bool
	applying      bool
	cancelled     atomic.Bool
	stageDone     atomic.Bool
	cancelStage   context.CancelFunc
	done          chan struct{}
}

func (l *Library) isWeightApplyingLocked(id string) bool {
	overlay := l.weightUpdates[id]
	return overlay != nil && overlay.applying
}

type weightSwitchEvent struct {
	Type        string  `json:"type"`
	Phase       string  `json:"phase"`
	DoneBytes   float64 `json:"done_bytes"`
	TotalBytes  float64 `json:"total_bytes"`
	BytesPerSec float64 `json:"bytes_per_sec"`
	OK          bool    `json:"ok"`
	Code        string  `json:"code"`
	Message     string  `json:"message"`
}

func parseWeightSwitchEvent(raw []byte) (weightSwitchEvent, bool) {
	var e weightSwitchEvent
	if json.Unmarshal(raw, &e) != nil || !slices.Contains([]string{"phase", "progress", "result", "error"}, e.Type) {
		return weightSwitchEvent{}, false
	}
	return e, true
}

func (e weightSwitchEvent) refusal() *wire.LocalModelActionRefusal {
	code := strings.TrimSpace(e.Code)
	if !slices.Contains(errorCodes, code) {
		code = "UNKNOWN_ERROR"
	}
	return &wire.LocalModelActionRefusal{Code: code, Detail: clip(redact.Text(strings.TrimSpace(e.Message)), 4000)}
}

// applyWeightUpdateOverlaysLocked overlays live manual weight-update progress
// and last-error notices onto snapshot.Models without mutating model.State.
func (l *Library) applyWeightUpdateOverlaysLocked(snapshot *wire.LocalModelsSnapshot) {
	if snapshot == nil || !snapshot.Available {
		return
	}
	present := make(map[string]struct{}, len(snapshot.Models))
	for i := range snapshot.Models {
		model := &snapshot.Models[i]
		present[model.ID] = struct{}{}
		if model.State == "absent" {
			delete(l.weightUpdateErrors, model.ID)
			model.WeightUpdate = nil
			continue
		}
		if active := l.weightUpdates[model.ID]; active != nil {
			update := wire.LocalModelWeightUpdate{TargetRevision: active.revision}
			if model.WeightUpdate != nil {
				update = *model.WeightUpdate
			}
			inProgress := true
			update.InProgress, update.Progress, update.Error = &inProgress, cloneDownloadProgress(active.progress), nil
			model.WeightUpdate = &update
		} else if errNotice := l.weightUpdateErrors[model.ID]; errNotice != nil {
			if model.WeightUpdate == nil {
				delete(l.weightUpdateErrors, model.ID)
				continue
			}
			update := *model.WeightUpdate
			update.Progress, update.Error = cloneDownloadProgress(update.Progress), cloneLocalModelError(errNotice)
			model.WeightUpdate = &update
		}
	}
	for id := range l.weightUpdateErrors {
		if _, ok := present[id]; !ok {
			delete(l.weightUpdateErrors, id)
		}
	}
}

func (l *Library) startWeightUpdate(ctx context.Context, action Action, deadline time.Time) (*wire.LocalModelActionRefusal, bool) {
	if tool := l.currentTool(); tool == nil || !tool.installed() {
		return &wire.LocalModelActionRefusal{Code: CodeToolNotInstalled}, true
	}
	if !ValidModelID(action.Model) || !ValidWeightRevision(action.TargetRevision) {
		return &wire.LocalModelActionRefusal{Code: "INVALID_STATE", Detail: "invalid weight update target"}, true
	}
	l.mu.Lock()
	known := l.current != nil
	l.mu.Unlock()
	if !known {
		l.Refresh(ctx)
	}
	l.mu.Lock()
	if l.closed || l.stoppingCount > 0 {
		refusal := stoppingRefusal
		if l.closed {
			refusal = closedRefusal
		}
		l.mu.Unlock()
		return &refusal, true
	}
	var row *wire.LocalModel
	if l.current != nil {
		for i := range l.current.Models {
			if l.current.Models[i].ID == action.Model {
				copied := l.current.Models[i]
				row = &copied
				break
			}
		}
	}
	if row == nil {
		l.mu.Unlock()
		return &wire.LocalModelActionRefusal{Code: "MODEL_UNKNOWN"}, true
	}
	if (row.State != "idle" && row.State != "loaded") || row.WeightUpdate == nil || row.WeightUpdate.TargetRevision != action.TargetRevision {
		l.mu.Unlock()
		return &wire.LocalModelActionRefusal{Code: "INVALID_STATE", Detail: "no matching weight update is available for this model"}, true
	}
	if reason := row.WeightUpdate.BlockedReason; reason != "" {
		l.mu.Unlock()
		code := "INVALID_STATE"
		if reason == "disk_insufficient" {
			code = "DISK_INSUFFICIENT"
		} else if reason == "memory_insufficient" {
			code = "MEMORY_INSUFFICIENT"
		}
		return &wire.LocalModelActionRefusal{Code: code}, true
	}
	if l.jobs[action.Model] != nil || l.hasPendingOrActiveEngineUpgradeLocked(action.Model) ||
		l.weightUpdates[action.Model] != nil || l.isUnloadingLocked(action.Model) ||
		(row.WeightUpdate.InProgress != nil && *row.WeightUpdate.InProgress) {
		l.mu.Unlock()
		return &wire.LocalModelActionRefusal{Code: "JOB_RUNNING"}, true
	}
	if row.State == "loaded" {
		if act := l.activity[action.Model]; act != nil && act.activeLeases > 0 {
			l.mu.Unlock()
			return &wire.LocalModelActionRefusal{Code: CodeModelBusy, Detail: "model is currently answering a request"}, true
		}
	}
	alreadyStaged := row.WeightUpdate.StagedReady != nil && *row.WeightUpdate.StagedReady
	stageCtx, stageCancel := context.WithCancel(l.ctx)
	stopGen, stopCtx := l.stopGen, l.launchCtx
	overlay := &weightUpdateOverlay{
		revision:      action.TargetRevision,
		alreadyStaged: alreadyStaged,
		cancelStage:   stageCancel,
		done:          make(chan struct{}),
	}
	overlay.stageDone.Store(alreadyStaged)
	l.weightUpdates[action.Model] = overlay
	delete(l.weightUpdateErrors, action.Model)
	l.wg.Add(1)
	l.mu.Unlock()

	answer := newPendingAnswer()
	wasLoaded := row.State == "loaded"
	go func() {
		defer l.wg.Done()
		l.runWeightUpdate(action.Model, action.TargetRevision, wasLoaded, alreadyStaged, stopGen, stopCtx, stageCtx, stageCancel, overlay, answer)
	}()
	return answer.await(ctx, deadline)
}

func (l *Library) runWeightSwitchStep(stepCtx context.Context, action Action, onEvent func(weightSwitchEvent)) (*weightSwitchEvent, int, *wire.LocalModelActionRefusal) {
	launchCtx, gen, refusal := l.enterPreLaunch()
	if refusal != nil {
		return nil, -1, refusal
	}
	follow, refusal := l.startLibraryStreamWithContext(launchCtx, stepCtx, action, gen)
	l.leavePreLaunch()
	l.wg.Done()
	if refusal != nil {
		return nil, -1, refusal
	}
	type res struct {
		final *weightSwitchEvent
		code  int
	}
	done := make(chan res, 1)
	readKitEvents(l, follow, parseWeightSwitchEvent, func(events <-chan weightSwitchEvent, ended <-chan jobTailResult) {
		var final *weightSwitchEvent
		for ev := range events {
			if onEvent != nil {
				onEvent(ev)
			}
			if ev.Type == "result" || ev.Type == "error" {
				c := ev
				final = &c
			}
		}
		done <- res{final: final, code: (<-ended).exitCode}
	})
	out := <-done
	return out.final, out.code, nil
}

func (l *Library) runWeightUpdate(
	modelID, revision string,
	wasLoaded, alreadyStaged bool,
	stopGen uint64,
	stopCtx, stageCtx context.Context,
	stageCancel context.CancelFunc,
	overlay *weightUpdateOverlay,
	answer *pendingAnswer,
) {
	answered, accepted, ownsUnloading := false, false, false
	stoppedOrFenced := func(ref *wire.LocalModelActionRefusal) bool {
		if ref != nil && (*ref == stoppingRefusal || *ref == closedRefusal) {
			return true
		}
		l.mu.Lock()
		fenced := l.closed || l.stoppingCount > 0 || l.stopGen != stopGen
		l.mu.Unlock()
		return fenced || l.ctx.Err() != nil
	}
	finish := func(errNotice *wire.LocalModelError, skipRefresh bool) {
		if errNotice != nil && !slices.Contains(errorCodes, errNotice.Code) {
			copied := *errNotice
			copied.Code = "UNKNOWN_ERROR"
			errNotice = &copied
		}
		l.mu.Lock()
		overlay.applying = false
		overlay.cancelStage = nil
		if l.weightUpdates[modelID] == overlay {
			delete(l.weightUpdates, modelID)
		}
		if ownsUnloading {
			delete(l.unloading, modelID)
			ownsUnloading = false
		}
		if errNotice != nil {
			l.weightUpdateErrors[modelID] = errNotice
		} else {
			delete(l.weightUpdateErrors, modelID)
		}
		l.signalLocked()
		l.mu.Unlock()
		stageCancel()
		if !skipRefresh && !stoppedOrFenced(nil) {
			l.Refresh(l.ctx)
		}
		close(overlay.done)
	}
	stepErr := func(final *weightSwitchEvent, fallback string) *wire.LocalModelError {
		if final != nil && final.Type == "error" {
			ref := final.refusal()
			return &wire.LocalModelError{Code: ref.Code, Detail: ref.Detail}
		}
		return &wire.LocalModelError{Code: "UNKNOWN_ERROR", Detail: fallback}
	}

	if !alreadyStaged {
		final, code, ref := l.runWeightSwitchStep(stageCtx, Action{
			Name: actionUpgradeVariant, Model: modelID, TargetModel: modelID, TargetRevision: revision, StageOnly: true,
		}, func(ev weightSwitchEvent) {
			if !answered && (ev.Type == "phase" || ev.Type == "progress" || ev.Type == "result") {
				answered, accepted = true, true
				answer.give(nil)
				if ev.Type != "progress" {
					l.publishEngineUpgradeSnapshot(true)
				}
			}
			if ev.Type == "progress" {
				step := "download"
				if ev.Phase == "verify" {
					step = "verify"
				}
				p := &wire.LocalModelDownloadProgress{Step: step, DoneBytes: bytesValue(ev.DoneBytes), TotalBytes: bytesValue(ev.TotalBytes)}
				if step == "download" {
					rate := bytesValue(ev.BytesPerSec)
					p.BytesPerSecond = &rate
				}
				l.mu.Lock()
				overlay.progress = p
				l.mu.Unlock()
				l.publishEngineUpgradeSnapshot(false)
			} else if ev.Type == "error" && !answered {
				answered = true
				answer.give(ev.refusal())
			}
		})
		overlay.stageDone.Store(true)
		if stoppedOrFenced(ref) {
			if !answered {
				if ref == nil {
					r := stoppingRefusal
					ref = &r
				}
				answer.give(ref)
			}
			finish(nil, true)
			return
		}
		if ref != nil || !accepted {
			if !answered {
				if ref == nil {
					ref = &wire.LocalModelActionRefusal{Code: CodeToolFailed, Detail: "localmodels exited without a result"}
				}
				answer.give(ref)
			}
			finish(nil, false)
			return
		}
		if final == nil || final.Type != "result" || !final.OK || code != 0 {
			if overlay.cancelled.Load() || (final != nil && final.Code == "CANCELLED") || code == 130 {
				finish(nil, false)
				return
			}
			finish(stepErr(final, "weight update staging failed"), false)
			return
		}
	} else {
		answered, accepted = true, true
		answer.give(nil)
		l.publishEngineUpgradeSnapshot(true)
	}
	if stoppedOrFenced(nil) {
		finish(nil, true)
		return
	}
	if overlay.cancelled.Load() {
		finish(nil, false)
		return
	}

	// Acquire ensure.turn before flipping overlay.applying so the lock order
	// (ensure.turn -> l.mu) matches EnsureLoaded and cannot invert.
	l.mu.Lock()
	ensure := l.ensures[modelID]
	if ensure == nil {
		ensure = &ensureLoad{turn: make(chan struct{}, 1)}
		l.ensures[modelID] = ensure
	}
	l.mu.Unlock()
	select {
	case ensure.turn <- struct{}{}:
	case <-stageCtx.Done():
		finish(nil, stoppedOrFenced(nil))
		return
	case <-stopCtx.Done():
		finish(nil, true)
		return
	case <-l.ctx.Done():
		finish(nil, true)
		return
	}
	defer func() { <-ensure.turn }()

	busyErr := func() *wire.LocalModelError {
		return &wire.LocalModelError{Code: "JOB_RUNNING", Detail: "model is currently answering a request; retry once it is idle"}
	}
	var (
		needUnload     bool
		invalidated    []string
		teardownCtx    context.Context
		teardownCancel context.CancelFunc
		preemptHandle  *idleWarmupHandle
	)
	l.mu.Lock()
	if l.closed || l.stoppingCount > 0 || l.stopGen != stopGen || l.ctx.Err() != nil {
		l.mu.Unlock()
		finish(nil, true)
		return
	}
	if overlay.cancelled.Load() {
		l.mu.Unlock()
		finish(nil, false)
		return
	}
	liveLoaded := wasLoaded
	if cur := l.rowLocked(func(m wire.LocalModel) bool { return m.ID == modelID }); cur != nil {
		liveLoaded = cur.State == "loaded"
	}
	if liveLoaded {
		if l.isUnloadingLocked(modelID) || (l.activity[modelID] != nil && l.activity[modelID].activeLeases > 0) {
			l.mu.Unlock()
			finish(busyErr(), false)
			return
		}
		l.unloading[modelID] = struct{}{}
		ownsUnloading = true
		l.cancelProbeLocked(modelID)
		invalidated = l.cancelPrefixWarmupLocked(modelID)
		teardownCtx, teardownCancel = context.WithCancel(stopCtx)
		preemptHandle = &idleWarmupHandle{cancel: teardownCancel}
		l.idlePreempt[modelID] = append(l.idlePreempt[modelID], preemptHandle)
		needUnload = true
	}
	overlay.applying = true
	overlay.cancelStage = nil
	l.mu.Unlock()
	if needUnload {
		clearPreempt := func() {
			l.mu.Lock()
			if preemptHandle != nil {
				list := slices.DeleteFunc(l.idlePreempt[modelID], func(item *idleWarmupHandle) bool { return item == preemptHandle })
				if len(list) == 0 {
					delete(l.idlePreempt, modelID)
				} else {
					l.idlePreempt[modelID] = list
				}
				preemptHandle = nil
			}
			l.mu.Unlock()
			teardownCancel()
		}
		defer clearPreempt()
		l.notifyBeforeModelTeardown()
		l.notifyPrefixWarmupInvalidatedModels(invalidated)
		l.mu.Lock()
		act := l.activity[modelID]
		preempted := preemptHandle.preempted.Load() || teardownCtx.Err() != nil || (act != nil && act.activeLeases > 0)
		l.mu.Unlock()
		if stoppedOrFenced(nil) {
			clearPreempt()
			finish(nil, true)
			return
		}
		if preempted {
			clearPreempt()
			finish(busyErr(), false)
			return
		}
		unloadCtx, cancel := context.WithTimeout(teardownCtx, l.actionTimeout)
		stdout, code, err := l.runOnce(unloadCtx, Action{Name: ActionUnload, Model: modelID})
		cancel()
		wasPreempted := preemptHandle.preempted.Load()
		clearPreempt()
		if stoppedOrFenced(nil) {
			finish(nil, true)
			return
		}
		if ref := documentRefusal(stdout, code, err); ref != nil {
			if wasPreempted {
				finish(busyErr(), false)
				return
			}
			finish(&wire.LocalModelError{Code: ref.Code, Detail: ref.Detail}, false)
			return
		}
		l.runtimeChanged()
		if wasPreempted {
			finish(busyErr(), false)
			return
		}
	}
	if stoppedOrFenced(nil) {
		finish(nil, true)
		return
	}
	// localmodels requires a fresh hardware status sample (<= 30s) before apply_staged.
	l.Refresh(l.ctx)
	if stoppedOrFenced(nil) {
		finish(nil, true)
		return
	}
	final, code, ref := l.runWeightSwitchStep(context.Background(), Action{
		Name: actionUpgradeVariant, Model: modelID, TargetModel: modelID, TargetRevision: revision, ApplyStaged: true,
	}, nil)
	if stoppedOrFenced(ref) {
		finish(nil, true)
		return
	}
	if ref != nil {
		finish(&wire.LocalModelError{Code: ref.Code, Detail: ref.Detail}, false)
		return
	}
	if final == nil || final.Type != "result" || !final.OK || code != 0 {
		finish(stepErr(final, "weight update activation failed"), false)
		return
	}
	slog.Info("local_models.weight_update_succeeded", "model", modelID)
	finish(nil, false)
	if wasLoaded {
		l.runtimeChanged()
	}
}

func (l *Library) cancelWeightUpdate(ctx context.Context, modelID string, deadline time.Time) (*wire.LocalModelActionRefusal, bool, bool) {
	l.mu.Lock()
	overlay := l.weightUpdates[modelID]
	var revision string
	if overlay != nil {
		if overlay.applying || overlay.alreadyStaged {
			l.mu.Unlock()
			return &wire.LocalModelActionRefusal{Code: "INVALID_STATE", Detail: "weight update is activating and cannot be cancelled"}, true, true
		}
		if overlay.stageDone.Load() {
			overlay.cancelled.Store(true)
			cancelFn := overlay.cancelStage
			overlay.cancelStage = nil
			l.mu.Unlock()
			if cancelFn != nil {
				cancelFn()
			}
			return nil, awaitDone(ctx, deadline, overlay.done), true
		}
		revision = overlay.revision
	} else if l.current != nil {
		for i := range l.current.Models {
			row := &l.current.Models[i]
			if row.ID == modelID && row.WeightUpdate != nil && row.WeightUpdate.InProgress != nil &&
				*row.WeightUpdate.InProgress && ValidWeightRevision(row.WeightUpdate.TargetRevision) {
				revision = row.WeightUpdate.TargetRevision
				break
			}
		}
	}
	l.mu.Unlock()
	if revision == "" {
		return nil, false, false
	}
	ref, ok := l.runAction(ctx, Action{Name: ActionCancel, Model: modelID, TargetRevision: revision, KeepPartial: true}, deadline)
	if overlay == nil {
		return ref, ok, true
	}
	if ref == nil && ok {
		l.mu.Lock()
		var cancelFn context.CancelFunc
		if l.weightUpdates[modelID] == overlay && !overlay.applying {
			overlay.cancelled.Store(true)
			cancelFn = overlay.cancelStage
			overlay.cancelStage = nil
		}
		l.mu.Unlock()
		if cancelFn != nil {
			cancelFn()
		}
		return nil, awaitDone(ctx, deadline, overlay.done), true
	}
	if ref != nil && ref.Code == "INVALID_STATE" {
		l.mu.Lock()
		stillStaging := l.weightUpdates[modelID] == overlay && !overlay.applying
		var cancelFn context.CancelFunc
		if stillStaging {
			overlay.cancelled.Store(true)
			cancelFn = overlay.cancelStage
			overlay.cancelStage = nil
		}
		l.mu.Unlock()
		if stillStaging {
			if cancelFn != nil {
				cancelFn()
			}
			return nil, awaitDone(ctx, deadline, overlay.done), true
		}
	}
	return ref, ok, true
}

func awaitDone(ctx context.Context, deadline time.Time, done <-chan struct{}) bool {
	timer := time.NewTimer(time.Until(deadline))
	defer timer.Stop()
	select {
	case <-done:
		return true
	case <-timer.C:
	case <-ctx.Done():
	}
	select {
	case <-done:
		return true
	default:
		return false
	}
}
