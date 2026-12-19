package roomagent

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/simplexai-labs/linger/contracts-go/nodeservicesinternal"
)

type acpHarnessRoundTripFunc func(*http.Request) (*http.Response, error)

func (f acpHarnessRoundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) {
	return f(request)
}

func TestConfigureAcpHarnessUsesWorkBuddyInteractiveTimeout(t *testing.T) {
	for _, tc := range []struct {
		harnessID string
		minimum   time.Duration
		maximum   time.Duration
	}{
		{harnessID: "workbuddy", minimum: 175 * time.Second, maximum: 185 * time.Second},
		{harnessID: "dsh", minimum: 45 * time.Second, maximum: 50 * time.Second},
	} {
		t.Run(tc.harnessID, func(t *testing.T) {
			transport := acpHarnessRoundTripFunc(func(request *http.Request) (*http.Response, error) {
				wantPath := "/v1/tenants/tenant_1/owners/actor_owner/local-computers/computer_1/acp-harnesses/" + tc.harnessID
				if request.URL.Path != wantPath {
					t.Fatalf("request path = %q, want %q", request.URL.Path, wantPath)
				}
				deadline, ok := request.Context().Deadline()
				if !ok {
					t.Fatal("ACP harness request has no deadline")
				}
				remaining := time.Until(deadline)
				if remaining < tc.minimum || remaining > tc.maximum {
					t.Fatalf("ACP harness deadline = %v, want [%v, %v]", remaining, tc.minimum, tc.maximum)
				}
				body := fmt.Sprintf(`{"id":%q,"name":%q,"source":"builtin","enabled":true,"installed":true,"status":"ready","allowed_env":[],"configured_env_keys":[],"models":[]}`, tc.harnessID, tc.harnessID)
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(body)),
					Request:    request,
				}, nil
			})
			gateway, err := NewHTTPGateway("http://agent-management.test", "service-secret", &http.Client{Transport: transport})
			if err != nil {
				t.Fatal(err)
			}
			result, err := gateway.ConfigureLocalComputerAcpHarness(context.Background(), ModelSourceTarget{
				TenantID: "tenant_1", OwnerActorID: "actor_owner", ComputerID: "computer_1",
			}, tc.harnessID, nodeservicesinternal.AcpHarnessConfigureRequest{})
			if err != nil || result.Id != tc.harnessID {
				t.Fatalf("result=%+v err=%v", result, err)
			}
		})
	}
}
