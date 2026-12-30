package daemon

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/localmodels"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/protocol"
	wire "github.com/simplexai-labs/linger/contracts-go/runnergateway"
)

type fakeLocalImportLibrary struct {
	localmodels.Library
	discoverResult wire.LocalModelImportDiscoverResult
	importResult   wire.LocalModelImportResult
	relinkResult   wire.LocalModelRelinkResult
	rootsResult    wire.LocalModelScanRootsResult
	err            error
}

func (f *fakeLocalImportLibrary) DiscoverLocalModels(_ context.Context, _ localmodels.LocalImportDiscoverRequest) (wire.LocalModelImportDiscoverResult, error) {
	return f.discoverResult, f.err
}

func (f *fakeLocalImportLibrary) ImportLocalModel(_ context.Context, _ localmodels.LocalImportRegisterRequest) (wire.LocalModelImportResult, error) {
	return f.importResult, f.err
}

func (f *fakeLocalImportLibrary) RelinkLocalModel(_ context.Context, _ localmodels.LocalImportRelinkRequest) (wire.LocalModelRelinkResult, error) {
	return f.relinkResult, f.err
}

func (f *fakeLocalImportLibrary) ManageLocalScanRoots(_ context.Context, _ string, _ string) (wire.LocalModelScanRootsResult, error) {
	return f.rootsResult, f.err
}

func TestPublishLocalModelsStripsLocalImportWhenUnnegotiated(t *testing.T) {
	supported := true
	snapshot := wire.LocalModelsSnapshot{
		Available:            true,
		ObservedAt:           "2026-12-28T10:00:00Z",
		LocalImportSupported: &supported,
		Pools:                []wire.LocalModelPool{},
		Models: []wire.LocalModel{
			{
				ID:           "local-llama:Q4_K_M",
				Name:         "Llama",
				Quant:        "Q4_K_M",
				Fit:          "unified",
				State:        "idle",
				Availability: wire.LocalModelAvailability{Downloadable: true},
				LocalImport: &wire.LocalModelLocalImport{
					SourceTool:       "ollama",
					SourceLabel:      "Ollama",
					ReferenceMode:    "external_readonly",
					PrimaryPath:      "/models/llama.gguf",
					ShardCount:       1,
					StandbyOnRestart: true,
				},
			},
		},
	}

	stream := &downloadSourceStream{}
	d := &Daemon{computerID: "comp-1", protocolVersion: protocol.Version, localModelsStream: stream}

	// Without serviceFeatureLocalModelsImport: strip both snapshot flag and row metadata.
	d.localModelsImport.Store(false)
	d.PublishLocalModels(snapshot)
	stream.mu.Lock()
	rawLegacy := stream.events[0].Payload
	stream.mu.Unlock()
	var legacyFrame wire.RunnerLocalModels
	if err := json.Unmarshal(rawLegacy, &legacyFrame); err != nil {
		t.Fatal(err)
	}
	if legacyFrame.LocalModels.LocalImportSupported != nil || legacyFrame.LocalModels.Models[0].LocalImport != nil {
		t.Fatalf("expected legacy service to receive stripped snapshot, got %+v", legacyFrame.LocalModels)
	}

	// With serviceFeatureLocalModelsImport: preserve both fields.
	d.localModelsImport.Store(true)
	d.PublishLocalModels(snapshot)
	stream.mu.Lock()
	rawNegotiated := stream.events[1].Payload
	stream.mu.Unlock()
	var negotiatedFrame wire.RunnerLocalModels
	if err := json.Unmarshal(rawNegotiated, &negotiatedFrame); err != nil {
		t.Fatal(err)
	}
	if negotiatedFrame.LocalModels.LocalImportSupported == nil || !*negotiatedFrame.LocalModels.LocalImportSupported {
		t.Fatalf("expected negotiated service to receive local_import_supported=true, got %+v", negotiatedFrame.LocalModels.LocalImportSupported)
	}
	if negotiatedFrame.LocalModels.Models[0].LocalImport == nil || negotiatedFrame.LocalModels.Models[0].LocalImport.PrimaryPath != "/models/llama.gguf" {
		t.Fatalf("expected negotiated service to receive local_import metadata, got %+v", negotiatedFrame.LocalModels.Models[0].LocalImport)
	}
}

func TestPublishLocalModelsNegotiatesCustomModelsCapability(t *testing.T) {
	snapshot := wire.LocalModelsSnapshot{
		Available:  true,
		ObservedAt: "2026-12-28T10:00:00Z",
		Pools:      []wire.LocalModelPool{},
		Models:     []wire.LocalModel{},
	}

	stream := &downloadSourceStream{}
	d := &Daemon{computerID: "comp-1", protocolVersion: protocol.Version, localModelsStream: stream}

	// Without serviceFeatureLocalModelsCustom: custom_models_supported must stay omitted.
	d.localModelsCustom.Store(false)
	d.PublishLocalModels(snapshot)
	stream.mu.Lock()
	rawLegacy := stream.events[0].Payload
	stream.mu.Unlock()
	var legacyFrame wire.RunnerLocalModels
	if err := json.Unmarshal(rawLegacy, &legacyFrame); err != nil {
		t.Fatal(err)
	}
	if legacyFrame.LocalModels.CustomModelsSupported != nil {
		t.Fatalf("expected legacy service to omit custom_models_supported, got %+v", legacyFrame.LocalModels.CustomModelsSupported)
	}

	// With serviceFeatureLocalModelsCustom: custom_models_supported must be reported true.
	d.localModelsCustom.Store(true)
	d.PublishLocalModels(snapshot)
	stream.mu.Lock()
	rawNegotiated := stream.events[1].Payload
	stream.mu.Unlock()
	var negotiatedFrame wire.RunnerLocalModels
	if err := json.Unmarshal(rawNegotiated, &negotiatedFrame); err != nil {
		t.Fatal(err)
	}
	if negotiatedFrame.LocalModels.CustomModelsSupported == nil || !*negotiatedFrame.LocalModels.CustomModelsSupported {
		t.Fatalf("expected negotiated service to receive custom_models_supported=true, got %+v", negotiatedFrame.LocalModels.CustomModelsSupported)
	}
}

func TestHandleLocalModelsImportCommandOwnerAndStructuredError(t *testing.T) {
	lib := &fakeLocalImportLibrary{
		importResult: wire.LocalModelImportResult{ModelID: "local-qwen3:Q4_K_M", AlreadyExisted: false},
	}
	d := &Daemon{
		computerID:      "comp-1",
		protocolVersion: protocol.Version,
		owners:          []ComputerOwner{{TenantID: "tenant-1", OwnerActorID: "owner-1"}},
		localModels:     lib,
	}
	makeCmd := func(owner string, action string) protocol.Command {
		payload, err := json.Marshal(wire.CapabilityLocalModelsImport{
			ProtocolVersion: protocol.Version,
			CommandID:       "cmd-import-1",
			RunnerID:        "comp-1",
			TenantID:        "tenant-1",
			OwnerActorID:    owner,
			ConnectionEpoch: 1,
			ExpiresAt:       time.Now().Add(time.Minute).UTC().Format(time.RFC3339Nano),
			Type:            wire.TypeExecute,
			Kind:            wire.KindLocalModelsImport,
			Action:          action,
			PrimaryPath:     "/models/qwen3.gguf",
		})
		if err != nil {
			t.Fatal(err)
		}
		return protocol.Command{
			Type:            protocol.CommandCapabilityLocalModelsImport,
			CommandID:       "cmd-import-1",
			RunnerID:        "comp-1",
			ConnectionEpoch: 1,
			Payload:         payload,
		}
	}

	// Non-owner rejected.
	stream := &downloadSourceStream{}
	if err := d.handleLocalModelsImportCommand(context.Background(), stream, makeCmd("stranger-2", "import")); err != nil {
		t.Fatal(err)
	}
	stream.mu.Lock()
	ev := stream.events[0]
	stream.mu.Unlock()
	if ev.Type != protocol.EventCapabilityLocalModelsImportFailed {
		t.Fatalf("expected failed event for non-owner, got %s", ev.Type)
	}

	// Owner succeeds.
	stream = &downloadSourceStream{}
	if err := d.handleLocalModelsImportCommand(context.Background(), stream, makeCmd("owner-1", "import")); err != nil {
		t.Fatal(err)
	}
	stream.mu.Lock()
	ev = stream.events[0]
	stream.mu.Unlock()
	if ev.Type != protocol.EventCapabilityLocalModelsImportSucceeded {
		t.Fatalf("expected succeeded event for owner, got %s", ev.Type)
	}

	// Structured LocalImportError propagates exact code.
	lib.err = &localmodels.LocalImportError{Code: "DATALESS_CLOUD_FILE", Message: "File is in iCloud", Retryable: false}
	stream = &downloadSourceStream{}
	if err := d.handleLocalModelsImportCommand(context.Background(), stream, makeCmd("owner-1", "import")); err != nil {
		t.Fatal(err)
	}
	stream.mu.Lock()
	var failed wire.CapabilityLocalModelsImportFailed
	if err := json.Unmarshal(stream.events[0].Payload, &failed); err != nil {
		t.Fatal(err)
	}
	stream.mu.Unlock()
	if failed.Error.Code != "DATALESS_CLOUD_FILE" {
		t.Fatalf("expected DATALESS_CLOUD_FILE, got %s", failed.Error.Code)
	}
}
