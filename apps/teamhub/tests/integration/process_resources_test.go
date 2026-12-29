package integration_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/simplexai-labs/linger/apps/teamhub/internal/agentruntimestate"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/roomagent"
	api "github.com/simplexai-labs/linger/contracts-go/nodeservicesinternal"
	public "github.com/simplexai-labs/linger/contracts-go/teamhubpublic"
)

func (*modelSourceComputers) ComputerProcesses(_ context.Context, target roomagent.ModelSourceTarget) (api.ComputerProcessSnapshot, error) {
	if target.ComputerID != "computer_acme_alice" || target.OwnerActorID != "actor_acme_alice" || target.TenantID != acmeTenant {
		return api.ComputerProcessSnapshot{}, roomagent.ErrLocalComputerNotFound
	}
	ref := api.ProcessRun{RunId: "run-resource", OperationId: "operation-resource"}
	missing := api.ProcessRun{RunId: ref.RunId, OperationId: "other-operation"}
	birth, denied := "123", "permission_denied"
	return api.ComputerProcessSnapshot{Generation: "sample", SampledAt: time.Now(), Processes: []api.ComputerProcessSample{
		{Pid: 11, Birth: &birth, Category: "attributed", Runs: &[]api.ProcessRun{ref}},
		{Pid: 12, Birth: &birth, Category: "shared", Runs: &[]api.ProcessRun{ref, ref}},
		{Pid: 13, Birth: &birth, Category: "attributed", Runs: &[]api.ProcessRun{missing}},
		{Pid: 14, Reason: &denied, Category: "unknown"},
		{Pid: 11, Birth: &birth, Category: "external"},
	}}, nil
}

func TestComputerProcessesOwnerAndTask(t *testing.T) {
	allowParallelIntegrationTest(t)
	management := &runStoppingAgentManagement{recordingAgentManagement: &recordingAgentManagement{}}
	env, alice := newModelSourceEnv(t, management, &modelSourceComputers{})
	bob := seedPeerHuman(t, env)
	const task, room = "task-resource", "room-resource"
	insertRuntimeRoomMembership(t, env.pool, room)
	seedTaskActivityParticipant(t, env, task, room)
	ctx := t.Context()
	service := agentruntimestate.New(env.pool)
	execution, err := service.EnsureContext(ctx, agentruntimestate.EnsureContextInput{Ref: agentruntimestate.ContextRef{Kind: "alter_ego", AgentID: testRuntimeAgentID, TaskID: task}, TargetResidency: "active"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.pool.Exec(ctx, `INSERT INTO agent_local_runs(run_id,context_key,status,started_at,usage) VALUES('run-resource',$1,'running',clock_timestamp(),'{"operation-resource":[]}')`, execution.Context.ContextKey); err != nil {
		t.Fatal(err)
	}
	const path = "/v0/tenants/" + acmeTenant + "/local-computers/computer_acme_alice/processes"
	if status, _, body := env.request(bob, http.MethodGet, path, nil, ""); status != http.StatusNotFound {
		t.Fatalf("non-owner: %d %s", status, body)
	}
	read := func() []public.ComputerProcess {
		t.Helper()
		status, headers, body := env.request(alice, http.MethodGet, path, nil, "")
		if status != 200 || headers.Get("Cache-Control") != "no-store" || strings.Contains(string(body), "operation-resource") || strings.Contains(string(body), "run-resource") {
			t.Fatalf("process view: %d %s", status, body)
		}
		var view public.ComputerProcessView
		decode(t, body, &view)
		if !view.Partial || len(view.Processes) != 4 || view.ComputerId != "computer_acme_alice" || view.Stale || view.Generation != "sample" {
			t.Fatalf("view: %s", body)
		}
		return view.Processes
	}
	rows := read()
	for _, p := range rows[:2] {
		if len(p.Targets) != 1 || p.Targets[0].AgentId != testRuntimeAgentID || p.Targets[0].TaskId == nil || *p.Targets[0].TaskId != task || p.Targets[0].RoomId == nil || *p.Targets[0].RoomId != room {
			t.Fatalf("missing task destination: %+v", p)
		}
	}
	if rows[2].Category != "unknown" || len(rows[2].Targets) > 0 || rows[3].CpuPercent != nil || rows[3].RssBytes != nil || rows[3].Reason == nil || *rows[3].Reason != "permission_denied" {
		t.Fatalf("unverified rows: %+v", rows)
	}
	if _, err := env.pool.Exec(ctx, `UPDATE rooms SET deletion_started_at=now(),deletion_started_by_actor_id='actor_acme_alice' WHERE id=$1`, room); err != nil {
		t.Fatal(err)
	}
	if p := read()[0]; len(p.Targets) != 1 || p.Targets[0].RoomId != nil {
		t.Fatalf("deleting Room exposed: %+v", p)
	}
	if _, err := env.pool.Exec(ctx, `UPDATE agent_local_runs SET status='canceled',terminal='{"type":"canceled"}',finished_at=now() WHERE run_id='run-resource'`); err != nil {
		t.Fatal(err)
	}
	if p := read()[0]; len(p.Targets) != 0 || p.Category != "unknown" || len(management.stopped) > 0 {
		t.Fatalf("retired run: %+v", p)
	}
}
