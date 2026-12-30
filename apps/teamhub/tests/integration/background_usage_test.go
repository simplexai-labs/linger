package integration_test

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/agentregistry"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/agentruntimestate"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/document"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/jobs"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/personalprofile"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/store"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/voice"
	"github.com/simplexai-labs/linger/contracts-go/teamhubinternal"
	httpapi "github.com/simplexai-labs/linger/contracts-go/teamhubpublic"
)

func TestNightlyWikiPauseAndAttributedUsage(t *testing.T) {
	allowParallelIntegrationTest(t)
	const tenant, account = "tenant_document_a", "account_document_a"
	generator := &retryingUnifiedWikiGenerator{}
	f := newUnifiedWikiDispatchCase(t, "nightly", generator, document.WikiRefreshDispatchOptions{GenerationTimeout: time.Hour, MaxAttempts: 3})
	policies := agentregistry.New(f.pool, nil, nil, nil, nil)
	runtime := agentruntimestate.New(f.pool)
	record := func(id, outcome, measurement string, tokens int) {
		t.Helper()
		raw := []byte(fmt.Sprintf(`[{"provider":"openai","model":"wiki-model","input":%d,"cache_read":0,"cache_write":0,"output":0}]`, tokens))
		if measurement == "unknown" {
			raw = []byte("[]")
		}
		for range 3 {
			err := runtime.RecordUsageTotals(f.ctx, agentruntimestate.RecordUsageTotalsInput{RuntimeType: "codex", Usage: raw, Attribution: &teamhubinternal.UsageAttribution{
				AgentId: "agent_document_a", InvokeId: &id, ExecutionClass: "background", TaskKind: "wiki", TaskSubkind: "nightly", Outcome: outcome, Measurement: measurement,
			}})
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	work := func(attempt int) error { return f.dispatcher.WorkRefresh(f.ctx, f.admission.ID, attempt) }
	if err := work(1); err == nil || generator.attempts != 1 {
		t.Fatalf("first attempt: %v", err)
	}
	record("first", "failed", "measured", 7)
	if _, err := f.pool.Exec(f.ctx, `INSERT INTO another_me_background_failures(agent_actor_id,tenant_id,consecutive_failures,reason,last_failed_at)
 VALUES('actor_agent_a','tenant_document_a',1,'unknown',now())`); err != nil {
		t.Fatal(err)
	}
	seedAnotherMeComputers(t, f.pool)
	bindLocalFixtureRegistration(t, f.pool, "actor_agent_a")
	if _, err := f.pool.Exec(f.ctx, `UPDATE agent_registrations SET agent_type='anotherme',represented_human_actor_id='actor_human_a',receives_all_messages=true WHERE actor_id='actor_agent_a';
 UPDATE local_computers SET daemon_version='1.0.0',runtime_diagnostics='[{"type":"codex","status":"ready"},{"type":"claude","status":"ready","models":[{"id":"wiki-model","label":"Wiki"}]},{"type":"pi","status":"error","models":[{"id":"unavailable","label":"Unavailable"}]}]' WHERE owner_actor_id='actor_human_a'`); err != nil {
		t.Fatal(err)
	}
	for _, invalid := range []string{"other-computer", "codex-default", "unavailable"} {
		if _, err := policies.UpdateBackgroundModel(f.ctx, account, tenant, "wiki", httpapi.UpdateBackgroundModel{OverrideModel: &invalid}); !errors.Is(err, agentruntimestate.ErrInvalid) {
			t.Fatalf("invalid model %q: %v", invalid, err)
		}
	}
	paused, model := true, "wiki-model"
	patch := httpapi.UpdateBackgroundModel{Paused: &paused, OverrideModel: &model}
	item, err := policies.UpdateBackgroundModel(f.ctx, account, tenant, "wiki", patch)
	if err != nil || !item.Paused || item.Revision != 1 || item.Source != "override" {
		t.Fatalf("pause: %+v %v", item, err)
	}
	if _, err = policies.UpdateBackgroundModel(f.ctx, account, tenant, "wiki", patch); !errors.Is(err, agentruntimestate.ErrConflict) {
		t.Fatalf("stale revision: %v", err)
	}
	if _, err = policies.UpdateBackgroundModel(f.ctx, account, tenant, "context_compaction", patch); !errors.Is(err, agentruntimestate.ErrInvalid) {
		t.Fatalf("native model: %v", err)
	}
	for range 3 {
		var snooze *rivertype.JobSnoozeError
		if err := work(2); !errors.As(err, &snooze) || generator.attempts != 1 {
			t.Fatalf("paused dispatch: attempts=%d, err=%v", generator.attempts, err)
		}
	}
	var failures int
	if err := f.pool.QueryRow(f.ctx, `SELECT consecutive_failures FROM another_me_background_failures WHERE agent_actor_id='actor_agent_a'`).Scan(&failures); err != nil || failures != 1 {
		t.Fatalf("pause changed the failure count: %d %v", failures, err)
	}
	paused = false
	item, err = policies.UpdateBackgroundModel(f.ctx, account, tenant, "wiki", httpapi.UpdateBackgroundModel{ExpectedRevision: 1, Paused: &paused})
	if err != nil || item.Paused || item.EffectiveModel != model {
		t.Fatalf("resume: %+v %v", item, err)
	}
	if err = work(2); err != nil || generator.attempts != 2 {
		t.Fatalf("retry: %v", err)
	}
	record("retry", "completed", "measured", 11)
	read := func(accountID string, params httpapi.GetTokenUsageParams) httpapi.UsageReport {
		t.Helper()
		r, err := policies.TokenUsage(f.ctx, accountID, tenant, params)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	report := read(account, httpapi.GetTokenUsageParams{})
	if s := report.Summary; s.Attempts != 2 || s.MeasuredTokens == nil || *s.MeasuredTokens != 18 || s.EstimatedTokens != nil || len(report.Events) != 2 || report.Events[1].Outcome != "failed" {
		t.Fatalf("receipts: %+v", report)
	}
	t.Log("Wiki paused dispatches=0, resumed attempts=2, measured tokens=18 after two replays per receipt")
	record("zero", "completed", "measured", 0)
	record("missing", "completed", "unknown", 0)
	record("estimate", "completed", "estimated", 4)
	zone, limit := "America/New_York", 2
	params := httpapi.GetTokenUsageParams{Timezone: &zone, Limit: &limit}
	report = read(account, params)
	if s := report.Summary; s.Attempts != 5 || s.MeasuredTokens == nil || *s.MeasuredTokens != 18 || s.EstimatedTokens == nil || *s.EstimatedTokens != 4 || s.UnknownCount != 1 || report.NextCursor == nil || len(report.Events) != 2 {
		t.Fatalf("summary: %+v", report)
	}
	if e := report.Events[1]; e.Measurement != "unknown" || e.Tokens != nil || e.MissingReason == nil {
		t.Fatalf("missing: %+v", e)
	}
	params.Cursor = report.NextCursor
	if next := read(account, params); len(next.Events) != 2 || next.Events[0].Tokens == nil || *next.Events[0].Tokens != 0 || next.Summary.Attempts != 5 {
		t.Fatalf("page: %+v", next)
	}
	params = httpapi.GetTokenUsageParams{Model: &model}
	if filtered := read(account, params); filtered.Summary.Attempts != 4 || filtered.Summary.UnknownCount != 0 {
		t.Fatalf("model filter: %+v", filtered)
	}
	task, id := "context_compaction", "first"
	for range 2 {
		err = runtime.RecordUsageTotals(f.ctx, agentruntimestate.RecordUsageTotalsInput{RuntimeType: "codex", Usage: []byte("[]"), Attribution: &teamhubinternal.UsageAttribution{
			AgentId: "agent_document_a", CompactId: &id, ExecutionClass: "background", TaskKind: task, TaskSubkind: "native_session", Outcome: "compacted", Model: &model, Measurement: "unknown",
		}})
		if err != nil {
			t.Fatal(err)
		}
	}
	compact := read(account, httpapi.GetTokenUsageParams{TaskKind: &task})
	if compact.Summary.Attempts != 1 || compact.Summary.MeasuredTokens != nil || compact.Summary.UnknownCount != 1 {
		t.Fatalf("compaction: %+v", compact)
	}
	var count int
	if err = f.pool.QueryRow(f.ctx, `SELECT compaction_count FROM agent_usage_totals WHERE model='wiki-model'`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("legacy compaction count: %d %v", count, err)
	}
	if _, err = f.pool.Exec(f.ctx, `INSERT INTO accounts(id,email,password_hash) VALUES ('other','other@example.com','x');
 INSERT INTO actors(id,tenant_id,kind,display_name,account_id) VALUES ('owner_b','tenant_document_a','human','Owner B','other')`); err != nil {
		t.Fatal(err)
	}
	if other := read("other", httpapi.GetTokenUsageParams{}); other.Summary.Attempts != 0 || len(other.Events) != 0 || other.Summary.MeasuredTokens != nil {
		t.Fatalf("other owner: %+v", other)
	}
	models, err := policies.BackgroundModels(f.ctx, "other", tenant)
	if err != nil || len(models.Items) != 10 || models.Items[0].Revision != 0 || len(models.Bindings) != 0 {
		t.Fatalf("other policies: %+v %v", models, err)
	}
}

type memoryDispatchProbe struct{ profile, tracking atomic.Int32 }

func (p *memoryDispatchProbe) SyncProfileMemory(context.Context, string, string) error {
	p.profile.Add(1)
	return nil
}
func (p *memoryDispatchProbe) RefreshPocketNoteTracking(context.Context, string, string, string) error {
	p.tracking.Add(1)
	return nil
}

func TestPausedMemoryRiverJobsResumeWithoutSpendingAttempts(t *testing.T) {
	allowParallelIntegrationTest(t)
	env := newPersistentSessionEnv(t)
	ctx := t.Context()
	const owner = "actor_acme_alice"
	profile := personalprofile.ProfileMemorySyncArgs{TenantID: acmeTenant, OwnerActorID: owner}
	note := voice.PocketNoteTrackingArgs{TenantID: acmeTenant, OwnerActorID: owner, Date: voice.PocketNoteDay(time.Now()).Format(voice.PocketNoteDateLayout)}
	probe := &memoryDispatchProbe{}
	register := func(workers *river.Workers) {
		personalprofile.AddMemorySyncWorker(workers, personalprofile.New(env.pool, nil, nil), probe)
		voice.AddPocketNoteTrackingWorker(workers, store.New(env.pool), probe)
	}
	tx, err := env.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	for _, args := range []river.JobArgs{profile, note} {
		if err := jobs.InsertTx(ctx, tx, args, nil); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = tx.Exec(ctx, `INSERT INTO background_model_policies(tenant_id,owner_actor_id,task_kind,paused,revision)
 VALUES ($1,$2,'tracking_items',true,1),($1,$2,'memory_daily_weekly',true,1)`, acmeTenant, owner); err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	kinds := []string{profile.Kind(), note.Kind()}
	for i := 0; i < 2; i++ {
		if err = runJobsOnce(ctx, env.pool, register, kinds...); err != nil {
			t.Fatal(err)
		}
		if probe.profile.Load() != int32(i) || probe.tracking.Load() != int32(i) {
			t.Fatalf("pass %d: profile=%d tracking=%d", i, probe.profile.Load(), probe.tracking.Load())
		}
		if i == 0 {
			if _, err = env.pool.Exec(ctx, `UPDATE background_model_policies SET paused=false,revision=2`); err != nil {
				t.Fatal(err)
			}
			tag, err := env.pool.Exec(ctx, `UPDATE river_job SET state='available',scheduled_at=now() WHERE kind=ANY($1) AND state='scheduled' AND attempt=0`, kinds)
			if err != nil || tag.RowsAffected() != 2 {
				t.Fatalf("snoozed jobs with zero attempts: %d %v", tag.RowsAffected(), err)
			}
		}
	}
}
