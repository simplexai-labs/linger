//go:build !windows

package main

import "testing"

func verifyWindowsActCtxLongPathAware(t *testing.T, exePath string) {
	t.Helper()
}
