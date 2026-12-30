package integration_test

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/simplexai-labs/linger/apps/teamhub/internal/agentcredential"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/agentruntimestate"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/config"
	api "github.com/simplexai-labs/linger/contracts-go/teamhubpublic"
)

const switchPath = "/v0/tenants/" + acmeTenant + "/agents/batch-model-switch/"

func switchSelection(id string) api.ModelSwitchSelection {
	return api.ModelSwitchSelection{AgentId: id, ExpectedConfigurationRevision: 1}
}

func switchTarget() map[string]any {
	return map[string]any{"runtime_type": "pi", "runtime_model": "localmodels-byok-v2", "reasoning_effort": "high"}
}

func TestModelSwitchPreviewAndApplyRespectDiagnostics(t *testing.T) {
	allowParallelIntegrationTest(t)
	env, alice, _ := newAnotherMeEnv(t)
	diagnostics := byokPiDiagnostics()
	me, computer := connectAnotherMeComputerWithDiagnostics(t, env, acmeTenant, "actor_acme_alice", diagnostics)
	if _, err := env.pool.Exec(t.Context(), `UPDATE local_computers SET status='offline',last_seen_at=now()-interval '1 hour' WHERE computer_id=$1`, computer); err != nil {
		t.Fatal(err)
	}
	ids := []string{me, findSponsorAgentIDByName(t, env, "Research Analyst"), findSponsorAgentIDByName(t, env, "Code Reviewer")}
	status, _, body := env.request(alice, http.MethodPost, switchPath+"preview", map[string]any{"agent_ids": ids, "target": switchTarget()}, "")
	var preview api.ModelSwitchResult
	decode(t, body, &preview)
	if status != http.StatusOK || len(preview.Items) != len(ids) || bytes.Contains(body, []byte(`"unselected_followers"`)) {
		t.Fatalf("preview with all followers selected %d %s", status, body)
	}
	for _, item := range preview.Items {
		if item.Status != api.SwitchReady {
			t.Errorf("offline computer lost its last ready diagnostics: %+v", item)
		}
	}

	before := readAgentRuntimeRow(t, env, me)
	diagnostics[0]["status"] = "authentication_required"
	touchAnotherMeComputer(t, env, computer, diagnostics)
	for _, action := range []string{"preview", "apply"} {
		input := map[string]any{"items": []api.ModelSwitchSelection{switchSelection(me)}, "target": switchTarget()}
		if action == "apply" {
			input["batch_id"] = "unavailable"
		}
		status, _, body := env.request(alice, http.MethodPost, switchPath+action, input, "")
		var result api.ModelSwitchResult
		decode(t, body, &result)
		if status != http.StatusOK || len(result.Items) != 1 || result.Items[0].Status != api.SwitchIncompatible || result.Items[0].Reason != api.SwitchModelUnavailable {
			t.Errorf("%s with unready runtime %d %s", action, status, body)
		}
	}
	if got := readAgentRuntimeRow(t, env, me); got != before {
		t.Fatalf("unready runtime changed registration: %+v", got)
	}
}

func TestModelSwitchSelectionAndRetry(t *testing.T) {
	allowParallelIntegrationTest(t)
	env, alice, _ := newAnotherMeEnv(t)
	me, computer := connectAnotherMeComputerWithDiagnostics(t, env, acmeTenant, "actor_acme_alice", byokPiDiagnostics())
	analyst := findSponsorAgentIDByName(t, env, "Research Analyst")
	reviewer := findSponsorAgentIDByName(t, env, "Code Reviewer")
	untouched := readAgentRuntimeRow(t, env, reviewer)
	bob := seedPeerHuman(t, env)
	seedOwnedFixtureComputer(t, env.pool, "second_computer", acmeTenant, "actor_acme_bob")
	status, _, body := env.request(bob, http.MethodPost, "/v0/tenants/"+acmeTenant+"/agents", map[string]any{"name": "Other", "instructions": "Review", "runtime": fixtureRuntimeOn("second_computer", "gpt-5"), "visibility_scope": "workspace"}, "")
	if status != 201 {
		t.Fatalf("other %d %s", status, body)
	}
	var other tenantAgentUpdateView
	decode(t, body, &other)
	seedOwnedFixtureComputer(t, env.pool, "codex_only", acmeTenant, "actor_acme_alice")
	create := func(name string, runtime any) string {
		status, _, body := env.request(alice, http.MethodPost, "/v0/tenants/"+acmeTenant+"/agents", map[string]any{"name": name, "instructions": "Review", "runtime": runtime}, "")
		if status != 201 {
			t.Fatalf("create %d %s", status, body)
		}
		var agent tenantAgentUpdateView
		decode(t, body, &agent)
		return agent.Actor.ID
	}
	runtime := map[string]any{"model": "localmodels-byok", "placement": map[string]any{"type": "local", "runtime_type": "pi", "computer_id": computer, "workspace_grant_id": anotherMeFixtureGrant}}
	queued, steering, stale := create("Queued", runtime), create("Steering", runtime), create("Stale", runtime)
	incompatible := create("Codex only", fixtureRuntimeOn("codex_only", "gpt-5"))
	for state, id := range map[string]string{"queued": queued, "steering": steering, "running": analyst} {
		room := "room_switch_" + state
		insertRuntimeRoomMembershipForAgent(t, env.pool, room, id)
		ensured, err := agentruntimestate.New(env.pool).EnsureContext(t.Context(), agentruntimestate.EnsureContextInput{Ref: agentruntimestate.ContextRef{Kind: "meta", AgentID: readAgentRuntimeRow(t, env, id).AgentManagementID, RoomID: room}, TargetResidency: "active"})
		if err != nil {
			t.Fatal(err)
		}
		key := ensured.Context.ContextKey
		if state == "steering" {
			_, err = env.pool.Exec(t.Context(), `INSERT INTO agent_runtime_inputs(context_key,input_id,input_sequence,payload,payload_hash,source_kind,status) VALUES($1,'steer-switch',1,'{}',decode(repeat('00',32),'hex'),'internal','steering')`, key)
		} else {
			_, err = env.pool.Exec(t.Context(), `INSERT INTO agent_local_runs(run_id,context_key,status,started_at) VALUES($1,$2,$3,CASE WHEN $3='running' THEN now() END)`, "switch-"+state, key, state)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	post := func(action string, input any, want ...api.ModelSwitchItemStatus) api.ModelSwitchResult {
		t.Helper()
		status, _, body := env.request(alice, http.MethodPost, switchPath+action, input, "")
		if status != 200 {
			t.Fatalf("%s %d %s", action, status, body)
		}
		var result api.ModelSwitchResult
		decode(t, body, &result)
		var got []api.ModelSwitchItemStatus
		for _, item := range result.Items {
			got = append(got, item.Status)
		}
		if !slices.Equal(got, want) {
			t.Fatalf("%s got %v want %v: %s", action, got, want, body)
		}
		return result
	}
	ids := []string{me, analyst, queued, steering, stale, other.Actor.ID, "missing", incompatible}
	preview := post("preview", map[string]any{"agent_ids": ids, "target": switchTarget()}, "ready", "busy", "ready", "busy", "ready", "unauthorized", "not_found_or_inaccessible", "incompatible")
	if preview.UnselectedFollowers == nil || !slices.ContainsFunc(*preview.UnselectedFollowers, func(f api.ModelSwitchFollower) bool { return f.AgentId == reviewer }) || preview.Items[5].Before != nil || preview.Items[6].Name != nil || readAgentRuntimeRow(t, env, me).ConfigurationRevision != 1 {
		t.Fatalf("unexpected preview %+v", preview)
	}
	for field, bad := range map[string]string{"runtime_model": "absent", "reasoning_effort": "ultra"} {
		target := switchTarget()
		target[field] = bad
		post("preview", map[string]any{"agent_ids": []string{me}, "target": target}, "incompatible")
		post("apply", map[string]any{"batch_id": field, "items": []api.ModelSwitchSelection{switchSelection(me)}, "target": target}, "incompatible")
	}
	if _, err := env.pool.Exec(t.Context(), `UPDATE agent_registrations SET configuration_revision=2 WHERE actor_id=$1`, stale); err != nil {
		t.Fatal(err)
	}
	var items []api.ModelSwitchSelection
	for _, id := range ids {
		items = append(items, switchSelection(id))
	}
	post("preview", map[string]any{"items": items[4:5], "target": switchTarget()}, "conflict")
	// A transient database error must leave a replayable receipt and no partial write.
	if _, err := env.pool.Exec(t.Context(), `
		CREATE FUNCTION reject_switch() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN RAISE EXCEPTION 'Temporary lock' USING ERRCODE='55P03'; END $$;
		CREATE TRIGGER reject_switch BEFORE UPDATE OF runtime_model ON agent_registrations
		FOR EACH ROW EXECUTE FUNCTION reject_switch()`); err != nil {
		t.Fatal(err)
	}
	failed := post("apply", map[string]any{"batch_id": "transient", "items": items[:1], "target": switchTarget()}, "failed")
	if !failed.Items[0].Retryable || failed.Items[0].Reason != api.SwitchTransientFailure || readAgentRuntimeRow(t, env, me).ConfigurationRevision != 1 {
		t.Fatal("transient failure did not roll back cleanly")
	}
	if _, err := env.pool.Exec(t.Context(), `DROP TRIGGER reject_switch ON agent_registrations`); err != nil {
		t.Fatal(err)
	}
	apply := map[string]any{"target": switchTarget(), "items": items, "batch_id": "mixed"}
	want := []api.ModelSwitchItemStatus{"applied", "busy", "applied", "busy", "conflict", "unauthorized", "not_found_or_inaccessible", "incompatible"}
	result := post("apply", apply, want...)
	if !result.Items[1].Retryable || !result.Items[3].Retryable || result.Items[4].Retryable || result.Items[0].Before.RuntimeModel != "localmodels-byok" || result.Items[0].After.RuntimeModel != "localmodels-byok-v2" {
		t.Fatalf("unexpected outcomes %+v", result)
	}
	if countRows(t, env, `SELECT count(*) FROM agent_local_runs WHERE run_id='switch-running' AND status='running' OR run_id='switch-queued' AND status='queued'`) != 2 || countRows(t, env, `SELECT count(*) FROM agent_runtime_inputs WHERE input_id='steer-switch' AND status='steering'`) != 1 {
		t.Fatal("batch interrupted work")
	}
	if _, err := env.pool.Exec(t.Context(), `DELETE FROM agent_local_runs WHERE run_id='switch-running'; DELETE FROM agent_runtime_inputs WHERE input_id='steer-switch'`); err != nil {
		t.Fatal(err)
	}
	post("apply", apply, want...)
	if status, _, _ := env.request(bob, http.MethodGet, switchPath+"batches/mixed", nil, ""); status != 404 {
		t.Fatalf("cross-sponsor receipt %d", status)
	}
	if status, _, _ := env.request(alice, http.MethodPost, switchPath+"apply", map[string]any{"batch_id": "mixed", "items": items[:1], "target": switchTarget()}, ""); status != 409 {
		t.Fatalf("changed replay %d", status)
	}
	retry := post("apply", map[string]any{"batch_id": "retry", "retry_batch_id": "mixed"}, "applied", "applied")
	if retry.Items[0].AgentId != analyst || retry.Items[1].AgentId != steering {
		t.Fatalf("retried wrong agents %+v", retry)
	}
	for _, id := range []string{me, analyst, queued, steering} {
		row := readAgentRuntimeRow(t, env, id)
		if row.ConfigurationRevision != 2 || row.RuntimeRevision != 2 || row.Effort != "high" || row.Model != "localmodels-byok-v2" || row.FollowsAnotherMeRuntime {
			t.Fatalf("unexpected row %+v", row)
		}
	}
	if got := readAgentRuntimeRow(t, env, reviewer); got != untouched {
		t.Fatalf("unselected follower changed %+v -> %+v", untouched, got)
	}
	post("preview", map[string]any{"runtime_type": "pi", "runtime_model": "localmodels-byok-v2", "target": switchTarget()}, "unchanged", "unchanged", "unchanged", "unchanged")
}

func TestModelSwitchAgentConfirmation(t *testing.T) {
	allowParallelIntegrationTest(t)
	env, pool := newConnectedAnotherMeEnv(t, nil)
	alice := env.login("alice", alicePassword)
	me := anotherMeActorID(t, env, acmeTenant, "actor_acme_alice")
	touchAnotherMeComputer(t, env, anotherMeFixtureComputerID(acmeTenant, "actor_acme_alice"), byokPiDiagnostics())
	id := findSponsorAgentIDByName(t, env, "Research Analyst")
	issued, err := agentcredential.New(pool).IssueManaged(t.Context(), readAgentRuntimeRow(t, env, me).AgentManagementID, "batch test")
	if err != nil {
		t.Fatal(err)
	}
	caller := agentCommandCaller{t: t, env: env, token: issued.AccessToken}
	agent := caller.in("room", anotherMeRoomID(t, pool, "actor_acme_alice"))
	const path = "agents/batch-model-switch/"
	preview := map[string]any{"agent_ids": []string{id}, "target": switchTarget()}
	if status, body := agent.post(path+"preview", preview); status != 200 || !bytes.Contains(body, []byte(`"status":"ready"`)) {
		t.Fatalf("preview %d %s", status, body)
	}
	request := map[string]any{"batch_id": "confirmed", "target": switchTarget(), "items": []api.ModelSwitchSelection{switchSelection(id)}}
	input := map[string]any{"invocation_id": agentInvocation("switch"), "request": request}
	status, body := agent.post(path+"apply", input)
	var card agentChangeResult
	decode(t, body, &card)
	if status != 200 || card.Status != "confirmation_pending" || readAgentRuntimeRow(t, env, id).ConfigurationRevision != 1 {
		t.Fatalf("pending %d %s", status, body)
	}
	if status, replay := agent.post(path+"apply", input); status != 200 || !bytes.Equal(body, replay) {
		t.Fatalf("replayed %d %s", status, replay)
	}
	request["batch_id"] = "changed"
	if status, body := agent.post(path+"apply", input); status != 409 {
		t.Fatalf("changed input %d %s", status, body)
	}
	decideAgentChange(t, env, alice, card, map[string]any{"decision": "approve"}, "succeeded")
	if status, body := agent.post(path+"get", map[string]any{"batch_id": "confirmed"}); status != 200 || !bytes.Contains(body, []byte(`"status":"applied"`)) || readAgentRuntimeRow(t, env, id).ConfigurationRevision != 2 {
		t.Fatalf("read %d %s", status, body)
	}
}

func TestModelSwitchMobileGateway(t *testing.T) {
	allowParallelIntegrationTest(t)
	settings := config.ForTest()
	settings.TeamHubInternalToken = teamHubInternalToken
	settings.NodeServicesInternalToken = nodeServicesInternalToken
	settings.Mobile = config.MobileConfig{StaticKeySecret: make([]byte, 32), LANAddress: "127.0.0.1:0"}
	env := newPersistentSessionEnvWithConfig(t, settings, withAgentManagement(&recordingAgentManagement{}), withLocalComputers(&recordingLocalComputers{}))
	alice := env.login("alice", alicePassword)
	me, _ := connectAnotherMeComputerWithDiagnostics(t, env, acmeTenant, "actor_acme_alice", byokPiDiagnostics())
	code := waitForPairingCode(t, env, alice)
	hostKey, err := base64.RawURLEncoding.DecodeString(code.HostKey)
	if err != nil {
		t.Fatal(err)
	}
	static, err := mobileSuite.GenerateKeypair(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	phone := dialMobilePhone(t, code.LAN[0], hostKey, static, map[string]any{"type": "pair", "invite": code.Invite, "name": "Test Phone", "platform": "android"})
	payload := map[string]any{"target": switchTarget(), "agent_ids": []string{me}}
	if _, _, reset := phone.do(http.MethodPost, switchPath+"preview", payload); reset != "PAIRING_PENDING" {
		t.Fatalf("unauthorized preview %q", reset)
	}
	if status, _, body := env.request(alice, http.MethodPost, "/v0/me/phones/"+phone.hello["phone_id"].(string)+"/approve", nil, ""); status != 204 {
		t.Fatalf("approve %d %s", status, body)
	}
	phone.awaitControl("approved")
	if status, body, _ := phone.do(http.MethodPost, switchPath+"preview", payload); status != 200 || !bytes.Contains(body, []byte(`"status":"ready"`)) {
		t.Fatalf("preview %d %s", status, body)
	}
	apply := map[string]any{"target": switchTarget(), "batch_id": "shared", "items": []api.ModelSwitchSelection{switchSelection(me)}}
	desktop := make(chan asyncHTTPResult, 1)
	if err := startAsyncJSONRequest(desktop, "desktop", alice, http.MethodPost, env.server.URL+switchPath+"apply", "", apply); err != nil {
		t.Fatal(err)
	}
	status, body, _ := phone.do(http.MethodPost, switchPath+"apply", apply)
	if status != 200 || !bytes.Contains(body, []byte(`"status":"applied"`)) {
		t.Fatalf("apply %d %s", status, body)
	}
	replay := receiveWithin(t, desktop, 10*time.Second)
	if replay.err != nil || replay.status != 200 || !bytes.Equal(body, replay.body) || readAgentRuntimeRow(t, env, me).ConfigurationRevision != 2 {
		t.Fatalf("desktop replay %d %s %v", replay.status, replay.body, replay.err)
	}
	if status, stored, _ := phone.do(http.MethodGet, switchPath+"batches/shared", nil); status != 200 || !bytes.Equal(body, stored) {
		t.Fatalf("mobile read %d %s", status, stored)
	}
}
