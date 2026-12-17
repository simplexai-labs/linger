package main

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/computerconfig"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/localmodels"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/platform/privatefs"
)

func TestSetupCheckAcceptsModelIDBeforeFlags(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell fake tool")
	}
	root := t.TempDir()
	python := filepath.Join(root, "python")
	script := `#!/bin/sh
out=""
prev=""
for arg in "$@"; do
  if [ "$prev" = "--out" ]; then
    out="$arg"
  fi
  prev="$arg"
done
if [ -n "$out" ]; then
  printf '%s\n' '{"llm":{"model":{"id":"qwen3-8b","quant":"Q4_K_M"}},"budget":{"ram_needed_bytes":4,"ram_available_bytes":8,"download_bytes":1,"disk_needed_bytes":1,"disk_free_bytes":9}}' > "$out"
fi
exit 0
`
	if err := os.WriteFile(python, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(root, "state")
	base := filepath.Join(root, "models")
	module := filepath.Join(root, "kit")
	for _, dir := range []string{state, base, module} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	args := []string{
		"qwen3-8b:Q4_K_M",
		"--json",
		"--state-dir", state,
		"--base-dir", base,
		"--python", python,
		"--module-dir", module,
	}
	var out bytes.Buffer
	code := runLocalModelsSetupCheckCLI(context.Background(), args, nil, &out)
	if code != 0 || strings.Contains(out.String(), "INVALID_ARGUMENTS") || !strings.Contains(out.String(), `"fits":true`) {
		t.Fatalf("code=%d stdout=%s", code, out.String())
	}
}

func TestSetupCLIRejectsRelativeDaemonStateDir(t *testing.T) {
	root := t.TempDir()
	python := filepath.Join(root, "python")
	if err := os.WriteFile(python, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	code := runLocalModelsPrepareCLI(context.Background(), []string{
		"--state-dir", filepath.Join(root, "state"),
		"--base-dir", filepath.Join(root, "models"),
		"--python", python,
		"--module-dir", filepath.Join(root, "kit"),
		"--daemon-state-dir", "relative/state",
		"qwen3-8b:Q4_K_M",
	}, nil, &out)
	if code != 2 || !strings.Contains(out.String(), "absolute path") {
		t.Fatalf("code=%d stdout=%s", code, out.String())
	}
	if !strings.Contains(out.String(), localmodelsPrepareSchema()) {
		t.Fatalf("wrong schema: %s", out.String())
	}
}

func localmodelsPrepareSchema() string {
	return "linger.localmodels-prepare/v1"
}

func TestSetupPrepareSIGTERMSubprocessHelper(t *testing.T) {
	if os.Getenv("LINGER_TEST_PREPARE_SIGTERM_HELPER") != "1" {
		return
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := runLocalModelsCLI(ctx, []string{
		"prepare",
		"--jsonl",
		"--state-dir", os.Getenv("LINGER_TEST_STATE_DIR"),
		"--base-dir", os.Getenv("LINGER_TEST_BASE_DIR"),
		"--python", os.Getenv("LINGER_TEST_PYTHON"),
		"--module-dir", os.Getenv("LINGER_TEST_MODULE_DIR"),
		"qwen3-8b:Q4_K_M",
	}, nil, os.Stdout)
	stop()
	os.Exit(code)
}

func TestSetupPrepareSIGTERMExitsAndReleasesLifecycleLock(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX SIGTERM delivery")
	}
	root := t.TempDir()
	state := filepath.Join(root, "state")
	base := filepath.Join(root, "models")
	module := filepath.Join(root, "kit")
	for _, dir := range []string{state, base, module} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	startedMarker := filepath.Join(state, "download-started")
	python := filepath.Join(root, "python")
	script := `#!/bin/sh
for arg in "$@"; do
  if [ "$arg" = "status" ]; then
    printf '%s\n' '{"schema":"localmodels.library-status/v1","models":[{"id":"qwen3-8b:Q4_K_M","state":"absent"}]}'
    exit 0
  fi
  if [ "$arg" = "download" ]; then
    : > "` + startedMarker + `"
    sleep 60
    exit 0
  fi
done
exit 1
`
	if err := os.WriteFile(python, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command(os.Args[0], "-test.run=^TestSetupPrepareSIGTERMSubprocessHelper$")
	cmd.Env = append(os.Environ(),
		"LINGER_TEST_PREPARE_SIGTERM_HELPER=1",
		"LINGER_TEST_STATE_DIR="+state,
		"LINGER_TEST_BASE_DIR="+base,
		"LINGER_TEST_PYTHON="+python,
		"LINGER_TEST_MODULE_DIR="+module,
	)
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
	}()

	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(startedMarker); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("download did not start; stdout=%s", stdout.String())
		}
		time.Sleep(20 * time.Millisecond)
	}

	busyCtx, busyCancel := context.WithTimeout(context.Background(), 120*time.Millisecond)
	defer busyCancel()
	if unlock, err := localmodels.AcquireOfflineLifecycleLock(busyCtx, state); err == nil {
		unlock()
		t.Fatal("expected prepare to hold daemon-localmodels.lock while downloading")
	}

	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatalf("signal SIGTERM: %v", err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		if err == nil {
			t.Fatalf("expected non-zero exit after SIGTERM; stdout=%s", stdout.String())
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("prepare did not exit promptly after SIGTERM; stdout=%s", stdout.String())
	}
	if !strings.Contains(stdout.String(), `"code":"CANCELLED"`) {
		t.Fatalf("expected CANCELLED event; stdout=%s", stdout.String())
	}

	freeCtx, freeCancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer freeCancel()
	unlock, err := localmodels.AcquireOfflineLifecycleLock(freeCtx, state)
	if err != nil {
		t.Fatalf("daemon-localmodels.lock remained held after SIGTERM: %v", err)
	}
	unlock()
}

func TestSetupInspectReloadsConfigAfterActivation(t *testing.T) {
	root := t.TempDir()
	_, priorPy, priorMod := createRunnableCLIKitDir(t, root, strings.Repeat("1", 64), "0.2.2", strings.Repeat("a", 40))
	_, nextPy, nextMod := createRunnableCLIKitDir(t, root, strings.Repeat("2", 64), "0.2.5", strings.Repeat("b", 40))
	path := writeTestComputerConfig(t, t.TempDir(), priorPy, priorMod, t.TempDir(), t.TempDir())
	env := map[string]string{"TEST_GATEWAY_TOKEN": makeTestGatewayToken("runner-cli-1")}
	lockPath := filepath.Join(root, ".kit-active.lock")
	lock, acquired, err := privatefs.AcquireLock(lockPath)
	if err != nil || !acquired {
		t.Fatalf("acquire activation lock: %v", err)
	}
	defer func() {
		if lock != nil {
			privatefs.ReleaseLock(lock)
		}
	}()
	if err := computerconfig.UpdateLocalModelsTool(path, nextPy, nextMod); err != nil {
		t.Fatal(err)
	}
	resolved := make(chan localmodels.Tool, 1)
	go func() {
		var out bytes.Buffer
		code, tool := resolveSetupTool(&out, &setupCLIPaths{configPath: path}, env, localmodels.SetupInspectSchemaName())
		if code != 0 {
			t.Errorf("setup-inspect resolution failed: %s", out.String())
		}
		resolved <- tool
	}()
	select {
	case <-resolved:
		t.Fatal("setup-inspect bypassed activation")
	case <-time.After(150 * time.Millisecond):
	}
	if err := computerconfig.UpdateLocalModelsTool(path, priorPy, priorMod); err != nil {
		t.Fatal(err)
	}
	privatefs.ReleaseLock(lock)
	lock = nil
	tool := <-resolved
	if tool.ModuleDirectory != priorMod || tool.Python != priorPy {
		t.Error("setup-inspect retained the aborted candidate from computer.json")
	}
	if err := os.Remove(lockPath); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if err := os.Mkdir(lockPath, 0o700); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if code, _ := resolveSetupTool(&out, &setupCLIPaths{configPath: path}, env, localmodels.SetupInspectSchemaName()); code == 0 {
		t.Error("setup-inspect ran without the activation lock")
	}
}

func TestSetupInspectLocksConfiguredRootBeforePartialOverride(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell fake tool")
	}
	root := t.TempDir()
	_, priorPy, priorMod := createRunnableCLIKitDir(t, root, strings.Repeat("1", 64), "0.2.2", strings.Repeat("a", 40))
	_, nextPy, nextMod := createRunnableCLIKitDir(t, root, strings.Repeat("2", 64), "0.2.5", strings.Repeat("b", 40))
	state := t.TempDir()
	config := writeTestComputerConfig(t, t.TempDir(), priorPy, priorMod, state, t.TempDir())
	env := map[string]string{"TEST_GATEWAY_TOKEN": makeTestGatewayToken("runner-cli-1")}
	python := filepath.Join(t.TempDir(), "python")
	script := `#!/bin/sh
echo "$PYTHONPATH" > "$LOCALMODELS_STATE/module"
echo '{"library":{"models":[]}}'
`
	if err := os.WriteFile(python, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	lock, ok, err := privatefs.AcquireLock(filepath.Join(root, ".kit-active.lock"))
	if err != nil || !ok {
		t.Fatalf("acquire activation lock: %v", err)
	}
	defer func() {
		if lock != nil {
			privatefs.ReleaseLock(lock)
		}
	}()
	if err := computerconfig.UpdateLocalModelsTool(config, nextPy, nextMod); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	done := make(chan int, 1)
	go func() {
		done <- runLocalModelsSetupInspectCLI(t.Context(), []string{"--config", config, "--python", python}, env, &out)
	}()
	select {
	case code := <-done:
		used, _ := os.ReadFile(filepath.Join(state, "module"))
		t.Fatalf("partial override bypassed activation lock: code %d, used candidate module = %t", code, strings.TrimSpace(string(used)) == nextMod)
	case <-time.After(150 * time.Millisecond):
	}
	if err := computerconfig.UpdateLocalModelsTool(config, priorPy, priorMod); err != nil {
		t.Fatal(err)
	}
	privatefs.ReleaseLock(lock)
	lock = nil
	code := <-done
	used, err := os.ReadFile(filepath.Join(state, "module"))
	if code != 0 || err != nil || strings.TrimSpace(string(used)) != priorMod {
		t.Fatalf("setup-inspect used wrong module: %q, code %d, %v, %s", used, code, err, out.String())
	}
}
