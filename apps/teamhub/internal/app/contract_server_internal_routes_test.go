package app

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/agentruntimestate"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/config"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/voicemedia"
)

// The internal contract is registered once; each caller still gets its own
// credential check and parameter error body.
func TestInternalContractRoutesKeepEachCallersCheck(t *testing.T) {
	gin.SetMode(gin.TestMode)
	a := &App{
		cfg: config.ForTest(func(c *config.Config) {
			c.Voice.RuntimeToken = "voice-token"
			c.TeamHubInternalToken = "teamhub-internal-token"
		}),
		// Voice Runtime callbacks answer only with voice media on.
		voiceMedia: voicemedia.New(nil, nil, nil),
	}
	engine := gin.New()
	engine.Use(func(c *gin.Context) { c.Set("request_id", "request-contract-test") })
	a.registerContractRoutes(engine)

	for _, test := range []struct {
		name, method, path string
		header             http.Header
		status             int
		body               string
	}{
		{
			name: "voice runtime", method: http.MethodPost, path: "/internal/v1/voice/observations",
			header: http.Header{"Authorization": {"Bearer teamhub-internal-token"}},
			status: http.StatusUnauthorized, body: `{"code":"UNAUTHENTICATED","message":"Voice Runtime authentication is invalid"}`,
		},
		{
			name: "agent service rejects the voice credential", method: http.MethodGet, path: "/v0/agent-runtime/config?agent_id=agent_1",
			header: http.Header{"Authorization": {"Bearer voice-token"}},
			status: http.StatusUnauthorized, body: `"code":"UNAUTHENTICATED"`,
		},
		{
			name: "voice runtime parameters", method: http.MethodPut, path: "/internal/v1/voice/media-objects",
			status: http.StatusBadRequest, body: `{"code":"INVALID_REQUEST","message":"Voice Runtime request is invalid"}`,
		},
		{
			name: "mcp context", method: http.MethodPost, path: "/internal/agents/agent_1/mcp-context/actions/resolve",
			header: http.Header{"X-Teamhub-Context-Kind": {"room"}},
			status: http.StatusBadRequest, body: `"message":"Specify one business context kind and identifier"`,
		},
		{
			name: "agent service", method: http.MethodPost, path: "/v0/agent-runtime/contexts/recently-used",
			header: http.Header{"X-Teamhub-Context-Kind": {"room"}},
			status: http.StatusBadRequest, body: `"message":"Specify one business context kind and identifier"`,
		},
		{
			name: "agent CLI file parameters", method: http.MethodGet, path: "/api/agent/v1/files?limit=many",
			status: http.StatusBadRequest, body: `"code":"INVALID_REQUEST"`,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(test.method, test.path, strings.NewReader("{}"))
			for name, values := range test.header {
				request.Header[name] = values
			}
			response := httptest.NewRecorder()
			engine.ServeHTTP(response, request)
			if response.Code != test.status || !strings.Contains(response.Body.String(), test.body) {
				t.Fatalf("status=%d body=%s want %d with %s", response.Code, response.Body.String(), test.status, test.body)
			}
		})
	}
}

func TestAgentRuntimeCompactionStateHTTPValidation(t *testing.T) {
	gin.SetMode(gin.TestMode)
	a := &App{
		cfg: config.ForTest(func(c *config.Config) {
			c.TeamHubInternalToken = "teamhub-internal-token"
		}),
		agentRuntimeState: agentruntimestate.New(nil),
	}
	engine := gin.New()
	engine.Use(func(c *gin.Context) { c.Set("request_id", "request-compaction-validation") })
	a.registerContractRoutes(engine)

	contextKey, err := agentruntimestate.EncodeContextRef(agentruntimestate.ContextRef{
		Kind: "meta", AgentID: "agent_1", RoomID: "room_1",
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name string
		body string
	}{
		{name: "empty compaction_state object", body: `{"context_key":` + strconvQuote(contextKey) + `,"epoch":"agent-epoch-v1:1:abc","compaction_state":{}}`},
		{name: "missing notice_pending", body: `{"context_key":` + strconvQuote(contextKey) + `,"epoch":"agent-epoch-v1:1:abc","compaction_state":{"succeeded_runs":1}}`},
		{name: "missing succeeded_runs", body: `{"context_key":` + strconvQuote(contextKey) + `,"epoch":"agent-epoch-v1:1:abc","compaction_state":{"notice_pending":false}}`},
		{name: "null succeeded_runs", body: `{"context_key":` + strconvQuote(contextKey) + `,"epoch":"agent-epoch-v1:1:abc","compaction_state":{"succeeded_runs":null,"notice_pending":false}}`},
		{name: "null notice_pending", body: `{"context_key":` + strconvQuote(contextKey) + `,"epoch":"agent-epoch-v1:1:abc","compaction_state":{"succeeded_runs":1,"notice_pending":null}}`},
		{name: "notice_message_id without notice_pending", body: `{"context_key":` + strconvQuote(contextKey) + `,"epoch":"agent-epoch-v1:1:abc","compaction_state":{"succeeded_runs":0,"notice_pending":false,"notice_message_id":"msg-1"}}`},
		{name: "blank notice_message_id", body: `{"context_key":` + strconvQuote(contextKey) + `,"epoch":"agent-epoch-v1:1:abc","compaction_state":{"succeeded_runs":0,"notice_pending":true,"notice_message_id":"   "}}`},
		{name: "negative succeeded_runs", body: `{"context_key":` + strconvQuote(contextKey) + `,"epoch":"agent-epoch-v1:1:abc","compaction_state":{"succeeded_runs":-1,"notice_pending":false}}`},
		{name: "invalid expected_session_revision", body: `{"context_key":` + strconvQuote(contextKey) + `,"epoch":"agent-epoch-v1:1:abc","expected_session_revision":"-1"}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodPost, "/v0/agent-runtime/contexts/compaction", strings.NewReader(test.body))
			request.Header.Set("Authorization", "Bearer teamhub-internal-token")
			request.Header.Set("Content-Type", "application/json")
			response := httptest.NewRecorder()
			engine.ServeHTTP(response, request)
			if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"code":"INVALID_REQUEST"`) {
				t.Fatalf("status=%d body=%s, want 400 INVALID_REQUEST", response.Code, response.Body.String())
			}
		})
	}
}

func TestAgentRuntimePromptDeliveryStateHTTPValidation(t *testing.T) {
	gin.SetMode(gin.TestMode)
	a := &App{
		cfg: config.ForTest(func(c *config.Config) {
			c.TeamHubInternalToken = "teamhub-internal-token"
		}),
		agentRuntimeState: agentruntimestate.New(nil),
	}
	engine := gin.New()
	engine.Use(func(c *gin.Context) { c.Set("request_id", "request-prompt-delivery-validation") })
	a.registerContractRoutes(engine)

	contextKey, err := agentruntimestate.EncodeContextRef(agentruntimestate.ContextRef{
		Kind: "meta", AgentID: "agent_1", RoomID: "room_1",
	})
	if err != nil {
		t.Fatal(err)
	}
	validHash := strings.Repeat("a", 64)
	for _, test := range []struct {
		name string
		body string
	}{
		{name: "unknown top-level field", body: `{"context_key":` + strconvQuote(contextKey) + `,"epoch":"agent-epoch-v1:1:abc","extra":1}`},
		{name: "unknown nested field", body: `{"context_key":` + strconvQuote(contextKey) + `,"epoch":"agent-epoch-v1:1:abc","prompt_delivery_state":{"user_memory_sha256":"` + validHash + `","extra":"nope"}}`},
		{name: "empty user_memory_sha256", body: `{"context_key":` + strconvQuote(contextKey) + `,"epoch":"agent-epoch-v1:1:abc","prompt_delivery_state":{"user_memory_sha256":""}}`},
		{name: "uppercase user_memory_sha256", body: `{"context_key":` + strconvQuote(contextKey) + `,"epoch":"agent-epoch-v1:1:abc","prompt_delivery_state":{"user_memory_sha256":"` + strings.Repeat("A", 64) + `"}}`},
		{name: "short context_resources_sha256", body: `{"context_key":` + strconvQuote(contextKey) + `,"epoch":"agent-epoch-v1:1:abc","prompt_delivery_state":{"context_resources_sha256":"deadbeef"}}`},
		{name: "mutually exclusive user_memory sha256 and resend_required", body: `{"context_key":` + strconvQuote(contextKey) + `,"epoch":"agent-epoch-v1:1:abc","prompt_delivery_state":{"user_memory_sha256":"` + validHash + `","user_memory_resend_required":true}}`},
		{name: "mutually exclusive context_resources sha256 and resend_required", body: `{"context_key":` + strconvQuote(contextKey) + `,"epoch":"agent-epoch-v1:1:abc","prompt_delivery_state":{"context_resources_sha256":"` + validHash + `","context_resources_resend_required":true}}`},
		{name: "empty confirmed_run_id", body: `{"context_key":` + strconvQuote(contextKey) + `,"epoch":"agent-epoch-v1:1:abc","prompt_delivery_state":{"confirmed_run_id":""}}`},
		{name: "padded confirmed_run_id", body: `{"context_key":` + strconvQuote(contextKey) + `,"epoch":"agent-epoch-v1:1:abc","prompt_delivery_state":{"confirmed_run_id":" run-1 "}}`},
		{name: "overlong confirmed_run_id", body: `{"context_key":` + strconvQuote(contextKey) + `,"epoch":"agent-epoch-v1:1:abc","prompt_delivery_state":{"confirmed_run_id":"` + strings.Repeat("r", 129) + `"}}`},
		{name: "invalid expected_session_revision", body: `{"context_key":` + strconvQuote(contextKey) + `,"epoch":"agent-epoch-v1:1:abc","expected_session_revision":"-1"}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodPost, "/v0/agent-runtime/contexts/prompt-delivery", strings.NewReader(test.body))
			request.Header.Set("Authorization", "Bearer teamhub-internal-token")
			request.Header.Set("Content-Type", "application/json")
			response := httptest.NewRecorder()
			engine.ServeHTTP(response, request)
			if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"code":"INVALID_REQUEST"`) {
				t.Fatalf("status=%d body=%s, want 400 INVALID_REQUEST", response.Code, response.Body.String())
			}
		})
	}

	// Verify agentExecutionContextToContract preserves true resend flags, confirmed_run_id, and last_claimed_run_id.
	runID := "run-proj-1"
	converted, err := agentExecutionContextToContract(agentruntimestate.Context{
		Ref:               agentruntimestate.ContextRef{Kind: "meta", AgentID: "agent_1", RoomID: "room_1"},
		ContextKey:        contextKey,
		TenantID:          "tenant_1",
		AgentActorID:      "actor_1",
		RoomKind:          "direct",
		TargetResidency:   "active",
		StateRevision:     1,
		NextInputSequence: 1,
		LastClaimedRunID:  runID,
		PromptDeliveryState: &agentruntimestate.PromptDeliveryState{
			UserMemoryResendRequired: true,
			ContextResourcesSHA256:   &validHash,
			ConfirmedRunID:           &runID,
		},
	})
	if err != nil {
		t.Fatalf("agentExecutionContextToContract: %v", err)
	}
	if converted.LastClaimedRunId == nil || *converted.LastClaimedRunId != runID {
		t.Fatalf("unexpected projected LastClaimedRunId: %#v", converted.LastClaimedRunId)
	}
	if converted.PromptDeliveryState == nil ||
		converted.PromptDeliveryState.UserMemoryResendRequired == nil ||
		!*converted.PromptDeliveryState.UserMemoryResendRequired ||
		converted.PromptDeliveryState.UserMemorySha256 != nil ||
		converted.PromptDeliveryState.ContextResourcesResendRequired != nil ||
		converted.PromptDeliveryState.ContextResourcesSha256 == nil ||
		*converted.PromptDeliveryState.ContextResourcesSha256 != validHash ||
		converted.PromptDeliveryState.ConfirmedRunId == nil ||
		*converted.PromptDeliveryState.ConfirmedRunId != runID {
		t.Fatalf("unexpected projected PromptDeliveryState: %#v", converted.PromptDeliveryState)
	}

	// Verify confirmed_run_id-only PromptDeliveryState is projected (not dropped as empty).
	runOnlyConverted, err := agentExecutionContextToContract(agentruntimestate.Context{
		Ref:                 agentruntimestate.ContextRef{Kind: "meta", AgentID: "agent_1", RoomID: "room_1"},
		ContextKey:          contextKey,
		TenantID:            "tenant_1",
		AgentActorID:        "actor_1",
		RoomKind:            "direct",
		TargetResidency:     "active",
		StateRevision:       1,
		NextInputSequence:   1,
		LastClaimedRunID:    runID,
		PromptDeliveryState: &agentruntimestate.PromptDeliveryState{ConfirmedRunID: &runID},
	})
	if err != nil {
		t.Fatalf("agentExecutionContextToContract confirmed_run_id-only: %v", err)
	}
	if runOnlyConverted.PromptDeliveryState == nil ||
		runOnlyConverted.PromptDeliveryState.ConfirmedRunId == nil ||
		*runOnlyConverted.PromptDeliveryState.ConfirmedRunId != runID {
		t.Fatalf("unexpected confirmed_run_id-only projection: %#v", runOnlyConverted.PromptDeliveryState)
	}
}

func TestWriteAgentRuntimeStateErrorMapsContextTerminalSeparatelyFromConflict(t *testing.T) {
	gin.SetMode(gin.TestMode)
	if !errors.Is(agentruntimestate.ErrContextTerminal, agentruntimestate.ErrConflict) {
		t.Fatal("ErrContextTerminal must wrap ErrConflict")
	}
	a := &App{}
	for _, tc := range []struct {
		name     string
		err      error
		wantCode string
	}{
		{
			name:     "terminal context",
			err:      agentruntimestate.ErrContextTerminal,
			wantCode: `"code":"CONTEXT_TERMINAL"`,
		},
		{
			name:     "generic runtime conflict",
			err:      agentruntimestate.ErrConflict,
			wantCode: `"code":"AGENT_RUNTIME_CONFLICT"`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(recorder)
			c.Request = httptest.NewRequest(http.MethodPost, "/v0/agent-runtime/contexts/prompt-delivery", nil)
			c.Set("request_id", "req-runtime-err")
			if !a.writeAgentRuntimeStateError(c, "set prompt delivery state", tc.err) {
				t.Fatal("writeAgentRuntimeStateError returned false")
			}
			if recorder.Code != http.StatusConflict || !strings.Contains(recorder.Body.String(), tc.wantCode) {
				t.Fatalf("status=%d body=%s, want 409 with %s", recorder.Code, recorder.Body.String(), tc.wantCode)
			}
		})
	}
}

func strconvQuote(value string) string {
	return `"` + strings.ReplaceAll(strings.ReplaceAll(value, `\`, `\\`), `"`, `\"`) + `"`
}
