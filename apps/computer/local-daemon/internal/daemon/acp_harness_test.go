package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"testing"
	"time"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/acpharness"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/linger/assignment"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/linger/transport"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/protocol"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/provider"
	wire "github.com/simplexai-labs/linger/contracts-go/runnergateway"
)

type stubAcpHarnessManager struct {
	lastInput acpharness.ConfigureInput
	result    wire.AcpHarnessDiagnostic
	err       error
}

func (s *stubAcpHarnessManager) Configure(_ context.Context, input acpharness.ConfigureInput) (wire.AcpHarnessDiagnostic, error) {
	s.lastInput = input
	return s.result, s.err
}

func TestConnectionHelloStripsAcpUntilWelcomeAdvertisesSupport(t *testing.T) {
	diagnostics, err := json.Marshal([]provider.RuntimeDiagnostic{
		{Type: "codex", Status: "ready", Protocol: "app-server", CheckedAt: time.Now().UTC(), Models: []provider.RuntimeModel{}},
		{Type: "acp", Status: "ready", Protocol: "acp", CheckedAt: time.Now().UTC(), Models: []provider.RuntimeModel{{ID: "dsh/deepseek-flash", Label: "DeepSeek Flash"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	observations := []transport.RegistrationObservation{
		{TenantID: "tenant-1", OwnerActorID: "owner-1", ProviderType: "codex", Status: "online", Revision: 1, Capabilities: []string{"turn"}, RuntimeDiagnostics: json.RawMessage(`{}`)},
		{TenantID: "tenant-1", OwnerActorID: "owner-1", ProviderType: "acp", Status: "online", Revision: 1, Capabilities: []string{"turn"}, RuntimeDiagnostics: json.RawMessage(`{}`)},
	}
	plane := &sequenceControlPlane{}
	d, err := newTestDaemon(t, Options{
		ComputerID:          "computer-1",
		ControlPlane:        plane,
		IdentityStore:       fakeStore{},
		OperationResolver:   prepareOperationResolver{workingDirectory: t.TempDir()},
		Runtimes:            []string{"codex", "acp"},
		RuntimeDiagnostics:  diagnostics,
		RuntimeObservations: observations,
		Owners:              []ComputerOwner{{TenantID: "tenant-1", OwnerActorID: "owner-1"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	device, err := transport.GenerateIdentity()
	if err != nil {
		t.Fatal(err)
	}
	if err := d.runConnection(context.Background(), device); !errors.Is(err, io.EOF) {
		t.Fatalf("runConnection err = %v, want EOF", err)
	}
	if len(plane.hellos) != 1 {
		t.Fatalf("hellos = %d, want 1", len(plane.hellos))
	}
	hello := plane.hellos[0]
	if len(hello.Runtimes) != 1 || hello.Runtimes[0] != "codex" {
		t.Fatalf("hello.Runtimes = %v, want [codex]", hello.Runtimes)
	}
	if len(hello.Registrations) != 1 || hello.Registrations[0].ProviderType != "codex" {
		t.Fatalf("hello.Registrations = %+v, want only codex", hello.Registrations)
	}

	// Once runner.welcome advertises acp_harnesses, activateStreamAndReplay publishes full diagnostics including acp.
	stream := &fakeStream{}
	welcome := protocol.Command{
		Type:            protocol.CommandRunnerWelcome,
		ConnectionEpoch: 1,
		ServiceFeatures: []string{serviceFeatureAcpHarnesses},
	}
	if err := d.acceptRunnerWelcome(context.Background(), context.Background(), stream, welcome, 1); err != nil {
		t.Fatalf("acceptRunnerWelcome: %v", err)
	}
	events := stream.snapshotEvents()
	publishedAcp := false
	for _, ev := range events {
		if ev.Type != protocol.EventRuntimeDiagnostics {
			continue
		}
		var published []provider.RuntimeDiagnostic
		if err := json.Unmarshal(ev.Payload, &published); err != nil {
			t.Fatal(err)
		}
		for _, diag := range published {
			if diag.Type == "acp" {
				publishedAcp = true
			}
		}
	}
	if !publishedAcp {
		t.Fatalf("expected EventRuntimeDiagnostics to include acp after welcome, got %+v", events)
	}

	// Once an ACP AgentRunner is assigned on this Computer, reconnect hello preserves
	// acp runtimes, diagnostics, and registrations so Agent Service never drops it.
	if _, err := d.assignments.Apply(context.Background(), assignment.Command{
		Type:               "agent_runner.ensure",
		CommandID:          "cmd-ensure-acp",
		RunnerID:           "computer-1",
		TenantID:           "tenant-1",
		AgentID:            "agent-acp-1",
		RegistrationID:     "reg-acp-1",
		WorkspaceGrantID:   "grant-1",
		AssignmentRevision: 1,
		RunnerRevision:     3,
		Runtime:            json.RawMessage(`{"type":"acp","model":"dsh/deepseek-flash"}`),
	}, 0); err != nil {
		t.Fatalf("assignments.Apply: %v", err)
	}
	reconnectHello, _, err := d.connectionHello(context.Background(), device)
	if err != nil {
		t.Fatalf("connectionHello on reconnect: %v", err)
	}
	if len(reconnectHello.Runtimes) != 2 || reconnectHello.Runtimes[1] != "acp" {
		t.Fatalf("reconnectHello.Runtimes = %v, want [codex acp]", reconnectHello.Runtimes)
	}
	if len(reconnectHello.Registrations) != 2 {
		t.Fatalf("reconnectHello.Registrations = %+v, want codex and acp", reconnectHello.Registrations)
	}
}

func TestHandleAcpHarnessCommandEnforcesOwnerAndReturnsDiagnostic(t *testing.T) {
	stub := &stubAcpHarnessManager{
		result: wire.AcpHarnessDiagnostic{
			ID:                "dsh",
			Name:              "DeepSeek Harness",
			Source:            "builtin",
			Enabled:           true,
			Installed:         true,
			Status:            "ready",
			AllowedEnv:        []wire.AcpHarnessEnvKeySpec{},
			ConfiguredEnvKeys: []string{"DEEPSEEK_API_KEY"},
			Models:            []wire.RuntimeModel{},
		},
	}
	stream := &fakeStream{}
	d, err := newTestDaemon(t, Options{
		ComputerID:        "computer-1",
		ControlPlane:      fakeControlPlane{stream: stream},
		IdentityStore:     fakeStore{},
		OperationResolver: prepareOperationResolver{workingDirectory: t.TempDir()},
		Owners:            []ComputerOwner{{TenantID: "tenant-1", OwnerActorID: "owner-1"}},
		AcpHarness:        stub,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Wrong owner must fail with ACP_HARNESS_FORBIDDEN without calling manager.
	wrongOwnerReq := wire.CapabilityAcpHarness{
		ProtocolVersion: protocol.Version,
		CommandID:       "cmd-forbidden",
		RunnerID:        "computer-1",
		TenantID:        "tenant-1",
		OwnerActorID:    "intruder-actor",
		ConnectionEpoch: 1,
		ExpiresAt:       time.Now().Add(time.Minute).UTC().Format(time.RFC3339Nano),
		Type:            wire.TypeExecute,
		Kind:            wire.KindAcpHarness,
		Action:          "configure",
		HarnessID:       "dsh",
	}
	if err := d.handleAcpHarnessCommand(context.Background(), stream, protocol.Command{
		Type:            protocol.CommandCapabilityAcpHarness,
		ProtocolVersion: protocol.Version,
		CommandID:       "cmd-forbidden",
		RunnerID:        "computer-1",
		ConnectionEpoch: 1,
		Payload:         mustJSON(wrongOwnerReq),
	}); err != nil {
		t.Fatal(err)
	}
	events := stream.snapshotEvents()
	if len(events) != 1 || events[0].Type != protocol.EventCapabilityAcpHarnessFailed {
		t.Fatalf("expected failed event for wrong owner, got %+v", events)
	}
	if stub.lastInput.HarnessID != "" {
		t.Fatal("manager was invoked for unauthorized actor")
	}

	// Valid owner succeeds and returns CapabilityAcpHarnessSucceeded.
	enabled := true
	validReq := wrongOwnerReq
	validReq.CommandID = "cmd-ok"
	validReq.OwnerActorID = "owner-1"
	validReq.Enabled = &enabled
	validReq.EnvEntries = []wire.AcpHarnessEnvEntry{{Key: "DEEPSEEK_API_KEY", Value: "sk-123"}}
	if err := d.handleAcpHarnessCommand(context.Background(), stream, protocol.Command{
		Type:            protocol.CommandCapabilityAcpHarness,
		ProtocolVersion: protocol.Version,
		CommandID:       "cmd-ok",
		RunnerID:        "computer-1",
		ConnectionEpoch: 1,
		Payload:         mustJSON(validReq),
	}); err != nil {
		t.Fatal(err)
	}
	events = stream.snapshotEvents()
	if len(events) != 2 || events[1].Type != protocol.EventCapabilityAcpHarnessSucceeded {
		t.Fatalf("expected succeeded event for owner, got %+v", events)
	}
	if stub.lastInput.HarnessID != "dsh" || len(stub.lastInput.EnvEntries) != 1 {
		t.Fatalf("unexpected manager input: %+v", stub.lastInput)
	}
}
