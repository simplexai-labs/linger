package main

import (
	"bytes"
	"encoding/json"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func TestRunCapabilitiesCLI(t *testing.T) {
	var out bytes.Buffer
	if code := runCapabilitiesCLI(&out); code != 0 {
		t.Fatalf("runCapabilitiesCLI exited %d, want 0", code)
	}
	var caps daemonCapabilities
	if err := json.Unmarshal(bytes.TrimSpace(out.Bytes()), &caps); err != nil {
		t.Fatalf("decode capabilities json %q: %v", out.String(), err)
	}
	for _, platform := range []string{"darwin", "linux", "windows"} {
		if !slices.Contains(caps.BrowserTakeoverBridge, platform) {
			t.Fatalf("browserTakeoverBridge=%v missing %q", caps.BrowserTakeoverBridge, platform)
		}
	}
}

func TestDaemonBinaryCapabilitiesSubcommand(t *testing.T) {
	exeName := "linger-computer-daemon"
	if runtime.GOOS == "windows" {
		exeName += ".exe"
	}
	binPath := filepath.Join(t.TempDir(), exeName)
	buildCmd := exec.CommandContext(t.Context(), "go", "build", "-o", binPath, ".")
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("go build daemon binary: %v\n%s", err, string(out))
	}

	var stdout, stderr bytes.Buffer
	cmd := exec.CommandContext(t.Context(), binPath, "capabilities")
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("daemon capabilities failed: %v (stderr=%q)", err, stderr.String())
	}
	if strings.TrimSpace(stderr.String()) != "" {
		t.Fatalf("unexpected stderr from capabilities subcommand: %q", stderr.String())
	}
	var caps daemonCapabilities
	if err := json.Unmarshal(bytes.TrimSpace(stdout.Bytes()), &caps); err != nil {
		t.Fatalf("decode binary capabilities output %q: %v", stdout.String(), err)
	}
	for _, platform := range []string{"darwin", "linux", "windows"} {
		if !slices.Contains(caps.BrowserTakeoverBridge, platform) {
			t.Fatalf("binary browserTakeoverBridge=%v missing %q", caps.BrowserTakeoverBridge, platform)
		}
	}
}
