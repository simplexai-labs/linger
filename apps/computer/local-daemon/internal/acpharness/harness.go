// Package acpharness manages locally trusted external ACP 1.0 CLI harnesses
// (built-in curated specs such as `dsh` plus owner-only local manifests in
// `~/.linger/harnesses/`) and persists owner-configured business credentials
// in `<state_directory>/acp-harnesses.json` via `privatefs`. Executable
// commands and arguments never arrive over the network.
package acpharness

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/platform/privatefs"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/process"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/provider"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/provider/native"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/provider/redact"
	wire "github.com/simplexai-labs/linger/contracts-go/runnergateway"
	"gopkg.in/yaml.v3"
)

const (
	storeSchema               = "linger.acp-harnesses/v1"
	storeFileName             = "acp-harnesses.json"
	maxManifestBytes          = 64 * 1024
	maxIconSVGBytes           = 16 * 1024
	maxStoreBytes             = 256 * 1024
	maxEnvValueBytes          = 4096
	defaultProbeTimeout       = 15 * time.Second
	workBuddyAuthProbeTimeout = 3 * time.Minute
	defaultVersionTimeout     = 3 * time.Second

	// LocalPolicyHarnessID is the synthetic target used to toggle AllowUnverified
	// without addressing a single installed plugin.
	LocalPolicyHarnessID = "local-policy"
)

// DeepSeekIconSVG is the sanitized brand icon for the curated DeepSeek Harness.
const DeepSeekIconSVG = `<svg viewBox="0 0 24 24" xmlns="http://www.w3.org/2000/svg"><title>DeepSeek</title><path d="M23.748 4.482c-.254-.124-.364.113-.512.234-.051.039-.094.09-.137.136-.372.397-.806.657-1.373.626-.829-.046-1.537.214-2.163.848-.133-.782-.575-1.248-1.247-1.548-.352-.156-.708-.311-.955-.65-.172-.241-.219-.51-.305-.774-.055-.16-.11-.323-.293-.35-.2-.031-.278.136-.356.276-.313.572-.434 1.202-.422 1.84.027 1.436.633 2.58 1.838 3.393.137.093.172.187.129.323-.082.28-.18.552-.266.833-.055.179-.137.217-.329.14a5.526 5.526 0 01-1.736-1.18c-.857-.828-1.631-1.742-2.597-2.458a11.365 11.365 0 00-.689-.471c-.985-.957.13-1.743.388-1.836.27-.098.093-.432-.779-.428-.872.004-1.67.295-2.687.684a3.055 3.055 0 01-.465.137 9.597 9.597 0 00-2.883-.102c-1.885.21-3.39 1.102-4.497 2.623C.082 8.606-.231 10.684.152 12.85c.403 2.284 1.569 4.175 3.36 5.653 1.858 1.533 3.997 2.284 6.438 2.14 1.482-.085 3.133-.284 4.994-1.86.47.234.962.327 1.78.397.63.059 1.236-.03 1.705-.128.735-.156.684-.837.419-.961-2.155-1.004-1.682-.595-2.113-.926 1.096-1.296 2.746-2.642 3.392-7.003.05-.347.007-.565 0-.845-.004-.17.035-.237.23-.256a4.173 4.173 0 001.545-.475c1.396-.763 1.96-2.015 2.093-3.517.02-.23-.004-.467-.247-.588zM11.581 18c-2.089-1.642-3.102-2.183-3.52-2.16-.392.024-.321.471-.235.763.09.288.207.486.371.739.114.167.192.416-.113.603-.673.416-1.842-.14-1.897-.167-1.361-.802-2.5-1.86-3.301-3.307-.774-1.393-1.224-2.887-1.298-4.482-.02-.386.093-.522.477-.592a4.696 4.696 0 011.529-.039c2.132.312 3.946 1.265 5.468 2.774.868.86 1.525 1.887 2.202 2.891.72 1.066 1.494 2.082 2.48 2.914.348.292.625.514.891.677-.802.09-2.14.11-3.054-.614zm1-6.44a.306.306 0 01.415-.287.302.302 0 01.2.288.306.306 0 01-.31.307.303.303 0 01-.304-.308zm3.11 1.596c-.2.081-.399.151-.59.16a1.245 1.245 0 01-.798-.254c-.274-.23-.47-.358-.552-.758a1.73 1.73 0 01.016-.588c.07-.327-.008-.537-.239-.727-.187-.156-.426-.199-.688-.199a.559.559 0 01-.254-.078c-.11-.054-.2-.19-.114-.358.028-.054.16-.186.192-.21.356-.202.767-.136 1.146.016.352.144.618.408 1.001.782.391.451.462.576.685.914.176.265.336.537.445.848.067.195-.019.354-.25.452z" fill="#4D6BFE"/></svg>`

// WorkBuddyIconSVG is the sanitized brand icon for the curated WorkBuddy harness.
const WorkBuddyIconSVG = `<svg viewBox="0 0 24 24" xmlns="http://www.w3.org/2000/svg"><title>WorkBuddy</title><defs><linearGradient id="wb-bg" x1="3" y1="2" x2="21" y2="22" gradientUnits="userSpaceOnUse"><stop stop-color="#08C9B0"/><stop offset="1" stop-color="#75DF72"/></linearGradient></defs><rect x="1" y="1" width="22" height="22" rx="5" fill="url(#wb-bg)"/><path d="M17.7 3.8c.5-.5 1.2-.1 1.4.5l1.2 3.6 2.1 1.1-5.4 1.5-4.8 2.7-6.4 4.2-3.5-1.4 3.3-3.4-3.5-.4c-.8-.1-.9-.9-.2-1.2 2.2-.9 4.3-.4 6.1-.2 2.5-2.4 5.1-3.7 7.2-4.4l2.5-2.6z" fill="#EFFFFB"/><path d="M9 12.1c2.6-2.3 6.1-4 8.5-3.2 2.4.8 3.8 3.4 4.5 6.1-1.7 3.1-5.6 5.2-10.1 6.7-2.6-1.9-4.2-4.3-4-6.5.1-1.2.4-2.2 1.1-3.1z" fill="url(#wb-bg)"/><path d="M11 16.1l1.5 2.2m4-5.4l1.5 2.2" stroke="#fff" stroke-width="1.7" stroke-linecap="round"/></svg>`

// Structured refusal codes returned by Manager.Configure.
const (
	CodeNotFound      = "ACP_HARNESS_NOT_FOUND"
	CodeInvalidConfig = "ACP_HARNESS_INVALID_CONFIG"
	CodeAuthFailed    = "ACP_HARNESS_AUTH_FAILED"
	CodeProbeFailed   = "ACP_HARNESS_PROBE_FAILED"
)

var (
	harnessIDPattern  = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)
	envKeyPattern     = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,63}$`)
	npmPackagePattern = regexp.MustCompile(`^(?:@[a-z0-9][a-z0-9._~-]*/)?[a-z0-9][a-z0-9._~-]*(?:@[a-zA-Z0-9.+_-]{1,64})?$`)
	reservedIDs       = map[string]bool{
		"codex":              true,
		"claude":             true,
		"pi":                 true,
		"antigravity":        true,
		"acp":                true,
		LocalPolicyHarnessID: true,
	}
	allowedSVGTags = map[string]bool{
		"svg":            true,
		"title":          true,
		"desc":           true,
		"path":           true,
		"g":              true,
		"circle":         true,
		"rect":           true,
		"line":           true,
		"polyline":       true,
		"polygon":        true,
		"ellipse":        true,
		"defs":           true,
		"lineargradient": true,
		"radialgradient": true,
		"stop":           true,
		"clippath":       true,
		"mask":           true,
		"symbol":         true,
		"use":            true,
	}
	forbiddenExactEnvKeys = map[string]bool{
		"PATH":                   true,
		"HOME":                   true,
		"USERPROFILE":            true,
		"SHELL":                  true,
		"COMSPEC":                true,
		"PWD":                    true,
		"TMPDIR":                 true,
		"TMP":                    true,
		"TEMP":                   true,
		"NODE_OPTIONS":           true,
		"NODE_PATH":              true,
		"NODE_EXTRA_CA_CERTS":    true,
		"NODE_REDIRECT_WARNINGS": true,
		"PYTHONPATH":             true,
		"PYTHONHOME":             true,
		"PYTHONSTARTUP":          true,
		"PERL5OPT":               true,
		"RUBYOPT":                true,
		"BASH_ENV":               true,
		"ENV":                    true,
		"ZDOTDIR":                true,
		"IFS":                    true,
		"CDPATH":                 true,
		"SSL_CERT_FILE":          true,
		"SSL_CERT_DIR":           true,
		"CURL_CA_BUNDLE":         true,
		"REQUESTS_CA_BUNDLE":     true,
		"GIT_SSH":                true,
		"GIT_SSH_COMMAND":        true,
		"GIT_EXEC_PATH":          true,
		"SERVICE_TOKEN":          true,
	}
	forbiddenEnvPrefixes = []string{
		"LD_",
		"DYLD_",
		"LINGER_",
		"TEAMHUB_",
		"RUNNER_GATEWAY_",
		"MIRROR_",
		"ELECTRON_",
		"UV_",
		"NPM_CONFIG_",
	}
)

// HarnessError is a structured refusal from an ACP harness configuration call.
type HarnessError struct {
	Code      string
	Message   string
	Retryable bool
}

func (e *HarnessError) Error() string { return e.Message }

// EnvKeySpec describes one allowlisted business environment variable declared
// by a trusted local harness definition.
type EnvKeySpec struct {
	Key         string `json:"key" yaml:"key"`
	Label       string `json:"label" yaml:"label"`
	Secret      bool   `json:"secret" yaml:"secret"`
	Required    bool   `json:"required,omitempty" yaml:"required,omitempty"`
	Placeholder string `json:"placeholder,omitempty" yaml:"placeholder,omitempty"`
}

// RuntimeManifestSpec allows an optional nested `runtime:` block in plugin manifests.
type RuntimeManifestSpec struct {
	Command     string   `json:"command,omitempty" yaml:"command,omitempty"`
	Args        []string `json:"args,omitempty" yaml:"args,omitempty"`
	NPMPackage  string   `json:"npm_package,omitempty" yaml:"npm_package,omitempty"`
	InstallHint string   `json:"install_hint,omitempty" yaml:"install_hint,omitempty"`
}

// Spec is a locally trusted plugin definition providing an ACP 1.0 runtime,
// MCP connectors, and/or Agent Skills.
type Spec struct {
	ID                 string                           `json:"id" yaml:"id"`
	Name               string                           `json:"name" yaml:"name"`
	PluginVersion      string                           `json:"plugin_version,omitempty" yaml:"plugin_version,omitempty"`
	IconSVG            string                           `json:"icon_svg,omitempty" yaml:"icon_svg,omitempty"`
	Description        string                           `json:"description,omitempty" yaml:"description,omitempty"`
	Source             string                           `json:"-" yaml:"-"`
	Command            string                           `json:"command,omitempty" yaml:"command,omitempty"`
	Args               []string                         `json:"args,omitempty" yaml:"args,omitempty"`
	NPMPackage         string                           `json:"npm_package,omitempty" yaml:"npm_package,omitempty"`
	InstallHint        string                           `json:"install_hint,omitempty" yaml:"install_hint,omitempty"`
	Runtime            *RuntimeManifestSpec             `json:"runtime,omitempty" yaml:"runtime,omitempty"`
	Connectors         []ConnectorSpec                  `json:"connectors,omitempty" yaml:"connectors,omitempty"`
	Skills             []SkillSpec                      `json:"-" yaml:"-"`
	DocsURL            string                           `json:"docs_url,omitempty" yaml:"docs_url,omitempty"`
	DefaultEnabled     bool                             `json:"default_enabled,omitempty" yaml:"default_enabled,omitempty"`
	AllowedEnv         []EnvKeySpec                     `json:"allowed_env,omitempty" yaml:"allowed_env,omitempty"`
	RequireLabeled     bool                             `json:"-" yaml:"-"`
	HasLocalCredential func(env map[string]string) bool `json:"-" yaml:"-"`
}

// Execution holds the locally resolved binary, fixed argv, isolated environment,
// and raw model ID for one ACP turn.
type Execution struct {
	HarnessID      string
	HarnessName    string
	ExecutablePath string
	EntryPath      string
	LaunchArgs     []string
	Environment    map[string]string
	RawModel       string
}

// ConfigureInput carries an owner's data-only update for one harness.
type ConfigureInput struct {
	HarnessID       string
	Enabled         *bool
	AllowUnverified *bool
	Uninstall       bool
	EnvEntries      []wire.AcpHarnessEnvEntry
	ClearEnvKeys    []string
}

type storedState struct {
	Schema          string                        `json:"schema"`
	AllowUnverified bool                          `json:"allow_unverified,omitempty"`
	Harnesses       map[string]storedHarnessEntry `json:"harnesses"`
}

type storedHarnessEntry struct {
	Enabled *bool             `json:"enabled,omitempty"`
	Env     map[string]string `json:"env,omitempty"`
}

func sameStoredHarnessEntry(a, b storedHarnessEntry) bool {
	enabledEqual := a.Enabled == nil && b.Enabled == nil ||
		(a.Enabled != nil && b.Enabled != nil && *a.Enabled == *b.Enabled)
	return enabledEqual && maps.Equal(a.Env, b.Env)
}

type probeCacheKey struct {
	harnessID  string
	executable string
	modUnixNs  int64
	envDigest  string
}

type cachedProbe struct {
	version string
	status  string
	models  []provider.RuntimeModel
	errCode string
	errMsg  string
}

// Options configures an ACP harness Manager.
type Options struct {
	StateDirectory     string
	HarnessesDirectory string
	TempBase           string
	Environment        func() map[string]string
	ProbeTimeout       time.Duration
	OnChanged          func(context.Context)
}

// Manager discovers locally trusted ACP 1.0 harnesses, persists owner-supplied
// business keys via `privatefs`, and resolves per-model execution profiles.
type Manager struct {
	stateDir     string
	harnessesDir string
	tempBase     string
	baseEnvFn    func() map[string]string
	probeTimeout time.Duration
	onChanged    func(context.Context)

	writeMu            sync.Mutex
	mutationSeq        atomic.Uint64
	skillsMu           sync.Mutex
	activeSkillDigests map[string]string
	cacheMu            sync.Mutex
	cacheGeneration    uint64
	cache              map[probeCacheKey]cachedProbe
	connectorCache     map[connectorProbeKey]cachedConnectorProbe
	active             map[string]resolvedHarness
}

type resolvedHarness struct {
	spec           Spec
	enabled        bool
	installed      bool
	executablePath string
	entryPath      string
	env            map[string]string
	connectors     []resolvedConnector
	diagnostic     wire.AcpHarnessDiagnostic
}

// NewManager constructs an ACP harness Manager rooted at opts.StateDirectory.
func NewManager(opts Options) *Manager {
	timeout := opts.ProbeTimeout
	if timeout <= 0 {
		timeout = defaultProbeTimeout
	}
	harnessesDir := strings.TrimSpace(opts.HarnessesDirectory)
	if harnessesDir == "" && opts.Environment != nil {
		env := opts.Environment()
		home := strings.TrimSpace(env["HOME"])
		if home == "" {
			home = strings.TrimSpace(env["USERPROFILE"])
		}
		if filepath.IsAbs(home) {
			harnessesDir = filepath.Join(home, ".linger", "harnesses")
		}
	}
	return &Manager{
		stateDir:           strings.TrimSpace(opts.StateDirectory),
		harnessesDir:       harnessesDir,
		tempBase:           strings.TrimSpace(opts.TempBase),
		baseEnvFn:          opts.Environment,
		probeTimeout:       timeout,
		onChanged:          opts.OnChanged,
		activeSkillDigests: map[string]string{},
		cache:              map[probeCacheKey]cachedProbe{},
		connectorCache:     map[connectorProbeKey]cachedConnectorProbe{},
		active:             map[string]resolvedHarness{},
	}
}

// IsForbiddenEnvKey reports whether key is malformed or reserved by the OS,
// runtime loader, or Linger control plane.
func IsForbiddenEnvKey(key string) bool {
	if !envKeyPattern.MatchString(key) {
		return true
	}
	if forbiddenExactEnvKeys[key] {
		return true
	}
	for _, prefix := range forbiddenEnvPrefixes {
		if strings.HasPrefix(key, prefix) {
			return true
		}
	}
	return false
}

// BuiltinSpecs returns the curated ACP 1.0 CLI catalog compiled into the Daemon.
func BuiltinSpecs() []Spec {
	return []Spec{
		{
			ID:             "dsh",
			Name:           "DeepSeek Harness",
			PluginVersion:  "0.2.2",
			IconSVG:        DeepSeekIconSVG,
			Description:    "DeepSeek coding agent harness (dsh) over Agent Client Protocol.",
			Source:         "builtin",
			Command:        "dsh",
			Args:           []string{"--profile", "acp"},
			NPMPackage:     "@deepseek-ai/dsh",
			InstallHint:    "npm install -g @deepseek-ai/dsh",
			DocsURL:        "https://platform.deepseek.com/api_keys",
			DefaultEnabled: true,
			RequireLabeled: true,
			AllowedEnv: []EnvKeySpec{
				{
					Key:         "DEEPSEEK_API_KEY",
					Label:       "DeepSeek API key",
					Secret:      true,
					Required:    true,
					Placeholder: "sk-...",
				},
				{
					Key:         "DEEPSEEK_BASE_URL",
					Label:       "Custom base URL",
					Secret:      false,
					Required:    false,
					Placeholder: "https://api.deepseek.com",
				},
			},
			HasLocalCredential: dshHasLocalCredential,
		},
		{
			ID:             "workbuddy",
			Name:           "WorkBuddy",
			PluginVersion:  "2.176.0",
			IconSVG:        WorkBuddyIconSVG,
			Description:    "WorkBuddy coding agent over ACP. Configure to sign in through the official WorkBuddy page.",
			Source:         "builtin",
			Command:        "codebuddy",
			Args:           []string{"--serve", "--acp", "--acp-transport", "stdio", "--setting-sources", "", "--strict-mcp-config"},
			InstallHint:    "Install WorkBuddy, then use Configure to sign in through its official page.",
			DocsURL:        "https://www.workbuddy.cn/",
			DefaultEnabled: true,
			RequireLabeled: true,
		},
	}
}

// SanitizeIconSVG validates a static brand SVG icon, rejecting scripts,
// external resource references, event handlers, and XML directives.
func SanitizeIconSVG(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(trimmed) > maxIconSVGBytes || strings.ContainsRune(trimmed, '\x00') {
		return ""
	}
	decoder := xml.NewDecoder(strings.NewReader(trimmed))
	sawRoot := false
	depth := 0
	for {
		tok, err := decoder.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return ""
		}
		switch node := tok.(type) {
		case xml.Directive, xml.ProcInst:
			return ""
		case xml.StartElement:
			tag := strings.ToLower(node.Name.Local)
			if !allowedSVGTags[tag] {
				return ""
			}
			if depth == 0 {
				if sawRoot || tag != "svg" {
					return ""
				}
				sawRoot = true
			}
			depth++
			for _, attr := range node.Attr {
				attrName := strings.ToLower(attr.Name.Local)
				val := strings.TrimSpace(attr.Value)
				lowerVal := strings.ToLower(val)
				if strings.HasPrefix(attrName, "on") {
					return ""
				}
				if strings.Contains(lowerVal, "javascript:") ||
					strings.Contains(lowerVal, "vbscript:") ||
					strings.Contains(lowerVal, "data:") ||
					strings.Contains(lowerVal, "<script") {
					return ""
				}
				if attrName == "href" || attrName == "src" {
					if val != "" && !strings.HasPrefix(val, "#") {
						return ""
					}
				}
				if attrName == "style" {
					if strings.Contains(lowerVal, "url(") ||
						strings.Contains(lowerVal, "@import") ||
						strings.Contains(lowerVal, "expression") {
						return ""
					}
				}
			}
		case xml.EndElement:
			depth--
		}
	}
	if !sawRoot || depth != 0 {
		return ""
	}
	return trimmed
}

func dshHasLocalCredential(env map[string]string) bool {
	home := strings.TrimSpace(env["HOME"])
	if home == "" {
		home = strings.TrimSpace(env["USERPROFILE"])
	}
	if !filepath.IsAbs(home) {
		return false
	}
	info, err := os.Stat(filepath.Join(home, ".dsh", ".credentials.yaml"))
	return err == nil && info.Mode().IsRegular() && info.Size() > 0
}

func specHasConfiguredCredential(spec Spec, env map[string]string) bool {
	hasRequiredSpec := false
	for _, item := range spec.AllowedEnv {
		if !item.Required {
			continue
		}
		hasRequiredSpec = true
		if strings.TrimSpace(env[item.Key]) != "" {
			return true
		}
	}
	if spec.HasLocalCredential != nil {
		return spec.HasLocalCredential(env)
	}
	return !hasRequiredSpec
}

func specHasCustomURL(spec Spec, env map[string]string) bool {
	for _, item := range spec.AllowedEnv {
		if strings.HasSuffix(item.Key, "_URL") && strings.TrimSpace(env[item.Key]) != "" {
			return true
		}
	}
	return false
}

// LoadLocalManifests reads owner-only (`0600`) harness manifests from dir
// (either flat `*.{yaml,yml,json}` files or `<id>/manifest.{json,yaml,yml}`
// plugin directories). Invalid, non-private, or colliding files are logged and skipped.
func LoadLocalManifests(dir string) []Spec {
	if strings.TrimSpace(dir) == "" || !filepath.IsAbs(dir) {
		return nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	builtins := map[string]Spec{}
	for _, b := range BuiltinSpecs() {
		builtins[b.ID] = b
	}
	seen := map[string]bool{}
	var out []Spec
	loadOne := func(manifestPath, iconFallbackPath, pluginSubDir string) {
		data, readErr := privatefs.ReadFile(manifestPath, maxManifestBytes)
		if readErr != nil {
			slog.Warn("acp_harness.manifest_rejected", "path", manifestPath, "reason", "not_private_or_unreadable")
			return
		}
		var spec Spec
		if err := yaml.Unmarshal(data, &spec); err != nil {
			slog.Warn("acp_harness.manifest_rejected", "path", manifestPath, "reason", "invalid_syntax")
			return
		}
		if strings.TrimSpace(spec.IconSVG) == "" && iconFallbackPath != "" {
			if iconBytes, iconErr := privatefs.ReadFile(iconFallbackPath, maxIconSVGBytes); iconErr == nil {
				spec.IconSVG = string(iconBytes)
			}
		}
		if pluginSubDir != "" {
			spec.Skills = discoverPluginSkills(pluginSubDir)
		}
		normalized, valid := normalizeLocalSpec(spec, builtins, seen)
		if !valid {
			slog.Warn("acp_harness.manifest_rejected", "path", manifestPath, "id", spec.ID, "reason", "invalid_fields")
			return
		}
		seen[normalized.ID] = true
		out = append(out, normalized)
	}
	for _, entry := range entries {
		if entry.IsDir() {
			if !harnessIDPattern.MatchString(entry.Name()) {
				continue
			}
			subDir := filepath.Join(dir, entry.Name())
			for _, candidate := range []string{"manifest.json", "manifest.yaml", "manifest.yml"} {
				manifestPath := filepath.Join(subDir, candidate)
				if info, statErr := os.Lstat(manifestPath); statErr == nil && info.Mode().IsRegular() {
					loadOne(manifestPath, filepath.Join(subDir, "icon.svg"), subDir)
					break
				}
			}
			continue
		}
		ext := strings.ToLower(filepath.Ext(entry.Name()))
		if ext != ".yaml" && ext != ".yml" && ext != ".json" {
			continue
		}
		loadOne(filepath.Join(dir, entry.Name()), "", "")
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func normalizeLocalSpec(spec Spec, builtins map[string]Spec, seen map[string]bool) (Spec, bool) {
	if spec.Runtime != nil && strings.TrimSpace(spec.Command) == "" {
		spec.Command = spec.Runtime.Command
		if len(spec.Args) == 0 {
			spec.Args = spec.Runtime.Args
		}
		if spec.NPMPackage == "" {
			spec.NPMPackage = spec.Runtime.NPMPackage
		}
		if spec.InstallHint == "" {
			spec.InstallHint = spec.Runtime.InstallHint
		}
	}
	spec.Runtime = nil

	spec.ID = strings.TrimSpace(spec.ID)
	spec.Name = strings.TrimSpace(spec.Name)
	spec.PluginVersion = clipString(strings.TrimSpace(spec.PluginVersion), 64)
	spec.Description = clipString(strings.TrimSpace(spec.Description), 280)
	spec.Command = strings.TrimSpace(spec.Command)
	spec.NPMPackage = strings.TrimSpace(spec.NPMPackage)
	spec.InstallHint = clipString(strings.TrimSpace(spec.InstallHint), 240)
	spec.DocsURL = clipString(strings.TrimSpace(spec.DocsURL), 512)
	if !harnessIDPattern.MatchString(spec.ID) || reservedIDs[spec.ID] || seen[spec.ID] {
		return Spec{}, false
	}
	if spec.NPMPackage != "" && !npmPackagePattern.MatchString(spec.NPMPackage) {
		return Spec{}, false
	}
	cleanedConnectors, connOK := normalizeConnectorSpecs(spec.Connectors)
	if !connOK {
		return Spec{}, false
	}
	spec.Connectors = cleanedConnectors

	if builtin, isBuiltin := builtins[spec.ID]; isBuiltin {
		if len(spec.Skills) > 0 || len(spec.Connectors) > 0 {
			return Spec{}, false
		}
		if spec.Command != builtin.Command || !slices.Equal(spec.Args, builtin.Args) {
			return Spec{}, false
		}
		if spec.NPMPackage != "" && builtin.NPMPackage == "" {
			return Spec{}, false
		}
		if spec.NPMPackage != "" &&
			spec.NPMPackage != builtin.NPMPackage &&
			!strings.HasPrefix(spec.NPMPackage, builtin.NPMPackage+"@") {
			return Spec{}, false
		}
		merged := builtin
		if spec.Name != "" && len(spec.Name) <= 120 {
			merged.Name = spec.Name
		}
		if spec.PluginVersion != "" {
			merged.PluginVersion = spec.PluginVersion
		}
		if sanitized := SanitizeIconSVG(spec.IconSVG); sanitized != "" {
			merged.IconSVG = sanitized
		}
		if spec.Description != "" {
			merged.Description = spec.Description
		}
		if spec.NPMPackage != "" {
			merged.NPMPackage = spec.NPMPackage
		}
		if spec.InstallHint != "" {
			merged.InstallHint = spec.InstallHint
		}
		if spec.DocsURL != "" {
			if cleanedURL, err := validateHTTPURL(spec.DocsURL); err == nil {
				merged.DocsURL = cleanedURL
			}
		}
		merged.Source = "builtin"
		return merged, true
	}
	if spec.Name == "" || len(spec.Name) > 120 {
		return Spec{}, false
	}
	if spec.Command == "" && len(spec.Skills) == 0 && len(spec.Connectors) == 0 {
		return Spec{}, false
	}
	if spec.Command != "" {
		if strings.ContainsRune(spec.Command, '\x00') {
			return Spec{}, false
		}
		// Command must be either a bare executable name (resolved on PATH) or an
		// explicit absolute path; relative paths with directory traversal are refused.
		if !filepath.IsAbs(spec.Command) && (strings.ContainsRune(spec.Command, '/') || strings.ContainsRune(spec.Command, '\\')) {
			return Spec{}, false
		}
		if len(spec.Args) > 16 {
			return Spec{}, false
		}
		for _, arg := range spec.Args {
			if strings.ContainsRune(arg, '\x00') || len(arg) > 512 {
				return Spec{}, false
			}
		}
	} else if len(spec.Args) > 0 || spec.NPMPackage != "" {
		return Spec{}, false
	}
	if len(spec.AllowedEnv) > 16 {
		return Spec{}, false
	}
	if spec.DocsURL != "" {
		if _, err := validateHTTPURL(spec.DocsURL); err != nil {
			return Spec{}, false
		}
	}
	envSeen := map[string]bool{}
	cleanedEnv := make([]EnvKeySpec, 0, len(spec.AllowedEnv))
	for _, item := range spec.AllowedEnv {
		item.Key = strings.TrimSpace(item.Key)
		item.Label = strings.TrimSpace(item.Label)
		item.Placeholder = clipString(strings.TrimSpace(item.Placeholder), 160)
		if IsForbiddenEnvKey(item.Key) || envSeen[item.Key] || item.Label == "" || len(item.Label) > 120 {
			return Spec{}, false
		}
		envSeen[item.Key] = true
		cleanedEnv = append(cleanedEnv, item)
	}
	for _, conn := range spec.Connectors {
		if conn.AuthEnv != "" && !envSeen[conn.AuthEnv] {
			return Spec{}, false
		}
	}
	spec.IconSVG = SanitizeIconSVG(spec.IconSVG)
	spec.AllowedEnv = cleanedEnv
	spec.Source = "local"
	return spec, true
}

func validateHTTPURL(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(trimmed) > 2048 || strings.Contains(trimmed, "#") {
		return "", errors.New("URL is invalid")
	}
	parsed, err := url.Parse(trimmed)
	if err != nil || parsed.Host == "" || parsed.User != nil || parsed.RawQuery != "" {
		return "", errors.New("URL must be an http or https origin/path without credentials or query parameters")
	}
	scheme := strings.ToLower(parsed.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", errors.New("URL scheme must be http or https")
	}
	return strings.TrimRight(trimmed, "/"), nil
}

func validateEnvValue(spec EnvKeySpec, raw string) (string, error) {
	if strings.ContainsRune(raw, '\x00') || len(raw) > maxEnvValueBytes {
		return "", &HarnessError{Code: CodeInvalidConfig, Message: fmt.Sprintf("%s exceeds the allowed length or contains invalid characters.", spec.Key)}
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", nil
	}
	if strings.HasSuffix(spec.Key, "_URL") {
		cleaned, err := validateHTTPURL(trimmed)
		if err != nil {
			return "", &HarnessError{Code: CodeInvalidConfig, Message: fmt.Sprintf("%s must be a valid http or https URL.", spec.Key)}
		}
		return cleaned, nil
	}
	return trimmed, nil
}

func (m *Manager) storePath() string {
	if m.stateDir == "" {
		return ""
	}
	return filepath.Join(m.stateDir, storeFileName)
}

func (m *Manager) readStore() storedState {
	path := m.storePath()
	if path == "" {
		return storedState{Schema: storeSchema, Harnesses: map[string]storedHarnessEntry{}}
	}
	data, err := privatefs.ReadFile(path, maxStoreBytes)
	if err != nil {
		return storedState{Schema: storeSchema, Harnesses: map[string]storedHarnessEntry{}}
	}
	var state storedState
	if json.Unmarshal(data, &state) != nil || state.Harnesses == nil {
		return storedState{Schema: storeSchema, Harnesses: map[string]storedHarnessEntry{}}
	}
	return state
}

func (m *Manager) writeStore(state storedState) error {
	path := m.storePath()
	if path == "" {
		return &HarnessError{Code: CodeProbeFailed, Message: "Computer state directory is not configured."}
	}
	state.Schema = storeSchema
	if state.Harnesses == nil {
		state.Harnesses = map[string]storedHarnessEntry{}
	}
	encoded, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return err
	}
	encoded = append(encoded, '\n')
	return privatefs.WriteFile(path, encoded, false)
}

func (m *Manager) activeSpecs(state storedState) []Spec {
	localSpecs := LoadLocalManifests(m.harnessesDir)
	present := make(map[string]bool, len(localSpecs))
	for _, s := range localSpecs {
		present[s.ID] = true
	}
	var specs []Spec
	for _, b := range BuiltinSpecs() {
		if present[b.ID] {
			continue
		}
		if _, configured := state.Harnesses[b.ID]; configured {
			specs = append(specs, b)
		}
	}
	specs = append(specs, localSpecs...)
	sort.Slice(specs, func(i, j int) bool {
		if specs[i].Source != specs[j].Source {
			return specs[i].Source == "builtin"
		}
		return specs[i].ID < specs[j].ID
	})
	return specs
}

func (m *Manager) lookupSpecForConfigure(harnessID string, state storedState) *Spec {
	for _, spec := range m.activeSpecs(state) {
		if spec.ID == harnessID {
			s := spec
			return &s
		}
	}
	for _, spec := range BuiltinSpecs() {
		if spec.ID == harnessID {
			s := spec
			return &s
		}
	}
	return nil
}

func (m *Manager) removeLocalManifestFiles(harnessID string) {
	if m.harnessesDir == "" || !filepath.IsAbs(m.harnessesDir) || !harnessIDPattern.MatchString(harnessID) {
		return
	}
	subDir := filepath.Join(m.harnessesDir, harnessID)
	if rel, err := filepath.Rel(m.harnessesDir, subDir); err == nil && rel == harnessID {
		_ = os.RemoveAll(subDir)
	}
	for _, ext := range []string{".json", ".yaml", ".yml"} {
		_ = os.Remove(filepath.Join(m.harnessesDir, harnessID+ext))
	}
}

func (m *Manager) baseEnvironment() map[string]string {
	if m.baseEnvFn != nil {
		if env := m.baseEnvFn(); env != nil {
			return maps.Clone(env)
		}
	}
	out := map[string]string{}
	for _, entry := range os.Environ() {
		if k, v, ok := strings.Cut(entry, "="); ok {
			out[k] = v
		}
	}
	return out
}

// SplitModelID splits a namespaced `<harnessID>/<rawModelID>` model identifier.
func SplitModelID(model string) (harnessID, rawModel string, ok bool) {
	h, r, found := strings.Cut(strings.TrimSpace(model), "/")
	if !found || !harnessIDPattern.MatchString(h) || strings.TrimSpace(r) == "" {
		return "", "", false
	}
	return h, strings.TrimSpace(r), true
}

// ResolveModelExecution resolves the trusted binary, argv, isolated environment,
// and raw model ID for a namespaced `<harnessID>/<rawModelID>` model (or the
// default ready harness when model is empty or `"acp-default"`).
func (m *Manager) ResolveModelExecution(model string, baseEnv map[string]string) (Execution, bool) {
	if m == nil {
		return Execution{}, false
	}
	m.cacheMu.Lock()
	activeSnapshot := maps.Clone(m.active)
	m.cacheMu.Unlock()

	trimmed := strings.TrimSpace(model)
	var chosen resolvedHarness
	var rawModel string
	if trimmed == "" || trimmed == "acp-default" {
		ids := make([]string, 0, len(activeSnapshot))
		for id := range activeSnapshot {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		found := false
		for _, id := range ids {
			item := activeSnapshot[id]
			if item.enabled && item.installed && item.diagnostic.Status == "ready" && len(item.diagnostic.Models) > 0 {
				chosen = item
				_, rawModel, _ = SplitModelID(item.diagnostic.Models[0].ID)
				for _, dm := range item.diagnostic.Models {
					if dm.IsDefault != nil && *dm.IsDefault {
						_, rawModel, _ = SplitModelID(dm.ID)
						break
					}
				}
				found = true
				break
			}
		}
		if !found {
			return Execution{}, false
		}
	} else {
		harnessID, parsedModel, ok := SplitModelID(trimmed)
		if !ok {
			return Execution{}, false
		}
		item, exists := activeSnapshot[harnessID]
		if !exists || !item.enabled || !item.installed || item.executablePath == "" {
			return Execution{}, false
		}
		chosen = item
		rawModel = parsedModel
	}

	env := curatedHarnessRuntimeEnv(chosen.spec, augmentHarnessRuntimeEnv(baseEnv))
	for k, v := range chosen.env {
		if !IsForbiddenEnvKey(k) && v != "" {
			env[k] = v
		}
	}
	return Execution{
		HarnessID:      chosen.spec.ID,
		HarnessName:    chosen.spec.Name,
		ExecutablePath: chosen.executablePath,
		EntryPath:      chosen.entryPath,
		LaunchArgs:     slices.Clone(chosen.spec.Args),
		Environment:    env,
		RawModel:       rawModel,
	}, true
}

// Configure updates the persisted `enabled` flag, local trust policy,
// uninstall state, and allowlisted `env` keys for one trusted harness on this
// Computer, probes its live ACP catalog when enabled and installed, and
// returns its redacted diagnostic view.
func (m *Manager) Configure(ctx context.Context, input ConfigureInput) (wire.AcpHarnessDiagnostic, error) {
	if err := ctx.Err(); err != nil {
		return wire.AcpHarnessDiagnostic{}, &HarnessError{Code: CodeProbeFailed, Message: "ACP harness configuration was canceled or expired before it started.", Retryable: true}
	}
	m.writeMu.Lock()
	locked := true
	unlock := func() {
		if locked {
			locked = false
			m.writeMu.Unlock()
		}
	}
	defer unlock()

	harnessID := strings.TrimSpace(input.HarnessID)
	if !harnessIDPattern.MatchString(harnessID) {
		return wire.AcpHarnessDiagnostic{}, &HarnessError{Code: CodeInvalidConfig, Message: "Harness ID is invalid."}
	}

	state := m.readStore()

	if harnessID == LocalPolicyHarnessID {
		if input.AllowUnverified == nil || input.Enabled != nil || input.Uninstall || len(input.EnvEntries) > 0 || len(input.ClearEnvKeys) > 0 {
			return wire.AcpHarnessDiagnostic{}, &HarnessError{Code: CodeInvalidConfig, Message: "Local plugin policy only accepts allow_unverified."}
		}
		wasAllowed := state.AllowUnverified
		state.AllowUnverified = *input.AllowUnverified
		if err := ctx.Err(); err != nil {
			return wire.AcpHarnessDiagnostic{}, &HarnessError{Code: CodeProbeFailed, Message: "Local plugin policy update was canceled or expired before it could be saved.", Retryable: true}
		}
		if err := m.writeStore(state); err != nil {
			return wire.AcpHarnessDiagnostic{}, &HarnessError{Code: CodeProbeFailed, Message: "Could not save local plugin policy on this Computer."}
		}
		m.mutationSeq.Add(1)
		if wasAllowed && !state.AllowUnverified {
			m.cacheMu.Lock()
			for id, item := range m.active {
				if item.spec.Source == "local" {
					_ = native.StopParkedExternalACPResidents(id, "unverified_disabled")
				}
			}
			activeSlice := sortedActiveSlice(m.active)
			m.cacheMu.Unlock()
			m.syncActiveSkills(activeSlice, state.AllowUnverified)
		}
		allowVal := state.AllowUnverified
		onChanged := m.onChanged
		unlock()
		if onChanged != nil {
			onChanged(ctx)
		}
		return wire.AcpHarnessDiagnostic{
			ID:                LocalPolicyHarnessID,
			Name:              "Local plugin execution",
			Source:            "local",
			Enabled:           allowVal,
			Installed:         true,
			Status:            "ready",
			AllowUnverified:   &allowVal,
			AllowedEnv:        []wire.AcpHarnessEnvKeySpec{},
			ConfiguredEnvKeys: []string{},
			Models:            []wire.RuntimeModel{},
		}, nil
	}

	target := m.lookupSpecForConfigure(harnessID, state)
	if target == nil {
		return wire.AcpHarnessDiagnostic{}, &HarnessError{Code: CodeNotFound, Message: fmt.Sprintf("ACP harness %q is not registered on this Computer.", harnessID)}
	}

	if input.Uninstall {
		if input.Enabled != nil || len(input.EnvEntries) > 0 || len(input.ClearEnvKeys) > 0 {
			return wire.AcpHarnessDiagnostic{}, &HarnessError{Code: CodeInvalidConfig, Message: "Uninstall cannot be combined with credential or enable updates."}
		}
		if input.AllowUnverified != nil {
			state.AllowUnverified = *input.AllowUnverified
		}
		delete(state.Harnesses, harnessID)
		if err := ctx.Err(); err != nil {
			return wire.AcpHarnessDiagnostic{}, &HarnessError{Code: CodeProbeFailed, Message: "ACP harness uninstall was canceled or expired before it could be saved.", Retryable: true}
		}
		if err := m.writeStore(state); err != nil {
			return wire.AcpHarnessDiagnostic{}, &HarnessError{Code: CodeProbeFailed, Message: "Could not update ACP harness store on this Computer."}
		}
		m.mutationSeq.Add(1)
		if err := ctx.Err(); err != nil {
			return wire.AcpHarnessDiagnostic{}, &HarnessError{Code: CodeProbeFailed, Message: "ACP harness uninstall was canceled or expired before local files could be removed.", Retryable: true}
		}
		m.removeLocalManifestFiles(harnessID)
		m.invalidateCacheForHarness(harnessID)
		_ = native.StopParkedExternalACPResidents(harnessID, "uninstalled")
		m.cacheMu.Lock()
		delete(m.active, harnessID)
		remaining := sortedActiveSlice(m.active)
		m.cacheMu.Unlock()
		m.syncActiveSkills(remaining, state.AllowUnverified)
		allowVal := state.AllowUnverified
		onChanged := m.onChanged
		unlock()
		if onChanged != nil {
			onChanged(ctx)
		}
		uninstalled := true
		return wire.AcpHarnessDiagnostic{
			ID:                target.ID,
			Name:              target.Name,
			PluginVersion:     target.PluginVersion,
			IconSvg:           target.IconSVG,
			Description:       target.Description,
			Source:            target.Source,
			Enabled:           false,
			Installed:         false,
			Uninstalled:       &uninstalled,
			AllowUnverified:   &allowVal,
			Status:            "not_installed",
			AllowedEnv:        []wire.AcpHarnessEnvKeySpec{},
			ConfiguredEnvKeys: []string{},
			Models:            []wire.RuntimeModel{},
		}, nil
	}

	allowedByKey := make(map[string]EnvKeySpec, len(target.AllowedEnv))
	for _, item := range target.AllowedEnv {
		allowedByKey[item.Key] = item
	}
	for _, entry := range input.EnvEntries {
		key := strings.TrimSpace(entry.Key)
		if IsForbiddenEnvKey(key) {
			return wire.AcpHarnessDiagnostic{}, &HarnessError{Code: CodeInvalidConfig, Message: fmt.Sprintf("Environment variable %q is forbidden.", key)}
		}
		if _, ok := allowedByKey[key]; !ok {
			return wire.AcpHarnessDiagnostic{}, &HarnessError{Code: CodeInvalidConfig, Message: fmt.Sprintf("Environment variable %q is not allowlisted for %s.", key, target.Name)}
		}
	}
	for _, rawKey := range input.ClearEnvKeys {
		key := strings.TrimSpace(rawKey)
		if IsForbiddenEnvKey(key) {
			return wire.AcpHarnessDiagnostic{}, &HarnessError{Code: CodeInvalidConfig, Message: fmt.Sprintf("Environment variable %q is forbidden.", key)}
		}
		if _, ok := allowedByKey[key]; !ok {
			return wire.AcpHarnessDiagnostic{}, &HarnessError{Code: CodeInvalidConfig, Message: fmt.Sprintf("Environment variable %q is not allowlisted for %s.", key, target.Name)}
		}
	}

	if input.AllowUnverified != nil {
		state.AllowUnverified = *input.AllowUnverified
	}
	existing := state.Harnesses[harnessID]
	nextEnv := maps.Clone(existing.Env)
	if nextEnv == nil {
		nextEnv = map[string]string{}
	}
	for _, rawKey := range input.ClearEnvKeys {
		delete(nextEnv, strings.TrimSpace(rawKey))
	}
	submittedCredentials := false
	for _, entry := range input.EnvEntries {
		key := strings.TrimSpace(entry.Key)
		spec := allowedByKey[key]
		cleaned, err := validateEnvValue(spec, entry.Value)
		if err != nil {
			return wire.AcpHarnessDiagnostic{}, err
		}
		if cleaned == "" {
			delete(nextEnv, key)
			continue
		}
		nextEnv[key] = cleaned
		submittedCredentials = true
	}

	enabled := target.DefaultEnabled
	if existing.Enabled != nil {
		enabled = *existing.Enabled
	}
	if input.Enabled != nil {
		enabled = *input.Enabled
	}
	candidate := storedHarnessEntry{
		Enabled: &enabled,
		Env:     nextEnv,
	}

	baseEnv := m.baseEnvironment()
	m.invalidateCacheForHarness(harnessID)
	unlock()
	resolved := m.evaluateHarness(ctx, *target, candidate, state.AllowUnverified, baseEnv, true)
	m.writeMu.Lock()
	locked = true
	if err := ctx.Err(); err != nil {
		return wire.AcpHarnessDiagnostic{}, &HarnessError{Code: CodeProbeFailed, Message: "ACP harness configuration was canceled or expired before it could be saved.", Retryable: true}
	}
	latest := m.readStore()
	target = m.lookupSpecForConfigure(harnessID, latest)
	if target == nil {
		return wire.AcpHarnessDiagnostic{}, &HarnessError{Code: CodeNotFound, Message: fmt.Sprintf("ACP harness %q was removed before its probe completed.", harnessID)}
	}
	if !sameStoredHarnessEntry(existing, latest.Harnesses[harnessID]) {
		return wire.AcpHarnessDiagnostic{}, &HarnessError{Code: CodeProbeFailed, Message: fmt.Sprintf("%s changed while its probe was running; review and retry the configuration.", target.Name), Retryable: true}
	}
	state = latest
	if input.AllowUnverified != nil {
		state.AllowUnverified = *input.AllowUnverified
	}
	if enabled && resolved.installed && submittedCredentials {
		if resolved.diagnostic.Status == "authentication_required" {
			return wire.AcpHarnessDiagnostic{}, &HarnessError{
				Code:    CodeAuthFailed,
				Message: fmt.Sprintf("%s rejected the configured credentials or returned no authorized models.", target.Name),
			}
		}
		if resolved.diagnostic.Status == "error" {
			msg := fmt.Sprintf("%s could not be verified on this Computer.", target.Name)
			if resolved.diagnostic.Error != nil && resolved.diagnostic.Error.Message != "" {
				msg = resolved.diagnostic.Error.Message
			}
			return wire.AcpHarnessDiagnostic{}, &HarnessError{Code: CodeProbeFailed, Message: msg, Retryable: true}
		}
	}

	state.Harnesses[harnessID] = candidate
	if err := m.writeStore(state); err != nil {
		return wire.AcpHarnessDiagnostic{}, &HarnessError{Code: CodeProbeFailed, Message: "Could not save ACP harness configuration on this Computer."}
	}
	m.mutationSeq.Add(1)
	_ = native.StopParkedExternalACPResidents(harnessID, "config_changed")

	m.cacheMu.Lock()
	m.active[harnessID] = resolved
	activeSlice := sortedActiveSlice(m.active)
	m.cacheMu.Unlock()
	m.syncActiveSkills(activeSlice, state.AllowUnverified)

	onChanged := m.onChanged
	unlock()
	if onChanged != nil {
		onChanged(ctx)
	}
	return resolved.diagnostic, nil
}

// Discover evaluates all trusted ACP 1.0 harnesses on this Computer and builds
// the aggregate `type: "acp"` RuntimeDiagnostic.
func (m *Manager) Discover(ctx context.Context, baseEnv map[string]string) provider.RuntimeDiagnostic {
	return m.discoverWithRetry(ctx, baseEnv, 1)
}

func (m *Manager) discoverWithRetry(ctx context.Context, baseEnv map[string]string, retriesLeft int) provider.RuntimeDiagnostic {
	checkedAt := time.Now().UTC()
	if m == nil {
		return provider.RuntimeDiagnostic{
			Type:      "acp",
			Status:    "not_installed",
			Protocol:  "acp",
			CheckedAt: checkedAt,
			Models:    []provider.RuntimeModel{},
			Error:     &provider.DiagnosticError{Code: "RUNTIME_NOT_INSTALLED", Message: "No ACP 1.0 CLI harness is installed"},
		}
	}
	if baseEnv == nil {
		baseEnv = m.baseEnvironment()
	}
	m.writeMu.Lock()
	startSeq := m.mutationSeq.Load()
	state := m.readStore()
	m.writeMu.Unlock()
	allowVal := state.AllowUnverified
	specs := m.activeSpecs(state)
	if len(specs) > 32 {
		specs = specs[:32]
	}

	harnesses := make([]wire.AcpHarnessDiagnostic, 0, len(specs))
	aggregatedModels := make([]provider.RuntimeModel, 0)
	nextActive := make(map[string]resolvedHarness, len(specs))

	anyReady := false
	anyAuthRequired := false
	anyError := false
	var firstError *provider.DiagnosticError
	var firstExec, firstEntry, firstVersion string
	defaultAssigned := false

	resolvedList := make([]resolvedHarness, 0, len(specs))
	for _, spec := range specs {
		entry := state.Harnesses[spec.ID]
		resolved := m.evaluateHarness(ctx, spec, entry, state.AllowUnverified, baseEnv, false)
		nextActive[spec.ID] = resolved
		resolvedList = append(resolvedList, resolved)
		harnesses = append(harnesses, resolved.diagnostic)
		if spec.Command == "" || !resolved.enabled || !resolved.installed {
			continue
		}
		if firstExec == "" && resolved.executablePath != "" {
			firstExec = resolved.executablePath
			firstEntry = resolved.entryPath
			firstVersion = resolved.diagnostic.Version
		}
		switch resolved.diagnostic.Status {
		case "ready":
			anyReady = true
			if resolved.executablePath != "" {
				firstExec = resolved.executablePath
				firstEntry = resolved.entryPath
				firstVersion = resolved.diagnostic.Version
			}
			for _, wm := range resolved.diagnostic.Models {
				rm := provider.RuntimeModel{
					ID:                     wm.ID,
					Label:                  wm.Label,
					AllowedReasoningEffort: slices.Clone(wm.AllowedReasoningEffort),
					DefaultReasoningEffort: wm.DefaultReasoningEffort,
					Link:                   "api",
				}
				if wm.ContextWindow != nil && *wm.ContextWindow > 0 {
					rm.ContextWindow = int(*wm.ContextWindow)
				}
				if !defaultAssigned && wm.IsDefault != nil && *wm.IsDefault {
					rm.IsDefault = true
					defaultAssigned = true
				}
				aggregatedModels = append(aggregatedModels, rm)
			}
		case "authentication_required":
			anyAuthRequired = true
			if firstError == nil && resolved.diagnostic.Error != nil {
				firstError = &provider.DiagnosticError{Code: resolved.diagnostic.Error.Code, Message: resolved.diagnostic.Error.Message}
			}
		case "error", "incompatible":
			anyError = true
			if firstError == nil && resolved.diagnostic.Error != nil {
				firstError = &provider.DiagnosticError{Code: resolved.diagnostic.Error.Code, Message: resolved.diagnostic.Error.Message}
			}
		}
	}
	if len(aggregatedModels) > 100 {
		aggregatedModels = aggregatedModels[:100]
	}
	if !defaultAssigned && len(aggregatedModels) > 0 {
		aggregatedModels[0].IsDefault = true
	}

	m.writeMu.Lock()
	if m.mutationSeq.Load() != startSeq {
		m.writeMu.Unlock()
		if retriesLeft > 0 && ctx.Err() == nil {
			return m.discoverWithRetry(ctx, baseEnv, retriesLeft-1)
		}
	} else {
		m.cacheMu.Lock()
		m.active = nextActive
		m.cacheMu.Unlock()
		m.syncActiveSkills(resolvedList, state.AllowUnverified)
		m.writeMu.Unlock()
	}

	diag := provider.RuntimeDiagnostic{
		Type:            "acp",
		Protocol:        "acp",
		CheckedAt:       checkedAt,
		Version:         firstVersion,
		Models:          aggregatedModels,
		Harnesses:       harnesses,
		AllowUnverified: &allowVal,
		ExecutablePath:  firstExec,
		EntryPath:       firstEntry,
	}
	switch {
	case anyReady:
		diag.Status = "ready"
	case anyAuthRequired:
		diag.Status = "authentication_required"
		if firstError != nil {
			diag.Error = firstError
		} else {
			diag.Error = &provider.DiagnosticError{
				Code:    "RUNTIME_AUTHENTICATION_REQUIRED",
				Message: "Configure an API key for the installed ACP harness in Settings > Plugins",
			}
		}
	case anyError:
		diag.Status = "error"
		if firstError != nil {
			diag.Error = firstError
		} else {
			diag.Error = &provider.DiagnosticError{
				Code:    "RUNTIME_DIAGNOSTIC_FAILED",
				Message: "ACP harness probe failed",
			}
		}
	default:
		diag.Status = "not_installed"
		diag.Error = &provider.DiagnosticError{
			Code:    "RUNTIME_NOT_INSTALLED",
			Message: "No enabled ACP 1.0 CLI harness is installed on this Computer",
		}
	}
	return diag
}

func (m *Manager) invalidateCacheForHarness(harnessID string) {
	m.cacheMu.Lock()
	m.cacheGeneration++
	for k := range m.cache {
		if k.harnessID == harnessID {
			delete(m.cache, k)
		}
	}
	for k := range m.connectorCache {
		if k.pluginID == harnessID {
			delete(m.connectorCache, k)
		}
	}
	m.cacheMu.Unlock()
}

func specCapabilities(spec Spec) []string {
	caps := make([]string, 0, 3)
	if spec.Command != "" {
		caps = append(caps, "runtime")
	}
	if len(spec.Connectors) > 0 {
		caps = append(caps, "connector")
	}
	if len(spec.Skills) > 0 {
		caps = append(caps, "skill")
	}
	return caps
}

func wirePluginSkills(skills []SkillSpec) []wire.AcpPluginSkill {
	if len(skills) == 0 {
		return nil
	}
	out := make([]wire.AcpPluginSkill, 0, len(skills))
	for _, s := range skills {
		var hasScripts *bool
		if s.HasScripts {
			v := true
			hasScripts = &v
		}
		out = append(out, wire.AcpPluginSkill{
			Name:        s.Name,
			Description: s.Description,
			HasScripts:  hasScripts,
		})
	}
	return out
}

func (m *Manager) evaluateHarness(
	ctx context.Context,
	spec Spec,
	stored storedHarnessEntry,
	allowUnverified bool,
	baseEnv map[string]string,
	forceLive bool,
) resolvedHarness {
	enabled := spec.DefaultEnabled
	if stored.Enabled != nil {
		enabled = *stored.Enabled
	}
	allowedSet := make(map[string]bool, len(spec.AllowedEnv))
	allowedWire := make([]wire.AcpHarnessEnvKeySpec, 0, len(spec.AllowedEnv))
	for _, item := range spec.AllowedEnv {
		allowedSet[item.Key] = true
		var reqPtr *bool
		if item.Required {
			req := true
			reqPtr = &req
		}
		allowedWire = append(allowedWire, wire.AcpHarnessEnvKeySpec{
			Key:         item.Key,
			Label:       item.Label,
			Secret:      item.Secret,
			Required:    reqPtr,
			Placeholder: item.Placeholder,
		})
	}

	filteredEnv := map[string]string{}
	configuredKeys := make([]string, 0, len(stored.Env))
	for k, v := range stored.Env {
		if allowedSet[k] && !IsForbiddenEnvKey(k) && strings.TrimSpace(v) != "" {
			filteredEnv[k] = v
			configuredKeys = append(configuredKeys, k)
		}
	}
	sort.Strings(configuredKeys)

	mergedEnv := curatedHarnessRuntimeEnv(spec, augmentHarnessRuntimeEnv(baseEnv))
	for k, v := range filteredEnv {
		mergedEnv[k] = v
	}
	credEnv := mergedEnv
	if spec.Source == "local" {
		credEnv = filteredEnv
	}
	envDigest := digestEnvForHarness(spec, credEnv)
	resolvedConns := m.evaluateConnectors(ctx, spec, enabled, allowUnverified, filteredEnv, mergedEnv, envDigest, forceLive)
	var wireConns []wire.AcpPluginConnector
	if len(resolvedConns) > 0 {
		wireConns = make([]wire.AcpPluginConnector, 0, len(resolvedConns))
		for _, rc := range resolvedConns {
			wireConns = append(wireConns, rc.diagnostic)
		}
	}

	hasRuntime := spec.Command != ""
	var entryPath, execPath string
	var modUnixNs int64
	installed := true
	if hasRuntime {
		entryPath, execPath, modUnixNs = findHarnessExecutable(spec, m.harnessesDir, baseEnv)
		installed = execPath != ""
	} else if len(spec.Connectors) > 0 {
		for _, conn := range spec.Connectors {
			if conn.Transport == "stdio" {
				if _, p, _ := findCommandExecutable(conn.Command, spec.ID, m.harnessesDir, mergedEnv, spec.Source != "builtin"); p == "" {
					installed = false
					break
				}
			}
		}
	}
	allowCopy := allowUnverified

	out := resolvedHarness{
		spec:           spec,
		enabled:        enabled,
		installed:      installed,
		executablePath: execPath,
		entryPath:      entryPath,
		env:            filteredEnv,
		connectors:     resolvedConns,
		diagnostic: wire.AcpHarnessDiagnostic{
			ID:                spec.ID,
			Name:              spec.Name,
			PluginVersion:     spec.PluginVersion,
			IconSvg:           spec.IconSVG,
			Description:       spec.Description,
			Source:            spec.Source,
			Enabled:           enabled,
			Installed:         installed,
			AllowUnverified:   &allowCopy,
			AllowedEnv:        allowedWire,
			ConfiguredEnvKeys: configuredKeys,
			Models:            []wire.RuntimeModel{},
			Capabilities:      specCapabilities(spec),
			Skills:            wirePluginSkills(spec.Skills),
			Connectors:        wireConns,
			InstallHint:       spec.InstallHint,
			DocsURL:           spec.DocsURL,
		},
	}

	if !hasRuntime {
		if !enabled {
			out.diagnostic.Status = "not_installed"
			out.diagnostic.Error = &wire.AcpHarnessDiagnosticError{
				Code:    "RUNTIME_NOT_INSTALLED",
				Message: fmt.Sprintf("%s is disabled on this Computer", spec.Name),
			}
			return out
		}
		anyScriptSkill := false
		for _, s := range spec.Skills {
			if s.HasScripts {
				anyScriptSkill = true
				break
			}
		}
		if spec.Source == "local" && anyScriptSkill && !allowUnverified {
			out.diagnostic.Status = "error"
			out.diagnostic.Error = &wire.AcpHarnessDiagnosticError{
				Code:    "RUNTIME_DIAGNOSTIC_FAILED",
				Message: "Enable 'Allow unverified local plugins' in Settings > Plugins to run script-bearing skills.",
			}
			return out
		}
		if len(resolvedConns) > 0 {
			connReady := false
			connAuth := false
			connErr := false
			var connMsg string
			for _, rc := range resolvedConns {
				switch rc.status {
				case "ready":
					connReady = true
				case "authentication_required":
					connAuth = true
					if connMsg == "" {
						connMsg = rc.diagnostic.Message
					}
				case "error":
					connErr = true
					if connMsg == "" {
						connMsg = rc.diagnostic.Message
					}
				}
			}
			switch {
			case connReady && !connAuth && !connErr:
				out.diagnostic.Status = "ready"
			case connAuth:
				out.diagnostic.Status = "authentication_required"
				out.diagnostic.Error = &wire.AcpHarnessDiagnosticError{
					Code:    "RUNTIME_AUTHENTICATION_REQUIRED",
					Message: clipString(connMsg, 240),
				}
			case connErr:
				out.diagnostic.Status = "error"
				out.diagnostic.Error = &wire.AcpHarnessDiagnosticError{
					Code:    "RUNTIME_DIAGNOSTIC_FAILED",
					Message: clipString(connMsg, 240),
				}
			case connReady:
				out.diagnostic.Status = "ready"
			default:
				out.diagnostic.Status = "not_installed"
				out.diagnostic.Error = &wire.AcpHarnessDiagnosticError{
					Code:    "RUNTIME_NOT_INSTALLED",
					Message: fmt.Sprintf("%s is not installed on this Computer", spec.Name),
				}
			}
			return out
		}
		out.diagnostic.Status = "ready"
		return out
	}

	if spec.Source == "local" && !allowUnverified {
		out.executablePath = ""
		out.entryPath = ""
		if !enabled {
			out.diagnostic.Status = "not_installed"
			out.diagnostic.Error = &wire.AcpHarnessDiagnosticError{
				Code:    "RUNTIME_NOT_INSTALLED",
				Message: fmt.Sprintf("%s is disabled on this Computer", spec.Name),
			}
			return out
		}
		out.diagnostic.Status = "error"
		out.diagnostic.Error = &wire.AcpHarnessDiagnosticError{
			Code:    "RUNTIME_DIAGNOSTIC_FAILED",
			Message: "Enable 'Allow unverified local plugins' in Settings > Plugins to run this plugin.",
		}
		return out
	}
	if !installed {
		out.diagnostic.Status = "not_installed"
		out.diagnostic.Error = &wire.AcpHarnessDiagnosticError{
			Code:    "RUNTIME_NOT_INSTALLED",
			Message: fmt.Sprintf("%s is not installed on this Computer", spec.Name),
		}
		return out
	}

	if !enabled {
		out.diagnostic.Status = "not_installed"
		out.diagnostic.Error = &wire.AcpHarnessDiagnosticError{
			Code:    "RUNTIME_NOT_INSTALLED",
			Message: fmt.Sprintf("%s is disabled on this Computer", spec.Name),
		}
		return out
	}

	if !specHasConfiguredCredential(spec, credEnv) {
		out.diagnostic.Status = "authentication_required"
		out.diagnostic.Error = &wire.AcpHarnessDiagnosticError{
			Code:    "RUNTIME_AUTHENTICATION_REQUIRED",
			Message: fmt.Sprintf("Configure an API key for %s in Settings > Plugins", spec.Name),
		}
		return out
	}

	key := probeCacheKey{
		harnessID:  spec.ID,
		executable: execPath,
		modUnixNs:  modUnixNs,
		envDigest:  envDigest,
	}
	m.cacheMu.Lock()
	generation := m.cacheGeneration
	if !forceLive {
		cached, ok := m.cache[key]
		m.cacheMu.Unlock()
		if ok {
			applyProbeToDiagnostic(&out.diagnostic, spec, cached)
			return out
		}
	} else {
		m.cacheMu.Unlock()
	}

	probed := m.runProbe(ctx, spec, execPath, mergedEnv, forceLive)
	if probed.status == "ready" || probed.status == "authentication_required" {
		m.cacheMu.Lock()
		if forceLive || generation == m.cacheGeneration {
			if forceLive {
				m.cacheGeneration++
			}
			m.cache[key] = probed
		}
		m.cacheMu.Unlock()
	}
	applyProbeToDiagnostic(&out.diagnostic, spec, probed)
	return out
}

func applyProbeToDiagnostic(diag *wire.AcpHarnessDiagnostic, spec Spec, probed cachedProbe) {
	diag.Version = probed.version
	diag.Status = probed.status
	if probed.errCode != "" && probed.errMsg != "" {
		diag.Error = &wire.AcpHarnessDiagnosticError{
			Code:    probed.errCode,
			Message: clipString(probed.errMsg, 240),
		}
	}
	if probed.status != "ready" {
		diag.Models = []wire.RuntimeModel{}
		return
	}
	cappedModels := probed.models
	if len(cappedModels) > 100 {
		cappedModels = cappedModels[:100]
	}
	models := make([]wire.RuntimeModel, 0, len(cappedModels))
	for _, rm := range cappedModels {
		var winPtr *uint64
		if rm.ContextWindow > 0 {
			w := uint64(rm.ContextWindow)
			winPtr = &w
		}
		var defPtr *bool
		if rm.IsDefault {
			d := true
			defPtr = &d
		}
		efforts := rm.AllowedReasoningEffort
		if efforts == nil {
			efforts = []string{}
		}
		models = append(models, wire.RuntimeModel{
			ID:                     spec.ID + "/" + rm.ID,
			Label:                  spec.Name + " · " + rm.Label,
			AllowedReasoningEffort: efforts,
			DefaultReasoningEffort: rm.DefaultReasoningEffort,
			ContextWindow:          winPtr,
			Link:                   "api",
			IsDefault:              defPtr,
		})
	}
	diag.Models = models
}

func (m *Manager) runProbe(ctx context.Context, spec Spec, execPath string, env map[string]string, interactive bool) cachedProbe {
	version := probeExecutableVersion(ctx, execPath, env)

	interactiveWorkBuddy := interactive && spec.Source == "builtin" && spec.ID == "workbuddy"
	probeTimeout := m.probeTimeout
	if interactiveWorkBuddy {
		probeTimeout = workBuddyAuthProbeTimeout
	}
	probeCtx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	inv := native.NewInvocation(execPath, nil).WithEnvironment(env)
	probe, err := native.ProbeACPCatalog(probeCtx, inv, native.ACPProbeOptions{
		ProviderID:               spec.ID,
		DisplayName:              spec.Name,
		Args:                     spec.Args,
		TempBase:                 m.tempBase,
		InteractiveWorkBuddyAuth: interactiveWorkBuddy,
	})
	if err != nil {
		msg := fmt.Sprintf("%s ACP handshake failed", spec.Name)
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(probeCtx.Err(), context.DeadlineExceeded) {
			msg = fmt.Sprintf("%s ACP probe timed out", spec.Name)
		}
		slog.Warn("acp_harness.probe_failed", "harness_id", spec.ID, "error", redact.Text(err.Error()))
		return cachedProbe{
			version: version,
			status:  "error",
			errCode: "RUNTIME_DIAGNOSTIC_FAILED",
			errMsg:  msg,
		}
	}
	if probe.AuthenticationRequired {
		return cachedProbe{
			version: version,
			status:  "authentication_required",
			errCode: "RUNTIME_AUTHENTICATION_REQUIRED",
			errMsg:  fmt.Sprintf("Sign in or configure an API key for %s", spec.Name),
		}
	}
	if len(probe.Models.Models) == 0 {
		return cachedProbe{
			version: version,
			status:  "authentication_required",
			errCode: "RUNTIME_AUTHENTICATION_REQUIRED",
			errMsg:  fmt.Sprintf("%s returned no authorized models; check your API key", spec.Name),
		}
	}
	if spec.RequireLabeled && !specHasCustomURL(spec, env) {
		hasLabeled := false
		for _, m := range probe.Models.Models {
			if m.Label != "" && m.Label != m.ID {
				hasLabeled = true
				break
			}
		}
		if !hasLabeled {
			return cachedProbe{
				version: version,
				status:  "authentication_required",
				errCode: "RUNTIME_AUTHENTICATION_REQUIRED",
				errMsg:  fmt.Sprintf("%s credentials could not be verified; check your API key", spec.Name),
			}
		}
	}

	models := make([]provider.RuntimeModel, 0, len(probe.Models.Models))
	for _, m := range probe.Models.Models {
		var allowed []string
		var defEffort string
		if m.Effort != nil {
			for _, opt := range m.Effort.Options {
				if opt.Value != "" && !slices.Contains(allowed, opt.Value) {
					allowed = append(allowed, opt.Value)
				}
			}
			defEffort = m.Effort.Default
		}
		label := strings.TrimSpace(m.Label)
		if label == "" {
			label = m.ID
		}
		models = append(models, provider.RuntimeModel{
			ID:                     m.ID,
			Label:                  label,
			AllowedReasoningEffort: allowed,
			DefaultReasoningEffort: defEffort,
			ContextWindow:          m.ContextWindow,
			Link:                   "api",
			IsDefault:              m.Default,
		})
	}
	return cachedProbe{
		version: version,
		status:  "ready",
		models:  models,
	}
}

func probeExecutableVersion(parent context.Context, execPath string, env map[string]string) string {
	ctx, cancel := context.WithTimeout(parent, defaultVersionTimeout)
	defer cancel()
	inv := native.NewInvocation(execPath, nil).WithEnvironment(env)
	cmd := exec.CommandContext(ctx, inv.Program, inv.Args("--version")...)
	cmd.Env = inv.Env
	var out bytes.Buffer
	cmd.Stdout = &out
	process.Prepare(cmd)
	if err := cmd.Run(); err != nil {
		return ""
	}
	line, _, _ := strings.Cut(strings.TrimSpace(out.String()), "\n")
	return clipString(strings.TrimSpace(redact.Text(line)), 120)
}

func sortedActiveSlice(active map[string]resolvedHarness) []resolvedHarness {
	out := make([]resolvedHarness, 0, len(active))
	for _, item := range active {
		out = append(out, item)
	}
	slices.SortFunc(out, func(a, b resolvedHarness) int {
		return strings.Compare(a.spec.ID, b.spec.ID)
	})
	return out
}

func findHarnessExecutable(spec Spec, harnessesDir string, env map[string]string) (entryPath, resolvedPath string, modUnixNs int64) {
	if spec.Source == "builtin" && spec.ID == "workbuddy" {
		if override := strings.TrimSpace(env["LINGER_WORKBUDDY_PATH"]); override != "" {
			if !filepath.IsAbs(override) {
				return "", "", 0
			}
			return provider.ResolveHarnessExecutable(override, env)
		}
		if entry, resolved, mod := provider.ResolveHarnessExecutable(spec.Command, env); resolved != "" {
			return entry, resolved, mod
		}
		if runtime.GOOS == "darwin" {
			candidates := []string{"/Applications/WorkBuddy.app/Contents/Resources/app.asar.unpacked/cli/bin/codebuddy"}
			if home := strings.TrimSpace(env["HOME"]); filepath.IsAbs(home) {
				candidates = append(candidates, filepath.Join(home, "Applications", "WorkBuddy.app", "Contents", "Resources", "app.asar.unpacked", "cli", "bin", "codebuddy"))
			}
			for _, candidate := range candidates {
				if entry, resolved, mod := provider.ResolveHarnessExecutable(candidate, env); resolved != "" {
					return entry, resolved, mod
				}
			}
		}
		return "", "", 0
	}
	return findCommandExecutable(spec.Command, spec.ID, harnessesDir, env, spec.Source != "builtin")
}

func findCommandExecutable(rawCommand, pluginID, harnessesDir string, env map[string]string, allowBundledBin bool) (entryPath, resolvedPath string, modUnixNs int64) {
	if entry, resolved, mod := provider.ResolveHarnessExecutable(rawCommand, env); resolved != "" {
		return entry, resolved, mod
	}
	command := strings.TrimSpace(rawCommand)
	if command == "" || filepath.IsAbs(command) || strings.TrimSpace(harnessesDir) == "" || !filepath.IsAbs(harnessesDir) {
		return "", "", 0
	}
	pluginDir := filepath.Join(harnessesDir, pluginID)
	var candidates []string
	if runtime.GOOS == "windows" {
		if allowBundledBin {
			candidates = append(candidates,
				filepath.Join(pluginDir, "bin", command+".exe"),
				filepath.Join(pluginDir, "bin", command+".cmd"),
				filepath.Join(pluginDir, "bin", command),
			)
		}
		candidates = append(candidates,
			filepath.Join(pluginDir, "runtime", "node_modules", ".bin", command+".cmd"),
			filepath.Join(pluginDir, "runtime", "node_modules", ".bin", command+".exe"),
			filepath.Join(pluginDir, "runtime", "node_modules", ".bin", command),
		)
	} else {
		if allowBundledBin {
			candidates = append(candidates, filepath.Join(pluginDir, "bin", command))
		}
		candidates = append(candidates, filepath.Join(pluginDir, "runtime", "node_modules", ".bin", command))
	}
	for _, candidate := range candidates {
		resolved, err := filepath.EvalSymlinks(candidate)
		if err != nil {
			continue
		}
		info, statErr := os.Stat(resolved)
		if statErr != nil || !info.Mode().IsRegular() {
			continue
		}
		if runtime.GOOS != "windows" && info.Mode().Perm()&0o111 == 0 {
			continue
		}
		return candidate, resolved, info.ModTime().UnixNano()
	}
	return "", "", 0
}

func curatedHarnessRuntimeEnv(spec Spec, baseEnv map[string]string) map[string]string {
	if spec.Source != "builtin" || spec.ID != "workbuddy" {
		return baseEnv
	}
	env := maps.Clone(baseEnv)
	if env == nil {
		env = map[string]string{}
	}
	// The installed WorkBuddy Lite bundle requires this process-local selector.
	// It is fixed by the curated spec, never accepted from a manifest or Room.
	env["CODEBUDDY_FORCE_LITE_WB_BUNDLE"] = "1"
	return env
}

func augmentHarnessRuntimeEnv(baseEnv map[string]string) map[string]string {
	env := maps.Clone(baseEnv)
	if env == nil {
		env = map[string]string{}
	}
	toolsNode := strings.TrimSpace(env["LINGER_TOOLS_NODE_PATH"])
	if filepath.IsAbs(toolsNode) {
		if info, err := os.Stat(toolsNode); err == nil && info.Mode().IsRegular() {
			nodeDir := filepath.Dir(toolsNode)
			entries := filepath.SplitList(env["PATH"])
			if !slices.Contains(entries, nodeDir) {
				if env["PATH"] == "" {
					env["PATH"] = nodeDir
				} else {
					env["PATH"] = env["PATH"] + string(os.PathListSeparator) + nodeDir
				}
			}
		}
	}
	return env
}

func digestEnvForHarness(spec Spec, env map[string]string) string {
	h := sha256.New()
	for _, item := range spec.AllowedEnv {
		_, _ = h.Write([]byte(item.Key))
		_, _ = h.Write([]byte{0})
		_, _ = h.Write([]byte(env[item.Key]))
		_, _ = h.Write([]byte{0})
	}
	if spec.ID == "dsh" {
		home := strings.TrimSpace(env["HOME"])
		if home == "" {
			home = strings.TrimSpace(env["USERPROFILE"])
		}
		if filepath.IsAbs(home) {
			if info, err := os.Stat(filepath.Join(home, ".dsh", ".credentials.yaml")); err == nil {
				_, _ = fmt.Fprintf(h, "dsh-cred:%d:%d\x00", info.Size(), info.ModTime().UnixNano())
			}
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

func clipString(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	return strings.TrimSpace(s[:limit])
}
