package plugins

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os/exec"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/linger/mcpproxy"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/process"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/provider/native"
)

type stdioRPCSession struct {
	authorization string
	cmd           *exec.Cmd
	stdin         io.WriteCloser
	nextID        atomic.Int64
	frames        process.FrameWriter
	pendMu        sync.Mutex
	pending       map[int64]chan stdioRPCResult
	closed        chan struct{}
	reaped        chan struct{}
	stdout        io.ReadCloser
	once          sync.Once
}

var errConnectorSignIn = errors.New("connector sign-in required")

type stdioRPCResult struct {
	result json.RawMessage
	err    error
}

func startStdioMCPSession(ctx context.Context, execPath string, args []string, env map[string]string) (*stdioRPCSession, error) {
	s, err := startStdioRPC(ctx, execPath, args, env)
	if err != nil {
		return nil, err
	}
	initCtx, cancel := context.WithTimeout(ctx, defaultConnectorTimeout)
	defer cancel()
	initResult, err := s.call(initCtx, "initialize", mcpInitializeParams())
	if err != nil {
		_ = s.close()
		return nil, err
	}
	s.authorization = browserAuthorizationState(initResult)
	if err := s.write(initCtx, mcpRequest{Method: "notifications/initialized", Params: map[string]any{}}); err != nil {
		_ = s.close()
		return nil, err
	}
	return s, nil
}

// startStdioRPC owns only framing and child process cleanup. Protocol handshakes belong to callers.
func startStdioRPC(ctx context.Context, execPath string, args []string, env map[string]string) (*stdioRPCSession, error) {
	inv := native.NewInvocation(execPath, nil).WithEnvironment(env)
	cmd := exec.CommandContext(ctx, inv.Program, inv.Args(args...)...)
	cmd.Env = inv.Env
	cmd.Cancel = func() error { return process.Signal(cmd, syscall.SIGKILL) }

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, err
	}
	if err := process.Start(cmd); err != nil {
		_ = stdout.Close()
		_ = stdin.Close()
		return nil, err
	}
	s := &stdioRPCSession{
		cmd:     cmd,
		frames:  make(process.FrameWriter, 1),
		stdin:   stdin,
		stdout:  stdout,
		pending: map[int64]chan stdioRPCResult{},
		closed:  make(chan struct{}),
		reaped:  make(chan struct{}),
	}
	go s.readLoop()

	return s, nil
}

var errFrameTooLarge = errors.New("MCP response exceeds the frame size limit")

func (s *stdioRPCSession) readLoop() {
	readErr := errors.New("MCP stdio server closed")
	defer func() {
		s.stop()
		s.pendMu.Lock()
		for id, ch := range s.pending {
			ch <- stdioRPCResult{err: readErr}
			delete(s.pending, id)
		}
		s.pendMu.Unlock()
		// A server can close stdout before its caller drops the session.
		// The sole reader owns Wait and releases the whole process group.
		_ = s.cmd.Wait()
		// A close deadline belongs to its caller. Retain the OS handles until
		// the entire group exits so a later cleanup can observe completion.
		for delay := 10 * time.Millisecond; !process.WaitEmpty(s.cmd, 0); delay = min(2*delay, time.Second) {
			time.Sleep(delay)
		}
		process.Release(s.cmd)
		close(s.reaped)
	}()
	scanner := bufio.NewScanner(s.stdout)
	scanner.Buffer(make([]byte, 64*1024), maxMCPFrameBytes)
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 || line[0] != '{' {
			continue
		}
		frame, ok := decodeMCPResponse(line)
		if !ok {
			continue
		}
		s.pendMu.Lock()
		ch, ok := s.pending[frame.ID]
		if ok {
			delete(s.pending, frame.ID)
		}
		s.pendMu.Unlock()
		if !ok {
			continue
		}
		result, err := frame.result()
		if frame.Error != nil {
			// Stdio has no HTTP 401. Do not infer login state from error prose.
			var detail struct{ Code string }
			if json.Unmarshal(frame.Error.Data, &detail) == nil && detail.Code == "authentication_required" {
				err = errors.Join(errConnectorSignIn, err)
			}
		}
		ch <- stdioRPCResult{result: result, err: err}
	}
	if errors.Is(scanner.Err(), bufio.ErrTooLong) {
		readErr = errFrameTooLarge
	}
}

func (s *stdioRPCSession) write(ctx context.Context, request mcpRequest) error {
	payload, err := request.encode()
	if err != nil {
		return err
	}
	return s.frames.Write(ctx, s.stdin, append(payload, '\n'), s.stop)
}

func (s *stdioRPCSession) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	id := s.nextID.Add(1)
	ch := make(chan stdioRPCResult, 1)
	s.pendMu.Lock()
	select {
	case <-s.closed:
		s.pendMu.Unlock()
		return nil, errors.New("MCP stdio server is closed")
	default:
	}
	s.pending[id] = ch
	s.pendMu.Unlock()

	if err := s.write(ctx, mcpRequest{ID: id, Method: method, Params: params}); err != nil {
		s.pendMu.Lock()
		delete(s.pending, id)
		s.pendMu.Unlock()
		return nil, err
	}

	select {
	case res := <-ch:
		return res.result, res.err
	case <-ctx.Done():
		s.pendMu.Lock()
		delete(s.pending, id)
		s.pendMu.Unlock()
		return nil, ctx.Err()
	}
}

func (s *stdioRPCSession) stop() {
	s.once.Do(func() {
		close(s.closed)
		_ = process.Signal(s.cmd, syscall.SIGKILL)
		_ = s.stdout.Close()
		_ = s.stdin.Close()
	})
}

func (s *stdioRPCSession) close() error {
	s.stop()
	select {
	case <-s.reaped:
		return nil
	case <-time.After(2 * time.Second):
	}
	return mcpproxy.ErrCleanupUnconfirmed
}
