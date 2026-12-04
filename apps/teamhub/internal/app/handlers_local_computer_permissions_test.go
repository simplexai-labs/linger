package app

import (
	"testing"

	"github.com/simplexai-labs/linger/apps/teamhub/internal/roomagent"
	api "github.com/simplexai-labs/linger/contracts-go/teamhubagentapi"
	httpapi "github.com/simplexai-labs/linger/contracts-go/teamhubpublic"
)

// The owner's card may raise a prompt or open a pane only for a named
// permission; a relaunch names none.
func TestLocalComputerPermissionActionNeedsItsPermission(t *testing.T) {
	t.Parallel()
	screen := httpapi.ComputerPermissionId("screen_recording")
	camera := httpapi.ComputerPermissionId("camera")
	for _, test := range []struct {
		request httpapi.ComputerPermissionAction
		ok      bool
	}{
		{httpapi.ComputerPermissionAction{Action: "prompt", Subject: "linger", Permission: &screen}, true},
		{httpapi.ComputerPermissionAction{Action: "open_settings", Subject: "computer_use", Permission: &screen}, true},
		{httpapi.ComputerPermissionAction{Action: "relaunch", Subject: "linger"}, true},
		{httpapi.ComputerPermissionAction{Action: "prompt", Subject: "linger"}, false},
		{httpapi.ComputerPermissionAction{Action: "prompt", Subject: "linger", Permission: &camera}, false},
		{httpapi.ComputerPermissionAction{Action: "relaunch", Subject: "linger", Permission: &screen}, false},
		{httpapi.ComputerPermissionAction{Action: "status", Subject: "linger"}, false},
		{httpapi.ComputerPermissionAction{Action: "prompt", Subject: "cua", Permission: &screen}, false},
	} {
		command, ok := localComputerPermissionAction(test.request)
		if ok != test.ok || ok && command.Action != roomagent.LocalComputerPermissionAction(test.request.Action) {
			t.Fatalf("%+v: command=%+v ok=%v", test.request, command, ok)
		}
	}
}

func TestComputerPermissionDecisionValidatesTheAgentRequest(t *testing.T) {
	t.Parallel()
	reason := " Take a screenshot "
	blank := "  "
	decision, ok := computerPermissionDecision("computer-1", api.RequestAgentComputerPermissionsJSONRequestBody{
		Subject: "linger", Permissions: []api.ComputerPermissionId{"screen_recording", "accessibility"}, Reason: &reason,
	})
	if !ok || decision.Reason != "Take a screenshot" || len(decision.Permissions) != 2 || decision.ComputerID != "computer-1" {
		t.Fatalf("decision=%+v ok=%v", decision, ok)
	}
	for _, request := range []api.RequestAgentComputerPermissionsJSONRequestBody{
		{Subject: "linger"},
		{Subject: "linger", Permissions: []api.ComputerPermissionId{"camera"}},
		{Subject: "linger", Permissions: []api.ComputerPermissionId{"accessibility", "accessibility"}},
		{Subject: "cua", Permissions: []api.ComputerPermissionId{"accessibility"}},
		{Subject: "linger", Permissions: []api.ComputerPermissionId{"accessibility"}, Reason: &blank},
	} {
		if _, ok := computerPermissionDecision("computer-1", request); ok {
			t.Fatalf("accepted %+v", request)
		}
	}
}

func TestComputerPermissionSubjectDiagnosticsDescribeAppBundlesAndScopes(t *testing.T) {
	t.Parallel()
	status := roomagent.LocalComputerPermissionStatus{
		Platform: "darwin",
		Host:     "desktop",
		Subjects: []roomagent.LocalComputerPermissionSubject{
			{
				Subject: "linger",
				Permissions: []roomagent.LocalComputerPermissionEntry{
					{ID: "screen_recording", State: "denied", Prompt: "settings_only", RelaunchRequired: true},
					{ID: "accessibility", State: "denied", Prompt: "settings_only", RelaunchRequired: false},
				},
			},
			{
				Subject: "computer_use",
				Permissions: []roomagent.LocalComputerPermissionEntry{
					{ID: "screen_recording", State: "not_determined", Prompt: "available", RelaunchRequired: false},
					{ID: "accessibility", State: "granted", Prompt: "available", RelaunchRequired: false},
				},
			},
		},
	}
	diagnostics := computerPermissionSubjectDiagnostics(status)
	if len(diagnostics) != 2 {
		t.Fatalf("diagnostics=%+v", diagnostics)
	}
	linger := diagnostics[0]
	if linger.Subject != api.ComputerPermissionSubjectLinger || linger.AppName != "Linger.app" ||
		linger.BundleRole != api.ComputerPermissionBundleRoleDesktopHost ||
		linger.RequestForFlag != api.ComputerPermissionRequestForShell ||
		!linger.RelaunchRequired || len(linger.MissingPermissions) != 2 ||
		linger.RemediationCommand == nil || *linger.RemediationCommand != "teamhub computer permissions request --for shell --permissions screen_recording,accessibility" {
		t.Fatalf("linger diagnostic=%+v", linger)
	}
	if len(linger.RequiredFor) != 1 || linger.RequiredFor[0] != api.ComputerPermissionUseHostShellActions {
		t.Fatalf("linger required_for=%+v", linger.RequiredFor)
	}
	cua := diagnostics[1]
	if cua.Subject != api.ComputerPermissionSubjectComputerUse || cua.AppName != "CuaDriver.app" ||
		cua.BundleRole != api.ComputerPermissionBundleRoleComputerUseHelper ||
		cua.RequestForFlag != api.ComputerPermissionRequestForComputerUse ||
		cua.RelaunchRequired || len(cua.MissingPermissions) != 1 || cua.MissingPermissions[0] != api.ComputerPermissionIdScreenRecording ||
		cua.RemediationCommand == nil || *cua.RemediationCommand != "teamhub computer permissions request --for computer-use --permissions screen_recording" {
		t.Fatalf("cua diagnostic=%+v", cua)
	}
	if len(cua.RequiredFor) != 1 || cua.RequiredFor[0] != api.ComputerPermissionUseDesktopAutomation {
		t.Fatalf("cua required_for=%+v", cua.RequiredFor)
	}

	embedded := roomagent.LocalComputerPermissionStatus{
		Platform: "darwin",
		Host:     "desktop",
		Subjects: []roomagent.LocalComputerPermissionSubject{
			{
				Subject: "linger",
				Permissions: []roomagent.LocalComputerPermissionEntry{
					{ID: "screen_recording", State: "granted", Prompt: "available"},
					{ID: "accessibility", State: "granted", Prompt: "available"},
				},
			},
		},
	}
	embeddedDiag := computerPermissionSubjectDiagnostics(embedded)
	if len(embeddedDiag) != 1 || len(embeddedDiag[0].RequiredFor) != 2 || embeddedDiag[0].RemediationCommand != nil {
		t.Fatalf("embedded diagnostic=%+v", embeddedDiag)
	}

	nonMac := computerPermissionSubjectDiagnostics(roomagent.LocalComputerPermissionStatus{Platform: "linux", Host: "standalone"})
	if nonMac == nil || len(nonMac) != 0 {
		t.Fatalf("non-mac diagnostics=%#v", nonMac)
	}
}
