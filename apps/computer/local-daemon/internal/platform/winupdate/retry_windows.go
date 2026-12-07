//go:build windows

package winupdate

import (
	"fmt"
	"path/filepath"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

func askToReleaseInstall(installDir string) bool {
	message := "Windows could not move the existing Linger installation. No update has been installed."
	if candidates := runningLingerImages(installDir); len(candidates) != 0 {
		message += "\n\nThese processes are running from this installation and may be keeping files open:\n" + strings.Join(candidates, "\n")
	}
	message += "\n\nLet running tasks finish. Close other Linger windows and any terminals open in the installation folder, then select Retry. Cancel reopens the old version."
	const (
		retryCancelWarning = 0x5 | 0x30 | 0x100 | 0x10000 // MB_RETRYCANCEL, MB_ICONWARNING, MB_DEFBUTTON2, MB_SETFOREGROUND
		idRetry            = 4
	)
	return updateMessageBox("Linger update blocked", message, retryCancelWarning) == idRetry
}

// These are observations, not lock ownership. Check only known image names
// and require their full executable path to be inside this installation.
// Do not inspect process arguments, open process-control handles, or stop them.
func runningLingerImages(installDir string) []string {
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil
	}
	defer windows.CloseHandle(snapshot)

	entry := windows.ProcessEntry32{Size: uint32(unsafe.Sizeof(windows.ProcessEntry32{}))}
	var candidates []string
	var image [32768]uint16
	for err = windows.Process32First(snapshot, &entry); err == nil; err = windows.Process32Next(snapshot, &entry) {
		name := windows.UTF16ToString(entry.ExeFile[:])
		switch strings.ToLower(name) {
		case "linger.exe", "linger-computer-daemon.exe", "cua-driver.exe", "teamhub.exe":
		default:
			continue
		}
		handle, openErr := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, entry.ProcessID)
		if openErr != nil {
			continue
		}
		size := uint32(len(image))
		queryErr := windows.QueryFullProcessImageName(handle, 0, &image[0], &size)
		_ = windows.CloseHandle(handle)
		if queryErr != nil || size == 0 {
			continue
		}
		fullPath := filepath.Clean(windows.UTF16ToString(image[:size]))
		if !pathWithin(fullPath, installDir) || !strings.EqualFold(filepath.Base(fullPath), name) {
			continue
		}
		candidates = append(candidates, fmt.Sprintf("%s (PID %d)", name, entry.ProcessID))
		if len(candidates) == 8 {
			break
		}
	}
	return candidates
}

func sameFileIdentity(a, b windows.ByHandleFileInformation) bool {
	return a.VolumeSerialNumber == b.VolumeSerialNumber && a.FileIndexHigh == b.FileIndexHigh && a.FileIndexLow == b.FileIndexLow
}
