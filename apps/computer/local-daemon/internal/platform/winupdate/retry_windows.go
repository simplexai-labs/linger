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

// retrySnapshot records the installation and staging in that order. Directory
// identity survives an in-place upgrade, so also record both Linger.exe files.
type retrySnapshot struct {
	directories [2]windows.ByHandleFileInformation
	executables [2]windows.ByHandleFileInformation
}

func captureRetrySnapshot(installDir, stagedDir string) (retrySnapshot, error) {
	var snapshot retrySnapshot
	for i, dir := range [...]string{installDir, stagedDir} {
		directory, err := statNoReparse(dir)
		if err != nil {
			return retrySnapshot{}, err
		}
		const pathType = windows.FILE_ATTRIBUTE_DIRECTORY | windows.FILE_ATTRIBUTE_REPARSE_POINT
		if directory.FileAttributes&pathType != windows.FILE_ATTRIBUTE_DIRECTORY {
			return retrySnapshot{}, fmt.Errorf("expected a non-reparse directory: %s", dir)
		}

		exePath := filepath.Join(dir, "Linger.exe")
		executable, err := statNoReparse(exePath)
		if err != nil {
			return retrySnapshot{}, err
		}
		if executable.FileAttributes&pathType != 0 {
			return retrySnapshot{}, fmt.Errorf("expected a non-reparse executable: %s", exePath)
		}
		snapshot.directories[i] = directory
		snapshot.executables[i] = executable
	}
	return snapshot, nil
}

func (before retrySnapshot) matches(after retrySnapshot) bool {
	for i, directory := range before.directories {
		exe, nextExe := before.executables[i], after.executables[i]
		if !sameFileIdentity(directory, after.directories[i]) || !sameFileIdentity(exe, nextExe) ||
			exe.FileSizeHigh != nextExe.FileSizeHigh || exe.FileSizeLow != nextExe.FileSizeLow ||
			exe.LastWriteTime != nextExe.LastWriteTime {
			return false
		}
	}
	return true
}

func sameFileIdentity(a, b windows.ByHandleFileInformation) bool {
	return a.VolumeSerialNumber == b.VolumeSerialNumber && a.FileIndexHigh == b.FileIndexHigh && a.FileIndexLow == b.FileIndexLow
}
