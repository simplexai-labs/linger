package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"testing"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/linger/transport"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/protocol"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/provider"
)

func TestDaemonExtendedRuntimeSnapshotHandshake(t *testing.T) {
	device, err := transport.GenerateIdentity()
	if err != nil {
		t.Fatal(err)
	}
	stream := &fakeStream{commands: []protocol.Command{{
		Type:            protocol.CommandRunnerWelcome,
		ConnectionEpoch: 1,
		ServiceFeatures: []string{serviceFeatureExtendedLocalRuntimes},
	}}}
	controlPlane := &recordingControlPlane{stream: stream}
	d, err := newTestDaemon(t, Options{
		ComputerID:         "computer-1",
		OperationResolver:  fakeOperationResolver{},
		ControlPlane:       controlPlane,
		IdentityStore:      fakeStore{value: device},
		Runtimes:           []string{"codex", "pi"},
		RuntimeDiagnostics: json.RawMessage(`[{"type":"codex","status":"ready","protocol":"app-server","checked_at":"2026-12-05T00:00:00Z","models":[]},{"type":"pi","status":"ready","protocol":"rpc","checked_at":"2026-12-05T00:00:00Z","models":[]}]`),
	})
	if err != nil {
		t.Fatal(err)
	}
	d.daemonID = device.DaemonID
	if err := d.runConnection(context.Background(), device); !errors.Is(err, io.EOF) {
		t.Fatalf("runConnection() = %v, want EOF", err)
	}
	if d.extendedLocalRuntimes.Load() {
		t.Fatal("extendedLocalRuntimes was not cleared after disconnect")
	}
	if len(controlPlane.hellos) != 1 {
		t.Fatalf("hello count = %d, want 1", len(controlPlane.hellos))
	}

	var snapshots, legacyFrames int
	for _, event := range stream.snapshotEvents() {
		switch event.Type {
		case protocol.EventExtendedRuntimeSnapshot:
			snapshots++
			if event.ConnectionEpoch != 1 {
				t.Fatalf("snapshot epoch = %d, want 1", event.ConnectionEpoch)
			}
			var payload struct {
				RuntimeDiagnostics []provider.RuntimeDiagnostic `json:"runtime_diagnostics"`
				AgentRunners       []json.RawMessage            `json:"agent_runners"`
				ActiveOperations   []json.RawMessage            `json:"active_operations"`
			}
			if err := json.Unmarshal(event.Payload, &payload); err != nil {
				t.Fatal(err)
			}
			if len(payload.RuntimeDiagnostics) != 2 || payload.RuntimeDiagnostics[0].Type != "codex" || payload.RuntimeDiagnostics[1].Type != "pi" {
				t.Fatalf("snapshot diagnostics = %+v, want codex and pi", payload.RuntimeDiagnostics)
			}
			if payload.AgentRunners == nil || payload.ActiveOperations == nil {
				t.Fatalf("snapshot retained state = %+v, want explicit arrays", payload)
			}
		case protocol.EventRuntimeDiagnostics:
			legacyFrames++
		}
	}
	if snapshots != 1 || legacyFrames != 0 {
		t.Fatalf("extended snapshots = %d, legacy runtime_diagnostics frames = %d, want 1 and 0", snapshots, legacyFrames)
	}
}

func TestDaemonExtendedRuntimeSnapshotCarriesWindowsGitBash(t *testing.T) {
	boolPtr := func(value bool) *bool { return &value }
	for _, testCase := range []struct {
		name       string
		gitBash    *bool
		wantReport *bool
	}{
		{name: "available", gitBash: boolPtr(true), wantReport: boolPtr(true)},
		{name: "unavailable", gitBash: boolPtr(false), wantReport: boolPtr(false)},
		{name: "not negotiated", gitBash: boolPtr(true)},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			device, err := transport.GenerateIdentity()
			if err != nil {
				t.Fatal(err)
			}
			features := []string{serviceFeatureExtendedLocalRuntimes}
			if testCase.wantReport != nil {
				features = append(features, serviceFeatureWindowsGitBash)
			}
			stream := &fakeStream{commands: []protocol.Command{{
				Type:            protocol.CommandRunnerWelcome,
				ConnectionEpoch: 1,
				ServiceFeatures: features,
			}}}
			d, err := newTestDaemon(t, Options{
				ComputerID:         "computer-1",
				OperationResolver:  fakeOperationResolver{},
				ControlPlane:       fakeControlPlane{stream: stream},
				IdentityStore:      fakeStore{value: device},
				WindowsGitBash:     testCase.gitBash,
				Runtimes:           []string{"codex"},
				RuntimeDiagnostics: json.RawMessage(`[{"type":"codex","status":"ready","protocol":"app-server","checked_at":"2026-12-05T00:00:00Z","models":[]}]`),
			})
			if err != nil {
				t.Fatal(err)
			}
			d.daemonID = device.DaemonID
			if err := d.runConnection(context.Background(), device); !errors.Is(err, io.EOF) {
				t.Fatalf("runConnection() = %v, want EOF", err)
			}
			var snapshots, legacyFrames int
			var report *bool
			for _, event := range stream.snapshotEvents() {
				switch event.Type {
				case protocol.EventExtendedRuntimeSnapshot:
					snapshots++
					report = event.WindowsGitBash
				case protocol.EventRuntimeDiagnostics:
					legacyFrames++
				}
			}
			if snapshots != 1 || legacyFrames != 0 {
				t.Fatalf("extended snapshots = %d, legacy runtime_diagnostics frames = %d, want 1 and 0", snapshots, legacyFrames)
			}
			if testCase.wantReport == nil {
				if report != nil {
					t.Fatalf("snapshot windows_git_bash = %v, want absent", *report)
				}
				return
			}
			if report == nil || *report != *testCase.wantReport {
				t.Fatalf("snapshot windows_git_bash = %v, want %v", report, *testCase.wantReport)
			}
		})
	}
}

func TestDaemonSkipsEmptyLegacyRuntimeDiagnosticsUpdate(t *testing.T) {
	device, err := transport.GenerateIdentity()
	if err != nil {
		t.Fatal(err)
	}
	stream := &fakeStream{}
	d, err := newTestDaemon(t, Options{
		ComputerID:         "computer-1",
		OperationResolver:  fakeOperationResolver{},
		ControlPlane:       fakeControlPlane{stream: stream},
		IdentityStore:      fakeStore{value: device},
		Runtimes:           []string{"codex"},
		RuntimeDiagnostics: json.RawMessage(`[{"type":"codex","status":"ready","protocol":"app-server","checked_at":"2026-12-05T00:00:00Z","models":[]}]`),
	})
	if err != nil {
		t.Fatal(err)
	}
	d.connectionMu.Lock()
	d.diagnosticsStream = stream
	d.connectionMu.Unlock()
	if err := d.UpdateRuntimeInventory(t.Context(), []string{}, json.RawMessage(`[]`), nil); err != nil {
		t.Fatal(err)
	}
	if events := stream.snapshotEvents(); len(events) != 0 {
		t.Fatalf("legacy service received empty filtered diagnostics: %+v", events)
	}
}
