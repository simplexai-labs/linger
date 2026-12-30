package localmodels

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/platform/privatefs"
	wire "github.com/simplexai-labs/linger/contracts-go/runnergateway"
)

// Only the hashed slots created by this Computer may be removed.
var hostedProviderID = regexp.MustCompile("^" + byokPiProviderID + "-[0-9a-f]{24}$")

func isHostedPiProvider(id string) bool {
	return strings.HasPrefix(id, byokPiProviderID+"-") && !byokEndpointProviderPattern.MatchString(id)
}

func isHostedPiModel(selector string) bool {
	provider, model, ok := strings.Cut(selector, "/")
	return ok && model != "" && isHostedPiProvider(provider)
}

// An explicit selector wins over the Computer default. Never repair a
// missing or replaced endpoint with another endpoint's credentials.
// The default follows the saved credentials, so an interrupted save recovers.
// Only the default endpoint may lack credentials: its Pi provider can exist
// without them, and Pi then decides whether its model runs.
func gatewayCredentials(state string, source *OverlayState, model string) (*ByokCredentials, bool, error) {
	explicit := IsByokRuntimeModel(model)
	slot := defaultByokSlot
	if explicit {
		slot = slotOfModel(model)
	} else if source != nil && source.Mode == "byok" {
		slot = slotOfModel(source.RuntimeModel)
	}
	creds, err := loadEndpointCredentials(state, slot)
	primary := source.usesEndpoint(slot)
	if err != nil {
		return nil, primary, err
	}
	if slot != defaultByokSlot {
		if creds == nil {
			return nil, primary, unavailableEndpoint(slot)
		}
		if _, enabled := creds.forSelector(model); explicit && !enabled {
			return nil, primary, unavailableEndpoint(slot)
		}
	}
	return creds, primary, nil
}

func unavailableEndpoint(slot endpointSlot) *ModelSourceError {
	if slot == selfHostedSlot {
		return invalidHostedEndpoint()
	}
	return &ModelSourceError{Code: "BYOK_INVALID_CONFIG", Message: "This BYOK endpoint was removed or now serves another model. Select another model."}
}

func (s *OverlayState) lastKitSelector() string {
	if s.usesIndependentKit() {
		return NormalizeLocalPiModel(s.RuntimeModel)
	}
	if s != nil {
		return s.LastKit
	}
	return ""
}

// The selector is public. Only read the token from the Computer's private store.
func selfHostedStatus(state string) (wire.SelfHostedStatus, *ByokCredentials) {
	source := ReadOverlay(state)
	status := wire.SelfHostedStatus{Active: source.usesEndpoint(selfHostedSlot)}
	var saved *ByokCredentials
	if selector := source.lastKitSelector(); selector != "" {
		status.Kit, status.Active, status.Audio = true, source.usesIndependentKit(), source.RemoteAudio
		if conn, err := readRemoteConnection(state, selector); err == nil {
			_, id, _ := strings.Cut(selector, "/")
			saved = &ByokCredentials{Protocol: "openai-chat", BaseURL: conn.Origin, Path: "/v1", Endpoint: "/chat/completions", ByokModel: ByokModel{ModelID: id}, APIKey: conn.Token, KeySaved: true}
		}
	} else {
		saved, _ = loadEndpointCredentials(state, selfHostedSlot)
	}
	status.Endpoint = ByokSummaryFrom(saved)
	if status.Kit {
		status.Endpoint.ContextWindow = nil
	}
	return status, saved
}

func invalidHostedEndpoint() *ModelSourceError {
	return &ModelSourceError{Code: "BYOK_INVALID_CONFIG", Message: "Check the self-hosted server URL, API key and model, then refresh the list."}
}

func (m *ModelSource) hostedEndpoint(input wire.ByokConfigInput, requireModel bool) (ByokEndpoint, error) {
	_, saved := selfHostedStatus(m.stateDir)
	endpoint, err := resolveEndpoint(&input, true, requireModel, saved)
	if err != nil {
		return ByokEndpoint{}, err
	}
	// Discovery and chat must be scoped to the same server and API root.
	origin, _ := url.Parse(endpoint.BaseURL)
	if origin.Path != "" || origin.RawPath != "" || len(endpoint.BaseURL+"/v1/runtimes") > maxByokURLBytes ||
		endpoint.Path != "/v1" || endpoint.Endpoint != "/chat/completions" || endpoint.Protocol != "openai-chat" ||
		len(endpoint.OtherModelIDs) > 0 {
		return ByokEndpoint{}, invalidHostedEndpoint()
	}
	return endpoint, nil
}

// Recheck on save so an endpoint that now reports Kit capabilities never
// becomes a generic chat profile with no load identity or admission checks.
func (m *ModelSource) standardEndpoint(ctx context.Context, apply ModelSourceApply, slot endpointSlot) (ByokEndpoint, error) {
	if slot != selfHostedSlot {
		return ResolveByokEndpoint(m.stateDir, slot, apply.Byok, false, true)
	}
	endpoint, err := m.hostedEndpoint(*apply.SelfHosted, true)
	if err != nil {
		return ByokEndpoint{}, err
	}
	_, err = m.discoverKit(ctx, endpoint, apply.SelfHosted.ReuseSavedKey)
	if errors.Is(err, errKitRouteMissing) {
		return endpoint, nil
	}
	if err == nil {
		err = invalidHostedEndpoint()
	}
	return ByokEndpoint{}, err
}

// ListSelfHosted probes the public Kit contract without starting a local Kit.
// OpenAI servers may return a successful JSON error for unknown routes.
func (m *ModelSource) ListSelfHosted(ctx context.Context, input wire.ByokConfigInput) (wire.ByokModelList, error) {
	endpoint, err := m.hostedEndpoint(input, false)
	if err != nil {
		return wire.ByokModelList{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, byokModelListTimeout)
	defer cancel()
	list, err := m.discoverKit(ctx, endpoint, input.ReuseSavedKey)
	if errors.Is(err, errKitRouteMissing) {
		list, err = ListByokModels(ctx, m.httpClient, endpoint)
		list.Kit = new(bool)
	}
	return list, err
}

func (m *ModelSource) discoverKit(ctx context.Context, endpoint ByokEndpoint, reuse *bool) (wire.ByokModelList, error) {
	ctx, cancel := context.WithTimeout(ctx, byokModelListTimeout)
	defer cancel()

	target, err := url.Parse(endpoint.BaseURL)
	if err != nil {
		return wire.ByokModelList{}, invalidHostedEndpoint()
	}
	client := KitClient{origin: endpoint.BaseURL, token: endpoint.APIKey, http: byokHTTPClient(m.httpClient, target)}
	proxied := false
	if m.httpClient == nil {
		defer client.Close()
		proxied = usesProxy(client.http.Transport.(*http.Transport), target)
	}
	// LAN HTTP is allowed for ordinary endpoints. Never send a Kit token
	// while identifying a service over a non-loopback plaintext connection.
	plain := kitOrigin(endpoint.BaseURL) == ""
	if plain {
		client.token = ""
	}
	models, audio, err := client.runtimeList(ctx, "/v1/runtimes")
	if plain && errors.Is(err, errKitUnauthorized) {
		// An independent Kit reports its private routes as missing before it
		// checks a key. A gateway with the same 401 text refuses them alike.
		if _, probe := client.get(ctx, "/v1/library/status", "", maxStatusOutputBytes); errors.Is(probe, errKitUnauthorized) {
			err = errNotKit
		}
	}
	if found := err == nil; proxied && (found || isNetworkError(err)) {
		// Kit connections never use a proxy, so a Kit must also answer without one.
		client.http.Transport.(*http.Transport).Proxy = nil
		models, audio, err = client.runtimeList(ctx, "/v1/runtimes")
		if found && isNetworkError(err) {
			return wire.ByokModelList{}, &ModelSourceError{Code: "BYOK_UNREACHABLE", Message: endpoint.BaseURL + " is a Linger Model Runtime that this Computer reaches only through a proxy. Connect to it without a proxy."}
		}
	}
	var status kitHTTPStatus
	if plain && errors.As(err, &status) && status.fromProxy() {
		return wire.ByokModelList{}, &ModelSourceError{Code: "BYOK_UPSTREAM_REJECTED", Message: fmt.Sprintf("%s returned HTTP %d from a proxy or redirect, so the API key was not sent. Use HTTPS, or the address of the server itself.", endpoint.BaseURL, status)}
	}
	if isOrdinaryServer(err) {
		// A saved Kit that fails for a moment must not become an ordinary server.
		if reuse != nil && *reuse && ReadOverlay(m.stateDir).lastKitSelector() != "" {
			return wire.ByokModelList{}, invalidHostedEndpoint()
		}
		return wire.ByokModelList{}, errKitRouteMissing
	}
	if plain && (err == nil || errors.Is(err, errKitUnauthorized)) {
		return wire.ByokModelList{}, &ModelSourceError{Code: "BYOK_UPSTREAM_REJECTED", Message: endpoint.BaseURL + " is a Linger Model Runtime. Connect over HTTPS, or through a port forwarded to this Computer, to protect its key."}
	}
	if err != nil {
		return wire.ByokModelList{}, kitConnectionError(err)
	}
	if !kitToken.MatchString(endpoint.APIKey) {
		return wire.ByokModelList{}, invalidHostedEndpoint()
	}
	kit := true
	list := wire.ByokModelList{Kit: &kit, Audio: &audio, URL: endpoint.BaseURL + "/v1/runtimes", Models: make([]wire.ByokModelListModelsItem, 0, len(models))}
	for _, r := range models {
		if r.Inference.Protocol != "openai-chat" {
			continue
		}
		if r.Resources.Window > maxByokContextWindow || len(list.Models) == maxByokListedModels {
			return wire.ByokModelList{}, &ModelSourceError{Code: "BYOK_UPSTREAM_REJECTED", Message: "The runtime list exceeds the supported limits."}
		}
		list.Models = append(list.Models, wire.ByokModelListModelsItem{ID: r.ModelID, ContextWindow: &r.Resources.Window, Concurrency: r.Resources.Concurrency})
	}
	return list, nil
}

func usesProxy(transport *http.Transport, target *url.URL) bool {
	if transport.Proxy == nil {
		return false
	}
	proxy, err := transport.Proxy(&http.Request{URL: target})
	return err != nil || proxy != nil
}

func isNetworkError(err error) bool {
	var network *url.Error
	return errors.As(err, &network)
}

// Servers answer an unknown route in many ways, so any HTTP reply without a
// Kit marker leaves the address and key to the standard model list.
func isOrdinaryServer(err error) bool {
	var status kitHTTPStatus
	return errors.Is(err, errNotKit) || errors.Is(err, errKitRouteMissing) ||
		errors.As(err, &status) && !errors.Is(err, errKitUnauthorized)
}

func isKitAuthError(err error) bool {
	return errors.Is(err, kitHTTPStatus(http.StatusUnauthorized)) || errors.Is(err, kitHTTPStatus(http.StatusForbidden))
}

func kitConnectionError(err error) error {
	switch {
	case isKitAuthError(err):
		return &ModelSourceError{Code: "BYOK_AUTH_FAILED", Message: "The server rejected the API key."}
	case errors.Is(err, context.DeadlineExceeded), isNetworkError(err):
		return &ModelSourceError{Code: "BYOK_UNREACHABLE", Message: "Could not reach the self-hosted service.", Retryable: true}
	default:
		return &ModelSourceError{Code: "BYOK_UPSTREAM_REJECTED", Message: "The server did not offer the requested Linger Model Runtime capabilities."}
	}
}

// Forget only the Settings connection. Agents keep their explicit selectors
// and must select another model before they can run again.
func (m *ModelSource) forgetHosted(ctx context.Context) (wire.ModelSourceStatus, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	current := ReadOverlay(m.stateDir)
	status, err := m.withSettingsSyncWriteLocked(func() (wire.ModelSourceStatus, error) {
		m.resetByokProbeStateLocked()
		if err := m.removeHostedCredentials(current.lastKitSelector(), true); err != nil {
			return wire.ModelSourceStatus{}, err
		}
		active := current.usesEndpoint(selfHostedSlot) || current.usesIndependentKit()
		if current != nil && (active || current.LastKit != "") {
			var doc storedModelSourceFile
			if active {
				doc = unconfiguredSource(current)
			} else {
				raw, err := privatefs.ReadFile(filepath.Join(m.stateDir, "model-source.json"), maxStatusOutputBytes)
				if err != nil || json.Unmarshal(raw, &doc) != nil {
					return wire.ModelSourceStatus{}, invalidHostedEndpoint()
				}
			}
			doc.LastKit = ""
			if err := persistModelSource(m.stateDir, doc); err != nil {
				return wire.ModelSourceStatus{}, err
			}
		}
		return m.Status(ctx)
	})
	if err == nil && m.onApplied != nil {
		refresh, cancel := context.WithTimeout(ctx, defaultOnAppliedMax)
		defer cancel()
		m.onApplied(refresh)
	}
	return status, err
}

func (m *ModelSource) removeHostedCredentials(selector string, standard bool) error {
	provider, _, _ := strings.Cut(selector, "/")
	failure := &ModelSourceError{Code: CodeToolFailed, Message: "Could not remove the saved connection."}
	if selector != "" && !remoteProviderID.MatchString(provider) {
		return failure
	}
	if err := removePiProviders(m.stateDir, func(id string, _ piProviderEntry) bool {
		return (standard && hostedProviderID.MatchString(id)) || (provider != "" && id == provider)
	}); err != nil {
		return failure
	}
	if standard {
		if err := removeEndpointCredentials(m.stateDir, selfHostedSlot); err != nil {
			return err
		}
	}
	if provider != "" {
		if err := os.Remove(connectionPath(m.stateDir, provider)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return failure
		}
		if l := m.library; l != nil {
			l.mu.Lock()
			load := l.remote[selector]
			delete(l.remote, selector)
			l.cancelPrefixWarmupLocked(selector)
			l.mu.Unlock()
			if load != nil {
				load.spec.kit.Close()
			}
		}
	}
	return nil
}
