package runtimesetup

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	wire "github.com/simplexai-labs/linger/contracts-go/runnergateway"
)

func TestLogoutRejectsUnsupportedOrBusySetup(t *testing.T) {
	m := New(Options{})
	for _, req := range []ActRequest{{Runtime: "codex", Action: "logout"}, {Runtime: "claude", Action: "logout", Code: "code"}, {Runtime: "antigravity", Action: "logout", Method: "browser"}} {
		if _, err := m.Act(t.Context(), req); err == nil || err.(*SetupError).Code != "RUNTIME_SETUP_INVALID" {
			t.Fatalf("unexpected error %v", err)
		}
	}
	for _, phase := range []string{"installing", "awaiting_oauth", "completing"} {
		m.jobs["claude"] = &runtimeJob{status: wire.RuntimeSetupStatus{Phase: phase}}
		if _, err := m.Act(t.Context(), ActRequest{Runtime: "claude", Action: "logout"}); err == nil || err.(*SetupError).Code != "RUNTIME_SETUP_BUSY" {
			t.Fatalf("unexpected error %v", err)
		}
	}
}

func TestLogoutRunsProviderCommandAndChecksAuthentication(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX executable fixture")
	}
	for _, tc := range []struct{ kind, args, status, phase string }{
		{"claude", "auth logout", "authentication_required", "installed"},
		{"antigravity", "logout", "authentication_required", "installed"},
		{"claude", "auth logout", "ready", "ready"},
		{"antigravity", "logout", "error", ""},
	} {
		t.Run(tc.kind+"_"+tc.status, func(t *testing.T) {
			home := t.TempDir()
			bin := filepath.Join(home, "cli")
			if err := os.WriteFile(bin, []byte("#!/bin/sh\necho \"$*\" > args\necho private-output\n"), 0700); err != nil {
				t.Fatal(err)
			}
			status := "ready"
			m := New(Options{
				ResolveEnvironment: func() map[string]string { return map[string]string{"HOME": home} },
				CurrentExecutable:  func(string) string { return bin },
				CurrentStatus:      func(string) string { return status },
				RefreshDiagnostics: func(context.Context) { status = tc.status },
			})
			m.jobs[tc.kind] = &runtimeJob{status: wire.RuntimeSetupStatus{Phase: "ready"}}
			got, err := m.Act(t.Context(), ActRequest{Runtime: tc.kind, Action: "logout"})
			args, readErr := os.ReadFile(filepath.Join(home, "args"))
			if readErr != nil || string(args) != tc.args+"\n" || got.Phase != tc.phase || (err != nil) != (tc.phase == "") || m.jobs[tc.kind] != nil {
				t.Fatalf("args=%q read=%v phase=%s err=%v", args, readErr, got.Phase, err)
			}
		})
	}
}
