//go:build windows

package main

import (
	"io"
	"os/exec"
	"syscall"

	"golang.org/x/sys/windows"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/platform/winupdate"
)

var (
	user32DLL                    = windows.NewLazySystemDLL("user32.dll")
	procAllowSetForegroundWindow = user32DLL.NewProc("AllowSetForegroundWindow")
)

func isRegularFileNoReparse(target string) bool {
	return winupdate.IsRegularFileNoReparse(target)
}

func isDirectoryNoReparse(target string) bool {
	return winupdate.IsDirectoryNoReparse(target)
}

func validateVersionedTargetNoReparse(versionDir, exePath string) bool {
	return winupdate.ValidateVersionedTargetNoReparse(versionDir, exePath)
}

func readPointerNoReparse(pointerPath string) ([]byte, error) {
	return winupdate.ReadPointerNoReparse(pointerPath)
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
