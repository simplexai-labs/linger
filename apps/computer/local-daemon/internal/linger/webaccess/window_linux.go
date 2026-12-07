//go:build linux

package webaccess

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/process"
)

//go:embed read_window_linux.py
var readWindowLinuxScript string

func checkDesktopAvailable(env []string) error {
	if strings.TrimSpace(envLookup(env, "DISPLAY")) == "" && strings.TrimSpace(envLookup(env, "WAYLAND_DISPLAY")) == "" {
		return fmt.Errorf("%w: DISPLAY and WAYLAND_DISPLAY are unset", ErrDesktopUnavailable)
	}
	return nil
}

func linuxPythonExecutable() string {
	if _, err := os.Stat("/usr/bin/python3"); err == nil {
		return "/usr/bin/python3"
	}
	if p, err := exec.LookPath("python3"); err == nil {
		return p
	}
	return ""
}

func withEnvValue(env []string, key, value string) []string {
	out := withoutEnvKey(env, key)
	return append(out, key+"="+value)
}

func openAndReadAnonymousWindow(ctx context.Context, executable, profileDir, targetURL string, env []string, isSERP bool) (windowSnapshot, error) {
	return openAndReadZeroCDPWindow(ctx, executable, profileDir, anonymousWindowBrowserArgs(profileDir, targetURL), env, isSERP, false)
}

func openAndReadLoggedInWindow(ctx context.Context, executable, profileDir, targetURL string, env []string) (windowSnapshot, error) {
	return openAndReadZeroCDPWindow(ctx, executable, profileDir, loggedInWindowBrowserArgs(profileDir, targetURL), env, false, true)
}

func openAndReadZeroCDPWindow(ctx context.Context, executable, profileDir string, args, env []string, isSERP, keepExisting bool) (windowSnapshot, error) {
	pythonBin := linuxPythonExecutable()
	if pythonBin == "" {
		return windowSnapshot{}, fmt.Errorf("%w: python3 is required to read Linux browser accessibility tree", ErrDesktopUnavailable)
	}
	browserCmd := exec.Command(executable, args...)
	browserEnv := withEnvValue(env, "ACCESSIBILITY_ENABLED", "1")
	browserEnv = withEnvValue(browserEnv, "GTK_MODULES", "gail:atk-bridge")
	browserEnv = withEnvValue(browserEnv, "NO_AT_BRIDGE", "0")
	browserCmd.Env = browserEnv

	procCtx, stopBrowser := context.WithCancel(context.Background())
	browserDone := make(chan error, 1)
	go func() {
		browserDone <- process.RunWindowed(procCtx, browserCmd, time.Second)
	}()
	handedOffToExisting := false
	defer func() {
		if handedOffToExisting {
			stopBrowser()
			return
		}
		stopBrowser()
		select {
		case <-browserDone:
		case <-time.After(5 * time.Second):
		}
	}()

	// Wait briefly for the browser process to start or fail immediately.
	// On persistent profiles, Chromium exits with code 0 after handing the URL
	// to an already-running instance on the same --user-data-dir.
	select {
	case err := <-browserDone:
		if keepExisting && err == nil {
			handedOffToExisting = true
		} else {
			return windowSnapshot{}, fmt.Errorf("zero-CDP window browser exited early: %w", err)
		}
	case <-time.After(250 * time.Millisecond):
	case <-ctx.Done():
		return windowSnapshot{}, ctx.Err()
	}

	remaining := 20.0
	if dl, ok := ctx.Deadline(); ok {
		if secs := time.Until(dl).Seconds() - 1.5; secs > 2.0 {
			remaining = secs
		} else {
			remaining = 2.0
		}
	}
	serpFlag := "0"
	if isSERP {
		serpFlag = "1"
	}

	// Pass pid=0 so read_window_linux.py matches solely by --user-data-dir=<profileDir>
	// without racing on browserCmd.Process or missing launcher wrapper children.
	readerCmd := exec.CommandContext(ctx, pythonBin, "-u", "-c", readWindowLinuxScript,
		"0", profileDir, strconv.FormatFloat(remaining, 'f', 1, 64), serpFlag)
	readerCmd.Env = browserEnv
	output, err := readerCmd.Output()
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && len(exitErr.Stderr) > 0 {
			return windowSnapshot{}, fmt.Errorf("read anonymous linux window: %s", strings.TrimSpace(string(exitErr.Stderr)))
		}
		return windowSnapshot{}, fmt.Errorf("read anonymous linux window: %w", err)
	}

	var reply struct {
		OK    bool           `json:"ok"`
		Error string         `json:"error"`
		Data  windowSnapshot `json:"data"`
	}
	if err := json.Unmarshal(output, &reply); err != nil {
		return windowSnapshot{}, fmt.Errorf("decode linux window snapshot: %w", err)
	}
	if !reply.OK {
		if strings.Contains(reply.Error, "DESKTOP_UNAVAILABLE") {
			return windowSnapshot{}, fmt.Errorf("%w: %s", ErrDesktopUnavailable, reply.Error)
		}
		return windowSnapshot{}, errors.New(reply.Error)
	}
	return reply.Data, nil
}
