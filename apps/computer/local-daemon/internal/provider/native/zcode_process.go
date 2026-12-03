package native

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"time"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/process"
)

const (
	zcodeExitWait  = 3 * time.Second
	zcodeTermWait  = time.Second
	zcodeGroupWait = 3 * time.Second
	zcodePipeDrain = time.Second
)

type zcodeProcess struct {
	cmd      *exec.Cmd
	stdin    *os.File
	stdout   *os.File
	conn     *zcodeConn
	exited   chan struct{}
	waitErr  error
	cancel   context.CancelFunc
	stderr   *errorTail
	handle   func(zcodeFrame) error
	stopOnce sync.Once
	stopDone chan struct{}
	stopOK   bool
	release  func() error
}

func startZCodeProcess(ctx context.Context, inv Invocation, dir string) (*zcodeProcess, error) {
	if inv.Env == nil {
		return nil, errors.New("ZCode requires an explicit child environment")
	}
	stdinRead, stdinWrite, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	stdoutRead, stdoutWrite, err := os.Pipe()
	if err != nil {
		_ = stdinRead.Close()
		_ = stdinWrite.Close()
		return nil, err
	}
	closePipes := func() {
		_ = stdinRead.Close()
		_ = stdinWrite.Close()
		_ = stdoutRead.Close()
		_ = stdoutWrite.Close()
	}
	procCtx, cancel := context.WithCancel(context.Background())
	cmd := ownedCommand(procCtx, inv)
	cmd.Dir = dir
	cmd.WaitDelay = zcodePipeDrain
	stderr := newErrorTail(nil, helperStderrTail)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdinRead, stdoutWrite, stderr
	if err := process.Start(cmd); err != nil {
		cancel()
		closePipes()
		return nil, fmt.Errorf("ZCode could not be started: %w", ExplainExecError(err))
	}

	_ = stdinRead.Close()
	_ = stdoutWrite.Close()
	proc := &zcodeProcess{
		cmd: cmd, stdin: stdinWrite, stdout: stdoutRead,
		exited: make(chan struct{}), cancel: cancel, stderr: stderr,
		stopDone: make(chan struct{}),
	}
	proc.conn = newZCodeConn(stdinWrite, nil)
	go func() {
		proc.waitErr = cmd.Wait()
		close(proc.exited)
		proc.conn.closeWithError(errZCodeClosed)
	}()
	go proc.conn.serve(stdoutRead)
	if ctx.Err() != nil {
		proc.stop()
		return nil, ctx.Err()
	}
	return proc, nil
}

func (p *zcodeProcess) stop() bool {
	p.stopOnce.Do(func() {
		go func() { _ = p.stdin.Close() }()
		if !zcodeWait(p.exited, zcodeExitWait) {
			_ = process.Signal(p.cmd, syscall.SIGTERM)
			if !zcodeWait(p.exited, zcodeTermWait) {
				_ = process.Signal(p.cmd, syscall.SIGKILL)
				<-p.exited
			}
		}
		if !process.WaitEmpty(p.cmd, 100*time.Millisecond) {
			_ = process.Signal(p.cmd, syscall.SIGKILL)
		}
		p.stopOK = process.WaitEmpty(p.cmd, zcodeGroupWait)
		if !zcodeWait(p.conn.closed, zcodePipeDrain) {
			go func() { _ = p.stdout.Close() }()
		}
		if p.stopOK {
			p.cancel()
			process.Release(p.cmd)
			if p.release != nil {
				_ = p.release()
			}
		}
		close(p.stopDone)
	})
	<-p.stopDone
	return p.stopOK
}

func zcodeWait(channel <-chan struct{}, timeout time.Duration) bool {
	select {
	case <-channel:
		return true
	case <-time.After(timeout):
		return false
	}
}

func (p *zcodeProcess) stderrTail() string {
	if p == nil || p.stderr == nil {
		return ""
	}
	return p.stderr.Tail()
}

func (p *zcodeProcess) logRuntimeLaunch(logger *slog.Logger) {
	if logger != nil {
		logRuntimeLaunch(logger, "zcode", zcodeProtocol, p.cmd)
	}
}
