//go:build windows

package webaccess

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"time"
	"unsafe"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/process"
	"golang.org/x/sys/windows"
)

//go:embed read_window_windows.ps1
var readWindowWindowsScript string

var (
	wtsapi32                     = windows.NewLazySystemDLL("wtsapi32.dll")
	procWTSQuerySessionInfo      = wtsapi32.NewProc("WTSQuerySessionInformationW")
	user32                       = windows.NewLazySystemDLL("user32.dll")
	procOpenInputDesktop         = user32.NewProc("OpenInputDesktop")
	procCloseDesktop             = user32.NewProc("CloseDesktop")
	procGetUserObjectInformation = user32.NewProc("GetUserObjectInformationW")
)

func checkDesktopAvailable(_ []string) error {
	var session uint32
	if err := windows.ProcessIdToSessionId(windows.GetCurrentProcessId(), &session); err != nil {
		return fmt.Errorf("%w: %w", ErrDesktopUnavailable, err)
	}
	if session == 0 {
		return fmt.Errorf("%w: running in non-interactive Windows session 0", ErrDesktopUnavailable)
	}
	const wtsCurrentSession, wtsSessionInfoEx, wtsSessionStateLock = 0xFFFFFFFF, 25, 0
	var info *[5]uint32
	var size uint32
	if ok, _, _ := procWTSQuerySessionInfo.Call(0, wtsCurrentSession, wtsSessionInfoEx, uintptr(unsafe.Pointer(&info)), uintptr(unsafe.Pointer(&size))); ok != 0 {
		locked := size >= 20 && info[0] == 1 && info[4] == wtsSessionStateLock
		windows.WTSFreeMemory(uintptr(unsafe.Pointer(info)))
		if locked {
			return fmt.Errorf("%w: Windows desktop is locked", ErrDesktopUnavailable)
		}
	}
	const desktopReadObjects, uoiName = 0x0001, 2
	handle, _, _ := procOpenInputDesktop.Call(0, 0, desktopReadObjects)
	if handle == 0 {
		return fmt.Errorf("%w: Windows input desktop unavailable", ErrDesktopUnavailable)
	}
	defer procCloseDesktop.Call(handle)
	var name [64]uint16
	var needed uint32
	ok, _, _ := procGetUserObjectInformation.Call(handle, uoiName, uintptr(unsafe.Pointer(&name[0])), uintptr(len(name)*2), uintptr(unsafe.Pointer(&needed)))
	if ok == 0 || windows.UTF16ToString(name[:]) != "Default" {
		return fmt.Errorf("%w: Windows secure desktop is active", ErrDesktopUnavailable)
	}
	return nil
}

func openAndReadAnonymousWindow(ctx context.Context, executable, profileDir, targetURL string, env []string, isSERP bool) (windowSnapshot, error) {
	return openAndReadZeroCDPWindow(ctx, executable, profileDir, anonymousWindowBrowserArgs(profileDir, targetURL), env, isSERP, false)
}

func openAndReadLoggedInWindow(ctx context.Context, executable, profileDir, targetURL string, env []string) (windowSnapshot, error) {
	return openAndReadZeroCDPWindow(ctx, executable, profileDir, loggedInWindowBrowserArgs(profileDir, targetURL), env, false, true)
}

func openAndReadZeroCDPWindow(ctx context.Context, executable, profileDir string, args, env []string, isSERP, keepExisting bool) (windowSnapshot, error) {
	browserCmd := exec.Command(executable, args...)
	browserCmd.Env = env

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

	select {
	case err := <-browserDone:
		if keepExisting && err == nil {
			handedOffToExisting = true
		} else {
			return windowSnapshot{}, fmt.Errorf("zero-CDP Windows browser exited early: %w", err)
		}
	case <-time.After(300 * time.Millisecond):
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
	// Pass profileDir so PowerShell locates the browser main process via its
	// --user-data-dir flag without reading browserCmd.Process across goroutines.
	escapedProfile := strings.ReplaceAll(profileDir, "'", "''")
	script := fmt.Sprintf("$ProfileDir = '%s'; $BudgetSecs = %s; $IsSerp = %s;\n%s",
		escapedProfile, strconv.FormatFloat(remaining, 'f', 1, 64), serpFlag, readWindowWindowsScript)
	readerCmd := exec.CommandContext(ctx, "powershell.exe", "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-Command", "-")
	readerCmd.Stdin = strings.NewReader(script)
	readerCmd.Env = env
	output, err := readerCmd.Output()
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && len(exitErr.Stderr) > 0 {
			return windowSnapshot{}, fmt.Errorf("read anonymous Windows window: %s", strings.TrimSpace(string(exitErr.Stderr)))
		}
		return windowSnapshot{}, fmt.Errorf("read anonymous Windows window: %w", err)
	}

	var reply struct {
		OK    bool           `json:"ok"`
		Error string         `json:"error"`
		Data  windowSnapshot `json:"data"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(output), &reply); err != nil {
		return windowSnapshot{}, fmt.Errorf("decode Windows window snapshot: %w", err)
	}
	if !reply.OK {
		if strings.Contains(reply.Error, "DESKTOP_UNAVAILABLE") {
			return windowSnapshot{}, fmt.Errorf("%w: %s", ErrDesktopUnavailable, reply.Error)
		}
		return windowSnapshot{}, errors.New(reply.Error)
	}
	return reply.Data, nil
}
