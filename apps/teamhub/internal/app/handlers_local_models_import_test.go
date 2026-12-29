package app

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/agentruntimestate"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/roomagent"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/store"
	"github.com/simplexai-labs/linger/contracts-go/nodeservicesinternal"
	"github.com/simplexai-labs/linger/contracts-go/teamhubinternal"
	httpapi "github.com/simplexai-labs/linger/contracts-go/teamhubpublic"
)

type fakeLocalImportComputerManager struct {
	fakeLocalComputerManager
	discoverResp nodeservicesinternal.LocalModelImportDiscoverResponse
	importResp   nodeservicesinternal.LocalModelImportResponse
	relinkResp   nodeservicesinternal.LocalModelRelinkResponse
	rootsResp    nodeservicesinternal.LocalModelScanRootsResponse
	importErr    error
	lastOp       string
}

func (f *fakeLocalImportComputerManager) DiscoverLocalModels(_ context.Context, _ roomagent.LocalComputerTarget, _ nodeservicesinternal.LocalModelImportDiscoverRequest) (nodeservicesinternal.LocalModelImportDiscoverResponse, error) {
	f.lastOp = "discover"
	return f.discoverResp, f.importErr
}

func (f *fakeLocalImportComputerManager) ImportLocalModel(_ context.Context, _ roomagent.LocalComputerTarget, _ nodeservicesinternal.LocalModelImportRequest) (nodeservicesinternal.LocalModelImportResponse, error) {
	f.lastOp = "import"
	return f.importResp, f.importErr
}

func (f *fakeLocalImportComputerManager) RelinkLocalModel(_ context.Context, _ roomagent.LocalComputerTarget, _ nodeservicesinternal.LocalModelRelinkRequest) (nodeservicesinternal.LocalModelRelinkResponse, error) {
	f.lastOp = "relink"
	return f.relinkResp, f.importErr
}

func (f *fakeLocalImportComputerManager) ManageLocalScanRoots(_ context.Context, _ roomagent.LocalComputerTarget, _ nodeservicesinternal.LocalModelScanRootsRequest) (nodeservicesinternal.LocalModelScanRootsResponse, error) {
	f.lastOp = "roots"
	return f.rootsResp, f.importErr
}

func TestLocalModelsViewStripsLocalImportPathsForNonOwner(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	seen := now.Add(-10 * time.Second)
	snapshotJSON := `{
		"available": true,
		"observed_at": "2026-12-28T11:59:50Z",
		"tool_version": "0.2.10rc2",
		"local_import_supported": true,
		"pools": [],
		"models": [{
			"id": "local-llama-3-8b:Q4_K_M",
			"name": "Llama 3 8B",
			"description": "Local GGUF imported from Ollama",
			"quant": "Q4_K_M",
			"context_tokens": 131072,
			"vision": true,
			"download_bytes": 5000000000,
			"memory_bytes": 6000000000,
			"fit": "unified",
			"recommended": false,
			"availability": {"downloadable": true},
			"pool": "unified",
			"state": "failed",
			"error": {
				"code": "MODEL_FILES_MISSING",
				"path": "/Users/owner/.ollama/models/blobs/sha256-secret",
				"detail": "External model file unavailable (not_found); relink or remove: secret-model.gguf"
			},
			"local_import": {
				"source_tool": "ollama",
				"source_label": "Ollama",
				"reference_mode": "external_readonly",
				"primary_path": "/Users/owner/.ollama/models/blobs/sha256-secret",
				"shard_count": 1,
				"mmproj_path": "/Users/owner/.ollama/models/blobs/sha256-mmproj",
				"mmproj_bytes": 500000000,
				"standby_on_restart": true,
				"missing": false,
				"imported_at": "2026-12-28T11:00:00Z"
			}
		}]
	}`
	record := agentruntimestate.LocalModelsRecord{
		ComputerID:  "computer_1",
		DisplayName: "Studio",
		Status:      "online",
		LastSeenAt:  &seen,
		Owner:       agentruntimestate.LocalComputerOwner{TenantID: "tenant_1", OwnerActorID: "actor_owner"},
		Snapshot:    json.RawMessage(snapshotJSON),
	}

	// Owner sees local_import_supported=true and full paths.
	ownerView, err := localModelsView(record, "actor_owner", now)
	if err != nil {
		t.Fatal(err)
	}
	if ownerView.LocalImportSupported == nil || !*ownerView.LocalImportSupported {
		t.Fatalf("expected owner to see local_import_supported=true, got %+v", ownerView.LocalImportSupported)
	}
	if len(ownerView.Models) != 1 || ownerView.Models[0].Model.LocalImport == nil {
		t.Fatalf("expected owner to see LocalImport metadata")
	}
	ownerLI := ownerView.Models[0].Model.LocalImport
	if ownerLI.PrimaryPath == nil || *ownerLI.PrimaryPath != "/Users/owner/.ollama/models/blobs/sha256-secret" {
		t.Fatalf("expected owner to see PrimaryPath, got %+v", ownerLI.PrimaryPath)
	}
	if ownerLI.MmprojPath == nil || *ownerLI.MmprojPath != "/Users/owner/.ollama/models/blobs/sha256-mmproj" {
		t.Fatalf("expected owner to see MmprojPath, got %+v", ownerLI.MmprojPath)
	}

	// Non-owner MUST NOT see PrimaryPath, MmprojPath, or local_import_supported=true.
	memberView, err := localModelsView(record, "actor_member", now)
	if err != nil {
		t.Fatal(err)
	}
	if memberView.LocalImportSupported == nil || *memberView.LocalImportSupported {
		t.Fatalf("expected non-owner to see local_import_supported=false, got %+v", memberView.LocalImportSupported)
	}
	memberLI := memberView.Models[0].Model.LocalImport
	if memberLI == nil {
		t.Fatalf("expected non-owner to keep non-sensitive LocalImport label")
	}
	if memberLI.PrimaryPath != nil || memberLI.MmprojPath != nil {
		t.Fatalf("non-owner leaked host paths: primary=%v mmproj=%v", memberLI.PrimaryPath, memberLI.MmprojPath)
	}
	if memberLI.SourceLabel != "Ollama" {
		t.Fatalf("expected SourceLabel preserved for non-owner, got %q", memberLI.SourceLabel)
	}
	if memberErr := memberView.Models[0].Model.Error; memberErr == nil || memberErr.Path != nil || memberErr.Detail != nil {
		t.Fatalf("non-owner leaked model error path/detail: %+v", memberErr)
	}
	if ownerErr := ownerView.Models[0].Model.Error; ownerErr == nil || ownerErr.Detail == nil {
		t.Fatalf("expected owner to retain model error detail: %+v", ownerErr)
	}
}

func TestLocalImportHandlersEnforceOwnerAndMapErrors(t *testing.T) {
	gin.SetMode(gin.TestMode)
	now := time.Now().UTC()
	seen := now.Add(-5 * time.Second)
	reader := &fakeLocalModelRuntimeReader{
		computer: agentruntimestate.LocalComputer{
			ComputerID:  "computer_1",
			DisplayName: "Studio",
			Status:      "online",
			LastSeenAt:  &seen,
			Owner:       agentruntimestate.LocalComputerOwner{TenantID: "tenant_1", OwnerActorID: "actor_owner"},
		},
	}
	mgr := &fakeLocalImportComputerManager{
		importResp: nodeservicesinternal.LocalModelImportResponse{
			ModelId:        "local-llama-3-8b:Q4_K_M",
			AlreadyExisted: false,
		},
	}
	application := &App{
		localModelRuntimeReader: reader,
		localComputers:          mgr,
	}

	invoke := func(viewerActorID, body string, handler gin.HandlerFunc) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v0/tenants/tenant_1/local-computers/computer_1/local-models/local-import/import", bytes.NewBufferString(body))
		c.Request.Header.Set("Content-Type", "application/json")
		c.Params = gin.Params{
			{Key: "tenantId", Value: "tenant_1"},
			{Key: "computerId", Value: "computer_1"},
		}
		c.Set("request_id", "req-import-test")
		c.Set(principalKey, principal{
			Session: store.GetActiveSessionRow{
				HumanTenantID: "tenant_1",
				HumanActorID:  viewerActorID,
			},
		})
		handler(c)
		return rec
	}

	// Non-owner receives 403 LOCAL_MODEL_ACTION_FORBIDDEN.
	rec := invoke("actor_stranger", `{"primary_path":"/models/a.gguf"}`, application.importLocalComputerModel)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("non-owner status=%d want 403 body=%s", rec.Code, rec.Body.String())
	}

	// Owner succeeds with 200.
	rec = invoke("actor_owner", `{"primary_path":"/models/a.gguf"}`, application.importLocalComputerModel)
	if rec.Code != http.StatusOK {
		t.Fatalf("owner status=%d want 200 body=%s", rec.Code, rec.Body.String())
	}
	var okResp httpapi.LocalModelImportResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &okResp); err != nil || okResp.ModelId != "local-llama-3-8b:Q4_K_M" {
		t.Fatalf("unexpected import response: %s (%v)", rec.Body.String(), err)
	}

	// Structured 422 DATALESS_CLOUD_FILE propagates cleanly.
	mgr.importErr = &roomagent.LocalModelImportError{
		Status:  http.StatusUnprocessableEntity,
		Code:    "DATALESS_CLOUD_FILE",
		Message: "File is an iCloud placeholder",
	}
	rec = invoke("actor_owner", `{"primary_path":"/icloud/a.gguf"}`, application.importLocalComputerModel)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("cloud error status=%d want 422 body=%s", rec.Code, rec.Body.String())
	}
	var errResp httpapi.LocalModelImportErrorResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &errResp); err != nil || errResp.Error.Code != httpapi.LocalModelImportErrorDatalessCloudFile {
		t.Fatalf("unexpected error response: %s (%v)", rec.Body.String(), err)
	}

	// Oversized display_name (>120 chars) and oversized discover sources are rejected with 400.
	mgr.importErr = nil
	rec = invoke("actor_owner", `{"primary_path":"/models/a.gguf","display_name":"`+strings.Repeat("x", 121)+`"}`, application.importLocalComputerModel)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("long display_name status=%d want 400 body=%s", rec.Code, rec.Body.String())
	}
	rec = invoke("actor_owner", `{"mode":"auto","sources":["`+strings.Repeat("s", 65)+`"]}`, application.discoverLocalComputerImportModels)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("long discover source status=%d want 400 body=%s", rec.Code, rec.Body.String())
	}

	// Upstream 400 and 403 from Agent Service map cleanly instead of falling back to 503.
	mgr.importErr = &roomagent.LocalModelImportError{
		Status:  http.StatusBadRequest,
		Code:    "INVALID_REQUEST",
		Message: "display_name is invalid",
	}
	rec = invoke("actor_owner", `{"primary_path":"/models/a.gguf"}`, application.importLocalComputerModel)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("upstream 400 status=%d want 400 body=%s", rec.Code, rec.Body.String())
	}
	mgr.importErr = &roomagent.LocalModelImportError{
		Status:  http.StatusForbidden,
		Code:    "LOCAL_MODEL_ACTION_FORBIDDEN",
		Message: "Only owner allowed",
	}
	rec = invoke("actor_owner", `{"primary_path":"/models/a.gguf"}`, application.importLocalComputerModel)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("upstream 403 status=%d want 403 body=%s", rec.Code, rec.Body.String())
	}
}

func TestValidLocalModelLocalImportRejectsInvalidMetadata(t *testing.T) {
	badReason := teamhubinternal.LocalModelLocalImportMissingReason("bogus_reason")
	bad := teamhubinternal.LocalModelLocalImport{
		SourceTool:    "ollama",
		SourceLabel:   "Ollama",
		ReferenceMode: teamhubinternal.LocalModelLocalImportReferenceExternalReadonly,
		ShardCount:    1,
		MissingReason: &badReason,
	}
	if validLocalModelLocalImport(bad) {
		t.Fatal("expected unknown missing_reason to fail validLocalModelLocalImport")
	}
	valid := teamhubinternal.LocalModelLocalImport{
		SourceTool:    "ollama",
		SourceLabel:   "Ollama",
		ReferenceMode: teamhubinternal.LocalModelLocalImportReferenceExternalReadonly,
		ShardCount:    1,
	}
	if !validLocalModelLocalImport(valid) {
		t.Fatal("expected valid LocalModelLocalImport to pass")
	}
}
