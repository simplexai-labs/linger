//go:build !windows

package main

import (
	"io"
	"os"
	"os/exec"
)

func isRegularFileNoReparse(target string) bool {
	info, err := os.Lstat(target)
	return err == nil && info.Mode().IsRegular()
}

func isDirectoryNoReparse(target string) bool {
	info, err := os.Lstat(target)
	return err == nil && info.IsDir() && info.Mode()&os.ModeSymlink == 0
}

func validateVersionedTargetNoReparse(versionDir, exePath string) bool {
	return isDirectoryNoReparse(versionDir) && isRegularFileNoReparse(exePath)
}

func readPointerNoReparse(pointerPath string) ([]byte, error) {
	return os.ReadFile(pointerPath)
}

func executeLaunchPlan(plan launchPlan, stdin io.Reader, stdout, stderr io.Writer) error {
	cmd := exec.Command(plan.program, plan.args...)
	cmd.Env = plan.env
	if plan.workDir != "" {
		cmd.Dir = plan.workDir
	}
	if plan.mode == modeSyncPassthrough {
		cmd.Stdin = stdin
		cmd.Stdout = stdout
		cmd.Stderr = stderr
		return cmd.Run()
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	if cmd.Process != nil {
		_ = cmd.Process.Release()
	}
	return nil
}
