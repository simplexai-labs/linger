//go:build windows

package winupdate

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/platform/winprocess"
	"golang.org/x/sys/windows"
)

const browserHostExe = "linger-computer-daemon.exe"

var browserExtensionOrigin = regexp.MustCompile("^chrome-extension://[a-p]{32}/$")

// StopBrowserHosts releases native messaging hosts launched by Chromium from
// this installation. Desktop's quit handler owns the usual Computer Daemon;
// a browser host is a separate process that can outlive Desktop.
func StopBrowserHosts(ctx context.Context, installDir string) (int, error) {
	installDir, err := validateLocalPath(installDir, "install directory")
	if err != nil {
		return 0, err
	}
	if err := verifyDirChainNoReparse(installDir); err != nil {
		return 0, err
	}
	target := filepath.Join(installDir, "resources", "computer", browserHostExe)
	if _, err := os.Stat(target); errors.Is(err, os.ErrNotExist) {
		return 0, nil
	} else if err != nil {
		return 0, err
	}
	snapshot, err := winprocess.Snapshot(false)
	if err != nil {
		return 0, err
	}

	stopped := 0
	var failures []error
	for _, process := range snapshot.Processes {
		if err := ctx.Err(); err != nil {
			return stopped, errors.Join(append(failures, err)...)
		}
		if process.Created == "" || !strings.EqualFold(process.Name, browserHostExe) || !isBrowserHostCommand(process.Command, target) {
			continue
		}
		didStop, err := stopBrowserHost(ctx, process, target)
		if err != nil {
			failures = append(failures, fmt.Errorf("stop browser host PID %d: %w", process.PID, err))
		}
		if didStop {
			stopped++
		}
	}
	return stopped, errors.Join(failures...)
}

func isBrowserHostCommand(command, target string) bool {
	args, err := windows.DecomposeCommandLine(command)
	return err == nil && len(args) >= 2 &&
		strings.EqualFold(filepath.Clean(args[0]), target) &&
		browserExtensionOrigin.MatchString(args[1])
}

func stopBrowserHost(ctx context.Context, process winprocess.ProcessEntry, target string) (bool, error) {
	identity := winprocess.Identity{PID: process.PID, ProcessGroupID: process.PID, StartTime: "windows:" + process.Created}
	handle, actual, err := winprocess.OpenMatching(identity, 0)
	if err != nil || actual == nil {
		return false, err
	}
	defer windows.CloseHandle(handle)

	// A process can advertise an arbitrary argv[0]. Verify the actual image
	// while holding the generation-checked, current-user process handle.
	image := make([]uint16, windows.MAX_LONG_PATH)
	size := uint32(len(image))
	if err := windows.QueryFullProcessImageName(handle, 0, &image[0], &size); err != nil {
		return false, err
	}
	if !strings.EqualFold(filepath.Clean(windows.UTF16ToString(image[:size])), target) {
		return false, nil
	}
	if err := winprocess.Terminate(ctx, identity); err != nil {
		return false, err
	}
	return true, nil
}
