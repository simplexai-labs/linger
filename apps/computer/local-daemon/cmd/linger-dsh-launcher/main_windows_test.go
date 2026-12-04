//go:build windows

package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestCurrentImageLoadPolicyQuery(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping Windows mitigation query in short mode")
	}
	if _, err := currentImageLoadPolicy(); err != nil {
		t.Fatal(err)
	}
}

func TestImageLoadCreationPolicyMapsMitigations(t *testing.T) {
	cases := []struct {
		name  string
		input uint32
		want  uint64
	}{
		{name: "empty", input: 0, want: imageLoadPreferSystem32AlwaysOff},
		{name: "prefer system32 is disabled", input: preferSystem32Images, want: imageLoadPreferSystem32AlwaysOff},
		{name: "no remote", input: noRemoteImages, want: imageLoadNoRemoteAlwaysOn | imageLoadPreferSystem32AlwaysOff},
		{name: "no low label", input: noLowMandatoryLabelImages, want: imageLoadNoLowLabelAlwaysOn | imageLoadPreferSystem32AlwaysOff},
		{name: "audit no remote", input: auditNoRemoteImages, want: imageLoadNoRemoteAlwaysOff | imageLoadPreferSystem32AlwaysOff},
		{name: "audit no low label", input: auditNoLowMandatoryLabelImages, want: imageLoadNoLowLabelAlwaysOff | imageLoadPreferSystem32AlwaysOff},
		{
			name:  "all image load mitigations",
			input: noRemoteImages | noLowMandatoryLabelImages | preferSystem32Images | auditNoRemoteImages | auditNoLowMandatoryLabelImages,
			want: imageLoadNoRemoteAlwaysOn | imageLoadNoLowLabelAlwaysOn | imageLoadNoRemoteAlwaysOff |
				imageLoadNoLowLabelAlwaysOff | imageLoadPreferSystem32AlwaysOff,
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			if got := imageLoadCreationPolicy(testCase.input); got != testCase.want {
				t.Fatalf("imageLoadCreationPolicy(%#x) = %#x, want %#x", testCase.input, got, testCase.want)
			}
		})
	}
}

func TestResolveLauncherArgsExplicitExecutable(t *testing.T) {
	target, args, err := resolveLauncherArgs([]string{
		`C:\Windows\System32\WindowsPowerShell\v1.0\powershell.exe`,
		"-NoLogo", "-NoProfile", "-Command", "Write-Output marker",
	}, `C:\Windows`)
	if err != nil {
		t.Fatal(err)
	}
	if target != `C:\Windows\System32\WindowsPowerShell\v1.0\powershell.exe` {
		t.Fatalf("target = %q", target)
	}
	want := []string{"-NoLogo", "-NoProfile", "-Command", "Write-Output marker"}
	if !equalStrings(args, want) {
		t.Fatalf("args = %q, want %q", args, want)
	}
}

func TestResolveLauncherArgsImplicitPowerShell(t *testing.T) {
	target, args, err := resolveLauncherArgs([]string{
		"-NoLogo", "-NoProfile", "-NonInteractive", "-Command", "Write-Output marker",
	}, `C:\Windows`)
	if err != nil {
		t.Fatal(err)
	}
	wantTarget := filepath.Join(`C:\Windows`, "System32", "WindowsPowerShell", "v1.0", "powershell.exe")
	if target != wantTarget {
		t.Fatalf("target = %q, want %q", target, wantTarget)
	}
	if len(args) != 5 || args[0] != "-NoLogo" || args[4] != "Write-Output marker" {
		t.Fatalf("args = %q", args)
	}
}

func TestResolveLauncherArgsRejectsEmptyInvocation(t *testing.T) {
	if _, _, err := resolveLauncherArgs(nil, `C:\Windows`); err == nil {
		t.Fatal("expected an empty invocation to fail")
	}
}

func TestResolveLauncherArgsRejectsLostCarrier(t *testing.T) {
	for _, args := range [][]string{
		{"--profile", "acp", "--version"},
		{"--patch", "C:\\fixture\\overlay.yml"},
		{"relative-program"},
	} {
		if _, _, err := resolveLauncherArgs(args, `C:\Windows`); err == nil {
			t.Fatalf("expected lost-carrier invocation %q to fail", args)
		}
	}
}

func TestLauncherCommandLinePreservesCompleteArgv(t *testing.T) {
	target := `C:\Program Files\PowerShell\powershell.exe`
	args := []string{"-NoProfile", "-Command", `Write-Output "hello world"`}
	line := launcherCommandLine(target, args)
	if !strings.Contains(line, `"C:\Program Files\PowerShell\powershell.exe"`) {
		t.Fatalf("command line lost quoted executable: %q", line)
	}
	if !strings.Contains(line, "-NoProfile") || !strings.Contains(line, "hello world") {
		t.Fatalf("command line lost arguments: %q", line)
	}
}

func TestLauncherStartsExplicitExecutableAndPowerShell(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping PowerShell integration test in short mode")
	}
	powershell := findPowerShell(t)
	cases := []struct {
		name string
		args []string
	}{
		{
			name: "explicit executable",
			args: []string{powershell, "-NoLogo", "-NoProfile", "-NonInteractive", "-Command", "Write-Output 'LINGER_DSH_LAUNCHER_OK'"},
		},
		{
			name: "explicit DSH executable",
			args: []string{os.Args[0], "-test.run=TestLauncherTargetHelperProcess", "--", "-NoLogo", "-NoProfile", "-NonInteractive", "-Command", "[Console]::WriteLine('LINGER_DSH_LAUNCHER_OK')"},
		},
		{
			name: "implicit executable",
			args: []string{"-NoLogo", "-NoProfile", "-NonInteractive", "-Command", "Write-Output 'LINGER_DSH_LAUNCHER_OK'"},
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			args := append([]string{"-test.run=TestLauncherHelperProcess", "--"}, testCase.args...)
			cmd := exec.Command(os.Args[0], args...)
			cmd.Env = append(os.Environ(), launcherHelperEnv+"=1")
			output, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("launcher failed: %v\n%s", err, output)
			}
			if got := strings.TrimSpace(string(output)); got != "LINGER_DSH_LAUNCHER_OK" {
				t.Fatalf("output = %q, want marker", got)
			}
		})
	}
}

func TestLauncherAppliesImageLoadMitigationPolicy(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping Windows mitigation integration test in short mode")
	}
	parentPolicy, err := currentImageLoadPolicy()
	if err != nil {
		t.Fatal(err)
	}
	expected := parentPolicy &^ preferSystem32Images
	cmd := exec.Command(os.Args[0],
		"-test.run=TestLauncherHelperProcess", "--",
		os.Args[0], "-test.run=TestLauncherTargetHelperProcess", "--")
	cmd.Env = append(os.Environ(),
		launcherHelperEnv+"=1",
		launcherExpectedPolicyEnv+"="+strconv.FormatUint(uint64(expected), 10))
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("launcher failed: %v\n%s", err, output)
	}
	if got := strings.TrimSpace(string(output)); got != "LINGER_DSH_LAUNCHER_OK" {
		t.Fatalf("output = %q, want marker", got)
	}
}

func TestLauncherTargetHelperProcess(t *testing.T) {
	if os.Getenv(launcherHelperEnv) != "1" {
		return
	}
	if raw := os.Getenv(launcherExpectedPolicyEnv); raw != "" {
		expected, err := strconv.ParseUint(raw, 10, 32)
		if err != nil {
			fmt.Fprintln(os.Stderr, "invalid expected mitigation policy")
			os.Exit(4)
		}
		actual, err := currentImageLoadPolicy()
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(4)
		}
		if uint64(actual) != expected {
			fmt.Fprintf(os.Stderr, "image load policy = %#x, want %#x\n", actual, expected)
			os.Exit(4)
		}
	}
	for _, arg := range os.Args {
		if arg == "--" {
			fmt.Println("LINGER_DSH_LAUNCHER_OK")
			os.Exit(0)
		}
	}
	os.Exit(2)
}

func TestLauncherPreservesInjectedEnvironment(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping process integration test in short mode")
	}
	cmd := exec.Command(os.Args[0],
		"-test.run=TestLauncherHelperProcess", "--",
		os.Args[0], "-test.run=TestLauncherEnvironmentHelperProcess", "--")
	cmd.Env = append(os.Environ(),
		launcherHelperEnv+"=1",
		"ELECTRON_RUN_AS_NODE=1",
		"LINGER_DSH_FIXTURE_VALUE=carried",
		"DSH_HOME="+t.TempDir())
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("launcher failed: %v\n%s", err, output)
	}
	if got := strings.TrimSpace(string(output)); got != "LINGER_DSH_LAUNCHER_ENV_OK" {
		t.Fatalf("output = %q, want environment marker", got)
	}
}

func TestLauncherEnvironmentHelperProcess(t *testing.T) {
	if os.Getenv(launcherHelperEnv) != "1" {
		return
	}
	if os.Getenv("ELECTRON_RUN_AS_NODE") != "1" ||
		os.Getenv("LINGER_DSH_FIXTURE_VALUE") != "carried" ||
		os.Getenv("DSH_HOME") == "" {
		fmt.Fprintln(os.Stderr, "injected environment was not inherited")
		os.Exit(3)
	}
	fmt.Println("LINGER_DSH_LAUNCHER_ENV_OK")
	os.Exit(0)
}

func TestLauncherReportsMissingExecutable(t *testing.T) {
	cmd := exec.Command(os.Args[0], "-test.run=TestLauncherHelperProcess", "--", filepath.Join(t.TempDir(), "missing-powershell.exe"), "-NoProfile")
	cmd.Env = append(os.Environ(), launcherHelperEnv+"=1")
	output, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("expected failure, output=%s", output)
	}
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() == 0 {
		t.Fatalf("error = %v, want non-zero exit", err)
	}
	if !strings.Contains(string(output), "CreateProcess") {
		t.Fatalf("stderr did not identify CreateProcess failure: %s", output)
	}
}

const (
	launcherHelperEnv         = "LINGER_DSH_LAUNCHER_TEST_HELPER"
	launcherExpectedPolicyEnv = "LINGER_DSH_LAUNCHER_EXPECTED_POLICY"
)

func TestLauncherHelperProcess(t *testing.T) {
	if os.Getenv(launcherHelperEnv) != "1" {
		return
	}
	args := os.Args
	for index, arg := range args {
		if arg == "--" {
			args = args[index+1:]
			break
		}
	}
	os.Exit(run(args))
}

func findPowerShell(t *testing.T) string {
	t.Helper()
	systemRoot := os.Getenv("SystemRoot")
	if systemRoot == "" {
		systemRoot = `C:\Windows`
	}
	candidates := []string{
		filepath.Join(systemRoot, "System32", "WindowsPowerShell", "v1.0", "powershell.exe"),
	}
	if path, err := exec.LookPath("powershell.exe"); err == nil {
		candidates = append([]string{path}, candidates...)
	}
	for _, candidate := range candidates {
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
			return candidate
		}
	}
	t.Skip("Windows PowerShell is not installed")
	return ""
}

func equalStrings(left, right []string) bool {
	if len(left) != len(right) {
		return false
	}
	for index := range left {
		if left[index] != right[index] {
			return false
		}
	}
	return true
}
