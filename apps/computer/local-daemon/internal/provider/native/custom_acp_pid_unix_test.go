//go:build !windows

package native

import (
	"syscall"
	"testing"
	"time"
)

func waitForPIDGone(t *testing.T, pid int, timeout time.Duration) {
	t.Helper()
	if pid <= 0 {
		return
	}
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if err := syscall.Kill(pid, 0); err != nil {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("child pid %d is still alive after teardown", pid)
}
