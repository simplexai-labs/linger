package agentruntimestate

import (
	"context"
	"math"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/store"
)

// TenantModelUsageQuery scopes historical model token aggregation strictly to
// one Tenant, optionally narrowed to one Local Computer and a lower timestamp.
type TenantModelUsageQuery struct {
	TenantID   string
	ComputerID string
	Since      *time.Time
}

// TenantModelUsageTotal is one tenant-scoped (provider, model) token aggregate
// computed from agent_local_runs.
type TenantModelUsageTotal struct {
	Provider          string
	Model             string
	InputTokens       int64
	CacheReadTokens   int64
	CacheWriteTokens  int64
	OutputTokens      int64
	ReasoningTokens   int64
	RunCount          int64
	PrefixCacheHitPct *float64
	LastUsedAt        time.Time
}

// TenantModelUsage aggregates historical token usage from agent_local_runs
// strictly scoped to query.TenantID. It never queries global agent_usage_totals.
func (s *Service) TenantModelUsage(ctx context.Context, query TenantModelUsageQuery) ([]TenantModelUsageTotal, error) {
	if s == nil || s.pool == nil || query.TenantID == "" {
		return nil, ErrInvalid
	}
	var computerID pgtype.Text
	if query.ComputerID != "" {
		if !validComputerID(query.ComputerID) {
			return nil, ErrInvalid
		}
		computerID = pgtype.Text{String: query.ComputerID, Valid: true}
	}
	var since pgtype.Timestamptz
	if query.Since != nil {
		since = timestamptz(query.Since.UTC())
	}
	rows, err := store.New(s.pool).AggregateTenantModelUsage(ctx, store.AggregateTenantModelUsageParams{
		TenantID:   query.TenantID,
		ComputerID: computerID,
		Since:      since,
	})
	if err != nil {
		return nil, err
	}
	totals := make([]TenantModelUsageTotal, 0, len(rows))
	for _, row := range rows {
		var lastUsedAt time.Time
		if row.LastUsedAt.Valid {
			lastUsedAt = row.LastUsedAt.Time.UTC()
		}
		totals = append(totals, TenantModelUsageTotal{
			Provider:          row.Provider,
			Model:             row.Model,
			InputTokens:       row.InputTokens,
			CacheReadTokens:   row.CacheReadTokens,
			CacheWriteTokens:  row.CacheWriteTokens,
			OutputTokens:      row.OutputTokens,
			ReasoningTokens:   row.ReasoningTokens,
			RunCount:          row.RunCount,
			PrefixCacheHitPct: prefixCacheHitPct(row.InputTokens, row.CacheReadTokens),
			LastUsedAt:        lastUsedAt,
		})
	}
	return totals, nil
}

func prefixCacheHitPct(inputTokens, cacheReadTokens int64) *float64 {
	denom := inputTokens + cacheReadTokens
	if denom <= 0 {
		return nil
	}
	pct := math.Round((float64(cacheReadTokens)/float64(denom))*1000) / 10
	pct = math.Min(100, math.Max(0, pct))
	return &pct
}
