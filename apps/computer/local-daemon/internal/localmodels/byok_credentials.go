package localmodels

import (
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"runtime"
	"slices"
	"strings"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/platform/privatefs"
	wire "github.com/simplexai-labs/linger/contracts-go/runnergateway"
)

const (
	byokCredentialsSchema   = "localmodels.byok-credentials/v2"
	byokCredentialsV1Schema = "localmodels.byok-credentials/v1"
	byokCredentialsFileName = "byok.json"
	selfHostedStateFileName = "self-hosted.json"

	defaultByokContextWindow = uint64(131072)
	maxByokContextWindow     = uint64(2147483647)
	minByokConcurrency       = uint64(1)
	maxByokConcurrency       = uint64(32)
)

// ByokModel is what the endpoint's checks learned about one of its models.
type ByokModel struct {
	ModelID               string   `json:"model_id"`
	ContextWindow         uint64   `json:"context_window"`
	ExplicitContextWindow bool     `json:"explicit_context_window"`
	ThinkingControl       string   `json:"thinking_control,omitempty"`
	SupportedEfforts      []string `json:"supported_efforts,omitempty"`
	LevelsOnly            bool     `json:"reasoning_levels_only,omitempty"`
	NativeJSONSchema      string   `json:"native_json_schema,omitempty"`
}

// ByokCredentials holds validated settings of one saved endpoint, persisted in
// its own file under <state_dir> with owner-only permissions.
type ByokCredentials struct {
	slot     endpointSlot
	Schema   string `json:"schema"`
	Protocol string `json:"protocol"`
	BaseURL  string `json:"base_url"`
	Path     string `json:"path"`
	Endpoint string `json:"endpoint"`
	APIKey   string `json:"api_key"`
	// ByokModel is the endpoint's default model. Its fields sit beside the
	// address in the file, where releases that know only one model read them.
	ByokModel
	OtherModels []ByokModel `json:"other_models,omitempty"`
	Concurrency uint64      `json:"concurrency,omitempty"`
	// Retain saved capacity across metadata refreshes. New endpoints never probe it.
	LegacySlots uint64 `json:"probed_slots,omitempty"`

	KeySaved bool `json:"key_saved"`
}

// models lists the enabled models, the default one first.
func (c ByokCredentials) models() []ByokModel {
	return append([]ByokModel{c.ByokModel}, c.OtherModels...)
}

// withModels replaces the enabled models, the default one first.
func (c ByokCredentials) withModels(models []ByokModel) ByokCredentials {
	c.ByokModel, c.OtherModels = models[0], models[1:]
	return c
}

// forSelector narrows the credentials to the enabled model selector names.
func (c ByokCredentials) forSelector(selector string) (narrowed ByokCredentials, enabled bool) {
	for _, model := range c.models() {
		if narrowed = c.withModels([]ByokModel{model}); narrowed.selector() == selector {
			return narrowed, true
		}
	}
	return ByokCredentials{}, false
}

func (c ByokCredentials) clone() ByokCredentials {
	models := c.models()
	for i := range models {
		models[i].SupportedEfforts = slices.Clone(models[i].SupportedEfforts)
	}
	return c.withModels(models)
}

// EffectiveConcurrency prefers a manual limit, then a saved legacy limit.
// Zero leaves scheduling to the runtime.
func (c *ByokCredentials) EffectiveConcurrency() uint64 {
	if c == nil {
		return 0
	}
	if c.Concurrency >= minByokConcurrency {
		return min(c.Concurrency, maxByokConcurrency)
	}
	return c.LegacySlots
}

// RequestURL returns the concrete upstream URL where inference requests go.
func (c ByokCredentials) RequestURL() string {
	return c.BaseURL + c.Path + c.Endpoint
}

// ModelsURL returns the concrete upstream URL that lists available models.
func (c ByokCredentials) ModelsURL() string {
	return c.BaseURL + c.Path + "/models"
}

// LoadByokCredentials reads the default BYOK endpoint, regardless of the active source.
func LoadByokCredentials(stateDir string) (*ByokCredentials, error) {
	return loadEndpointCredentials(stateDir, defaultByokSlot)
}

// EndpointCapabilities describes each model enabled on a saved endpoint,
// active or not.
func EndpointCapabilities(stateDir string) []PiCapabilities {
	var models []PiCapabilities
	for _, slot := range append(byokSlots(stateDir), selfHostedSlot) {
		creds, _ := loadEndpointCredentials(stateDir, slot)
		if creds == nil {
			continue
		}
		for _, model := range creds.models() {
			creds.ByokModel = model
			models = append(models, creds.PiCapabilities())
		}
	}
	return models
}

func (c ByokCredentials) providerID() string {
	switch c.slot {
	case defaultByokSlot:
		return byokPiProviderID
	case selfHostedSlot:
		return endpointProvider(byokPiProviderID+"-", c.BaseURL, c.ModelID)
	default:
		return byokPiProviderID + "-ep-" + string(c.slot)
	}
}

// selector is the ID an Agent selects to run on the default model.
func (c ByokCredentials) selector() string { return c.providerID() + "/" + c.ModelID }

func loadEndpointCredentials(stateDir string, slot endpointSlot) (*ByokCredentials, error) {
	if stateDir == "" {
		return nil, nil
	}
	path := slot.credentialsPath(stateDir)

	cacheGen := byokCredentialsCache.snapshotGen()
	info, statErr := os.Lstat(path)
	if statErr != nil {
		byokCredentialsCache.invalidate(path)
		if errors.Is(statErr, os.ErrNotExist) {
			return nil, nil
		}
	} else if info.Mode().IsRegular() {
		// On Windows, os.Lstat does not inspect NTFS ACLs, owner SIDs, or hard
		// links, so always run privatefs validation rather than serving cached
		// BYOK secrets from metadata alone.
		if runtime.GOOS != "windows" {
			if cached, ok := byokCredentialsCache.get(path, info); ok {
				creds := cached.clone()
				return &creds, nil
			}
		}
	} else {
		byokCredentialsCache.invalidate(path)
	}
	byokCredentialsCache.loads.Add(1)
	if statErr == nil && info.Mode().IsRegular() {
		// Tighten legacy 0644 or Windows inherited-ACL byok.json files owned by
		// the current user before strict privatefs.ReadFile validation.
		_ = privatefs.ProtectFile(path)
	}
	preReadInfo, preReadErr := os.Lstat(path)
	raw, err := privatefs.ReadFile(path, 64*1024)
	if errors.Is(err, os.ErrNotExist) {
		byokCredentialsCache.invalidate(path)
		return nil, nil
	}
	if err != nil {
		byokCredentialsCache.invalidate(path)
		return nil, &ModelSourceError{Code: "BYOK_INVALID_CONFIG", Message: "Saved BYOK credentials could not be read."}
	}
	var doc struct {
		Schema                string `json:"schema"`
		Protocol              string `json:"protocol"`
		BaseURL               string `json:"base_url"`
		UpstreamURL           string `json:"upstream_url"`
		Path                  string `json:"path"`
		Endpoint              string `json:"endpoint"`
		APIKey                string `json:"api_key"`
		ModelID               string `json:"model_id"`
		ContextWindow         uint64 `json:"context_window"`
		ExplicitContextWindow *bool  `json:"explicit_context_window"`
		ThinkingControl       string `json:"thinking_control"`
		SupportedEfforts      any    `json:"supported_efforts"`
		LevelsOnly            bool   `json:"reasoning_levels_only"`
		Concurrency           uint64 `json:"concurrency"`

		LegacySlots json.RawMessage `json:"probed_slots"`

		NativeJSONSchema string `json:"native_json_schema"`

		OtherModels []ByokModel `json:"other_models"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil || !validByokProtocol(doc.Protocol) {
		byokCredentialsCache.invalidate(path)
		return nil, &ModelSourceError{Code: "BYOK_INVALID_CONFIG", Message: "Saved BYOK credentials are invalid."}
	}
	converted := false
	switch doc.Schema {
	case byokCredentialsSchema:
	case byokCredentialsV1Schema:
		converted = true
		doc.Schema = byokCredentialsSchema
		doc.BaseURL, doc.Path = splitByokV1UpstreamURL(doc.UpstreamURL)
		doc.Endpoint = byokProtocolEndpoints[doc.Protocol]
	default:
		byokCredentialsCache.invalidate(path)
		return nil, &ModelSourceError{Code: "BYOK_INVALID_CONFIG", Message: "Saved BYOK credentials are invalid."}
	}
	baseURL, err := ValidateByokURL(doc.BaseURL)
	if err != nil {
		byokCredentialsCache.invalidate(path)
		return nil, &ModelSourceError{Code: "BYOK_INVALID_CONFIG", Message: "Saved BYOK credentials are invalid."}
	}
	urlPath, err := validateByokURLPath(doc.Path, "Path")
	if err != nil {
		byokCredentialsCache.invalidate(path)
		return nil, &ModelSourceError{Code: "BYOK_INVALID_CONFIG", Message: "Saved BYOK credentials are invalid."}
	}
	endpoint, err := validateByokURLPath(doc.Endpoint, "Endpoint")
	if err != nil {
		byokCredentialsCache.invalidate(path)
		return nil, &ModelSourceError{Code: "BYOK_INVALID_CONFIG", Message: "Saved BYOK credentials are invalid."}
	}
	modelID := strings.TrimSpace(doc.ModelID)
	if !byokModelIDPattern.MatchString(modelID) ||
		slices.ContainsFunc(doc.OtherModels, func(model ByokModel) bool { return !byokModelIDPattern.MatchString(model.ModelID) }) {
		byokCredentialsCache.invalidate(path)
		return nil, &ModelSourceError{Code: "BYOK_INVALID_CONFIG", Message: "Saved BYOK model ID is invalid."}
	}
	window := doc.ContextWindow
	// Legacy files did not record whether the owner chose the saved window.
	// Protect any positive value until a new save opts into automatic sizing.
	explicitWindow := window > 0
	if doc.ExplicitContextWindow != nil {
		explicitWindow = *doc.ExplicitContextWindow
	}
	if window == 0 || window > maxByokContextWindow {
		window = defaultByokContextWindow
	}
	var legacySlots uint64
	if len(doc.LegacySlots) > 0 {
		if err := json.Unmarshal(doc.LegacySlots, &legacySlots); err != nil || legacySlots > maxByokConcurrency {
			legacySlots = 0
		}
	}

	creds := &ByokCredentials{
		slot:     slot,
		Schema:   byokCredentialsSchema,
		Protocol: doc.Protocol,
		BaseURL:  baseURL,
		Path:     urlPath,
		Endpoint: endpoint,
		APIKey:   doc.APIKey,
		ByokModel: ByokModel{
			ModelID:               modelID,
			ContextWindow:         window,
			ExplicitContextWindow: explicitWindow,
			ThinkingControl:       doc.ThinkingControl,
			SupportedEfforts:      sanitizeByokEfforts(doc.SupportedEfforts),
			LevelsOnly:            doc.LevelsOnly,
			NativeJSONSchema:      normalizePiNativeJSONSchema(doc.NativeJSONSchema),
		},
		OtherModels: doc.OtherModels,
		Concurrency: min(doc.Concurrency, maxByokConcurrency),
		LegacySlots: legacySlots,
		KeySaved:    doc.APIKey != "",
	}
	if converted {
		_ = SaveByokCredentials(stateDir, *creds)
		return creds, nil
	}
	if runtime.GOOS != "windows" && preReadErr == nil && preReadInfo.Mode().IsRegular() {
		if postReadInfo, postErr := os.Lstat(path); postErr == nil && postReadInfo.Mode().IsRegular() && sameStatInfo(preReadInfo, postReadInfo) {
			byokCredentialsCache.setIfGen(path, postReadInfo, creds.clone(), cacheGen)
		}
	}
	return creds, nil
}

// SaveByokCredentials atomically persists BYOK credentials with owner-only
// permissions in the endpoint's private file.
func SaveByokCredentials(stateDir string, creds ByokCredentials) error {
	if stateDir == "" {
		return &ModelSourceError{Code: CodeToolFailed, Message: "Model source state directory is not configured."}
	}
	creds.Schema = byokCredentialsSchema

	creds.SupportedEfforts = sanitizeByokEfforts(creds.SupportedEfforts)

	creds.KeySaved = creds.APIKey != ""
	path := creds.slot.credentialsPath(stateDir)
	err := writePrivateJSON(path, creds)
	byokCredentialsCache.invalidate(path)
	if err != nil {
		return &ModelSourceError{Code: CodeToolFailed, Message: "Could not save BYOK credentials on this Computer."}
	}
	return nil
}

// ByokSummaryFrom returns redacted BYOK metadata safe to expose across RPC and UI boundaries.
func ByokSummaryFrom(creds *ByokCredentials) wire.ByokSummary {
	if creds == nil {
		return wire.ByokSummary{Configured: false, KeySaved: false}
	}
	window := creds.ContextWindow
	summary := wire.ByokSummary{
		Configured:    true,
		Protocol:      creds.Protocol,
		BaseURL:       creds.BaseURL,
		Path:          creds.Path,
		Endpoint:      creds.Endpoint,
		ModelID:       creds.ModelID,
		ContextWindow: &window,
		KeySaved:      creds.KeySaved,
	}
	if creds.Concurrency >= minByokConcurrency && creds.Concurrency <= maxByokConcurrency {
		c := creds.Concurrency
		summary.Concurrency = &c
	}
	return summary
}

// splitByokV1UpstreamURL separates a v1 upstream_url into an origin base_url
// and path prefix (defaulting empty path to /v1) so an upstream_url that
// already includes /v1 does not double into /v1/v1 on migration.
func splitByokV1UpstreamURL(raw string) (baseURL, urlPath string) {
	trimmed := strings.TrimRight(strings.TrimSpace(raw), "/")
	parsed, err := url.Parse(trimmed)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" ||
		parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return raw, "/v1"
	}
	baseURL = parsed.Scheme + "://" + parsed.Host
	p := strings.TrimRight(parsed.Path, "/")
	if p == "" {
		return baseURL, "/v1"
	}
	return baseURL, p
}
