package app

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/agentauth"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/agentregistry"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/idempotency"
	api "github.com/simplexai-labs/linger/contracts-go/teamhubagentapi"
)

type fakeAgentOwnSkillService struct {
	list   func(ctx context.Context, authorizer agentauth.Authorizer, token string) (api.AgentOwnSkillBindingList, error)
	unbind func(ctx context.Context, authorizer agentauth.Authorizer, token string, input agentregistry.AgentOwnSkillUnbindInput) (api.AgentUnbindSkillBindingResponse, error)
}

func (f *fakeAgentOwnSkillService) ListAgentOwnSkillBindings(ctx context.Context, authorizer agentauth.Authorizer, token string) (api.AgentOwnSkillBindingList, error) {
	return f.list(ctx, authorizer, token)
}

func (f *fakeAgentOwnSkillService) UnbindAgentOwnSkillBinding(ctx context.Context, authorizer agentauth.Authorizer, token string, input agentregistry.AgentOwnSkillUnbindInput) (api.AgentUnbindSkillBindingResponse, error) {
	return f.unbind(ctx, authorizer, token, input)
}

func TestAgentOwnSkillBindingsListAndUnbindContract(t *testing.T) {
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	bindingID := "agent_skill_binding_one"
	var gotUnbind agentregistry.AgentOwnSkillUnbindInput
	var gotToken string
	server := &App{
		logger: slog.Default(),
		agentSkills: &fakeAgentOwnSkillService{
			list: func(_ context.Context, _ agentauth.Authorizer, token string) (api.AgentOwnSkillBindingList, error) {
				gotToken = token
				return api.AgentOwnSkillBindingList{
					AgentActorId:   "actor_agent_one",
					BindingVersion: 4,
					EffectiveCount: 2,
					Limit:          100,
					Items: []api.AgentOwnSkillBinding{
						{
							SkillId:         "simplexai_teamhub_files",
							Name:            "teamhub-files",
							ManifestVersion: "1.0.5",
							Source:          api.AgentOwnSkillBindingSourceDefault,
							IsDefault:       true,
							Enabled:         true,
							AccessScope:     api.AgentOwnSkillBindingAccessScopePlatform,
						},
						{
							BindingId:       &bindingID,
							SkillId:         "skill_notes",
							Name:            "sidebar-notes",
							ManifestVersion: "1.0.1",
							Source:          api.AgentOwnSkillBindingSourceExplicit,
							IsDefault:       false,
							Enabled:         true,
							AccessScope:     api.AgentOwnSkillBindingAccessScopeOwner,
							UpdatedAt:       &now,
						},
					},
				}, nil
			},
			unbind: func(_ context.Context, _ agentauth.Authorizer, token string, input agentregistry.AgentOwnSkillUnbindInput) (api.AgentUnbindSkillBindingResponse, error) {
				gotToken = token
				gotUnbind = input
				return api.AgentUnbindSkillBindingResponse{
					Unbound:         true,
					BindingId:       bindingID,
					SkillId:         "skill_notes",
					Name:            "sidebar-notes",
					ManifestVersion: "1.0.1",
					BindingVersion:  5,
					Replayed:        false,
				}, nil
			},
		},
	}
	engine := newAgentAPIContractTestEngine(server)

	listResp := httptest.NewRecorder()
	listReq := httptest.NewRequest(http.MethodGet, "/api/agent/v1/skills/bindings", nil)
	listReq.Header.Set("Authorization", "Bearer th_agent_token_123")
	engine.ServeHTTP(listResp, listReq)
	if listResp.Code != http.StatusOK || gotToken != "th_agent_token_123" {
		t.Fatalf("list status=%d token=%q body=%s", listResp.Code, gotToken, listResp.Body.String())
	}
	var listed api.AgentOwnSkillBindingList
	if err := json.Unmarshal(listResp.Body.Bytes(), &listed); err != nil {
		t.Fatal(err)
	}
	if listed.EffectiveCount != 2 || listed.Limit != 100 || len(listed.Items) != 2 || !listed.Items[0].IsDefault || listed.Items[1].BindingId == nil {
		t.Fatalf("listed=%+v", listed)
	}

	unbindResp := httptest.NewRecorder()
	unbindReq := httptest.NewRequest(http.MethodDelete, "/api/agent/v1/skills/bindings/sidebar-notes?expected_binding_version=4", nil)
	unbindReq.Header.Set("Authorization", "Bearer th_agent_token_123")
	unbindReq.Header.Set("X-TeamHub-Operation-Id", "op-unbind-1")
	engine.ServeHTTP(unbindResp, unbindReq)
	if unbindResp.Code != http.StatusOK {
		t.Fatalf("unbind status=%d body=%s", unbindResp.Code, unbindResp.Body.String())
	}
	if gotUnbind.BindingRef != "sidebar-notes" || gotUnbind.OperationID != "op-unbind-1" || gotUnbind.ExpectedBindingVersion == nil || *gotUnbind.ExpectedBindingVersion != 4 {
		t.Fatalf("unbind input=%+v", gotUnbind)
	}
	var unbound api.AgentUnbindSkillBindingResponse
	if err := json.Unmarshal(unbindResp.Body.Bytes(), &unbound); err != nil {
		t.Fatal(err)
	}
	if !unbound.Unbound || unbound.BindingId != bindingID || unbound.BindingVersion != 5 {
		t.Fatalf("unbound=%+v", unbound)
	}
}

func TestAgentOwnSkillUnbindErrorMappings(t *testing.T) {
	tests := []struct {
		name           string
		err            error
		wantStatus     int
		wantCode       api.AgentApiErrorCode
		wantIssueCode  string
		wantMessageSub string
	}{
		{
			name:           "default skill immutable",
			err:            &agentregistry.DefaultSkillImmutableError{SkillID: "simplexai_teamhub_files", Name: "teamhub-files"},
			wantStatus:     http.StatusForbidden,
			wantCode:       api.AgentApiErrorCodeOperationForbidden,
			wantIssueCode:  "default_skill_immutable",
			wantMessageSub: "teamhub-files",
		},
		{
			name:       "missing or cross-agent binding returns 404",
			err:        pgx.ErrNoRows,
			wantStatus: http.StatusNotFound,
			wantCode:   api.AgentApiErrorCodeNotFound,
		},
		{
			name:       "version conflict returns 409 version_conflict",
			err:        agentregistry.ErrAgentSkillBindingConflict,
			wantStatus: http.StatusConflict,
			wantCode:   api.AgentApiErrorCodeVersionConflict,
		},
		{
			name:       "idempotency conflict returns 409 idempotency_conflict",
			err:        idempotency.ErrConflict,
			wantStatus: http.StatusConflict,
			wantCode:   api.AgentApiErrorCodeIdempotencyConflict,
		},
		{
			name: "ambiguous name returns 409 skill_set_conflict with binding IDs",
			err: &agentregistry.SkillSetConflictError{
				Cause:                 agentregistry.ErrAgentSkillEffectiveSetInvalid,
				Kind:                  agentregistry.SkillConflictAmbiguousName,
				SkillName:             "dup-skill",
				ConflictingBindingIDs: []string{"binding_1", "binding_2"},
				Summary:               "Multiple explicit bindings match Skill name dup-skill (binding_1, binding_2); pass binding_id",
			},
			wantStatus:     http.StatusConflict,
			wantCode:       api.AgentApiErrorCodeSkillSetConflict,
			wantIssueCode:  "ambiguous_name",
			wantMessageSub: "binding_1",
		},
		{
			name:       "unauthorized credential returns 401",
			err:        agentauth.ErrCredentialInvalid,
			wantStatus: http.StatusUnauthorized,
			wantCode:   api.AgentApiErrorCodeAgentCredentialInvalid,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			server := &App{
				logger: slog.Default(),
				agentSkills: &fakeAgentOwnSkillService{
					unbind: func(_ context.Context, _ agentauth.Authorizer, _ string, _ agentregistry.AgentOwnSkillUnbindInput) (api.AgentUnbindSkillBindingResponse, error) {
						return api.AgentUnbindSkillBindingResponse{}, tc.err
					},
				},
			}
			engine := newAgentAPIContractTestEngine(server)
			resp := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodDelete, "/api/agent/v1/skills/bindings/target-1", nil)
			req.Header.Set("Authorization", "Bearer th_agent_token_123")
			engine.ServeHTTP(resp, req)
			if resp.Code != tc.wantStatus {
				t.Fatalf("status=%d want=%d body=%s", resp.Code, tc.wantStatus, resp.Body.String())
			}
			assertAgentAPIError(t, resp, tc.wantCode)
			var env api.AgentApiErrorEnvelope
			if err := json.Unmarshal(resp.Body.Bytes(), &env); err != nil {
				t.Fatal(err)
			}
			if tc.wantMessageSub != "" && !strings.Contains(env.Error.Message, tc.wantMessageSub) {
				t.Fatalf("message=%q missing %q", env.Error.Message, tc.wantMessageSub)
			}
			if tc.wantIssueCode != "" {
				if env.Error.Issues == nil || len(*env.Error.Issues) == 0 || (*env.Error.Issues)[0].Code != tc.wantIssueCode {
					t.Fatalf("issues=%+v want code=%q", env.Error.Issues, tc.wantIssueCode)
				}
			}
		})
	}
}

func TestWriteAgentSkillPackageRuntimeErrorExposesConflictDiagnostics(t *testing.T) {
	conflict := &agentregistry.SkillSetConflictError{
		Cause:              agentregistry.ErrSkillDefaultNameConflict,
		Kind:               agentregistry.SkillConflictDefaultName,
		SkillName:          "teamhub-files",
		ConflictingSkillID: "simplexai_teamhub_files",
		Summary:            `Skill name "teamhub-files" conflicts with managed default Skill teamhub-files (simplexai_teamhub_files)`,
	}
	resp := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(resp)
	c.Set("request_id", "req-conflict-1")
	c.Request = httptest.NewRequest(http.MethodPost, "/api/agent/v1/skills/packages", nil)
	(&App{logger: slog.Default()}).writeAgentSkillPackageRuntimeError(c, conflict)

	if resp.Code != http.StatusConflict {
		t.Fatalf("status=%d body=%s", resp.Code, resp.Body.String())
	}
	assertAgentAPIError(t, resp, api.AgentApiErrorCodeSkillSetConflict)
	var env api.AgentApiErrorEnvelope
	if err := json.Unmarshal(resp.Body.Bytes(), &env); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(env.Error.Message, "teamhub-files") || !strings.Contains(env.Error.Message, "simplexai_teamhub_files") {
		t.Fatalf("message=%q", env.Error.Message)
	}
	if env.Error.Issues == nil || len(*env.Error.Issues) != 1 {
		t.Fatalf("issues=%+v", env.Error.Issues)
	}
	issue := (*env.Error.Issues)[0]
	if issue.Path != "teamhub-files" || issue.Code != "default_name_conflict" || !strings.Contains(issue.Message, "simplexai_teamhub_files") {
		t.Fatalf("issue=%+v", issue)
	}
}
