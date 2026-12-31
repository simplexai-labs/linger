package account

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/store"
)

// TokenUsage lists the days the signed-in Account's Agents used tokens, oldest
// first, as the calendar reads in timezone.
func (s *ProfileService) TokenUsage(ctx context.Context, accountID, tenantID, timezone string) ([]store.ListHumanDailyTokensRow, error) {
	actorID, err := s.humanActorID(ctx, accountID, tenantID)
	if err != nil {
		return nil, err
	}
	days, err := store.New(s.pool).ListHumanDailyTokens(ctx, store.ListHumanDailyTokensParams{
		TenantID: tenantID, HumanActorID: actorID, Timezone: timezone,
	})
	var pgErr *pgconn.PgError
	// invalid_parameter_value: PostgreSQL does not know the time zone.
	if errors.As(err, &pgErr) && pgErr.Code == "22023" {
		return nil, ErrProfileInvalid
	}
	return days, err
}
