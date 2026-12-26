package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/linger/transport"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/localmodels"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/protocol"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/provider"
	wire "github.com/simplexai-labs/linger/contracts-go/runnergateway"
)

type fakeLocalModels struct {
	mu               sync.Mutex
	actions          []localmodels.Action
	refusal          *wire.LocalModelActionRefusal
	unanswered       bool
	ensured          []string
	ensureErr        error
	standby          map[string]bool
	loadedHealthy    map[string]bool
	activeLeases     map[string]int
	leaseReleases    int
	managedPiDir     string
	nominalWindow    int
	effectiveWindow  int
	nativeJSONSchema map[string]bool
	engines          map[string]string
	progress         map[string]string
	piSpecs          map[string]localmodels.DirectPiModelSpec
	countPrompt      func(context.Context, string, string) uint64
}

func (f *fakeLocalModels) Act(_ context.Context, action localmodels.Action, _ time.Time) (*wire.LocalModelActionRefusal, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.actions = append(f.actions, action)
	return f.refusal, !f.unanswered
}

func (f *fakeLocalModels) Refresh(context.Context) wire.LocalModelsSnapshot {
	return wire.LocalModelsSnapshot{}
}

func (f *fakeLocalModels) EnsureLoaded(_ context.Context, piModel string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ensured = append(f.ensured, piModel)
	return f.ensureErr
}

func (f *fakeLocalModels) IsStandbyModel(piModel string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.standby[piModel]
}

func (f *fakeLocalModels) WillLoad(piModel string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.standby[piModel]
}

func (f *fakeLocalModels) IsLoadedHealthy(_ context.Context, piModel string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.loadedHealthy == nil {
		return !f.standby[piModel]
	}
	healthy, ok := f.loadedHealthy[piModel]
	if !ok {
		return true
	}
	return healthy
}

func (f *fakeLocalModels) AcquireUse(piModel string) func() {
	f.mu.Lock()
	if f.activeLeases == nil {
		f.activeLeases = make(map[string]int)
	}
	f.activeLeases[piModel]++
	f.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			f.mu.Lock()
			f.activeLeases[piModel]--
			f.leaseReleases++
			f.mu.Unlock()
		})
	}
}

func (f *fakeLocalModels) ResolvePiModel(model string) localmodels.PiModelBinding {
	f.mu.Lock()
	defer f.mu.Unlock()
	var caps localmodels.PiCapabilities
	if spec, ok := f.piSpecs[model]; ok {
		caps = spec.PiCapabilities()
	}
	caps.Engine = f.engines[model]
	caps.PrefillProgress = f.progress[model]
	caps.NativeSchema = f.nativeJSONSchema[model]
	// The PolyStrata fixture advertises constrained decoding with buffered output.
	caps.StreamingSchema = caps.NativeSchema && caps.Engine != "polystrata"
	b := localmodels.PiModelBinding{PiCapabilities: caps, RoomWarmup: caps.Engine == "polystrata", Directory: f.managedPiDir, CatalogWindow: f.nominalWindow, LoadedWindow: f.effectiveWindow}
	if spec, ok := f.piSpecs[model]; ok && f.countPrompt != nil {
		spec.ContextTokens = uint64(b.RunContextWindow(int(spec.ContextTokens)))
		b.PromptExceedsContext = func(ctx context.Context, system, input string) bool {
			return spec.ContextTokens > 0 && f.countPrompt(ctx, system, input) >= spec.ContextTokens
		}
	}
	return b
}

func TestLocalModelsCommandAnswersAcceptedOrRefused(t *testing.T) {
	library := &fakeLocalModels{}
	d := &Daemon{computerID: "computer", localModels: library, owners: []ComputerOwner{{TenantID: "tenant", OwnerActorID: "owner"}}}
	expires := time.Now().Add(time.Minute).UTC().Format(time.RFC3339Nano)
	send := func(fields map[string]any) (protocol.Event, map[string]any) {
		t.Helper()
		request := map[string]any{
			"type": "execute", "kind": "local_models", "protocol_version": "2", "command_id": "command-1",
			"runner_id": "computer", "tenant_id": "tenant", "owner_actor_id": "owner", "connection_epoch": 7, "expires_at": expires,
		}
		for key, value := range fields {
			request[key] = value
		}
		payload, _ := json.Marshal(request)
		stream := &browserEventStream{}
		d.localModelsStream = stream
		command := protocol.Command{Type: protocol.CommandCapabilityLocalModels, ProtocolVersion: "2", CommandID: "command-1", RunnerID: "computer", ConnectionEpoch: 7, Payload: payload}
		if err := d.handleLocalModelsCommand(t.Context(), stream, command); err != nil {
			t.Fatal(err)
		}
		if len(stream.events) != 1 {
			t.Fatalf("events = %+v", stream.events)
		}
		var frame map[string]any
		if err := json.Unmarshal(stream.events[0].Payload, &frame); err != nil {
			t.Fatal(err)
		}
		if frame["type"] != "executed" || frame["kind"] != "local_models" || frame["command_id"] != "command-1" ||
			frame["runner_id"] != "computer" || frame["tenant_id"] != "tenant" || frame["connection_epoch"] != float64(7) ||
			frame["expires_at"] != expires || frame["action"] != request["action"] {
			t.Fatalf("identity was not echoed: %v", frame)
		}
		return stream.events[0], frame
	}

	event, frame := send(map[string]any{"action": "load", "model_id": "qwen3-4b:Q4_K_M", "unload_first": []string{"gemma3-4b:Q4_K_M"}})
	if event.Type != protocol.EventCapabilityLocalModelsAccepted || frame["outcome"] != "accepted" || frame["model_id"] != "qwen3-4b:Q4_K_M" || frame["refusal"] != nil {
		t.Fatalf("accepted = %s %v", event.Type, frame)
	}
	if got := library.actions[0]; got.Name != "load" || got.Model != "qwen3-4b:Q4_K_M" || len(got.UnloadFirst) != 1 || got.UnloadFirst[0] != "gemma3-4b:Q4_K_M" {
		t.Fatalf("action = %+v", got)
	}

	need, free := uint64(8<<30), uint64(2<<30)
	library.refusal = &wire.LocalModelActionRefusal{Code: "LOAD_NO_ROOM", Pool: "gpu:0", NeedBytes: &need, FreeBytes: &free}
	event, frame = send(map[string]any{"action": "load", "model_id": "qwen3-4b:Q4_K_M"})
	refusal, _ := frame["refusal"].(map[string]any)
	if event.Type != protocol.EventCapabilityLocalModelsRefused || frame["outcome"] != "refused" ||
		refusal["code"] != "LOAD_NO_ROOM" || refusal["pool"] != "gpu:0" || refusal["need_bytes"] != float64(need) || refusal["free_bytes"] != float64(free) {
		t.Fatalf("refused = %s %v", event.Type, frame)
	}
	library.refusal = nil

	calls := len(library.actions)
	for _, invalid := range []map[string]any{
		{"action": "download", "model_id": "--base-dir=/tmp"},
		{"action": "refresh", "model_id": "qwen3-4b:Q4_K_M"},
		{"action": "unload", "model_id": "qwen3-4b:Q4_K_M", "unload_first": []string{"other:Q4"}},
		{"action": "format", "model_id": "qwen3-4b:Q4_K_M"},
	} {
		if _, frame := send(invalid); frame["outcome"] != "refused" || frame["refusal"].(map[string]any)["code"] != "MODEL_UNKNOWN" {
			t.Fatalf("%v answered %v", invalid, frame)
		}
	}
	if _, frame := send(map[string]any{"action": "refresh", "owner_actor_id": "intruder"}); frame["refusal"].(map[string]any)["code"] != "TOOL_FAILED" {
		t.Fatalf("another owner answered %v", frame)
	}
	if len(library.actions) != calls {
		t.Fatalf("rejected commands reached the library: %+v", library.actions[calls:])
	}

	d.localModels = nil
	if _, frame := send(map[string]any{"action": "refresh"}); frame["refusal"].(map[string]any)["code"] != "TOOL_NOT_INSTALLED" {
		t.Fatalf("no library answered %v", frame)
	}
}

func TestLocalModelsCommandTheToolDidNotDecideInTimeGetsNoAnswer(t *testing.T) {
	library := &fakeLocalModels{unanswered: true}
	d := &Daemon{computerID: "computer", localModels: library, owners: []ComputerOwner{{TenantID: "tenant", OwnerActorID: "owner"}}}
	payload, _ := json.Marshal(map[string]any{
		"runner_id": "computer", "tenant_id": "tenant", "owner_actor_id": "owner", "action": "load", "model_id": "qwen3-4b:Q4_K_M",
		"expires_at": time.Now().Add(time.Minute).UTC().Format(time.RFC3339Nano),
	})
	stream := &browserEventStream{}
	d.localModelsStream = stream
	if err := d.handleLocalModelsCommand(t.Context(), stream, protocol.Command{Type: protocol.CommandCapabilityLocalModels, Payload: payload}); err != nil {
		t.Fatal(err)
	}
	// "accepted" would claim a decision the tool never made.
	if len(stream.events) != 0 || len(library.actions) != 1 {
		t.Fatalf("events = %+v, actions = %+v", stream.events, library.actions)
	}
}

func TestExpiredLocalModelsCommandIsNotStarted(t *testing.T) {
	library := &fakeLocalModels{}
	d := &Daemon{computerID: "computer", localModels: library, owners: []ComputerOwner{{TenantID: "tenant", OwnerActorID: "owner"}}}
	payload, _ := json.Marshal(map[string]any{
		"runner_id": "computer", "tenant_id": "tenant", "owner_actor_id": "owner", "action": "download", "model_id": "qwen3-4b:Q4_K_M",
		"expires_at": time.Now().Add(-time.Second).UTC().Format(time.RFC3339Nano),
	})
	stream := &browserEventStream{}
	d.localModelsStream = stream
	if err := d.handleLocalModelsCommand(t.Context(), stream, protocol.Command{Type: protocol.CommandCapabilityLocalModels, Payload: payload}); err != nil {
		t.Fatal(err)
	}
	if len(stream.events) != 0 || len(library.actions) != 0 {
		t.Fatalf("expired command answered %+v and ran %+v", stream.events, library.actions)
	}
}

// A Computer without the tool reports available:false on connect through the
// real library.
func TestConnectedComputerWithoutTheToolReportsToolNotInstalled(t *testing.T) {
	stream := &browserEventStream{}
	d := &Daemon{computerID: "computer", protocolVersion: protocol.Version, diagnosticsStream: stream, localModelsStream: stream}
	library := localmodels.New(localmodels.Options{JobDirectory: filepath.Join(t.TempDir(), "jobs"), Publish: d.PublishLocalModels})
	defer library.Close()
	d.localModels = library
	library.Refresh(t.Context())
	library.Refresh(t.Context())
	if len(stream.events) != 2 {
		t.Fatalf("events = %+v", stream.events)
	}
	for index, event := range stream.events {
		var frame wire.RunnerLocalModels
		if err := json.Unmarshal(event.Payload, &frame); err != nil {
			t.Fatal(err)
		}
		if event.Type != protocol.EventLocalModels || frame.Type != "runner.local_models" || frame.ProtocolVersion != "2" ||
			frame.RunnerID != "computer" || frame.Revision != uint64(index+1) || frame.LocalModels.Available ||
			frame.LocalModels.Reason == nil || frame.LocalModels.Reason.Code != "TOOL_NOT_INSTALLED" {
			t.Fatalf("frame %d = %s %+v", index, event.Type, frame)
		}
	}

	d.diagnosticsStream, d.localModelsStream = nil, nil
	library.Refresh(t.Context())
	if len(stream.events) != 2 {
		t.Fatal("a snapshot was sent without a connection")
	}
}

// publishingLocalModels publishes one snapshot per Refresh, like the real
// library, and counts the reads.
type publishingLocalModels struct {
	fakeLocalModels
	publish   func(wire.LocalModelsSnapshot)
	refreshes chan struct{}
}

func (f *publishingLocalModels) Refresh(context.Context) wire.LocalModelsSnapshot {
	snapshot := wire.LocalModelsSnapshot{Available: true}
	f.publish(snapshot)
	f.refreshes <- struct{}{}
	return snapshot
}

// A newer Computer connected to an Agent Service that predates local models
// (a desktop upgrade leaves the old service running) must not send
// runner.local_models: that service closes the connection on the frame.
// Only a welcome whose service_features names local_models opens the family.
func TestLocalModelsFramesFollowTheWelcomeServiceFeatures(t *testing.T) {
	for _, test := range []struct {
		name     string
		features []string
		want     bool
	}{
		{name: "older service", features: nil, want: false},
		{name: "current service", features: []string{"local_models"}, want: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			device, err := transport.GenerateIdentity()
			if err != nil {
				t.Fatal(err)
			}
			release := make(chan struct{})
			stream := &fakeStream{
				commands: []protocol.Command{
					{Type: protocol.CommandRunnerWelcome, ConnectionEpoch: 1, ServiceFeatures: test.features},
					{Type: protocol.CommandRunnerReconciled, RunnerID: "computer-1", ConnectionEpoch: 1},
				},
				wait: release,
			}
			library := &publishingLocalModels{refreshes: make(chan struct{}, 4)}
			d, err := newTestDaemon(t, Options{
				ComputerID: "computer-1", ControlPlane: fakeControlPlane{stream: stream}, IdentityStore: fakeStore{value: device},
				OperationResolver: fakeOperationResolver{}, LocalModels: library,
				Owners: []ComputerOwner{{TenantID: "tenant", OwnerActorID: "owner"}},
			})
			if err != nil {
				t.Fatal(err)
			}
			library.publish = d.PublishLocalModels
			done := make(chan error, 1)
			go func() { done <- d.runConnection(t.Context(), device) }()
			// Commands apply in order, so the receipt marks the welcome applied.
			deadline := time.Now().Add(5 * time.Second)
			for !d.Reconciled() && time.Now().Before(deadline) {
				time.Sleep(time.Millisecond)
			}
			if !d.Reconciled() {
				t.Fatal("the connection was not welcomed")
			}
			if test.want {
				select {
				case <-library.refreshes:
				case <-time.After(5 * time.Second):
					t.Fatal("the welcomed connection did not read the library")
				}
			}
			// A library change while connected publishes through the same gate.
			d.PublishLocalModels(wire.LocalModelsSnapshot{Available: true})

			payload, _ := json.Marshal(map[string]any{
				"type": "execute", "kind": "local_models", "protocol_version": "2", "command_id": "command-1",
				"runner_id": "computer-1", "tenant_id": "tenant", "owner_actor_id": "owner", "connection_epoch": 1,
				"expires_at": time.Now().Add(time.Minute).UTC().Format(time.RFC3339Nano), "action": "refresh",
			})
			if err := d.handleLocalModelsCommand(t.Context(), stream, protocol.Command{
				Type: protocol.CommandCapabilityLocalModels, ProtocolVersion: "2", CommandID: "command-1",
				RunnerID: "computer-1", ConnectionEpoch: 1, Payload: payload,
			}); err != nil {
				t.Fatal(err)
			}
			close(release)
			if err := <-done; !errors.Is(err, io.EOF) {
				t.Fatalf("connection ended with %v", err)
			}

			var snapshots int
			var outcome protocol.Event
			for _, event := range stream.snapshotEvents() {
				switch event.Type {
				case protocol.EventLocalModels:
					snapshots++
				case protocol.EventCapabilityLocalModelsAccepted, protocol.EventCapabilityLocalModelsRefused:
					outcome = event
				}
			}
			if test.want {
				if snapshots != 2 || outcome.Type != protocol.EventCapabilityLocalModelsAccepted {
					t.Fatalf("snapshots = %d, outcome = %s", snapshots, outcome.Type)
				}
				return
			}
			select {
			case <-library.refreshes:
				t.Fatal("the library was read for a service that does not accept snapshots")
			default:
			}
			if snapshots != 0 || outcome.Type != protocol.EventCapabilityLocalModelsRefused {
				t.Fatalf("snapshots = %d, outcome = %s", snapshots, outcome.Type)
			}
			if actions := library.actions; len(actions) != 0 {
				t.Fatalf("the library ran %+v", actions)
			}
		})
	}
}

func TestPublishLocalModelsDowngradesDiagnosticsForOlderServices(t *testing.T) {
	need, have := uint64(16<<30), uint64(8<<30)
	conc, hostRAM := uint64(1), uint64(19<<30)
	rich := wire.LocalModelsSnapshot{
		Available:  true,
		ObservedAt: "2026-11-22T00:00:00Z",
		Debug:      &wire.LocalModelsDebugInfo{Mode: "tiny", Source: "env"},
		Pools:      []wire.LocalModelPool{},
		Models: []wire.LocalModel{
			{
				ID: "m1:Q4", Name: "M1", Quant: "Q4", Fit: "none", State: "absent",
				Engine: "polystrata", EngineLabel: "PolyStrata 0.2.19-poly.1 · CUDA",
				Concurrency: &conc, HostRamBytes: &hostRAM,
				Availability: wire.LocalModelAvailability{
					Downloadable: false,
					Reason: &wire.LocalModelAvailabilityReason{
						Code:          "DRIVER_UPDATE_REQUIRED",
						RequiredCuda:  "12.8",
						DetectedCuda:  "11.8",
						DriverVersion: "525.60",
					},
				},
			},
			{
				ID: "m2:Q4", Name: "M2", Quant: "Q4", Fit: "none", State: "absent",
				Availability: wire.LocalModelAvailability{
					Downloadable: false,
					Reason: &wire.LocalModelAvailabilityReason{
						Code: "MEMORY_INSUFFICIENT", NeedBytes: &need, HaveBytes: &have, MemoryKind: "ram",
					},
				},
			},
			{
				ID: "m3:Q4", Name: "M3", Quant: "Q4", Fit: "gpu", Pool: "gpu:0", State: "failed",
				Error: &wire.LocalModelError{Code: "UNKNOWN_ERROR", Detail: "future"},
			},
		},
	}

	// Without local_models_diagnostics, local_models_engine, or local_models_concurrency_probe,
	// new fields and codes are downgraded cleanly.
	probing := true
	rich.Models = append(rich.Models, wire.LocalModel{
		ID: "m4:Q4", Name: "M4", Quant: "Q4", Fit: "gpu", Pool: "gpu:0", State: "loading",
		ConcurrencyProbing: &probing,
	})
	streamOld := &browserEventStream{}
	dOld := &Daemon{computerID: "computer", protocolVersion: protocol.Version, localModelsStream: streamOld}
	dOld.PublishLocalModels(rich)
	var oldFrame wire.RunnerLocalModels
	if err := json.Unmarshal(streamOld.events[0].Payload, &oldFrame); err != nil {
		t.Fatal(err)
	}
	if oldFrame.LocalModels.Debug != nil {
		t.Fatalf("legacy service received debug: %+v", oldFrame.LocalModels.Debug)
	}
	if oldFrame.LocalModels.Models[0].Engine != "" || oldFrame.LocalModels.Models[0].EngineLabel != "" ||
		oldFrame.LocalModels.Models[0].Concurrency != nil || oldFrame.LocalModels.Models[0].HostRamBytes != nil {
		t.Fatalf("legacy service received engine metadata: %+v", oldFrame.LocalModels.Models[0])
	}
	if oldFrame.LocalModels.Models[3].ConcurrencyProbing != nil {
		t.Fatalf("legacy service received concurrency_probing: %+v", oldFrame.LocalModels.Models[3])
	}
	r0 := oldFrame.LocalModels.Models[0].Availability.Reason
	if r0 == nil || r0.Code != "PLATFORM_UNSUPPORTED" || r0.RequiredCuda != "" || r0.DetectedCuda != "" {
		t.Fatalf("legacy reason 0 = %+v", r0)
	}
	r1 := oldFrame.LocalModels.Models[1].Availability.Reason
	if r1 == nil || r1.Code != "MEMORY_INSUFFICIENT" || r1.MemoryKind != "" || r1.NeedBytes == nil || *r1.NeedBytes != need {
		t.Fatalf("legacy reason 1 = %+v", r1)
	}
	if oldFrame.LocalModels.Models[2].Error == nil || oldFrame.LocalModels.Models[2].Error.Code != "ENGINE_START_FAILED" {
		t.Fatalf("legacy error = %+v", oldFrame.LocalModels.Models[2].Error)
	}

	// With local_models_diagnostics alone, diagnostics pass through while engine metadata is still stripped.
	streamDiag := &browserEventStream{}
	dDiag := &Daemon{computerID: "computer", protocolVersion: protocol.Version, localModelsStream: streamDiag}
	dDiag.localModelsDiagnostics.Store(true)
	dDiag.PublishLocalModels(rich)
	var diagFrame wire.RunnerLocalModels
	if err := json.Unmarshal(streamDiag.events[0].Payload, &diagFrame); err != nil {
		t.Fatal(err)
	}
	if diagFrame.LocalModels.Debug == nil || diagFrame.LocalModels.Debug.Mode != "tiny" ||
		diagFrame.LocalModels.Models[0].Availability.Reason.Code != "DRIVER_UPDATE_REQUIRED" ||
		diagFrame.LocalModels.Models[1].Availability.Reason.MemoryKind != "ram" ||
		diagFrame.LocalModels.Models[2].Error.Code != "UNKNOWN_ERROR" {
		t.Fatalf("diagnostics frame lost diagnostic fields: %+v", diagFrame.LocalModels)
	}
	if diagFrame.LocalModels.Models[0].Engine != "" || diagFrame.LocalModels.Models[0].Concurrency != nil ||
		diagFrame.LocalModels.Models[0].HostRamBytes != nil {
		t.Fatalf("diagnostics-only service received engine metadata: %+v", diagFrame.LocalModels.Models[0])
	}

	// With local_models_diagnostics, local_models_engine, and local_models_concurrency_probe,
	// all fields pass through intact.
	streamFull := &browserEventStream{}
	dFull := &Daemon{computerID: "computer", protocolVersion: protocol.Version, localModelsStream: streamFull}
	dFull.localModelsDiagnostics.Store(true)
	dFull.localModelsEngine.Store(true)
	dFull.localModelsConcurrencyProbe.Store(true)
	dFull.PublishLocalModels(rich)
	var fullFrame wire.RunnerLocalModels
	if err := json.Unmarshal(streamFull.events[0].Payload, &fullFrame); err != nil {
		t.Fatal(err)
	}
	m0 := fullFrame.LocalModels.Models[0]
	if m0.Engine != "polystrata" || m0.EngineLabel != "PolyStrata 0.2.19-poly.1 · CUDA" ||
		m0.Concurrency == nil || *m0.Concurrency != 1 ||
		m0.HostRamBytes == nil || *m0.HostRamBytes != hostRAM {
		t.Fatalf("full frame lost engine fields: %+v", m0)
	}
	if m3 := fullFrame.LocalModels.Models[3]; m3.ConcurrencyProbing == nil || !*m3.ConcurrencyProbing {
		t.Fatalf("full frame lost concurrency_probing: %+v", m3)
	}
	// Diagnostics + engine without concurrency_probe still strips concurrency_probing.
	if diagFrame.LocalModels.Models[3].ConcurrencyProbing != nil {
		t.Fatalf("service without concurrency_probe received concurrency_probing: %+v", diagFrame.LocalModels.Models[3])
	}
}

func TestPublishLocalModelsGatesExternalHolders(t *testing.T) {
	snapshot := wire.LocalModelsSnapshot{
		Pools: []wire.LocalModelPool{
			{ID: "gpu:0", Kind: "gpu", ExternalHolders: []wire.LocalModelPoolExternalHolder{{Name: "msedge", Bytes: 10}}},
			{ID: "ram", Kind: "ram", ExternalHolders: []wire.LocalModelPoolExternalHolder{}},
		},
	}
	publish := func(feature bool) []map[string]any {
		t.Helper()
		stream := &browserEventStream{}
		d := &Daemon{computerID: "computer", protocolVersion: protocol.Version, localModelsStream: stream}
		d.localModelsExternalHolders.Store(feature)
		d.PublishLocalModels(snapshot)
		var frame struct {
			LocalModels struct {
				Pools []map[string]any `json:"pools"`
			} `json:"local_models"`
		}
		if err := json.Unmarshal(stream.events[0].Payload, &frame); err != nil {
			t.Fatal(err)
		}
		return frame.LocalModels.Pools
	}

	for _, pool := range publish(false) {
		if _, ok := pool["external_holders"]; ok {
			t.Fatalf("legacy service received external_holders: %+v", pool)
		}
	}
	if len(snapshot.Pools[0].ExternalHolders) != 1 || snapshot.Pools[1].ExternalHolders == nil {
		t.Fatalf("stripping mutated the caller's snapshot: %+v", snapshot.Pools)
	}

	pools := publish(true)
	if holders, ok := pools[0]["external_holders"].([]any); !ok || len(holders) != 1 {
		t.Fatalf("holders did not pass through: %+v", pools[0])
	}
	if holders, ok := pools[1]["external_holders"].([]any); !ok || len(holders) != 0 {
		t.Fatalf("empty holders did not pass through as []: %+v", pools[1])
	}
}

func TestPublishLocalModelsGatesStorageFields(t *testing.T) {
	exists := true
	storage := &wire.LocalModelStorage{
		Dir:          "/home/alice/.simplexai/runtime/localmodels/models/models",
		PrimaryPath:  "/home/alice/.simplexai/runtime/localmodels/models/models/qwen.gguf",
		DedicatedDir: false,
		DiskBytes:    4096,
		FilesPresent: true,
		Files: []wire.LocalModelStorageFile{
			{Path: "/home/alice/.simplexai/runtime/localmodels/models/models/qwen.gguf", Role: "weights", SizeBytes: 4096, Present: true, Shared: false},
		},
	}
	snapshot := wire.LocalModelsSnapshot{
		Available:  true,
		ObservedAt: "2026-11-27T00:00:00Z",
		Host: &wire.LocalModelHost{
			Platform:        "linux",
			Arch:            "x86_64",
			OsLabel:         "Ubuntu",
			EngineLabel:     "llama.cpp",
			ModelsDir:       "/home/alice/.simplexai/runtime/localmodels/models/models",
			ModelsDirExists: &exists,
			Gpus:            []wire.LocalModelGpu{},
		},
		Pools: []wire.LocalModelPool{},
		Models: []wire.LocalModel{
			{ID: "qwen:Q4", Name: "Qwen", Quant: "Q4", Fit: "gpu", Pool: "gpu:0", State: "idle", Storage: storage},
		},
	}

	publish := func(feature bool) map[string]any {
		t.Helper()
		stream := &browserEventStream{}
		d := &Daemon{computerID: "computer", protocolVersion: protocol.Version, localModelsStream: stream}
		d.localModelsStorage.Store(feature)
		d.PublishLocalModels(snapshot)
		var frame struct {
			LocalModels map[string]any `json:"local_models"`
		}
		if err := json.Unmarshal(stream.events[0].Payload, &frame); err != nil {
			t.Fatal(err)
		}
		return frame.LocalModels
	}

	legacy := publish(false)
	legacyHost := legacy["host"].(map[string]any)
	if _, ok := legacyHost["models_dir"]; ok {
		t.Fatalf("legacy service received host.models_dir: %+v", legacyHost)
	}
	if _, ok := legacyHost["models_dir_exists"]; ok {
		t.Fatalf("legacy service received host.models_dir_exists: %+v", legacyHost)
	}
	legacyModel := legacy["models"].([]any)[0].(map[string]any)
	if _, ok := legacyModel["storage"]; ok {
		t.Fatalf("legacy service received model.storage: %+v", legacyModel)
	}
	// Caller-owned Host pointer and Models slice must remain unmutated.
	if snapshot.Host.ModelsDir == "" || snapshot.Host.ModelsDirExists == nil || snapshot.Models[0].Storage == nil {
		t.Fatalf("stripping mutated caller-owned snapshot: host=%+v model=%+v", snapshot.Host, snapshot.Models[0])
	}

	modern := publish(true)
	modernHost := modern["host"].(map[string]any)
	if modernHost["models_dir"] != snapshot.Host.ModelsDir || modernHost["models_dir_exists"] != true {
		t.Fatalf("modern host lost storage fields: %+v", modernHost)
	}
	modernModel := modern["models"].([]any)[0].(map[string]any)
	modernStorage, ok := modernModel["storage"].(map[string]any)
	if !ok || modernStorage["primary_path"] != storage.PrimaryPath {
		t.Fatalf("modern model lost storage: %+v", modernModel)
	}
}

func TestLocalModelsForceLoadAndAdmissionV2Gating(t *testing.T) {
	library := &fakeLocalModels{}
	d := &Daemon{computerID: "computer", protocolVersion: protocol.Version, localModels: library, owners: []ComputerOwner{{TenantID: "tenant", OwnerActorID: "owner"}}}
	expires := time.Now().Add(time.Minute).UTC().Format(time.RFC3339Nano)
	send := func(fields map[string]any) map[string]any {
		t.Helper()
		request := map[string]any{
			"type": "execute", "kind": "local_models", "protocol_version": "2", "command_id": "command-force",
			"runner_id": "computer", "tenant_id": "tenant", "owner_actor_id": "owner", "connection_epoch": 7, "expires_at": expires,
		}
		for key, value := range fields {
			request[key] = value
		}
		payload, _ := json.Marshal(request)
		stream := &browserEventStream{}
		d.localModelsStream = stream
		if err := d.handleLocalModelsCommand(t.Context(), stream, protocol.Command{
			Type: protocol.CommandCapabilityLocalModels, ProtocolVersion: "2", CommandID: "command-force",
			RunnerID: "computer", ConnectionEpoch: 7, Payload: payload,
		}); err != nil {
			t.Fatal(err)
		}
		var frame map[string]any
		if err := json.Unmarshal(stream.events[0].Payload, &frame); err != nil {
			t.Fatal(err)
		}
		return frame
	}

	if frame := send(map[string]any{"action": "load", "model_id": "qwen3-4b:Q4_K_M", "force": true}); frame["outcome"] != "accepted" {
		t.Fatalf("force load outcome = %v", frame)
	}
	if len(library.actions) != 1 || !library.actions[0].Force {
		t.Fatalf("force load action = %+v", library.actions)
	}
	for _, invalid := range []map[string]any{
		{"action": "unload", "model_id": "qwen3-4b:Q4_K_M", "force": true},
		{"action": "download", "model_id": "qwen3-4b:Q4_K_M", "force": true},
		{"action": "refresh", "force": true},
	} {
		frame := send(invalid)
		if frame["outcome"] != "refused" || frame["refusal"].(map[string]any)["code"] != "MODEL_UNKNOWN" {
			t.Fatalf("%v answered %v", invalid, frame)
		}
	}

	// Refusal shortfall_bytes and can_force are stripped unless local_models_admission_v2 is negotiated.
	need, free, shortfall := uint64(10<<30), uint64(6<<30), uint64(4<<30)
	canForce := true
	library.refusal = &wire.LocalModelActionRefusal{
		Code: "LOAD_NO_ROOM", Pool: "unified", NeedBytes: &need, FreeBytes: &free,
		ShortfallBytes: &shortfall, CanForce: &canForce,
	}
	legacyFrame := send(map[string]any{"action": "load", "model_id": "qwen3-4b:Q4_K_M"})
	legacyRefusal := legacyFrame["refusal"].(map[string]any)
	if _, hasShortfall := legacyRefusal["shortfall_bytes"]; hasShortfall {
		t.Fatalf("legacy refusal leaked shortfall_bytes: %+v", legacyRefusal)
	}
	if _, hasCanForce := legacyRefusal["can_force"]; hasCanForce {
		t.Fatalf("legacy refusal leaked can_force: %+v", legacyRefusal)
	}

	d.localModelsAdmissionV2.Store(true)
	v2Frame := send(map[string]any{"action": "load", "model_id": "qwen3-4b:Q4_K_M"})
	v2Refusal := v2Frame["refusal"].(map[string]any)
	if v2Refusal["shortfall_bytes"] != float64(shortfall) || v2Refusal["can_force"] != true {
		t.Fatalf("admission v2 refusal lost room fields: %+v", v2Refusal)
	}

	// Snapshot elastic fields are stripped unless local_models_admission_v2 is negotiated.
	minBytes, retries := uint64(5<<30), uint64(1)
	pressureFree, pressureBudget := uint64(1<<30), uint64(8<<30)
	degraded, forced := true, true
	snap := wire.LocalModelsSnapshot{
		Available: true, ObservedAt: "2026-11-25T00:00:00Z", Pools: []wire.LocalModelPool{},
		Models: []wire.LocalModel{
			{
				ID: "m1:Q4", Name: "M1", Quant: "Q4", Fit: "gpu", Pool: "gpu:0", State: "loaded",
				MinimumMemoryBytes: &minBytes, Degraded: &degraded, DegradationReason: "reduced_context",
				RequestedPosture: &wire.LocalModelPosture{ContextTokens: 65536, Slots: 2},
				EffectivePosture: &wire.LocalModelPosture{ContextTokens: 32768, Slots: 1},
				MemoryPressureWarning: &wire.LocalModelPressureWarning{
					Level: "soft", Pool: "gpu:0", FreeBytes: &pressureFree, BudgetBytes: &pressureBudget,
				},
				OomRetries: &retries, Forced: &forced,
			},
			{
				ID: "m2:Q4", Name: "M2", Quant: "Q4", Fit: "gpu", Pool: "gpu:0", State: "failed",
				Error: &wire.LocalModelError{
					Code: "LOAD_NO_ROOM", Pool: "gpu:0", NeedBytes: &need, FreeBytes: &free,
					ShortfallBytes: &shortfall, CanForce: &canForce,
				},
			},
		},
	}
	publish := func(feature bool) wire.LocalModelsSnapshot {
		stream := &browserEventStream{}
		daemon := &Daemon{computerID: "computer", protocolVersion: protocol.Version, localModelsStream: stream}
		daemon.localModelsAdmissionV2.Store(feature)
		daemon.PublishLocalModels(snap)
		var frame wire.RunnerLocalModels
		if err := json.Unmarshal(stream.events[0].Payload, &frame); err != nil {
			t.Fatal(err)
		}
		return frame.LocalModels
	}
	oldSnap := publish(false)
	if oldSnap.Models[0].MinimumMemoryBytes != nil || oldSnap.Models[0].Degraded != nil ||
		oldSnap.Models[0].EffectivePosture != nil || oldSnap.Models[0].MemoryPressureWarning != nil ||
		oldSnap.Models[0].OomRetries != nil || oldSnap.Models[0].Forced != nil ||
		oldSnap.Models[1].Error.Pool != "" || oldSnap.Models[1].Error.ShortfallBytes != nil || oldSnap.Models[1].Error.CanForce != nil {
		t.Fatalf("legacy snapshot leaked admission v2 fields: %+v", oldSnap.Models)
	}
	v2Snap := publish(true)
	if v2Snap.Models[0].MinimumMemoryBytes == nil || *v2Snap.Models[0].MinimumMemoryBytes != minBytes ||
		v2Snap.Models[0].Degraded == nil || !*v2Snap.Models[0].Degraded ||
		v2Snap.Models[0].EffectivePosture == nil || v2Snap.Models[0].MemoryPressureWarning == nil ||
		v2Snap.Models[1].Error.ShortfallBytes == nil || *v2Snap.Models[1].Error.ShortfallBytes != shortfall ||
		v2Snap.Models[1].Error.CanForce == nil || !*v2Snap.Models[1].Error.CanForce {
		t.Fatalf("v2 snapshot lost admission v2 fields: %+v", v2Snap.Models)
	}
}

func TestPublishLocalModelsGatesCatalogV2(t *testing.T) {
	rank, score, bits, speed, fits, best := uint64(1), uint64(53), 3.5, 95.0, true, true
	snapshot := wire.LocalModelsSnapshot{
		Models: []wire.LocalModel{{
			ID: "inkling-2-mini-gsq-iq3s-poly:GSQ-RCO-IQ3_S", Name: "Inkling 2 Mini (GSQ-RCO IQ3_S)", Quant: "GSQ-RCO-IQ3_S",
			Fit: "gpu", Pool: "gpu:0", State: "absent",
			FitsNow: &fits, GroupID: "inkling-2-mini", DisplayName: "Inkling 2 Mini", SuitabilityRank: &rank,
			BestForHost: &best, QuantMethod: "gsq_rco", BitsPerWeight: &bits, QuantFidelity: "high_fidelity_compact",
			EngineDisplayName: "PolyStrata", OffloadMode: "gpu_resident",
			RecommendationReasons: []string{"best_quality_for_hardware", "polystrata_engine"},
			BaselineComparison: &wire.LocalModelBaselineComparison{
				ReferenceQuant: "UD-Q4_K_XL", DownloadSavedBytes: 6206228070, MemorySavedBytes: 5476083302,
			},
			QualityScore: &score, EstimatedTokensPerSecond: &speed,
		}},
	}
	publish := func(feature bool) map[string]any {
		t.Helper()
		stream := &browserEventStream{}
		d := &Daemon{computerID: "computer", protocolVersion: protocol.Version, localModelsStream: stream}
		d.localModelsCatalogV2.Store(feature)
		d.PublishLocalModels(snapshot)
		var frame struct {
			LocalModels struct {
				Models []map[string]any `json:"models"`
			} `json:"local_models"`
		}
		if err := json.Unmarshal(stream.events[0].Payload, &frame); err != nil {
			t.Fatal(err)
		}
		return frame.LocalModels.Models[0]
	}
	catalogKeys := []string{
		"fits_now", "group_id", "display_name", "suitability_rank", "best_for_host", "quant_method",
		"bits_per_weight", "quant_fidelity", "engine_display_name", "offload_mode", "recommendation_reasons",
		"baseline_comparison", "quality_score", "estimated_tokens_per_second",
	}
	legacy := publish(false)
	for _, key := range catalogKeys {
		if _, ok := legacy[key]; ok {
			t.Fatalf("legacy service received %s: %+v", key, legacy)
		}
	}
	if snapshot.Models[0].GroupID != "inkling-2-mini" || snapshot.Models[0].BaselineComparison == nil {
		t.Fatalf("stripping mutated the caller's snapshot: %+v", snapshot.Models[0])
	}
	current := publish(true)
	for _, key := range catalogKeys {
		if _, ok := current[key]; !ok {
			t.Fatalf("catalog_v2 service lost %s: %+v", key, current)
		}
	}
}

func TestPublishLocalModelsGatesBestForTier(t *testing.T) {
	best := true
	snapshot := wire.LocalModelsSnapshot{
		Models: []wire.LocalModel{{
			ID: "inkling-2-mini-gsq-iq3s-poly:GSQ-RCO-IQ3_S", Name: "Inkling 2 Mini (GSQ-RCO IQ3_S)", Quant: "GSQ-RCO-IQ3_S",
			Fit: "gpu", Pool: "gpu:0", State: "absent",
			GroupID: "inkling-2-mini", BestForHost: &best, BestForTier: &best,
		}},
	}
	publish := func(feature bool) map[string]any {
		t.Helper()
		stream := &browserEventStream{}
		d := &Daemon{computerID: "computer", protocolVersion: protocol.Version, localModelsStream: stream}
		d.localModelsCatalogV2.Store(true)
		d.localModelsBestForTier.Store(feature)
		d.PublishLocalModels(snapshot)
		var frame struct {
			LocalModels struct {
				Models []map[string]any `json:"models"`
			} `json:"local_models"`
		}
		if err := json.Unmarshal(stream.events[0].Payload, &frame); err != nil {
			t.Fatal(err)
		}
		return frame.LocalModels.Models[0]
	}
	legacy := publish(false)
	if _, ok := legacy["best_for_tier"]; ok {
		t.Fatalf("service without the feature received best_for_tier: %+v", legacy)
	}
	if _, ok := legacy["group_id"]; !ok {
		t.Fatalf("catalog v2 metadata was stripped with the per-tier feature: %+v", legacy)
	}
	if snapshot.Models[0].BestForTier == nil {
		t.Fatalf("stripping mutated the caller's snapshot: %+v", snapshot.Models[0])
	}
	current := publish(true)
	if _, ok := current["best_for_tier"]; !ok {
		t.Fatalf("service with the feature lost best_for_tier: %+v", current)
	}
}

func TestPublishLocalModelsGatesForwardCompatEngineAndCatalogCap(t *testing.T) {
	models := make([]wire.LocalModel, 0, 260)
	for i := 0; i < 258; i++ {
		models = append(models, wire.LocalModel{
			ID:   "absent-model-" + time.Duration(i).String() + ":Q4",
			Name: "Absent", Quant: "Q4_K_M", Fit: "gpu", Pool: "gpu:0", State: "absent",
		})
	}
	models = append(models,
		wire.LocalModel{
			ID: "mlx-installed:Q4", Name: "MLX Model", Quant: "Q4", Fit: "unified", Pool: "unified", State: "idle",
			Engine: "mlx", EngineLabel: "MLX 0.25 · Metal", EngineDisplayName: "MLX",
		},
		wire.LocalModel{
			ID: "poly-loaded:Q4", Name: "Poly Model", Quant: "Q4", Fit: "gpu", Pool: "gpu:0", State: "loaded",
			Engine: "polystrata", EngineLabel: "PolyStrata",
		},
	)
	snapshot := wire.LocalModelsSnapshot{Available: true, ObservedAt: "2026-12-05T00:00:00Z", Models: models}

	publish := func(feature bool) []wire.LocalModel {
		t.Helper()
		stream := &browserEventStream{}
		d := &Daemon{computerID: "computer", protocolVersion: protocol.Version, localModelsStream: stream}
		d.localModelsEngine.Store(true)
		d.localModelsCatalogV2.Store(true)
		d.localModelsForwardCompat.Store(feature)
		d.PublishLocalModels(snapshot)
		var frame wire.RunnerLocalModels
		if err := json.Unmarshal(stream.events[0].Payload, &frame); err != nil {
			t.Fatal(err)
		}
		return frame.LocalModels.Models
	}

	legacy := publish(false)
	if len(legacy) != 256 {
		t.Fatalf("legacy model count = %d, want 256", len(legacy))
	}
	if legacy[0].ID != "mlx-installed:Q4" || legacy[0].Engine != "" || legacy[0].EngineLabel != "MLX 0.25 · Metal" || legacy[0].EngineDisplayName != "MLX" {
		t.Fatalf("legacy prioritized mlx model = %+v", legacy[0])
	}
	if legacy[1].ID != "poly-loaded:Q4" || legacy[1].Engine != "polystrata" {
		t.Fatalf("legacy prioritized polystrata model = %+v", legacy[1])
	}
	if snapshot.Models[258].Engine != "mlx" {
		t.Fatalf("downgrade mutated caller snapshot: %+v", snapshot.Models[258])
	}

	current := publish(true)
	if len(current) != 260 {
		t.Fatalf("forward-compat model count = %d, want 260", len(current))
	}
	if current[258].Engine != "mlx" {
		t.Fatalf("forward-compat service lost mlx engine: %+v", current[258])
	}
}

func TestPublishLocalModelsGatesInactiveKit(t *testing.T) {
	stream := &browserEventStream{}
	d := &Daemon{computerID: "computer", protocolVersion: protocol.Version, localModelsStream: stream}
	snapshot := wire.LocalModelsSnapshot{Reason: &wire.LocalModelsUnavailableReason{Code: localmodels.CodeToolInactive}}
	for i, want := range []string{localmodels.CodeToolNotInstalled, localmodels.CodeToolInactive} {
		d.localModelsInactive.Store(i == 1)
		d.PublishLocalModels(snapshot)
		var frame struct {
			LocalModels wire.LocalModelsSnapshot `json:"local_models"`
		}
		if err := json.Unmarshal(stream.events[i].Payload, &frame); err != nil || frame.LocalModels.Reason == nil || frame.LocalModels.Reason.Code != want {
			t.Fatalf("want %s: %s", want, stream.events[i].Payload)
		}
	}
	d.clearDiagnosticsStream(stream)
	if d.localModelsInactive.Load() {
		t.Fatal("model capabilities survived disconnect without a speech stream")
	}
}

func TestPublishLocalModelsGatesEngineUpdate(t *testing.T) {
	dl := uint64(120_000_000)
	reuses := true
	snapshot := wire.LocalModelsSnapshot{
		Available:  true,
		ObservedAt: "2026-12-06T00:00:00Z",
		Models: []wire.LocalModel{{
			ID: "qwen3-4b:Q4_K_M", Name: "Qwen3 4B", Quant: "Q4_K_M",
			Fit: "gpu", Pool: "gpu:0", State: "loaded",
			EngineUpdate: &wire.LocalModelEngineUpdate{
				Available:        true,
				Upgradeable:      true,
				InstalledVersion: "0.2.19",
				TargetVersion:    "0.2.20",
				DownloadBytes:    &dl,
				ReusesWeights:    &reuses,
				UpgradeState:     "staging",
			},
		}},
	}
	publish := func(feature bool) map[string]any {
		t.Helper()
		stream := &browserEventStream{}
		d := &Daemon{computerID: "computer", protocolVersion: protocol.Version, localModelsStream: stream}
		d.localModelsEngineUpgrade.Store(feature)
		d.PublishLocalModels(snapshot)
		var frame struct {
			LocalModels struct {
				Models []map[string]any `json:"models"`
			} `json:"local_models"`
		}
		if err := json.Unmarshal(stream.events[0].Payload, &frame); err != nil {
			t.Fatal(err)
		}
		return frame.LocalModels.Models[0]
	}

	legacy := publish(false)
	if _, ok := legacy["engine_update"]; ok {
		t.Fatalf("service without local_models_engine_upgrade received engine_update: %+v", legacy)
	}
	if snapshot.Models[0].EngineUpdate == nil {
		t.Fatal("stripping mutated caller snapshot")
	}

	current := publish(true)
	eu, ok := current["engine_update"].(map[string]any)
	if !ok || eu["available"] != true || eu["target_version"] != "0.2.20" || eu["upgrade_state"] != "staging" {
		t.Fatalf("service with local_models_engine_upgrade lost engine_update: %+v", current)
	}
}

func TestLocalModelsCommandRoutesUpgradeEngineAndGatesRefusals(t *testing.T) {
	library := &fakeLocalModels{}
	d := &Daemon{computerID: "computer", localModels: library, owners: []ComputerOwner{{TenantID: "tenant", OwnerActorID: "owner"}}}
	d.localModelsEngineUpgrade.Store(true)
	expires := time.Now().Add(time.Minute).UTC().Format(time.RFC3339Nano)
	send := func(fields map[string]any) (protocol.Event, map[string]any) {
		t.Helper()
		request := map[string]any{
			"type": "execute", "kind": "local_models", "protocol_version": "2", "command_id": "command-ue",
			"runner_id": "computer", "tenant_id": "tenant", "owner_actor_id": "owner", "connection_epoch": 9, "expires_at": expires,
		}
		for key, value := range fields {
			request[key] = value
		}
		payload, _ := json.Marshal(request)
		stream := &browserEventStream{}
		d.localModelsStream = stream
		command := protocol.Command{Type: protocol.CommandCapabilityLocalModels, ProtocolVersion: "2", CommandID: "command-ue", RunnerID: "computer", ConnectionEpoch: 9, Payload: payload}
		if err := d.handleLocalModelsCommand(t.Context(), stream, command); err != nil {
			t.Fatal(err)
		}
		var frame map[string]any
		if err := json.Unmarshal(stream.events[0].Payload, &frame); err != nil {
			t.Fatal(err)
		}
		return stream.events[0], frame
	}

	event, frame := send(map[string]any{"action": "upgrade_engine", "model_id": "qwen3-4b:Q4_K_M", "defer_until_idle": true})
	if event.Type != protocol.EventCapabilityLocalModelsAccepted || frame["outcome"] != "accepted" {
		t.Fatalf("upgrade_engine defer accepted = %s %+v", event.Type, frame)
	}
	if got := library.actions[len(library.actions)-1]; got.Name != localmodels.ActionUpgradeEngine || !got.DeferUntilIdle || got.ForceTerminate {
		t.Fatalf("routed action = %+v", got)
	}

	// Both defer_until_idle and force_terminate together must be rejected before Library.Act.
	callsBefore := len(library.actions)
	event, _ = send(map[string]any{"action": "upgrade_engine", "model_id": "qwen3-4b:Q4_K_M", "defer_until_idle": true, "force_terminate": true})
	if event.Type != protocol.EventCapabilityLocalModelsRefused || len(library.actions) != callsBefore {
		t.Fatalf("conflicting upgrade_engine flags should be refused before Library.Act")
	}

	// Refusal codes pass through when feature is negotiated and downgrade when absent.
	library.refusal = &wire.LocalModelActionRefusal{Code: localmodels.CodeModelBusy}
	_, frame = send(map[string]any{"action": "upgrade_engine", "model_id": "qwen3-4b:Q4_K_M"})
	if refusal, _ := frame["refusal"].(map[string]any); refusal["code"] != localmodels.CodeModelBusy {
		t.Fatalf("expected MODEL_BUSY with feature negotiated, got %+v", refusal)
	}
	d.localModelsEngineUpgrade.Store(false)
	_, frame = send(map[string]any{"action": "upgrade_engine", "model_id": "qwen3-4b:Q4_K_M"})
	if refusal, _ := frame["refusal"].(map[string]any); refusal["code"] != "JOB_RUNNING" {
		t.Fatalf("expected MODEL_BUSY downgraded to JOB_RUNNING without feature, got %+v", refusal)
	}
}

func TestLocalModelsVariantUpgradeFeatureGatingAndRouting(t *testing.T) {
	possible := true
	need := uint64(15_000_000_000)
	reclaim := uint64(20_000_000_000)
	paused := false
	resumable := uint64(1024)
	snap := wire.LocalModelsSnapshot{
		Available:  true,
		ObservedAt: time.Now().UTC().Format(time.RFC3339Nano),
		Pools:      []wire.LocalModelPool{},
		Models: []wire.LocalModel{{
			ID:             "qwen4:q4",
			Name:           "Qwen4",
			Quant:          "Q4_K_M",
			Fit:            "gpu",
			State:          "loaded",
			SlotID:         "qwen4",
			CatalogStatus:  "deprecated",
			DownloadPaused: &paused,
			ResumableBytes: &resumable,
			SlotPiModel:    "localmodels-lib-slot-qwen4/qwen4",
			LegacyPiModels: []string{"localmodels-lib-qwen4-q4/Qwen4-Q4"},
			VariantUpdate: &wire.LocalModelVariantUpdate{
				Available:     true,
				Policy:        "optional",
				TargetModelID: "qwen4:gsq-iq3s",
			},
		}},
		Slots: []wire.LocalModelSlot{{
			SlotID:          "qwen4",
			DisplayName:     "Qwen4",
			ActiveVariantID: "qwen4:q4",
			State:           "loaded",
		}},
	}

	stripped := stripLocalModelsVariantUpgrade(snap)
	if len(stripped.Slots) != 0 {
		t.Fatalf("expected slots stripped, got %+v", stripped.Slots)
	}
	m := stripped.Models[0]
	if m.SlotID != "" || m.CatalogStatus != "" || m.DownloadPaused != nil || m.ResumableBytes != nil ||
		m.SlotPiModel != "" || len(m.LegacyPiModels) != 0 || m.VariantUpdate != nil {
		t.Fatalf("expected all variant upgrade fields stripped, got %+v", m)
	}

	downgraded := downgradeLocalModelActionRefusalVariantUpgrade(wire.LocalModelActionRefusal{
		Code:                localmodels.CodeVariantUpgradeUnsupported,
		SpaceSaverPossible:  &possible,
		SpaceSaverNeedBytes: &need,
		ReclaimableOldBytes: &reclaim,
	})
	if downgraded.Code != "INVALID_STATE" || downgraded.SpaceSaverPossible != nil ||
		downgraded.SpaceSaverNeedBytes != nil || downgraded.ReclaimableOldBytes != nil {
		t.Fatalf("expected refusal downgraded and space-saver fields stripped, got %+v", downgraded)
	}

	if !validLocalModelAction(localmodels.Action{
		Name:         localmodels.ActionUpgradeVariant,
		Model:        "qwen4:q4",
		TargetModel:  "qwen4:gsq-iq3s",
		ReplaceFirst: true,
	}) {
		t.Fatal("expected valid upgrade_variant action")
	}
	if validLocalModelAction(localmodels.Action{
		Name:        localmodels.ActionUpgradeVariant,
		Model:       "qwen4:q4",
		TargetModel: "qwen4:q4",
	}) {
		t.Fatal("expected self-target upgrade_variant to be rejected")
	}
	if !validLocalModelAction(localmodels.Action{Name: localmodels.ActionPauseVariantUpgrade, Model: "qwen4:q4"}) ||
		!validLocalModelAction(localmodels.Action{Name: localmodels.ActionCancelVariantUpgrade, Model: "qwen4:q4"}) {
		t.Fatal("expected pause/cancel variant upgrade actions to be valid")
	}
}

type slotIdentityFakeLocalModels struct {
	fakeLocalModels
	slotMu              sync.Mutex
	slotIdentityEnabled bool
	slotTransitions     []bool
	onSlotToggle        func(enabled bool)
	slotToPhysical      map[string]string
	cachedSnapshot      *wire.LocalModelsSnapshot
}

func (f *slotIdentityFakeLocalModels) Snapshot() *wire.LocalModelsSnapshot {
	f.slotMu.Lock()
	defer f.slotMu.Unlock()
	return f.cachedSnapshot
}

func (f *slotIdentityFakeLocalModels) SetSlotIdentityEnabled(enabled bool) {
	f.slotMu.Lock()
	prev := f.slotIdentityEnabled
	f.slotIdentityEnabled = enabled
	f.slotTransitions = append(f.slotTransitions, enabled)
	cb := f.onSlotToggle
	f.slotMu.Unlock()
	if prev != enabled && cb != nil {
		go cb(enabled)
	}
}

func (f *slotIdentityFakeLocalModels) ResolveActivePiModel(piModel string) string {
	f.slotMu.Lock()
	defer f.slotMu.Unlock()
	if resolved, ok := f.slotToPhysical[piModel]; ok {
		return resolved
	}
	return piModel
}

func (f *slotIdentityFakeLocalModels) isSlotIdentityEnabled() bool {
	f.slotMu.Lock()
	defer f.slotMu.Unlock()
	return f.slotIdentityEnabled
}

func TestDaemonGatesSlotSelectorsUntilWelcomeNegotiatesVariantUpgrade(t *testing.T) {
	const (
		slotID     = "qwen4-35b-a3b"
		physicalPi = "localmodels-lib-qwen4-35b-a3b-gsq-iq3s/Qwen4-35B-GSQ-IQ3S"
	)
	slotPi := localmodels.SlotPiModelID(slotID)
	buildMergedDiagnostics := func(t *testing.T, catalog *localmodels.PiCatalog, slotEnabled bool) json.RawMessage {
		t.Helper()
		row := wire.LocalModel{
			ID:          "qwen4-35b-a3b:gsq-iq3s",
			Name:        "Qwen4 35B GSQ-IQ3S",
			DisplayName: "Qwen4 35B-A3B",
			Quant:       "GSQ-IQ3S",
			Fit:         "gpu",
			State:       "loaded",
			PiModel:     physicalPi,
			SlotID:      slotID,
		}
		if slotEnabled {
			row.SlotPiModel = slotPi
		}
		snap := &wire.LocalModelsSnapshot{
			Available:  true,
			ObservedAt: time.Now().UTC().Format(time.RFC3339Nano),
			Models:     []wire.LocalModel{row},
		}
		rawPi := []provider.RuntimeDiagnostic{{
			Type:      "pi",
			Status:    "ready",
			Protocol:  "rpc",
			CheckedAt: time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC),
			Models: []provider.RuntimeModel{{
				ID:                     physicalPi,
				Label:                  "Qwen4 35B GSQ-IQ3S",
				AllowedReasoningEffort: []string{"low", "high"},
				IsDefault:              true,
			}},
		}}
		merged := catalog.Merge(rawPi, nil, localmodels.PiCapabilities{}, snap)
		encoded, err := json.Marshal(merged)
		if err != nil {
			t.Fatal(err)
		}
		return encoded
	}
	decodePiModels := func(t *testing.T, raw json.RawMessage) []provider.RuntimeModel {
		t.Helper()
		var diags []provider.RuntimeDiagnostic
		if err := json.Unmarshal(raw, &diags); err != nil {
			t.Fatalf("unmarshal diagnostics %s: %v", string(raw), err)
		}
		for _, diag := range diags {
			if diag.Type == "pi" {
				return diag.Models
			}
		}
		t.Fatalf("no pi diagnostic in %s", string(raw))
		return nil
	}

	t.Run("welcome without local_models_variant_upgrade keeps physical pi_model in hello and diagnostics", func(t *testing.T) {
		device, err := transport.GenerateIdentity()
		if err != nil {
			t.Fatal(err)
		}
		catalog := localmodels.NewPiCatalog(t.TempDir())
		lm := &slotIdentityFakeLocalModels{
			slotToPhysical: map[string]string{slotPi: physicalPi},
		}
		release := make(chan struct{})
		stream := &fakeStream{
			commands: []protocol.Command{
				{Type: protocol.CommandRunnerWelcome, ConnectionEpoch: 1, ServiceFeatures: []string{serviceFeatureLocalModels}},
			},
			wait: release,
		}
		cp := &recordingControlPlane{stream: stream}
		d, err := newTestDaemon(t, Options{
			ComputerID:         "computer-1",
			OperationResolver:  fakeOperationResolver{},
			ControlPlane:       cp,
			IdentityStore:      fakeStore{value: device},
			Runtimes:           []string{"pi"},
			RuntimeDiagnostics: buildMergedDiagnostics(t, catalog, false),
			LocalModels:        lm,
		})
		if err != nil {
			t.Fatal(err)
		}
		d.daemonID = device.DaemonID
		done := make(chan error, 1)
		go func() { done <- d.runConnection(context.Background(), device) }()
		waitForEvents(t, stream, 1)

		if len(cp.hellos) != 1 {
			t.Fatalf("hello count = %d, want 1", len(cp.hellos))
		}
		helloModels := decodePiModels(t, cp.hellos[0].RuntimeDiagnostics)
		if len(helloModels) != 1 || helloModels[0].ID != physicalPi || localmodels.IsSlotPiModel(helloModels[0].ID) {
			t.Fatalf("initial runner.hello leaked slot selector: %+v", helloModels)
		}
		if lm.isSlotIdentityEnabled() {
			t.Fatal("slotIdentityEnabled must remain false without local_models_variant_upgrade")
		}
		// Even if a discovery raced with a slot selector, UpdateRuntimeInventory must downgrade it for legacy services.
		if err := d.UpdateRuntimeInventory(context.Background(), []string{"pi"}, buildMergedDiagnostics(t, catalog, true), nil); err != nil {
			t.Fatal(err)
		}
		waitForEvents(t, stream, 2)
		var diagEvents []protocol.Event
		for _, event := range stream.snapshotEvents() {
			if event.Type == protocol.EventRuntimeDiagnostics {
				diagEvents = append(diagEvents, event)
			}
		}
		if len(diagEvents) != 1 {
			t.Fatalf("runtime_diagnostics count = %d, want 1", len(diagEvents))
		}
		sentModels := decodePiModels(t, diagEvents[0].Payload)
		if len(sentModels) != 1 || sentModels[0].ID != physicalPi || localmodels.IsSlotPiModel(sentModels[0].ID) {
			t.Fatalf("legacy runtime_diagnostics leaked slot selector: %+v", sentModels)
		}
		close(release)
		if err := <-done; !errors.Is(err, io.EOF) {
			t.Fatalf("runConnection() = %v, want EOF", err)
		}
	})

	t.Run("welcome with local_models_variant_upgrade keeps hello physical then publishes slot selector", func(t *testing.T) {
		device, err := transport.GenerateIdentity()
		if err != nil {
			t.Fatal(err)
		}
		catalog := localmodels.NewPiCatalog(t.TempDir())
		var d *Daemon
		refreshed := make(chan bool, 4)
		lm := &slotIdentityFakeLocalModels{
			slotToPhysical: map[string]string{slotPi: physicalPi},
		}
		lm.onSlotToggle = func(enabled bool) {
			_ = d.UpdateRuntimeInventory(context.Background(), []string{"pi"}, buildMergedDiagnostics(t, catalog, enabled), nil)
			refreshed <- enabled
		}
		release := make(chan struct{})
		stream := &fakeStream{
			commands: []protocol.Command{
				{
					Type:            protocol.CommandRunnerWelcome,
					ConnectionEpoch: 1,
					ServiceFeatures: []string{serviceFeatureLocalModels, serviceFeatureLocalModelsVariantUpgrade},
				},
			},
			wait: release,
		}
		cp := &recordingControlPlane{stream: stream}
		d, err = newTestDaemon(t, Options{
			ComputerID:         "computer-1",
			OperationResolver:  fakeOperationResolver{},
			ControlPlane:       cp,
			IdentityStore:      fakeStore{value: device},
			Runtimes:           []string{"pi"},
			RuntimeDiagnostics: buildMergedDiagnostics(t, catalog, false),
			LocalModels:        lm,
		})
		if err != nil {
			t.Fatal(err)
		}
		d.daemonID = device.DaemonID
		done := make(chan error, 1)
		go func() { done <- d.runConnection(context.Background(), device) }()

		select {
		case enabled := <-refreshed:
			if !enabled {
				t.Fatal("expected first slot toggle after welcome to enable slot identity")
			}
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for post-welcome runtimeChanged republish")
		}
		waitForEvents(t, stream, 2)

		// Initial runner.hello MUST carry physical pi_model only.
		helloModels := decodePiModels(t, cp.hellos[0].RuntimeDiagnostics)
		if len(helloModels) != 1 || helloModels[0].ID != physicalPi || localmodels.IsSlotPiModel(helloModels[0].ID) {
			t.Fatalf("initial runner.hello leaked slot selector: %+v", helloModels)
		}
		// Post-welcome runtime_diagnostics MUST carry canonical slot_pi_model.
		var diagEvents []protocol.Event
		for _, event := range stream.snapshotEvents() {
			if event.Type == protocol.EventRuntimeDiagnostics {
				diagEvents = append(diagEvents, event)
			}
		}
		if len(diagEvents) == 0 {
			t.Fatal("expected post-welcome runtime_diagnostics event")
		}
		postModels := decodePiModels(t, diagEvents[len(diagEvents)-1].Payload)
		if len(postModels) != 1 || postModels[0].ID != slotPi {
			t.Fatalf("post-welcome runtime_diagnostics = %+v, want %q", postModels, slotPi)
		}

		// Closing connection must transition slotIdentityEnabled true -> false and trigger runtimeChanged.
		close(release)
		if err := <-done; !errors.Is(err, io.EOF) {
			t.Fatalf("runConnection() = %v, want EOF", err)
		}
		select {
		case enabled := <-refreshed:
			if enabled {
				t.Fatal("expected disconnect slot toggle to disable slot identity")
			}
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for disconnect runtimeChanged republish")
		}
		if lm.isSlotIdentityEnabled() || d.localModelsVariantUpgrade.Load() {
			t.Fatal("slot identity flags were not cleared after disconnect")
		}
	})

	t.Run("fast reconnect from new service to legacy service never leaks slot selector in hello", func(t *testing.T) {
		device, err := transport.GenerateIdentity()
		if err != nil {
			t.Fatal(err)
		}
		catalog := localmodels.NewPiCatalog(t.TempDir())
		lm := &slotIdentityFakeLocalModels{
			slotToPhysical: map[string]string{slotPi: physicalPi},
		}
		// Simulate stale slot-enabled d.runtimeDiagnostics left over right as a fast reconnect begins
		// before an async runtimeChanged refresh completes.
		stream := &fakeStream{
			commands: []protocol.Command{
				{Type: protocol.CommandRunnerWelcome, ConnectionEpoch: 2, ServiceFeatures: []string{serviceFeatureLocalModels}},
			},
		}
		cp := &recordingControlPlane{stream: stream}
		d, err := newTestDaemon(t, Options{
			ComputerID:         "computer-1",
			OperationResolver:  fakeOperationResolver{},
			ControlPlane:       cp,
			IdentityStore:      fakeStore{value: device},
			Runtimes:           []string{"pi"},
			RuntimeDiagnostics: buildMergedDiagnostics(t, catalog, true),
			LocalModels:        lm,
		})
		if err != nil {
			t.Fatal(err)
		}
		d.daemonID = device.DaemonID
		lm.SetSlotIdentityEnabled(true)

		if err := d.runConnection(context.Background(), device); !errors.Is(err, io.EOF) {
			t.Fatalf("runConnection() = %v, want EOF", err)
		}
		if len(cp.hellos) != 1 {
			t.Fatalf("hello count = %d, want 1", len(cp.hellos))
		}
		helloModels := decodePiModels(t, cp.hellos[0].RuntimeDiagnostics)
		if len(helloModels) != 1 || helloModels[0].ID != physicalPi || localmodels.IsSlotPiModel(helloModels[0].ID) {
			t.Fatalf("reconnect runner.hello leaked slot selector: %+v", helloModels)
		}
		if lm.isSlotIdentityEnabled() {
			t.Fatal("slotIdentityEnabled must be reset to false before/after legacy reconnect")
		}
	})

	t.Run("welcome with local_models_variant_upgrade publishes runner.local_models before slot-rewritten runtime_diagnostics", func(t *testing.T) {
		device, err := transport.GenerateIdentity()
		if err != nil {
			t.Fatal(err)
		}
		catalog := localmodels.NewPiCatalog(t.TempDir())
		legacyPi := "localmodels-lib-qwen4-35b-a3b-q4/Qwen4-35B-Q4"
		cachedSnap := &wire.LocalModelsSnapshot{
			Available:  true,
			ObservedAt: time.Now().UTC().Format(time.RFC3339Nano),
			Models: []wire.LocalModel{{
				ID:             "qwen4-35b-a3b:gsq-iq3s",
				Name:           "Qwen4 35B GSQ-IQ3S",
				DisplayName:    "Qwen4 35B-A3B",
				Quant:          "GSQ-IQ3S",
				Fit:            "gpu",
				State:          "loaded",
				PiModel:        physicalPi,
				SlotID:         slotID,
				SlotPiModel:    slotPi,
				LegacyPiModels: []string{legacyPi},
			}},
		}
		lm := &slotIdentityFakeLocalModels{
			slotToPhysical: map[string]string{slotPi: physicalPi},
			cachedSnapshot: cachedSnap,
		}
		stream := &fakeStream{
			commands: []protocol.Command{
				{
					Type:            protocol.CommandRunnerWelcome,
					ConnectionEpoch: 3,
					ServiceFeatures: []string{serviceFeatureLocalModels, serviceFeatureLocalModelsVariantUpgrade},
				},
			},
		}
		cp := &recordingControlPlane{stream: stream}
		d, err := newTestDaemon(t, Options{
			ComputerID:         "computer-1",
			OperationResolver:  fakeOperationResolver{},
			ControlPlane:       cp,
			IdentityStore:      fakeStore{value: device},
			Runtimes:           []string{"pi"},
			RuntimeDiagnostics: buildMergedDiagnostics(t, catalog, true),
			LocalModels:        lm,
		})
		if err != nil {
			t.Fatal(err)
		}
		d.daemonID = device.DaemonID

		if err := d.runConnection(context.Background(), device); !errors.Is(err, io.EOF) {
			t.Fatalf("runConnection() = %v, want EOF", err)
		}

		events := stream.snapshotEvents()
		firstLocalModelsIdx := -1
		firstSlotDiagIdx := -1
		for i, event := range events {
			if event.Type == protocol.EventLocalModels && firstLocalModelsIdx < 0 {
				var frame wire.RunnerLocalModels
				if err := json.Unmarshal(event.Payload, &frame); err != nil {
					t.Fatalf("unmarshal runner.local_models: %v", err)
				}
				if len(frame.LocalModels.Models) == 1 && frame.LocalModels.Models[0].SlotPiModel == slotPi {
					firstLocalModelsIdx = i
				}
			}
			if event.Type == protocol.EventRuntimeDiagnostics && firstSlotDiagIdx < 0 {
				models := decodePiModels(t, event.Payload)
				if len(models) == 1 && models[0].ID == slotPi {
					firstSlotDiagIdx = i
				}
			}
		}
		if firstLocalModelsIdx < 0 || firstSlotDiagIdx < 0 {
			t.Fatalf("expected both runner.local_models (idx=%d) and slot-rewritten runner.runtime_diagnostics (idx=%d)", firstLocalModelsIdx, firstSlotDiagIdx)
		}
		if firstLocalModelsIdx >= firstSlotDiagIdx {
			t.Fatalf("runner.local_models (idx=%d) must be published BEFORE slot-rewritten runner.runtime_diagnostics (idx=%d)", firstLocalModelsIdx, firstSlotDiagIdx)
		}
	})
}
