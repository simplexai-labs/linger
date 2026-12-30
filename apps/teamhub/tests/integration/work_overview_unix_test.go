//go:build unix

package integration_test

import (
	"crypto/rand"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"github.com/simplexai-labs/linger/apps/teamhub/internal/agentruntimestate"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/config"
	httpapi "github.com/simplexai-labs/linger/contracts-go/teamhubpublic"
)

func TestWorkOverviewTaskRooms(t *testing.T) {
	serialIntegrationTest(t, serialWallClockBound)
	dir, err := os.MkdirTemp("", "ov-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	socket := filepath.Join(dir, "daemon")
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: socket, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Chmod(socket, 0600); err != nil {
		t.Fatal(err)
	}
	var stalled atomic.Bool
	daemon := http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if stalled.Load() {
			<-r.Context().Done()
			return
		}
		_, _ = w.Write([]byte(`{"id":"takeover","runId":"delegated"}`))
	})}
	go func() { _ = daemon.Serve(listener) }()
	t.Cleanup(func() { _ = daemon.Close() })
	env := newWorkItemHTTPEnv(t, config.ForTest(func(c *config.Config) {
		c.Mobile.BrowserTakeoverSocket = socket
		c.Mobile.BrowserTakeoverSecret = rand.Text() + rand.Text()
	}))
	alice := env.login("alice", alicePassword)
	phone := overviewPhone(t, env)
	seedRegisteredAgentComputers(t, env.pool)
	origin := createPrivateRoom(t, env, alice, "Planning", "overview-origin")
	if status, body := putRoomMember(t, env, alice, origin, "actor_acme_official", "member"); status != 200 {
		t.Fatalf("agent membership: %d %s", status, body)
	}
	task, work := createFixtureDelegatedTask(t, env, origin, "rooms")
	alter, err := agentruntimestate.New(env.pool).EnsureContext(t.Context(), agentruntimestate.EnsureContextInput{
		Ref: agentruntimestate.ContextRef{Kind: "alter_ego", AgentID: acmeOfficialAgentManagementID, TaskID: task}, TargetResidency: "active"})
	if err != nil {
		t.Fatal(err)
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := env.pool.Exec(t.Context(), sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec("INSERT INTO agent_local_runs(run_id,context_key,status,status_room_id,started_at) VALUES ('delegated',$1,'running',$2,now())", alter.Context.ContextKey, work)
	const path = "/v0/tenants/tenant_acme/work-overview"
	check := func(room, name, wantStatus string, wantTakeover bool) {
		t.Helper()
		status, _, raw := env.request(alice, "GET", path, nil, "")
		if status != 200 {
			t.Fatalf("overview: %d %s", status, raw)
		}
		var page, other httpapi.WorkOverview
		decode(t, raw, &page)
		code, body, _ := phone.do("GET", path, nil)
		if code != 200 {
			t.Fatalf("phone: %d %s", code, body)
		}
		decode(t, body, &other)
		if page.Revision == "" || page.Revision != other.Revision || !reflect.DeepEqual(page.LiveCenter, other.LiveCenter) || !reflect.DeepEqual(page.NeedsYou, other.NeedsYou) {
			t.Fatal("different mobile snapshot")
		}
		var cards, takeovers int
		for _, item := range page.LiveCenter {
			if item.RoomId == work {
				t.Errorf("hidden work Room in %s card", item.Status)
			}
			if item.TaskId != nil && *item.TaskId == task {
				cards++
				if item.RoomId != room || item.RoomName != name || item.Status != wantStatus || item.RunId != nil {
					t.Errorf("unexpected task card: %+v", item)
				}
			}
		}
		for _, item := range page.NeedsYou {
			if item.Kind == "browser_takeover" {
				takeovers++
				if item.RoomId != room || item.RoomName != name || item.TaskId == nil || *item.TaskId != task {
					t.Errorf("wrong takeover source: %+v", item)
				}
			}
		}
		if cards > 1 || (cards == 1) != (wantStatus != "") || takeovers > 1 || (takeovers == 1) != wantTakeover {
			t.Errorf("got %d cards and %d takeovers, want status %q and takeover %t", cards, takeovers, wantStatus, wantTakeover)
		}
	}
	check(origin, "Planning", "running", true)
	stalled.Store(true)
	started := time.Now()
	check(origin, "Planning", "running", false)
	if time.Since(started) > 3*time.Second {
		t.Error("stalled daemon blocked overview reads")
	}
	stalled.Store(false)
	home := createPrivateRoom(t, env, alice, "Home", "overview-home")
	exec("DELETE FROM work_item_room_links WHERE work_item_id=$1 AND link_type='origin'", task)
	check("", "", "", false)
	exec(`INSERT INTO voice_live_tasks(work_item_id,room_id,owner_actor_id,home_room_id,ordinal,goal,surface)
 VALUES($1,$2,'actor_acme_alice',$3,1,'Plan','web')`, task, work, home)
	check(home, "Home", "running", true)
	leave := func(room string) {
		exec(`INSERT INTO room_member_states(room_id,actor_id,participation_epoch_id,left_at)
 SELECT room_id,actor_id,membership_epoch_id,now() FROM room_members WHERE room_id=$1 AND actor_id='actor_acme_alice'
 ON CONFLICT (room_id,actor_id) DO UPDATE SET participation_epoch_id=excluded.participation_epoch_id,left_at=now()`, room)
	}
	leave(home)
	check("", "", "", false)
	exec("UPDATE room_member_states SET left_at=NULL WHERE room_id=$1 AND actor_id='actor_acme_alice'", home)
	leave(work)
	check(home, "Home", "running", false)
	exec("UPDATE room_member_states SET left_at=NULL WHERE room_id=$1 AND actor_id='actor_acme_alice'", work)
	exec(`INSERT INTO work_item_room_links(work_item_id,tenant_id,link_type,room_id,linked_by_actor_id)
 VALUES($1,'tenant_acme','origin',$2,'actor_acme_alice')`, task, origin)
	check(origin, "Planning", "running", true)
	exec(`UPDATE agent_local_runs SET status='failed',finished_at=now(),terminal='{"type":"failed"}' WHERE run_id='delegated'`)
	exec("UPDATE work_items SET task_execution_status='failed' WHERE id=$1", task)
	check(origin, "Planning", "failed", false)
	exec("UPDATE work_items SET task_execution_updated_at=now()-interval '25 hours' WHERE id=$1", task)
	check("", "", "", false)
	exec("UPDATE work_items SET task_execution_updated_at=now(),quiet=true WHERE id=$1", task)
	check("", "", "", false)
	exec("UPDATE work_items SET quiet=false,state='resolved',resolution='completed',task_execution_status=NULL WHERE id=$1", task)
	check("", "", "", false)
}
