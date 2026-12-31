package typedcard

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	idgen "github.com/simplexai-labs/linger/apps/teamhub/internal/ids"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/jobs"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/messagecreation"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/store"
)

const (
	// SecretInputDefaultTTL is the default lifetime for a secret_input card and
	// for a submitted burn-on-read ephemeral secret.
	SecretInputDefaultTTL = 15 * time.Minute
	// SecretInputMinTTL is the shortest accepted lifetime for a secret_input card.
	SecretInputMinTTL = time.Minute
	// SecretInputMaxTTL is the longest accepted lifetime for a secret_input card.
	SecretInputMaxTTL = 30 * time.Minute
	// SecretInputMaxSecretBytes bounds the UTF-8 byte length of a submitted secret.
	SecretInputMaxSecretBytes = 16 * 1024
)

// SecretInputDecision asks a Human for an out-of-band secret value such as an
// API key, token, or password. Only safe metadata appears on the card.
type SecretInputDecision struct {
	Title       string
	Purpose     string
	FieldLabel  string
	Target      string
	Placeholder string
	TTL         time.Duration
}

type secretInputView struct {
	Title       string `json:"title"`
	Purpose     string `json:"purpose"`
	FieldLabel  string `json:"field_label"`
	Target      string `json:"target,omitempty"`
	Placeholder string `json:"placeholder,omitempty"`
}

type secretInputResultData struct {
	SecretID  string    `json:"secret_id"`
	ExpiresAt time.Time `json:"expires_at"`
}

// SubmitSecretCommand carries the out-of-band secret value submitted by the
// decision owner for a pending secret_input card.
type SubmitSecretCommand struct {
	ExpectedVersion *int64
	Secret          string
}

// RedeemedSecret is the one-time decrypted secret returned exclusively to the
// requesting Agent (and originating Task when applicable).
type RedeemedSecret struct {
	SecretID   string
	DecisionID string
	Secret     string
	ExpiresAt  time.Time
}

func (command SecretInputDecision) draft() (decisionDraft, error) {
	title := strings.TrimSpace(command.Title)
	purpose := strings.TrimSpace(command.Purpose)
	fieldLabel := strings.TrimSpace(command.FieldLabel)
	target := strings.TrimSpace(command.Target)
	placeholder := strings.TrimSpace(command.Placeholder)
	if title == "" || utf8.RuneCountInString(title) > 120 || strings.ContainsAny(title, "\r\n") ||
		purpose == "" || utf8.RuneCountInString(purpose) > 2000 ||
		fieldLabel == "" || utf8.RuneCountInString(fieldLabel) > 120 || strings.ContainsAny(fieldLabel, "\r\n") ||
		utf8.RuneCountInString(target) > 240 || strings.ContainsAny(target, "\r\n") ||
		utf8.RuneCountInString(placeholder) > 120 || strings.ContainsAny(placeholder, "\r\n") {
		return decisionDraft{}, ErrInvalid
	}
	ttl := command.TTL
	if ttl == 0 {
		ttl = SecretInputDefaultTTL
	}
	if ttl < SecretInputMinTTL || ttl > SecretInputMaxTTL {
		return decisionDraft{}, ErrInvalid
	}
	view := secretInputView{
		Title:       title,
		Purpose:     purpose,
		FieldLabel:  fieldLabel,
		Target:      target,
		Placeholder: placeholder,
	}
	return decisionDraft{
		kind:     DecisionKindSecretInput,
		text:     title,
		request:  struct{}{},
		view:     view,
		lifetime: ttl,
	}, nil
}

type secretInputAuthorityOutcome int

const (
	secretAuthorityProceed secretInputAuthorityOutcome = iota
	secretAuthorityExpireNow
	secretAuthorityAlreadyExpired
	secretAuthorityConflict
)

func validateSubmittedSecret(secret string) error {
	if len(secret) == 0 ||
		len(secret) > SecretInputMaxSecretBytes ||
		strings.TrimSpace(secret) == "" ||
		strings.ContainsRune(secret, 0) {
		return ErrInvalid
	}
	return nil
}

func classifySecretInputAuthority(
	status string,
	open bool,
	cardVersion int64,
	expectedVersion *int64,
) secretInputAuthorityOutcome {
	if status == "expired" {
		return secretAuthorityAlreadyExpired
	}
	if status != "pending" {
		return secretAuthorityConflict
	}
	if !open {
		return secretAuthorityExpireNow
	}
	if expectedVersion != nil && *expectedVersion != cardVersion {
		return secretAuthorityConflict
	}
	return secretAuthorityProceed
}

// SubmitDecisionSecret seals the decision owner's out-of-band secret in
// ephemeral_secrets, settles the secret_input card with only
// {"decision":"submitted"}, and wakes the requesting Agent with only the
// opaque secret_id handle.
func (s *Service) SubmitDecisionSecret(
	ctx context.Context,
	accountID, decisionID string,
	command SubmitSecretCommand,
) (CreateResult, error) {
	if s == nil || s.secretBox == nil {
		return CreateResult{}, ErrSecretStorageUnavailable
	}
	if err := validateSubmittedSecret(command.Secret); err != nil {
		return CreateResult{}, err
	}
	if command.ExpectedVersion != nil && *command.ExpectedVersion < 1 {
		return CreateResult{}, ErrInvalid
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return CreateResult{}, err
	}
	defer tx.Rollback(ctx)
	queries := store.New(tx)
	location, err := queries.LocateDecision(ctx, decisionID)
	if errors.Is(err, pgx.ErrNoRows) {
		return CreateResult{}, ErrNotFound
	}
	if err != nil {
		return CreateResult{}, err
	}
	if err := queries.AcquireAdvisoryTransactionLock(ctx, "room-membership|"+location.RoomID); err != nil {
		return CreateResult{}, err
	}
	authority, err := queries.GetDecisionAuthority(ctx, store.GetDecisionAuthorityParams{
		AccountID: accountID, DecisionID: decisionID,
	})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return CreateResult{}, ErrNotFound
	case err != nil:
		return CreateResult{}, err
	case authority.CallerActorID != authority.DeciderActorID:
		return CreateResult{}, ErrForbidden
	case authority.Kind != DecisionKindSecretInput:
		return CreateResult{}, ErrInvalid
	}
	if err := queries.LockTenantDeliveryRooms(ctx, store.LockTenantDeliveryRoomsParams{
		TenantID: location.TenantID, RoomIds: []string{location.RoomID},
	}); err != nil {
		return CreateResult{}, err
	}
	switch classifySecretInputAuthority(authority.Status, authority.Open, authority.CardVersion, command.ExpectedVersion) {
	case secretAuthorityAlreadyExpired:
		return CreateResult{}, ErrExpired
	case secretAuthorityConflict:
		return CreateResult{}, ErrConflict
	case secretAuthorityExpireNow:
		if _, err := tx.Exec(ctx, `UPDATE decisions SET status='expired', finished_at=clock_timestamp() WHERE id=$1 AND status='pending'`, decisionID); err != nil {
			return CreateResult{}, err
		}
		if err := endSettledDecision(ctx, tx, decisionID, authority.AlterEgoTaskID != ""); err != nil {
			return CreateResult{}, err
		}
		if err := tx.Commit(ctx); err != nil {
			return CreateResult{}, err
		}
		return CreateResult{}, ErrExpired
	case secretAuthorityProceed:
	}
	sealed, err := s.secretBox.Seal([]byte(command.Secret))
	if err != nil {
		return CreateResult{}, err
	}
	secretExpiresAt := time.Now().UTC().Add(SecretInputDefaultTTL)
	secretRow, err := queries.InsertEphemeralSecret(ctx, store.InsertEphemeralSecretParams{
		ID:             idgen.New("secret"),
		DecisionID:     decisionID,
		TenantID:       authority.TenantID,
		RoomID:         authority.RoomID,
		AgentActorID:   authority.RequestedByActorID,
		AlterEgoTaskID: optionalText(authority.AlterEgoTaskID),
		Ciphertext:     sealed,
		ExpiresAt:      pgtype.Timestamptz{Time: secretExpiresAt, Valid: true},
	})
	if err != nil {
		return CreateResult{}, err
	}
	answerJSON, err := json.Marshal(decisionAnswer{Decision: "submitted"})
	if err != nil {
		return CreateResult{}, err
	}
	resultDataJSON, err := json.Marshal(secretInputResultData{
		SecretID:  secretRow.ID,
		ExpiresAt: secretRow.ExpiresAt.Time.UTC(),
	})
	if err != nil {
		return CreateResult{}, err
	}
	storedResultJSON, err := json.Marshal(decisionStoredResult{Data: resultDataJSON})
	if err != nil {
		return CreateResult{}, err
	}
	tag, err := tx.Exec(ctx, `UPDATE decisions
 SET status='answered', answer=$2::jsonb, result=$3::jsonb,
     decided_at=clock_timestamp(), decided_by_actor_id=$4,
     finished_at=clock_timestamp(), expires_at=NULL
 WHERE id=$1 AND status='pending'`,
		decisionID, answerJSON, storedResultJSON, authority.CallerActorID)
	if err != nil {
		return CreateResult{}, err
	}
	if tag.RowsAffected() == 0 {
		return CreateResult{}, ErrConflict
	}
	if err := messagecreation.AdvanceCards(ctx, queries, location.TenantID, authority.CallerActorID, []string{authority.MessageID}); err != nil {
		return CreateResult{}, err
	}
	if authority.AlterEgoTaskID != "" {
		if err := jobs.InsertTx(ctx, tx, jobs.DecisionRunArgs{DecisionID: decisionID}, nil); err != nil {
			return CreateResult{}, err
		}
	} else {
		text, err := decisionNoticeText(decisionID, decisionRecord{
			Kind:   authority.Kind,
			Status: "answered",
			View:   authority.View,
			Answer: answerJSON,
			Result: storedResultJSON,
		})
		if err != nil {
			return CreateResult{}, err
		}
		handoff, err := decisionHandoff(ctx, queries, authority.TenantID, authority.RoomID, authority.MessageID,
			authority.DeciderActorID, authority.RequestedByActorID, " "+text)
		if err != nil {
			return CreateResult{}, err
		}
		if _, err := messagecreation.Publish(ctx, queries, handoff); err != nil {
			return CreateResult{}, err
		}
	}
	response, err := loadTypedCardMessageResponse(ctx, queries, authority.MessageID)
	if err != nil {
		return CreateResult{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return CreateResult{}, err
	}
	return CreateResult{Status: http.StatusOK, Body: response, MessageID: authority.MessageID, DecisionID: decisionID}, nil
}

// RedeemEphemeralSecret atomically burns and decrypts one ephemeral secret for
// the requesting Agent (and originating AlterEgo Task when present). Missing,
// unauthorized, expired, or already-consumed secrets all return ErrNotFound.
func (s *Service) RedeemEphemeralSecret(
	ctx context.Context,
	tenantID, agentActorID, alterEgoTaskID, secretID string,
) (RedeemedSecret, error) {
	if s == nil || s.secretBox == nil {
		return RedeemedSecret{}, ErrSecretStorageUnavailable
	}
	secretID = strings.TrimSpace(secretID)
	if secretID == "" || tenantID == "" || agentActorID == "" {
		return RedeemedSecret{}, ErrNotFound
	}
	row, err := store.New(s.pool).BurnEphemeralSecret(ctx, store.BurnEphemeralSecretParams{
		ID:             secretID,
		TenantID:       tenantID,
		AgentActorID:   agentActorID,
		AlterEgoTaskID: optionalText(alterEgoTaskID),
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return RedeemedSecret{}, ErrNotFound
	}
	if err != nil {
		return RedeemedSecret{}, err
	}
	plaintext, err := s.secretBox.Open(row.Ciphertext)
	if err != nil {
		return RedeemedSecret{}, fmt.Errorf("decrypt ephemeral secret: %w", err)
	}
	return RedeemedSecret{
		SecretID:   row.ID,
		DecisionID: row.DecisionID,
		Secret:     string(plaintext),
		ExpiresAt:  row.ExpiresAt.Time.UTC(),
	}, nil
}

func secretInputCardView(view secretInputView, expiresAt pgtype.Timestamptz) (json.RawMessage, error) {
	payload := struct {
		Title       string     `json:"title"`
		Purpose     string     `json:"purpose"`
		FieldLabel  string     `json:"field_label"`
		Target      string     `json:"target,omitempty"`
		Placeholder string     `json:"placeholder,omitempty"`
		ExpiresAt   *time.Time `json:"expires_at,omitempty"`
	}{
		Title:       view.Title,
		Purpose:     view.Purpose,
		FieldLabel:  view.FieldLabel,
		Target:      view.Target,
		Placeholder: view.Placeholder,
	}
	if expiresAt.Valid {
		t := expiresAt.Time.UTC()
		payload.ExpiresAt = &t
	}
	return json.Marshal(payload)
}

type secretInputNoticePayload struct {
	Decision   string `json:"decision"`
	DecisionID string `json:"decision_id"`
	Title      string `json:"title"`
	SecretID   string `json:"secret_id,omitempty"`
	ExpiresAt  string `json:"expires_at,omitempty"`
}

func secretInputNoticeText(
	decisionID string,
	view secretInputView,
	status string,
	answer decisionAnswer,
	result decisionStoredResult,
	alterEgo bool,
) (string, error) {
	who, prefix := "The user", "Human interaction "+decisionID+" resolved: "
	if alterEgo {
		who, prefix = "The Sponsor", ""
	}
	switch status {
	case "answered":
		var data secretInputResultData
		if len(result.Data) > 0 {
			if err := json.Unmarshal(result.Data, &data); err != nil {
				return "", err
			}
		}
		expires := ""
		if !data.ExpiresAt.IsZero() {
			expires = data.ExpiresAt.UTC().Format(time.RFC3339)
		}
		payload := secretInputNoticePayload{
			Decision:   "submitted",
			DecisionID: decisionID,
			Title:      view.Title,
			SecretID:   data.SecretID,
			ExpiresAt:  expires,
		}
		encoded, err := json.Marshal(payload)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf(
			"%s%s submitted the secret for %q. Redeem and use it once before %s via `teamhub secret exec %s (--env <VAR> | --stdin) -- <command...>`. The secret is burned on first use and never echoed.\npayload=%s",
			prefix, who, view.Title, expires, data.SecretID, string(encoded),
		), nil
	case "denied":
		return prefix + deniedNotice(fmt.Sprintf("%s declined to provide the secret for %q.", who, view.Title), answer.Comment), nil
	default:
		return fmt.Sprintf(
			"%sThe secret request for %q expired before a secret was submitted. Do not ask for the secret in plain chat.",
			prefix, view.Title,
		), nil
	}
}
