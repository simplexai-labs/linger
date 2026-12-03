package app

import (
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/agentruntimestate"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/roomagent"
	"github.com/simplexai-labs/linger/contracts-go/nodeservicesinternal"
	httpapi "github.com/simplexai-labs/linger/contracts-go/teamhubpublic"
)

// getLocalComputerModelTelemetry combines rolling cross-runtime inference
// telemetry and live ModelQueue state from Agent Service with tenant-scoped
// historical token usage aggregated from agent_local_runs. Degrades gracefully
// to HTTP 200 with online=false and valid usage_totals when the Computer is
// offline or live telemetry cannot be reached.
func (a *App) getLocalComputerModelTelemetry(c *gin.Context) {
	tenantID, computerID := c.Param("tenantId"), c.Param("computerId")
	if _, ok := a.spaceHuman(c, tenantID); !ok {
		return
	}
	window, since, ok := parseModelTelemetryWindow(c.Query("window"), time.Now().UTC())
	if !ok {
		a.writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "Usage window must be one of 24h, 7d, 30d, or all")
		return
	}
	if a.agentRuntimeState == nil {
		a.writeError(c, http.StatusNotFound, "LOCAL_COMPUTER_NOT_FOUND", "Local Computer was not found")
		return
	}
	computer, err := a.agentRuntimeState.GetLocalComputer(c.Request.Context(), computerID)
	switch {
	case errors.Is(err, agentruntimestate.ErrNotFound), errors.Is(err, agentruntimestate.ErrInvalid),
		err == nil && computer.Owner.TenantID != tenantID:
		a.writeError(c, http.StatusNotFound, "LOCAL_COMPUTER_NOT_FOUND", "Local Computer was not found")
		return
	case err != nil:
		a.internalError(c, "read Local Computer for model telemetry", err)
		return
	}
	usageRows, err := a.agentRuntimeState.TenantModelUsage(c.Request.Context(), agentruntimestate.TenantModelUsageQuery{
		TenantID:   tenantID,
		ComputerID: computerID,
		Since:      since,
	})
	if err != nil {
		a.internalError(c, "aggregate Local Computer model usage", err)
		return
	}
	now := time.Now().UTC()
	var live *nodeservicesinternal.LocalComputerLiveModelTelemetry
	if localComputerOnline(computer.Status, computer.LastSeenAt, now) {
		if reader, ok := a.localComputers.(roomagent.ModelTelemetryReader); ok {
			fetched, fetchErr := reader.LocalComputerModelTelemetry(c.Request.Context(), modelSourceTarget(computer))
			if fetchErr != nil {
				if a.logger != nil {
					a.logger.WarnContext(c.Request.Context(), "local computer live model telemetry unavailable",
						"computer_id", computerID, "error", fetchErr)
				}
			} else {
				live = &fetched
			}
		}
	}
	view := buildModelTelemetryView(computerID, now, window, live, usageRows)
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, view)
}

func parseModelTelemetryWindow(raw string, now time.Time) (httpapi.ModelTelemetryUsageWindow, *time.Time, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		trimmed = string(httpapi.ModelTelemetryUsageWindow30d)
	}
	window := httpapi.ModelTelemetryUsageWindow(trimmed)
	if !window.Valid() {
		return "", nil, false
	}
	var since time.Time
	switch window {
	case httpapi.ModelTelemetryUsageWindow24h:
		since = now.Add(-24 * time.Hour)
	case httpapi.ModelTelemetryUsageWindow7d:
		since = now.Add(-7 * 24 * time.Hour)
	case httpapi.ModelTelemetryUsageWindow30d:
		since = now.Add(-30 * 24 * time.Hour)
	case httpapi.ModelTelemetryUsageWindowAll:
		return window, nil, true
	}
	return window, &since, true
}

func buildModelTelemetryView(
	computerID string,
	now time.Time,
	window httpapi.ModelTelemetryUsageWindow,
	live *nodeservicesinternal.LocalComputerLiveModelTelemetry,
	usageRows []agentruntimestate.TenantModelUsageTotal,
) httpapi.LocalComputerModelTelemetryView {
	view := httpapi.LocalComputerModelTelemetryView{
		ComputerId:  computerID,
		ObservedAt:  now.UTC(),
		Online:      false,
		UsageWindow: window,
		Runtimes:    []httpapi.ModelRuntimeQueueState{},
		LiveModels:  []httpapi.LiveModelTelemetry{},
		UsageTotals: projectUsageTotals(usageRows),
	}
	if live == nil {
		return view
	}
	view.Online = live.Online
	if !live.ObservedAt.IsZero() {
		view.ObservedAt = live.ObservedAt.UTC()
	}
	if live.Online {
		if runtimes, err := reencodeJSON[[]httpapi.ModelRuntimeQueueState](live.Runtimes); err == nil && runtimes != nil {
			view.Runtimes = runtimes
		}
		if liveModels, err := reencodeJSON[[]httpapi.LiveModelTelemetry](live.LiveModels); err == nil && liveModels != nil {
			view.LiveModels = liveModels
		}
	}
	return view
}

func projectUsageTotals(rows []agentruntimestate.TenantModelUsageTotal) []httpapi.ModelUsageTotal {
	totals := make([]httpapi.ModelUsageTotal, 0, len(rows))
	for _, row := range rows {
		var cachePct *float32
		if row.PrefixCacheHitPct != nil {
			v := float32(*row.PrefixCacheHitPct)
			cachePct = &v
		}
		totals = append(totals, httpapi.ModelUsageTotal{
			Provider:          row.Provider,
			Model:             row.Model,
			InputTokens:       row.InputTokens,
			CacheReadTokens:   row.CacheReadTokens,
			CacheWriteTokens:  row.CacheWriteTokens,
			OutputTokens:      row.OutputTokens,
			ReasoningTokens:   row.ReasoningTokens,
			RunCount:          row.RunCount,
			PrefixCacheHitPct: cachePct,
			LastUsedAt:        row.LastUsedAt.UTC(),
		})
	}
	return totals
}
