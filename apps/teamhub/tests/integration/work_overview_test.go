package integration_test

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/flynn/noise"
	"github.com/riverqueue/river"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/agentruntimestate"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/collaboration"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/config"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/jobs"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/mobilegateway"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/pairedphone"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/proactive"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/reminder"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/workitem"
	httpapi "github.com/simplexai-labs/linger/contracts-go/teamhubpublic"
)

func overviewPhone(t *testing.T, env *testEnv) *mobilePhone {
	t.Helper()
	ctx := t.Context()
	phones := pairedphone.New(env.pool)
	invite, err := phones.CreateInvite(ctx, "account_alice")
	if err != nil {
		t.Fatal(err)
	}
	static, err := noise.DH25519.GenerateKeypair(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	paired, err := phones.Pair(ctx, mobilegateway.PairRequest{Invite: invite.Token, PublicKey: static.Public, Platform: "ios"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = phones.Approve(ctx, "account_alice", paired.ID); err != nil {
		t.Fatal(err)
	}
	secret := make([]byte, 32)
	_, _ = rand.Read(secret)
	key, err := mobilegateway.NewStaticKey(secret)
	if err != nil {
		t.Fatal(err)
	}
	gateway := mobilegateway.New(mobilegateway.Config{Key: key}, env.server.Config.Handler, phones, slog.Default())
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go gateway.ServeLAN(ctx, l)
	return dialMobilePhone(t, "ws://"+l.Addr().String(), key.Public(), static, map[string]any{"type": "resume"})
}

type overviewSweep struct{}

func (overviewSweep) Kind() string { return "maintenance.stale_work_items" }

func TestUnifiedWorkOverview(t *testing.T) {
	allowParallelIntegrationTest(t)
	f := newListenerGrantFixture(t, func(w http.ResponseWriter, r *http.Request) { t.Error("pending batch must drain before fetching") }, func(context.Context, proactive.EventJudgeRequest) (string, error) { return "", nil })
	env, ctx := f.env, t.Context()
	alice := env.login("alice", alicePassword)
	phone := overviewPhone(t, env)
	const base = "/v0/tenants/tenant_acme/"
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := f.pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	read := func(path string, mobile bool, target any) {
		t.Helper()
		var code int
		var raw []byte
		if mobile {
			code, raw, _ = phone.do("GET", path, nil)
		} else {
			code, _, raw = env.request(alice, "GET", path, nil, "")
		}
		if code != 200 {
			t.Fatalf("%s mobile=%v: %d %s", path, mobile, code, raw)
		}
		decode(t, raw, target)
	}
	seedPeerHumanActor(t, f.pool)
	// Expired onboarding cards can still be pending until their River job runs.
	exec("UPDATE decisions SET expires_at=now() WHERE kind LIKE 'profile_setup_%'")
	seedRegisteredAgentComputers(t, f.pool)
	room := createPrivateRoom(t, env, alice, "Concurrent work", "work-overview-room")
	if code, body := putRoomMember(t, env, alice, room, "actor_acme_official", "member"); code != 200 {
		t.Fatalf("%d %s", code, body)
	}
	ensured, err := agentruntimestate.New(f.pool).EnsureContext(ctx, agentruntimestate.EnsureContextInput{Ref: agentruntimestate.ContextRef{Kind: "meta", AgentID: acmeOfficialAgentManagementID, RoomID: room}, TargetResidency: "active"})
	if err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO agent_local_runs(run_id,context_key,status,status_room_id,started_at,finished_at,terminal) VALUES
 ('overview-running',$1,'running',$2,now(),NULL,NULL),('overview-queued',$1,'queued',$2,NULL,NULL,NULL),
 ('overview-failed',$1,'failed',$2,now(),now(),'{"type":"failed"}')`, ensured.Context.ContextKey, room)
	exec(`INSERT INTO agent_local_runs(run_id,context_key,status,status_room_id,started_at,finished_at,terminal,claim_not_before) VALUES
 ('backoff',$1,'queued',$2,NULL,NULL,NULL,now()+interval '1 hour'),
 ('old-failure',$1,'failed',$2,now()-interval '26 hours',now()-interval '25 hours','{"type":"failed"}',NULL)`, ensured.Context.ContextKey, room)
	task, _ := createFixtureDelegatedTask(t, env, room, "overview")
	exec(`UPDATE work_items SET task_execution_status='waiting_for_approval',task_execution_revision=task_execution_revision+1,task_execution_reason_code='pending_approval' WHERE id=$1`, task)
	mine := pendingRoomCreationCard(t, env, room, "overview-owner")
	other := createPendingRoomCreationApproval(t, env, room, "overview-other")
	exec("UPDATE decisions SET decider_actor_id='actor_acme_bob' WHERE id=$1", other)
	tip := createPendingRoomCreationApproval(t, env, room, "overview-tip")
	exec(`UPDATE decisions SET kind='search_key',view='{"reason":"setup_tip"}' WHERE id=$1`, tip)
	snapshot := func() httpapi.WorkOverview {
		t.Helper()
		var desktop, mobile httpapi.WorkOverview
		read(base+"work-overview", false, &desktop)
		read(base+"work-overview", true, &mobile)
		if desktop.Revision == "" || desktop.Revision != mobile.Revision || !reflect.DeepEqual(desktop.NeedsYou, mobile.NeedsYou) || !reflect.DeepEqual(desktop.LiveCenter, mobile.LiveCenter) {
			t.Fatalf("snapshot mismatch: %+v vs %+v", desktop, mobile)
		}
		return desktop
	}
	before := snapshot()
	categories := map[string]httpapi.LiveWorkCategory{}
	for _, item := range before.LiveCenter {
		if item.RoomId != room {
			continue
		}
		if item.RunId != nil {
			categories[*item.RunId] = item.Category
		} else if item.TaskId != nil {
			categories[*item.TaskId] = item.Category
		}
	}
	if categories["backoff"] != "" || categories["old-failure"] != "" {
		t.Errorf("ineligible Runs in Live Center: %v", categories)
	}
	if categories["overview-running"] != "running" || categories["overview-queued"] != "queued" || categories["overview-failed"] != "failed" || categories[task] != "waiting" || len(before.NeedsYou) != 1 || *before.NeedsYou[0].DecisionId != mine.DecisionID || *before.NeedsYou[0].MessageId != mine.MessageID {
		t.Fatalf("wrong work: %+v", before)
	}
	code, body, _ := phone.doWithKey("POST", "/v0/decisions/"+mine.DecisionID, map[string]any{"decision": "deny", "expected_version": 1, "comment": "Later"}, "overview-mobile-deny")
	if code != 200 {
		t.Fatalf("decision: %d %s", code, body)
	}
	if after := snapshot(); len(after.NeedsYou) != 0 || after.Revision == before.Revision {
		t.Fatalf("stale actions: %+v", after)
	}
	checkTakeover := func(actor string, want bool) {
		t.Helper()
		overview, err := collaboration.New(f.pool, nil, nil, nil, nil, slog.Default()).WorkOverview(ctx, acmeTenant, actor, "overview-running")
		if err != nil {
			t.Fatal(err)
		}
		if slices.ContainsFunc(overview.NeedsYou, func(action httpapi.PersonalAction) bool {
			return action.Kind == "browser_takeover" && action.RoomId == room
		}) != want {
			t.Fatal("incorrect browser takeover authority")
		}
	}
	checkTakeover("actor_acme_alice", true)
	checkTakeover("actor_acme_bob", false)

	event := reminder.ListenerEvent{Source: "gmail", EventID: "same", MessageID: "same", Subject: "Review", Summary: "Review"}
	cursor, _ := json.Marshal(map[string]any{"v": "100", "grant": f.grant, "pending": []reminder.ListenerEvent{event, event}})
	exec("UPDATE room_routine_listeners SET poll_cursor=$1 WHERE id=$2", string(cursor), f.binding)
	f.waitJob(t, f.enqueue(t, reminder.PollArgs{BindingID: f.binding}, nil))
	if countRows(t, env, `SELECT count(*) FROM river_job WHERE kind='proactive.event' AND args->'event'->>'external_id'='same'`) != 1 {
		t.Fatal("expected one downstream event job")
	}
	if countRows(t, env, `SELECT count(*) FROM routine_event_deliveries WHERE upstream_event_id='same'`) != 1 || countRows(t, env, `SELECT count(*) FROM room_routine_listeners WHERE id=$1 AND poll_cursor::jsonb->'pending' IS NULL`, f.binding) != 1 {
		t.Fatal("duplicate batch did not commit once and advance")
	}
	var desktop, mobile httpapi.AutomationPage
	read(base+"automations", false, &desktop)
	read(base+"automations", true, &mobile)
	if !reflect.DeepEqual(desktop, mobile) || len(desktop.CapabilityMatrix) != 3 {
		t.Fatal("automation mismatch")
	}
	for _, tier := range []httpapi.AutomationTier{"P1", "P2"} {
		if !slices.ContainsFunc(desktop.Items, func(item httpapi.Automation) bool {
			return item.Routine.Id == "routine_revoke" && item.Tier == tier && item.LastOutcome == "succeeded" && item.LastSuccessAt != nil
		}) {
			t.Fatalf("missing %s in %+v", tier, desktop)
		}
	}
	var first, second httpapi.AutomationPage
	read(base+"automations?limit=1", false, &first)
	if !first.Page.HasMore || first.Page.NextCursor == nil {
		t.Fatal("missing next page")
	}
	read(base+"automations?limit=1&cursor="+*first.Page.NextCursor, true, &second)
	if len(second.Items) != 1 || first.Items[0].Id == second.Items[0].Id {
		t.Fatal("cursor did not advance")
	}
	for _, enabled := range []bool{false, true} {
		var desktop, mobile httpapi.AutomationPage
		var routine httpapi.Routine
		read(base+"automations", true, &mobile)
		for _, entry := range mobile.Items {
			if entry.Routine.Id == "routine_revoke" {
				routine = entry.Routine
				break
			}
		}
		status, raw, _ := phone.do("PATCH", "/v0/routines/"+routine.Id, map[string]any{"expected_revision": routine.Revision, "enabled": enabled})
		if status != 200 {
			t.Fatalf("listener switch: %d %s", status, raw)
		}
		read(base+"automations", false, &desktop)
		for _, entry := range desktop.Items {
			if entry.Routine.Id == routine.Id && (entry.Routine.Enabled != enabled || (!enabled && entry.NextRunAt != nil)) {
				t.Fatalf("switch want %t, got %+v", enabled, entry)
			}
		}
	}
	item := createLinkedWorkItem(t, env, alice, "overview", room)
	path := "/v0/work-items/" + item.ID
	detail := func() httpapi.WorkItem {
		t.Helper()
		var a, b httpapi.WorkItem
		read(path, false, &a)
		read(path, true, &b)
		if !reflect.DeepEqual(a, b) || a.State == "resolved" {
			t.Fatalf("work mismatch %+v %+v", a, b)
		}
		return a
	}
	scan := func(at time.Time, want int) {
		t.Helper()
		if _, err := workitem.New(f.pool).ScanStale(ctx, at); err != nil {
			t.Fatal(err)
		}
		if countRows(t, env, "SELECT count(*) FROM work_item_stale_reminders WHERE work_item_id=$1", item.ID) != want || (detail().StaleReminderAt != nil) != (want > 0) {
			t.Fatalf("wrong reminder count at %v", at)
		}
	}
	due := detail().LastProgressAt.Add(72 * time.Hour)
	scan(due.Add(-time.Second), 0)
	scan(due, 1)
	scan(due, 1)

	// Restart both HTTP and River over the same database. Move the persisted
	// timestamp into the worker's clock domain for the retry of this revision.
	env.server.Close()
	env.application.Close()
	exec("UPDATE work_items SET last_progress_at=now()-interval '72 hours' WHERE id=$1", item.ID)
	restarted, err := newTestApp(ctx, config.ForTest(func(c *config.Config) {
		c.DatabaseURL = env.databaseURL
		c.ArtifactStorageRoot = t.TempDir()
		c.CookieName = "teamhub_session"
		c.SessionTTL = time.Hour
		c.Jobs.PollInterval = riverTestPollInterval
	}), riverTestOnlyOptions()...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(restarted.Close)
	env.server = httptest.NewServer(restarted.Handler())
	registerIntegrationServerCleanup(t, env.server)
	phone = overviewPhone(t, env)
	job := f.enqueue(t, overviewSweep{}, &river.InsertOpts{Queue: jobs.QueueMaintenance, MaxAttempts: 1})
	f.waitJob(t, job)
	if countRows(t, env, "SELECT count(*) FROM river_job WHERE id=$1 AND state='completed'", job) != 1 || detail().StaleReminderAt == nil {
		t.Fatal("stale reminder was lost on restart")
	}
	var recovered httpapi.AutomationPage
	read(base+"automations", true, &recovered)
	if !slices.ContainsFunc(recovered.Items, func(i httpapi.Automation) bool {
		return i.Routine.Id == "routine_revoke" && i.Tier == "P2" && i.Routine.Enabled && i.LastSuccessAt != nil
	}) {
		t.Fatal("listener did not recover")
	}
	change := func(method, suffix, key string, payload any) {
		t.Helper()
		status, raw, _ := phone.doWithKey(method, path+suffix, payload, key)
		if status != 200 && status != 201 {
			t.Fatalf("%s: %d %s", key, status, raw)
		}
	}
	lastProgress := *detail().LastProgressAt
	change("PATCH", "", "overview-title", map[string]any{"expected_version": 1, "title": "Revised", "session_room_ids": []string{room, f.room}})
	change("POST", "/comments", "overview-comment", map[string]any{"body": "Checking in", "segments": []map[string]string{{"type": "text", "content": "Checking in"}}})
	scan(due, 1)
	if value := detail(); *value.ProgressRevision != 1 || !value.LastProgressAt.Equal(lastProgress) || len(*value.SessionRoomIds) != 2 {
		t.Fatal("metadata changed progress or lost sessions")
	}
	change("PATCH", "", "overview-progress", map[string]any{"expected_version": detail().Version, "progress": "submitted"})
	progressed := detail()
	if *progressed.ProgressRevision != 2 || progressed.StaleReminderAt != nil {
		t.Fatal("progress did not clear reminder")
	}
	due = progressed.LastProgressAt.Add(72 * time.Hour)
	scan(due.Add(-time.Second), 0)
	scan(due, 1)
	change("POST", "/transitions", "overview-transition", map[string]any{"expected_version": detail().Version, "state": "in_progress"})
	if value := detail(); *value.ProgressRevision != 3 || value.StaleReminderAt != nil {
		t.Fatal("transition did not clear reminder")
	}
	change("PATCH", "", "overview-artifact", map[string]any{"expected_version": detail().Version, "progress": "deliverable_accepted"})
	if value := detail(); *value.ProgressRevision != 4 || value.StaleReminderAt != nil {
		t.Fatal("deliverable did not advance progress")
	}
	review := createPendingRoomCreationApproval(t, env, room, "runtime-review")
	exec(`UPDATE decisions SET kind='runtime_permission',request=jsonb_build_object('context_key',$1::text,'runtime',jsonb_build_object('execution_run_ref','overview-running')) WHERE id=$2`, ensured.Context.ContextKey, review)
	if current := snapshot(); len(current.NeedsYou) != 1 || current.NeedsYou[0].Kind != "runtime_permission" {
		t.Fatal("missing personal permission review")
	}
	exec("UPDATE decisions SET expires_at=now() WHERE id=$1", review)
	if current := snapshot(); len(current.NeedsYou) != 0 {
		t.Fatal("expired review was resurrected")
	}
	exec(`INSERT INTO agent_local_runs(run_id,context_key,status,status_room_id,started_at,finished_at,terminal)
        SELECT 'failed-'||n,$1,'failed',$2,now(),now(),'{"type":"failed"}' FROM generate_series(1,201) n`, ensured.Context.ContextKey, room)
	if live := snapshot().LiveCenter; len(live) != 200 || !slices.ContainsFunc(live, func(item httpapi.LiveWork) bool { return item.RunId != nil && *item.RunId == "overview-running" }) {
		t.Fatal("recent failures must not displace active work from the bounded snapshot")
	}
	createPendingRoomCreationApproval(t, env, room, "revoked")
	if code, _, raw := env.request(alice, "PUT", "/v0/rooms/"+room+"/participation", map[string]string{"status": "left"}, "overview-leave"); code != 200 {
		t.Fatalf("leave: %d %s", code, raw)
	}
	checkTakeover("actor_acme_alice", false)
	if current := snapshot(); len(current.NeedsYou) != 0 || slices.Contains(*detail().SessionRoomIds, room) {
		t.Fatal("left Room still contributed an action or link")
	}
}

func TestConcurrentWorkItemParents(t *testing.T) {
	allowParallelIntegrationTest(t)
	env, alice := newWorkItemEnv(t)
	a := createLinkedWorkItem(t, env, alice, "parent-a", "")
	b := createLinkedWorkItem(t, env, alice, "parent-b", "")
	start := make(chan struct{})
	results := make(chan int, 2)
	for _, edge := range [][2]string{{a.ID, b.ID}, {b.ID, a.ID}} {
		go func() {
			<-start
			status, _, _ := env.request(alice, "PATCH", "/v0/work-items/"+edge[0], map[string]any{"expected_version": 1, "parent_work_item_id": edge[1]}, "parent-"+edge[0])
			results <- status
		}()
	}
	close(start)
	codes := []int{<-results, <-results}
	slices.Sort(codes)
	if !slices.Equal(codes, []int{200, 400}) {
		t.Fatalf("opposing parent writes returned %v", codes)
	}
	var parent, child httpapi.WorkItem
	for _, id := range []string{a.ID, b.ID} {
		status, _, body := env.request(alice, "GET", "/v0/work-items/"+id, nil, "")
		if status != 200 {
			t.Fatal(status)
		}
		var item httpapi.WorkItem
		decode(t, body, &item)
		if item.ParentWorkItemId == nil {
			parent = item
		} else {
			child = item
		}
	}
	if child.ParentWorkItemId == nil || *child.ParentWorkItemId != parent.Id || !slices.Equal(*parent.ChildWorkItemIds, []string{child.Id}) {
		t.Fatal("inconsistent hierarchy")
	}
}
