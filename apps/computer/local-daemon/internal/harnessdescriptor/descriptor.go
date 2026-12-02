// Package harnessdescriptor loads and validates Computer-local user-registered
// custom Runtime harness descriptors from <linger-home>/harnesses/*.json.
// Descriptors are strictly host-local and never loaded from a Room, workspace
// repository, or remote payload.
package harnessdescriptor

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// ProtocolACP is the Agent Client Protocol over JSON-RPC 2.0 stdio.
const ProtocolACP = "acp"

// Supported authentication modes declared by a custom harness descriptor.
const (
	AuthOwnLogin = "own-login"
	AuthAPIKey   = "api-key"
)

// Default ACP config option identifiers used when a descriptor omits them.
const (
	DefaultModelConfigOption = "model"
	DefaultModeConfigOption  = "mode"
)

// Environment variable names consulted for the Computer-local harness
// descriptor directory.
const (
	HarnessDirEnv = "LINGER_HARNESS_DIR"
	LingerHomeEnv = "LINGER_HOME"
)

// MaxDescriptorBytes bounds the size of one descriptor JSON file on disk.
const MaxDescriptorBytes = 256 * 1024

const (
	maxLabelRunes    = 120
	maxModelRunes    = 160
	maxEffortLen     = 20
	maxContextWindow = 100_000_000
)

// Warning codes emitted when a harness descriptor file or directory is skipped.
const (
	WarnDirInvalid          = "HARNESS_DIR_INVALID"
	WarnDirUnreadable       = "HARNESS_DIR_UNREADABLE"
	WarnFileUnsafe          = "HARNESS_FILE_UNSAFE"
	WarnFileTooLarge        = "HARNESS_FILE_TOO_LARGE"
	WarnFileUnreadable      = "HARNESS_FILE_UNREADABLE"
	WarnJSONInvalid         = "HARNESS_JSON_INVALID"
	WarnIDInvalid           = "HARNESS_ID_INVALID"
	WarnIDCollision         = "HARNESS_ID_COLLISION"
	WarnIDDuplicate         = "HARNESS_ID_DUPLICATE"
	WarnNameInvalid         = "HARNESS_NAME_INVALID"
	WarnProtocolUnsupported = "HARNESS_PROTOCOL_UNSUPPORTED"
	WarnCommandInvalid      = "HARNESS_COMMAND_INVALID"
	WarnArgsInvalid         = "HARNESS_ARGS_INVALID"
	WarnEnvInvalid          = "HARNESS_ENV_INVALID"
	WarnQuirksInvalid       = "HARNESS_QUIRKS_INVALID"
)

// ValidationError describes why a custom harness descriptor failed validation.
type ValidationError struct {
	Code    string
	Message string
}

func (e *ValidationError) Error() string {
	return e.Message
}

// IsBuiltinID reports whether id is reserved for a built-in Linger Runtime.
func IsBuiltinID(id string) bool {
	switch id {
	case "claude", "codex", "pi", "antigravity":
		return true
	default:
		return false
	}
}

// IsValidID reports whether id matches the strict lowercase runtime slug
// grammar: ^[a-z][a-z0-9_-]{1,31}$ (length 2..32).
func IsValidID(id string) bool {
	if len(id) < 2 || len(id) > 32 {
		return false
	}
	if id[0] < 'a' || id[0] > 'z' {
		return false
	}
	for i := 1; i < len(id); i++ {
		c := id[i]
		if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '_' || c == '-' {
			continue
		}
		return false
	}
	return true
}

// PathEnvVar returns the LINGER_<UPPER_ID>_PATH environment variable name for
// any valid built-in or custom Runtime ID, mapping hyphens to underscores.
func PathEnvVar(id string) (string, bool) {
	if !IsValidID(id) {
		return "", false
	}
	normalized := strings.ToUpper(strings.ReplaceAll(id, "-", "_"))
	return "LINGER_" + normalized + "_PATH", true
}

// StaticModel describes one statically declared model entry in a custom
// harness descriptor. JSON decoding accepts either a plain model ID string or
// an object with id and optional metadata.
type StaticModel struct {
	ID            string   `json:"id"`
	Label         string   `json:"label,omitempty"`
	Default       bool     `json:"default,omitempty"`
	ContextWindow int      `json:"contextWindow,omitempty"`
	Efforts       []string `json:"efforts,omitempty"`
	DefaultEffort string   `json:"defaultEffort,omitempty"`
}

// UnmarshalJSON accepts either a JSON string ("provider/model") or a full
// StaticModel JSON object.
func (m *StaticModel) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return errors.New("static model entry is empty")
	}
	if trimmed[0] == '"' {
		var id string
		if err := json.Unmarshal(trimmed, &id); err != nil {
			return err
		}
		*m = StaticModel{ID: id}
		return nil
	}
	type staticModelAlias StaticModel
	var decoded staticModelAlias
	decoder := json.NewDecoder(bytes.NewReader(trimmed))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&decoded); err != nil {
		return err
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return errors.New("static model entry contains trailing JSON data")
	}
	*m = StaticModel(decoded)
	return nil
}

// Equal reports whether two StaticModel entries carry identical fields.
func (m StaticModel) Equal(other StaticModel) bool {
	return m.ID == other.ID &&
		m.Label == other.Label &&
		m.Default == other.Default &&
		m.ContextWindow == other.ContextWindow &&
		m.DefaultEffort == other.DefaultEffort &&
		slices.Equal(m.Efforts, other.Efforts)
}

// Quirks describes protocol and option variations for a custom ACP harness.
type Quirks struct {
	// CancelAsNotification sends session/cancel as a JSON-RPC notification
	// without an "id" field rather than a JSON-RPC request. Required by
	// opencode acp, which answers session/cancel requests with -32601.
	CancelAsNotification bool `json:"cancelAsNotification,omitempty"`
	// Auth declares how the harness authenticates: "own-login" (default) or
	// "api-key".
	Auth string `json:"auth,omitempty"`
	// ModelConfigOption is the session/set_config_option configId used to
	// select a model. Defaults to "model".
	ModelConfigOption string `json:"modelConfigOption,omitempty"`
	// ModeConfigOption is the session/set_config_option configId used to
	// select an operating mode. Defaults to "mode".
	ModeConfigOption string `json:"modeConfigOption,omitempty"`
	// Mode optionally selects an ACP mode value via ModeConfigOption when a
	// session starts.
	Mode string `json:"mode,omitempty"`
	// ReasoningConfigOption optionally names the session/set_config_option
	// configId for reasoning/thinking effort selection.
	ReasoningConfigOption string `json:"reasoningConfigOption,omitempty"`
	// Models optionally lists static models advertised for this harness.
	Models []StaticModel `json:"models,omitempty"`
}

// Equal reports whether two Quirks structs carry identical values.
func (q Quirks) Equal(other Quirks) bool {
	return q.CancelAsNotification == other.CancelAsNotification &&
		q.Auth == other.Auth &&
		q.ModelConfigOption == other.ModelConfigOption &&
		q.ModeConfigOption == other.ModeConfigOption &&
		q.Mode == other.Mode &&
		q.ReasoningConfigOption == other.ReasoningConfigOption &&
		slices.EqualFunc(q.Models, other.Models, StaticModel.Equal)
}

// Descriptor is one Computer-local user-registered custom Runtime harness.
type Descriptor struct {
	Schema     string            `json:"$schema,omitempty"`
	ID         string            `json:"id"`
	Name       string            `json:"name"`
	Protocol   string            `json:"protocol"`
	Command    string            `json:"command"`
	Args       []string          `json:"args,omitempty"`
	Env        map[string]string `json:"env,omitempty"`
	Quirks     Quirks            `json:"quirks,omitempty"`
	SourcePath string            `json:"-"`
}

// EffectiveModelConfigOption returns the model config option ID, defaulting to
// "model" when unset.
func (d Descriptor) EffectiveModelConfigOption() string {
	if d.Quirks.ModelConfigOption != "" {
		return d.Quirks.ModelConfigOption
	}
	return DefaultModelConfigOption
}

// EffectiveModeConfigOption returns the mode config option ID, defaulting to
// "mode" when unset.
func (d Descriptor) EffectiveModeConfigOption() string {
	if d.Quirks.ModeConfigOption != "" {
		return d.Quirks.ModeConfigOption
	}
	return DefaultModeConfigOption
}

// EffectiveAuth returns the harness authentication mode, defaulting to
// "own-login" when unset.
func (d Descriptor) EffectiveAuth() string {
	if d.Quirks.Auth != "" {
		return d.Quirks.Auth
	}
	return AuthOwnLogin
}

// Clone returns a deep copy of the Descriptor so callers cannot mutate shared
// slices or maps.
func (d Descriptor) Clone() Descriptor {
	cloned := d
	cloned.Args = slices.Clone(d.Args)
	cloned.Env = maps.Clone(d.Env)
	if len(d.Quirks.Models) > 0 {
		models := make([]StaticModel, len(d.Quirks.Models))
		for i, model := range d.Quirks.Models {
			model.Efforts = slices.Clone(model.Efforts)
			models[i] = model
		}
		cloned.Quirks.Models = models
	} else {
		cloned.Quirks.Models = nil
	}
	return cloned
}

// Normalized returns a deep copy of d with defaults applied to optional quirk
// fields and trimmed display labels.
func (d Descriptor) Normalized() Descriptor {
	out := d.Clone()
	out.Name = strings.TrimSpace(out.Name)
	out.Quirks.Auth = out.EffectiveAuth()
	out.Quirks.ModelConfigOption = out.EffectiveModelConfigOption()
	out.Quirks.ModeConfigOption = out.EffectiveModeConfigOption()
	for i := range out.Quirks.Models {
		if strings.TrimSpace(out.Quirks.Models[i].Label) == "" {
			out.Quirks.Models[i].Label = out.Quirks.Models[i].ID
		} else {
			out.Quirks.Models[i].Label = strings.TrimSpace(out.Quirks.Models[i].Label)
		}
	}
	return out
}

// Equal reports whether two Descriptors represent the same configuration.
func (d Descriptor) Equal(other Descriptor) bool {
	return d.ID == other.ID &&
		d.Name == other.Name &&
		d.Protocol == other.Protocol &&
		d.Command == other.Command &&
		d.SourcePath == other.SourcePath &&
		slices.Equal(d.Args, other.Args) &&
		maps.Equal(d.Env, other.Env) &&
		d.Quirks.Equal(other.Quirks)
}

// Parse strictly decodes, validates, and normalizes one JSON descriptor.
func Parse(data []byte) (Descriptor, error) {
	if len(bytes.TrimSpace(data)) == 0 {
		return Descriptor{}, &ValidationError{Code: WarnJSONInvalid, Message: "descriptor file is empty"}
	}
	var desc Descriptor
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&desc); err != nil {
		return Descriptor{}, &ValidationError{Code: WarnJSONInvalid, Message: fmt.Sprintf("invalid descriptor JSON: %v", err)}
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return Descriptor{}, &ValidationError{Code: WarnJSONInvalid, Message: "descriptor JSON contains trailing data"}
	}
	if err := desc.Validate(); err != nil {
		return Descriptor{}, err
	}
	return desc.Normalized(), nil
}

// Validate enforces strict schema and security constraints on a Descriptor.
func (d Descriptor) Validate() error {
	if !IsValidID(d.ID) {
		return &ValidationError{Code: WarnIDInvalid, Message: fmt.Sprintf("invalid harness id %q: must match ^[a-z][a-z0-9_-]{1,31}$", d.ID)}
	}
	if IsBuiltinID(d.ID) {
		return &ValidationError{Code: WarnIDCollision, Message: fmt.Sprintf("harness id %q collides with a built-in runtime", d.ID)}
	}
	if err := validateName(d.Name); err != nil {
		return err
	}
	if d.Protocol != ProtocolACP {
		return &ValidationError{Code: WarnProtocolUnsupported, Message: fmt.Sprintf("unsupported harness protocol %q: only %q is supported", d.Protocol, ProtocolACP)}
	}
	if err := validateCommand(d.Command); err != nil {
		return err
	}
	if err := validateArgs(d.Args); err != nil {
		return err
	}
	if err := validateEnv(d.Env); err != nil {
		return err
	}
	if err := validateQuirks(d.Quirks); err != nil {
		return err
	}
	return nil
}

func validateName(name string) error {
	if hasControlRune(name) {
		return &ValidationError{Code: WarnNameInvalid, Message: "harness name must not contain control characters"}
	}
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return &ValidationError{Code: WarnNameInvalid, Message: "harness name must not be empty"}
	}
	if utf8.RuneCountInString(trimmed) > maxLabelRunes {
		return &ValidationError{Code: WarnNameInvalid, Message: fmt.Sprintf("harness name exceeds %d characters", maxLabelRunes)}
	}
	return nil
}

func validateCommand(cmd string) error {
	if cmd == "" || strings.TrimSpace(cmd) != cmd {
		return &ValidationError{Code: WarnCommandInvalid, Message: "harness command must be non-empty without surrounding whitespace"}
	}
	if hasControlRune(cmd) {
		return &ValidationError{Code: WarnCommandInvalid, Message: "harness command must not contain control characters"}
	}
	if cmd == "." || cmd == ".." {
		return &ValidationError{Code: WarnCommandInvalid, Message: "harness command must not be a relative directory token"}
	}
	if filepath.IsAbs(cmd) {
		return nil
	}
	if strings.ContainsAny(cmd, `/\`) {
		return &ValidationError{Code: WarnCommandInvalid, Message: fmt.Sprintf("harness command %q must be an absolute path or bare binary name, never a relative path", cmd)}
	}
	if filepath.VolumeName(cmd) != "" || hasWindowsDrivePrefix(cmd) {
		return &ValidationError{Code: WarnCommandInvalid, Message: fmt.Sprintf("harness command %q must not be a drive-relative path", cmd)}
	}
	return nil
}

func validateArgs(args []string) error {
	for i, arg := range args {
		if strings.IndexByte(arg, 0) >= 0 {
			return &ValidationError{Code: WarnArgsInvalid, Message: fmt.Sprintf("harness args[%d] must not contain NUL bytes", i)}
		}
	}
	return nil
}

func validateEnv(env map[string]string) error {
	for key, value := range env {
		if !isValidEnvKey(key) {
			return &ValidationError{Code: WarnEnvInvalid, Message: fmt.Sprintf("harness env key %q is invalid", key)}
		}
		if IsForbiddenEnvKey(key) {
			return &ValidationError{Code: WarnEnvInvalid, Message: fmt.Sprintf("harness env key %q is forbidden", key)}
		}
		if strings.IndexByte(value, 0) >= 0 {
			return &ValidationError{Code: WarnEnvInvalid, Message: fmt.Sprintf("harness env value for %q must not contain NUL bytes", key)}
		}
	}
	return nil
}

// IsForbiddenEnvKey reports whether key is disallowed in a custom harness
// descriptor's env map to prevent overriding Linger internal control variables
// or injecting dynamic-linker / shell startup hooks.
func IsForbiddenEnvKey(key string) bool {
	upper := strings.ToUpper(key)
	for _, prefix := range []string{"LINGER_", "RUNNER_GATEWAY_", "TEAMHUB_", "MIRROR_", "LD_", "DYLD_"} {
		if strings.HasPrefix(upper, prefix) {
			return true
		}
	}
	switch upper {
	case "SERVICE_TOKEN", "BASH_ENV", "ENV", "IFS":
		return true
	default:
		return false
	}
}

func validateQuirks(q Quirks) error {
	if q.Auth != "" && q.Auth != AuthOwnLogin && q.Auth != AuthAPIKey {
		return &ValidationError{Code: WarnQuirksInvalid, Message: fmt.Sprintf("unsupported quirks.auth %q: expected %q or %q", q.Auth, AuthOwnLogin, AuthAPIKey)}
	}
	for _, field := range []struct {
		name  string
		value string
	}{
		{"modelConfigOption", q.ModelConfigOption},
		{"modeConfigOption", q.ModeConfigOption},
		{"reasoningConfigOption", q.ReasoningConfigOption},
		{"mode", q.Mode},
	} {
		if field.value == "" {
			continue
		}
		if hasControlRune(field.value) || strings.TrimSpace(field.value) != field.value || utf8.RuneCountInString(field.value) > maxLabelRunes {
			return &ValidationError{Code: WarnQuirksInvalid, Message: fmt.Sprintf("quirks.%s is invalid", field.name)}
		}
	}
	seenModels := make(map[string]struct{}, len(q.Models))
	for i, model := range q.Models {
		if !isValidModelID(model.ID) {
			return &ValidationError{Code: WarnQuirksInvalid, Message: fmt.Sprintf("quirks.models[%d].id %q is invalid", i, model.ID)}
		}
		if _, duplicate := seenModels[model.ID]; duplicate {
			return &ValidationError{Code: WarnQuirksInvalid, Message: fmt.Sprintf("quirks.models contains duplicate id %q", model.ID)}
		}
		seenModels[model.ID] = struct{}{}
		if model.Label != "" && (hasControlRune(model.Label) || utf8.RuneCountInString(strings.TrimSpace(model.Label)) > maxModelRunes) {
			return &ValidationError{Code: WarnQuirksInvalid, Message: fmt.Sprintf("quirks.models[%d].label is invalid", i)}
		}
		if model.ContextWindow < 0 || model.ContextWindow > maxContextWindow {
			return &ValidationError{Code: WarnQuirksInvalid, Message: fmt.Sprintf("quirks.models[%d].contextWindow is out of range", i)}
		}
		seenEfforts := make(map[string]struct{}, len(model.Efforts))
		for _, effort := range model.Efforts {
			if !isValidEffort(effort) {
				return &ValidationError{Code: WarnQuirksInvalid, Message: fmt.Sprintf("quirks.models[%d] effort %q is invalid", i, effort)}
			}
			if _, duplicate := seenEfforts[effort]; duplicate {
				return &ValidationError{Code: WarnQuirksInvalid, Message: fmt.Sprintf("quirks.models[%d] contains duplicate effort %q", i, effort)}
			}
			seenEfforts[effort] = struct{}{}
		}
		if model.DefaultEffort != "" {
			if !isValidEffort(model.DefaultEffort) {
				return &ValidationError{Code: WarnQuirksInvalid, Message: fmt.Sprintf("quirks.models[%d].defaultEffort %q is invalid", i, model.DefaultEffort)}
			}
			if len(model.Efforts) > 0 {
				if _, ok := seenEfforts[model.DefaultEffort]; !ok {
					return &ValidationError{Code: WarnQuirksInvalid, Message: fmt.Sprintf("quirks.models[%d].defaultEffort %q is not in efforts", i, model.DefaultEffort)}
				}
			}
		}
	}
	return nil
}

func hasControlRune(s string) bool {
	for _, r := range s {
		if unicode.IsControl(r) {
			return true
		}
	}
	return false
}

func hasWindowsDrivePrefix(s string) bool {
	if len(s) < 2 || s[1] != ':' {
		return false
	}
	c := s[0]
	return (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z')
}

func isValidEnvKey(key string) bool {
	if key == "" {
		return false
	}
	for i := 0; i < len(key); i++ {
		c := key[i]
		isLetter := (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || c == '_'
		isDigit := c >= '0' && c <= '9'
		if i == 0 {
			if !isLetter {
				return false
			}
			continue
		}
		if !isLetter && !isDigit {
			return false
		}
	}
	return true
}

func isValidModelID(id string) bool {
	if id == "" || utf8.RuneCountInString(id) > maxModelRunes {
		return false
	}
	for _, r := range id {
		if r <= ' ' || unicode.IsControl(r) {
			return false
		}
	}
	return true
}

func isValidEffort(value string) bool {
	if len(value) == 0 || len(value) > maxEffortLen {
		return false
	}
	for i := 0; i < len(value); i++ {
		c := value[i]
		isAlphaNum := (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')
		if i == 0 {
			if !isAlphaNum {
				return false
			}
			continue
		}
		if !isAlphaNum && c != '_' && c != '-' {
			return false
		}
	}
	return true
}
