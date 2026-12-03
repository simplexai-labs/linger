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
	stepcodeExitWait  = 3 * time.Second
	stepcodeTermWait  = time.Second
	stepcodeGroupWait = 3 * time.Second
	stepcodePipeDrain = time.Second
)

type stepcodeProcess struct {
	cmd        *exec.Cmd
	stdin      *os.File
	stdout     *os.File
	conn       *stepcodeConn
	exited     chan struct{}
	waitErr    error
	cancel     context.CancelFunc
	stderr     *errorTail
	stopOnce   sync.Once
	stopDone   chan struct{}
	stopOK     bool
	release    func() error
	sessionDir string
}

func startStepcodeProcess(ctx context.Context, inv Invocation, dir, sessionDir string) (*stepcodeProcess, error) {
	if inv.Env == nil {
		return nil, errors.New("Stepcode requires an explicit child environment")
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
	cmd.WaitDelay = stepcodePipeDrain
	stderr := newErrorTail(nil, helperStderrTail)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdinRead, stdoutWrite, stderr
	if err := process.Start(cmd); err != nil {
		cancel()
		closePipes()
		return nil, fmt.Errorf("Stepcode could not be started: %w", ExplainExecError(err))
	}
	_ = stdinRead.Close()
	_ = stdoutWrite.Close()
	proc := &stepcodeProcess{
		cmd: cmd, stdin: stdinWrite, stdout: stdoutRead,
		exited: make(chan struct{}), cancel: cancel, stderr: stderr,
		stopDone: make(chan struct{}), sessionDir: sessionDir,
	}
	proc.conn = newStepcodeConn(stdinWrite)
	proc.conn.onDisconnect = func() { proc.cancel() }
	go func() {
		proc.waitErr = cmd.Wait()
		close(proc.exited)
		proc.conn.closeWithError(errors.New("Stepcode process exited"))
	}()
	go proc.conn.serve(stdoutRead)
	if ctx.Err() != nil {
		proc.stop()
		return nil, ctx.Err()
	}
	return proc, nil
}

func (p *stepcodeProcess) stop() bool {
	p.stopOnce.Do(func() {
		go func() { _ = p.stdin.Close() }()
		if !stepcodeWait(p.exited, stepcodeExitWait) {
			_ = process.Signal(p.cmd, syscall.SIGTERM)
			if !stepcodeWait(p.exited, stepcodeTermWait) {
				_ = process.Signal(p.cmd, syscall.SIGKILL)
				<-p.exited
			}
		}
		if !process.WaitEmpty(p.cmd, 100*time.Millisecond) {
			_ = process.Signal(p.cmd, syscall.SIGKILL)
		}
		p.stopOK = process.WaitEmpty(p.cmd, stepcodeGroupWait)
		if !stepcodeWait(p.conn.closed, stepcodePipeDrain) {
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

func stepcodeWait(channel <-chan struct{}, timeout time.Duration) bool {
	select {
	case <-channel:
		return true
	case <-time.After(timeout):
		return false
	}
}

func (p *stepcodeProcess) stderrTail() string {
	if p == nil || p.stderr == nil {
		return ""
	}
	return p.stderr.Tail()
}

func (p *stepcodeProcess) logRuntimeLaunch(logger *slog.Logger) {
	if logger != nil {
		logRuntimeLaunch(logger, "stepcode", stepcodeProtocol, p.cmd)
	}
}
