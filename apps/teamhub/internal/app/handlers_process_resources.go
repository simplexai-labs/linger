package app

import (
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/agentruntimestate"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/roomagent"
	agentapi "github.com/simplexai-labs/linger/contracts-go/nodeservicesinternal"
	httpapi "github.com/simplexai-labs/linger/contracts-go/teamhubpublic"
)

func (a *App) getComputerProcesses(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	computer, viewer, ok := a.resolveStaticMetricsComputer(c)
	if !ok {
		return
	}
	if computer.Owner.OwnerActorID != viewer || viewer == "" {
		a.writeError(c, http.StatusNotFound, "LOCAL_COMPUTER_NOT_FOUND", "Local Computer was not found")
		return
	}
	reader, ok := a.localComputers.(roomagent.ProcessReader)
	if !ok || !localComputerOnline(computer.Status, computer.LastSeenAt, time.Now()) {
		a.writeError(c, http.StatusServiceUnavailable, "LOCAL_COMPUTER_OFFLINE", "Computer is offline or needs an update")
		return
	}
	ctx := c.Request.Context()
	snapshot, err := reader.ComputerProcesses(ctx, modelSourceTarget(computer))
	if err != nil || snapshot.SampledAt.IsZero() || snapshot.Generation == "" {
		a.writeError(c, http.StatusServiceUnavailable, "LOCAL_COMPUTER_OFFLINE", "Process counters are unavailable on this Computer")
		return
	}
	var runs []string
	seen := make(map[string]bool)
	for _, p := range snapshot.Processes {
		if p.Runs == nil {
			continue
		}
		for _, ref := range *p.Runs {
			if !seen[ref.RunId] {
				runs = append(runs, ref.RunId)
				seen[ref.RunId] = true
			}
		}
	}
	targets, err := a.agentRuntimeState.ProcessTargets(ctx, computer, runs)
	if err != nil {
		a.internalError(c, "resolve Computer process targets", err)
		return
	}
	c.JSON(http.StatusOK, processView(computer, snapshot, targets))
}

func processView(computer agentruntimestate.LocalComputer, snapshot agentapi.ComputerProcessSnapshot, targets map[agentruntimestate.ProcessOperation][]agentruntimestate.ProcessTarget) httpapi.ComputerProcessView {
	view := httpapi.ComputerProcessView{
		ComputerId: computer.ComputerID, DisplayName: computer.DisplayName, Platform: computer.Platform,
		Generation: snapshot.Generation, SampledAt: snapshot.SampledAt,
		Stale: time.Since(snapshot.SampledAt).Abs() > 30*time.Second, Partial: snapshot.Partial,
		Processes: []httpapi.ComputerProcess{},
	}
	seen := map[int]bool{}
	for _, p := range snapshot.Processes {
		if p.Pid <= 0 || seen[p.Pid] {
			view.Partial = true
			continue
		}
		seen[p.Pid] = true
		row := httpapi.ComputerProcess{
			Pid: p.Pid, ParentPid: p.ParentPid, Birth: p.Birth,
			Category: httpapi.ComputerProcessCategory(p.Category), IdleResident: p.IdleResident,
			CpuPercent: p.CpuPercent, RssBytes: p.RssBytes, Threads: p.Threads,
			Targets: []httpapi.ProcessTarget{},
		}
		if p.Reason != nil {
			row.Reason = ptr(httpapi.ComputerProcessReason(*p.Reason))
		}
		if p.Birth == nil || *p.Birth == "" || (p.Reason != nil && (*p.Reason == "permission_denied" || *p.Reason == "partial_failure")) {
			view.Partial = true
			row.Category, row.CpuPercent, row.RssBytes, row.Threads, row.ParentPid = "unknown", nil, nil, nil, nil
			if row.Reason == nil {
				row.Reason = ptr(httpapi.ComputerProcessReason("partial_failure"))
			}
		}
		if !view.Stale && p.Runs != nil && (p.IdleResident == nil || !*p.IdleResident) && (row.Category == "shared" || (row.Category == "attributed" && len(*p.Runs) == 1)) {
			seenTargets := map[agentruntimestate.ProcessTarget]bool{}
			for _, ref := range *p.Runs {
				for _, t := range targets[agentruntimestate.ProcessOperation{RunID: ref.RunId, OperationID: ref.OperationId}] {
					if seenTargets[t] {
						continue
					}
					seenTargets[t] = true
					jump := httpapi.ProcessTarget{AgentId: t.AgentID}
					if t.RoomID != "" {
						jump.RoomId = &t.RoomID
					}
					if t.ParentRoomID != "" && t.RootMessageID != "" {
						jump.ThreadParentRoomId = &t.ParentRoomID
						jump.RootMessageId = &t.RootMessageID
					}
					if t.TaskID != "" {
						jump.TaskId = &t.TaskID
					}
					row.Targets = append(row.Targets, jump)
				}
			}
		}
		if row.Category == "attributed" && len(row.Targets) == 0 {
			row.Category = "unknown"
		}
		view.Processes = append(view.Processes, row)
	}
	return view
}
