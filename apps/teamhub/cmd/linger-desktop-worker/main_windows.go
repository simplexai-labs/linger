//go:build windows

package main

import (
	"context"
	"flag"
	"fmt"
	"os"

	"github.com/simplexai-labs/linger/apps/teamhub/internal/privhelper/winhelper"
)

func main() {
	pipeName := flag.String("pipe", "", "SYSTEM-only worker Named Pipe path")
	flag.Parse()
	if *pipeName == "" {
		fmt.Fprintln(os.Stderr, "linger-desktop-worker: --pipe is required")
		os.Exit(2)
	}
	if err := winhelper.RunDesktopWorker(context.Background(), *pipeName); err != nil {
		fmt.Fprintf(os.Stderr, "linger-desktop-worker: %v\n", err)
		os.Exit(1)
	}
}
