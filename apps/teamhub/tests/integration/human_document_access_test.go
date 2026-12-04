package integration_test

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/simplexai-labs/linger/apps/teamhub/internal/document"
)

// The Space's Human reads every active Document, whoever owns it and however
// it is bound; Get, the Library, search, the folder preview check and the SQL
// resolver agree. A Wiki page stays read-only, and the trash ends access.
func TestHumanReadsEveryActiveDocumentOfTheSpace(t *testing.T) {
	allowParallelIntegrationTest(t)
	env, _ := newRoomDocumentRealtimeEnv(t)
	ctx := context.Background()
	suffix := strconv.FormatInt(time.Now().UnixNano(), 36)
	service := document.New(env.pool)
	wikiID := "wiki_read_rule_" + suffix
	if _, err := env.pool.Exec(ctx, `INSERT INTO personal_wikis(id,tenant_id,owner_actor_id)
		VALUES($1,$2,'actor_acme_alice')`, wikiID, acmeTenant); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name, ownerID, ownerKind string
		wikiPage, writable       bool
	}{
		{name: "human", ownerID: "actor_acme_alice", ownerKind: "human", writable: true},
		{name: "agent", ownerID: "actor_acme_official", ownerKind: "agent", writable: true},
		{name: "wiki_page", ownerID: "actor_acme_official", ownerKind: "agent", wikiPage: true},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			documentID := "document_read_rule_" + testCase.name + "_" + suffix
			if _, err := env.pool.Exec(ctx, `INSERT INTO documents(
				id,tenant_id,title,format,owner_actor_id,owner_actor_kind,creator_actor_id,creator_actor_kind,status
			) VALUES($1,$2,$3,'txt',$4,$5,$4,$5,'active')`,
				documentID, acmeTenant, "Read rule "+testCase.name+" "+suffix,
				testCase.ownerID, testCase.ownerKind); err != nil {
				t.Fatal(err)
			}
			if testCase.wikiPage {
				if _, err := env.pool.Exec(ctx, `INSERT INTO document_context_bindings(
					id,tenant_id,document_id,binding_kind,wiki_id,status,role
				) VALUES($1,$2,$3,'wiki_page',$4,'active','viewer')`,
					"binding_read_rule_"+suffix, acmeTenant, documentID, wikiID); err != nil {
					t.Fatal(err)
				}
			}
			assertHumanDocumentReader(t, env, service, documentID, true, testCase.writable)
			if _, err := env.pool.Exec(ctx, `UPDATE documents SET status='trashed',
				trashed_at=GREATEST(updated_at,clock_timestamp()),updated_at=GREATEST(updated_at,clock_timestamp())
				WHERE id=$1`, documentID); err != nil {
				t.Fatal(err)
			}
			assertHumanDocumentReader(t, env, service, documentID, false, false)
		})
	}
}

func assertHumanDocumentReader(
	t *testing.T, env *testEnv, service *document.Service, documentID string, readable, writable bool,
) {
	t.Helper()
	ctx := context.Background()
	value, getErr := service.Get(ctx, "account_alice", documentID)
	if readable != (getErr == nil) || (getErr != nil && !errors.Is(getErr, document.ErrNotFound)) {
		t.Fatalf("Get readable=%t error=%v", readable, getErr)
	}
	if getErr == nil && value.Capabilities.Write != writable {
		t.Fatalf("Get write=%t want %t", value.Capabilities.Write, writable)
	}
	tx, err := env.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	preview, err := document.CanReadInTx(ctx, tx, "account_alice", documentID)
	if err != nil || preview != readable {
		t.Fatalf("CanReadInTx=%t error=%v want %t", preview, err, readable)
	}
	var title string
	if err := tx.QueryRow(ctx, `SELECT title FROM documents WHERE id=$1`, documentID).Scan(&title); err != nil {
		t.Fatal(err)
	}
	hits, err := service.Search(ctx, document.SearchInput{AccountID: "account_alice", Query: title, Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	if searched := slices.ContainsFunc(hits.Items, func(item document.Document) bool {
		return item.ID == documentID
	}); searched != readable {
		t.Fatalf("search contains=%t want %t", searched, readable)
	}
	var resolverRead, resolverWrite bool
	if err := tx.QueryRow(ctx, `SELECT coalesce(bool_or(can_read),false),coalesce(bool_or(can_write),false)
		FROM resolve_human_document_access_v2('account_alice',$1)`,
		documentID).Scan(&resolverRead, &resolverWrite); err != nil {
		t.Fatal(err)
	}
	if resolverRead != readable || resolverWrite != writable {
		t.Fatalf("resolver read=%t write=%t want %t %t", resolverRead, resolverWrite, readable, writable)
	}
}

func TestDirectRoomDocumentSourcesReflectRenamedAgent(t *testing.T) {
	allowParallelIntegrationTest(t)
	agentManagement := &recordingAgentManagement{}
	env, alice := newAgentRegistrationEnv(t, agentManagement)
	ctx := context.Background()
	suffix := strconv.FormatInt(time.Now().UnixNano(), 36)
	initialName := "New Agent"
	renamedName := "Sandbox Game Studio " + suffix

	status, _, body := env.request(alice, http.MethodPost, "/v0/tenants/"+acmeTenant+"/agents", map[string]any{
		"name":             initialName,
		"instructions":     "Build small browser games.",
		"runtime":          fixtureRuntime("gpt-5"),
		"visibility_scope": "sponsor",
	}, "direct-doc-rename-agent-"+suffix)
	if status != http.StatusCreated {
		t.Fatalf("create Agent status=%d body=%s", status, body)
	}
	var created struct {
		Actor struct {
			ID string `json:"id"`
		} `json:"actor"`
		ConfigurationRevision int64 `json:"configuration_revision"`
	}
	decode(t, body, &created)

	directRoom := requestDirectRoom(alice, env.server.URL, created.Actor.ID)
	if directRoom.err != nil || (directRoom.status != http.StatusCreated && directRoom.status != http.StatusOK) {
		t.Fatalf("create Direct Room status=%d err=%v body=%s", directRoom.status, directRoom.err, directRoom.body)
	}

	groupRoomID := "room_group_doc_source_" + suffix
	groupRoomName := "Design Room " + suffix
	if _, err := env.pool.Exec(ctx, `INSERT INTO rooms(id,tenant_id,name,description,created_by_actor_id)
		VALUES($1,$2,$3,'','actor_acme_alice')`, groupRoomID, acmeTenant, groupRoomName); err != nil {
		t.Fatal(err)
	}

	documentID := "document_direct_rename_" + suffix
	if _, err := env.pool.Exec(ctx, `INSERT INTO documents(
		id,tenant_id,title,format,owner_actor_id,owner_actor_kind,creator_actor_id,creator_actor_kind,status
	) VALUES($1,$2,'game.html','html',$3,'agent',$3,'agent','active')`,
		documentID, acmeTenant, created.Actor.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := env.pool.Exec(ctx, `INSERT INTO document_context_bindings(
		id,tenant_id,document_id,binding_kind,room_id,status,role
	) VALUES($1,$2,$3,'room',$4,'active','manager'),($5,$2,$3,'room',$6,'active','viewer')`,
		"binding_direct_rename_"+suffix, acmeTenant, documentID, directRoom.roomID,
		"binding_group_rename_"+suffix, groupRoomID); err != nil {
		t.Fatal(err)
	}

	service := document.New(env.pool)
	// Opening records the Document in Recent while the Agent still has its initial name.
	beforeDoc, err := service.Get(ctx, "account_alice", documentID)
	if err != nil {
		t.Fatal(err)
	}
	assertDocumentRoomSourceLabel(t, beforeDoc, directRoom.roomID, initialName)
	assertDocumentRoomSourceLabel(t, beforeDoc, groupRoomID, groupRoomName)

	// Rename the Agent (updating actors.display_name while rooms.name keeps the initial name).
	status, _, body = env.request(alice, http.MethodPatch, "/v0/tenants/"+acmeTenant+"/agents/"+created.Actor.ID, map[string]any{
		"name":                            renamedName,
		"expected_configuration_revision": created.ConfigurationRevision,
	}, "direct-doc-rename-patch-"+suffix)
	if status != http.StatusOK {
		t.Fatalf("rename Agent status=%d body=%s", status, body)
	}

	afterDoc, err := service.Get(ctx, "account_alice", documentID)
	if err != nil {
		t.Fatal(err)
	}
	assertDocumentRoomSourceLabel(t, afterDoc, directRoom.roomID, renamedName)
	assertDocumentRoomSourceLabel(t, afterDoc, groupRoomID, groupRoomName)

	for _, view := range []document.View{document.ViewRecent, document.ViewShared} {
		page, err := service.List(ctx, document.ListInput{
			AccountID: "account_alice",
			View:      view,
			Limit:     50,
		})
		if err != nil {
			t.Fatalf("List(%s): %v", view, err)
		}
		index := slices.IndexFunc(page.Items, func(item document.Document) bool { return item.ID == documentID })
		if index < 0 {
			t.Fatalf("List(%s) missing document %s", view, documentID)
		}
		assertDocumentRoomSourceLabel(t, page.Items[index], directRoom.roomID, renamedName)
		assertDocumentRoomSourceLabel(t, page.Items[index], groupRoomID, groupRoomName)
	}

	renamedHits, err := service.Search(ctx, document.SearchInput{
		AccountID: "account_alice",
		Query:     renamedName,
		Limit:     50,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(renamedHits.Items, func(item document.Document) bool { return item.ID == documentID }) {
		t.Fatalf("Search(%q) did not find document %s", renamedName, documentID)
	}
	staleHits, err := service.Search(ctx, document.SearchInput{
		AccountID: "account_alice",
		Query:     initialName,
		Limit:     50,
	})
	if err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(staleHits.Items, func(item document.Document) bool { return item.ID == documentID }) {
		t.Fatalf("Search(%q) still matched stale direct room name for document %s", initialName, documentID)
	}
}

func assertDocumentRoomSourceLabel(t *testing.T, doc document.Document, roomID, wantLabel string) {
	t.Helper()
	index := slices.IndexFunc(doc.From, func(source document.Source) bool {
		return source.BindingKind == "room" && source.ContextID == roomID
	})
	if index < 0 {
		t.Fatalf("document %s missing room source %s in %+v", doc.ID, roomID, doc.From)
	}
	if got := doc.From[index].Label; got != wantLabel {
		t.Fatalf("document %s room source %s label = %q, want %q", doc.ID, roomID, got, wantLabel)
	}
}
