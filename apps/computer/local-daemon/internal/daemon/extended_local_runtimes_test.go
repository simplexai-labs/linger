package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"testing"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/linger/assignment"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/linger/transport"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/protocol"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/provider"
)

func TestDaemonFiltersExtendedLocalRuntimesUntilWelcome(t *testing.T) {
	diagnostics := json.RawMessage(`[
		{"type":"codex","status":"ready","protocol":"app-server","checked_at":"2026-12-05T00:00:00Z","models":[]},
		{"type":"dsh","status":"ready","protocol":"acp","checked_at":"2026-12-05T00:00:00Z","models":[]},
		{"type":"zcode","status":"ready","protocol":"zcode-v4-ndjson","checked_at":"2026-12-05T00:00:00Z","models":[]},
		{"type":"stepcode","status":"ready","protocol":"step-agent-sdk","checked_at":"2026-12-05T00:00:00Z","models":[]}
	]`)

	for _, testCase := range []struct {
		name        string
		feature     bool
		wantPublish bool
	}{
		{name: "supported service receives extended runtimes after welcome", feature: true, wantPublish: true},
		{name: "legacy service never receives extended runtimes", feature: false},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			device, err := transport.GenerateIdentity()
			if err != nil {
				t.Fatal(err)
			}
			welcome := protocol.Command{Type: protocol.CommandRunnerWelcome, ConnectionEpoch: 1}
			if testCase.feature {
				welcome.ServiceFeatures = []string{"extended_local_runtimes"}
			}
			stream := &fakeStream{commands: []protocol.Command{welcome}}
			controlPlane := &recordingControlPlane{stream: stream}
			d, err := newTestDaemon(t, Options{
				ComputerID:         "computer-1",
				OperationResolver:  fakeOperationResolver{},
				ControlPlane:       controlPlane,
				IdentityStore:      fakeStore{value: device},
				Runtimes:           []string{"codex", "dsh", "zcode", "stepcode"},
				RuntimeDiagnostics: diagnostics,
			})
			if err != nil {
				t.Fatal(err)
			}
			d.daemonID = device.DaemonID
			if err := d.runConnection(context.Background(), device); !errors.Is(err, io.EOF) {
				t.Fatalf("runConnection() = %v, want EOF", err)
			}
			if len(controlPlane.hellos) != 1 {
				t.Fatalf("hello count = %d, want 1", len(controlPlane.hellos))
			}
			hello := controlPlane.hellos[0]
			if !reflect.DeepEqual(hello.Runtimes, []string{"codex"}) {
				t.Fatalf("hello runtimes = %v, want only legacy runtimes", hello.Runtimes)
			}
			var helloDiagnostics []provider.RuntimeDiagnostic
			if err := json.Unmarshal(hello.RuntimeDiagnostics, &helloDiagnostics); err != nil {
				t.Fatal(err)
			}
			if len(helloDiagnostics) != 1 || helloDiagnostics[0].Type != "codex" {
				t.Fatalf("hello diagnostics = %+v, want only codex", helloDiagnostics)
			}

			var published []provider.RuntimeDiagnostic
			for _, event := range stream.snapshotEvents() {
				switch event.Type {
				case protocol.EventRuntimeDiagnostics:
					if err := json.Unmarshal(event.Payload, &published); err != nil {
						t.Fatal(err)
					}
				case protocol.EventExtendedRuntimeSnapshot:
					var payload struct {
						RuntimeDiagnostics []provider.RuntimeDiagnostic `json:"runtime_diagnostics"`
					}
					if err := json.Unmarshal(event.Payload, &payload); err != nil {
						t.Fatal(err)
					}
					published = payload.RuntimeDiagnostics
				}
			}
			if !testCase.wantPublish {
				if len(published) != 0 {
					t.Fatalf("legacy service received extended diagnostics: %+v", published)
				}
				return
			}
			if len(published) != 4 {
				t.Fatalf("post-welcome diagnostics count = %d, want 4", len(published))
			}
			for index, runtimeType := range []string{"codex", "dsh", "zcode", "stepcode"} {
				if published[index].Type != runtimeType {
					t.Fatalf("post-welcome diagnostics[%d] = %q, want %q", index, published[index].Type, runtimeType)
				}
			}
		})
	}
}

func TestDaemonExtendedRuntimeSnapshotReconcilesRetainedState(t *testing.T) {
	device, err := transport.GenerateIdentity()
	if err != nil {
		t.Fatal(err)
	}
	stream := &fakeStream{commands: []protocol.Command{{Type: protocol.CommandRunnerWelcome, ConnectionEpoch: 1, ServiceFeatures: []string{"extended_local_runtimes"}}}}
	controlPlane := &recordingControlPlane{stream: stream}
	ledger := NewMemoryLedger()
	operation := ledgerIdentity("operation-dsh")
	operation.RunnerID = "computer-1"
	operation.RuntimeType = "dsh"
	if result, err := ledger.Begin(t.Context(), operation); err != nil || result.Disposition != BeginNew {
		t.Fatalf("begin operation = %+v, %v", result, err)
	}
	d, err := newTestDaemon(t, Options{
		ComputerID: "computer-1", OperationResolver: fakeOperationResolver{}, ControlPlane: controlPlane,
		IdentityStore: fakeStore{value: device}, Ledger: ledger,
		Runtimes: []string{"codex", "dsh", "zcode", "stepcode"},
		RuntimeDiagnostics: json.RawMessage(`[
			{"type":"codex","status":"ready","protocol":"app-server","checked_at":"2026-12-05T00:00:00Z","models":[]},
			{"type":"dsh","status":"ready","protocol":"acp","checked_at":"2026-12-05T00:00:00Z","models":[]},
			{"type":"zcode","status":"ready","protocol":"zcode-v4-ndjson","checked_at":"2026-12-05T00:00:00Z","models":[]},
			{"type":"stepcode","status":"ready","protocol":"step-agent-sdk","checked_at":"2026-12-05T00:00:00Z","models":[]}
		]`),
	})
	if err != nil {
		t.Fatal(err)
	}
	d.daemonID = device.DaemonID
	if _, err := d.assignments.Apply(t.Context(), assignment.Command{
		Type: protocol.CommandAgentRunnerEnsure, CommandID: "ensure-dsh", RunnerID: "computer-1", TenantID: "tenant-1", AgentID: "agent-dsh",
		RegistrationID: "reg-dsh", AssignmentRevision: 1, RunnerRevision: 2, WorkspaceGrantID: "grant-1",
		Runtime: json.RawMessage(`{"type":"dsh","model":"deepseek-official/deepseek-v4-pro"}`),
	}, 0); err != nil {
		t.Fatal(err)
	}
	if err := d.runConnection(t.Context(), device); !errors.Is(err, io.EOF) {
		t.Fatalf("runConnection() = %v, want EOF", err)
	}
	if len(controlPlane.hellos) != 1 {
		t.Fatalf("hello count = %d, want 1", len(controlPlane.hellos))
	}
	var helloRunners []assignment.Record
	if err := json.Unmarshal(controlPlane.hellos[0].AgentRunners, &helloRunners); err != nil {
		t.Fatal(err)
	}
	if len(helloRunners) != 0 {
		t.Fatalf("legacy hello retained extended agent runners: %+v", helloRunners)
	}
	var helloOperations []struct {
		RuntimeType string `json:"runtime_type"`
	}
	if err := json.Unmarshal(controlPlane.hellos[0].ActiveOperations, &helloOperations); err != nil {
		t.Fatal(err)
	}
	if len(helloOperations) != 0 {
		t.Fatalf("legacy hello retained extended active operations: %+v", helloOperations)
	}
	var snapshot *protocol.Event
	for _, event := range stream.snapshotEvents() {
		if event.Type == "runner.extended_runtime_snapshot" {
			snapshot = &event
			break
		}
	}
	if snapshot == nil {
		t.Fatal("post-welcome extended runtime snapshot was not sent")
	}
	if snapshot.ConnectionEpoch != 1 {
		t.Fatalf("snapshot epoch = %d, want 1", snapshot.ConnectionEpoch)
	}
	var payload struct {
		RuntimeDiagnostics []provider.RuntimeDiagnostic `json:"runtime_diagnostics"`
		AgentRunners       []assignment.Record          `json:"agent_runners"`
		ActiveOperations   []struct {
			RuntimeType string `json:"runtime_type"`
		} `json:"active_operations"`
	}
	if err := json.Unmarshal(snapshot.Payload, &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.RuntimeDiagnostics) != 4 || len(payload.AgentRunners) != 1 || payload.AgentRunners[0].AgentID != "agent-dsh" || len(payload.ActiveOperations) != 1 || payload.ActiveOperations[0].RuntimeType != "dsh" {
		t.Fatalf("snapshot payload = %+v", payload)
	}
}

func TestDaemonLegacyHelloSynthesizesDiagnosticForExtendedOnlyInventory(t *testing.T) {
	device, err := transport.GenerateIdentity()
	if err != nil {
		t.Fatal(err)
	}
	stream := &fakeStream{commands: []protocol.Command{{Type: protocol.CommandRunnerWelcome, ConnectionEpoch: 1, ServiceFeatures: []string{"extended_local_runtimes"}}}}
	controlPlane := &recordingControlPlane{stream: stream}
	d, err := newTestDaemon(t, Options{
		ComputerID: "computer-1", OperationResolver: fakeOperationResolver{}, ControlPlane: controlPlane,
		IdentityStore: fakeStore{value: device}, Runtimes: []string{"dsh", "zcode"},
		RuntimeDiagnostics: json.RawMessage(`[
			{"type":"dsh","status":"ready","protocol":"acp","checked_at":"2026-12-05T00:00:00Z","models":[]},
			{"type":"zcode","status":"ready","protocol":"zcode-v4-ndjson","checked_at":"2026-12-05T00:00:00Z","models":[]}
		]`),
	})
	if err != nil {
		t.Fatal(err)
	}
	d.daemonID = device.DaemonID
	if err := d.runConnection(context.Background(), device); !errors.Is(err, io.EOF) {
		t.Fatalf("runConnection() = %v, want EOF", err)
	}
	if len(controlPlane.hellos) != 1 {
		t.Fatalf("hello count = %d, want 1", len(controlPlane.hellos))
	}
	hello := controlPlane.hellos[0]
	if len(hello.Runtimes) != 0 {
		t.Fatalf("legacy hello runtimes = %v, want empty", hello.Runtimes)
	}
	var helloDiagnostics []provider.RuntimeDiagnostic
	if err := json.Unmarshal(hello.RuntimeDiagnostics, &helloDiagnostics); err != nil {
		t.Fatal(err)
	}
	if len(helloDiagnostics) != 1 || helloDiagnostics[0].Type != "codex" || helloDiagnostics[0].Status != "not_installed" || helloDiagnostics[0].Protocol != "app-server" || helloDiagnostics[0].Models == nil {
		t.Fatalf("legacy hello diagnostics = %+v, want synthetic codex not_installed", helloDiagnostics)
	}
	var snapshotDiagnostics []provider.RuntimeDiagnostic
	for _, event := range stream.snapshotEvents() {
		if event.Type != protocol.EventExtendedRuntimeSnapshot {
			continue
		}
		var payload struct {
			RuntimeDiagnostics []provider.RuntimeDiagnostic `json:"runtime_diagnostics"`
		}
		if err := json.Unmarshal(event.Payload, &payload); err != nil {
			t.Fatal(err)
		}
		snapshotDiagnostics = payload.RuntimeDiagnostics
	}
	if len(snapshotDiagnostics) != 2 || snapshotDiagnostics[0].Type != "dsh" || snapshotDiagnostics[1].Type != "zcode" {
		t.Fatalf("snapshot diagnostics = %+v, want full extended inventory", snapshotDiagnostics)
	}
}

func TestDaemonLegacyFallbackSkipsEmptyFilteredDiagnostics(t *testing.T) {
	device, err := transport.GenerateIdentity()
	if err != nil {
		t.Fatal(err)
	}
	stream := &fakeStream{commands: []protocol.Command{{Type: protocol.CommandRunnerWelcome, ConnectionEpoch: 1, ServiceFeatures: []string{serviceFeatureDynamicReasoningEfforts}}}}
	controlPlane := &recordingControlPlane{stream: stream}
	d, err := newTestDaemon(t, Options{
		ComputerID: "computer-1", OperationResolver: fakeOperationResolver{}, ControlPlane: controlPlane,
		IdentityStore: fakeStore{value: device}, Runtimes: []string{"dsh"},
		RuntimeDiagnostics: json.RawMessage(`[
			{"type":"dsh","status":"ready","protocol":"acp","checked_at":"2026-12-05T00:00:00Z","models":[{"id":"deepseek","label":"DeepSeek","allowed_reasoning_effort":["off"]}]}
		]`),
	})
	if err != nil {
		t.Fatal(err)
	}
	d.daemonID = device.DaemonID
	if err := d.runConnection(context.Background(), device); !errors.Is(err, io.EOF) {
		t.Fatalf("runConnection() = %v, want EOF", err)
	}
	for _, event := range stream.snapshotEvents() {
		if event.Type == protocol.EventRuntimeDiagnostics {
			t.Fatalf("legacy fallback published empty filtered diagnostics: %s", event.Payload)
		}
	}
}

func TestDaemonSkipsEmptyLegacyRuntimeDiagnosticsUpdate(t *testing.T) {
	device, err := transport.GenerateIdentity()
	if err != nil {
		t.Fatal(err)
	}
	stream := &fakeStream{}
	d, err := newTestDaemon(t, Options{
		ComputerID: "computer-1", OperationResolver: fakeOperationResolver{}, ControlPlane: fakeControlPlane{stream: stream},
		IdentityStore: fakeStore{value: device}, Runtimes: []string{"dsh"},
		RuntimeDiagnostics: json.RawMessage(`[{"type":"dsh","status":"ready","protocol":"acp","checked_at":"2026-12-05T00:00:00Z","models":[]}]`),
	})
	if err != nil {
		t.Fatal(err)
	}
	d.connectionMu.Lock()
	d.diagnosticsStream = stream
	d.connectionMu.Unlock()
	if err := d.UpdateRuntimeInventory(t.Context(), []string{"dsh"}, json.RawMessage(`[{"type":"dsh","status":"ready","protocol":"acp","checked_at":"2026-12-05T00:01:00Z","models":[]}]`), nil); err != nil {
		t.Fatal(err)
	}
	if events := stream.snapshotEvents(); len(events) != 0 {
		t.Fatalf("legacy service received empty filtered diagnostics: %+v", events)
	}
}

func TestDaemonLegacyHelloFiltersExtendedRegistrationsAndAgentRunners(t *testing.T) {
	registrations := filterLegacyRegistrationObservations([]transport.RegistrationObservation{
		{ProviderType: "codex"},
		{ProviderType: "dsh"},
		{ProviderType: "zcode"},
		{ProviderType: "stepcode"},
	})
	if len(registrations) != 1 || registrations[0].ProviderType != "codex" {
		t.Fatalf("registrations = %+v, want only codex", registrations)
	}
	runners := filterLegacyAgentRunnerEfforts([]assignment.Record{
		{RunnerID: "legacy", Runtime: json.RawMessage(`{"type":"codex","reasoning_effort":"minimal"}`)},
		{RunnerID: "dsh", Runtime: json.RawMessage(`{"type":"dsh"}`)},
		{RunnerID: "zcode", Runtime: json.RawMessage(`{"type":"zcode"}`)},
		{RunnerID: "stepcode", Runtime: json.RawMessage(`{"type":"stepcode"}`)},
	})
	if len(runners) != 1 || runners[0].RunnerID != "legacy" {
		t.Fatalf("runners = %+v, want only legacy", runners)
	}
	var runtime map[string]json.RawMessage
	if err := json.Unmarshal(runners[0].Runtime, &runtime); err != nil {
		t.Fatal(err)
	}
	if _, ok := runtime["reasoning_effort"]; ok {
		t.Fatalf("legacy runner retained non-legacy effort: %s", runners[0].Runtime)
	}
}
