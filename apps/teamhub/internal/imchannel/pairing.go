package imchannel

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/simplexai-labs/linger/apps/teamhub/internal/collaboration"
	idgen "github.com/simplexai-labs/linger/apps/teamhub/internal/ids"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/store"
)

const (
	pairingTokenKind         = "im_channel_pairing_v1"
	pairingCompletionTimeout = 45 * time.Second
	pairingPersistTimeout    = 15 * time.Second
)

// pairingTokenPayload is authenticated-encrypted with secretbox so any TeamHub
// replica can authorize pairing polls without in-memory session affinity.
type pairingTokenPayload struct {
	Kind          string `json:"k"`
	NodePairingID string `json:"pid"`
	BindingID     string `json:"bid,omitempty"`
	TenantID      string `json:"tid"`
	AccountID     string `json:"aid"`
	HumanActorID  string `json:"hid"`
	Provider      string `json:"p"`
	ExpiresUnix   int64  `json:"exp"`
}

// StartPairing starts an interactive pairing session for provider under the signed-in Human
// and returns a stateless secretbox-sealed pairing token usable across any TeamHub replica.
func (s *Service) StartPairing(ctx context.Context, tenantID, accountID, humanActorID, provider string) (PairingSession, error) {
	return s.StartPairingOnComputer(ctx, tenantID, accountID, humanActorID, provider, "", "", "")
}

// StartPairingOnComputer scopes local pairing to the owner of the live Gateway connection.
// language is the tag of the interface the owner pairs from, or empty.
func (s *Service) StartPairingOnComputer(ctx context.Context, tenantID, accountID, humanActorID, provider, computerID, fingerprint, language string) (PairingSession, error) {
	var target *ChannelTarget
	if collaboration.IsPluginChannel(provider) {
		if _, err := hex.DecodeString(fingerprint); err != nil || computerID == "" || len(computerID) > 128 || len(fingerprint) != 64 || fingerprint != strings.ToLower(fingerprint) || len(language) > 35 {
			return PairingSession{}, ErrInvalid
		}
		target = &ChannelTarget{ComputerId: computerID, Fingerprint: fingerprint, OwnerActorId: humanActorID, TenantId: tenantID}
		if language != "" {
			target.Language = &language
		}
	}
	if err := s.checkProvider(ctx, provider); err != nil {
		return PairingSession{}, err
	}
	if !s.Available() {
		return PairingSession{}, ErrUnavailable
	}
	bindingID := idgen.New("imc")
	if target != nil {
		session := "local-" + bindingID
		target.Session = &session
		// An older cleanup reader must not be able to disconnect a pending login.
		raw, err := json.Marshal(map[string]string{"pending_session": session})
		if err != nil {
			return PairingSession{}, err
		}
		sealed, err := s.box.Seal(raw)
		if err != nil {
			return PairingSession{}, err
		}
		config, err := json.Marshal(map[string]string{"computer_id": computerID, "fingerprint": fingerprint})
		if err != nil {
			return PairingSession{}, err
		}
		if count, err := s.store.BeginIMChannelPairing(ctx, store.BeginIMChannelPairingParams{
			TenantID: tenantID, HumanActorID: humanActorID, AccountID: accountID, Provider: provider, ID: bindingID,
			SealedCredentials: sealed, ConfigJson: config, TtlSeconds: int32(pairingTTL / time.Second),
		}); err != nil {
			return PairingSession{}, err
		} else if count == 0 {
			return PairingSession{}, ErrForbidden
		}
		s.reconcileBestEffort(ctx)
	}
	result, err := s.node.StartPairing(ctx, provider, target)
	if err != nil {
		return PairingSession{}, fmt.Errorf("%w: %w", ErrNodeServicesError, err)
	}
	if target != nil {
		if result.PairingID != *target.Session {
			return PairingSession{}, ErrInvalid
		}
		if err := s.store.MarkIMChannelPairingStarted(ctx, bindingID); err != nil {
			return PairingSession{}, err
		}
	}
	owner := pairingTokenPayload{
		Kind:          pairingTokenKind,
		NodePairingID: result.PairingID,
		BindingID:     bindingID,
		TenantID:      tenantID,
		AccountID:     accountID,
		HumanActorID:  humanActorID,
		Provider:      provider,
		ExpiresUnix:   s.now().Add(pairingTTL).Unix(),
	}
	token, err := s.sealPairingToken(owner)
	if err != nil {
		return PairingSession{}, err
	}
	return s.handlePairingOutcome(ctx, owner, token, result)
}

// PollPairing polls an active pairing session owned by humanActorID and persists the binding on confirmation.
func (s *Service) PollPairing(ctx context.Context, tenantID, accountID, humanActorID, pairingToken string) (PairingSession, error) {
	if !s.Available() {
		return PairingSession{}, ErrUnavailable
	}
	owner, ok := s.openPairingToken(ctx, tenantID, accountID, humanActorID, pairingToken)
	if !ok {
		return PairingSession{}, ErrNotFound
	}
	// Detach from browser tab aborts so a confirmed one-time credential deleted
	// from Node Services' session map is still persisted to PostgreSQL.
	pollCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), pairingCompletionTimeout)
	defer cancel()
	result, err := s.node.PollPairing(pollCtx, owner.NodePairingID)
	if errors.Is(err, ErrNotFound) {
		return s.completedPairing(ctx, owner, pairingToken)
	}
	if errors.Is(err, ErrInvalid) {
		return PairingSession{}, ErrInvalid
	}
	if err != nil {
		return PairingSession{}, fmt.Errorf("%w: %w", ErrNodeServicesError, err)
	}
	return s.handlePairingOutcome(pollCtx, owner, pairingToken, result)
}

// SubmitPairingVerifyCode forwards a verification code for an active pairing session.
func (s *Service) SubmitPairingVerifyCode(ctx context.Context, tenantID, accountID, humanActorID, pairingToken, verifyCode string) (PairingSession, error) {
	if strings.TrimSpace(verifyCode) == "" || len(verifyCode) > 512 {
		return PairingSession{}, ErrInvalid
	}
	if !s.Available() {
		return PairingSession{}, ErrUnavailable
	}
	owner, ok := s.openPairingToken(ctx, tenantID, accountID, humanActorID, pairingToken)
	if !ok {
		return PairingSession{}, ErrNotFound
	}
	verifyCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), pairingCompletionTimeout)
	defer cancel()
	result, err := s.node.SubmitPairingVerifyCode(verifyCtx, owner.NodePairingID, verifyCode)
	if errors.Is(err, ErrNotFound) {
		return s.completedPairing(ctx, owner, pairingToken)
	}
	if errors.Is(err, ErrInvalid) {
		return PairingSession{}, ErrInvalid
	}
	if err != nil {
		return PairingSession{}, fmt.Errorf("%w: %w", ErrNodeServicesError, err)
	}
	return s.handlePairingOutcome(verifyCtx, owner, pairingToken, result)
}

func (s *Service) handlePairingOutcome(ctx context.Context, owner pairingTokenPayload, publicToken string, result NodePairingResult) (PairingSession, error) {
	session := PairingSession{
		PairingID: publicToken,
		Provider:  owner.Provider,
		Status:    result.Status,
		QRCodeURL: result.QRCodeURL, Challenge: result.Challenge,
		ErrorCode: result.ErrorCode,
	}
	if result.Provider != owner.Provider {
		return PairingSession{}, ErrInvalid
	}
	if result.Status == "confirmed" {
		if collaboration.IsPluginChannel(owner.Provider) {
			peer, _ := result.Config["remote_user_id"].(string)
			if strings.TrimSpace(peer) == "" || result.Credentials["session"] != owner.NodePairingID {
				return PairingSession{}, ErrInvalid
			}
		}
		// The one-time credential is already gone from Node Services, so the
		// write gets its own budget instead of the long poll's leftover time.
		persistCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), pairingPersistTimeout)
		defer cancel()
		binding, err := s.persistConfirmedBinding(persistCtx, owner, result.Credentials, result.Config)
		if err != nil {
			return PairingSession{}, err
		}
		session.Binding = &binding
		s.reconcileBestEffort(persistCtx)
	}
	return session, nil
}

func (s *Service) persistConfirmedBinding(ctx context.Context, owner pairingTokenPayload, credentials, cfg map[string]any) (Binding, error) {
	if len(credentials) == 0 {
		return Binding{}, ErrInvalid
	}
	rawCreds, err := json.Marshal(credentials)
	if err != nil {
		return Binding{}, err
	}
	sealed, err := s.box.Seal(rawCreds)
	if err != nil {
		return Binding{}, err
	}
	if cfg == nil {
		cfg = map[string]any{}
	}
	rawCfg, err := json.Marshal(cfg)
	if err != nil {
		return Binding{}, err
	}
	label, _ := cfg["display_label"].(string)
	roomID, latestSeq, err := s.resolveOutboundWatermark(ctx, owner.TenantID, owner.AccountID, owner.Provider, label)
	if err != nil {
		return Binding{}, err
	}
	row, err := s.store.UpsertIMChannelBinding(ctx, store.UpsertIMChannelBindingParams{
		ID:                deterministicPairingBindingID(owner),
		TenantID:          owner.TenantID,
		AccountID:         owner.AccountID,
		HumanActorID:      owner.HumanActorID,
		Provider:          owner.Provider,
		SealedCredentials: sealed,
		ConfigJson:        rawCfg,
		OutboundRoomID:    nullableText(roomID),
		OutboundRoomSeq:   latestSeq,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		if result, lookupErr := s.completedPairing(ctx, owner, ""); lookupErr == nil {
			return *result.Binding, nil
		}
		return Binding{}, ErrConflict
	}
	if err != nil {
		return Binding{}, err
	}
	if roomID != "" {
		s.watchRoom(roomID)
	} else {
		s.invalidateWatchedRooms()
	}
	return bindingFromRow(row), nil
}

func deterministicPairingBindingID(owner pairingTokenPayload) string {
	if trimmed := strings.TrimSpace(owner.BindingID); trimmed != "" {
		return trimmed
	}
	if strings.TrimSpace(owner.NodePairingID) == "" {
		return idgen.New("imc")
	}
	sum := sha256.Sum256([]byte(owner.TenantID + "\x00" + owner.HumanActorID + "\x00" + owner.Provider + "\x00" + owner.NodePairingID))
	return "imc_" + hex.EncodeToString(sum[:12])
}

func (s *Service) sealPairingToken(payload pairingTokenPayload) (string, error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	sealed, err := s.box.Seal(raw)
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(sealed), nil
}

func (s *Service) openPairingToken(ctx context.Context, tenantID, accountID, humanActorID, token string) (pairingTokenPayload, bool) {
	sealed, err := base64.RawURLEncoding.DecodeString(strings.TrimSpace(token))
	if err != nil {
		return pairingTokenPayload{}, false
	}
	raw, err := s.box.Open(sealed)
	if err != nil {
		return pairingTokenPayload{}, false
	}
	var payload pairingTokenPayload
	if json.Unmarshal(raw, &payload) != nil || payload.Kind != pairingTokenKind || payload.NodePairingID == "" || errors.Is(s.checkProvider(ctx, payload.Provider), ErrUnsupported) {
		return pairingTokenPayload{}, false
	}
	if payload.TenantID != tenantID || payload.AccountID != accountID || payload.HumanActorID != humanActorID {
		return pairingTokenPayload{}, false
	}
	if s.now().Unix() > payload.ExpiresUnix {
		return pairingTokenPayload{}, false
	}
	return payload, true
}

// A lost confirmation response may be retried on any TeamHub replica.
// Only the exact binding referenced by this owner token can satisfy it.
func (s *Service) completedPairing(ctx context.Context, owner pairingTokenPayload, token string) (PairingSession, error) {
	if !collaboration.IsPluginChannel(owner.Provider) || owner.BindingID == "" {
		return PairingSession{}, ErrNotFound
	}
	b, err := s.store.GetIMChannelBindingForActor(ctx, store.GetIMChannelBindingForActorParams{TenantID: owner.TenantID, HumanActorID: owner.HumanActorID, Provider: owner.Provider})
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return PairingSession{}, err
	}
	if b.ID != owner.BindingID || b.AccountID != owner.AccountID || !b.Enabled {
		return PairingSession{}, ErrNotFound
	}
	binding := bindingFromRow(b)
	return PairingSession{PairingID: token, Provider: b.Provider, Status: "confirmed", Binding: &binding}, nil
}
