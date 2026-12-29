//go:build windows

package resources

import (
	"testing"

	"golang.org/x/sys/windows"
)

func TestWindowsProcessTimesAndAccess(t *testing.T) {
	if ticks(windows.Filetime{HighDateTime: 1, LowDateTime: 2}) != 1<<32+2 {
		t.Fatal("truncated birth time")
	}
	if failureReason(windows.ERROR_ACCESS_DENIED) != "permission_denied" {
		t.Fatal("lost access denial")
	}
}
