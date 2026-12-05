package native

import (
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

func TestDSHInvocationDefaultsToACP(t *testing.T) {
	inv := DSHInvocation("dsh", map[string]string{})
	if inv.Program != "dsh" || !reflect.DeepEqual(inv.Leading, []string{"--profile", "acp"}) {
		t.Fatalf("invocation = %#v", inv)
	}
}

func TestDSHInvocationUsesProfileAndPatch(t *testing.T) {
	inv := DSHInvocation("dsh", map[string]string{
		"DSH_PROFILE":    "linger-acp",
		"DSH_PATCH_PATH": `C:\linger\bifrost.yml`,
		"DSH_HOME":       `C:\linger\dsh-home`,
	})
	want := []string{"--patch", `C:\linger\bifrost.yml`, "--profile", "linger-acp"}
	if !reflect.DeepEqual(inv.Leading, want) {
		t.Fatalf("leading = %v, want %v", inv.Leading, want)
	}
	if !strings.Contains(strings.Join(inv.Env, "\n"), "DSH_HOME=C:\\linger\\dsh-home") {
		t.Fatalf("environment missing DSH_HOME: %v", inv.Env)
	}
}

func TestDSHHeadlessInvocationSelectsHeadlessProfile(t *testing.T) {
	inv := DSHHeadlessInvocation("dsh", map[string]string{"DSH_PROFILE": "acp"})
	if !reflect.DeepEqual(inv.Leading, []string{"--profile", "headless"}) {
		t.Fatalf("leading = %v", inv.Leading)
	}
}

func TestDSHInvocationDoesNotMutateEnvironment(t *testing.T) {
	env := map[string]string{"DSH_PROFILE": "acp"}
	before := renderEnvironment(env)
	_ = DSHInvocation("dsh", env)
	if after := renderEnvironment(env); !reflect.DeepEqual(after, before) {
		t.Fatalf("environment mutated: before=%v after=%v", before, after)
	}
}

func TestDSHWindowsExecutableResolution(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows launcher layout")
	}
	root := t.TempDir()
	executable := root + `\DeepSeek Harness.exe`
	archive := root + `\resources\app.asar`
	if err := os.MkdirAll(filepath.Dir(archive), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(archive, []byte("fixture\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(executable, []byte("fixture\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cli := root + `\resources\app.asar\dsh\node_modules\@deepseek-ai\dsh-desktop-host\lib\cli.js`
	cmd := root + `\resources\runtime\cli\bin\dsh.cmd`
	gotExecutable, gotCLI, ok := dshWindowsExecutable(cmd)
	if !ok || !strings.EqualFold(gotExecutable, executable) || !strings.EqualFold(gotCLI, cli) {
		t.Fatalf("resolved = %q, %q, %v", gotExecutable, gotCLI, ok)
	}
	inv := DSHInvocation(cmd, map[string]string{"DSH_PROFILE": "acp"})
	if !strings.EqualFold(inv.Program, executable) || len(inv.Leading) < 2 || inv.Leading[0] != "--expose-internals" || !strings.EqualFold(inv.Leading[1], cli) {
		t.Fatalf("invocation = %#v", inv)
	}
	foundNodeMode := false
	for _, entry := range inv.Env {
		if entry == "ELECTRON_RUN_AS_NODE=1" {
			foundNodeMode = true
		}
	}
	if !foundNodeMode {
		t.Fatalf("ELECTRON_RUN_AS_NODE missing: %v", inv.Env)
	}
}

func TestDSHWindowsInvocationUsesMitigationLauncher(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows launcher layout")
	}
	root := t.TempDir()
	executable := root + `\DeepSeek Harness.exe`
	archive := root + `\resources\app.asar`
	if err := os.MkdirAll(filepath.Dir(archive), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(archive, []byte("fixture\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(executable, []byte("fixture\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := root + `\resources\runtime\cli\bin\dsh.cmd`
	launcher := root + `\cli\computer-tools\bin\linger-dsh-launcher.exe`
	inv := DSHInvocation(cmd, map[string]string{
		"DSH_PROFILE":       "acp",
		"DSH_LAUNCHER_PATH": launcher,
	})
	if inv.Program != launcher {
		t.Fatalf("program = %q, want %q", inv.Program, launcher)
	}
	if len(inv.Leading) < 3 || inv.Leading[0] != executable || inv.Leading[1] != "--expose-internals" {
		t.Fatalf("leading = %v", inv.Leading)
	}
	if inv.Leading[len(inv.Leading)-2] != "--profile" || inv.Leading[len(inv.Leading)-1] != "acp" {
		t.Fatalf("profile flags were not preserved: %v", inv.Leading)
	}
}

func TestPrepareDSHInvocationForCallPreservesLauncherCarrier(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows launcher layout")
	}
	root := t.TempDir()
	executable := root + `\DeepSeek Harness.exe`
	archive := root + `\resources\app.asar`
	if err := os.MkdirAll(filepath.Dir(archive), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(archive, []byte("fixture\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(executable, []byte("fixture\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := root + `\resources\runtime\cli\bin\dsh.cmd`
	launcher := root + `\cli\computer-tools\bin\linger-dsh-launcher.exe`
	env := map[string]string{
		"DSH_PROFILE":       "acp",
		"DSH_LAUNCHER_PATH": launcher,
		"FIXTURE_ENV":       "preserved",
	}
	initial := DSHInvocation(cmd, env)
	prepared, release, err := PrepareDSHInvocationForCall(initial, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if prepared.Program != launcher || len(prepared.Leading) < 3 ||
		prepared.Leading[0] != executable || prepared.Leading[1] != "--expose-internals" {
		t.Fatalf("carrier was lost: %#v", prepared)
	}
	if prepared.Leading[len(prepared.Leading)-2] != "--profile" || prepared.Leading[len(prepared.Leading)-1] != "acp" {
		t.Fatalf("profile was lost: %v", prepared.Leading)
	}
	got := invocationEnvironment(prepared)
	if got["FIXTURE_ENV"] != "preserved" || got["ELECTRON_RUN_AS_NODE"] != "1" {
		t.Fatalf("injected environment was lost: %#v", got)
	}
	if initial.Leading[0] != executable || invocationEnvironment(initial)["FIXTURE_ENV"] != "preserved" {
		t.Fatalf("source invocation was mutated: %#v", initial)
	}
}

func TestPrependDSHPatchPreservesLauncherCarrier(t *testing.T) {
	inv := NewInvocation("launcher.exe", []string{
		`C:\runtime\DeepSeek Harness.exe`, "--expose-internals", `C:\runtime\cli.js`,
		"--patch", `C:\runtime\provider.yml`, "--profile", "headless",
	})
	got := PrependDSHPatch(inv, `C:\runtime\model.yml`)
	want := []string{
		`C:\runtime\DeepSeek Harness.exe`, "--expose-internals", `C:\runtime\cli.js`,
		"--patch", `C:\runtime\model.yml`, "--patch", `C:\runtime\provider.yml`, "--profile", "headless",
	}
	if !reflect.DeepEqual(got.Leading, want) {
		t.Fatalf("leading = %q, want %q", got.Leading, want)
	}
	if inv.Leading[3] != "--patch" || inv.Leading[4] != `C:\runtime\provider.yml` {
		t.Fatalf("source invocation was mutated: %q", inv.Leading)
	}
}

func TestPrependDSHPatchWithoutLauncher(t *testing.T) {
	inv := NewInvocation("dsh", []string{"--patch", "provider.yml", "--profile", "headless"})
	got := PrependDSHPatch(inv, "model.yml")
	want := []string{"--patch", "model.yml", "--patch", "provider.yml", "--profile", "headless"}
	if !reflect.DeepEqual(got.Leading, want) {
		t.Fatalf("leading = %q, want %q", got.Leading, want)
	}
}

func TestDSHLauncherPathUsesDaemonBundleLayout(t *testing.T) {
	root := t.TempDir()
	daemon := filepath.Join(root, "daemon", "linger-computer-daemon.exe")
	want := filepath.Join(root, "cli", "computer-tools", "bin", "linger-dsh-launcher.exe")
	if got := DSHLauncherPath(daemon); got != want {
		t.Fatalf("DSHLauncherPath(%q) = %q, want %q", daemon, got, want)
	}
	if got := DSHLauncherPath(""); got != "" {
		t.Fatalf("empty daemon path = %q", got)
	}
}

func TestDSHWindowsInvocationDoesNotWrapNonElectronProgram(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows launcher layout")
	}
	inv := DSHInvocation(`C:\runtime\dsh.exe`, map[string]string{
		"DSH_LAUNCHER_PATH": `C:\runtime\linger-dsh-launcher.exe`,
	})
	if inv.Program != `C:\runtime\dsh.exe` {
		t.Fatalf("program = %q", inv.Program)
	}
	if !reflect.DeepEqual(inv.Leading, []string{"--profile", "acp"}) {
		t.Fatalf("leading = %v", inv.Leading)
	}
}
