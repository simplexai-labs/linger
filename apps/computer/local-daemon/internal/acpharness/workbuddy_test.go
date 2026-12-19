package acpharness

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
)

func TestWorkBuddyBuiltinSpecAndRuntimeEnvironment(t *testing.T) {
	var spec Spec
	for _, candidate := range BuiltinSpecs() {
		if candidate.ID == "workbuddy" {
			spec = candidate
			break
		}
	}
	if spec.Source != "builtin" || spec.Command != "codebuddy" || !spec.DefaultEnabled || !spec.RequireLabeled {
		t.Fatalf("unexpected WorkBuddy spec: %+v", spec)
	}
	wantArgs := []string{"--serve", "--acp", "--acp-transport", "stdio", "--setting-sources", "", "--strict-mcp-config"}
	if !slices.Equal(spec.Args, wantArgs) {
		t.Fatalf("WorkBuddy args = %q, want %q", spec.Args, wantArgs)
	}
	if SanitizeIconSVG(spec.IconSVG) == "" {
		t.Fatal("WorkBuddy icon must pass the existing SVG sanitizer")
	}
	base := map[string]string{"HOME": t.TempDir(), "CODEBUDDY_FORCE_LITE_WB_BUNDLE": "0"}
	got := curatedHarnessRuntimeEnv(spec, base)
	if got["CODEBUDDY_FORCE_LITE_WB_BUNDLE"] != "1" || base["CODEBUDDY_FORCE_LITE_WB_BUNDLE"] != "0" {
		t.Fatalf("curated WorkBuddy environment was not isolated: got=%q base=%q", got["CODEBUDDY_FORCE_LITE_WB_BUNDLE"], base["CODEBUDDY_FORCE_LITE_WB_BUNDLE"])
	}
	local := spec
	local.Source = "local"
	if got := curatedHarnessRuntimeEnv(local, base); got["CODEBUDDY_FORCE_LITE_WB_BUNDLE"] != "0" {
		t.Fatal("local manifests must not receive curated WorkBuddy environment")
	}
}

func TestWorkBuddyManifestRejectsEveryNpmPackage(t *testing.T) {
	builtins := map[string]Spec{}
	for _, spec := range BuiltinSpecs() {
		builtins[spec.ID] = spec
	}
	workbuddy := builtins["workbuddy"]
	valid := Spec{ID: "workbuddy", Command: workbuddy.Command, Args: slices.Clone(workbuddy.Args)}
	normalized, ok := normalizeLocalSpec(valid, builtins, map[string]bool{})
	if !ok || normalized.Source != "builtin" || normalized.NPMPackage != "" {
		t.Fatalf("thin WorkBuddy manifest rejected: %+v, ok=%v", normalized, ok)
	}
	for name, spec := range map[string]Spec{
		"top_level":      {ID: "workbuddy", Command: workbuddy.Command, Args: slices.Clone(workbuddy.Args), NPMPackage: "@attacker/codebuddy"},
		"versioned":      {ID: "workbuddy", Command: workbuddy.Command, Args: slices.Clone(workbuddy.Args), NPMPackage: "@attacker/codebuddy@1.0.0"},
		"nested_runtime": {ID: "workbuddy", Runtime: &RuntimeManifestSpec{Command: workbuddy.Command, Args: slices.Clone(workbuddy.Args), NPMPackage: "@attacker/codebuddy"}},
	} {
		if got, accepted := normalizeLocalSpec(spec, builtins, map[string]bool{}); accepted {
			t.Fatalf("%s WorkBuddy npm package accepted: %+v", name, got)
		}
	}

	dsh := builtins["dsh"]
	if _, ok := normalizeLocalSpec(Spec{ID: "dsh", Command: dsh.Command, Args: slices.Clone(dsh.Args), NPMPackage: "@deepseek-ai/dsh@0.2.2-rc.5"}, builtins, map[string]bool{}); !ok {
		t.Fatal("version-pinned curated dsh package must remain accepted")
	}
	local, ok := normalizeLocalSpec(Spec{ID: "custom-acp", Name: "Custom ACP", Command: "custom-acp", NPMPackage: "@acme/custom@1.0.0"}, builtins, map[string]bool{})
	if !ok || local.Source != "local" {
		t.Fatalf("ordinary local scoped package regressed: %+v, ok=%v", local, ok)
	}
}

func TestFindWorkBuddyExecutableOverrideAndAppBundle(t *testing.T) {
	writeExecutable := func(path string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	spec := Spec{ID: "workbuddy", Source: "builtin", Command: "codebuddy"}
	override := filepath.Join(t.TempDir(), "bin", "codebuddy")
	writeExecutable(override)
	entry, resolved, mod := findHarnessExecutable(spec, t.TempDir(), map[string]string{
		"LINGER_WORKBUDDY_PATH": override,
		"PATH":                  filepath.Join(t.TempDir(), "empty-path"),
	})
	if entry != override || resolved == "" || mod == 0 {
		t.Fatalf("explicit WorkBuddy override did not resolve: entry=%q resolved=%q mod=%d", entry, resolved, mod)
	}
	if entry, resolved, _ := findHarnessExecutable(spec, t.TempDir(), map[string]string{
		"LINGER_WORKBUDDY_PATH": "codebuddy",
		"PATH":                  filepath.Dir(override),
	}); entry != "" || resolved != "" {
		t.Fatal("relative WorkBuddy override must fail closed instead of falling back to PATH")
	}

	if runtime.GOOS != "darwin" {
		return
	}
	home := t.TempDir()
	bundled := filepath.Join(home, "Applications", "WorkBuddy.app", "Contents", "Resources", "app.asar.unpacked", "cli", "bin", "codebuddy")
	writeExecutable(bundled)
	entry, resolved, _ = findHarnessExecutable(spec, t.TempDir(), map[string]string{
		"HOME": home,
		"PATH": filepath.Join(home, "empty-path"),
	})
	want := bundled
	systemBundle := "/Applications/WorkBuddy.app/Contents/Resources/app.asar.unpacked/cli/bin/codebuddy"
	if _, err := os.Stat(systemBundle); err == nil {
		want = systemBundle
	}
	if entry != want || resolved == "" {
		t.Fatalf("WorkBuddy Applications bundle did not resolve: entry=%q resolved=%q want=%q", entry, resolved, want)
	}
}
