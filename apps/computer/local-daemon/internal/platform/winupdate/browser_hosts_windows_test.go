//go:build windows

package winupdate

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/platform/winprocess"
	"golang.org/x/sys/windows"
)

const testExtensionOrigin = "chrome-extension://iimfdanpgnpccnaobfpiiofkegjeckjh/"

func TestMain(m *testing.M) {
	if len(os.Args) == 3 && os.Args[2] == "--winupdate-test-fixture" {
		fmt.Println("ready")
		time.Sleep(time.Minute)
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func installTestHost(t *testing.T, installDir string) string {
	t.Helper()
	currentExe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	executable := filepath.Join(installDir, "resources", "computer", browserHostExe)
	if err := os.MkdirAll(filepath.Dir(executable), 0o700); err != nil {
		t.Fatal(err)
	}
	content, err := os.ReadFile(currentExe)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(executable, content, 0o700); err != nil {
		t.Fatal(err)
	}
	return executable
}

func startTestHost(t *testing.T, executable, firstArg string) int {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	cmd := exec.CommandContext(ctx, executable, firstArg, "--winupdate-test-fixture")
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	scanner := bufio.NewScanner(stdout)
	if !scanner.Scan() || scanner.Text() != "ready" {
		t.Fatalf("fixture did not start: %v", scanner.Err())
	}
	return cmd.Process.Pid
}

func assertTestHostRunning(t *testing.T, pid int, want bool) {
	t.Helper()
	process, err := winprocess.Inspect(pid)
	if err != nil || (process != nil) != want {
		t.Fatalf("PID %d running=%v, want %v (err=%v)", pid, process != nil, want, err)
	}
}

func TestStopBrowserHostsScopesTermination(t *testing.T) {
	installDir := t.TempDir()
	executable := installTestHost(t, installDir)
	browserPID := startTestHost(t, executable, testExtensionOrigin)
	daemonPID := startTestHost(t, executable, "--config")
	otherBrowserPID := startTestHost(t, installTestHost(t, t.TempDir()), testExtensionOrigin)

	count, err := StopBrowserHosts(context.Background(), installDir)
	if err != nil || count != 1 {
		t.Fatalf("stopped %d hosts, want 1 (err=%v)", count, err)
	}
	assertTestHostRunning(t, browserPID, false)
	assertTestHostRunning(t, daemonPID, true)
	assertTestHostRunning(t, otherBrowserPID, true)
}

func TestApplyReleasesInstalledBrowserHost(t *testing.T) {
	_, installDir, _, stagedDir := setupDirs(t, true)
	pid := startTestHost(t, installTestHost(t, installDir), testExtensionOrigin)

	deps := defaultApplyDeps()
	if err := apply(context.Background(), Request{
		InstallDir: installDir, StagedDir: stagedDir, Version: "0.17.0",
		SkipRegistry: true, Relaunch: boolPtr(false),
	}, deps); err != nil {
		t.Fatal(err)
	}
	assertTestHostRunning(t, pid, false)
	gotExe, err := os.ReadFile(filepath.Join(installDir, "Linger.exe"))
	if err != nil || string(gotExe) != "new-linger" {
		t.Fatalf("expected staged executable, got %q (err=%v)", gotExe, err)
	}
}

func TestApplyReleasesBrowserHostThatReconnects(t *testing.T) {
	_, installDir, _, stagedDir := setupDirs(t, true)
	executable := installTestHost(t, installDir)

	deps := defaultApplyDeps()
	reconnectedPID := 0
	deps.renameFn = func(from, to string) error {
		if from == installDir && reconnectedPID == 0 {
			// Simulate a browser reconnect after the initial cleanup but
			// before the first attempt to move the installation aside.
			reconnectedPID = startTestHost(t, executable, testExtensionOrigin)
			return windows.ERROR_SHARING_VIOLATION
		}
		return os.Rename(from, to)
	}
	if err := apply(context.Background(), Request{
		InstallDir: installDir, StagedDir: stagedDir, Version: "0.17.0",
		SkipRegistry: true, Relaunch: boolPtr(false),
	}, deps); err != nil {
		t.Fatal(err)
	}
	if reconnectedPID == 0 {
		t.Fatal("the browser did not reconnect during the first move")
	}
	assertTestHostRunning(t, reconnectedPID, false)
}
