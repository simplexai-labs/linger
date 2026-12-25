//go:build windows

package main

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"syscall"

	"golang.org/x/sys/windows"
)

var (
	user32DLL                    = windows.NewLazySystemDLL("user32.dll")
	procAllowSetForegroundWindow = user32DLL.NewProc("AllowSetForegroundWindow")
)

const maxPointerReadBytes = 64 << 10

func statAttributesNoReparse(target string) (uint32, error) {
	name, err := windows.UTF16PtrFromString(target)
	if err != nil {
		return 0, err
	}
	handle, err := windows.CreateFile(
		name,
		windows.FILE_READ_ATTRIBUTES,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT,
		0,
	)
	if err != nil {
		return 0, err
	}
	defer windows.CloseHandle(handle)
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(handle, &info); err != nil {
		return 0, err
	}
	return info.FileAttributes, nil
}

func isRegularFileNoReparse(target string) bool {
	attrs, err := statAttributesNoReparse(target)
	if err != nil {
		return false
	}
	return attrs&windows.FILE_ATTRIBUTE_REPARSE_POINT == 0 &&
		attrs&windows.FILE_ATTRIBUTE_DIRECTORY == 0
}

func isDirectoryNoReparse(target string) bool {
	attrs, err := statAttributesNoReparse(target)
	if err != nil {
		return false
	}
	return attrs&windows.FILE_ATTRIBUTE_REPARSE_POINT == 0 &&
		attrs&windows.FILE_ATTRIBUTE_DIRECTORY != 0
}

func validateVersionedTargetNoReparse(versionDir, exePath string) bool {
	return isDirectoryNoReparse(versionDir) && isRegularFileNoReparse(exePath)
}

func readPointerNoReparse(pointerPath string) ([]byte, error) {
	name, err := windows.UTF16PtrFromString(pointerPath)
	if err != nil {
		return nil, err
	}
	handle, err := windows.CreateFile(
		name,
		windows.GENERIC_READ|windows.FILE_READ_ATTRIBUTES,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_FLAG_OPEN_REPARSE_POINT,
		0,
	)
	if err != nil {
		return nil, err
	}
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(handle, &info); err != nil {
		_ = windows.CloseHandle(handle)
		return nil, err
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 ||
		info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY != 0 {
		_ = windows.CloseHandle(handle)
		return nil, fmt.Errorf("unsafe pointer path: %s", pointerPath)
	}
	file := os.NewFile(uintptr(handle), pointerPath)
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxPointerReadBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxPointerReadBytes {
		return nil, fmt.Errorf("pointer exceeds %d bytes", maxPointerReadBytes)
	}
	return data, nil
}

func allowSetForegroundWindow(pid int) {
	if pid <= 0 {
		return
	}
	_, _, _ = procAllowSetForegroundWindow.Call(uintptr(uint32(pid)))
}

func executeLaunchPlan(plan launchPlan, stdin io.Reader, stdout, stderr io.Writer) error {
	if plan.mode == modeSyncPassthrough {
		return executeSyncPlan(plan, stdin, stdout, stderr)
	}
	return executeDetachedGUIPlan(plan)
}

func executeSyncPlan(plan launchPlan, stdin io.Reader, stdout, stderr io.Writer) error {
	cmd := exec.Command(plan.program, plan.args...)
	cmd.Env = plan.env
	if plan.workDir != "" {
		cmd.Dir = plan.workDir
	}
	cmd.Stdin = stdin
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: windows.CREATE_NO_WINDOW,
	}
	return cmd.Run()
}

func executeDetachedGUIPlan(plan launchPlan) error {
	cmd := exec.Command(plan.program, plan.args...)
	cmd.Env = plan.env
	if plan.workDir != "" {
		cmd.Dir = plan.workDir
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags: windows.CREATE_NEW_PROCESS_GROUP,
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	if cmd.Process != nil {
		allowSetForegroundWindow(cmd.Process.Pid)
		_ = cmd.Process.Release()
	}
	return nil
}
