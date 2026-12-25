package localmodels

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"

	wire "github.com/simplexai-labs/linger/contracts-go/runnergateway"
)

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
	status := wire.SelfHostedStatus{Active: source != nil && source.HostedEndpoint}
	var saved *ByokCredentials
	if selector := source.lastKitSelector(); selector != "" {
		status.Kit, status.Active, status.Audio = true, source.usesIndependentKit(), source.RemoteAudio
		if conn, err := readRemoteConnection(state, selector); err == nil {
			_, id, _ := strings.Cut(selector, "/")
			saved = &ByokCredentials{Protocol: "openai-chat", BaseURL: conn.Origin, Path: "/v1", Endpoint: "/chat/completions", ModelID: id, APIKey: conn.Token, KeySaved: true}
		}
	} else {
		saved, _ = loadEndpointCredentials(state, true)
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
	if kitOrigin(endpoint.BaseURL) == "" || len(endpoint.BaseURL+"/v1/runtimes") > maxByokURLBytes ||
		endpoint.Path != "/v1" || endpoint.Endpoint != "/chat/completions" || endpoint.Protocol != "openai-chat" {
		return ByokEndpoint{}, invalidHostedEndpoint()
	}
	return endpoint, nil
}

// Recheck on save so an endpoint that now reports Kit capabilities never
// becomes a generic chat profile with no load identity or admission checks.
func (m *ModelSource) standardEndpoint(ctx context.Context, apply ModelSourceApply) (ByokEndpoint, error) {
	if apply.SelfHosted == nil {
		return ResolveByokEndpoint(m.stateDir, apply.Byok, false, true)
	}
	endpoint, err := m.hostedEndpoint(*apply.SelfHosted, true)
	if err != nil {
		return ByokEndpoint{}, err
	}
	_, err = m.discoverKit(ctx, endpoint)
	if errors.Is(err, errKitRouteMissing) {
		return endpoint, nil
	}
	if err == nil {
		err = invalidHostedEndpoint()
	}
	return ByokEndpoint{}, err
}

// ListSelfHosted probes the public Kit contract without starting a local Kit.
// Only an explicitly unsupported route permits standard OpenAI discovery.
func (m *ModelSource) ListSelfHosted(ctx context.Context, input wire.ByokConfigInput) (wire.ByokModelList, error) {
	endpoint, err := m.hostedEndpoint(input, false)
	if err != nil {
		return wire.ByokModelList{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, byokModelListTimeout)
	defer cancel()
	list, err := m.discoverKit(ctx, endpoint)
	if errors.Is(err, errKitRouteMissing) {
		list, err = ListByokModels(ctx, m.httpClient, endpoint)
		list.Kit = new(bool)
	}
	return list, err
}

func (m *ModelSource) discoverKit(ctx context.Context, endpoint ByokEndpoint) (wire.ByokModelList, error) {
	target, err := url.Parse(endpoint.BaseURL)
	if err != nil {
		return wire.ByokModelList{}, invalidHostedEndpoint()
	}
	client := KitClient{origin: endpoint.BaseURL, token: endpoint.APIKey, http: byokHTTPClient(m.httpClient, target)}
	if m.httpClient == nil {
		// Later Kit requests never use a proxy, so discovery must not either.
		client.http.Transport.(*http.Transport).Proxy = nil
		defer client.Close()
	}
	models, audio, err := client.runtimeList(ctx, "/v1/runtimes")
	if err != nil {
		var network *url.Error
		switch {
		case errors.Is(err, errKitRouteMissing), errors.Is(err, kitHTTPStatus(http.StatusNotFound)), errors.Is(err, kitHTTPStatus(http.StatusMethodNotAllowed)):
			return wire.ByokModelList{}, errKitRouteMissing
		case errors.Is(err, kitHTTPStatus(http.StatusUnauthorized)), errors.Is(err, kitHTTPStatus(http.StatusForbidden)):
			err = &ModelSourceError{Code: "BYOK_AUTH_FAILED", Message: "The server rejected the API key."}
		case errors.Is(err, context.DeadlineExceeded), errors.As(err, &network):
			err = &ModelSourceError{Code: "BYOK_UNREACHABLE", Message: "Could not reach the self-hosted service.", Retryable: true}
		default:
			err = &ModelSourceError{Code: "BYOK_UPSTREAM_REJECTED", Message: "The server returned an invalid Model Runtime response."}
		}
		return wire.ByokModelList{}, err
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
