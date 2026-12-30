package localmodels

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptrace"
	"runtime"
	"sync"
	"sync/atomic"
	"time"

	wire "github.com/simplexai-labs/linger/contracts-go/runnergateway"
)

const (
	weightCommitTimeout  = 5 * time.Second
	weightReceiptTimeout = 2 * time.Second
)

// A status transition may arrive before the unload has released its own
// preemption fence or ensure turn. Check again after releasing both.
func (l *Library) resumeIdleWeightUpdate(id string) {
	if l.weights == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	row := l.rowLocked(func(m wire.LocalModel) bool { return m.ID == id })
	if row != nil && row.State == "idle" && row.WeightUpdate != nil && row.WeightUpdate.State == "staged" {
		l.weights.signal()
	}
}

// Startup may abandon its idle probe, but it cannot race an offline
// transaction that crossed the submission boundary here or on a prior run.
func (l *Library) beforeWeightRestore(ctx context.Context, client *KitClient, gen uint64, id string) error {
	if l.weights == nil {
		return nil
	}
	probe, cancel := context.WithTimeout(ctx, 3*time.Second)
	l.tryWeightUpdate(probe, client, gen, id)
	cancel()
	if err := ctx.Err(); err != nil {
		return err
	}
	if !l.waitWeightCommit(ctx, id, time.Now().Add(weightCommitTimeout+weightReceiptTimeout)) {
		return errors.New("Kit weight commit awaiting confirmation")
	}
	return ctx.Err()
}

// Owner Start and lifecycle restore join an already submitted commit.
// Foreground inference gets first admission. A closed channel ends the local wait, but
// a durable job key still fences loads until Kit confirms the outcome.
func (l *Library) waitWeightCommit(ctx context.Context, id string, deadline time.Time) bool {
	if l.weights == nil {
		return true
	}
	l.mu.Lock()
	done := l.weightCommit
	same := id == "" || l.weightModel == id
	l.mu.Unlock()
	if done != nil && same {
		wait, cancel := context.WithDeadline(ctx, deadline)
		defer cancel()
		select {
		case <-done:
		case <-wait.Done():
			return false
		case <-l.ctx.Done():
			return false
		}
	}
	// An older server can lose the receipt while its subprocess is still
	// switching. A 404 cannot settle the commit or release automatic restore.
	jobs := l.weights.commits()
	return len(jobs) == 0 || id != "" && jobs[id].CommitID == ""
}

// A missing receipt leaves the update fenced. Only an ordinary owner Start
// may ask the same managed Kit to admit the currently installed deployment.
func (l *Library) startWithMissingReceipt(ctx context.Context, a Action, deadline time.Time) (*wire.LocalModelActionRefusal, bool) {
	busy := &wire.LocalModelActionRefusal{Code: "JOB_RUNNING", Detail: "the model update is awaiting confirmation"}
	check, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	if check.Err() != nil {
		return nil, false
	}
	id := a.Model
	g := l.weights.commits()[id]
	tool, gen := l.toolHandle.Snapshot()
	if !g.missingReceipt || g.awaitingRow || a.Force || len(a.UnloadFirst) != 0 || a.StageOnly || a.DeferUntilIdle || a.ForceTerminate ||
		a.TargetRevision != "" || a.ApprovedDownloadBytes != nil || tool == nil || !tool.hasManagement() || !tool.ownsLifecycle() {
		return busy, true
	}

	l.mu.Lock()
	if l.weightReconciling == id || l.weightStarts[id] != nil || l.jobs[id] != nil ||
		l.isUnloadingLocked(id) || l.isEngineRestartingLocked(id) || l.stoppingCount > 0 || l.closed {
		l.mu.Unlock()
		return busy, true
	}
	stopGen := l.stopGen
	if l.weightStarts == nil {
		l.weightStarts = make(map[string]context.CancelFunc)
	}
	l.weightStarts[id] = cancel
	l.mu.Unlock()
	defer func() {
		l.mu.Lock()
		delete(l.weightStarts, id)
		l.mu.Unlock()
	}()

	defer context.AfterFunc(l.ctx, cancel)()
	defer l.holdKit()()
	client, err := l.modelClient(check, tool, gen)
	var data []byte
	if err == nil && client != nil && client.management != "" {
		data, _, err = client.librarySnapshot(check)
	}
	if ctx.Err() != nil || !time.Now().Before(deadline) {
		return nil, false
	}
	if err != nil || data == nil || check.Err() != nil || l.toolHandle.Generation() != gen ||
		l.weights.commits()[id] != g || l.checkLaunchAllowed(stopGen) != nil {
		return busy, true
	}
	snapshot, err := mapStatus(data, l.now())
	if err == nil && snapshot.Available {
		for _, row := range snapshot.Models {
			if u := row.WeightUpdate; row.ID == id && u != nil && u.TargetRevision == g.Revision && u.State == "staged" {
				return l.startLoad(ctx, a, deadline, false)
			}
		}
	}
	return busy, true
}

// Only after Kit refused a foreground load, follow this model's original
// switch within the caller's remaining load budget. The background scheduler
// still owns the receipt. In particular a missing receipt proves nothing.
func (l *Library) awaitWeightAdmission(ctx context.Context, id string) bool {
	g := l.weights.commits()[id]
	if g.CommitID == "" || g.missingReceipt || ctx.Err() != nil {
		return false
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(l.ctx, cancel)
	defer stop()
	defer l.holdKit()()
	tool, gen := l.toolHandle.Snapshot()
	client, err := l.modelClient(ctx, tool, gen)
	if err != nil || client == nil || client.management == "" {
		return false
	}
	result, err := followWeightJob(ctx, &kitJob{client: client, id: g.CommitID}, true)
	// The scheduler can retire this same job between the two successful
	// event reads. Only a different pending job supersedes this admission.
	current := l.weights.commits()[id].CommitID
	return err == nil && result != "unknown" && ctx.Err() == nil &&
		l.toolHandle.Generation() == gen && (current == "" || current == g.CommitID)
}

// A missing receipt fences its own model only. Process the oldest due
// receipt first so an unreachable job cannot starve a newer one.
func (w *weightUpdates) commit() (string, weightGrant) {
	var model string
	var first weightGrant
	for id, g := range w.commits() {
		if g.awaitingRow {
			continue
		}
		if model == "" || g.RetryAt.Before(first.RetryAt) {
			model, first = id, g
		}
	}
	return model, first
}

func (w *weightUpdates) commits() map[string]weightGrant {
	if w == nil {
		return nil
	}
	w.load()
	w.mu.Lock()
	defer w.mu.Unlock()
	var jobs map[string]weightGrant
	for id, g := range w.grants {
		if g.CommitID != "" {
			if jobs == nil {
				jobs = make(map[string]weightGrant)
			}
			jobs[id] = g
		}
	}
	return jobs
}

// StartWeightUpdates resumes owner-approved work off the startup and Run paths.
// Only the resident Daemon starts this loop. No grants means no Kit polling.
func (l *Library) StartWeightUpdates(ctx context.Context) {
	w := l.weights
	if w == nil || !l.track(1) {
		return
	}
	go func() {
		defer l.wg.Done()
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()
		stop := context.AfterFunc(l.ctx, cancel)
		defer stop()
		w.load()
		// A platform probe for an unrelated offer must not hold up a
		// short idle window. Keep hint sampling off the job loop.
		l.wg.Go(func() {
			for {
				select {
				case <-ctx.Done():
					return
				case <-w.observe:
					l.sampleNetworkCost(ctx)
				}
			}
		})
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			case <-w.wake:
			}
			if !w.pending(l.now(), false) || l.ActiveJobCount() > 0 || l.ActiveInferenceLeaseCount() > 0 || !l.hasWeightWork() {
				continue
			}
			tool, gen := l.toolHandle.Snapshot()
			if !tool.hasManagement() || ReadOverlay(tool.StateDirectory).usesIndependentKit() {
				continue
			}
			func() {
				defer l.holdKit()()
				check, cancelCheck := context.WithTimeout(ctx, l.statusTimeout)
				defer cancelCheck()
				client, err := l.modelClient(check, tool, gen)
				if err == nil {
					l.tryWeightUpdate(ctx, client, gen, "")
				}
			}()
		}
	}()
}

// A cached row can suppress polling a stopped or older Kit, but never
// authorizes a mutation. The scheduler always reads a fresh status first.
func (l *Library) hasWeightWork() bool {
	// The successful commit may already have removed the offer.
	if id, _ := l.weights.commit(); id != "" {
		return true
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.current == nil || !l.current.Available {
		return false
	}
	for _, m := range l.current.Models {
		u := m.WeightUpdate
		if u != nil && !(m.State == "loaded" && u.State == "staged") {
			return true
		}
	}
	return false
}

func (w *weightUpdates) pending(now time.Time, restore bool) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	ready := false
	for _, g := range w.grants {
		if g.CommitID != "" {
			if restore || !g.awaitingRow && !now.Before(g.RetryAt) {
				return true
			}
			continue
		}
		if restore && (!g.Approved || !g.Staged && !g.Staging && g.Limit > 0) {
			continue
		}
		if (g.Approved || g.Staging) && !now.Before(g.RetryAt) {
			ready = true
		}
	}
	return ready
}

func (l *Library) weightBusy(ctx context.Context, gen uint64) bool {
	if ctx.Err() != nil || l.toolHandle.Generation() != gen {
		return true
	}
	if u := l.toolHandle.updater; u != nil {
		u.mu.Lock()
		busy := u.closed || u.opDone != nil
		u.mu.Unlock()
		if busy || u.speech.ActiveJobCount() != 0 || u.tts.ActiveJobCount() != 0 || u.activeInferenceCount() != 0 {
			return true
		}
	}
	path := installerLockPath(l.currentTool())
	return path != "" && l.installerLockBusy(ctx, path)
}

// The caller holds exactly one Kit reference. Check activity again under
// the lease lock immediately before reserving a stage or an idle commit.
func (l *Library) weightBusyLocked(restore bool) bool {
	if l.closed || l.stoppingCount > 0 || !restore && len(l.restoreCancels) > 0 || l.activeKitCalls > 1 ||
		l.activePreLaunch > 0 || l.prefetchActive || l.prefetchUserPreempt > 0 || len(l.engineUpgrades) > 0 ||
		len(l.pendingEngineUpgrades) > 0 || len(l.jobs) > 0 || len(l.unloading) > 0 || len(l.probes) > 0 || len(l.prefixWarmups) > 0 {
		return true
	}
	for _, a := range l.activity {
		if a.activeLeases != 0 {
			return true
		}
	}
	for _, e := range l.ensures {
		if len(e.turn) > 0 {
			return true
		}
	}
	return l.current != nil && l.hasAdoptedJobLocked(*l.current)
}

// A fresh supervised status is the only source of eligibility, stage
// verification and residency. Startup never stages or probes the network.
func (l *Library) tryWeightUpdate(ctx context.Context, client *KitClient, gen uint64, restoreID string) {
	restore := restoreID != ""
	w := l.weights
	if w == nil || client == nil || client.management == "" {
		return
	}
	w.load()
	if !w.pending(l.now(), restore) || l.weightBusy(ctx, gen) {
		return
	}
	ctx, preempt := context.WithCancel(ctx)
	defer preempt()
	l.mu.Lock()
	if l.weightBusyLocked(restore) || l.weightCancel != nil || l.weightModel != "" {
		l.mu.Unlock()
		return
	}
	l.weightCancel = preempt
	l.mu.Unlock()
	defer func() {
		l.mu.Lock()
		l.weightCancel = nil
		l.weightReconciling = ""
		if l.weightCommit != nil {
			close(l.weightCommit)
			l.weightCommit = nil
		}
		l.weightModel, l.weightRevision = "", ""
		l.mu.Unlock()
	}()
	var g weightGrant
	id := restoreID
	if restore {
		g = w.commits()[id]
	} else {
		id, g = w.commit()
	}
	if g.CommitID != "" && (restore || !l.now().Before(g.RetryAt)) {
		// Keep Start out of the gap between clearing the durable ID and
		// handing the original selection back to Kit for a late warmup.
		l.mu.Lock()
		l.weightReconciling = id
		l.mu.Unlock()
		job := &kitJob{client: client, id: g.CommitID}
		result := l.reconcileWeightCommit(ctx, job, id, g)
		l.finishWeightJob(id, g, true, true, result)
		if !restore {
			if result == "success" || result == "settled" {
				l.resumeWeightRestore(ctx, client, gen, id, g.CommitID)
			}
			if !(g.missingReceipt && !g.awaitingRow && result == "missing") {
				l.scheduleBackgroundRefresh()
			}
			if w.pending(l.now(), false) {
				w.signal()
			}
		}
		return
	}
	check, cancel := context.WithTimeout(ctx, l.statusTimeout)
	defer cancel()
	data, _, err := client.librarySnapshot(check)
	if err != nil {
		return
	}
	snapshot, err := mapStatus(data, l.now())
	if err != nil {
		return
	}
	// Commit verified rows before considering a new transfer for another
	// model. Network checks and downloads can outlast an idle window.
	ready := 0
	for i, model := range snapshot.Models {
		if model.State == "idle" && model.WeightUpdate != nil && model.WeightUpdate.State == "staged" {
			snapshot.Models[ready], snapshot.Models[i] = model, snapshot.Models[ready]
			ready++
		}
		if model.State == "loading" || model.State == "downloading" {
			return
		}
		if u := model.WeightUpdate; u != nil && u.State == "downloading" {
			// Reclaim only a preparation this Daemon had already started.
			// A restart loses the event stream and any metered exception.
			w.mu.Lock()
			g := w.grants[model.ID]
			w.mu.Unlock()
			if !restore && g.Staging && g.Revision == u.TargetRevision && ctx.Err() == nil {
				client.pauseWeights(model.ID, g.Revision)
				l.RefreshAsync()
			}
			return
		}
	}
	for _, model := range snapshot.Models {
		if restore && model.ID != restoreID {
			continue
		}
		u := model.WeightUpdate
		w.mu.Lock()
		g, ok := w.grants[model.ID]
		if g.CommitID != "" {
			w.mu.Unlock()
			continue
		}
		if ok && (model.State == "absent" || u != nil && u.TargetRevision != g.Revision) {
			_ = w.saveLocked(model.ID, weightGrant{})
		} else if u != nil && g.Approved && g.Staged && !restore && u.RemainingDownloadBytes <= g.Limit && (u.State == "available" || u.State == "paused") {
			// Kit lost its verification receipt. Re-verify through the same
			// supervised stage, with backoff if the receipt keeps vanishing.
			g.Staged = false
			g.stageFailed(l.now())
			_ = w.saveLocked(model.ID, g)
		} else if u != nil && !restore && (g.Staging || g.Approved && u.RemainingDownloadBytes != g.Limit) {
			// Retained bytes reduce the remaining authorization. Losing a
			// checkpoint cannot restore that allowance, even after restart.
			interrupted := g.Staging && g.phase == "" && u.RemainingDownloadBytes > 0 && u.RemainingDownloadBytes == g.Limit
			g.Staging = false
			if interrupted || u.RemainingDownloadBytes > g.Limit {
				g.Approved, g.anyNetwork = false, false
			} else {
				g.Limit = u.RemainingDownloadBytes
			}
			_ = w.saveLocked(model.ID, g)
		}
		w.mu.Unlock()
		if !g.Approved || u == nil || u.TargetRevision != g.Revision || l.now().Before(g.RetryAt) {
			continue
		}
		apply := u.State == "staged"
		if apply && model.State != "idle" || !apply && (restore || g.Staged || u.State != "available" && u.State != "paused") {
			continue
		}
		if !apply && !g.anyNetwork && l.sampleNetworkCost(ctx) != "unmetered" {
			w.mu.Lock()
			changed := w.grants[model.ID] == g && g.phase != "waiting_for_network"
			if changed {
				g.phase = "waiting_for_network"
				w.grants[model.ID] = g
			}
			w.mu.Unlock()
			if changed {
				l.RefreshAsync()
			}
			continue
		}
		if l.weightBusy(ctx, gen) {
			return
		}
		l.runWeightJob(ctx, client, gen, model.ID, g, apply, restore)
		return
	}
}

func (l *Library) runWeightJob(ctx context.Context, client *KitClient, gen uint64, id string, g weightGrant, apply, restore bool) {
	w := l.weights
	l.mu.Lock()
	if l.weightBusyLocked(restore) || l.weightModel != "" || l.toolHandle.Generation() != gen || ctx.Err() != nil {
		l.mu.Unlock()
		return
	}
	l.weightModel, l.weightRevision = id, g.Revision
	l.mu.Unlock()
	w.mu.Lock()
	if w.grants[id] != g {
		w.mu.Unlock()
		return
	}
	var job *kitJob
	if apply {
		// A crash after submission must lead to a read of this job, never a
		// replay of the mutation. A pending receipt is not a failed grant.
		var err error
		job, err = client.newJob()
		if err != nil {
			w.mu.Unlock()
			return
		}
		g.CommitID = job.id
		g.Approved = false
		g.Failures = 0
	} else {
		g.phase = "downloading"
		g.Staging = true
	}
	if w.saveLocked(id, g) != nil {
		w.mu.Unlock()
		return
	}
	w.mu.Unlock()
	// Foreground work can arrive while private state is being persisted.
	// Check again right before submission. Kit locks the actual offline
	// swap against loads, so never hold an ensure turn across an HTTP call.
	busy := l.weightBusy(ctx, gen)
	l.mu.Lock()
	busy = busy || l.weightBusyLocked(restore) || ctx.Err() != nil
	if apply && !busy {
		l.weightCommit = make(chan struct{})
		l.weightCancel = nil
	}
	l.mu.Unlock()
	result := "preempted"
	if !busy {
		if !restore {
			l.RefreshAsync()
		}
		if apply {
			result = l.applyWeightJob(job, id, g)
		} else {
			result = l.stageWeightJob(ctx, client, gen, id, g)
		}
	}
	l.finishWeightJob(id, g, apply, restore, result)
}

func (l *Library) finishWeightJob(id string, g weightGrant, apply, suppressRefresh bool, result string) {
	w := l.weights
	w.mu.Lock()
	if w.grants[id] == g {
		wasMissing := g.missingReceipt
		g.phase = ""
		g.Staging = !apply && (result == "unconfirmed" || result == "preempted")
		g.awaitingRow = result == "unavailable"
		g.missingReceipt = g.awaitingRow || result == "missing"
		if result != "unknown" && !g.missingReceipt {
			g.CommitID = ""
		}
		if g.missingReceipt && wasMissing {
			g.missingPolls = min(g.missingPolls+1, 4)
		} else {
			g.missingPolls = 0
		}
		switch {
		case g.missingReceipt:
			g.RetryAt = l.now().Add(min(30*time.Second<<g.missingPolls, 5*time.Minute))
		case result == "unknown":
			g.RetryAt = l.now().Add(30 * time.Second)
		case result == "not_delivered" || result == "unconfirmed" || result == "requote" || result == "checksum" || !apply && result == "failed" && g.anyNetwork:
			// Never replay an uncertain operation, spend a metered exception
			// again or charge for discarded bytes on a failed transfer.
			g.Approved, g.anyNetwork = false, false
			g.VerificationFailed = result == "checksum"
		case result == "success" && apply || result == "settled":
			g = weightGrant{}
		case result == "success":
			g.Staged = true
			g.Limit = 0
			g.anyNetwork = false
			g.RetryAt = time.Time{}
			w.signal()
		case result == "busy" || result == "preempted":
			g.Approved = true
			if !apply && result == "preempted" {
				g.phase = "queued"
				if !g.anyNetwork && (w.cost == "metered" || w.cost == "unknown") {
					g.phase = "waiting_for_network"
				}
			}
			if apply {
				g.Failures = 0
				g.Staged = true
			}
			if result == "busy" {
				g.RetryAt = l.now().Add(30 * time.Second)
			}
		case apply:
			g.Failures = 3
		default:
			g.stageFailed(l.now())
		}
		if g.missingReceipt {
			// The original job ID is already durable. Do not rewrite it
			// for read-only observations and in-process retry deadlines.
			w.grants[id] = g
		} else if err := w.saveLocked(id, g); err != nil {
			// Retain the durable job ID, but do not immediately wake the
			// scheduler to reread a receipt we cannot save.
			if apply {
				prior := w.grants[id]
				prior.RetryAt = l.now().Add(30 * time.Second)
				w.grants[id] = prior
			} else {
				w.grants[id] = weightGrant{Revision: g.Revision, Failures: 3}
			}
		}
	}
	w.mu.Unlock()
	slog.Info("local_models.weight_update_finished", "model", id, "apply", apply, "outcome", result)
	if !suppressRefresh {
		l.RefreshAsync()
	}
}

func (g *weightGrant) stageFailed(now time.Time) {
	g.Failures++
	if g.Failures >= 3 {
		g.Approved = false
	} else {
		g.RetryAt = now.Add(time.Minute << (g.Failures - 1))
	}
}

func (c *KitClient) pauseWeights(id, revision string) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, _, _ = c.runManagement(ctx, libraryActions, map[string]any{"action": "cancel", "model": id, "target_revision": revision, "keep_partial": true})
}

// The three-second startup probe is disposable. Once the lease lock grants
// submission, only the Library lifetime and the commit's own bound apply.
func (l *Library) applyWeightJob(job *kitJob, id string, g weightGrant) string {
	ctx, cancel := context.WithTimeout(l.ctx, weightCommitTimeout)
	defer cancel()
	req := map[string]any{"action": "upgrade_variant", "model": id, "target_model": id, "target_revision": g.Revision, "apply_staged": true}
	// Only the original POST can prove non-delivery. Match its actual dial
	// failure and rule out any assigned connection, including a reused one.
	// A later receipt lookup cannot reconstruct this evidence after restart.
	var connected atomic.Bool
	var failedDial atomic.Pointer[net.OpError]
	submit := httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		GotConn: func(httptrace.GotConnInfo) { connected.Store(true) },
		ConnectDone: func(_, _ string, err error) {
			var op *net.OpError
			if errors.As(err, &op) && op.Op == "dial" && !op.Timeout() {
				failedDial.Store(op)
			}
		},
	})
	if err := job.submit(submit, libraryActions, req); err != nil {
		if errors.Is(err, errKitSubmissionRejected) {
			return "not_delivered"
		}
		if dial := failedDial.Load(); dial != nil && errors.Is(err, dial) && !connected.Load() && ctx.Err() == nil {
			return "not_delivered"
		}
		// Even when the acceptance response was lost, use the rest of
		// the commit window to observe the same server job.
		slog.Debug("local_models.weight_commit_receipt_missing", "model", id)
	}
	if result, _ := followWeightJob(ctx, job, true); result != "unknown" {
		return result
	}
	return l.reconcileWeightCommit(l.ctx, job, id, g)
}

// Reconnect only to the original job. A vanished job after a server restart
// needs a fresh installed row before the restore fence can be released.
func (l *Library) reconcileWeightCommit(parent context.Context, job *kitJob, id string, g weightGrant) string {
	ctx, cancel := context.WithTimeout(parent, weightReceiptTimeout)
	defer cancel()
	result, err := followWeightJob(ctx, job, true)
	if result != "unknown" || err != nil && !errors.Is(err, kitHTTPStatus(http.StatusNotFound)) {
		return result
	}
	missing := errors.Is(err, kitHTTPStatus(http.StatusNotFound))
	data, _, err := job.client.librarySnapshot(ctx)
	if err != nil {
		return "unknown"
	}
	snapshot, err := mapStatus(data, l.now())
	if err != nil || !snapshot.Available {
		return "unknown"
	}
	for _, row := range snapshot.Models {
		if row.ID != id {
			continue
		}
		if row.State != "idle" && row.State != "loaded" {
			if missing && (row.State == "absent" || row.State == "failed") {
				return "unavailable"
			}
			return "unknown"
		}
		u := row.WeightUpdate
		if u == nil || u.TargetRevision != g.Revision {
			return "settled"
		}
		if u.State != "downloading" {
			if missing {
				return "missing"
			}
			return "unconfirmed"
		}
		return "unknown"
	}
	if missing {
		return "unavailable"
	}
	return "unknown"
}

func (l *Library) stageWeightJob(ctx context.Context, client *KitClient, gen uint64, id string, g weightGrant) string {
	req := map[string]any{"action": "upgrade_variant", "model": id, "target_model": id, "target_revision": g.Revision, "stage_only": true}
	if ctx.Err() != nil || l.toolHandle.Generation() != gen {
		return "preempted"
	}
	job, err := client.startJob(ctx, libraryActions, req)
	if err != nil {
		if ctx.Err() != nil {
			client.pauseWeights(id, g.Revision)
			return "preempted"
		}
		return "unconfirmed"
	}
	run, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	defer func() { cancel(); <-done }()
	stageTick := l.weights.stageTickInterval
	if stageTick <= 0 {
		stageTick = 5 * time.Second
	}
	costInterval := l.weights.transferCostPeriod
	if costInterval <= 0 {
		costInterval = transferNetworkPollInterval(runtime.GOOS)
	}
	go func() {
		defer close(done)
		ticker := time.NewTicker(stageTick)
		defer ticker.Stop()
		lastCostCheck := l.now()
		var probing atomic.Bool
		var probeWG sync.WaitGroup
		defer probeWG.Wait()
		for {
			select {
			case <-run.Done():
				return
			case <-ticker.C:
				if l.weightBusy(run, gen) {
					cancel()
					return
				}
				if !g.anyNetwork && l.now().Sub(lastCostCheck) >= costInterval && probing.CompareAndSwap(false, true) {
					lastCostCheck = l.now()
					probeWG.Go(func() {
						defer probing.Store(false)
						if l.sampleNetworkCost(run) != "unmetered" {
							cancel()
						}
					})
				}
				l.scheduleBackgroundRefresh()
			}
		}
	}()
	result, err := followWeightJob(run, job, false)
	if run.Err() != nil {
		client.pauseWeights(id, g.Revision)
		return "preempted"
	}
	if err != nil || result == "unknown" {
		return "unconfirmed"
	}
	return result
}

func followWeightJob(ctx context.Context, job *kitJob, apply bool) (string, error) {
	result := "unknown"
	transferred := false
	code, err := job.follow(ctx, func(raw []byte) {
		var event struct {
			Type       string
			Phase      string
			Done       uint64 `json:"done_bytes"`
			OK         bool
			Code       string
			Switched   bool
			Staged     bool
			RolledBack bool `json:"rolled_back"`
			OldIntact  bool `json:"old_intact"`
		}
		if json.Unmarshal(raw, &event) != nil {
			return
		}
		switch event.Type {
		case "progress":
			if event.Phase == "download" && event.Done > 0 {
				transferred = true
			}
		case "result":
			if event.OK && (apply && event.Switched || !apply && event.Staged) {
				result = "success"
			}
		case "error":
			switch {
			case !apply && event.Code == "CHECKSUM_MISMATCH":
				result = "checksum"
			case !apply && transferred:
				result = "requote"
			case event.RolledBack:
				result = "rolled_back"
			case apply && event.OldIntact && event.Code == "INVALID_STATE":
				result = "failed"
			case event.Code == "JOB_RUNNING" || event.Code == "INVALID_STATE":
				result = "busy"
			case event.Code != "":
				result = "failed"
			}
		}
	})
	if err != nil || code != 0 && result == "success" || apply && code == 0 && result != "success" {
		return "unknown", err
	}
	return result, nil
}
