package localmodels

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/provider/redact"
	wire "github.com/simplexai-labs/linger/contracts-go/runnergateway"
)

const (
	localImportDiscoverSchema = "localmodels.library-local-discover/v1"
	localImportSchema         = "localmodels.library-local-import/v1"
	localRelinkSchema         = "localmodels.library-local-relink/v1"
	localRootsSchema          = "localmodels.library-local-roots/v1"

	maxLocalImportStdinBytes       = 256 << 10
	maxLocalImportStdoutBytes      = 4 << 20
	maxLocalImportPathRunes        = 4096
	maxLocalImportDisplayNameRunes = 120
	maxLocalImportPaths            = 32
	maxLocalImportSources          = 16
	maxLocalImportDepth            = 10
	maxPiModelRunes                = 200
)

var localImportSplitSuffixRe = regexp.MustCompile(`(?i)-\d{5}-of-\d{5}$`)

var (
	localImportAllowedErrorCodes = []string{
		"LOCAL_PATH_INVALID",
		"LOCAL_PATH_FORBIDDEN",
		"LOCAL_PATH_NOT_FOUND",
		"DATALESS_CLOUD_FILE",
		"NOT_A_GGUF_FILE",
		"SHARDS_INCOMPLETE",
		"LOCAL_IMPORT_UNSUPPORTED",
		"LOCAL_IMPORT_TIMEOUT",
		"MODEL_UNKNOWN",
		"INVALID_STATE",
		"JOB_RUNNING",
		"CANCELLED",
	}
	localImportDiscoverModes = []string{"auto", "directory", "file"}
	localImportMemoryStatus  = []string{"comfortable", "tight", "exceeds", "unknown"}
	localImportMemoryBasis   = []string{"gguf_header", "rough_1.2x_plus_0.8gb"}
	localImportUnimportable  = []string{
		"incomplete_shards",
		"extensionless_split_unsupported",
		"lora_adapter",
		"mmproj_only",
		"invalid_gguf",
		"cloud_placeholder",
		"permission_denied",
	}
	localImportMissingReasons = []string{
		"not_found",
		"size_changed",
		"invalid_gguf",
		"fingerprint_changed",
		"cloud_placeholder",
	}
)

// LocalImportError reports a structured refusal or failure from
// `localmodels library local {discover,import,relink,roots}`.
type LocalImportError struct {
	Code      string
	Message   string
	Retryable bool
}

// Error returns a concise summary of the local-import failure.
func (e *LocalImportError) Error() string {
	if e == nil {
		return ""
	}
	if e.Message != "" {
		return e.Code + ": " + e.Message
	}
	return e.Code
}

// LocalImportDiscoverRequest configures a read-only local GGUF discovery scan.
type LocalImportDiscoverRequest struct {
	Mode              string
	Path              string
	Paths             []string
	IncludeTier1      *bool
	IncludeSavedRoots *bool
	Sources           []string
	MaxDepth          *uint64
}

// LocalImportRegisterRequest configures a zero-copy external GGUF registration.
type LocalImportRegisterRequest struct {
	PrimaryPath string
	MmprojPath  string
	DisplayName string
	SourceTool  string
	SourceLabel string
}

// LocalImportRelinkRequest rebinds an existing imported model to new external files.
type LocalImportRelinkRequest struct {
	ModelID     string
	PrimaryPath string
	MmprojPath  string
	ClearMmproj bool
}

// SupportsLocalImport reports whether the installed localmodels Kit ships the
// `library local {discover,import,relink,roots}` CLI module.
func (t *Tool) SupportsLocalImport() bool {
	return t != nil && t.installed() && t.hasModule("library_local_cli.py")
}

func populateLocalImportCapability(snapshot *wire.LocalModelsSnapshot, tool *Tool) {
	if snapshot == nil {
		return
	}
	supported := tool.SupportsLocalImport()
	snapshot.LocalImportSupported = &supported
}

func hasControlBytes(value string) bool {
	for _, r := range value {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}

func validateLocalImportPath(raw string, field string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", &LocalImportError{Code: "LOCAL_PATH_INVALID", Message: field + " is required"}
	}
	if utf8.RuneCountInString(trimmed) > maxLocalImportPathRunes || hasControlBytes(trimmed) {
		return "", &LocalImportError{Code: "LOCAL_PATH_INVALID", Message: field + " is invalid"}
	}
	return trimmed, nil
}

func validateOptionalLocalImportPath(raw string, field string) (string, error) {
	if strings.TrimSpace(raw) == "" {
		return "", nil
	}
	return validateLocalImportPath(raw, field)
}

func sanitizeLocalImportErrorMessage(message string, fallback string) string {
	cleaned := clip(strings.TrimSpace(redact.Text(message)), 2000)
	if cleaned == "" {
		return fallback
	}
	return cleaned
}

type rawLocalCLIErrorEnvelope struct {
	Schema string `json:"schema"`
	OK     bool   `json:"ok"`
	Error  *struct {
		Code      string `json:"code"`
		Message   string `json:"message"`
		Retryable bool   `json:"retryable"`
	} `json:"error"`
}

func decodeLocalImportCLIError(stdout, stderr []byte, exitCode int, subcommand string) *LocalImportError {
	if trimmed := bytes.TrimSpace(stdout); len(trimmed) > 0 {
		var env rawLocalCLIErrorEnvelope
		if json.Unmarshal(trimmed, &env) == nil && !env.OK && env.Error != nil {
			code := strings.TrimSpace(env.Error.Code)
			if !slices.Contains(localImportAllowedErrorCodes, code) {
				code = "LOCAL_IMPORT_FAILED"
			}
			return &LocalImportError{
				Code:      code,
				Message:   sanitizeLocalImportErrorMessage(env.Error.Message, "Local model "+subcommand+" failed."),
				Retryable: env.Error.Retryable,
			}
		}
	}
	fallback := fmt.Sprintf("Local model %s failed (exit %d).", subcommand, exitCode)
	if msg := strings.TrimSpace(string(stderr)); msg != "" {
		return &LocalImportError{
			Code:      "LOCAL_IMPORT_FAILED",
			Message:   sanitizeLocalImportErrorMessage(msg, fallback),
			Retryable: false,
		}
	}
	return &LocalImportError{Code: "LOCAL_IMPORT_FAILED", Message: fallback, Retryable: false}
}

func (l *Library) runLocalImportCLI(
	ctx context.Context,
	subcommand string,
	payload map[string]any,
	includeCachedFacts bool,
) ([]byte, error) {
	if l == nil {
		return nil, &LocalImportError{Code: "LOCAL_IMPORT_UNSUPPORTED", Message: "Local model library is unavailable."}
	}
	if l.isStoppingOrClosed() {
		return nil, &LocalImportError{Code: "CANCELLED", Message: "Local model supervision is stopping.", Retryable: true}
	}
	tool := l.currentTool()
	if tool == nil || !tool.installed() {
		return nil, &LocalImportError{Code: "LOCAL_IMPORT_UNSUPPORTED", Message: "The localmodels Kit is not installed on this Computer."}
	}
	if !tool.SupportsLocalImport() {
		return nil, &LocalImportError{Code: "LOCAL_IMPORT_UNSUPPORTED", Message: "Update the localmodels Kit on this Computer to import local GGUF models."}
	}
	stdin, err := json.Marshal(payload)
	if err != nil {
		return nil, &LocalImportError{Code: "LOCAL_PATH_INVALID", Message: "Could not encode local import request."}
	}
	if len(stdin) > maxLocalImportStdinBytes {
		return nil, &LocalImportError{Code: "LOCAL_PATH_INVALID", Message: "Local import request exceeds maximum size."}
	}
	args := []string{
		"-P", "-s", "-m", "localmodels",
		"library", "local", subcommand,
		"--config-stdin",
		"--base-dir", tool.BaseDirectory,
	}
	if includeCachedFacts {
		args = append(args, "--cached-facts")
	}
	args = append(args, "--json")

	stdout, stderr, exitCode, runErr := tool.runBuffered(
		ctx,
		l.environment,
		l.jobDirectory,
		"local-import-"+subcommand,
		maxLocalImportStdoutBytes,
		args,
		stdin,
	)
	if runErr != nil {
		if errors.Is(runErr, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return nil, &LocalImportError{Code: "LOCAL_IMPORT_TIMEOUT", Message: "Local model " + subcommand + " timed out.", Retryable: true}
		}
		if errors.Is(runErr, context.Canceled) || ctx.Err() != nil {
			return nil, &LocalImportError{Code: "CANCELLED", Message: "Local model " + subcommand + " was cancelled.", Retryable: true}
		}
		return nil, &LocalImportError{
			Code:      "LOCAL_IMPORT_FAILED",
			Message:   sanitizeLocalImportErrorMessage(runErr.Error(), "Could not run localmodels "+subcommand+"."),
			Retryable: false,
		}
	}
	if exitCode != 0 {
		return nil, decodeLocalImportCLIError(stdout, stderr, exitCode, subcommand)
	}
	return stdout, nil
}

// DiscoverLocalModels runs a read-only local GGUF discovery scan across Tier 1
// tool folders, saved custom roots, or explicit directories/files.
func (l *Library) DiscoverLocalModels(ctx context.Context, req LocalImportDiscoverRequest) (wire.LocalModelImportDiscoverResult, error) {
	payload := map[string]any{}
	if mode := strings.TrimSpace(req.Mode); mode != "" {
		if !slices.Contains(localImportDiscoverModes, mode) {
			return wire.LocalModelImportDiscoverResult{}, &LocalImportError{Code: "LOCAL_PATH_INVALID", Message: "Invalid discovery mode."}
		}
		payload["mode"] = mode
	}
	if path, err := validateOptionalLocalImportPath(req.Path, "path"); err != nil {
		return wire.LocalModelImportDiscoverResult{}, err
	} else if path != "" {
		payload["path"] = path
	}
	if len(req.Paths) > maxLocalImportPaths {
		return wire.LocalModelImportDiscoverResult{}, &LocalImportError{Code: "LOCAL_PATH_INVALID", Message: "Too many discovery paths."}
	}
	if len(req.Paths) > 0 {
		paths := make([]string, 0, len(req.Paths))
		for _, item := range req.Paths {
			cleaned, err := validateLocalImportPath(item, "paths")
			if err != nil {
				return wire.LocalModelImportDiscoverResult{}, err
			}
			paths = append(paths, cleaned)
		}
		payload["paths"] = paths
	}
	if req.IncludeTier1 != nil {
		payload["include_tier1"] = *req.IncludeTier1
	}
	if req.IncludeSavedRoots != nil {
		payload["include_saved_roots"] = *req.IncludeSavedRoots
	}
	if len(req.Sources) > maxLocalImportSources {
		return wire.LocalModelImportDiscoverResult{}, &LocalImportError{Code: "LOCAL_PATH_INVALID", Message: "Too many discovery sources."}
	}
	if len(req.Sources) > 0 {
		sources := make([]string, 0, len(req.Sources))
		for _, src := range req.Sources {
			trimmed := strings.TrimSpace(src)
			if trimmed == "" || utf8.RuneCountInString(trimmed) > 64 || hasControlBytes(trimmed) {
				return wire.LocalModelImportDiscoverResult{}, &LocalImportError{Code: "LOCAL_PATH_INVALID", Message: "Invalid discovery source filter."}
			}
			sources = append(sources, trimmed)
		}
		payload["sources"] = sources
	}
	if req.MaxDepth != nil {
		if *req.MaxDepth < 1 || *req.MaxDepth > maxLocalImportDepth {
			return wire.LocalModelImportDiscoverResult{}, &LocalImportError{Code: "LOCAL_PATH_INVALID", Message: "max_depth must be between 1 and 10."}
		}
		payload["max_depth"] = *req.MaxDepth
	}

	stdout, err := l.runLocalImportCLI(ctx, "discover", payload, true)
	if err != nil {
		return wire.LocalModelImportDiscoverResult{}, err
	}
	res, err := decodeDiscoverResult(stdout)
	if err != nil {
		return wire.LocalModelImportDiscoverResult{}, err
	}
	return res, nil
}

// ImportLocalModel registers an external local GGUF model zero-copy in
// Standby-First idle state and refreshes the library snapshot so the new row
// appears in My Models and Pi immediately.
func (l *Library) ImportLocalModel(ctx context.Context, req LocalImportRegisterRequest) (wire.LocalModelImportResult, error) {
	primaryPath, err := validateLocalImportPath(req.PrimaryPath, "primary_path")
	if err != nil {
		return wire.LocalModelImportResult{}, err
	}
	mmprojPath, err := validateOptionalLocalImportPath(req.MmprojPath, "mmproj_path")
	if err != nil {
		return wire.LocalModelImportResult{}, err
	}
	payload := map[string]any{
		"primary_path": primaryPath,
	}
	if mmprojPath != "" {
		payload["mmproj_path"] = mmprojPath
	}
	requestedName := strings.TrimSpace(req.DisplayName)
	if requestedName != "" {
		if utf8.RuneCountInString(requestedName) > maxLocalImportDisplayNameRunes || hasControlBytes(requestedName) {
			return wire.LocalModelImportResult{}, &LocalImportError{Code: "LOCAL_PATH_INVALID", Message: "display_name is invalid."}
		}
	}
	if safeName := safeImportDisplayName(primaryPath, requestedName); safeName != "" {
		payload["display_name"] = safeName
	}
	if tool := strings.TrimSpace(req.SourceTool); tool != "" {
		if utf8.RuneCountInString(tool) > 64 || hasControlBytes(tool) {
			return wire.LocalModelImportResult{}, &LocalImportError{Code: "LOCAL_PATH_INVALID", Message: "source_tool is invalid."}
		}
		payload["source_tool"] = tool
	}
	if label := strings.TrimSpace(req.SourceLabel); label != "" {
		if utf8.RuneCountInString(label) > 120 || hasControlBytes(label) {
			return wire.LocalModelImportResult{}, &LocalImportError{Code: "LOCAL_PATH_INVALID", Message: "source_label is invalid."}
		}
		payload["source_label"] = label
	}

	l.localImportMu.Lock()
	stdout, err := l.runLocalImportCLI(ctx, "import", payload, true)
	l.localImportMu.Unlock()
	if err != nil {
		return wire.LocalModelImportResult{}, err
	}

	var doc struct {
		Schema         string `json:"schema"`
		OK             bool   `json:"ok"`
		ModelID        string `json:"model_id"`
		AlreadyExisted bool   `json:"already_existed"`
	}
	if json.Unmarshal(bytes.TrimSpace(stdout), &doc) != nil || doc.Schema != localImportSchema || !doc.OK || !ValidModelID(doc.ModelID) {
		return wire.LocalModelImportResult{}, &LocalImportError{Code: "LOCAL_IMPORT_FAILED", Message: "localmodels returned an invalid import response."}
	}
	l.Refresh(ctx)
	return wire.LocalModelImportResult{
		ModelID:        doc.ModelID,
		AlreadyExisted: doc.AlreadyExisted,
	}, nil
}

// RelinkLocalModel atomically rebinds an existing locally imported model to
// moved or repaired external weight files while keeping its model_id and Agent
// bindings intact, then refreshes the library snapshot.
func (l *Library) RelinkLocalModel(ctx context.Context, req LocalImportRelinkRequest) (wire.LocalModelRelinkResult, error) {
	modelID := strings.TrimSpace(req.ModelID)
	if !ValidModelID(modelID) {
		return wire.LocalModelRelinkResult{}, &LocalImportError{Code: "MODEL_UNKNOWN", Message: "model_id is invalid."}
	}
	primaryPath, err := validateLocalImportPath(req.PrimaryPath, "primary_path")
	if err != nil {
		return wire.LocalModelRelinkResult{}, err
	}
	mmprojPath, err := validateOptionalLocalImportPath(req.MmprojPath, "mmproj_path")
	if err != nil {
		return wire.LocalModelRelinkResult{}, err
	}
	payload := map[string]any{
		"model_id":     modelID,
		"primary_path": primaryPath,
	}
	if req.ClearMmproj {
		payload["clear_mmproj"] = true
	} else if mmprojPath != "" {
		payload["mmproj_path"] = mmprojPath
	}

	l.localImportMu.Lock()
	stdout, err := l.runLocalImportCLI(ctx, "relink", payload, true)
	l.localImportMu.Unlock()
	if err != nil {
		return wire.LocalModelRelinkResult{}, err
	}

	var doc struct {
		Schema  string `json:"schema"`
		OK      bool   `json:"ok"`
		ModelID string `json:"model_id"`
	}
	if json.Unmarshal(bytes.TrimSpace(stdout), &doc) != nil || doc.Schema != localRelinkSchema || !doc.OK || !ValidModelID(doc.ModelID) {
		return wire.LocalModelRelinkResult{}, &LocalImportError{Code: "LOCAL_IMPORT_FAILED", Message: "localmodels returned an invalid relink response."}
	}
	l.Refresh(ctx)
	return wire.LocalModelRelinkResult{ModelID: doc.ModelID}, nil
}

// ManageLocalScanRoots lists, adds, or removes persistent custom local-model
// scan directories on this Computer.
func (l *Library) ManageLocalScanRoots(ctx context.Context, op string, rawPath string) (wire.LocalModelScanRootsResult, error) {
	cleanOp := strings.ToLower(strings.TrimSpace(op))
	if cleanOp != "list" && cleanOp != "add" && cleanOp != "remove" {
		return wire.LocalModelScanRootsResult{}, &LocalImportError{Code: "LOCAL_PATH_INVALID", Message: "Unsupported roots operation."}
	}
	payload := map[string]any{"op": cleanOp}
	if cleanOp == "add" || cleanOp == "remove" {
		cleaned, err := validateLocalImportPath(rawPath, "path")
		if err != nil {
			return wire.LocalModelScanRootsResult{}, err
		}
		payload["path"] = cleaned
	}

	if cleanOp != "list" {
		l.localImportMu.Lock()
		defer l.localImportMu.Unlock()
	}
	stdout, err := l.runLocalImportCLI(ctx, "roots", payload, false)
	if err != nil {
		return wire.LocalModelScanRootsResult{}, err
	}
	return decodeScanRootsResult(stdout)
}

func decodeDiscoverResult(stdout []byte) (wire.LocalModelImportDiscoverResult, error) {
	var raw struct {
		Schema           string `json:"schema"`
		OK               bool   `json:"ok"`
		Mode             string `json:"mode"`
		ScannedAt        string `json:"scanned_at"`
		Truncated        bool   `json:"truncated"`
		TruncationReason string `json:"truncation_reason"`
		Host             struct {
			Platform             string  `json:"platform"`
			Arch                 string  `json:"arch"`
			TargetPool           string  `json:"target_pool"`
			PoolTotalBytes       float64 `json:"pool_total_bytes"`
			PoolSoftBudgetBytes  float64 `json:"pool_soft_budget_bytes"`
			PoolHardCeilingBytes float64 `json:"pool_hard_ceiling_bytes"`
			GpuSupported         bool    `json:"gpu_supported"`
		} `json:"host"`
		Sources []struct {
			Kind           string   `json:"kind"`
			Label          string   `json:"label"`
			Roots          []string `json:"roots"`
			Found          bool     `json:"found"`
			CandidateCount float64  `json:"candidate_count"`
		} `json:"sources"`
		Candidates []struct {
			CandidateID    string   `json:"candidate_id"`
			SourceKind     string   `json:"source_kind"`
			SourceLabel    string   `json:"source_label"`
			DisplayName    string   `json:"display_name"`
			SuggestedID    string   `json:"suggested_model_id"`
			PrimaryPath    string   `json:"primary_path"`
			CanonicalPath  string   `json:"canonical_path"`
			AlternatePaths []string `json:"alternate_paths"`
			Files          []struct {
				Path      string  `json:"path"`
				SizeBytes float64 `json:"size_bytes"`
				Role      string  `json:"role"`
			} `json:"files"`
			Sharded          bool     `json:"sharded"`
			ShardCount       float64  `json:"shard_count"`
			MissingShards    []string `json:"missing_shards"`
			MmprojPath       string   `json:"mmproj_path"`
			MmprojBytes      float64  `json:"mmproj_bytes"`
			MmprojCandidates []struct {
				Path        string  `json:"path"`
				SizeBytes   float64 `json:"size_bytes"`
				Recommended bool    `json:"recommended"`
			} `json:"mmproj_candidates"`
			WeightsBytes float64 `json:"weights_bytes"`
			Quant        string  `json:"quant"`
			GgufMeta     *struct {
				Architecture    string   `json:"architecture"`
				NCtxTrain       float64  `json:"n_ctx_train"`
				NLayer          float64  `json:"n_layer"`
				Moe             bool     `json:"moe"`
				HasChatTemplate *bool    `json:"has_chat_template"`
				FileType        *float64 `json:"file_type"`
			} `json:"gguf_meta"`
			EstimatedMemoryBytes float64 `json:"estimated_memory_bytes"`
			MemoryEstimateBasis  string  `json:"memory_estimate_basis"`
			MemoryStatus         string  `json:"memory_status"`
			Importable           bool    `json:"importable"`
			UnimportableReason   string  `json:"unimportable_reason"`
			AlreadyManaged       bool    `json:"already_managed"`
			ManagedModelID       string  `json:"managed_model_id"`
		} `json:"candidates"`
		Warnings []struct {
			Code   string `json:"code"`
			Path   string `json:"path"`
			Detail string `json:"detail"`
		} `json:"warnings"`
	}
	if json.Unmarshal(bytes.TrimSpace(stdout), &raw) != nil || raw.Schema != localImportDiscoverSchema || !raw.OK {
		return wire.LocalModelImportDiscoverResult{}, &LocalImportError{Code: "LOCAL_IMPORT_FAILED", Message: "localmodels returned an invalid discovery response."}
	}
	mode := strings.TrimSpace(raw.Mode)
	if !slices.Contains(localImportDiscoverModes, mode) {
		mode = "auto"
	}
	scannedAt := clip(strings.TrimSpace(raw.ScannedAt), 64)
	if scannedAt == "" {
		scannedAt = "1970-01-01T00:00:00Z"
	}
	plat := clip(strings.TrimSpace(raw.Host.Platform), 32)
	if plat == "" {
		plat = "unknown"
	}
	arch := clip(strings.TrimSpace(raw.Host.Arch), 32)
	if arch == "" {
		arch = "x86_64"
	}
	sources := make([]wire.LocalModelDiscoverSource, 0, min(len(raw.Sources), 32))
	for _, src := range raw.Sources {
		if len(sources) >= 32 {
			break
		}
		kind := clip(strings.TrimSpace(src.Kind), 64)
		label := clip(strings.TrimSpace(src.Label), 120)
		if kind == "" || label == "" {
			continue
		}
		roots := make([]string, 0, min(len(src.Roots), 32))
		for _, r := range src.Roots {
			if len(roots) >= 32 {
				break
			}
			if trimmed := clip(strings.TrimSpace(r), maxLocalImportPathRunes); trimmed != "" {
				roots = append(roots, trimmed)
			}
		}
		sources = append(sources, wire.LocalModelDiscoverSource{
			Kind:           kind,
			Label:          label,
			Roots:          roots,
			Found:          src.Found,
			CandidateCount: bytesValue(src.CandidateCount),
		})
	}
	candidates := make([]wire.LocalModelDiscoverCandidate, 0, min(len(raw.Candidates), 512))
	for _, cand := range raw.Candidates {
		if len(candidates) >= 512 {
			break
		}
		cid := clip(strings.TrimSpace(cand.CandidateID), 64)
		primary := clip(strings.TrimSpace(cand.PrimaryPath), maxLocalImportPathRunes)
		if cid == "" || primary == "" {
			continue
		}
		canonical := clip(strings.TrimSpace(cand.CanonicalPath), maxLocalImportPathRunes)
		if canonical == "" {
			canonical = primary
		}
		sourceKind := clip(strings.TrimSpace(cand.SourceKind), 64)
		if sourceKind == "" {
			sourceKind = "single_file"
		}
		sourceLabel := clip(strings.TrimSpace(cand.SourceLabel), 120)
		if sourceLabel == "" {
			sourceLabel = sourceKind
		}
		displayName := clip(strings.TrimSpace(cand.DisplayName), maxLocalImportDisplayNameRunes)
		if displayName == "" {
			displayName = cid
		}
		suggestedID := clip(strings.TrimSpace(cand.SuggestedID), 160)
		if suggestedID == "" {
			suggestedID = cid
		}
		quant := clip(strings.TrimSpace(cand.Quant), 64)
		if quant == "" {
			quant = "GGUF"
		}
		altPaths := make([]string, 0, min(len(cand.AlternatePaths), 64))
		for _, p := range cand.AlternatePaths {
			if len(altPaths) >= 64 {
				break
			}
			if trimmed := clip(strings.TrimSpace(p), maxLocalImportPathRunes); trimmed != "" {
				altPaths = append(altPaths, trimmed)
			}
		}
		files := make([]wire.LocalModelDiscoverFile, 0, min(len(cand.Files), 256))
		for _, f := range cand.Files {
			if len(files) >= 256 {
				break
			}
			fp := clip(strings.TrimSpace(f.Path), maxLocalImportPathRunes)
			if fp == "" {
				continue
			}
			role := strings.TrimSpace(f.Role)
			if role != "weights" && role != "mmproj" {
				role = "weights"
			}
			files = append(files, wire.LocalModelDiscoverFile{
				Path:      fp,
				SizeBytes: bytesValue(f.SizeBytes),
				Role:      role,
			})
		}
		missingShards := make([]string, 0, min(len(cand.MissingShards), 64))
		for _, ms := range cand.MissingShards {
			if len(missingShards) >= 64 {
				break
			}
			if trimmed := clip(strings.TrimSpace(ms), maxLocalImportPathRunes); trimmed != "" {
				missingShards = append(missingShards, trimmed)
			}
		}
		mmCandidates := make([]wire.LocalModelDiscoverMmprojCandidate, 0, min(len(cand.MmprojCandidates), 32))
		for _, mc := range cand.MmprojCandidates {
			if len(mmCandidates) >= 32 {
				break
			}
			mp := clip(strings.TrimSpace(mc.Path), maxLocalImportPathRunes)
			if mp == "" {
				continue
			}
			mmCandidates = append(mmCandidates, wire.LocalModelDiscoverMmprojCandidate{
				Path:        mp,
				SizeBytes:   bytesValue(mc.SizeBytes),
				Recommended: mc.Recommended,
			})
		}
		shardCount := bytesValue(cand.ShardCount)
		if shardCount < 1 {
			shardCount = 1
		} else if shardCount > 1000 {
			shardCount = 1000
		}
		basis := strings.TrimSpace(cand.MemoryEstimateBasis)
		if !slices.Contains(localImportMemoryBasis, basis) {
			basis = "rough_1.2x_plus_0.8gb"
		}
		memStatus := strings.TrimSpace(cand.MemoryStatus)
		if !slices.Contains(localImportMemoryStatus, memStatus) {
			memStatus = "unknown"
		}
		reason := strings.TrimSpace(cand.UnimportableReason)
		if reason != "" && !slices.Contains(localImportUnimportable, reason) {
			reason = "invalid_gguf"
		}
		managedID := strings.TrimSpace(cand.ManagedModelID)
		if managedID != "" && !ValidModelID(managedID) {
			managedID = ""
		}
		var ggufMeta *wire.LocalModelDiscoverGgufMeta
		if cand.GgufMeta != nil {
			ggufMeta = &wire.LocalModelDiscoverGgufMeta{
				Architecture:    clip(strings.TrimSpace(cand.GgufMeta.Architecture), 120),
				NCtxTrain:       bytesValue(cand.GgufMeta.NCtxTrain),
				NLayer:          bytesValue(cand.GgufMeta.NLayer),
				Moe:             cand.GgufMeta.Moe,
				HasChatTemplate: cand.GgufMeta.HasChatTemplate,
				FileType:        signedCounter(cand.GgufMeta.FileType),
			}
		}
		candidates = append(candidates, wire.LocalModelDiscoverCandidate{
			CandidateID:          cid,
			SourceKind:           sourceKind,
			SourceLabel:          sourceLabel,
			DisplayName:          displayName,
			SuggestedModelID:     suggestedID,
			PrimaryPath:          primary,
			CanonicalPath:        canonical,
			AlternatePaths:       altPaths,
			Files:                files,
			Sharded:              cand.Sharded,
			ShardCount:           shardCount,
			MissingShards:        missingShards,
			MmprojPath:           clip(strings.TrimSpace(cand.MmprojPath), maxLocalImportPathRunes),
			MmprojBytes:          bytesValue(cand.MmprojBytes),
			MmprojCandidates:     mmCandidates,
			WeightsBytes:         bytesValue(cand.WeightsBytes),
			Quant:                quant,
			GgufMeta:             ggufMeta,
			EstimatedMemoryBytes: bytesValue(cand.EstimatedMemoryBytes),
			MemoryEstimateBasis:  basis,
			MemoryStatus:         memStatus,
			Importable:           cand.Importable,
			UnimportableReason:   reason,
			AlreadyManaged:       cand.AlreadyManaged,
			ManagedModelID:       managedID,
		})
	}
	warnings := make([]wire.LocalModelDiscoverWarning, 0, min(len(raw.Warnings), 128))
	for _, w := range raw.Warnings {
		if len(warnings) >= 128 {
			break
		}
		code := clip(strings.TrimSpace(w.Code), 64)
		if code == "" {
			continue
		}
		warnings = append(warnings, wire.LocalModelDiscoverWarning{
			Code:   code,
			Path:   clip(strings.TrimSpace(w.Path), maxLocalImportPathRunes),
			Detail: clip(strings.TrimSpace(redact.Text(w.Detail)), 1000),
		})
	}
	return wire.LocalModelImportDiscoverResult{
		Mode:             mode,
		ScannedAt:        scannedAt,
		Truncated:        raw.Truncated,
		TruncationReason: clip(strings.TrimSpace(raw.TruncationReason), 200),
		Host: wire.LocalModelDiscoverHost{
			Platform:             plat,
			Arch:                 arch,
			TargetPool:           clip(strings.TrimSpace(raw.Host.TargetPool), 64),
			PoolTotalBytes:       bytesValue(raw.Host.PoolTotalBytes),
			PoolSoftBudgetBytes:  bytesValue(raw.Host.PoolSoftBudgetBytes),
			PoolHardCeilingBytes: bytesValue(raw.Host.PoolHardCeilingBytes),
			GpuSupported:         raw.Host.GpuSupported,
		},
		Sources:    sources,
		Candidates: candidates,
		Warnings:   warnings,
	}, nil
}

func decodeScanRootsResult(stdout []byte) (wire.LocalModelScanRootsResult, error) {
	var raw struct {
		Schema         string  `json:"schema"`
		OK             bool    `json:"ok"`
		MaxRoots       float64 `json:"max_roots"`
		AlreadyPresent *bool   `json:"already_present"`
		WasRemoved     *bool   `json:"was_removed"`
		Added          *struct {
			Path         string `json:"path"`
			CanonicalKey string `json:"canonical_key"`
			AddedAt      string `json:"added_at"`
			Exists       bool   `json:"exists"`
		} `json:"added"`
		Roots []struct {
			Path         string `json:"path"`
			CanonicalKey string `json:"canonical_key"`
			AddedAt      string `json:"added_at"`
			Exists       bool   `json:"exists"`
		} `json:"roots"`
	}
	if json.Unmarshal(bytes.TrimSpace(stdout), &raw) != nil || raw.Schema != localRootsSchema || !raw.OK {
		return wire.LocalModelScanRootsResult{}, &LocalImportError{Code: "LOCAL_IMPORT_FAILED", Message: "localmodels returned an invalid scan roots response."}
	}
	maxRoots := bytesValue(raw.MaxRoots)
	if maxRoots < 1 {
		maxRoots = 16
	} else if maxRoots > 64 {
		maxRoots = 64
	}
	roots := make([]wire.LocalModelScanRootItem, 0, min(len(raw.Roots), 64))
	for _, r := range raw.Roots {
		if len(roots) >= 64 {
			break
		}
		p := clip(strings.TrimSpace(r.Path), maxLocalImportPathRunes)
		if p == "" {
			continue
		}
		key := clip(strings.TrimSpace(r.CanonicalKey), maxLocalImportPathRunes)
		if key == "" {
			key = p
		}
		roots = append(roots, wire.LocalModelScanRootItem{
			Path:         p,
			CanonicalKey: key,
			AddedAt:      clip(strings.TrimSpace(r.AddedAt), 64),
			Exists:       r.Exists,
		})
	}
	var added *wire.LocalModelScanRootItem
	if raw.Added != nil {
		if p := clip(strings.TrimSpace(raw.Added.Path), maxLocalImportPathRunes); p != "" {
			key := clip(strings.TrimSpace(raw.Added.CanonicalKey), maxLocalImportPathRunes)
			if key == "" {
				key = p
			}
			added = &wire.LocalModelScanRootItem{
				Path:         p,
				CanonicalKey: key,
				AddedAt:      clip(strings.TrimSpace(raw.Added.AddedAt), 64),
				Exists:       raw.Added.Exists,
			}
		}
	}
	return wire.LocalModelScanRootsResult{
		MaxRoots:       maxRoots,
		Roots:          roots,
		Added:          added,
		AlreadyPresent: raw.AlreadyPresent,
		WasRemoved:     raw.WasRemoved,
	}, nil
}

func sanitizeLocalImport(raw json.RawMessage, state string) *wire.LocalModelLocalImport {
	if state == "absent" || len(raw) == 0 {
		return nil
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	var parsed struct {
		SourceTool       string   `json:"source_tool"`
		SourceLabel      string   `json:"source_label"`
		ReferenceMode    string   `json:"reference_mode"`
		PrimaryPath      string   `json:"primary_path"`
		ShardCount       float64  `json:"shard_count"`
		MmprojPath       string   `json:"mmproj_path"`
		MmprojBytes      *float64 `json:"mmproj_bytes"`
		StandbyOnRestart *bool    `json:"standby_on_restart"`
		Missing          bool     `json:"missing"`
		MissingReason    string   `json:"missing_reason"`
		ImportedAt       string   `json:"imported_at"`
	}
	if json.Unmarshal(trimmed, &parsed) != nil {
		return nil
	}
	sourceTool := clip(strings.TrimSpace(parsed.SourceTool), 64)
	if sourceTool == "" {
		sourceTool = "single_file"
	}
	sourceLabel := clip(strings.TrimSpace(parsed.SourceLabel), 120)
	if sourceLabel == "" {
		sourceLabel = sourceTool
	}
	refMode := strings.TrimSpace(parsed.ReferenceMode)
	if refMode != "external_readonly" {
		refMode = "external_readonly"
	}
	shardCount := bytesValue(parsed.ShardCount)
	if shardCount < 1 {
		shardCount = 1
	} else if shardCount > 1000 {
		shardCount = 1000
	}
	standby := true
	if parsed.StandbyOnRestart != nil {
		standby = *parsed.StandbyOnRestart
	}
	missingReason := strings.TrimSpace(parsed.MissingReason)
	if !parsed.Missing || !slices.Contains(localImportMissingReasons, missingReason) {
		missingReason = ""
	}
	out := &wire.LocalModelLocalImport{
		SourceTool:       sourceTool,
		SourceLabel:      sourceLabel,
		ReferenceMode:    refMode,
		PrimaryPath:      clip(strings.TrimSpace(parsed.PrimaryPath), maxLocalImportPathRunes),
		ShardCount:       shardCount,
		MmprojPath:       clip(strings.TrimSpace(parsed.MmprojPath), maxLocalImportPathRunes),
		MmprojBytes:      counter(parsed.MmprojBytes),
		StandbyOnRestart: standby,
		Missing:          parsed.Missing,
		MissingReason:    missingReason,
		ImportedAt:       clip(strings.TrimSpace(parsed.ImportedAt), 64),
	}
	return out
}

// baseStemOfLocalImportPath extracts the filename stem used by localmodels'
// QuantVariant.model_id (basename minus .gguf and optional split shard suffix).
func baseStemOfLocalImportPath(rawPath string) string {
	trimmed := strings.TrimRight(strings.TrimSpace(rawPath), `/\`)
	if idx := strings.LastIndexAny(trimmed, `/\`); idx >= 0 {
		trimmed = trimmed[idx+1:]
	}
	if len(trimmed) >= 5 && strings.EqualFold(trimmed[len(trimmed)-5:], ".gguf") {
		trimmed = trimmed[:len(trimmed)-5]
	}
	trimmed = localImportSplitSuffixRe.ReplaceAllString(trimmed, "")
	return strings.TrimSpace(trimmed)
}

// safeImportDisplayName guarantees that the resulting localmodels direct-Pi
// selector (`localmodels-lib-<slug(model_id)>/<model_alias>`) stays within the
// wire-contract 200-char pi_model ceiling even for deep/long Hugging Face
// repo or GGUF filenames, without modifying normal short display names.
func safeImportDisplayName(primaryPath, requestedName string) string {
	const (
		piPrefixAndSlash = len("localmodels-lib-") + 1 // 17
		// Reserve room for "local-" (6), optional collision "-xxxxxx" (7),
		// ":" (1), and quant label (up to 20, e.g. GSQ-RCO-IQ3_S / UD-Q4_K_XL).
		modelIDOverhead = 34
		maxNormalBudget = 72
	)
	stem := baseStemOfLocalImportPath(primaryPath)
	isSha256 := strings.HasPrefix(strings.ToLower(stem), "sha256-")

	var budget int
	if isSha256 {
		// Ollama sha256 blobs use catalog_id-quant as their alias, so pi_model
		// embeds model_id twice: 17 + 2*len(model_id) <= 200 => model_id <= 91.
		budget = (maxPiModelRunes-piPrefixAndSlash)/2 - modelIDOverhead
	} else {
		aliasLen := utf8.RuneCountInString(stem)
		// Remaining budget for model_id = 200 - 17 - aliasLen.
		budget = (maxPiModelRunes - piPrefixAndSlash - aliasLen) - modelIDOverhead
		if budget > maxNormalBudget {
			budget = maxNormalBudget
		}
		if budget < 6 {
			budget = 6
		}
	}

	if requestedName != "" {
		if utf8.RuneCountInString(requestedName) <= budget {
			return requestedName
		}
		return clampDisplayNameForPiModel(requestedName, budget)
	}
	// When no explicit display_name was given, only override if the derived
	// filename stem itself would exceed the safe pi_model budget.
	if !isSha256 && utf8.RuneCountInString(stem) > budget {
		return clampDisplayNameForPiModel(stem, budget)
	}
	return ""
}

func clampDisplayNameForPiModel(name string, budget int) string {
	runes := []rune(strings.TrimSpace(name))
	if len(runes) <= budget {
		return string(runes)
	}
	sum := sha256.Sum256([]byte(string(runes)))
	digest := hex.EncodeToString(sum[:])[:6]
	if budget <= len(digest)+2 {
		return digest[:min(len(digest), max(1, budget))]
	}
	prefixLen := budget - len(digest) - 1
	prefix := strings.TrimRight(string(runes[:prefixLen]), " -._/")
	if prefix == "" {
		return digest
	}
	return prefix + "-" + digest
}
