//go:build !darwin && !linux

package localtools

import (
	"context"
	"runtime"
)

func (b *takeoverBridge) runPrivilegedExec(
	_ context.Context,
	_ []string,
	_ string,
	_ bool,
	password []byte,
) privilegedExecResponse {
	clear(password)
	runtime.KeepAlive(password)
	return privilegedExecResponse{
		Outcome:      "unsupported_platform",
		ExitCode:     1,
		ErrorCode:    "UNSUPPORTED_PLATFORM",
		ErrorMessage: "Privileged command execution is only supported on macOS and Linux",
	}
}
