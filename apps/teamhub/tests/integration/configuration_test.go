package integration_test

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/agentregistry"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/agentruntimestate"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/config"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/externalsource"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/proactive"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/reminder"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/store"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/websearch"
	api "github.com/simplexai-labs/linger/contracts-go/teamhubpublic"
)

const configURL = "/v0/tenants/tenant_acme/configuration/"

type migrationProfile struct {
	*testEnv
	user       *http.Client
	root, room string
}

func profile(t *testing.T, name string) migrationProfile {
	root := filepath.Join(t.TempDir(), "\u6362\u673a\u8d44\u6599-\u6d4b\u8bd5", name)
	env, pool := newConnectedAnotherMeEnv(t, func(c *config.Config) { c.ArtifactStorageRoot = root })
	p := migrationProfile{env, env.login("alice", alicePassword), root, anotherMeRoomID(t, pool, "actor_acme_alice")}
	p.exec("UPDATE agent_registrations SET status='revoked' WHERE agent_type='general'")
	return p
}

func (p migrationProfile) exec(sql string, args ...any) {
	p.t.Helper()
	if _, err := p.pool.Exec(p.t.Context(), sql, args...); err != nil {
		p.t.Fatal(err)
	}
}

func (p migrationProfile) post(path string, body any, key string, status int, out any) {
	p.t.Helper()
	code, _, data := p.request(p.user, http.MethodPost, configURL+path, body, key)
	if code != status {
		p.t.Fatalf("%s got %d, want %d", path, code, status)
	}
	if out != nil {
		decode(p.t, data, out)
	}
}

func (p migrationProfile) connection() {
	p.exec(`INSERT INTO external_connection_upstreams(upstream_id,account_id,user_id,toolkit_slug,auth_config_id)
 VALUES ('canary_oauth','account_alice','fixture','gmail','ac_gmail');
 INSERT INTO external_connections(id,account_id,provider,upstream_connection_id,status,revision,remote_principal_key,identity_label,toolkit_slug,auth_config_id)
 VALUES('canary_connection','account_alice','gmail','canary_oauth','active',1,'gmail:fixture','canary_mailbox','gmail','ac_gmail');
 INSERT INTO external_connection_agent_grants(id,connection_id,tenant_id,agent_actor_id,represented_human_actor_id,status)
 SELECT 'grant_fixture','canary_connection',tenant_id,actor_id,represented_human_actor_id,'active'
 FROM agent_registrations WHERE represented_human_actor_id='actor_acme_alice' AND status='active'`)
}

func (p migrationProfile) seed() {
	t := p.t
	for _, id := range []string{"portable_one", "portable_two"} {
		seedPeerAgent(t, p.testEnv, id)
	}
	p.exec(`UPDATE agent_registrations SET instructions=$1,follows_another_me_runtime=(actor_id='portable_one'),runtime_model='openai/gpt-5.4',runtime_reasoning_effort='high',avatar_key='figure:note_01:DA785A'
 WHERE actor_id IN ('portable_one','portable_two')`, "\u68c0\u67e5\u8ba1\u5212")
	p.exec(`UPDATE accounts SET generation_language='zh-CN' WHERE id='account_alice';
 INSERT INTO agent_skill_bindings(id,tenant_id,agent_actor_id,skill_id,manifest_version,enabled,config,binding_version,updated_by_actor_id)
 SELECT 'portable_binding','tenant_acme','portable_one',skill_id,manifest_version,true,'{"private":"canary_skill_config"}',1,'actor_acme_alice'
 FROM agent_skill_bindings WHERE skill_id='simplexai_superpowers' LIMIT 1;
 INSERT INTO voice_settings(account_id,tenant_id,language,tts_volume) VALUES('account_alice','tenant_acme','ja',66);
 INSERT INTO web_local_search_preferences(tenant_id,human_actor_id,result_limit) VALUES('tenant_acme','actor_acme_alice',7);
 INSERT INTO work_items(id,tenant_id,number,kind,title,created_by_actor_id,updated_by_actor_id)
 VALUES('migration_task','tenant_acme',993,'issue','canary_work','actor_acme_alice','actor_acme_alice');
 INSERT INTO agent_memories(agent_id,revision,document) VALUES('management-portable_one',1,'{"text":"canary_memory"}');
 INSERT INTO voice_provider_keys(provider,api_key_ciphertext) VALUES('soniox','canary_key');
 INSERT INTO auth_sessions(id,account_id,token_hash,expires_at) VALUES('canary_cookie','account_alice',repeat('z',32)::bytea,now()+interval '1 day');
 INSERT INTO personal_wikis(id,tenant_id,owner_actor_id,current_revision_id,published_at)
 VALUES('canary_wiki','tenant_acme','actor_acme_alice','canary_wiki_revision',now())
 ON CONFLICT (tenant_id,owner_actor_id) WHERE deleted_at IS NULL DO UPDATE SET current_revision_id='canary_wiki_revision'`)
	room := p.createRoom(p.user, acmeTenant, "canary_room", "migration-room")
	p.createMessage(p.user, room, "canary_chat", "migration-message")
	uploadMessageAttachmentWithMediaType(t, p.user, p.server.URL, room, "migration-attachment", "canary_file.pdf", "application/pdf", []byte("%PDF-1.4\n\x00canary_attachment\n%%EOF"))
	if countRows(t, p.testEnv, "SELECT count(*) FROM agent_skill_bindings WHERE id='portable_binding'") != 1 {
		t.Fatal("missing fixture skill")
	}
	var managementID string
	if err := p.pool.QueryRow(t.Context(), `SELECT agent_management_id FROM agent_registrations WHERE represented_human_actor_id='actor_acme_alice' AND status='active'`).Scan(&managementID); err != nil {
		t.Fatal(err)
	}
	run, err := agentruntimestate.New(p.pool).EnsureContext(t.Context(), agentruntimestate.EnsureContextInput{TargetResidency: "active", Ref: agentruntimestate.ContextRef{Kind: "meta", AgentID: managementID, RoomID: p.room}})
	if err != nil {
		t.Fatal(err)
	}
	p.exec(`INSERT INTO agent_local_runs(run_id,context_key,status) VALUES('canary_run',$1,'queued')`, run.Context.ContextKey)
	p.exec(`INSERT INTO room_reminders(id,tenant_id,room_id,created_by_actor_id,name,instruction,mention_actor_id,cadence_kind,timezone,hour,minute,run_at,next_run_at)
 VALUES('once_source','tenant_acme',$1,'actor_acme_alice','Once','Check once','portable_one','once','UTC',NULL,NULL,now()+interval '1 day',now()+interval '1 day'),
 ('daily_source','tenant_acme',$1,'actor_acme_alice','Daily','Check daily',NULL,'daily','UTC',9,10,NULL,now()+interval '1 day')`, p.room)
	p.connection()
	if err := proactive.New(p.pool, nil, nil).SweepListeners(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func (p migrationProfile) export() api.ConfigurationExport {
	t := p.t
	var result api.ConfigurationExport
	p.post("exports", nil, "", 200, &result)
	if result.Mirror.AgentCount != 2 || result.Mirror.AutomationCount != 3 || result.Mirror.Folder == nil {
		t.Fatalf("wrong counts: %d %d", result.Mirror.AgentCount, result.Mirror.AutomationCount)
	}
	raw, err := base64.StdEncoding.DecodeString(result.Bundle)
	if err != nil {
		t.Fatal(err)
	}
	z, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		t.Fatal(err)
	}
	if len(z.File) != 12 {
		t.Fatalf("files %d", len(z.File))
	}
	for _, entry := range z.File {
		f, err := entry.Open()
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(f)
		_ = f.Close()
		if err != nil {
			t.Fatal(err)
		}
		copy, err := os.ReadFile(filepath.Join(p.root, *result.Mirror.Folder, entry.Name))
		if err != nil || !bytes.Equal(data, copy) {
			t.Fatalf("mirror mismatch %s", entry.Name)
		}
		for _, term := range []string{"canary_", "actor_acme", "computer_fixture", "grant_files", "account_alice", "next_run_at", "poll_cursor", "room_id", "tracking_item_id", "workspace_grant_id"} {
			if bytes.Contains(data, []byte(term)) {
				t.Fatalf("excluded data in %s", entry.Name)
			}
		}
		if strings.HasSuffix(entry.Name, "instructions.md") && string(data) != "\u68c0\u67e5\u8ba1\u5212" {
			t.Fatal("lost instructions")
		}
	}
	return result
}

func (p migrationProfile) preview(bundle string) api.ConfigurationApplyRequest {
	var plan api.ConfigurationPlan
	p.post("imports/preview", api.ConfigurationPreviewRequest{Bundle: bundle}, "", 200, &plan)
	if plan.NewAgents != 2 || plan.LockedAutomations != 3 || len(plan.Conflicts) > 0 || len(plan.OverwriteSettings) != 3 {
		p.t.Fatalf("bad preview: %+v", plan)
	}
	if countRows(p.t, p.testEnv, "SELECT count(*) FROM configuration_imports") != 0 {
		p.t.Fatal("preview mutated destination")
	}
	return api.ConfigurationApplyRequest{Bundle: bundle, PreviewDigest: plan.PreviewDigest}
}

func damageBundle(t *testing.T, bundle, problem string) string {
	t.Helper()
	raw, err := base64.StdEncoding.DecodeString(bundle)
	if err != nil {
		t.Fatal(err)
	}
	z, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		t.Fatal(err)
	}
	var before, after, settings []byte
	if problem == "free_sources" {
		original, err := fs.ReadFile(z, "settings.yaml")
		if err != nil || !bytes.Contains(original, []byte("  free_sources: []")) {
			t.Fatal("missing empty free sources fixture")
		}
		// Comment out the field without changing the file size.
		settings = bytes.Replace(original, []byte("  free_sources: []"), []byte("# free_sources: []"), 1)
		before = fmt.Appendf(nil, "%x", sha256.Sum256(original))
		after = fmt.Appendf(nil, "%x", sha256.Sum256(settings))
	}
	var output bytes.Buffer
	w := zip.NewWriter(&output)
	for _, entry := range z.File {
		data, err := fs.ReadFile(z, entry.Name)
		if err != nil {
			t.Fatal(err)
		}
		name := entry.Name
		if problem == "effort" || problem == "free_sources" {
			if name == "settings.yaml" && settings != nil {
				data = settings
			}
			if problem == "effort" && bytes.Contains(data, []byte("reasoning_effort: high")) {
				before = fmt.Appendf(nil, "%x", sha256.Sum256(data))
				data = bytes.Replace(data, []byte("reasoning_effort: high"), []byte("reasoning_effort: hi.g"), 1)
				after = fmt.Appendf(nil, "%x", sha256.Sum256(data))
			}
			if name == "manifest.yaml" {
				if len(before) == 0 || !bytes.Contains(data, before) {
					t.Fatal("missing manifest checksum")
				}
				data = bytes.Replace(data, before, after, 1)
			}
		}
		if name == "manifest.yaml" && problem == "version" {
			data = bytes.Replace(data, []byte("format_version: 1"), []byte("format_version: 2"), 1)
		}
		if name == "settings.yaml" {
			if problem == "path" {
				name = "../settings.yaml"
			}
			if problem == "checksum" {
				data = append(data, '\n')
			}
		}
		dst, err := w.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = dst.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err = w.Close(); err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(output.Bytes())
}

func TestConfigurationFreeSources(t *testing.T) {
	allowParallelIntegrationTest(t)
	p := profile(t, "search")
	p.exec(`INSERT INTO web_local_search_preferences(tenant_id,human_actor_id,free_sources) VALUES ('tenant_acme','actor_acme_alice','{}')`)
	var exported api.ConfigurationExport
	p.post("exports", nil, "", 200, &exported)
	p.exec("DELETE FROM web_local_search_preferences")
	missing := damageBundle(t, exported.Bundle, "free_sources")
	p.post("imports/preview", api.ConfigurationPreviewRequest{Bundle: missing}, "", 400, nil)
	var plan api.ConfigurationPlan
	p.post("imports/preview", api.ConfigurationPreviewRequest{Bundle: exported.Bundle}, "", 200, &plan)
	p.post("imports/apply", api.ConfigurationApplyRequest{Bundle: missing, PreviewDigest: plan.PreviewDigest}, "missing-sources", 400, nil)
	p.post("imports/apply", api.ConfigurationApplyRequest{Bundle: exported.Bundle, PreviewDigest: plan.PreviewDigest}, "empty-sources", 200, nil)
	if countRows(t, p.testEnv, "SELECT count(*) FROM web_local_search_preferences WHERE cardinality(free_sources)=0") != 1 {
		t.Fatal("explicit empty free sources lost")
	}
}

func TestConfigurationApplyObservesPeerCommit(t *testing.T) {
	allowParallelIntegrationTest(t)
	p := profile(t, "peer")
	p.connection()
	p.exec(`INSERT INTO web_local_search_preferences(tenant_id,human_actor_id,result_limit) VALUES ('tenant_acme','actor_acme_alice',7)`)
	var exported api.ConfigurationExport
	p.post("exports", nil, "", 200, &exported)
	p.exec("DELETE FROM web_local_search_preferences")
	for _, peer := range []string{"listener", "search", "language"} {
		var plan api.ConfigurationPlan
		p.post("imports/preview", api.ConfigurationPreviewRequest{Bundle: exported.Bundle}, "", 200, &plan)
		ctx := t.Context()
		tx, err := p.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		q := store.New(tx)
		switch peer {
		case "listener":
			err = externalsource.New(p.pool, nil).SetAutoRemindersTx(ctx, tx, "account_alice", "canary_connection", true)
		case "search":
			limit := 12
			_, err = websearch.UpdateLocalSearchConfig(ctx, q, acmeTenant, "actor_acme_alice", websearch.LocalSearchPatch{Limit: &limit})
		case "language":
			if err = q.AcquireAdvisoryTransactionLock(ctx, "configuration:actor_acme_alice"); err == nil {
				err = q.SetAccountGenerationLanguage(ctx, store.SetAccountGenerationLanguageParams{AccountID: "account_alice", Language: "zh-CN"})
			}
		}
		if err != nil {
			t.Fatal(err)
		}
		done := make(chan int, 1)
		go func() {
			req := api.ConfigurationApplyRequest{Bundle: exported.Bundle, PreviewDigest: plan.PreviewDigest}
			code, _, _ := p.request(p.user, "POST", configURL+"imports/apply", req, "apply-"+peer)
			done <- code
		}()
		waitForTrackingLock(t, p.testEnv, tx)
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		if code := <-done; code != 409 {
			t.Fatalf("apply after %s commit returned %d, want stale preview", peer, code)
		}
	}
	if countRows(t, p.testEnv, "SELECT count(*) FROM configuration_import_receipts") != 0 || countRows(t, p.testEnv, "SELECT count(*) FROM web_local_search_preferences WHERE result_limit=12") != 1 {
		t.Fatal("stale import overwrote peer settings or committed a receipt")
	}
}

func TestConfigurationMigration(t *testing.T) {
	allowParallelIntegrationTest(t)
	a := profile(t, "\u8bbe\u5907\u7532")
	a.seed()
	bundle := a.export()
	path := filepath.Join(a.root, *bundle.Mirror.Folder, "settings.yaml")
	if err := os.WriteFile(path, []byte("manual: true"), 0600); err != nil {
		t.Fatal(err)
	}
	if a.export().Bundle != bundle.Bundle {
		t.Fatal("manual mirror edit changed configuration")
	}
	for _, text := range []string{"sk-fictionalMigrationKey", "Bearer fictionalMigrationKey", "/Users/demo/private", "/home/demo/private"} {
		a.exec(`UPDATE agent_registrations SET instructions=$1 WHERE actor_id='portable_one'`, text)
		code, _, body := a.request(a.user, "POST", configURL+"exports", nil, "")
		var failure api.ErrorResponse
		decode(t, body, &failure)
		details := failure.Error.Details
		if code != 400 || failure.Error.Code != "CONFIGURATION_SENSITIVE" || details == nil || len(*details) != 1 || !strings.HasSuffix((*details)[0].Field, "/instructions.md") || bytes.Contains(body, []byte(text)) {
			t.Fatal("unsafe or unhelpful export response")
		}
	}

	b := profile(t, "\u8bbe\u5907\u4e59")
	req := b.preview(bundle.Bundle)
	b.post("imports/preview", map[string]string{"bundle": bundle.Bundle, "preview_digest": ""}, "", 400, nil)
	for _, problem := range []string{"checksum", "version", "path", "effort"} {
		bad := req
		bad.Bundle = damageBundle(t, bundle.Bundle, problem)
		b.post("imports/preview", api.ConfigurationPreviewRequest{Bundle: bad.Bundle}, "", 400, nil)
		b.post("imports/apply", bad, "import-corrupt", 400, nil)
	}
	if b.preview(bundle.Bundle) != req {
		t.Fatal("invalid archive changed configuration")
	}
	b.exec("UPDATE accounts SET generation_language='en' WHERE id='account_alice'")
	b.post("imports/apply", req, "stale-preview", 409, nil)
	req = b.preview(bundle.Bundle)
	b.exec("ALTER TABLE configuration_imports ADD CONSTRAINT inject_failure CHECK (kind <> 'automation')")
	b.post("imports/apply", req, "import-rollback", 500, nil)
	b.exec("ALTER TABLE configuration_imports DROP CONSTRAINT inject_failure")
	if b.preview(bundle.Bundle) != req {
		t.Fatal("rollback changed destination")
	}
	var applied, replay api.ConfigurationPlan
	b.post("imports/apply", req, "import-once", 200, &applied)
	b.post("imports/apply", req, "import-once", 200, &replay)
	if replay.NewAgents != 2 || replay.PreviewDigest != applied.PreviewDigest {
		t.Fatal("receipt was not replayed")
	}
	req.PreviewDigest = strings.Repeat("0", 64)
	b.post("imports/apply", req, "import-once", 409, nil)
	var second api.ConfigurationPlan
	b.post("imports/preview", api.ConfigurationPreviewRequest{Bundle: req.Bundle}, "", 200, &second)
	if second.Unchanged != 5 || len(second.Conflicts) != 0 {
		t.Fatalf("second preview: %+v", second)
	}
	req.PreviewDigest = second.PreviewDigest
	b.post("imports/apply", req, "import-again", 200, nil)
	fromB := b.export()
	if countRows(t, b.testEnv, `SELECT count(*) FROM agent_skill_bindings b JOIN configuration_imports i ON i.local_id=b.agent_actor_id WHERE b.skill_id='simplexai_superpowers' AND b.config='{}'::jsonb`) != 1 {
		t.Fatal("expected the Skill binding without private config")
	}
	if fromB.Bundle != bundle.Bundle {
		t.Fatal("A and B differ")
	}
	c := profile(t, "\u8bbe\u5907\u4e19")
	// An existing Another Me may have lost its Computer or writable grant.
	c.exec("UPDATE local_computers SET workspace_grants='[]' WHERE owner_actor_id='actor_acme_alice'")
	var pending api.ConfigurationPlan
	c.post("imports/preview", api.ConfigurationPreviewRequest{Bundle: fromB.Bundle}, "", 200, &pending)
	if pending.PendingAgents != 2 || pending.NewAgents != 0 || slices.Contains(pending.RedownloadRequired, "another_me") {
		t.Fatal("missing grant did not defer adoption")
	}
	c.post("imports/apply", api.ConfigurationApplyRequest{Bundle: fromB.Bundle, PreviewDigest: pending.PreviewDigest}, "import-third", 200, nil)
	if c.export().Bundle != bundle.Bundle {
		t.Fatal("unplaced configuration was lost")
	}
	c.exec(`UPDATE local_computers SET workspace_grants=jsonb_build_array(jsonb_build_object('grant_id',$1::text,'tenant_id',owner_tenant_id,'scope','owner','label','Workspace','mode','workspace-write')) WHERE owner_actor_id='actor_acme_alice'`, anotherMeFixtureGrant)
	c.post("imports/preview", api.ConfigurationPreviewRequest{Bundle: fromB.Bundle}, "", 200, &pending)
	if pending.NewAgents != 2 || pending.Unchanged != 3 || pending.LockedAutomations != 0 {
		t.Fatal("pending import duplicated drafts")
	}
	c.post("imports/apply", api.ConfigurationApplyRequest{Bundle: fromB.Bundle, PreviewDigest: pending.PreviewDigest}, "finish-third", 200, nil)
	if c.export().Bundle != bundle.Bundle {
		t.Fatal("A and C differ")
	}
	if countRows(t, a.testEnv, "SELECT count(*) FROM room_reminders WHERE enabled") == 0 {
		t.Fatal("source stopped")
	}
	b.verifyLocks(fromB.Mirror.LockedRules)
	c.verifyListenerDismissal()
	profile(t, "validation").verifyAgentPolicy(bundle.Bundle)
}

func (p migrationProfile) verifyAgentPolicy(bundle string) {
	// One remaining slot cannot fit the two proposed Agents.
	p.exec(`INSERT INTO actors(id,tenant_id,kind,display_name,handle)
	SELECT 'local_'||n,'tenant_acme','agent','Local '||n,'@local-'||n FROM generate_series(1,$1::int) n`, agentregistry.MaxSponsorGeneralAgents-1)
	p.exec(`INSERT INTO agent_registrations(actor_id,tenant_id,agent_management_id,status,instructions,runtime_model,created_by_actor_id,computer_id,local_runtime_type,workspace_grant_id)
	SELECT id,tenant_id,'management-'||id,'active','Review','model','actor_acme_alice','computer_fixture','codex','grant_files' FROM actors WHERE id LIKE 'local_%' AND kind='agent'`)
	p.post("imports/preview", api.ConfigurationPreviewRequest{Bundle: bundle}, "", 409, nil)
	p.exec("UPDATE agent_registrations SET status='revoked' WHERE agent_type='general'")
	p.preview(bundle)
	execWithManifestGuardDisabled(p.t, p.t.Context(), p.pool, `UPDATE skill_manifests SET config_schema='{"type":"object","required":["choice"]}' WHERE skill_id='simplexai_superpowers'`)
	p.post("imports/preview", api.ConfigurationPreviewRequest{Bundle: bundle}, "", 400, nil)
}

func (p migrationProfile) verifyLocks(drafts []api.ConfigurationDraft) {
	t := p.t
	p.connection()
	// Move the imported one-shot beyond retention while the source remains active.
	p.exec(`UPDATE configuration_imports SET draft=jsonb_set(draft,'{Cadence,run_at}',to_jsonb(now()-interval '9 days')) WHERE draft->'Cadence'->>'kind'='once'`)
	var refreshed api.ConfigurationMirror
	p.post("mirror/refresh", nil, "", 200, &refreshed)
	if refreshed.AutomationCount != 2 || len(refreshed.LockedRules) != 3 {
		t.Fatal("expired draft must stay dismissible without being re-exported")
	}
	service := reminder.New(p.pool)
	if err := service.EnqueueOverdueOccurrences(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := store.New(p.pool).DeleteFinishedOneShotRoutines(t.Context(), 100); err != nil {
		t.Fatal(err)
	}
	if err := proactive.New(p.pool, nil, nil).WithClock(func() time.Time { return time.Now().Add(9 * 24 * time.Hour) }).SweepListeners(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(drafts) != 3 || countRows(t, p.testEnv, "SELECT count(*) FROM configuration_imports WHERE import_locked") != 3 || countRows(t, p.testEnv, "SELECT count(*) FROM room_reminders") != 0 || countRows(t, p.testEnv, "SELECT count(*) FROM river_job WHERE kind='reminder.fire'") != 0 {
		t.Fatal("locked draft was lost or activated")
	}
	for _, draft := range drafts {
		var localID string
		if err := p.pool.QueryRow(t.Context(), "SELECT local_id FROM configuration_imports WHERE portable_id=$1", draft.PortableId).Scan(&localID); err != nil {
			t.Fatal(err)
		}
		if _, err := service.RunNow(t.Context(), reminder.HumanCaller("account_alice"), localID, "", nil); !errors.Is(err, reminder.ErrNotFound) {
			t.Fatalf("run-now: %v", err)
		}
	}
	for _, draft := range drafts {
		cmd := api.ConfigurationEnableRequest{PortableId: draft.PortableId, RoomId: p.room, ConfirmEnable: true}
		switch {
		case draft.AgentTarget == "portable_one":
			p.post("automations/dismiss", api.ConfigurationDismissRequest{PortableId: draft.PortableId}, "", 200, nil)
			if countRows(t, p.testEnv, "SELECT count(*) FROM configuration_imports WHERE portable_id=$1", draft.PortableId) != 0 {
				t.Fatal("expired draft retained")
			}
			continue
		case draft.ListenerProvider != "":
			p.post("automations/enable", cmd, "", 400, nil)
			connection := "canary_connection"
			cmd.ConnectionId = &connection
			p.enableDuringSwitch(cmd)
		default:
			p.exec("ALTER TABLE room_reminders ADD CONSTRAINT injected_enable_failure CHECK (false) NOT VALID")
			p.post("automations/enable", cmd, "", 500, nil)
			p.exec("ALTER TABLE room_reminders DROP CONSTRAINT injected_enable_failure")
			var logs bytes.Buffer
			integrationAppLogs.dump(&logs)
			if !strings.Contains(logs.String(), "injected_enable_failure") {
				t.Fatal("unexpected database error was not logged")
			}
			p.post("automations/enable", cmd, "", 200, nil)
		}
		p.post("automations/enable", cmd, "", 409, nil)
		p.post("automations/dismiss", api.ConfigurationDismissRequest{PortableId: draft.PortableId}, "", 409, nil)
	}
	if countRows(t, p.testEnv, "SELECT count(*) FROM room_reminders WHERE enabled") != 2 {
		t.Fatal("expected exactly two explicit activations")
	}
}

func (p migrationProfile) enableDuringSwitch(cmd api.ConfigurationEnableRequest) {
	t, ctx := p.t, p.t.Context()
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, "UPDATE external_connections SET auto_reminders=true WHERE id=$1", *cmd.ConnectionId); err != nil {
		t.Fatal(err)
	}
	done := make(chan int, 1)
	go func() {
		code, _, _ := p.request(p.user, "POST", configURL+"automations/enable", cmd, "")
		done <- code
	}()
	waitForTrackingLock(t, p.testEnv, tx)
	// The switch can still take the configuration lock while Enable waits
	// for its row. Holding those locks in reverse order would deadlock.
	var acquired bool
	if err := tx.QueryRow(ctx, "SELECT pg_try_advisory_xact_lock(hashtextextended('configuration:actor_acme_alice',0))").Scan(&acquired); err != nil || !acquired {
		t.Fatalf("inverted listener lock order: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if code := <-done; code != 200 {
		t.Fatalf("enable status %d", code)
	}
}

func (p migrationProfile) verifyListenerDismissal() {
	t := p.t
	p.connection()
	// Two source connections for one provider can map to only one local account.
	const duplicate = "r_00000000000000000000"
	p.exec(`INSERT INTO configuration_imports(owner_id,portable_id,kind,local_id,draft,listener_provider,import_locked)
	SELECT owner_id,$1,kind,'duplicate',jsonb_set(draft,'{ID}',to_jsonb($1::text)),listener_provider,true FROM configuration_imports WHERE listener_provider='gmail'`, duplicate)
	var original string
	if err := p.pool.QueryRow(t.Context(), "SELECT portable_id FROM configuration_imports WHERE listener_provider='gmail' AND portable_id<>$1", duplicate).Scan(&original); err != nil {
		t.Fatal(err)
	}
	for i, id := range []string{original, duplicate} {
		var m api.ConfigurationMirror
		p.post("automations/dismiss", api.ConfigurationDismissRequest{PortableId: id}, "", 200, &m)
		locked, err := store.New(p.pool).HasLockedListener(t.Context(), store.HasLockedListenerParams{OwnerID: "actor_acme_alice", ListenerProvider: pgtype.Text{String: "gmail", Valid: true}})
		if err != nil || locked != (i == 0) || len(m.LockedRules) != 3-i {
			t.Fatal("incorrect listener block or draft count")
		}
		if err := proactive.New(p.pool, nil, nil).SweepListeners(t.Context()); err != nil {
			t.Fatal(err)
		}
		if countRows(t, p.testEnv, "SELECT count(*) FROM room_reminders") != i {
			t.Fatal("unexpected automatic listener count")
		}
	}
}

func TestConfigurationGateway(t *testing.T) {
	allowParallelIntegrationTest(t)
	settings := config.ForTest()
	settings.Mobile = config.MobileConfig{StaticKeySecret: bytes.Repeat([]byte{23}, 32), LANAddress: "127.0.0.1:0"}
	env := newPersistentSessionEnvWithConfig(t, settings)
	for _, owner := range []bool{true, false} {
		user := env.login("alice", alicePassword)
		if !owner {
			user = seedPeerHuman(t, env)
		}
		phone, revoke := pairConfigurationPhone(t, env, user)
		status, body, _ := phone.do("POST", configURL+"exports", nil)
		if !owner {
			if code, _, _ := phone.do("POST", configURL+"automations/dismiss", api.ConfigurationDismissRequest{PortableId: "r_fixture"}); code != 403 {
				t.Fatalf("non-owner dismiss status %d", code)
			}
			if mirror, _, _ := phone.do("GET", configURL+"mirror", nil); mirror != 403 {
				t.Fatalf("non-owner status %d", mirror)
			}
			if status != 403 {
				t.Fatalf("non-owner export %d", status)
			}
			revoke()
			continue
		}
		if status != 200 {
			t.Fatalf("phone export %d", status)
		}
		var exported api.ConfigurationExport
		decode(t, body, &exported)
		status, body, _ = phone.do("POST", configURL+"imports/preview", api.ConfigurationPreviewRequest{Bundle: exported.Bundle})
		if status != 200 {
			t.Fatalf("phone preview %d", status)
		}
		var plan api.ConfigurationPlan
		if err := json.Unmarshal(body, &plan); err != nil {
			t.Fatal(err)
		}
		status, _, _ = phone.requestWithKey("POST", configURL+"imports/apply", api.ConfigurationApplyRequest{Bundle: exported.Bundle, PreviewDigest: plan.PreviewDigest}, "phone-import")
		if status != 200 {
			t.Fatalf("phone apply %d", status)
		}
		if status, _, _ := phone.do("GET", configURL+"mirror", nil); status != 200 {
			t.Fatalf("phone status %d", status)
		}
		if status, _, _ := phone.do("POST", configURL+"mirror/refresh", nil); status != 200 {
			t.Fatalf("phone refresh %d", status)
		}
		revoke()
	}
}

func TestConfigurationMirrorPublication(t *testing.T) {
	allowParallelIntegrationTest(t)
	p := profile(t, "mirror")
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range 10 {
		wg.Go(func() {
			<-start
			path := []string{"exports", "mirror/refresh"}[i%2]
			if code, _, _ := p.request(p.user, "POST", configURL+path, nil, ""); code != 200 {
				t.Errorf("%s status %d", path, code)
			}
		})
	}
	close(start)
	wg.Wait()
	var m api.ConfigurationMirror
	code, _, body := p.request(p.user, "GET", configURL+"mirror", nil, "")
	decode(t, body, &m)
	if code != 200 || m.Folder == nil {
		t.Fatal("missing mirror")
	}
	path := filepath.Join(p.root, *m.Folder)
	dirs, err := os.ReadDir(filepath.Dir(path))
	if err != nil || len(dirs) != 1 || dirs[0].Name() != filepath.Base(path) {
		t.Fatalf("unpublished generation left behind: %v", err)
	}
}

func TestConfigurationExcludedRoutines(t *testing.T) {
	allowParallelIntegrationTest(t)
	p := profile(t, "excluded")
	room := p.createRoom(p.user, acmeTenant, "Inactive", "inactive")
	p.exec(`INSERT INTO room_reminders(id,tenant_id,room_id,created_by_actor_id,name,instruction,cadence_kind,timezone,run_at,next_run_at)
 VALUES('past','tenant_acme',$1,'actor_acme_alice','Expired','Review','once','UTC',now()-interval '9 days',now()-interval '9 days'),
 ('removed','tenant_acme',$2,'actor_acme_alice','Removed','sk-fictionalMigrationKey','once','UTC',now()+interval '1 day',now()+interval '1 day')`, p.room, room)
	p.exec(`UPDATE rooms SET deletion_started_at=now(),deletion_started_by_actor_id='actor_acme_alice' WHERE id=$1`, room)
	var exported api.ConfigurationExport
	p.post("exports", nil, "", 200, &exported)
	p.exec(`UPDATE rooms SET deleted_at=now(),deleted_by_actor_id='actor_acme_alice' WHERE id=$1`, room)
	var m api.ConfigurationMirror
	p.post("mirror/refresh", nil, "", 200, &m)
	if exported.Mirror.AutomationCount != 0 || m.AutomationCount != 0 {
		t.Fatal("inactive routines exported")
	}
	if _, err := os.Stat(filepath.Join(p.root, *m.Folder, "automations")); !os.IsNotExist(err) {
		t.Fatal("inactive automations mirrored")
	}
}
