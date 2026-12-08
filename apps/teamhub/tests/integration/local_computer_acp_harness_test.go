package integration_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/config"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/roomagent"
	"github.com/simplexai-labs/linger/contracts-go/nodeservicesinternal"
	httpapi "github.com/simplexai-labs/linger/contracts-go/teamhubpublic"
)

const acpHarnessTestSecret = "sk-acp-harness-never-stored"

type acpHarnessComputers struct {
	recordingLocalComputers
	mu         sync.Mutex
	configured []nodeservicesinternal.AcpHarnessConfigureRequest
	harnessIDs []string
}

func (c *acpHarnessComputers) ConfigureLocalComputerAcpHarness(
	_ context.Context,
	_ roomagent.ModelSourceTarget,
	harnessID string,
	request nodeservicesinternal.AcpHarnessConfigureRequest,
) (nodeservicesinternal.LocalComputerAcpHarness, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.harnessIDs = append(c.harnessIDs, harnessID)
	c.configured = append(c.configured, request)

	if harnessID != "dsh" {
		return nodeservicesinternal.LocalComputerAcpHarness{}, &roomagent.AcpHarnessError{
			Code:    "ACP_HARNESS_NOT_FOUND",
			Message: "unknown ACP harness",
		}
	}
	if request.Env != nil {
		if key, ok := (*request.Env)["DEEPSEEK_API_KEY"]; ok && key != acpHarnessTestSecret {
			return nodeservicesinternal.LocalComputerAcpHarness{}, &roomagent.AcpHarnessError{
				Code:    "ACP_HARNESS_AUTH_FAILED",
				Message: "dsh rejected DEEPSEEK_API_KEY (401 Unauthorized)",
			}
		}
	}
	enabled := true
	if request.Enabled != nil {
		enabled = *request.Enabled
	}
	required := true
	isDefault := true
	version := "0.2.2"
	return nodeservicesinternal.LocalComputerAcpHarness{
		Id:        "dsh",
		Name:      "DeepSeek Harness",
		Source:    nodeservicesinternal.AcpHarnessSourceBuiltin,
		Enabled:   enabled,
		Installed: true,
		Status:    "ready",
		Version:   &version,
		AllowedEnv: []nodeservicesinternal.AcpHarnessEnvKeySpec{{
			Key:      "DEEPSEEK_API_KEY",
			Label:    "DeepSeek API key",
			Secret:   true,
			Required: &required,
		}},
		ConfiguredEnvKeys: []string{"DEEPSEEK_API_KEY"},
		Models: []nodeservicesinternal.AgentModel{{
			Id:        "dsh/deepseek-flash",
			Label:     "DeepSeek Harness - DeepSeek Flash",
			IsDefault: &isDefault,
		}},
	}, nil
}

func TestLocalComputerAcpHarnessOwnerConfigurationAndAgentPlacement(t *testing.T) {
	allowParallelIntegrationTest(t)

	databaseURL := newIntegrationDatabase(t)
	pool, err := pgxpool.New(context.Background(), databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	seedReadyFixtureComputers(t, pool)
	if _, err := pool.Exec(t.Context(), `
UPDATE local_computers
SET runtime_inventory = '["codex","acp"]'::jsonb,
    runtime_diagnostics = jsonb_build_array(
        jsonb_build_object('type','codex','status','ready','protocol','app-server','checked_at',to_jsonb(now())),
        jsonb_build_object(
            'type','acp',
            'status','ready',
            'protocol','acp-1.0',
            'checked_at',to_jsonb(now()),
            'models',jsonb_build_array(
                jsonb_build_object('id','dsh/deepseek-flash','label','DeepSeek Harness - DeepSeek Flash','allowed_reasoning_effort',jsonb_build_array(),'link','api','is_default',true)
            ),
            'harnesses',jsonb_build_array(
                jsonb_build_object(
                    'id','dsh',
                    'name','DeepSeek Harness',
                    'source','builtin',
                    'enabled',true,
                    'installed',true,
                    'status','ready',
                    'version','0.2.2',
                    'allowed_env',jsonb_build_array(
                        jsonb_build_object('key','DEEPSEEK_API_KEY','label','DeepSeek API key','secret',true,'required',true)
                    ),
                    'configured_env_keys',jsonb_build_array('DEEPSEEK_API_KEY'),
                    'models',jsonb_build_array(
                        jsonb_build_object('id','dsh/deepseek-flash','label','DeepSeek Harness - DeepSeek Flash','allowed_reasoning_effort',jsonb_build_array(),'link','api','is_default',true)
                    )
                )
            )
        )
    )
WHERE computer_id = $1`, fixtureComputerID); err != nil {
		t.Fatal(err)
	}

	management := &recordingAgentManagement{}
	computers := &acpHarnessComputers{}
	artifactRoot := integrationArtifactRoot(t)
	application, err := newIntegrationApp(context.Background(), config.ForTest(func(c *config.Config) {
		c.DatabaseURL = databaseURL
		c.SessionTTL = time.Hour
		c.CookieName = "teamhub_session"
		c.TeamHubInternalToken = teamHubInternalToken
		c.NodeServicesInternalToken = nodeServicesInternalToken
		c.AgentRunTokenSecret = agentRunTokenSecret
		c.RoomDocument.RuntimeURL = "http://document-runtime.test"
		c.ArtifactStorageRoot = artifactRoot
	}), withAgentManagement(management), withLocalComputers(computers))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(application.Close)
	server := httptest.NewServer(application.Handler())
	registerIntegrationServerCleanup(t, server)
	env := &testEnv{t: t, databaseURL: databaseURL, pool: pool, server: server, artifactRoot: artifactRoot}
	alice := env.login("alice", alicePassword)
	bob := seedPeerHuman(t, env)

	// 1. Inventory lists projected ACP harnesses and namespaced ACP models.
	status, _, body := env.request(alice, http.MethodGet, "/v0/tenants/"+acmeTenant+"/local-computers", nil, "")
	if status != http.StatusOK {
		t.Fatalf("GET local-computers: %d %s", status, body)
	}
	var page httpapi.LocalComputerPage
	decode(t, body, &page)
	var found *httpapi.LocalComputer
	for i := range page.Items {
		if page.Items[i].ComputerId == fixtureComputerID {
			found = &page.Items[i]
			break
		}
	}
	if found == nil || found.AcpHarnesses == nil || len(*found.AcpHarnesses) != 1 || (*found.AcpHarnesses)[0].Id != "dsh" {
		t.Fatalf("expected projected dsh harness in LocalComputerPage, got %+v", found)
	}

	endpoint := "/v0/tenants/" + acmeTenant + "/local-computers/" + fixtureComputerID + "/acp-harnesses/dsh"

	// 2. Executable fields (command/args) are strictly rejected at the HTTP boundary.
	status, _, body = env.request(alice, http.MethodPost, endpoint, map[string]any{
		"enabled": true,
		"command": "/bin/sh",
		"args":    []string{"-c", "id"},
	}, "")
	if status != http.StatusBadRequest {
		t.Fatalf("expected 400 on executable command field, got %d %s", status, body)
	}

	// 3. Non-owner Tenant member receives 403 ACP_HARNESS_FORBIDDEN before touching the Computer.
	status, _, body = env.request(bob, http.MethodPost, endpoint, map[string]any{
		"enabled": true,
		"env":     map[string]any{"DEEPSEEK_API_KEY": acpHarnessTestSecret},
	}, "")
	if status != http.StatusForbidden || !containsJSONText(body, "ACP_HARNESS_FORBIDDEN") {
		t.Fatalf("expected 403 ACP_HARNESS_FORBIDDEN for non-owner, got %d %s", status, body)
	}

	// 4. Owner configures data-only env key; secret never echoes in response or persists in PostgreSQL.
	status, _, body = env.request(alice, http.MethodPost, endpoint, map[string]any{
		"enabled": true,
		"env":     map[string]any{"DEEPSEEK_API_KEY": acpHarnessTestSecret},
	}, "")
	if status != http.StatusOK || !containsJSONText(body, `"id":"dsh"`) || containsJSONText(body, acpHarnessTestSecret) {
		t.Fatalf("owner configure dsh: %d %s", status, body)
	}
	var rawDiagnostics string
	if err := pool.QueryRow(t.Context(), `SELECT runtime_diagnostics::text FROM local_computers WHERE computer_id = $1`, fixtureComputerID).Scan(&rawDiagnostics); err != nil {
		t.Fatal(err)
	}
	if containsJSONText([]byte(rawDiagnostics), acpHarnessTestSecret) {
		t.Fatal("secret API key leaked into PostgreSQL local_computers.runtime_diagnostics")
	}

	// 5. Invalid credentials return structured 502 ACP_HARNESS_AUTH_FAILED.
	status, _, body = env.request(alice, http.MethodPost, endpoint, map[string]any{
		"enabled": true,
		"env":     map[string]any{"DEEPSEEK_API_KEY": "wrong-key"},
	}, "")
	if status != http.StatusBadGateway || !containsJSONText(body, "ACP_HARNESS_AUTH_FAILED") {
		t.Fatalf("expected 502 ACP_HARNESS_AUTH_FAILED, got %d %s", status, body)
	}

	// 6. Agent registration accepts local_runtime_type = "acp" and model = "dsh/deepseek-flash" (migration 00919).
	status, _, body = env.request(alice, http.MethodPost, "/v0/tenants/"+acmeTenant+"/agents", map[string]any{
		"name":         "DeepSeek Reviewer",
		"instructions": "Review code carefully.",
		"runtime": map[string]any{
			"model": "dsh/deepseek-flash",
			"placement": map[string]any{
				"type":               "local",
				"computer_id":        fixtureComputerID,
				"runtime_type":       "acp",
				"workspace_grant_id": "grant_files",
			},
		},
	}, "create-acp-agent")
	if status != http.StatusCreated || !containsJSONText(body, `"runtime_type":"acp"`) || !containsJSONText(body, `"model":"dsh/deepseek-flash"`) {
		t.Fatalf("create ACP agent: %d %s", status, body)
	}

	// 7. Offline Computer refuses ACP harness configuration with 503 LOCAL_COMPUTER_OFFLINE.
	if _, err := pool.Exec(t.Context(), `UPDATE local_computers SET status = 'offline' WHERE computer_id = $1`, fixtureComputerID); err != nil {
		t.Fatal(err)
	}
	status, _, body = env.request(alice, http.MethodPost, endpoint, map[string]any{"enabled": false}, "")
	if status != http.StatusServiceUnavailable || !containsJSONText(body, "LOCAL_COMPUTER_OFFLINE") {
		t.Fatalf("expected 503 LOCAL_COMPUTER_OFFLINE for offline computer, got %d %s", status, body)
	}
}
