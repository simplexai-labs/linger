//go:build windows

package native

import (
	"testing"
	"time"
)

func waitForPIDGone(t *testing.T, _ int, _ time.Duration) {
	t.Helper()
}
