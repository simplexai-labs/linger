package imchannel

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/simplexai-labs/linger/apps/teamhub/internal/roomagent"
	"github.com/simplexai-labs/linger/contracts-go/nodeservicesinternal"
	httpapi "github.com/simplexai-labs/linger/contracts-go/teamhubpublic"
)

const (
	nodePairingTimeout   = 45 * time.Second
	nodeReconcileTimeout = 15 * time.Second
)

// ChannelTarget binds a reviewed plugin to a specific owner and Computer.
type ChannelTarget = nodeservicesinternal.InternalIMChannelTarget

// HTTPNodeClient calls the Node Services channels role through the generated
// node-services-internal OpenAPI client.
type HTTPNodeClient struct {
	pairingClient   *nodeservicesinternal.ClientWithResponses
	reconcileClient *nodeservicesinternal.ClientWithResponses
}

// NewHTTPNodeClient configures a NodeClient targeting baseURL with the shared internal bearer token.
func NewHTTPNodeClient(baseURL, token string) (*HTTPNodeClient, error) {
	pairingClient, err := roomagent.NewAgentManagementClient(baseURL, token, &http.Client{Timeout: nodePairingTimeout})
	if err != nil {
		return nil, fmt.Errorf("configure Node Services IM pairing client: %w", err)
	}
	reconcileClient, err := roomagent.NewAgentManagementClient(baseURL, token, &http.Client{Timeout: nodeReconcileTimeout})
	if err != nil {
		return nil, fmt.Errorf("configure Node Services IM reconcile client: %w", err)
	}
	return &HTTPNodeClient{
		pairingClient:   pairingClient,
		reconcileClient: reconcileClient,
	}, nil
}

// Reconcile asks Node Services to align its running channel adapters with TeamHub's enabled bindings.
func (c *HTTPNodeClient) Reconcile(ctx context.Context) (int, error) {
	resp, err := c.reconcileClient.ReconcileIMChannelsWithResponse(ctx)
	if err != nil {
		return 0, err
	}
	if resp.StatusCode() != http.StatusOK || resp.JSON200 == nil {
		return 0, fmt.Errorf("reconcile IM channels returned HTTP %d", resp.StatusCode())
	}
	return resp.JSON200.ActiveBindings, nil
}

// WakeRoom notifies Node Services to drain outbound events for roomID.
func (c *HTTPNodeClient) WakeRoom(ctx context.Context, roomID string) error {
	resp, err := c.reconcileClient.WakeIMChannelsWithResponse(ctx, nodeservicesinternal.InternalIMChannelWakeRequest{
		RoomId: roomID,
	})
	if err != nil {
		return err
	}
	if resp.StatusCode() != http.StatusNoContent {
		return fmt.Errorf("wake IM channels returned HTTP %d", resp.StatusCode())
	}
	return nil
}

// StartPairing starts an interactive pairing flow for provider on Node Services.
func (c *HTTPNodeClient) StartPairing(ctx context.Context, provider string, target *ChannelTarget) (NodePairingResult, error) {
	resp, err := c.pairingClient.StartNodeIMChannelPairingWithResponse(ctx, nodeservicesinternal.InternalIMChannelPairingStartRequest{
		Provider: provider, Target: target,
	})
	if err != nil {
		return NodePairingResult{}, err
	}
	if resp.StatusCode() != http.StatusCreated || resp.JSON201 == nil {
		return NodePairingResult{}, fmt.Errorf("start IM pairing returned HTTP %d", resp.StatusCode())
	}
	return pairingResultFromContract(resp.JSON201), nil
}

// PollPairing polls an active pairing session on Node Services.
func (c *HTTPNodeClient) PollPairing(ctx context.Context, pairingID string) (NodePairingResult, error) {
	resp, err := c.pairingClient.PollNodeIMChannelPairingWithResponse(ctx, pairingID)
	if err != nil {
		return NodePairingResult{}, err
	}
	if resp.StatusCode() == http.StatusNotFound {
		return NodePairingResult{}, ErrNotFound
	}
	if resp.StatusCode() != http.StatusOK || resp.JSON200 == nil {
		return NodePairingResult{}, fmt.Errorf("poll IM pairing returned HTTP %d", resp.StatusCode())
	}
	return pairingResultFromContract(resp.JSON200), nil
}

// SubmitPairingVerifyCode forwards a verification code to Node Services.
func (c *HTTPNodeClient) SubmitPairingVerifyCode(ctx context.Context, pairingID, verifyCode string) (NodePairingResult, error) {
	resp, err := c.pairingClient.SubmitNodeIMChannelPairingVerifyCodeWithResponse(ctx, pairingID, nodeservicesinternal.IMChannelPairingVerifyRequest{
		VerifyCode: verifyCode,
	})
	if err != nil {
		return NodePairingResult{}, err
	}
	if resp.StatusCode() == http.StatusNotFound {
		return NodePairingResult{}, ErrNotFound
	}
	if resp.StatusCode() != http.StatusOK || resp.JSON200 == nil {
		if resp.StatusCode() == http.StatusBadRequest {
			return NodePairingResult{}, ErrInvalid
		}
		return NodePairingResult{}, fmt.Errorf("submit IM verify code returned HTTP %d", resp.StatusCode())
	}
	return pairingResultFromContract(resp.JSON200), nil
}

func pairingResultFromContract(r *nodeservicesinternal.InternalIMChannelPairingPollResult) NodePairingResult {
	out := NodePairingResult{
		PairingID: r.PairingId,
		Provider:  r.Provider,
		Status:    string(r.Status),
	}
	if c := r.Challenge; c != nil {
		out.Challenge = &httpapi.IMChannelAuthChallenge{Type: httpapi.IMChannelAuthChallengeType(c.Type), Value: c.Value}
		if c.Components != nil {
			parts := make([]httpapi.IMChannelPairingComponent, 0, len(*c.Components))
			for _, part := range *c.Components {
				parts = append(parts, httpapi.IMChannelPairingComponent{
					Type:  httpapi.IMChannelPairingComponentType(part.Type),
					Tone:  (*httpapi.IMChannelPairingComponentTone)(part.Tone),
					Label: part.Label, Value: part.Value, Translations: part.Translations, Options: part.Options, Secret: part.Secret,
				})
			}
			out.Challenge.Components = &parts
		}
	}
	if r.QrCodeUrl != nil {
		out.QRCodeURL = *r.QrCodeUrl
	}
	if r.ErrorCode != nil {
		out.ErrorCode = *r.ErrorCode
	}
	if r.Credentials != nil {
		out.Credentials = *r.Credentials
	}
	if r.Config != nil {
		out.Config = *r.Config
	}
	return out
}

// Plugins fetches the manifests registered by the channels role.
func (c *HTTPNodeClient) Plugins(ctx context.Context) ([]Plugin, error) {
	resp, err := c.reconcileClient.ListNodeChannelPluginsWithResponse(ctx)
	if err != nil {
		return nil, err
	}
	if resp.JSON200 == nil {
		return nil, fmt.Errorf("list channel plugins returned HTTP %d", resp.StatusCode())
	}
	plugins := make([]Plugin, 0, len(*resp.JSON200))
	for _, item := range *resp.JSON200 {
		p := Plugin{
			Id: item.Id, Name: item.Name, IconSvg: item.IconSvg, MaxTextChars: item.MaxTextChars,
			PairingHint: (*httpapi.IMChannelPluginPairingHint)(item.PairingHint),
		}
		for _, v := range item.Capabilities {
			p.Capabilities = append(p.Capabilities, httpapi.IMChannelPluginCapabilities(v))
		}
		plugins = append(plugins, p)
	}
	return plugins, nil
}
