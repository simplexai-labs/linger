package configuration

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/proactive"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/reminder"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/store"
	api "github.com/simplexai-labs/linger/contracts-go/teamhubpublic"
)

// Enable resolves the draft's logical Agent locally. Creation and consuming
// the draft are one transaction, so two clicks cannot create two schedules.
func (s *Service) Enable(ctx context.Context, tenant, human string, input api.ConfigurationEnableRequest) (api.ConfigurationMirror, error) {
	var result api.ConfigurationMirror
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return result, err
	}
	defer tx.Rollback(ctx)
	q := store.New(tx)
	o, err := owner(ctx, q, tenant, human)
	if err != nil {
		return result, err
	}
	if !input.ConfirmEnable || input.RoomId == "" || input.PortableId == "" {
		return result, ErrInvalid
	}
	// Match the auto-reminders switch and sweep: connection row first,
	// then the owner's configuration lock, then the Routine template.
	if input.ConnectionId != nil {
		if *input.ConnectionId == "" {
			return result, ErrInvalid
		}
		enabled, err := q.LockConnectionAutoReminders(ctx, *input.ConnectionId)
		if errors.Is(err, pgx.ErrNoRows) || err == nil && !enabled {
			return result, ErrConflict
		}
		if err != nil {
			return result, err
		}
	}
	if err := q.AcquireAdvisoryTransactionLock(ctx, "configuration:"+human); err != nil {
		return result, err
	}
	d, err := read(ctx, q, o)
	if err != nil {
		return result, err
	}
	r, ok := d.Rules[input.PortableId]
	if !ok || !d.Pending[r.ID] {
		return result, ErrConflict
	}
	var local string
	if r.Provider != "" {
		local, err = enableListener(ctx, tx, q, o, r, input)
	} else {
		if input.ConnectionId != nil {
			return result, ErrInvalid
		}
		cmd := reminder.CreateInput{Name: r.Name, Instruction: r.Instruction, Cadence: *r.Cadence}
		if r.Target != "" {
			id := d.Local[r.Target]
			if id == "" {
				return result, ErrConflict
			}
			cmd.MentionActorID = &id
		}
		var created reminder.Result
		created, err = reminder.EnableImportedTx(ctx, tx, o.AccountID, input.RoomId, cmd)
		local = created.Value.ID
	}
	switch {
	case errors.Is(err, reminder.ErrInvalid):
		return result, ErrInvalid
	case errors.Is(err, reminder.ErrLimitReached), errors.Is(err, reminder.ErrForbidden), errors.Is(err, reminder.ErrConflict),
		errors.Is(err, reminder.ErrNotFound), proactive.IsListenerAlreadyInstalled(err):
		return result, ErrConflict
	case err != nil:
		return result, err
	}
	if err = q.SaveConfigurationImport(ctx, store.SaveConfigurationImportParams{OwnerID: human, PortableID: r.ID, LocalID: local, Kind: "automation"}); err != nil {
		return result, err
	}
	delete(d.Pending, r.ID)
	return finishDraft(ctx, tx, q, human, d)
}

// Dismiss removes a locked draft without creating a Routine. Deleting the
// last draft for a provider also releases its automatic installation block.
func (s *Service) Dismiss(ctx context.Context, tenant, human, id string) (api.ConfigurationMirror, error) {
	var result api.ConfigurationMirror
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return result, err
	}
	defer tx.Rollback(ctx)
	q := store.New(tx)
	o, err := owner(ctx, q, tenant, human)
	if err != nil {
		return result, err
	}
	if id == "" {
		return result, ErrInvalid
	}
	if err := q.AcquireAdvisoryTransactionLock(ctx, "configuration:"+human); err != nil {
		return result, err
	}
	n, err := q.DismissConfigurationAutomation(ctx, store.DismissConfigurationAutomationParams{OwnerID: human, PortableID: id})
	if err != nil {
		return result, err
	}
	if n == 0 {
		return result, ErrConflict
	}
	d, err := read(ctx, q, o)
	if err != nil {
		return result, err
	}
	return finishDraft(ctx, tx, q, human, d)
}

func finishDraft(ctx context.Context, tx pgx.Tx, q *store.Queries, human string, d destination) (api.ConfigurationMirror, error) {
	m, err := currentMirror(ctx, q, human)
	if err != nil {
		return api.ConfigurationMirror{}, err
	}
	return status(m, d), tx.Commit(ctx)
}

func enableListener(ctx context.Context, tx pgx.Tx, q *store.Queries, o store.ConfigurationOwnerRow, r rule, input api.ConfigurationEnableRequest) (string, error) {
	if input.ConnectionId == nil {
		return "", ErrInvalid
	}
	chat, err := q.GetAnotherMeChat(ctx, store.GetAnotherMeChatParams{TenantID: o.TenantID, HumanActorID: o.ID})
	if errors.Is(err, pgx.ErrNoRows) || err == nil && chat.RoomID.String != input.RoomId {
		return "", ErrConflict
	}
	if err != nil {
		return "", err
	}
	conn, err := q.LockGrantedConnectionForListener(ctx, store.LockGrantedConnectionForListenerParams{TenantID: o.TenantID, AgentActorID: chat.AgentActorID, ConnectionID: *input.ConnectionId})
	if errors.Is(err, pgx.ErrNoRows) || err == nil && conn.Provider != r.Provider {
		return "", ErrConflict
	}
	if err != nil {
		return "", err
	}
	trigger, err := proactive.ListenerTrigger(r.Provider, conn.ID)
	if err != nil {
		return "", err
	}
	key := proactive.ListenerRoutineKey + ":" + conn.ID
	auth := reminder.Authority{TenantID: o.TenantID, RoomID: input.RoomId, ActorID: o.ID}
	if err = reminder.InstallListenerInTx(ctx, tx, q, auth, chat.AgentActorID, key, r.Name, r.Instruction, trigger); err != nil {
		return "", err
	}
	return q.GetInstalledListenerID(ctx, store.GetInstalledListenerIDParams{TemplateAgentActorID: pgtype.Text{String: chat.AgentActorID, Valid: true}, TemplateRoutineKey: pgtype.Text{String: key, Valid: true}})
}
