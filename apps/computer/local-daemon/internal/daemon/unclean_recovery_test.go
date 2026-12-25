package daemon

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/protocol"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/provider"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/provider/native"
)

func TestUncleanOperationRecoversAndPrunesRuntimeBlock(t *testing.T) {
	stream := &fakeStream{}
	started := make(chan struct{}, 1)
	d, err := newTestDaemon(t, Options{
		ComputerID:        "computer-1",
		ControlPlane:      fakeControlPlane{stream: stream},
		IdentityStore:     fakeStore{},
		OperationResolver: fakeOperationResolver{},
		Executor: provider.Executor{NewBackend: func(string, native.Profile) (native.Runtime, error) {
			started <- struct{}{}
			events := make(chan native.Event)
			close(events)
			outcomes := make(chan native.Outcome, 1)
			outcomes <- native.Outcome{Status: "completed", Output: "recovered", ExitConfirmed: true}
			return fakeBackend{session: &native.Run{Events: events, Outcome: outcomes}}, nil
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		d.Drain()
		d.WaitForOperations()
	})
	d.operationStream = stream
	d.uncleanRecoveryPollInterval = 15 * time.Millisecond
	d.uncleanRecoveryDeadline = 500 * time.Millisecond

	var probeCalls atomic.Int32
	var allowRecovery atomic.Bool
	d.probeUncleanCleanup = func(_ context.Context, identity OperationIdentity) bool {
		probeCalls.Add(1)
		return identity.OperationID == "yield-recover" && allowRecovery.Load()
	}

	start := daemonOperationStart("yield-recover", "agent-1")
	start.RuntimeType = "codex"
	if _, err := d.ledger.Begin(t.Context(), operationIdentity(start)); err != nil {
		t.Fatal(err)
	}
	_, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	d.activeOperations[start.OperationID] = &activeOperation{identity: operationIdentity(start), cancel: cancel}
	stop := operationCancelCommand(start)
	stop.Payload = mustJSON(map[string]string{"reason": schedulerYield})
	if err := d.handleOperationCancel(stop); err != nil {
		t.Fatal(err)
	}

	d.finishOperation(t.Context(), start, provider.OperationSpec{OperationKind: "run.start", Provider: "codex"}, provider.Result{
		Status:             "failed",
		CleanupUnconfirmed: true,
	})

	// Acknowledge the terminal event so DrainIfIdle reflects only the unclean operation.
	terminalEvents := stream.snapshotEvents()
	if len(terminalEvents) != 1 {
		t.Fatalf("expected 1 terminal event, got %d", len(terminalEvents))
	}
	if err := d.ledger.Acknowledge(t.Context(), operationIdentity(start), terminalEvents[0].Sequence); err != nil {
		t.Fatal(err)
	}

	// Immediately after yield with unconfirmed cleanup, runtime is blocked and occupied.
	if !d.runtimeCleanupUnconfirmed("codex") {
		t.Fatal("expected codex runtime to be blocked while cleanup is unconfirmed")
	}
	if count, busy := d.operationOccupancy(operationIdentity(start)); count != 1 || !busy {
		t.Fatalf("operationOccupancy while unclean = (%d, %v), want (1, true)", count, busy)
	}
	if active := d.DrainIfIdle(); active != 1 {
		t.Fatalf("DrainIfIdle while unclean = %d, want 1", active)
	}
	blockedStart := daemonOperationStart("blocked-during-unclean", "agent-2")
	blockedStart.RuntimeType = "codex"
	if err := d.handleOperationStart(t.Context(), stream, blockedStart); err != nil {
		t.Fatal(err)
	}
	events := stream.snapshotEvents()
	if len(events) < 2 || !strings.Contains(string(events[len(events)-1].Payload), cleanupUnconfirmedCode) {
		t.Fatalf("expected RUNTIME_CLEANUP_UNCONFIRMED before recovery, got %+v", events)
	}

	// Wait for at least one unsuccessful probe, then confirm cleanup.
	waitDeadline := time.Now().Add(time.Second)
	for probeCalls.Load() == 0 && time.Now().Before(waitDeadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if probeCalls.Load() == 0 {
		t.Fatal("expected background recovery probe to run")
	}
	allowRecovery.Store(true)

	waitDeadline = time.Now().Add(time.Second)
	for d.runtimeCleanupUnconfirmed("codex") && time.Now().Before(waitDeadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if d.runtimeCleanupUnconfirmed("codex") {
		t.Fatal("expected codex runtime block to be pruned after cleanup confirmation")
	}
	if count, busy := d.operationOccupancy(operationIdentity(start)); count != 0 || busy {
		t.Fatalf("operationOccupancy after recovery = (%d, %v), want (0, false)", count, busy)
	}
	if fatalErr := d.fatalError(); fatalErr != nil {
		t.Fatalf("unexpected fatal error after successful recovery: %v", fatalErr)
	}
	// Acknowledge the rejected blocked-during-unclean event and confirm DrainIfIdle is now 0.
	events = stream.snapshotEvents()
	if err := d.ledger.Acknowledge(t.Context(), operationIdentity(blockedStart), events[len(events)-1].Sequence); err != nil {
		t.Fatal(err)
	}
	if active := d.DrainIfIdle(); active != 0 {
		t.Fatalf("DrainIfIdle after unclean recovery = %d, want 0", active)
	}
	d.ResumeAdmission()

	// A new operation on the recovered runtime is admitted and executes normally.
	recoveredStart := daemonOperationStart("after-recovery", "agent-2")
	recoveredStart.RuntimeType = "codex"
	if err := d.handleOperationStart(t.Context(), stream, recoveredStart); err != nil {
		t.Fatal(err)
	}
	awaitProviderStarts(t, started, 1)
	d.WaitForOperations()
	events = stream.snapshotEvents()
	last := events[len(events)-1]
	if last.OperationID != recoveredStart.OperationID || last.Type != protocol.EventOperationCompleted {
		t.Fatalf("expected recovered operation to complete, got last event %+v", last)
	}
}

func TestUncleanOperationEscalatesFatalPastBoundedDeadline(t *testing.T) {
	stream := &fakeStream{}
	d, err := newTestDaemon(t, Options{
		ComputerID:        "computer-1",
		ControlPlane:      fakeControlPlane{stream: stream},
		IdentityStore:     fakeStore{},
		OperationResolver: fakeOperationResolver{},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		d.Drain()
		d.WaitForOperations()
	})
	d.operationStream = stream
	d.uncleanRecoveryPollInterval = 15 * time.Millisecond
	d.uncleanRecoveryDeadline = 60 * time.Millisecond

	var probeCalls atomic.Int32
	d.probeUncleanCleanup = func(context.Context, OperationIdentity) bool {
		probeCalls.Add(1)
		return false
	}

	start := daemonOperationStart("yield-stuck", "agent-1")
	start.RuntimeType = "codex"
	if _, err := d.ledger.Begin(t.Context(), operationIdentity(start)); err != nil {
		t.Fatal(err)
	}
	_, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	d.activeOperations[start.OperationID] = &activeOperation{identity: operationIdentity(start), cancel: cancel}
	stop := operationCancelCommand(start)
	stop.Payload = mustJSON(map[string]string{"reason": schedulerYield})
	if err := d.handleOperationCancel(stop); err != nil {
		t.Fatal(err)
	}

	d.finishOperation(t.Context(), start, provider.OperationSpec{OperationKind: "run.start", Provider: "codex"}, provider.Result{
		Status:             "failed",
		CleanupUnconfirmed: true,
	})

	waitDeadline := time.Now().Add(2 * time.Second)
	for d.fatalError() == nil && time.Now().Before(waitDeadline) {
		time.Sleep(5 * time.Millisecond)
	}
	fatalErr := d.fatalError()
	if fatalErr == nil {
		t.Fatal("expected daemon fatal escalation after bounded unclean recovery deadline")
	}
	if !strings.Contains(fatalErr.Error(), "yield-stuck") || !strings.Contains(fatalErr.Error(), "codex") {
		t.Fatalf("unexpected fatal error: %v", fatalErr)
	}
	if probeCalls.Load() < 2 {
		t.Fatalf("expected multiple recovery probes before fatal escalation, got %d", probeCalls.Load())
	}
	d.WaitForOperations()
}

func TestUncleanOperationDrainCancelsRecoveryWithoutSpuriousFatal(t *testing.T) {
	stream := &fakeStream{}
	d, err := newTestDaemon(t, Options{
		ComputerID:        "computer-1",
		ControlPlane:      fakeControlPlane{stream: stream},
		IdentityStore:     fakeStore{},
		OperationResolver: fakeOperationResolver{},
	})
	if err != nil {
		t.Fatal(err)
	}
	d.operationStream = stream
	d.uncleanRecoveryPollInterval = 20 * time.Millisecond
	d.uncleanRecoveryDeadline = 5 * time.Second
	d.probeUncleanCleanup = func(context.Context, OperationIdentity) bool { return false }

	start := daemonOperationStart("yield-drain", "agent-1")
	start.RuntimeType = "codex"
	if _, err := d.ledger.Begin(t.Context(), operationIdentity(start)); err != nil {
		t.Fatal(err)
	}
	_, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	d.activeOperations[start.OperationID] = &activeOperation{identity: operationIdentity(start), cancel: cancel}
	stop := operationCancelCommand(start)
	stop.Payload = mustJSON(map[string]string{"reason": schedulerYield})
	if err := d.handleOperationCancel(stop); err != nil {
		t.Fatal(err)
	}

	d.finishOperation(t.Context(), start, provider.OperationSpec{OperationKind: "run.start", Provider: "codex"}, provider.Result{
		Status:             "failed",
		CleanupUnconfirmed: true,
	})

	d.Drain()
	done := make(chan struct{})
	go func() {
		d.WaitForOperations()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("WaitForOperations blocked on unclean recovery loop after Drain")
	}
	if fatalErr := d.fatalError(); fatalErr != nil {
		t.Fatalf("normal Drain must not trigger fatal escalation, got %v", fatalErr)
	}
}
