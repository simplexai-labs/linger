// Package localmodels runs the installer's stateless localmodels tool for the
// Daemon and manages pure-Go model-source switching (subscription, BYOK,
// local) on top of isolated Pi profiles.
package localmodels

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/platform/privatefs"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/process"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/provider/redact"
	wire "github.com/simplexai-labs/linger/contracts-go/runnergateway"
)

const (
	regionSchema       = "simplex.region/v1"
	probeRegionTTL     = 6 * time.Hour
	fallbackRegionTTL  = time.Hour
	maxRegionFileBytes = 64 << 10
)

type regionRecord struct {
	Schema     string `json:"schema"`
	Region     string `json:"region"`
	ResolvedAt string `json:"resolved_at"`
	Method     string `json:"method"`
}

// RegionFile returns the shared runtime/region.json file sibling to the
// localmodels directory under runtime/, or an empty string when stateDir is
// unset.
func RegionFile(stateDir string) string {
	if stateDir == "" {
		return ""
	}
	return filepath.Clean(filepath.Join(stateDir, "..", "..", "region.json"))
}

// HarnessRoot returns the shared runtime/harness directory sibling to a
// localmodels StateDirectory, or an empty string when stateDir is unset.
func HarnessRoot(stateDir string) string {
	if stateDir == "" {
		return ""
	}
	return filepath.Clean(filepath.Join(stateDir, "..", "..", "harness"))
}

// ToolsDirectory returns the localmodels tools directory sibling to a
// localmodels StateDirectory, or an empty string when stateDir is unset.
func ToolsDirectory(stateDir string) string {
	if stateDir == "" {
		return ""
	}
	return filepath.Clean(filepath.Join(stateDir, "..", "tools"))
}

// LegacyToolsMarkerFile returns the file in which the installer records the
// shared tools directory a home kept from before per-home isolation, sibling
// to a localmodels StateDirectory, or an empty string when stateDir is unset.
func LegacyToolsMarkerFile(stateDir string) string {
	if stateDir == "" {
		return ""
	}
	return filepath.Clean(filepath.Join(stateDir, "..", "tools-dir"))
}

func resolveToolsDirectory(stateDir string) (string, bool) {
	if marker := LegacyToolsMarkerFile(stateDir); marker != "" {
		if raw, err := privatefs.ReadFile(marker, 4096); err == nil {
			if recorded := strings.TrimSpace(string(raw)); recorded != "" && filepath.IsAbs(recorded) {
				return filepath.Clean(recorded), true
			}
		}
	}
	return ToolsDirectory(stateDir), false
}

// Tool is where the installer put the localmodels tool and its state, as
// the Computer config records it.
type Tool struct {
	Python          string
	ModuleDirectory string
	StateDirectory  string
	BaseDirectory   string
}

// Action is one owner-chosen library action. Model is empty only for
// refresh and custom_download; UnloadFirst and Force are only for load;
// DeferUntilIdle, ForceTerminate, and StageOnly are only for upgrade_engine;
// ContextTokens is for load or smoke_test; CustomDownload is only for
// custom_download.
type Action struct {
	Name           string
	Model          string
	UnloadFirst    []string
	Force          bool
	DeferUntilIdle bool
	ForceTerminate bool
	StageOnly      bool
	ContextTokens  uint64
	CustomDownload *wire.LocalModelCustomDownloadInput
}

// Action names, as the Runner Gateway sends them.
const (
	ActionDownload       = "download"
	ActionCancel         = "cancel"
	ActionLoad           = "load"
	ActionUnload         = "unload"
	ActionRemove         = "remove"
	ActionRefresh        = "refresh"
	ActionUpgradeEngine  = "upgrade_engine"
	ActionSmokeTest      = "smoke_test"
	ActionCustomDownload = "custom_download"
)

// arguments are the `library` arguments of one call. Model IDs are validated
// by the caller, so none starts with "-". Transient hub tokens are never
// placed on argv; custom_download receives its JSON input on stdin.
func (t Tool) arguments(action Action) []string {
	args := []string{"-P", "-s", "-m", "localmodels", "library"}
	switch action.Name {
	case ActionRefresh:
		return append(args, "status", "--base-dir", t.BaseDirectory, "--json")
	case ActionDownload:
		return append(args, "download", action.Model, "--base-dir", t.BaseDirectory, "--jsonl")
	case ActionCustomDownload:
		return append(args, "custom", "download", "--config-stdin", "--base-dir", t.BaseDirectory, "--jsonl")
	case ActionSmokeTest:
		ctxTokens := action.ContextTokens
		if ctxTokens == 0 {
			ctxTokens = 4096
		}
		return append(args, "smoke-test", action.Model, "--ctx", strconv.FormatUint(ctxTokens, 10), "--base-dir", t.BaseDirectory, "--jsonl")
	case ActionLoad:
		args = append(args, "load", action.Model)
		for _, other := range action.UnloadFirst {
			args = append(args, "--unload", other)
		}
		if action.Force {
			args = append(args, "--force")
		}
		if action.ContextTokens > 0 {
			args = append(args, "--ctx", strconv.FormatUint(action.ContextTokens, 10))
		}
		return append(args, "--base-dir", t.BaseDirectory, "--jsonl")
	case ActionUpgradeEngine:
		args = append(args, "upgrade", "--model", action.Model)
		if action.StageOnly {
			args = append(args, "--stage-only")
		}
		return append(args, "--base-dir", t.BaseDirectory, "--jsonl")
	default:
		return append(args, action.Name, action.Model, "--base-dir", t.BaseDirectory, "--json")
	}
}

// command builds one library invocation for the tool.
func (t Tool) command(environment map[string]string, action Action) *exec.Cmd {
	return t.commandArgs(environment, t.arguments(action))
}

// commandArgs builds one tool invocation: the sealed kit on PYTHONPATH and as
// the working directory, no user site packages, no bytecode writes into the
// sealed kit, forced UTF-8 mode, resolved SIMPLEX_REGION / SIMPLEX_REGION_FILE,
// and per-home isolated LOCALMODELS_STATE and LOCALMODELS_TOOLS_DIR.
func (t Tool) commandArgs(environment map[string]string, args []string) *exec.Cmd {
	cmd := exec.Command(t.Python, args...)
	cmd.Dir = t.ModuleDirectory
	effective := make(map[string]string, len(environment)+10)
	for key, value := range environment {
		switch strings.ToUpper(key) {
		case "PYTHONHOME", "PYTHONSTARTUP", "PYTHONINSPECT", "PYTHONPATH",
			"PYTHONUTF8", "PYTHONIOENCODING",
			"LOCALMODELS_STATE", "LOCALMODELS_TOOLS_DIR",
			"LOCALMODELS_BIFROST_DIR", "LOCALMODELS_BIFROST_ADDR",
			"SIMPLEX_REGION", "SIMPLEX_REGION_FILE":
			continue
		}
		effective[key] = value
	}
	regionFile := RegionFile(t.StateDirectory)
	effective["SIMPLEX_REGION"] = resolveRegionEnv(environment, regionFile, time.Now())
	if regionFile != "" {
		effective["SIMPLEX_REGION_FILE"] = regionFile
	}
	effective["PYTHONPATH"] = t.ModuleDirectory
	effective["LOCALMODELS_STATE"] = t.StateDirectory
	if t.StateDirectory != "" {
		toolsDir, legacy := resolveToolsDirectory(t.StateDirectory)
		if !legacy {
			ensureToolsDirectory(t.StateDirectory, toolsDir)
		}
		effective["LOCALMODELS_TOOLS_DIR"] = toolsDir
	}
	effective["PYTHONNOUSERSITE"] = "1"
	effective["PYTHONDONTWRITEBYTECODE"] = "1"
	effective["PYTHONUTF8"] = "1"
	effective["PYTHONIOENCODING"] = "utf-8"
	cmd.Env = make([]string, 0, len(effective))
	for key, value := range effective {
		cmd.Env = append(cmd.Env, key+"="+value)
	}
	return cmd
}

func resolveRegionEnv(environment map[string]string, regionFile string, now time.Time) string {
	if raw, ok := lookupEnvCaseInsensitive(environment, "SIMPLEX_REGION"); ok {
		if explicit := parseExplicitRegion(raw); explicit != "" {
			return explicit
		}
	}
	// A probe or fallback cache must not become a forced override. localmodels
	// still reads SIMPLEX_REGION_FILE and can reuse or heal that record.
	if record, ok := readRegionRecord(regionFile); ok && record.Method == "user" {
		return record.Region
	}
	return "auto"
}

func lookupEnvCaseInsensitive(environment map[string]string, canonical string) (string, bool) {
	if value, ok := environment[canonical]; ok {
		return value, true
	}
	var matchedKey string
	found := false
	for key := range environment {
		if !strings.EqualFold(key, canonical) {
			continue
		}
		if !found || key < matchedKey {
			matchedKey = key
			found = true
		}
	}
	if !found {
		return "", false
	}
	return environment[matchedKey], true
}

func parseExplicitRegion(raw string) string {
	switch strings.TrimSpace(raw) {
	case "cn":
		return "cn"
	case "global":
		return "global"
	default:
		return ""
	}
}

func readRegionRecord(path string) (regionRecord, bool) {
	if path == "" {
		return regionRecord{}, false
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxRegionFileBytes {
		return regionRecord{}, false
	}
	raw, err := readBounded(path, maxRegionFileBytes)
	if err != nil {
		return regionRecord{}, false
	}
	var rec regionRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		return regionRecord{}, false
	}
	if rec.Schema != regionSchema || (rec.Region != "cn" && rec.Region != "global") {
		return regionRecord{}, false
	}
	switch rec.Method {
	case "env", "user", "probe", "fallback":
	default:
		return regionRecord{}, false
	}
	if _, err := time.Parse(time.RFC3339Nano, rec.ResolvedAt); err != nil {
		return regionRecord{}, false
	}
	return rec, true
}

func regionRecordFresh(rec regionRecord, now time.Time) bool {
	if rec.Method == "user" || rec.Method == "env" {
		return true
	}
	resolvedAt, err := time.Parse(time.RFC3339Nano, rec.ResolvedAt)
	if err != nil {
		return false
	}
	age := now.Sub(resolvedAt)
	limit := probeRegionTTL
	if rec.Method == "fallback" {
		limit = fallbackRegionTTL
	}
	return age >= 0 && age < limit
}

func dirExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

func ensureToolsDirectory(stateDir, toolsDir string) {
	parentDir := filepath.Dir(filepath.Clean(stateDir))
	if !dirExists(parentDir) {
		return
	}
	_ = privatefs.EnsureDir(parentDir)
	_ = privatefs.EnsureDir(toolsDir)
}

// runBuffered executes localmodels with stdout and stderr redirected to
// temporary files (never pipes) so any background inference server child
// spawned by localmodels survives after the CLI process exits.
func (t Tool) runBuffered(
	ctx context.Context,
	environment map[string]string,
	tempDir, prefix string,
	maxBytes int64,
	args []string,
	stdin []byte,
) (stdoutBytes, stderrBytes []byte, exitCode int, err error) {
	return t.runBufferedWith(ctx, environment, tempDir, prefix, maxBytes, args, stdin, nil)
}

func (t Tool) runBufferedWith(
	ctx context.Context,
	environment map[string]string,
	tempDir, prefix string,
	maxBytes int64,
	args []string,
	stdin []byte,
	customize func(*exec.Cmd),
) (stdoutBytes, stderrBytes []byte, exitCode int, err error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, -1, context.Cause(ctx)
	}
	if tempDir != "" {
		if mkErr := os.MkdirAll(tempDir, 0o700); mkErr != nil {
			return nil, nil, -1, mkErr
		}
	}
	stdout, err := os.CreateTemp(tempDir, prefix+"-*.out")
	if err != nil {
		return nil, nil, -1, err
	}
	defer func() { _ = os.Remove(stdout.Name()) }()
	stderr, err := os.CreateTemp(tempDir, prefix+"-*.err")
	if err != nil {
		_ = stdout.Close()
		return nil, nil, -1, err
	}
	defer func() { _ = os.Remove(stderr.Name()) }()

	cmd := t.commandArgs(environment, args)
	if customize != nil {
		customize(cmd)
	}
	if len(stdin) > 0 {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	process.Prepare(cmd)
	startErr := cmd.Start()
	_ = stdout.Close()
	_ = stderr.Close()
	if startErr != nil {
		return nil, nil, -1, startErr
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	select {
	case <-exited:
	case <-ctx.Done():
		_ = cmd.Process.Kill()
		<-exited
		return nil, nil, -1, context.Cause(ctx)
	}
	code := cmd.ProcessState.ExitCode()
	out, readErr := readBounded(stdout.Name(), maxBytes)
	var errOut []byte
	if code != 0 {
		if diagnostic, diagErr := readBounded(stderr.Name(), 4096); diagErr == nil {
			errOut = diagnostic
		}
	}
	return out, errOut, code, readErr
}

// installed reports whether the configured interpreter still exists.
func (t Tool) installed() bool {
	if t.Python == "" {
		return false
	}
	info, err := os.Stat(t.Python)
	return err == nil && info.Mode().IsRegular()
}

func localmodelsSubcommand(args []string) []string {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == "-m" && args[i+1] == "localmodels" {
			return args[i+2:]
		}
	}
	return args
}

// CustomHubError reports a structured failure from a synchronous custom hub
// search or probe call. Message is always scrubbed of transient tokens.
type CustomHubError struct {
	Code      string
	Message   string
	Retryable bool
}

func (e *CustomHubError) Error() string {
	if e.Message != "" {
		return e.Code + ": " + e.Message
	}
	return e.Code
}

const (
	customSearchSchema = "localmodels.library-custom-search/v1"
	customProbeSchema  = "localmodels.library-custom-probe/v1"
	maxCustomOutput    = 4 << 20
	maxCustomFilePath  = 512
)

// wireIDPattern matches #/$defs/Id in contracts/runner-gateway/envelope.schema.json.
var wireIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`)

func sanitizeNonNegativeFloat(value *float64) *float64 {
	if value == nil || math.IsNaN(*value) || math.IsInf(*value, 0) || *value < 0 {
		return nil
	}
	v := *value
	return &v
}

func validCustomFilePath(path string) bool {
	return path != "" && utf8.RuneCountInString(path) <= maxCustomFilePath
}

func (t Tool) runCustomSearch(
	ctx context.Context,
	environment map[string]string,
	tempDir string,
	req wire.LocalModelCustomSearchInput,
) (wire.LocalModelCustomSearchResult, error) {
	if !t.installed() {
		return wire.LocalModelCustomSearchResult{}, &CustomHubError{
			Code:    CodeToolNotInstalled,
			Message: "The localmodels tool is not installed on this Computer.",
		}
	}
	stdin, err := json.Marshal(req)
	if err != nil {
		return wire.LocalModelCustomSearchResult{}, &CustomHubError{
			Code:    "INVALID_REPO_SPEC",
			Message: "Custom model search input is invalid.",
		}
	}
	defer clear(stdin)
	args := []string{"-P", "-s", "-m", "localmodels", "library", "custom", "search", "--config-stdin", "--base-dir", t.BaseDirectory, "--json"}
	stdout, stderrBytes, exitCode, runErr := t.runBuffered(ctx, environment, tempDir, "custom-search", maxCustomOutput, args, stdin)
	if exitCode != 0 && len(stderrBytes) > 0 {
		slog.Debug("local_models.tool_stderr", "action", "custom_search", "stderr", redact.TextWithSecrets(string(stderrBytes), req.Token))
	}
	if runErr != nil {
		if errors.Is(runErr, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return wire.LocalModelCustomSearchResult{}, &CustomHubError{
				Code:      "HUB_UNREACHABLE",
				Message:   "Custom model search timed out on this Computer.",
				Retryable: true,
			}
		}
		return wire.LocalModelCustomSearchResult{}, &CustomHubError{
			Code:      CodeToolFailed,
			Message:   "Could not run custom model search on this Computer.",
			Retryable: true,
		}
	}
	doc := lastJSONDocument(stdout)
	if exitCode != 0 {
		return wire.LocalModelCustomSearchResult{}, parseCustomHubFailure(doc, "Custom model search failed on this Computer.", req.Token)
	}
	var envelope struct {
		Schema string `json:"schema"`
		OK     bool   `json:"ok"`
	}
	if len(doc) == 0 || json.Unmarshal(doc, &envelope) != nil || envelope.Schema != customSearchSchema || !envelope.OK {
		return wire.LocalModelCustomSearchResult{}, parseCustomHubFailure(doc, "Custom model search returned an unreadable response.", req.Token)
	}
	var result wire.LocalModelCustomSearchResult
	if err := json.Unmarshal(doc, &result); err != nil {
		return wire.LocalModelCustomSearchResult{}, &CustomHubError{
			Code:      CodeToolFailed,
			Message:   "Custom model search returned an unreadable response.",
			Retryable: true,
		}
	}
	return sanitizeCustomSearchResult(result, req.Token), nil
}

func (t Tool) runCustomProbe(
	ctx context.Context,
	environment map[string]string,
	tempDir string,
	req wire.LocalModelCustomProbeInput,
) (wire.LocalModelCustomProbeResult, error) {
	if !t.installed() {
		return wire.LocalModelCustomProbeResult{}, &CustomHubError{
			Code:    CodeToolNotInstalled,
			Message: "The localmodels tool is not installed on this Computer.",
		}
	}
	stdin, err := json.Marshal(req)
	if err != nil {
		return wire.LocalModelCustomProbeResult{}, &CustomHubError{
			Code:    "INVALID_REPO_SPEC",
			Message: "Custom model probe input is invalid.",
		}
	}
	defer clear(stdin)
	args := []string{"-P", "-s", "-m", "localmodels", "library", "custom", "probe", "--config-stdin", "--base-dir", t.BaseDirectory, "--json"}
	stdout, stderrBytes, exitCode, runErr := t.runBuffered(ctx, environment, tempDir, "custom-probe", maxCustomOutput, args, stdin)
	if exitCode != 0 && len(stderrBytes) > 0 {
		slog.Debug("local_models.tool_stderr", "action", "custom_probe", "stderr", redact.TextWithSecrets(string(stderrBytes), req.Token))
	}
	if runErr != nil {
		if errors.Is(runErr, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return wire.LocalModelCustomProbeResult{}, &CustomHubError{
				Code:      "HUB_UNREACHABLE",
				Message:   "Custom model probe timed out on this Computer.",
				Retryable: true,
			}
		}
		return wire.LocalModelCustomProbeResult{}, &CustomHubError{
			Code:      CodeToolFailed,
			Message:   "Could not run custom model probe on this Computer.",
			Retryable: true,
		}
	}
	doc := lastJSONDocument(stdout)
	if exitCode != 0 {
		return wire.LocalModelCustomProbeResult{}, parseCustomHubFailure(doc, "Custom model probe failed on this Computer.", req.Token)
	}
	var envelope struct {
		Schema string `json:"schema"`
		OK     bool   `json:"ok"`
	}
	if len(doc) == 0 || json.Unmarshal(doc, &envelope) != nil || envelope.Schema != customProbeSchema || !envelope.OK {
		return wire.LocalModelCustomProbeResult{}, parseCustomHubFailure(doc, "Custom model probe returned an unreadable response.", req.Token)
	}
	var result wire.LocalModelCustomProbeResult
	if err := json.Unmarshal(doc, &result); err != nil {
		return wire.LocalModelCustomProbeResult{}, &CustomHubError{
			Code:      CodeToolFailed,
			Message:   "Custom model probe returned an unreadable response.",
			Retryable: true,
		}
	}
	return sanitizeCustomProbeResult(result, req.Token)
}

func parseCustomHubFailure(doc []byte, fallback, token string) *CustomHubError {
	var body struct {
		Code    string `json:"code"`
		Message string `json:"message"`
		Detail  string `json:"detail"`
	}
	if len(doc) > 0 && json.Unmarshal(doc, &body) == nil {
		code := strings.TrimSpace(body.Code)
		if !wireIDPattern.MatchString(code) {
			code = CodeToolFailed
		}
		rawMsg := strings.TrimSpace(body.Message)
		if rawMsg == "" {
			rawMsg = strings.TrimSpace(body.Detail)
		}
		msg := fallback
		if rawMsg != "" {
			if sanitized := clip(strings.TrimSpace(redact.TextWithSecrets(rawMsg, token)), 1000); sanitized != "" {
				msg = sanitized
			}
		}
		return &CustomHubError{
			Code:      code,
			Message:   msg,
			Retryable: code == "HUB_UNREACHABLE" || code == "NETWORK_UNAVAILABLE" || code == CodeToolFailed,
		}
	}
	return &CustomHubError{
		Code:      CodeToolFailed,
		Message:   fallback,
		Retryable: true,
	}
}

func normalizeArch(arch string) string {
	switch arch {
	case "amd64":
		return "x86_64"
	case "aarch64":
		return "arm64"
	default:
		return arch
	}
}

func sanitizeSupportedFormats(raw []string) []string {
	if len(raw) == 0 {
		return nil
	}
	out := make([]string, 0, min(len(raw), 8))
	for _, item := range raw {
		if (item == "gguf" || item == "mlx") && !slices.Contains(out, item) {
			out = append(out, item)
			if len(out) == 8 {
				break
			}
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func sanitizeCustomSearchResult(result wire.LocalModelCustomSearchResult, token string) wire.LocalModelCustomSearchResult {
	result.Query = clip(redact.TextWithSecrets(strings.TrimSpace(result.Query), token), 256)
	if !slices.Contains([]string{"all", "huggingface", "modelscope"}, result.Hub) {
		result.Hub = "all"
	}
	if !slices.Contains([]string{"compatible", "gguf", "mlx", "all"}, result.Format) {
		result.Format = "compatible"
	}
	if !slices.Contains([]string{"linux", "darwin", "windows"}, result.Platform) {
		result.Platform = runtime.GOOS
	}
	result.Arch = normalizeArch(result.Arch)
	if result.Arch != "x86_64" && result.Arch != "arm64" {
		result.Arch = normalizeArch(runtime.GOARCH)
	}
	result.SupportedFormats = sanitizeSupportedFormats(result.SupportedFormats)
	if result.SupportedFormats == nil {
		result.SupportedFormats = []string{"gguf"}
	}
	if result.Results == nil {
		result.Results = []wire.LocalModelCustomSearchResultItem{}
	}
	if len(result.Results) > 100 {
		result.Results = result.Results[:100]
	}
	filtered := make([]wire.LocalModelCustomSearchResultItem, 0, len(result.Results))
	for _, item := range result.Results {
		if !slices.Contains([]string{"huggingface", "modelscope"}, item.Hub) {
			continue
		}
		item.RepoID = clip(strings.TrimSpace(item.RepoID), 256)
		item.URL = clip(strings.TrimSpace(item.URL), 2048)
		item.Title = clip(strings.TrimSpace(item.Title), 200)
		item.Owner = clip(strings.TrimSpace(item.Owner), 120)
		if item.RepoID == "" || item.URL == "" || item.Title == "" || item.Owner == "" {
			continue
		}
		if !slices.Contains([]string{"gguf", "mlx", "safetensors", "unknown"}, item.Format) {
			item.Format = "unknown"
		}
		if item.Family != "" && !slices.Contains(families, item.Family) {
			item.Family = "other"
		}
		item.Architecture = clip(strings.TrimSpace(item.Architecture), 64)
		item.ParameterBillions = sanitizeNonNegativeFloat(item.ParameterBillions)
		item.ContextTokens = clampCounter(item.ContextTokens)
		item.Downloads = min(item.Downloads, maxWireInteger)
		item.Likes = min(item.Likes, maxWireInteger)
		item.UpdatedAt = clip(strings.TrimSpace(item.UpdatedAt), 64)
		item.Description = clip(redact.TextWithSecrets(strings.TrimSpace(item.Description), token), 2000)
		item.License = clip(strings.TrimSpace(item.License), 120)
		item.IncompatibilityCode = clip(strings.TrimSpace(item.IncompatibilityCode), 64)
		item.QuantCount = clampCounter(item.QuantCount)
		if item.DefaultQuant != nil {
			dq := *item.DefaultQuant
			dq.ID = clip(strings.TrimSpace(dq.ID), 128)
			dq.Label = clip(strings.TrimSpace(dq.Label), 128)
			dq.SizeBytes = min(dq.SizeBytes, maxWireInteger)
			if dq.ID == "" || dq.Label == "" {
				item.DefaultQuant = nil
			} else {
				item.DefaultQuant = &dq
			}
		}
		filtered = append(filtered, item)
	}
	result.Results = filtered
	warnings := make([]wire.LocalModelCustomSearchWarning, 0, min(len(result.Warnings), 20))
	for _, w := range result.Warnings {
		if len(warnings) >= 20 {
			break
		}
		w.Code = clip(strings.TrimSpace(w.Code), 64)
		if !slices.Contains([]string{"huggingface", "modelscope"}, w.Hub) || w.Code == "" {
			continue
		}
		w.Detail = clip(redact.TextWithSecrets(strings.TrimSpace(w.Detail), token), 400)
		warnings = append(warnings, w)
	}
	result.Warnings = warnings
	return result
}

func sanitizeCustomProbeResult(result wire.LocalModelCustomProbeResult, token string) (wire.LocalModelCustomProbeResult, error) {
	if !slices.Contains([]string{"ready", "gated", "incompatible", "not_found"}, result.Outcome) {
		return wire.LocalModelCustomProbeResult{}, &CustomHubError{
			Code:      CodeToolFailed,
			Message:   "Custom model probe returned an unknown outcome.",
			Retryable: true,
		}
	}
	result.MetadataNote = clip(redact.TextWithSecrets(strings.TrimSpace(result.MetadataNote), token), 400)
	result.RecommendedVariantID = clip(strings.TrimSpace(result.RecommendedVariantID), 128)
	result.SelectedQuantID = clip(strings.TrimSpace(result.SelectedQuantID), 128)
	result.SuggestedSearchQuery = clip(strings.TrimSpace(result.SuggestedSearchQuery), 256)
	result.RepoID = clip(strings.TrimSpace(result.RepoID), 256)
	if result.Hub != "" && !slices.Contains([]string{"huggingface", "modelscope"}, result.Hub) {
		result.Hub = ""
	}
	if result.Reason != "" && !slices.Contains([]string{"raw_safetensors", "mlx_unsupported", "no_runnable_files"}, result.Reason) {
		result.Reason = "no_runnable_files"
	}
	if result.HubHTTPStatus != nil && (*result.HubHTTPStatus < 400 || *result.HubHTTPStatus > 499) {
		result.HubHTTPStatus = nil
	}
	// access_reason only qualifies a gated outcome; an unknown value from a
	// newer tool reads as absent, which clients treat as "any of the three".
	if result.Outcome != "gated" || !slices.Contains([]string{"gated", "not_found_or_private"}, result.AccessReason) {
		result.AccessReason = ""
	}
	if result.Repo != nil {
		repo := *result.Repo
		repo.RepoID = clip(strings.TrimSpace(repo.RepoID), 256)
		repo.Revision = clip(strings.TrimSpace(repo.Revision), 128)
		repo.URL = clip(strings.TrimSpace(repo.URL), 2048)
		repo.Title = clip(strings.TrimSpace(repo.Title), 200)
		repo.Owner = clip(strings.TrimSpace(repo.Owner), 120)
		repo.License = clip(strings.TrimSpace(repo.License), 120)
		if repo.Format != "" && !slices.Contains([]string{"gguf", "mlx", "safetensors", "unknown"}, repo.Format) {
			repo.Format = "unknown"
		}
		if repo.Family != "" && !slices.Contains(families, repo.Family) {
			repo.Family = "other"
		}
		if !slices.Contains([]string{"huggingface", "modelscope"}, repo.Hub) || repo.RepoID == "" || repo.URL == "" {
			result.Repo = nil
		} else {
			result.Repo = &repo
		}
	}
	if result.GgufMeta != nil {
		meta := *result.GgufMeta
		meta.Architecture = clip(strings.TrimSpace(meta.Architecture), 64)
		meta.NCtxTrain = clampCounter(meta.NCtxTrain)
		meta.NLayer = clampCounter(meta.NLayer)
		result.GgufMeta = &meta
	}
	if result.Host != nil {
		host := *result.Host
		if !slices.Contains([]string{"linux", "darwin", "windows"}, host.Platform) {
			host.Platform = runtime.GOOS
		}
		host.Arch = normalizeArch(host.Arch)
		if host.Arch != "x86_64" && host.Arch != "arm64" {
			host.Arch = normalizeArch(runtime.GOARCH)
		}
		host.SupportedFormats = sanitizeSupportedFormats(host.SupportedFormats)
		if host.SupportedFormats == nil {
			host.SupportedFormats = []string{"gguf"}
		}
		host.DiskFreeBytes = min(host.DiskFreeBytes, maxWireInteger)
		if host.TargetPool != "" {
			if _, _, err := poolKind(host.TargetPool); err != nil {
				host.TargetPool = ""
			}
		}
		host.PoolTotalBytes = clampCounter(host.PoolTotalBytes)
		host.PoolSoftBudgetBytes = clampCounter(host.PoolSoftBudgetBytes)
		host.PoolHardCeilingBytes = clampCounter(host.PoolHardCeilingBytes)
		host.EngineDownloadBytes = clampCounter(host.EngineDownloadBytes)
		result.Host = &host
	}
	if len(result.MmprojCandidates) > 0 {
		validCandidates := make([]wire.LocalModelCustomMmprojCandidate, 0, min(len(result.MmprojCandidates), 32))
		for _, c := range result.MmprojCandidates {
			c.Path = strings.TrimSpace(c.Path)
			if !validCustomFilePath(c.Path) {
				continue
			}
			c.SizeBytes = min(c.SizeBytes, maxWireInteger)
			c.SHA256 = clip(strings.TrimSpace(c.SHA256), 128)
			validCandidates = append(validCandidates, c)
			if len(validCandidates) == 32 {
				break
			}
		}
		result.MmprojCandidates = validCandidates
	}
	if len(result.QuantVariants) > 0 {
		validVariants := make([]wire.LocalModelCustomQuantVariant, 0, min(len(result.QuantVariants), 128))
		for _, v := range result.QuantVariants {
			v.ID = clip(strings.TrimSpace(v.ID), 128)
			v.Label = clip(strings.TrimSpace(v.Label), 128)
			v.Quant = clip(strings.TrimSpace(v.Quant), 64)
			v.BitsPerWeight = sanitizeNonNegativeFloat(v.BitsPerWeight)
			v.MmprojFile = strings.TrimSpace(v.MmprojFile)
			if v.MmprojFile != "" && !validCustomFilePath(v.MmprojFile) {
				v.MmprojFile = ""
				v.MmprojBytes = 0
			}
			if v.ID == "" || v.Label == "" || v.Quant == "" || !ValidModelID(v.CustomModelID) {
				continue
			}
			if v.ShardCount < 1 {
				v.ShardCount = 1
			} else {
				v.ShardCount = min(v.ShardCount, maxWireInteger)
			}
			if len(v.Files) > 256 {
				continue
			}
			validFiles := make([]wire.LocalModelCustomQuantFile, 0, len(v.Files))
			invalidFile := false
			for _, f := range v.Files {
				f.Path = strings.TrimSpace(f.Path)
				if !validCustomFilePath(f.Path) {
					invalidFile = true
					break
				}
				f.SizeBytes = min(f.SizeBytes, maxWireInteger)
				f.SHA256 = clip(strings.TrimSpace(f.SHA256), 128)
				f.Revision = clip(strings.TrimSpace(f.Revision), 128)
				validFiles = append(validFiles, f)
			}
			if invalidFile {
				continue
			}
			v.Files = validFiles
			v.WeightsBytes = min(v.WeightsBytes, maxWireInteger)
			v.MmprojBytes = min(v.MmprojBytes, maxWireInteger)
			v.TotalDownloadBytes = min(v.TotalDownloadBytes, maxWireInteger)
			v.DiskRequiredBytes = min(v.DiskRequiredBytes, maxWireInteger)
			v.EstimatedMemoryBytes = min(v.EstimatedMemoryBytes, maxWireInteger)
			if v.MemoryEstimateBasis != "gguf_header" && v.MemoryEstimateBasis != "rough_1.2x_plus_0.8gb" {
				v.MemoryEstimateBasis = "rough_1.2x_plus_0.8gb"
			}
			if !slices.Contains([]string{"comfortable", "tight", "exceeds"}, v.MemoryStatus) {
				v.MemoryStatus = "tight"
			}
			validVariants = append(validVariants, v)
			if len(validVariants) == 128 {
				break
			}
		}
		result.QuantVariants = validVariants
	}
	return result, nil
}
