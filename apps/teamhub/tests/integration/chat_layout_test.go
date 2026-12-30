package integration_test

import (
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"

	httpapi "github.com/simplexai-labs/linger/contracts-go/teamhubpublic"
)

const chatLayoutPath = "/v0/tenants/" + acmeTenant + "/me/chat-layout"

func verifyMobileChatLayout(t *testing.T, env *testEnv, alice *http.Client, phone *mobilePhone) {
	t.Helper()
	edit := httpapi.UpdateChatLayoutRequest{Groups: []httpapi.ChatGroup{{GroupId: "work", Name: "Desk"}}, Placements: []httpapi.ChatPlacement{}}
	phoneEdit := httpapi.UpdateChatLayoutRequest{Groups: []httpapi.ChatGroup{{GroupId: "phone", Name: "Mobile"}}, Placements: []httpapi.ChatPlacement{}}
	done := make(chan int, 1)
	go func() {
		defer close(done)
		status, _, _ := env.request(alice, http.MethodPut, chatLayoutPath, edit, "")
		done <- status
	}()
	mobile, _, _ := phone.do(http.MethodPut, chatLayoutPath, phoneEdit)
	desktop := <-done
	if !(desktop == 200 && mobile == 409 || desktop == 409 && mobile == 200) {
		t.Fatalf("concurrent layout writes: desktop=%d, phone=%d", desktop, mobile)
	}
	if mobile == 200 {
		edit = phoneEdit
	}
	status, body, _ := phone.do(http.MethodGet, chatLayoutPath, nil)
	var layout httpapi.ChatLayout
	decode(t, body, &layout)
	if status != 200 || layout.Revision != 1 || !reflect.DeepEqual(layout.Groups, edit.Groups) {
		t.Fatalf("phone layout: %d %s", status, body)
	}
}

func TestPersonalChatLayout(t *testing.T) {
	allowParallelIntegrationTest(t)
	env, alice := newAgentRegistrationEnv(t, &recordingAgentManagement{})
	bob := seedPeerHuman(t, env)
	one := env.createRoom(alice, acmeTenant, "One", "")
	two := env.createRoom(alice, acmeTenant, "Two", "")
	private := env.createRoom(bob, acmeTenant, "Private", "")
	env.createMessage(alice, one, "Keep this message", "layout-message")
	seedPeerAgent(t, env, "layout_peer")
	status, _, body := env.request(alice, http.MethodPost, "/v0/tenants/"+acmeTenant+"/direct-rooms", map[string]string{"peer_actor_id": "layout_peer"}, "")
	var direct struct {
		ID string `json:"id"`
	}
	decode(t, body, &direct)
	if status/100 != 2 || direct.ID == "" {
		t.Fatalf("open direct: %d %s", status, body)
	}

	read := func(client *http.Client) httpapi.ChatLayout {
		t.Helper()
		code, _, data := env.request(client, http.MethodGet, chatLayoutPath, nil, "")
		if code != 200 {
			t.Fatalf("read layout: %d %s", code, data)
		}
		var l httpapi.ChatLayout
		decode(t, data, &l)
		return l
	}
	first, second := "work", "home"
	edit := httpapi.UpdateChatLayoutRequest{
		Groups:     []httpapi.ChatGroup{{GroupId: first, Name: "Work"}, {GroupId: second, Name: "Home"}},
		Placements: []httpapi.ChatPlacement{{RoomId: one, GroupId: &first}, {RoomId: two, GroupId: &first}, {RoomId: direct.ID, GroupId: &second}},
	}
	save := func() {
		t.Helper()
		code, _, data := env.request(alice, http.MethodPut, chatLayoutPath, edit, "")
		if code != 200 {
			t.Fatalf("save: %d %s", code, data)
		}
		edit.ExpectedRevision++
		want := httpapi.ChatLayout{Groups: edit.Groups, Placements: edit.Placements, Revision: edit.ExpectedRevision}
		if got := read(alice); !reflect.DeepEqual(got, want) {
			t.Fatalf("got %+v, want %+v", got, want)
		}
	}
	save()
	edit.Groups[0].Name = "Projects"
	edit.Groups[0], edit.Groups[1] = edit.Groups[1], edit.Groups[0]
	edit.Placements[0], edit.Placements[1] = edit.Placements[1], edit.Placements[0]
	edit.Placements[2].GroupId = &first
	save()
	before := read(alice)
	edit.Placements = append(edit.Placements, httpapi.ChatPlacement{RoomId: private})
	if code, _, _ := env.request(alice, http.MethodPut, chatLayoutPath, edit, ""); code != 400 || !reflect.DeepEqual(read(alice), before) {
		t.Fatal("inaccessible Room did not roll back layout")
	}
	edit.Groups = edit.Groups[:1]
	edit.Placements = []httpapi.ChatPlacement{{RoomId: two}, {RoomId: one}}
	save()
	if got := read(bob); got.Revision != 0 || len(got.Groups)+len(got.Placements) != 0 {
		t.Fatalf("layout leaked: %+v", got)
	}
	for _, id := range []string{one, two, direct.ID} {
		if code, _, _ := env.request(alice, http.MethodGet, "/v0/rooms/"+id, nil, ""); code != 200 {
			t.Fatalf("missing room %s", id)
		}
	}
	if _, _, messages := env.request(alice, http.MethodGet, "/v0/rooms/"+one+"/messages", nil, ""); !strings.Contains(string(messages), "Keep this message") {
		t.Fatal("lost message")
	}
	if _, _, agents := env.request(alice, http.MethodGet, "/v0/tenants/"+acmeTenant+"/agents", nil, ""); !strings.Contains(string(agents), "layout_peer") {
		t.Fatal("lost Agent")
	}
}

func TestChatDirectoryDormantAgents(t *testing.T) {
	allowParallelIntegrationTest(t)
	env, alice := newAgentRegistrationEnv(t, &recordingAgentManagement{})
	seedPeerHumanActor(t, env.pool)
	if _, err := env.pool.Exec(t.Context(), `
		UPDATE local_computers SET status='offline' WHERE computer_id='computer_fixture';
		INSERT INTO actors(id,tenant_id,kind,display_name,handle,created_at)
		SELECT 'dormant_'||n,'tenant_acme','agent','Research','@research-'||n,now()-interval '1 year'
		FROM generate_series(1,203) n;
		INSERT INTO agent_registrations(actor_id,tenant_id,agent_management_id,status,instructions,runtime_model,created_by_actor_id,computer_id,local_runtime_type,workspace_grant_id,visibility_scope,created_at)
		SELECT 'dormant_'||n,'tenant_acme','manager-'||n,case when n=202 then 'revoked' else 'active' end,'Research','gpt-5',
		case when n=203 then 'actor_acme_bob' else 'actor_acme_alice' end,'computer_fixture','codex','grant_files','sponsor',now()-interval '1 year'
		FROM generate_series(1,203) n;`); err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	path := "/v0/tenants/" + acmeTenant + "/agents?limit=200"
	cursor := ""
	for {
		code, _, body := env.request(alice, http.MethodGet, path+cursor, nil, "")
		if code != 200 {
			t.Fatalf("%d %s", code, body)
		}
		var page httpapi.TenantAgentPage
		decode(t, body, &page)
		for _, agent := range page.Items {
			if strings.HasPrefix(agent.Actor.Id, "dormant_") {
				if seen[agent.Actor.Id] || agent.Actor.DisplayName != "Research" || agent.Actor.Handle == nil {
					t.Fatalf("invalid result: %+v", agent.Actor)
				}
				seen[agent.Actor.Id] = true
			}
		}
		if !page.Page.HasMore {
			break
		}
		if page.Page.NextCursor == nil {
			t.Fatal("missing cursor")
		}
		cursor = "&cursor=" + url.QueryEscape(*page.Page.NextCursor)
	}
	if cursor == "" || len(seen) != 201 || seen["dormant_202"] || seen["dormant_203"] {
		t.Fatalf("unexpected directory: %v", seen)
	}
	for _, want := range []int{http.StatusCreated, http.StatusOK} {
		code, _, body := env.request(alice, http.MethodPost, "/v0/tenants/"+acmeTenant+"/direct-rooms", map[string]string{"peer_actor_id": "dormant_99"}, "")
		if code != want || !strings.Contains(string(body), "dormant_99") {
			t.Fatalf("open dormant: %d %s", code, body)
		}
	}
}
