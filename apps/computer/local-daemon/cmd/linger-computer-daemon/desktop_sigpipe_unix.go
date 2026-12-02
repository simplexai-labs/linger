//go:build unix

package main

import (
	"os"
	"os/signal"
	"syscall"
)

// absorbDesktopSIGPIPE registers Go signal notification for SIGPIPE so writing
// to Desktop's closed stdout or stderr pipe after an unexpected Desktop crash
// returns EPIPE instead of killing the Daemon before crash cleanup and
// deferred shutdown finish. Using signal.Notify instead of signal.Ignore keeps
// SIGPIPE at SIG_DFL across execve for child processes.
func absorbDesktopSIGPIPE() func() {
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, syscall.SIGPIPE)
	return func() {
		signal.Stop(ch)
	}
}
