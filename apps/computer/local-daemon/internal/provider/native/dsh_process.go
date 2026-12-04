package native

import (
	"context"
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
	dshExitWait  = 3 * time.Second
	dshTermWait  = time.Second
	dshGroupWait = 3 * time.Second
	dshPipeDrain = time.Second
)

// dshProcess owns one `dsh --profile <profile>` ACP child. It deliberately
// reuses acpConn but not Antigravity's argv, hooks, transcript, or residency.
type dshProcess struct {
	cmd      *exec.Cmd
	stdin    *os.File
	stdout   *os.File
	conn     *acpConn
	exited   chan struct{}
	waitErr  error
	cancel   context.CancelFunc
	stderr   *errorTail
	handleMu sync.RWMutex
	handle   func(acpFrame)
	stopOnce sync.Once
	stopDone chan struct{}
	stopOK   bool
}

func startDSHProcess(inv Invocation, dir string) (*dshProcess, error) {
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
	procCtx, cancel := context.WithCancel(context.Background())
	cmd := ownedCommand(procCtx, inv)
	cmd.Dir = dir
	cmd.WaitDelay = dshPipeDrain
	stderr := newErrorTail(nil, helperStderrTail)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdinRead, stdoutWrite, stderr
	if err := process.Start(cmd); err != nil {
		cancel()
		_ = stdinRead.Close()
		_ = stdinWrite.Close()
		_ = stdoutRead.Close()
		_ = stdoutWrite.Close()
		return nil, fmt.Errorf("DSH could not be started: %w", ExplainExecError(err))
	}
	_ = stdinRead.Close()
	_ = stdoutWrite.Close()
	p := &dshProcess{
		cmd: cmd, stdin: stdinWrite, stdout: stdoutRead,
		exited: make(chan struct{}), cancel: cancel, stderr: stderr,
		stopDone: make(chan struct{}),
	}
	p.conn = newACPConn(stdinWrite, p.handleFrame)
	go func() {
		p.waitErr = cmd.Wait()
		close(p.exited)
	}()
	go p.conn.serve(stdoutRead)
	return p, nil
}

func (p *dshProcess) handleFrame(frame acpFrame) {
	p.handleMu.RLock()
	handle := p.handle
	p.handleMu.RUnlock()
	if handle != nil {
		handle(frame)
		return
	}
	if len(frame.ID) > 0 {
		_ = p.conn.respondError(frame.ID, -32601, "no active DSH turn")
	}
}

func (p *dshProcess) setHandle(handle func(acpFrame)) {
	p.handleMu.Lock()
	p.handle = handle
	p.handleMu.Unlock()
}

func (p *dshProcess) alive() bool {
	return !acpDone(p.conn.closed) && !acpDone(p.exited)
}

func (p *dshProcess) stop() bool {
	p.stopOnce.Do(func() {
		go func() { _ = p.stdin.Close() }()
		if !acpWait(p.exited, dshExitWait) {
			_ = process.Signal(p.cmd, syscall.SIGTERM)
			if !acpWait(p.exited, dshTermWait) {
				_ = process.Signal(p.cmd, syscall.SIGKILL)
				<-p.exited
			}
		}
		if !process.WaitEmpty(p.cmd, 100*time.Millisecond) {
			_ = process.Signal(p.cmd, syscall.SIGKILL)
		}
		p.stopOK = process.WaitEmpty(p.cmd, dshGroupWait)
		if !acpWait(p.conn.closed, dshPipeDrain) {
			go func() { _ = p.stdout.Close() }()
		}
		if p.stopOK {
			p.cancel()
			process.Release(p.cmd)
		}
		close(p.stopDone)
	})
	<-p.stopDone
	return p.stopOK
}

func environmentMap(env map[string]string) map[string]string {
	out := make(map[string]string, len(env))
	for key, value := range env {
		out[key] = value
	}
	return out
}

func (p *dshProcess) stderrTail() string {
	if p == nil || p.stderr == nil {
		return ""
	}
	return p.stderr.Tail()
}

func (p *dshProcess) logRuntimeLaunch(logger *slog.Logger) {
	if logger == nil {
		return
	}
	logRuntimeLaunch(logger, "dsh", "acp", p.cmd)
}
