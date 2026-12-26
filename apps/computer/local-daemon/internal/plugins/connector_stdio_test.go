package plugins

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/process"
)

func TestStdioDeadlineInterruptsBlockedWrite(t *testing.T) {
	r, w := io.Pipe()
	defer func() { _ = r.Close() }()
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	s := &stdioRPCSession{stdin: w, stdout: r, frames: make(process.FrameWriter, 1), closed: make(chan struct{}), pending: map[int64]chan stdioRPCResult{}}
	done := make(chan error, 1)
	go func() { _, err := s.call(ctx, "tools/list", nil); done <- err }()
	select {
	case err := <-done:
		bridge := &connectorBridgeServer{stdioSession: s}
		if bridge.liveStdioLocked() != nil {
			t.Fatal("blocked writer left a reusable session")
		}
		if !errors.Is(err, context.DeadlineExceeded) || len(s.pending) != 0 {
			t.Fatalf("pending request: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("blocked after cancellation")
	}
}

func TestOversizedStdioReplyRetainsAmbiguousOutcome(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX fixture")
	}
	path := filepath.Join(t.TempDir(), "oversize")
	if err := os.WriteFile(path, []byte("#!/bin/sh\nread -r line\nprintf '%2200000s\\n' x\n"), 0700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	session, err := startStdioRPC(ctx, path, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = session.close() }()
	_, err = toolResult(session.call(ctx, "tools/call", nil))
	if !errors.Is(err, errOutcomeUnknown) || !errors.Is(err, errFrameTooLarge) {
		t.Fatalf("unexpected failure: %v", err)
	}
}
