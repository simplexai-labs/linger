package native

import (
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestStepcodeInvocationUsesPackagedSDKHost(t *testing.T) {
	program := filepath.Join(t.TempDir(), "Program Files", "StepCode", "StepCode.exe")
	inv := StepcodeInvocation(program, map[string]string{"ELECTRON_RUN_AS_NODE": "0", "STEP_PERMISSION_PRESET": "full-access"})
	wantBundle := filepath.Join(filepath.Dir(program), "resources", "server", "node_modules", "@step-harness", "web", "dist", "bundle", "step.js")
	if inv.Program != program || !reflect.DeepEqual(inv.Leading, []string{wantBundle}) {
		t.Fatalf("invocation = %#v", inv)
	}
	if !filepath.IsAbs(inv.Leading[0]) {
		t.Fatalf("bundle path is not absolute: %q", inv.Leading[0])
	}
	stepcodeAssertEnv(t, stepcodeEnvironmentMap(inv), map[string]string{
		"STEP_PERMISSION_PRESET": "full-access",
	})
	foundNodeMode := false
	for _, entry := range inv.Env {
		foundNodeMode = foundNodeMode || entry == "ELECTRON_RUN_AS_NODE=1"
	}
	if !foundNodeMode {
		t.Fatalf("ELECTRON_RUN_AS_NODE missing: %v", inv.Env)
	}
}

func TestStepcodeInvocationWithExplicitBundle(t *testing.T) {
	program := filepath.Join(t.TempDir(), "StepCode", "StepCode.exe")
	bundle := filepath.Join(t.TempDir(), "bundle", "step.js")
	inv := StepcodeInvocationWithBundle(program, bundle, nil)
	if !reflect.DeepEqual(inv.Leading, []string{bundle}) {
		t.Fatalf("leading = %v", inv.Leading)
	}
	if len(inv.Env) != 1 || inv.Env[0] != "ELECTRON_RUN_AS_NODE=1" {
		t.Fatalf("environment = %v", inv.Env)
	}
}

func TestStepcodeStartArgsForceConfirmAndPrivateSession(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "workspace")
	sessionDir := filepath.Join(t.TempDir(), "private", "sessions")
	args, err := StepcodeStartArgs(dir, sessionDir, "019a5f7e-7aa0-7a52-8f29-000000000001", "step/step-5-preview", "high")
	if err != nil {
		t.Fatal(err)
	}
	for flag, value := range map[string]string{
		"--sdk-stdio": "", "--cwd": dir, "--session-dir": sessionDir,
		"--session": "019a5f7e-7aa0-7a52-8f29-000000000001", "--model": "step/step-5-preview",
		"--thinking":      "high",
		"--approval-mode": "confirm", "--non-interactive-approval": "deny", "--non-interactive-denial": "terminate",
	} {
		if value == "" {
			found := false
			for _, arg := range args {
				found = found || arg == flag
			}
			if !found {
				t.Fatalf("missing flag %s in %v", flag, args)
			}
			continue
		}
		if !stepcodeContainsArg(args, flag, value) {
			t.Fatalf("missing %s %s in %v", flag, value, args)
		}
	}
}

func TestStepcodeStartArgsOmitsCatalogDefaultModel(t *testing.T) {
	args, err := StepcodeStartArgs(filepath.Join(t.TempDir(), "workspace"), filepath.Join(t.TempDir(), "private"), "", "stepcode-default", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, arg := range args {
		if arg == "--model" || arg == "stepcode-default" {
			t.Fatalf("catalog default leaked into Stepcode argv: %v", args)
		}
	}
}

func TestStepcodeStartArgsRejectUnsafeSelectors(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "workspace")
	sessionDir := filepath.Join(t.TempDir(), "private")
	for _, test := range []struct {
		dir, session, resume, model, effort string
	}{
		{dir: "relative", session: sessionDir},
		{dir: dir, session: "relative"},
		{dir: dir, session: sessionDir, resume: "../session"},
		{dir: dir, session: sessionDir, model: "model with spaces"},
		{dir: dir, session: sessionDir, effort: "high;rm"},
	} {
		if _, err := StepcodeStartArgs(test.dir, test.session, test.resume, test.model, test.effort); err == nil {
			t.Fatalf("unsafe selectors accepted: %+v", test)
		}
	}
}

func TestStepcodeStartArgsRejectsCustomLaunchArguments(t *testing.T) {
	args, err := StepcodeStartArgs(filepath.Join(t.TempDir(), "workspace"), filepath.Join(t.TempDir(), "private"), "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, arg := range args {
		if strings.Contains(arg, "full-access") || strings.Contains(arg, "bypassPermissions") || arg == "allow" {
			t.Fatalf("unsafe launch argument: %v", args)
		}
	}
}
