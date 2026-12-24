package process

import (
	"context"
	"io"
)

// FrameWriter serializes complete frames on a child pipe. A canceled queued
// write leaves the stream intact. A partial write must retire the pipe.
type FrameWriter chan struct{}

// Write sends a single frame, interrupting a stalled child on cancellation.
func (slot FrameWriter) Write(ctx context.Context, w io.Writer, frame []byte, retire func()) error {
	select {
	case slot <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { <-slot }()
	if err := ctx.Err(); err != nil {
		return err
	}
	// A partial frame poisons the stream. Retire its owner before admitting
	// another writer, including when cancellation races a successful write.
	done := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		retire()
		close(done)
	})
	n, err := w.Write(frame)
	if !stop() {
		<-done
		return ctx.Err()
	}
	if n != len(frame) && err == nil {
		err = io.ErrShortWrite
	}
	if err != nil {
		retire()
	}
	return err
}
