package integration_test

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/simplexai-labs/linger/apps/teamhub/internal/agentcredential"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/skill"
	agentapi "github.com/simplexai-labs/linger/contracts-go/teamhubagentapi"
	httpapi "github.com/simplexai-labs/linger/contracts-go/teamhubpublic"
)

func TestAgentOwnSkillBindingsListUnbindIsolationAndConflictRecovery(t *testing.T) {
	allowParallelIntegrationTest(t)
	management := &recordingAgentManagement{}
	env, alice := newAgentRegistrationEnv(t, management)
	credentialService := agentcredential.New(env.pool)

	createAgentWithToken := func(name string) (httpapi.TenantAgent, string) {
		t.Helper()
		status, _, body := env.request(alice, http.MethodPost, "/v0/tenants/"+acmeTenant+"/agents", map[string]any{
			"name": name, "instructions": "Manage own Skills.", "runtime": fixtureRuntime("gpt-5"),
		}, "create-"+name)
		if status != http.StatusCreated {
			t.Fatalf("create %s: %d %s", name, status, body)
		}
		var created httpapi.TenantAgent
		decode(t, body, &created)
		var managementID string
		if err := env.pool.QueryRow(t.Context(), `SELECT agent_management_id FROM agent_registrations WHERE actor_id=$1`, created.Actor.Id).Scan(&managementID); err != nil {
			t.Fatalf("management id for %s: %v", name, err)
		}
		issued, err := credentialService.IssueManaged(t.Context(), managementID, "skill self test "+name)
		if err != nil {
			t.Fatalf("issue credential for %s: %v", name, err)
		}
		return created, issued.AccessToken
	}

	agentA, tokenA := createAgentWithToken("skill-agent-a")
	_, tokenB := createAgentWithToken("skill-agent-b")

	// Seed a second tenant and active agent to prove strict cross-tenant isolation.
	otherTenant := "tenant_skill_other"
	otherAgentID := "agent_mgmt_skill_other"
	for _, stmt := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO accounts(id, email, password_hash) VALUES('account_skill_other', 'other-skill@example.test', 'unused')`, nil},
		{`INSERT INTO actors(id, tenant_id, account_id, kind, display_name, handle) VALUES('actor_other_human', $1, 'account_skill_other', 'human', 'Other Human', NULL), ('actor_other_agent', $1, NULL, 'agent', 'Other Agent', 'other-agent')`, []any{otherTenant}},
		{`INSERT INTO agent_registrations(actor_id, tenant_id, agent_type, status, description, instructions, agent_management_id, created_by_actor_id, runtime_model, computer_id, local_runtime_type, workspace_grant_id) VALUES('actor_other_agent', $1, 'general', 'active', 'Other tenant agent', 'Other instructions.', $2, 'actor_other_human', 'gpt-5', 'computer_other', 'codex', 'grant_other')`, []any{otherTenant, otherAgentID}},
	} {
		if _, err := env.pool.Exec(t.Context(), stmt.sql, stmt.args...); err != nil {
			t.Fatalf("seed second tenant (%s): %v", stmt.sql, err)
		}
	}
	otherCred, err := credentialService.IssueManaged(t.Context(), otherAgentID, "other tenant skill test")
	if err != nil {
		t.Fatalf("issue other tenant credential: %v", err)
	}
	tokenOtherTenant := otherCred.AccessToken

	// Publish one explicit skill for Agent A.
	archive := makeIntegrationSkillZIP(t, "sidebar-notes", "Agent A notes Skill.", false, nil)
	status, _, body := env.publishDirectSkillPackage(tokenA, archive, "publish-sidebar-notes-1")
	if status != http.StatusCreated {
		t.Fatalf("publish sidebar-notes: %d %s", status, body)
	}
	var published struct {
		SkillID         string `json:"skill_id"`
		Name            string `json:"name"`
		ManifestVersion string `json:"manifest_version"`
		BindingVersion  int64  `json:"binding_version"`
	}
	decode(t, body, &published)

	// 1. Agent A lists its own bindings and sees defaults + sidebar-notes.
	status, body = env.agentAPIRequest(http.MethodGet, "/api/agent/v1/skills/bindings", tokenA, nil)
	if status != http.StatusOK {
		t.Fatalf("list Agent A bindings: %d %s", status, body)
	}
	var listA agentapi.AgentOwnSkillBindingList
	decode(t, body, &listA)
	if listA.AgentActorId != agentA.Actor.Id || listA.Limit != skill.MaxSkills || listA.BindingVersion != published.BindingVersion {
		t.Fatalf("unexpected Agent A list header: %+v", listA)
	}
	var explicitBindingID string
	var defaultCount int
	for _, item := range listA.Items {
		if item.IsDefault {
			defaultCount++
			if item.BindingId != nil || item.Source != agentapi.AgentOwnSkillBindingSourceDefault {
				t.Fatalf("default item should have no binding_id: %+v", item)
			}
		}
		if item.SkillId == published.SkillID {
			if item.IsDefault || item.BindingId == nil || item.Name != "sidebar-notes" || item.Source != agentapi.AgentOwnSkillBindingSourceExplicit {
				t.Fatalf("unexpected explicit item: %+v", item)
			}
			explicitBindingID = *item.BindingId
		}
	}
	if explicitBindingID == "" || defaultCount == 0 || listA.EffectiveCount != defaultCount+1 {
		t.Fatalf("explicitBindingID=%q defaultCount=%d effective=%d", explicitBindingID, defaultCount, listA.EffectiveCount)
	}

	// 2. Cross-agent (same tenant) and cross-tenant callers cannot see or unbind Agent A's binding.
	status, body = env.agentAPIRequest(http.MethodGet, "/api/agent/v1/skills/bindings", tokenB, nil)
	if status != http.StatusOK {
		t.Fatalf("list Agent B bindings: %d %s", status, body)
	}
	var listB agentapi.AgentOwnSkillBindingList
	decode(t, body, &listB)
	for _, item := range listB.Items {
		if item.SkillId == published.SkillID || item.Name == "sidebar-notes" {
			t.Fatalf("Agent B saw Agent A's binding: %+v", item)
		}
	}
	for _, attempt := range []struct {
		label string
		token string
		ref   string
	}{
		{"same-tenant other agent by binding_id", tokenB, explicitBindingID},
		{"same-tenant other agent by skill_id", tokenB, published.SkillID},
		{"same-tenant other agent by name", tokenB, "sidebar-notes"},
		{"cross-tenant agent by binding_id", tokenOtherTenant, explicitBindingID},
		{"cross-tenant agent by skill_id", tokenOtherTenant, published.SkillID},
	} {
		status, body = env.agentAPIRequest(http.MethodDelete, "/api/agent/v1/skills/bindings/"+attempt.ref, attempt.token, nil)
		if status != http.StatusNotFound {
			t.Fatalf("%s: status=%d want=404 body=%s", attempt.label, status, body)
		}
		var errEnv agentapi.AgentApiErrorEnvelope
		decode(t, body, &errEnv)
		if errEnv.Error.Code != agentapi.AgentApiErrorCodeNotFound {
			t.Fatalf("%s: code=%q want=not_found", attempt.label, errEnv.Error.Code)
		}
	}

	// 3. Default skill conflict names the exact default skill, and unbinding defaults is forbidden.
	defaultConflictArchive := makeIntegrationSkillZIP(t, "teamhub-files", "Collides with default.", false, nil)
	status, _, body = env.publishDirectSkillPackage(tokenA, defaultConflictArchive, "publish-default-collision")
	if status != http.StatusConflict {
		t.Fatalf("default collision publish: %d %s", status, body)
	}
	var conflictEnv agentapi.AgentApiErrorEnvelope
	decode(t, body, &conflictEnv)
	if conflictEnv.Error.Code != agentapi.AgentApiErrorCodeSkillSetConflict ||
		!strings.Contains(conflictEnv.Error.Message, "teamhub-files") ||
		!strings.Contains(conflictEnv.Error.Message, "simplexai_teamhub_files") ||
		conflictEnv.Error.Issues == nil || len(*conflictEnv.Error.Issues) == 0 ||
		(*conflictEnv.Error.Issues)[0].Code != "default_name_conflict" {
		t.Fatalf("expected enriched default conflict diagnostic, got: %+v", conflictEnv)
	}
	for _, ref := range []string{"teamhub-files", "simplexai_teamhub_files"} {
		status, body = env.agentAPIRequest(http.MethodDelete, "/api/agent/v1/skills/bindings/"+ref, tokenA, nil)
		if status != http.StatusForbidden {
			t.Fatalf("unbind default %s: status=%d want=403 body=%s", ref, status, body)
		}
		var errEnv agentapi.AgentApiErrorEnvelope
		decode(t, body, &errEnv)
		if errEnv.Error.Code != agentapi.AgentApiErrorCodeOperationForbidden || errEnv.Error.Issues == nil || (*errEnv.Error.Issues)[0].Code != "default_skill_immutable" {
			t.Fatalf("unbind default %s envelope=%+v", ref, errEnv)
		}
	}

	// 4. Optimistic version guard, unbind by binding_id, and idempotent replay.
	status, body = env.agentAPIRequest(http.MethodDelete, fmt.Sprintf("/api/agent/v1/skills/bindings/%s?expected_binding_version=%d", explicitBindingID, listA.BindingVersion+99), tokenA, nil)
	if status != http.StatusConflict {
		t.Fatalf("stale expected_binding_version: %d %s", status, body)
	}
	var staleEnv agentapi.AgentApiErrorEnvelope
	decode(t, body, &staleEnv)
	if staleEnv.Error.Code != agentapi.AgentApiErrorCodeVersionConflict {
		t.Fatalf("stale code=%q want=version_conflict", staleEnv.Error.Code)
	}

	unbindHeaders := map[string]string{"X-TeamHub-Operation-Id": "op-unbind-sidebar-notes-1"}
	unbindPath := fmt.Sprintf("/api/agent/v1/skills/bindings/%s?expected_binding_version=%d", explicitBindingID, listA.BindingVersion)
	status, body = env.agentAPIRequest(http.MethodDelete, unbindPath, tokenA, unbindHeaders)
	if status != http.StatusOK {
		t.Fatalf("unbind sidebar-notes: %d %s", status, body)
	}
	var unbound agentapi.AgentUnbindSkillBindingResponse
	decode(t, body, &unbound)
	if !unbound.Unbound || unbound.Replayed || unbound.BindingId != explicitBindingID || unbound.SkillId != published.SkillID || unbound.Name != "sidebar-notes" || unbound.BindingVersion != listA.BindingVersion+1 {
		t.Fatalf("unbind receipt=%+v", unbound)
	}

	// Replay with identical operation ID returns the saved receipt with replayed=true.
	status, body = env.agentAPIRequest(http.MethodDelete, unbindPath, tokenA, unbindHeaders)
	if status != http.StatusOK {
		t.Fatalf("replay unbind: %d %s", status, body)
	}
	var replayed agentapi.AgentUnbindSkillBindingResponse
	decode(t, body, &replayed)
	if !replayed.Unbound || !replayed.Replayed || replayed.BindingId != explicitBindingID || replayed.BindingVersion != unbound.BindingVersion {
		t.Fatalf("replayed receipt=%+v", replayed)
	}

	// Fresh operation ID on the already-unbound binding returns 404.
	status, body = env.agentAPIRequest(http.MethodDelete, "/api/agent/v1/skills/bindings/"+explicitBindingID, tokenA, map[string]string{"X-TeamHub-Operation-Id": "op-unbind-sidebar-notes-2"})
	if status != http.StatusNotFound {
		t.Fatalf("repeat unbind fresh op: %d %s", status, body)
	}

	// 5. Capacity SKILL_SET_CONFLICT -> list -> unbind by name -> retry publish succeeds.
	neededToFill := skill.MaxSkills - defaultCount
	for i := range neededToFill {
		skillID := fmt.Sprintf("skill_fill_%03d", i)
		manifestID := fmt.Sprintf("manifest_fill_%03d", i)
		bindingID := fmt.Sprintf("binding_fill_%03d", i)
		name := fmt.Sprintf("filler-skill-%03d", i)
		if _, err := env.pool.Exec(t.Context(), `
			INSERT INTO skills(skill_id, owner_kind, tenant_id, name, access_scope, owner_actor_id, created_by_actor_id)
			VALUES($1, 'tenant', $2, $3, 'owner', 'actor_acme_alice', 'actor_acme_alice')`,
			skillID, acmeTenant, name); err != nil {
			t.Fatalf("seed filler skill %d: %v", i, err)
		}
		if _, err := env.pool.Exec(t.Context(), `
			INSERT INTO skill_manifests(manifest_id, skill_id, manifest_version, description, config_schema, frontmatter_extra, content_hash, file_count, size_bytes, package_state, state, created_by_actor_id, files)
			SELECT $1, $2, '1.0.0', 'Filler Skill', config_schema, frontmatter_extra, content_hash, file_count, size_bytes, 'uploading', 'active', 'actor_acme_alice', files
			FROM skill_manifests WHERE skill_id=$3 LIMIT 1`,
			manifestID, skillID, published.SkillID); err != nil {
			t.Fatalf("seed filler manifest %d: %v", i, err)
		}
		if _, err := env.pool.Exec(t.Context(), `
			UPDATE skill_manifests SET package_state='sealed', sealed_at=now() WHERE manifest_id=$1`,
			manifestID); err != nil {
			t.Fatalf("seal filler manifest %d: %v", i, err)
		}
		if _, err := env.pool.Exec(t.Context(), `
			INSERT INTO agent_skill_bindings(id, tenant_id, agent_actor_id, skill_id, manifest_version, enabled, config, binding_version, updated_by_actor_id)
			VALUES($1, $2, $3, $4, '1.0.0', true, '{}'::jsonb, $5, 'actor_acme_alice')`,
			bindingID, acmeTenant, agentA.Actor.Id, skillID, unbound.BindingVersion+int64(i)+1); err != nil {
			t.Fatalf("seed filler binding %d: %v", i, err)
		}
	}

	overflowArchive := makeIntegrationSkillZIP(t, "overflow-skill", "Published after freeing one slot.", false, nil)
	status, _, body = env.publishDirectSkillPackage(tokenA, overflowArchive, "publish-overflow-before-unbind")
	if status != http.StatusConflict {
		t.Fatalf("overflow publish: %d %s", status, body)
	}
	var capConflict agentapi.AgentApiErrorEnvelope
	decode(t, body, &capConflict)
	if capConflict.Error.Code != agentapi.AgentApiErrorCodeSkillSetConflict ||
		!strings.Contains(capConflict.Error.Message, "101") ||
		!strings.Contains(capConflict.Error.Message, "100") ||
		capConflict.Error.Issues == nil || (*capConflict.Error.Issues)[0].Code != "capacity_exceeded" {
		t.Fatalf("expected capacity_exceeded conflict diagnostic, got: %+v", capConflict)
	}

	// Unbind one filler by Skill name and retry publishing overflow-skill.
	status, body = env.agentAPIRequest(http.MethodDelete, "/api/agent/v1/skills/bindings/filler-skill-000", tokenA, map[string]string{"X-TeamHub-Operation-Id": "op-free-slot-1"})
	if status != http.StatusOK {
		t.Fatalf("unbind filler-skill-000 by name: %d %s", status, body)
	}
	status, _, body = env.publishDirectSkillPackage(tokenA, overflowArchive, "publish-overflow-after-unbind")
	if status != http.StatusCreated {
		t.Fatalf("retry publish after unbind: %d %s", status, body)
	}
}

func (e *testEnv) agentAPIRequest(method, path, token string, headers map[string]string) (int, []byte) {
	e.t.Helper()
	request, err := http.NewRequest(method, e.server.URL+path, nil)
	if err != nil {
		e.t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+token)
	for key, value := range headers {
		request.Header.Set(key, value)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		e.t.Fatal(err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		e.t.Fatal(err)
	}
	return response.StatusCode, body
}
