package process

import (
	"context"

	"errors"
	"io"
	"os"
	"testing"
	"time"
)

func TestFrameWriterCancellationInterruptsBlockedPipe(t *testing.T) {
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	defer reader.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	slot := make(FrameWriter, 1)
	done := make(chan error, 1)
	go func() { done <- slot.Write(ctx, writer, make([]byte, 4<<20), func() { _ = writer.Close() }) }()

	// Wait for actual pipe traffic, then stop draining the oversized frame.
	if _, err := io.ReadFull(reader, make([]byte, 1)); err != nil {
		t.Fatal(err)
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("blocked write returned %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("cancellation did not interrupt the blocked pipe write")
	}
}

func TestFrameWriterQueuedCancellationPreservesPipe(t *testing.T) {
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	defer reader.Close()
	ctx, cancel := context.WithCancel(t.Context())
	slot := make(FrameWriter, 1)
	slot <- struct{}{}
	cancel()
	if err := slot.Write(ctx, writer, []byte("queued"), func() { _ = writer.Close() }); !errors.Is(err, context.Canceled) {
		t.Fatalf("queued write returned %v", err)
	}
	<-slot
	if err := slot.Write(t.Context(), writer, []byte("next"), func() { _ = writer.Close() }); err != nil {
		t.Fatal(err)
	}
	var buf [4]byte
	if _, err := io.ReadFull(reader, buf[:]); err != nil || string(buf[:]) != "next" {
		t.Fatalf("next frame = %q, err=%v", buf, err)
	}
}

type shortFrameWriter struct{}

func (shortFrameWriter) Write([]byte) (int, error) { return 1, nil }

func TestFrameWriterRetiresShortWrite(t *testing.T) {
	retired := false
	err := make(FrameWriter, 1).Write(t.Context(), shortFrameWriter{}, []byte("frame"), func() { retired = true })
	if !errors.Is(err, io.ErrShortWrite) || !retired {
		t.Fatalf("short write: retired=%v error=%v", retired, err)
	}
}
