//go:build linux

package localtools

import (
	"context"
	"time"
)

func (b *takeoverBridge) shouldRunSudoInBackgroundSession(string) bool {
	return false
}

func (b *takeoverBridge) runPrivilegedExecDarwinBackground(
	_ context.Context,
	started time.Time,
	_ string,
	_ []string,
	_ string,
	_ *askpassSession,
	_ *byteSecretScrubber,
	_ *byteSecretScrubber,
) privilegedExecResponse {
	return privilegedExecResponse{
		Outcome:      "exec_failed",
		ExitCode:     1,
		DurationMS:   time.Since(started).Milliseconds(),
		ErrorCode:    "EXEC_START_FAILED",
		ErrorMessage: "Background launchd session is only supported on macOS",
	}
}
