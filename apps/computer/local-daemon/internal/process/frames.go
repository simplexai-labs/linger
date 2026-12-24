package process

import (
	"context"
	"io"
)

// FrameWriter serializes complete frames on a child pipe. A canceled queued
// write leaves the stream intact. A partial write must retire the pipe.
type FrameWriter chan struct{}

// Write sends a single frame, interrupting a stalled child on cancellation.
func (slot FrameWriter) Write(ctx context.Context, w io.Writer, frame []byte) error {
	select {
	case slot <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { <-slot }()
	if err := ctx.Err(); err != nil {
		return err
	}
	pipe, _ := w.(io.Closer)
	closePipe := func() {
		if pipe != nil {
			_ = pipe.Close()
		}
	}
	stop := context.AfterFunc(ctx, closePipe)
	n, err := w.Write(frame)
	if !stop() {
		return ctx.Err()
	}
	if n != len(frame) {
		closePipe()
		if err == nil {
			return io.ErrShortWrite
		}
	}
	return err
}
