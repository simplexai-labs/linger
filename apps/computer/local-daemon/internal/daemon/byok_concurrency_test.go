package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"testing"
	"time"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/linger/transport"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/protocol"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/provider"
	wire "github.com/simplexai-labs/linger/contracts-go/runnergateway"
)

func TestDaemonGatesByokConcurrencyAcrossHelloWelcomeUpdateAndModelSource(t *testing.T) {
	byokDiagnostics := json.RawMessage(`[{"type":"pi","status":"ready","protocol":"rpc","checked_at":"2026-11-25T00:00:00Z","models":[{"id":"localmodels-byok/vllm/qwen3-32b","label":"vllm/qwen3-32b","allowed_reasoning_effort":["none"],"default_reasoning_effort":"none","link":"api","is_default":true,"concurrency":4}]}]`)

	t.Run("welcome with byok_concurrency strips hello, publishes post-welcome diagnostics, preserves status concurrency, and clears on disconnect", func(t *testing.T) {
		device, err := transport.GenerateIdentity()
		if err != nil {
			t.Fatal(err)
		}
		concurrency := uint64(4)
		release := make(chan struct{})
		stream := &fakeStream{
			commands: []protocol.Command{
				{Type: protocol.CommandRunnerWelcome, ConnectionEpoch: 1, ServiceFeatures: []string{serviceFeatureByokEndpoint, serviceFeatureByokConcurrency}},
				{Type: protocol.CommandRunnerReconciled, ConnectionEpoch: 1, RunnerID: "computer-1"},
			},
			wait: release,
		}
		cp := &recordingControlPlane{stream: stream}
		mgr := &fakeModelSourceManager{
			applyStatus: &wire.ModelSourceStatus{
				Mode:         "byok",
				Runtime:      "pi",
				RuntimeModel: "localmodels-byok/vllm/qwen3-32b",
				Byok: wire.ByokSummary{
					Configured:  true,
					KeySaved:    true,
					Protocol:    "openai-chat",
					BaseURL:     "http://127.0.0.1:8000",
					Path:        "/v1",
					Endpoint:    "/chat/completions",
					ModelID:     "vllm/qwen3-32b",
					Concurrency: &concurrency,
				},
			},
		}
		d, err := newTestDaemon(t, Options{
			ComputerID:         "computer-1",
			OperationResolver:  fakeOperationResolver{},
			ControlPlane:       cp,
			IdentityStore:      fakeStore{value: device},
			Owners:             []ComputerOwner{{TenantID: "tenant-1", OwnerActorID: "owner-1"}},
			ModelSource:        mgr,
			Runtimes:           []string{"pi"},
			RuntimeDiagnostics: byokDiagnostics,
		})
		if err != nil {
			t.Fatal(err)
		}
		d.daemonID = device.DaemonID

		done := make(chan error, 1)
		go func() { done <- d.runConnection(context.Background(), device) }()
		deadline := time.Now().Add(5 * time.Second)
		for !d.Reconciled() && time.Now().Before(deadline) {
			time.Sleep(5 * time.Millisecond)
		}
		if !d.Reconciled() {
			t.Fatal("daemon did not reach reconciled state")
		}

		// runner.hello always strips concurrency so older Agent Services accept it.
		if len(cp.hellos) != 1 {
			t.Fatalf("hello count = %d, want 1", len(cp.hellos))
		}
		var helloDiags []provider.RuntimeDiagnostic
		if err := json.Unmarshal(cp.hellos[0].RuntimeDiagnostics, &helloDiags); err != nil {
			t.Fatal(err)
		}
		if helloDiags[0].Models[0].Concurrency != 0 {
			t.Fatalf("runner.hello concurrency = %d, want 0", helloDiags[0].Models[0].Concurrency)
		}

		// runner.welcome with byok_concurrency publishes unfiltered runtime_diagnostics immediately.
		var diagEvents []protocol.Event
		for _, event := range stream.snapshotEvents() {
			if event.Type == protocol.EventRuntimeDiagnostics {
				diagEvents = append(diagEvents, event)
			}
		}
		if len(diagEvents) != 1 {
			t.Fatalf("post-welcome runtime_diagnostics count = %d, want 1", len(diagEvents))
		}
		var published []provider.RuntimeDiagnostic
		if err := json.Unmarshal(diagEvents[0].Payload, &published); err != nil {
			t.Fatal(err)
		}
		if published[0].Models[0].Concurrency != 4 {
			t.Fatalf("post-welcome concurrency = %d, want 4", published[0].Models[0].Concurrency)
		}

		// CapabilityModelSourceSucceeded preserves Byok.Concurrency when byok_concurrency is active.
		msStream := &browserEventStream{}
		applyCmd, _ := json.Marshal(wire.CapabilityModelSource{
			ProtocolVersion: protocol.Version,
			CommandID:       "cmd-apply-with-feature",
			RunnerID:        "computer-1",
			TenantID:        "tenant-1",
			OwnerActorID:    "owner-1",
			ConnectionEpoch: 1,
			ExpiresAt:       time.Now().Add(time.Minute).UTC().Format(time.RFC3339Nano),
			Type:            wire.TypeExecute,
			Kind:            wire.KindModelSource,
			Action:          "apply",
			Mode:            "byok",
		})
		if err := d.handleModelSourceCommand(context.Background(), msStream, protocol.Command{
			Type: protocol.CommandCapabilityModelSource, CommandID: "cmd-apply-with-feature", RunnerID: "computer-1", ConnectionEpoch: 1, Payload: applyCmd,
		}); err != nil {
			t.Fatal(err)
		}
		var succeeded wire.CapabilityModelSourceSucceeded
		if err := json.Unmarshal(msStream.events[0].Payload, &succeeded); err != nil {
			t.Fatal(err)
		}
		if succeeded.Status == nil || succeeded.Status.Byok.Concurrency == nil || *succeeded.Status.Byok.Concurrency != 4 {
			t.Fatalf("CapabilityModelSourceSucceeded status.byok.concurrency = %+v, want 4", succeeded.Status)
		}

		close(release)
		if err := <-done; !errors.Is(err, io.EOF) {
			t.Fatalf("runConnection() = %v, want EOF", err)
		}
		if d.byokConcurrency.Load() {
			t.Fatal("byokConcurrency was not cleared after disconnect")
		}
	})

	t.Run("welcome without byok_concurrency strips concurrency from hello, UpdateRuntimeInventory, and model_source status", func(t *testing.T) {
		device, err := transport.GenerateIdentity()
		if err != nil {
			t.Fatal(err)
		}
		concurrency := uint64(8)
		release := make(chan struct{})
		stream := &fakeStream{
			commands: []protocol.Command{
				{Type: protocol.CommandRunnerWelcome, ConnectionEpoch: 1, ServiceFeatures: []string{serviceFeatureByokEndpoint}},
				{Type: protocol.CommandRunnerReconciled, ConnectionEpoch: 1, RunnerID: "computer-1"},
			},
			wait: release,
		}
		cp := &recordingControlPlane{stream: stream}
		mgr := &fakeModelSourceManager{
			applyStatus: &wire.ModelSourceStatus{
				Mode:         "byok",
				Runtime:      "pi",
				RuntimeModel: "localmodels-byok/vllm/qwen3-32b",
				Byok: wire.ByokSummary{
					Configured:  true,
					KeySaved:    true,
					Protocol:    "openai-chat",
					BaseURL:     "http://127.0.0.1:8000",
					Path:        "/v1",
					Endpoint:    "/chat/completions",
					ModelID:     "vllm/qwen3-32b",
					Concurrency: &concurrency,
				},
			},
		}
		d, err := newTestDaemon(t, Options{
			ComputerID:         "computer-1",
			OperationResolver:  fakeOperationResolver{},
			ControlPlane:       cp,
			IdentityStore:      fakeStore{value: device},
			Owners:             []ComputerOwner{{TenantID: "tenant-1", OwnerActorID: "owner-1"}},
			ModelSource:        mgr,
			Runtimes:           []string{"pi"},
			RuntimeDiagnostics: byokDiagnostics,
		})
		if err != nil {
			t.Fatal(err)
		}
		d.daemonID = device.DaemonID

		done := make(chan error, 1)
		go func() { done <- d.runConnection(context.Background(), device) }()
		deadline := time.Now().Add(5 * time.Second)
		for !d.Reconciled() && time.Now().Before(deadline) {
			time.Sleep(5 * time.Millisecond)
		}
		if !d.Reconciled() {
			t.Fatal("daemon did not reach reconciled state")
		}

		// No post-welcome runtime_diagnostics without byok_concurrency.
		for _, event := range stream.snapshotEvents() {
			if event.Type == protocol.EventRuntimeDiagnostics {
				t.Fatalf("unexpected post-welcome runtime_diagnostics without byok_concurrency: %+v", event)
			}
		}

		// Subsequent UpdateRuntimeInventory must strip concurrency.
		updated := json.RawMessage(`[{"type":"pi","status":"ready","protocol":"rpc","checked_at":"2026-11-25T00:01:00Z","models":[{"id":"localmodels-byok/vllm/qwen3-32b","label":"vllm/qwen3-32b","allowed_reasoning_effort":["none"],"default_reasoning_effort":"none","link":"api","is_default":true,"concurrency":8}]}]`)
		if err := d.UpdateRuntimeInventory(context.Background(), []string{"pi"}, updated, nil); err != nil {
			t.Fatal(err)
		}

		// CapabilityModelSourceSucceeded strips Byok.Concurrency without byok_concurrency.
		msStream := &browserEventStream{}
		applyCmd, _ := json.Marshal(wire.CapabilityModelSource{
			ProtocolVersion: protocol.Version,
			CommandID:       "cmd-apply-without-feature",
			RunnerID:        "computer-1",
			TenantID:        "tenant-1",
			OwnerActorID:    "owner-1",
			ConnectionEpoch: 1,
			ExpiresAt:       time.Now().Add(time.Minute).UTC().Format(time.RFC3339Nano),
			Type:            wire.TypeExecute,
			Kind:            wire.KindModelSource,
			Action:          "apply",
			Mode:            "byok",
		})
		if err := d.handleModelSourceCommand(context.Background(), msStream, protocol.Command{
			Type: protocol.CommandCapabilityModelSource, CommandID: "cmd-apply-without-feature", RunnerID: "computer-1", ConnectionEpoch: 1, Payload: applyCmd,
		}); err != nil {
			t.Fatal(err)
		}
		var succeeded wire.CapabilityModelSourceSucceeded
		if err := json.Unmarshal(msStream.events[0].Payload, &succeeded); err != nil {
			t.Fatal(err)
		}
		if succeeded.Status == nil || succeeded.Status.Byok.Concurrency != nil {
			t.Fatalf("CapabilityModelSourceSucceeded without feature kept concurrency: %+v", succeeded.Status)
		}

		close(release)
		if err := <-done; !errors.Is(err, io.EOF) {
			t.Fatalf("runConnection() = %v, want EOF", err)
		}

		var diagEvents []protocol.Event
		for _, event := range stream.snapshotEvents() {
			if event.Type == protocol.EventRuntimeDiagnostics {
				diagEvents = append(diagEvents, event)
			}
		}
		if len(diagEvents) != 1 {
			t.Fatalf("runtime_diagnostics event count = %d, want 1", len(diagEvents))
		}
		var published []provider.RuntimeDiagnostic
		if err := json.Unmarshal(diagEvents[0].Payload, &published); err != nil {
			t.Fatal(err)
		}
		if published[0].Models[0].Concurrency != 0 {
			t.Fatalf("UpdateRuntimeInventory without feature kept concurrency = %d, want 0", published[0].Models[0].Concurrency)
		}
	})
}
