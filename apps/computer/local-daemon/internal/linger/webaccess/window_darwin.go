//go:build darwin

package webaccess

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"
)

//go:embed read_window_darwin.jxa
var readWindowDarwinScript string

func checkDesktopAvailable(_ []string) error {
	out, err := exec.Command("/usr/sbin/ioreg", "-n", "Root", "-d1", "-k", "IOConsoleUsers").Output()
	if err == nil && bytes.Contains(out, []byte(`"CGSSessionScreenIsLocked"=Yes`)) {
		return fmt.Errorf("%w: macOS screen is locked", ErrDesktopUnavailable)
	}
	return nil
}

func macAppBundlePath(executable string) string {
	idx := strings.Index(executable, ".app/")
	if idx < 0 {
		return ""
	}
	return executable[:idx+4]
}

func findBrowserPIDByProfile(ctx context.Context, profileDir string) int {
	out, err := exec.CommandContext(ctx, "/bin/ps", "-axww", "-o", "pid=,args=").Output()
	if err != nil {
		return 0
	}
	flag := "--user-data-dir=" + profileDir
	for _, line := range strings.Split(string(out), "\n") {
		pidText, args, ok := strings.Cut(strings.TrimSpace(line), " ")
		if !ok {
			continue
		}
		if !strings.Contains(args, flag) || strings.Contains(args, "--type=") {
			continue
		}
		if pid, parseErr := strconv.Atoi(strings.TrimSpace(pidText)); parseErr == nil && pid > 0 {
			return pid
		}
	}
	return 0
}

func terminateDarwinPID(pid int) {
	if pid <= 0 {
		return
	}
	proc, err := os.FindProcess(pid)
	if err != nil {
		return
	}
	_ = proc.Signal(syscall.SIGTERM)
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if syscall.Kill(pid, 0) != nil {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	_ = proc.Signal(syscall.SIGKILL)
}

func openAndReadAnonymousWindow(ctx context.Context, executable, profileDir, targetURL string, env []string, isSERP bool) (windowSnapshot, error) {
	return openAndReadZeroCDPWindow(ctx, executable, profileDir, anonymousWindowBrowserArgs(profileDir, targetURL), env, isSERP, false)
}

func openAndReadLoggedInWindow(ctx context.Context, executable, profileDir, targetURL string, env []string) (windowSnapshot, error) {
	return openAndReadZeroCDPWindow(ctx, executable, profileDir, loggedInWindowBrowserArgs(profileDir, targetURL), env, false, true)
}

func openAndReadZeroCDPWindow(ctx context.Context, executable, profileDir string, browserArgs, env []string, isSERP, keepExisting bool) (windowSnapshot, error) {
	existingPID := 0
	if keepExisting {
		existingPID = findBrowserPIDByProfile(ctx, profileDir)
	}
	var directCmd *exec.Cmd
	if bundle := macAppBundlePath(executable); bundle != "" {
		openArgs := append([]string{"-g", "-n", "-a", bundle, "--args"}, browserArgs...)
		if existingPID > 0 {
			openArgs = append([]string{"-g", "-a", bundle, "--args"}, browserArgs...)
		}
		if out, err := exec.CommandContext(ctx, "/usr/bin/open", openArgs...).CombinedOutput(); err != nil {
			return windowSnapshot{}, fmt.Errorf("launch macOS zero-CDP browser: %s: %w", strings.TrimSpace(string(out)), err)
		}
	} else {
		directCmd = exec.Command(executable, browserArgs...)
		directCmd.Env = env
		if err := directCmd.Start(); err != nil {
			return windowSnapshot{}, fmt.Errorf("launch macOS zero-CDP browser: %w", err)
		}
		go func() { _ = directCmd.Wait() }()
	}

	pid := existingPID
	if pid == 0 && directCmd != nil && directCmd.Process != nil {
		pid = directCmd.Process.Pid
	}
	waitDeadline := time.Now().Add(8 * time.Second)
	for pid == 0 && time.Now().Before(waitDeadline) {
		if ctx.Err() != nil {
			return windowSnapshot{}, ctx.Err()
		}
		pid = findBrowserPIDByProfile(ctx, profileDir)
		if pid == 0 {
			time.Sleep(150 * time.Millisecond)
		}
	}
	defer func() {
		if existingPID > 0 {
			// Do not terminate a persistent Agent browser instance that was
			// already running before this read.
			return
		}
		if pid == 0 {
			pid = findBrowserPIDByProfile(context.Background(), profileDir)
		}
		terminateDarwinPID(pid)
	}()
	if pid == 0 {
		return windowSnapshot{}, errors.New("macOS zero-CDP browser process did not appear")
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

	readerCmd := exec.CommandContext(ctx, "/usr/bin/osascript", "-l", "JavaScript", "-",
		strconv.Itoa(pid), strconv.FormatFloat(remaining, 'f', 1, 64), serpFlag)
	readerCmd.Stdin = strings.NewReader(readWindowDarwinScript)
	output, err := readerCmd.Output()
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && len(exitErr.Stderr) > 0 {
			return windowSnapshot{}, fmt.Errorf("read anonymous macOS window: %s", strings.TrimSpace(string(exitErr.Stderr)))
		}
		return windowSnapshot{}, fmt.Errorf("read anonymous macOS window: %w", err)
	}

	var reply struct {
		OK    bool           `json:"ok"`
		Error string         `json:"error"`
		Data  windowSnapshot `json:"data"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(output), &reply); err != nil {
		return windowSnapshot{}, fmt.Errorf("decode macOS window snapshot: %w", err)
	}
	if !reply.OK {
		if strings.Contains(reply.Error, "DESKTOP_UNAVAILABLE") {
			return windowSnapshot{}, fmt.Errorf("%w: %s", ErrDesktopUnavailable, reply.Error)
		}
		return windowSnapshot{}, errors.New(reply.Error)
	}
	return reply.Data, nil
}
