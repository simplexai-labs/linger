package localmodels

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/kitpolicy"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/process"
	wire "github.com/simplexai-labs/linger/contracts-go/runnergateway"
)

func (t *Tool) hasModule(name string) bool {
	if t == nil || t.ModuleDirectory == "" {
		return false
	}
	info, err := os.Lstat(filepath.Join(t.ModuleDirectory, "localmodels", name))
	return err == nil && info.Mode().IsRegular()
}

// Select the transport from the installed Kit, never from a failed request.
func (t *Tool) hasModelServer() bool { return t.hasModule("model_server.py") }

// Only a pre-HTTP installation returns (nil, nil). A failed handshake or
// request must never reroute a capability check through a different Kit.
func (l *Library) modelClient(ctx context.Context, tool *Tool, gen uint64) (*KitClient, error) {
	if !tool.hasModelServer() {
		if tool.ownsLifecycle() || tool.hasManagement() {
			return nil, errors.New("managed Kit is missing its model server")
		}
		return nil, nil
	}
	select {
	case l.kitGate <- struct{}{}:
		defer func() { <-l.kitGate }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	child := l.prepareKitProcess(ctx, tool, gen)
	if child == nil {
		return nil, errors.New("Kit model server unavailable")
	}
	return child.client, nil
}

// Protect the supervised process through the last response chunk, even if
// another goroutine unloads the last chat model.
func (l *Library) holdKit() func() {
	if l == nil {
		return func() {}
	}
	l.mu.Lock()
	l.activeKitCalls++
	l.mu.Unlock()
	return func() {
		l.mu.Lock()
		l.activeKitCalls--
		if l.activeKitCalls == 0 && l.kitStopDeferred {
			l.syncKitProcessLocked()
		}
		l.mu.Unlock()
	}
}

// Coalesce changes while a child starts. Read the latest load
// state after acquiring the gate so a stop or swap cannot be dropped.
func (l *Library) syncKitProcessLocked() {
	if l.closed || l.kitSyncPending || l.kitGate == nil {
		return
	}
	l.kitSyncPending = true
	l.wg.Go(func() {
		// Never close a just-started server in the middle of a status read.
		l.refreshMu.Lock()
		defer l.refreshMu.Unlock()
		l.kitGate <- struct{}{}
		defer func() { <-l.kitGate }()
		tool, gen := l.toolHandle.Snapshot()
		// Re-read selection after a source switch. Standby may keep an
		// existing server, but a refresh after explicit stop cannot start one.
		standby := l.kitProcess != nil && tool.ownsLifecycle() && ReadOverlay(tool.StateDirectory).UsesLocalKit()
		l.mu.Lock()
		l.kitSyncPending = false
		loaded := !l.closed && l.stoppingCount == 0 && (standby || len(l.piInstances) > 0 || len(l.probes) > 0)
		l.kitStopDeferred = !loaded && !l.closed && l.activeKitCalls > 0
		deferStop := l.kitStopDeferred
		l.mu.Unlock()
		if deferStop {
			return
		}
		if loaded && tool.hasModelServer() {
			l.prepareKitProcess(l.ctx, tool, gen)
		} else {
			l.stopKitProcess()
		}
	})
}

// One supervised process serves the Library. The pipe carries only its handshake.
type kitProcess struct {
	client     *KitClient
	generation uint64
	cmd        *exec.Cmd
	input      io.WriteCloser
	pipe       *os.File
	done       chan struct{}
}

func (r *kitProcess) kill() { _ = r.cmd.Process.Kill() }

func (l *Library) stopKitProcess() {
	if r := l.kitProcess; r != nil {
		l.kitProcess = nil
		l.setActiveKitClient(nil)
		r.stop()
	}
}

// stopStaleKitProcessLocked retires any supervised ModelServer belonging to an
// older ToolHandle generation. Caller MUST hold kitGate.
func (l *Library) stopStaleKitProcessLocked(currentGen uint64) {
	if l.kitProcess != nil && l.kitProcess.generation != currentGen {
		l.stopKitProcess()
	}
}

// swapAndRetireForRollback atomically verifies queue drain state under
// refreshMu -> kitGate, runs swapFn to switch ToolHandle, and retires any
// stale drained ModelServer so no replacement ModelServer can sneak in between
// drain verification and retirement.
func (l *Library) swapAndRetireForRollback(verifyDrained func() error, swapFn func()) error {
	if l == nil {
		if swapFn != nil {
			swapFn()
		}
		return nil
	}
	l.refreshMu.Lock()
	defer l.refreshMu.Unlock()
	if l.kitGate != nil {
		l.kitGate <- struct{}{}
		defer func() { <-l.kitGate }()
	}
	if verifyDrained != nil {
		if err := verifyDrained(); err != nil {
			return err
		}
	}
	if swapFn != nil {
		swapFn()
	}
	_, gen := l.toolHandle.Snapshot()
	l.stopStaleKitProcessLocked(gen)
	return nil
}

// stopStaleKitProcess retires any supervised ModelServer belonging to an older
// ToolHandle generation (called under refreshMu after a Kit swap commits).
func (l *Library) stopStaleKitProcess(currentGen uint64) {
	if l == nil || l.kitGate == nil {
		return
	}
	l.kitGate <- struct{}{}
	defer func() { <-l.kitGate }()
	l.stopStaleKitProcessLocked(currentGen)
}

type activeKitEntry struct {
	client *KitClient
	seq    uint64
}

func (l *Library) liveKitSnapshot() (*KitClient, uint64) {
	if l == nil {
		return nil, 0
	}
	entry := l.activeKitClient.Load()
	if entry == nil || entry.client == nil {
		return nil, 0
	}
	if entry.client.done != nil {
		select {
		case <-entry.client.done:
			return nil, 0
		default:
		}
	}
	return entry.client, entry.seq
}

func (l *Library) liveKitClient() *KitClient {
	c, _ := l.liveKitSnapshot()
	return c
}

// UnifiedQueueActive reports whether the currently running supervised
// ModelServer both advertises host-wide WS3 unified model queue admission
// ("unified_queue": true) and proxies Pi chat traffic ("chat": true).
// Control-only Kits (chat=false) keep Pi on direct engine endpoints, so Node
// ModelQueue admission must remain active.
func (l *Library) UnifiedQueueActive() bool {
	c := l.liveKitClient()
	return c != nil && c.UnifiedQueue() && c.ChatEnabled()
}

func (l *Library) setActiveKitClient(client *KitClient) {
	if l == nil {
		return
	}
	if client == nil {
		l.activeKitClient.Store(nil)
		l.notifyUnifiedQueueChange(false)
		return
	}
	seq := l.kitProcessSeq.Add(1)
	l.activeKitClient.Store(&activeKitEntry{client: client, seq: seq})
	l.notifyUnifiedQueueChange(client.UnifiedQueue() && client.ChatEnabled())
}

func (l *Library) clearActiveKitClientIfDone(done <-chan struct{}) {
	if l == nil || done == nil {
		return
	}
	entry := l.activeKitClient.Load()
	if entry != nil && entry.client != nil && entry.client.done == done && l.activeKitClient.CompareAndSwap(entry, nil) {
		l.notifyUnifiedQueueChange(false)
	}
}

func (l *Library) notifyUnifiedQueueChange(active bool) {
	if l == nil || l.onUnifiedQueueChanged == nil {
		return
	}
	l.unifiedQueueNotifyMu.Lock()
	if l.unifiedQueueNotified && l.lastUnifiedQueueActive == active {
		l.unifiedQueueNotifyMu.Unlock()
		return
	}
	l.unifiedQueueNotified = true
	l.lastUnifiedQueueActive = active
	cb := l.onUnifiedQueueChanged
	l.unifiedQueueNotifyMu.Unlock()
	cb(active)
}

// QueueDrainer returns a live, fail-closed UnifiedQueueDrainer backed by the
// Library's supervised ModelServer. When the active Kit does not advertise
// unified_queue: true (or no ModelServer is running), draining is a clean no-op
// preserving legacy Kit swap behavior.
func (l *Library) QueueDrainer() UnifiedQueueDrainer {
	if l == nil {
		return nil
	}
	return &libraryQueueDrainer{library: l}
}

type drainPhase int

const (
	drainPhaseIdle drainPhase = iota
	// drainPhaseNoWS3 records that BeginDrain verified no WS3 ModelServer was
	// active at targetSeq; any subsequent WS3 startup invalidates this no-op.
	drainPhaseNoWS3
	// drainPhaseUncertain records that POST /v1/queue/drain failed with a
	// non-HTTP transport/timeout error where ModelServer may have accepted the
	// drain before the response was lost; recovery probes /v1/queue/status and
	// recycles ONLY if the server actually entered QUIESCING (never killing
	// active inference or a still-ACTIVE server).
	drainPhaseUncertain
	// drainPhaseQuiescing records that POST /v1/queue/drain returned 202
	// draining=true for (targetClient, targetSeq), while active inference may
	// still be finishing (canExitDrained not yet confirmed).
	drainPhaseQuiescing
	// drainPhaseDrained records that /v1/queue/status confirmed QUIESCING with
	// canExitDrained=true for (targetClient, targetSeq).
	drainPhaseDrained
)

const defaultUncertainDrainConfirmWindow = 2 * time.Second

type libraryQueueDrainer struct {
	library                *Library
	uncertainConfirmWindow time.Duration
	pollInterval           time.Duration

	mu           sync.Mutex
	phase        drainPhase
	targetClient *KitClient
	targetSeq    uint64
	active       *QueueClientDrainer
}

func (d *libraryQueueDrainer) effectiveUncertainConfirmWindow() time.Duration {
	if d != nil && d.uncertainConfirmWindow > 0 {
		return d.uncertainConfirmWindow
	}
	return defaultUncertainDrainConfirmWindow
}

func (d *libraryQueueDrainer) effectivePollInterval() time.Duration {
	if d != nil && d.pollInterval > 0 {
		return d.pollInterval
	}
	return DefaultQueuePollInterval
}

func (d *libraryQueueDrainer) BeginDrain(ctx context.Context, mode string) (bool, error) {
	client, seq := d.library.liveKitSnapshot()
	if client == nil || !client.UnifiedQueue() {
		d.mu.Lock()
		d.phase = drainPhaseNoWS3
		d.targetClient = client
		d.targetSeq = seq
		d.active = nil
		d.mu.Unlock()
		return true, nil
	}
	qc, err := client.QueueClient()
	if err != nil {
		d.mu.Lock()
		d.phase = drainPhaseIdle
		d.targetClient = nil
		d.targetSeq = 0
		d.active = nil
		d.mu.Unlock()
		return false, err
	}
	drainer := &QueueClientDrainer{
		Client: qc,
		Recover: func(rctx context.Context) error {
			return d.library.recoverKitProcessAfterFailedSwap(rctx, client)
		},
	}
	// Invoke POST /v1/queue/drain BEFORE recording drainPhaseQuiescing so a
	// definitive HTTP rejection leaves a still-serving ModelServer untouched on
	// failed-swap recovery, while an ambiguous transport/timeout failure records
	// drainPhaseUncertain so recovery probes /v1/queue/status and never strands
	// a server whose 202 reply was lost in transit.
	res, err := qc.Drain(ctx, mode)
	if err != nil {
		var qErr *QueueError
		definitiveHTTPRejection := errors.As(err, &qErr) && qErr.HTTPStatus >= 400 && qErr.HTTPStatus < 600
		d.mu.Lock()
		if definitiveHTTPRejection {
			d.phase = drainPhaseIdle
			d.targetClient = nil
			d.targetSeq = 0
			d.active = nil
		} else {
			d.phase = drainPhaseUncertain
			d.targetClient = client
			d.targetSeq = seq
			d.active = drainer
		}
		d.mu.Unlock()
		return false, err
	}
	if !res.Draining {
		d.mu.Lock()
		d.phase = drainPhaseIdle
		d.targetClient = nil
		d.targetSeq = 0
		d.active = nil
		d.mu.Unlock()
		return false, fmt.Errorf("%w: drain response reported draining=false", ErrQueueNotQuiescing)
	}
	d.mu.Lock()
	d.phase = drainPhaseQuiescing
	d.targetClient = client
	d.targetSeq = seq
	d.active = drainer
	d.mu.Unlock()
	// Verify authoritative QUIESCING lifecycle and generation stability via
	// DrainStatus (which promotes to drainPhaseDrained when canExitDrained).
	return d.DrainStatus(ctx)
}

func (d *libraryQueueDrainer) DrainStatus(ctx context.Context) (bool, error) {
	d.mu.Lock()
	phase := d.phase
	targetClient := d.targetClient
	targetSeq := d.targetSeq
	active := d.active
	d.mu.Unlock()

	curClient, curSeq := d.library.liveKitSnapshot()
	if phase == drainPhaseNoWS3 {
		if curClient != nil && curClient.UnifiedQueue() {
			d.mu.Lock()
			if d.phase == drainPhaseNoWS3 && d.targetSeq == targetSeq {
				d.phase = drainPhaseIdle
				d.targetClient = nil
				d.targetSeq = 0
			}
			d.mu.Unlock()
			return false, fmt.Errorf("%w: WS3 ModelServer started after no-op drain check", ErrQueueNotQuiescing)
		}
		return true, nil
	}
	if (phase != drainPhaseQuiescing && phase != drainPhaseDrained) ||
		active == nil || targetClient == nil || curClient != targetClient || curSeq != targetSeq {
		return false, fmt.Errorf("%w: supervised ModelServer changed or exited during drain", ErrQueueNotQuiescing)
	}
	canExit, err := active.DrainStatus(ctx)
	if err != nil {
		return false, err
	}
	afterClient, afterSeq := d.library.liveKitSnapshot()
	if afterClient != targetClient || afterSeq != targetSeq {
		return false, fmt.Errorf("%w: supervised ModelServer changed during drain status poll", ErrQueueNotQuiescing)
	}
	if canExit {
		d.mu.Lock()
		if d.targetClient == targetClient && d.targetSeq == targetSeq && d.phase == drainPhaseQuiescing {
			d.phase = drainPhaseDrained
		}
		d.mu.Unlock()
	}
	return canExit, nil
}

// VerifyDrainedForCommit revalidates right before swap activation that the
// supervised ModelServer generation matches what was drained (or that no WS3
// ModelServer started since the no-op drain check).
func (d *libraryQueueDrainer) VerifyDrainedForCommit() error {
	d.mu.Lock()
	phase := d.phase
	targetClient := d.targetClient
	targetSeq := d.targetSeq
	d.mu.Unlock()

	curClient, curSeq := d.library.liveKitSnapshot()
	switch phase {
	case drainPhaseNoWS3:
		if curClient != nil && curClient.UnifiedQueue() {
			return fmt.Errorf("%w: WS3 ModelServer started before Kit swap commit", ErrQueueNotQuiescing)
		}
		return nil
	case drainPhaseDrained:
		if targetClient == nil || curClient != targetClient || curSeq != targetSeq {
			return fmt.Errorf("%w: supervised ModelServer replaced before Kit swap commit", ErrQueueNotQuiescing)
		}
		return nil
	default:
		return fmt.Errorf("%w: unified queue drain not confirmed before Kit swap commit", ErrQueueNotQuiescing)
	}
}

func (d *libraryQueueDrainer) RecoverAfterFailedSwap(ctx context.Context) error {
	d.mu.Lock()
	phase := d.phase
	targetClient := d.targetClient
	targetSeq := d.targetSeq
	active := d.active
	d.phase = drainPhaseIdle
	d.targetClient = nil
	d.targetSeq = 0
	d.active = nil
	d.mu.Unlock()

	if phase == drainPhaseIdle || phase == drainPhaseNoWS3 || active == nil || targetClient == nil {
		return nil
	}
	if phase == drainPhaseDrained {
		return active.RecoverAfterFailedSwap(ctx)
	}
	// phase == drainPhaseQuiescing or drainPhaseUncertain: active inference may
	// still be running, or (for drainPhaseUncertain) a timed-out POST
	// /v1/queue/drain may still be accepted shortly after the first status probe.
	// NEVER kill active inference or a server that stays ACTIVE past the confirm
	// window; poll until canExitDrained becomes true, or hand off safe deferred
	// recycling to a Library-tracked goroutine if ctx expires first.
	var uncertainGraceUntil time.Time
	if phase == drainPhaseUncertain {
		uncertainGraceUntil = time.Now().Add(d.effectiveUncertainConfirmWindow())
	}
	canExit, done := d.waitQuiescingSafeToRecycle(ctx, targetClient, targetSeq, active, uncertainGraceUntil)
	if done {
		return nil
	}
	if canExit {
		return active.RecoverAfterFailedSwap(ctx)
	}
	if d.library.track(1) {
		go func() {
			defer d.library.wg.Done()
			ready, finished := d.waitQuiescingSafeToRecycle(d.library.ctx, targetClient, targetSeq, active, uncertainGraceUntil)
			if finished || !ready {
				return
			}
			recoverCtx, cancel := context.WithTimeout(d.library.ctx, DefaultQueueControlTimeout)
			defer cancel()
			if err := active.RecoverAfterFailedSwap(recoverCtx); err != nil {
				slog.Warn("local_models.deferred_queue_recover_failed", "error", err)
			}
		}()
	}
	return errors.New("deferred quiescing ModelServer recovery while active inference finishes")
}

func (d *libraryQueueDrainer) waitQuiescingSafeToRecycle(
	ctx context.Context,
	targetClient *KitClient,
	targetSeq uint64,
	active *QueueClientDrainer,
	uncertainGraceUntil time.Time,
) (canExit bool, alreadyGone bool) {
	check := func() (bool, bool) {
		curClient, curSeq := d.library.liveKitSnapshot()
		if curClient != targetClient || curSeq != targetSeq {
			return false, true
		}
		probeStartedAt := time.Now()
		snap, err := active.Client.Status(ctx)
		if err != nil {
			return false, false
		}
		switch snap.Lifecycle {
		case "QUIESCING":
			return snap.CanExitDrained, false
		case "DRAINED":
			return true, false
		case "ACTIVE", "READY":
			// For an uncertain (timed-out/transport-error) drain POST, require a
			// literal ACTIVE or READY confirmation from a probe initiated AT OR AFTER
			// uncertainGraceUntil before sparing the server and abandoning recovery.
			if !uncertainGraceUntil.IsZero() && probeStartedAt.Before(uncertainGraceUntil) {
				return false, false
			}
			return false, true
		default:
			// Never abandon recovery on an unrecognized lifecycle; recycle once
			// canExitDrained=true and otherwise keep polling until the server
			// exits, drains, or reports a confirmed post-grace ACTIVE state.
			return snap.CanExitDrained, false
		}
	}
	if ready, gone := check(); ready || gone {
		return ready, gone
	}
	ticker := time.NewTicker(d.effectivePollInterval())
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return false, false
		case <-targetClient.done:
			return false, true
		case <-ticker.C:
			if ready, gone := check(); ready || gone {
				return ready, gone
			}
		}
	}
}

func (l *Library) recoverKitProcessAfterFailedSwap(ctx context.Context, drainedClient *KitClient) error {
	if l == nil || drainedClient == nil || l.isStoppingOrClosed() {
		return nil
	}
	l.refreshMu.Lock()
	select {
	case l.kitGate <- struct{}{}:
	case <-ctx.Done():
		l.refreshMu.Unlock()
		return ctx.Err()
	}
	stopped := false
	if l.kitProcess != nil && l.kitProcess.client == drainedClient {
		l.stopKitProcess()
		stopped = true
	}
	<-l.kitGate
	l.refreshMu.Unlock()
	if !stopped || l.isStoppingOrClosed() {
		return nil
	}
	snap := l.Refresh(ctx)
	if !snap.Available {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.New("could not restore ModelServer after failed Kit swap")
	}
	return nil
}

func (r *kitProcess) stop() {
	if r.client != nil {
		r.client.Close()
	}
	_ = r.input.Close()
	_ = r.pipe.Close()
	select {
	case <-r.done:
	case <-time.After(time.Second):
		r.kill()
		<-r.done
	}
}

// Called with kitGate held. A Kit swap invalidates even a reader whose
// interpreter and module paths are unchanged.
func (l *Library) prepareKitProcess(ctx context.Context, tool *Tool, gen uint64) *kitProcess {
	l.mu.Lock()
	unavailable := l.closed || l.stoppingCount > 0
	l.mu.Unlock()
	if unavailable || ctx.Err() != nil {
		return nil
	}
	if active, current := l.toolHandle.Snapshot(); ctx.Err() != nil || l.ctx.Err() != nil || gen != current || active == nil || tool == nil || *active != *tool {
		return nil
	}
	if r := l.kitProcess; r != nil {
		select {
		case <-r.done:
		default:
			if gen == r.generation && r.client != nil {
				return r
			}
		}
		l.stopKitProcess()
	}
	if tool == nil || tool.Python == "" || tool.StateDirectory == "" || tool.ModuleDirectory == "" {
		return nil
	}
	cmd := tool.commandArgs(l.environment, []string{"-P", "-s", "-S", "-m", "localmodels.model_server", "--parent", "--base-dir", tool.BaseDirectory})
	input, err := cmd.StdinPipe()
	if err != nil {
		return nil
	}
	// Own the read end so Wait can reap a failed reader even while idle.
	pipe, out, err := os.Pipe()
	if err != nil {
		_ = input.Close()
		return nil
	}
	diagnostics := &process.TailWriter{Limit: 4096}
	detail := func() string { return clipTail(redactSetupText(diagnostics.String()), 320) }
	cmd.Stderr = diagnostics
	cmd.WaitDelay = time.Second
	cmd.Stdout = out
	err = cmd.Start()
	_ = out.Close()
	if err != nil {
		slog.Warn("local_models.kit_start_failed", "error", err)
		_ = pipe.Close()
		return nil
	}
	r := &kitProcess{
		generation: gen, cmd: cmd, input: input, pipe: pipe,
		done: make(chan struct{}),
	}
	l.kitProcess = r
	go func() {
		if err := cmd.Wait(); err != nil && l.ctx.Err() == nil {
			slog.Warn("local_models.kit_exit", "exit_code", cmd.ProcessState.ExitCode(), "detail", detail())
		}
		close(r.done)
		l.clearActiveKitClientIfDone(r.done)
	}()
	ready, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	stop := context.AfterFunc(ready, r.kill)
	line, err := bufio.NewReaderSize(pipe, 4096).ReadSlice('\n')
	var info struct {
		Schema, Token         string
		Management            string `json:"management_token"`
		PrivateStatus         bool   `json:"private_status"`
		UnifiedQueue          bool   `json:"unified_queue"`
		Chat, Audio, Capacity bool
		Port                  int
	}
	if !stop() || ready.Err() != nil || err != nil || json.Unmarshal(line, &info) != nil || info.Schema != "localmodels.model-server/v1" || info.Port < 1 || info.Port > 65535 {
		l.stopKitProcess()
		if ctx.Err() == nil {
			slog.Warn("local_models.kit_start_failed", "stage", "handshake", "timeout", ready.Err() != nil, "detail", detail())
		}
		return nil
	}
	r.client, err = NewKitClient(fmt.Sprintf("http://127.0.0.1:%d", info.Port), info.Token)
	if err != nil {
		l.stopKitProcess()
		return nil
	}
	if tool.hasManagement() {
		if !kitToken.MatchString(info.Management) || info.Management == info.Token {
			slog.Warn("local_models.kit_start_failed", "stage", "management_auth")
			l.stopKitProcess()
			return nil
		}
		r.client.management = info.Management
		r.client.privateStatus = info.PrivateStatus
		r.client.region = func() string { return tool.downloadRegion(l.environment) }
	}
	if info.UnifiedQueue {
		if !kitToken.MatchString(info.Management) || info.Management == info.Token {
			slog.Warn("local_models.kit_start_failed", "stage", "unified_queue_auth")
			l.stopKitProcess()
			return nil
		}
		r.client.management = info.Management
		r.client.unifiedQueue = true
	}
	r.client.chat, r.client.audio, r.client.capacity, r.client.done = info.Chat, info.Audio, info.Capacity, r.done
	l.setActiveKitClient(r.client)
	return r
}

// verifyKitCandidate runs the installed transport in isolation. It cannot
// retire the working child or publish transient credentials into Pi.
func verifyKitCandidate(ctx context.Context, tool *Tool, env map[string]string, policy *kitpolicy.Policy, now time.Time) (wire.LocalModelsSnapshot, []DirectPiModelSpec, error) {
	candidate := New(Options{Tool: tool, Environment: env, IdleUnloadTTL: -1})
	defer candidate.Close()
	raw, code, err := candidate.libraryStatus(ctx, tool, candidate.toolHandle.Generation())
	if err != nil {
		return wire.LocalModelsSnapshot{}, nil, err
	}
	if code != 0 {
		return wire.LocalModelsSnapshot{}, nil, fmt.Errorf("post-swap live status exited %d", code)
	}
	snapshot, parsed, err := mapStatusWithPolicy(raw, now, policy)
	if err != nil {
		return snapshot, nil, err
	}
	// Only this goroutine uses the private candidate, with no idle sweeper.
	if child := candidate.kitProcess; child != nil && child.client != nil && child.client.chat {
		specs := specsFromSnapshot(tool.StateDirectory, snapshot, parsed)
		bound, err := child.client.bindChat(slices.Clone(specs), nil)
		if err != nil {
			return snapshot, nil, err
		}
		if !child.client.offersChat(ctx, bound...) {
			return snapshot, nil, errors.New("candidate Kit does not serve a loaded model")
		}
	}
	return snapshot, parsed, nil
}
