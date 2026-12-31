package app

import (
	"bufio"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	httpapi "github.com/simplexai-labs/linger/contracts-go/teamhubpublic"

	"github.com/simplexai-labs/linger/apps/teamhub/internal/mobilegateway"
	privhelperipc "github.com/simplexai-labs/linger/apps/teamhub/internal/privhelper/ipc"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/store"
)

func newMockPrivilegedHelperClient(t *testing.T, handler func(req privhelperipc.ControlRequest) privhelperipc.ControlResponse) *privhelperipc.Client {
	t.Helper()
	return privhelperipc.NewClientWithDialer("mem://helper", func(context.Context, string) (net.Conn, error) {
		clientConn, serverConn := net.Pipe()
		go func() {
			defer serverConn.Close()
			line, err := bufio.NewReader(serverConn).ReadBytes('\n')
			if err != nil {
				return
			}
			var req privhelperipc.ControlRequest
			if err := json.Unmarshal(line, &req); err != nil {
				return
			}
			resp := handler(req)
			raw, _ := json.Marshal(resp)
			raw = append(raw, '\n')
			_, _ = serverConn.Write(raw)
		}()
		return clientConn, nil
	})
}

func TestPrivilegedBoundaryConflictAttachesStructuredHelperDetails(t *testing.T) {
	action := "authorize_phone"
	helperClient := newMockPrivilegedHelperClient(t, func(req privhelperipc.ControlRequest) privhelperipc.ControlResponse {
		if req.Op != "status" || req.ComputerID != "comp_mac1" || req.PhoneID != "phone_1" {
			t.Errorf("unexpected IPC status request: %+v", req)
		}
		return privhelperipc.ControlResponse{
			OK: true,
			Status: &privhelperipc.HelperStatus{
				ComputerID:             "comp_mac1",
				Platform:               "darwin",
				Mode:                   "macos_screensharing_bridge",
				State:                  "needs_phone_auth",
				VerifierMode:           "developer_id",
				HelperVersion:          "1.0.0",
				ProtocolVersion:        1,
				ProtocolCompatible:     true,
				EnabledByUser:          true,
				AuthorizedPhoneCount:   0,
				CurrentPhoneAuthorized: false,
				Capabilities: privhelperipc.Capabilities{
					LockScreen:          true,
					SecurityAgent:       true,
					ScreenSharingBridge: true,
				},
				ActionRequired: &action,
			},
		}
	})

	a := &App{privilegedHelper: helperClient}
	for _, code := range []string{"DESKTOP_LOCKED", "SYSTEM_PROMPT_BLOCKED", "ELEVATED_WINDOW_BLOCKED"} {
		t.Run(code, func(t *testing.T) {
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Set("request_id", "req_test")
			c.Request = httptest.NewRequest(http.MethodPost, "/v0/rooms/room_1/browser-takeover/tk_1", nil)

			a.writeTakeoverBridgeErrorWithHelper(c, http.StatusConflict, takeoverBridgeError{Code: code}, "BROWSER_TAKEOVER_CONFLICT", "conflict", "comp_mac1", "phone_1")
			if w.Code != http.StatusConflict {
				t.Fatalf("status=%d want 409", w.Code)
			}
			var body httpapi.ErrorResponse
			if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
				t.Fatalf("unmarshal error response: %v", err)
			}
			if body.Error.Code != code {
				t.Fatalf("code=%q want %q", body.Error.Code, code)
			}
			if body.Error.Details == nil {
				t.Fatal("expected structured details on privileged boundary 409")
			}
			got := map[string]string{}
			for _, d := range *body.Error.Details {
				got[d.Field] = d.Reason
			}
			want := map[string]string{
				"computer_id":                    "comp_mac1",
				"helper_installed":               "true",
				"helper_state":                   "needs_phone_auth",
				"phone_authorized":               "false",
				"platform":                       "darwin",
				"mode":                           "macos_screensharing_bridge",
				"supports_sas":                   "false",
				"supports_screen_sharing_bridge": "true",
				"action_required":                "authorize_phone",
			}
			for k, v := range want {
				if got[k] != v {
					t.Errorf("detail[%q] = %q, want %q", k, got[k], v)
				}
			}
		})
	}
}

func TestPrivilegedBoundaryConflictGracefulWhenNotInstalled(t *testing.T) {
	a := &App{
		privilegedHelper: privhelperipc.NewClientWithDialer("/missing", func(context.Context, string) (net.Conn, error) {
			return nil, privhelperipc.ErrHelperNotInstalled
		}),
	}
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Set("request_id", "req_test")
	c.Request = httptest.NewRequest(http.MethodGet, "/v0/rooms/room_1/live-viewport/vp_1/frame", nil)

	a.writeTakeoverBridgeErrorWithHelper(c, http.StatusConflict, takeoverBridgeError{Code: "DESKTOP_LOCKED"}, "LIVE_VIEWPORT_FRAME_UNAVAILABLE", "unavailable", "comp_1", "phone_1")
	var body httpapi.ErrorResponse
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, d := range *body.Error.Details {
		got[d.Field] = d.Reason
	}
	if got["helper_installed"] != "false" || got["helper_state"] != "not_installed" || got["action_required"] != "install" {
		t.Fatalf("unexpected not_installed details: %+v", got)
	}
}

func TestPrivilegedHelperDesktopOnlyEndpointsRejectPhones(t *testing.T) {
	a := &App{}

	for _, tc := range []struct {
		name    string
		method  string
		path    string
		body    string
		handler gin.HandlerFunc
	}{
		{
			name:    "PUT enabled",
			method:  http.MethodPut,
			path:    "/v0/tenants/t1/local-computers/c1/privileged-helper/enabled",
			body:    `{"enabled":true}`,
			handler: a.setLocalComputerPrivilegedHelperEnabled,
		},
		{
			name:    "GET audit-log",
			method:  http.MethodGet,
			path:    "/v0/tenants/t1/local-computers/c1/privileged-helper/audit-log",
			handler: a.getLocalComputerPrivilegedHelperAuditLog,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Set("request_id", "req_phone")
			c.Set(principalKey, principal{Session: store.GetActiveSessionRow{HumanTenantID: "t1", HumanActorID: "actor_1"}})
			ctx := mobilegateway.WithPhoneID(mobilegateway.WithPhoneSession(t.Context(), []byte("digest")), "phone_1")
			c.Request = httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body)).WithContext(ctx)
			tc.handler(c)
			if w.Code != http.StatusForbidden {
				t.Fatalf("status=%d want 403, body=%s", w.Code, w.Body.String())
			}
		})
	}
}

func TestPrivilegedHelperStatusModelStripsAuthorizedPhonesForMobile(t *testing.T) {
	st := privhelperipc.HelperStatus{
		ComputerID:           "comp_1",
		Platform:             "darwin",
		Mode:                 "macos_screensharing_bridge",
		State:                "ready",
		VerifierMode:         "developer_id",
		HelperVersion:        "1.0.0",
		ProtocolVersion:      1,
		ProtocolCompatible:   true,
		EnabledByUser:        true,
		AuthorizedPhoneCount: 1,
		AuthorizedPhones: []privhelperipc.AuthorizedPhone{
			{PhoneID: "phone_1", PhoneName: "iPhone", PubkeyFingerprint: "aabbccdd"},
		},
	}
	mobileView := privilegedHelperStatusModel(st, true)
	if mobileView.AuthorizedPhones != nil {
		t.Fatal("expected authorized_phones omitted for mobile caller")
	}
	desktopView := privilegedHelperStatusModel(st, false)
	if desktopView.AuthorizedPhones == nil || len(*desktopView.AuthorizedPhones) != 1 {
		t.Fatal("expected authorized_phones present for desktop owner")
	}
}
