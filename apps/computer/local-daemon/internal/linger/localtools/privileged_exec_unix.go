//go:build darwin || linux

package localtools

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

const (
	defaultUnixSudoPath          = "/usr/bin/sudo"
	defaultPrivilegedExecPath    = "/usr/sbin:/usr/bin:/sbin:/bin"
	privilegedExecTimeoutGrace   = 500 * time.Millisecond
	privilegedExecTermBeforeKill = 150 * time.Millisecond
)

var defaultPrivilegedExecPathDirs = []string{"/usr/sbin", "/usr/bin", "/sbin", "/bin"}

func (b *takeoverBridge) sudoBinaryPath() string {
	if b != nil && b.privilegedExecSudoPath != "" {
		return b.privilegedExecSudoPath
	}
	return defaultUnixSudoPath
}

func (b *takeoverBridge) lookupHostEnv(key string) (string, bool) {
	if b != nil && b.manager != nil && len(b.manager.options.Environment) > 0 {
		val, ok := b.manager.options.Environment[key]
		return val, ok && val != ""
	}
	val, ok := os.LookupEnv(key)
	return val, ok && val != ""
}

func (b *takeoverBridge) sanitizedPrivilegedEnv(askpassPath string) []string {
	out := []string{
		"PATH=" + defaultPrivilegedExecPath,
		"TERM=dumb",
		"LC_ALL=C",
		"LANG=C",
	}
	for _, key := range []string{"HOME", "USER", "LOGNAME"} {
		if val, ok := b.lookupHostEnv(key); ok {
			out = append(out, key+"="+val)
		}
	}
	if askpassPath != "" {
		out = append(out, "SUDO_ASKPASS="+askpassPath)
	}
	return out
}

// resolveSanitizedExecutable resolves non-absolute executable names strictly
// against /usr/sbin:/usr/bin:/sbin:/bin so ambient daemon PATH entries can
// never hijack requires_password=false command execution.
func resolveSanitizedExecutable(name string) (string, error) {
	if strings.ContainsRune(name, '/') {
		if !filepath.IsAbs(name) {
			return "", errors.New("executable path must be absolute or a bare system command name")
		}
		info, err := os.Stat(name)
		if err != nil || info.IsDir() || info.Mode()&0o111 == 0 {
			return "", errors.New("executable not found or not executable")
		}
		return name, nil
	}
	for _, dir := range defaultPrivilegedExecPathDirs {
		candidate := filepath.Join(dir, name)
		info, err := os.Stat(candidate)
		if err == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
			return candidate, nil
		}
	}
	return "", fmt.Errorf("executable %q not found in sanitized system PATH", name)
}

func posixSingleQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", `'\''`) + "'"
}

func fileExists(filePath string) bool {
	if filePath == "" {
		return false
	}
	_, err := os.Stat(filePath)
	return err == nil
}

// askpassSession isolates sudo password delivery from child stdin/stderr using
// a private 0700 directory containing a 0600 FIFO and a secret-free one-shot
// SUDO_ASKPASS script.
//
// Invariants:
//  1. Password bytes never touch disk; they stay in daemon RAM and flow directly
//     through the kernel FIFO buffer only when sudo actually invokes SUDO_ASKPASS.
//  2. Child stdin is always /dev/null (cmd.Stdin = nil), so NOPASSWD sudo rules
//     never expose secret bytes to the target command.
//  3. On wrong password (default passwd_tries >= 2), sudo invokes SUDO_ASKPASS a
//     second time; the helper marks retryPath and exits 1 immediately so the
//     daemon classifies auth_failed structurally without English prose matching.
type askpassSession struct {
	dir        string
	scriptPath string
	fifoPath   string
	retryPath  string
	done       atomic.Bool
	wg         sync.WaitGroup
}

func startAskpassSession(password []byte) (*askpassSession, error) {
	dir, err := os.MkdirTemp("", "linger-pe-*")
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		_ = os.RemoveAll(dir)
		return nil, err
	}
	fifoPath := filepath.Join(dir, "pass.fifo")
	servedPath := filepath.Join(dir, "served")
	retryPath := filepath.Join(dir, "retry")
	scriptPath := filepath.Join(dir, "askpass")

	if err := syscall.Mkfifo(fifoPath, 0o600); err != nil {
		_ = os.RemoveAll(dir)
		return nil, err
	}

	script := fmt.Sprintf("#!/bin/sh\nif [ -e %s ]; then\n  : > %s\n  exit 1\nfi\n: > %s\nexec /bin/cat %s\n",
		posixSingleQuote(servedPath),
		posixSingleQuote(retryPath),
		posixSingleQuote(servedPath),
		posixSingleQuote(fifoPath),
	)
	if err := os.WriteFile(scriptPath, []byte(script), 0o700); err != nil {
		_ = os.RemoveAll(dir)
		return nil, err
	}

	sess := &askpassSession{
		dir:        dir,
		scriptPath: scriptPath,
		fifoPath:   fifoPath,
		retryPath:  retryPath,
	}

	// Copy password into a dedicated mutable line buffer so the caller can zero
	// its own slice immediately once Cleanup completes (or after write).
	lineBuf := make([]byte, len(password)+1)
	copy(lineBuf, password)
	lineBuf[len(password)] = '\n'
	clear(password)
	runtime.KeepAlive(password)

	sess.wg.Add(1)
	go func() {
		defer sess.wg.Done()
		defer func() {
			clear(lineBuf)
			runtime.KeepAlive(lineBuf)
		}()
		// Use raw blocking POSIX syscalls for the FIFO so Go's runtime netpoller
		// (kqueue on Darwin) is never attached to a named pipe fd.
		var fd int
		for {
			if sess.done.Load() {
				return
			}
			var openErr error
			fd, openErr = syscall.Open(fifoPath, syscall.O_WRONLY|syscall.O_CLOEXEC, 0)
			if errors.Is(openErr, syscall.EINTR) {
				continue
			}
			if openErr != nil {
				return
			}
			break
		}
		defer func() { _ = syscall.Close(fd) }()
		if sess.done.Load() {
			return
		}
		remaining := lineBuf
		for len(remaining) > 0 {
			n, writeErr := syscall.Write(fd, remaining)
			if errors.Is(writeErr, syscall.EINTR) {
				continue
			}
			if n > 0 {
				remaining = remaining[n:]
			}
			if writeErr != nil {
				return
			}
		}
	}()

	return sess, nil
}

func (s *askpassSession) AuthRejected() bool {
	return s != nil && fileExists(s.retryPath)
}

func (s *askpassSession) Cleanup() {
	if s == nil {
		return
	}
	s.done.Store(true)
	// Keep the read end open until AFTER s.wg.Wait() completes so a writer
	// goroutine that races into syscall.Open(O_WRONLY) always sees an active
	// reader, unblocks immediately, observes s.done==true, and zeroes lineBuf.
	if fd, err := syscall.Open(s.fifoPath, syscall.O_RDONLY|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0); err == nil {
		defer func() { _ = syscall.Close(fd) }()
	}
	s.wg.Wait()
	_ = os.RemoveAll(s.dir)
}

func finalizePrivilegedExecResponse(
	started time.Time,
	stdoutBuf *boundedScrubbedBuffer,
	stderrBuf *boundedScrubbedBuffer,
	timedOut bool,
	authRejected bool,
	succeeded bool,
	exitCode int,
) privilegedExecResponse {
	durationMS := time.Since(started).Milliseconds()
	stdoutText := strings.TrimSpace(stdoutBuf.String())
	stderrText := strings.TrimSpace(stderrBuf.String())
	output := combinePrivilegedOutput(stdoutText, stderrText, privilegedExecMaxOutputBytes)
	preview := truncateUTF8Bytes(output, privilegedExecMaxPreviewBytes)

	if timedOut {
		return privilegedExecResponse{
			Outcome:       "exec_timeout",
			ExitCode:      124,
			DurationMS:    durationMS,
			Output:        output,
			OutputPreview: preview,
			ErrorCode:     "EXEC_TIMEOUT",
			ErrorMessage:  "Command execution timed out and was terminated",
		}
	}
	if succeeded {
		return privilegedExecResponse{
			Outcome:       "succeeded",
			ExitCode:      0,
			DurationMS:    durationMS,
			Output:        output,
			OutputPreview: preview,
		}
	}
	if authRejected {
		return privilegedExecResponse{
			Outcome:      "auth_failed",
			ExitCode:     exitCode,
			DurationMS:   durationMS,
			ErrorCode:    "INVALID_PASSWORD",
			ErrorMessage: "Administrator password verification failed",
		}
	}
	if exitCode == 0 {
		exitCode = 1
	}
	return privilegedExecResponse{
		Outcome:       "exec_failed",
		ExitCode:      exitCode,
		DurationMS:    durationMS,
		Output:        output,
		OutputPreview: preview,
		ErrorCode:     "EXEC_FAILED",
		ErrorMessage:  "Command exited with a non-zero status",
	}
}

func (b *takeoverBridge) runPrivilegedExec(
	ctx context.Context,
	argv []string,
	cwd string,
	requiresPassword bool,
	password []byte,
) privilegedExecResponse {
	started := time.Now()
	stdoutScrubber := newByteSecretScrubber(password)
	stderrScrubber := newByteSecretScrubber(password)
	defer stdoutScrubber.Zero()
	defer stderrScrubber.Zero()

	sudoBin := b.sudoBinaryPath()
	if info, err := os.Stat(cwd); err != nil || !info.IsDir() {
		clear(password)
		runtime.KeepAlive(password)
		return privilegedExecResponse{
			Outcome:      "exec_failed",
			ExitCode:     1,
			DurationMS:   time.Since(started).Milliseconds(),
			ErrorCode:    "EXEC_START_FAILED",
			ErrorMessage: "Working directory does not exist",
		}
	}

	var askpass *askpassSession
	var cmd *exec.Cmd
	if requiresPassword {
		var err error
		askpass, err = startAskpassSession(password)
		if err != nil {
			clear(password)
			runtime.KeepAlive(password)
			return privilegedExecResponse{
				Outcome:      "exec_failed",
				ExitCode:     1,
				DurationMS:   time.Since(started).Milliseconds(),
				ErrorCode:    "EXEC_START_FAILED",
				ErrorMessage: "Failed to initialize privileged authentication helper",
			}
		}
		defer askpass.Cleanup()

		if b.shouldRunSudoInBackgroundSession(sudoBin) {
			return b.runPrivilegedExecDarwinBackground(ctx, started, sudoBin, argv, cwd, askpass, stdoutScrubber, stderrScrubber)
		}

		sudoArgs := make([]string, 0, len(argv)+3)
		sudoArgs = append(sudoArgs, "-k", "-A", "--")
		sudoArgs = append(sudoArgs, argv...)
		cmd = exec.Command(sudoBin, sudoArgs...)
		cmd.Env = b.sanitizedPrivilegedEnv(askpass.scriptPath)
	} else {
		clear(password)
		runtime.KeepAlive(password)
		resolved, err := resolveSanitizedExecutable(argv[0])
		if err != nil {
			return privilegedExecResponse{
				Outcome:      "exec_failed",
				ExitCode:     1,
				DurationMS:   time.Since(started).Milliseconds(),
				ErrorCode:    "EXEC_START_FAILED",
				ErrorMessage: err.Error(),
			}
		}
		cmd = exec.Command(resolved, argv[1:]...)
		cmd.Env = b.sanitizedPrivilegedEnv("")
	}
	// Attach child stdin to /dev/null unconditionally so no password bytes can
	// ever reach the child process (including under NOPASSWD sudoers rules).
	cmd.Stdin = nil
	cmd.Dir = cwd
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	// Use explicit os.Pipe pairs instead of cmd.StdoutPipe/cmd.StderrPipe so
	// cmd.Wait() never closes the parent read ends concurrently with pipe
	// readers draining fast-exiting >4 KiB output, while timeout detachment can
	// still close the read ends cleanly before defer scrubber.Zero() runs.
	stdoutR, stdoutW, err := os.Pipe()
	if err != nil {
		return privilegedExecResponse{
			Outcome:      "exec_failed",
			ExitCode:     1,
			DurationMS:   time.Since(started).Milliseconds(),
			ErrorCode:    "EXEC_START_FAILED",
			ErrorMessage: "Failed to create stdout pipe",
		}
	}
	stderrR, stderrW, err := os.Pipe()
	if err != nil {
		_ = stdoutR.Close()
		_ = stdoutW.Close()
		return privilegedExecResponse{
			Outcome:      "exec_failed",
			ExitCode:     1,
			DurationMS:   time.Since(started).Milliseconds(),
			ErrorCode:    "EXEC_START_FAILED",
			ErrorMessage: "Failed to create stderr pipe",
		}
	}

	var closeReadOnce sync.Once
	closeReadPipes := func() {
		closeReadOnce.Do(func() {
			_ = stdoutR.Close()
			_ = stderrR.Close()
		})
	}
	defer closeReadPipes()

	cmd.Stdout = stdoutW
	cmd.Stderr = stderrW

	if err := cmd.Start(); err != nil {
		_ = stdoutW.Close()
		_ = stderrW.Close()
		return privilegedExecResponse{
			Outcome:      "exec_failed",
			ExitCode:     1,
			DurationMS:   time.Since(started).Milliseconds(),
			ErrorCode:    "EXEC_START_FAILED",
			ErrorMessage: "Failed to start target command",
		}
	}
	// Close parent copies of write ends immediately so pipe readers observe EOF
	// as soon as the child process (and its descendants) close fd 1/2.
	_ = stdoutW.Close()
	_ = stderrW.Close()

	if requiresPassword {
		// Always invalidate any sudo timestamp ticket after the child exits.
		defer func() {
			clearCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			kCmd := exec.CommandContext(clearCtx, sudoBin, "-k")
			kCmd.Env = b.sanitizedPrivilegedEnv("")
			_ = kCmd.Run()
		}()
	}

	stdoutBuf := newBoundedScrubbedBuffer(privilegedExecMaxOutputBytes)
	stderrBuf := newBoundedScrubbedBuffer(privilegedExecMaxOutputBytes)
	var pipeWG sync.WaitGroup
	pipeWG.Add(2)
	go func() {
		defer pipeWG.Done()
		drainScrubbedPipe(stdoutR, stdoutScrubber, stdoutBuf)
	}()
	go func() {
		defer pipeWG.Done()
		drainScrubbedPipe(stderrR, stderrScrubber, stderrBuf)
	}()

	procDone := make(chan error, 1)
	go func() {
		procDone <- cmd.Wait()
	}()

	waitAllDone := make(chan error, 1)
	go func() {
		pipeWG.Wait()
		waitAllDone <- <-procDone
	}()

	var waitErr error
	timedOut := false
	select {
	case waitErr = <-waitAllDone:
	case <-ctx.Done():
		timedOut = true
		if cmd.Process != nil && cmd.Process.Pid > 0 {
			// Signal SIGTERM first so sudo can forward termination to its root
			// child before escalating to SIGKILL on the process group.
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
			select {
			case waitErr = <-waitAllDone:
			case <-time.After(privilegedExecTermBeforeKill):
				_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
				select {
				case waitErr = <-waitAllDone:
				case <-time.After(privilegedExecTimeoutGrace):
					// An unprivileged daemon cannot signal a setuid-root child
					// that survived SIGTERM. Close our pipe read ends so pipe
					// readers finish before defer scrubber.Zero() executes, while
					// waitAllDone's goroutine reaps cmd.Wait() asynchronously.
					closeReadPipes()
					pipeWG.Wait()
				}
			}
		} else {
			closeReadPipes()
			pipeWG.Wait()
		}
	}

	exitCode := 1
	if waitErr == nil && !timedOut {
		exitCode = 0
	} else {
		var exitErr *exec.ExitError
		if errors.As(waitErr, &exitErr) {
			exitCode = exitErr.ExitCode()
		}
	}
	return finalizePrivilegedExecResponse(
		started,
		stdoutBuf,
		stderrBuf,
		timedOut,
		requiresPassword && askpass.AuthRejected(),
		waitErr == nil && !timedOut,
		exitCode,
	)
}

func combinePrivilegedOutput(stdoutText, stderrText string, maxBytes int) string {
	var combined string
	switch {
	case stdoutText == "":
		combined = stderrText
	case stderrText == "":
		combined = stdoutText
	default:
		combined = stdoutText + "\n" + stderrText
	}
	if len(combined) <= maxBytes {
		return combined
	}
	const suffix = "\n...[output truncated]"
	if maxBytes <= len(suffix) {
		return truncateUTF8Bytes(combined, maxBytes)
	}
	return truncateUTF8Bytes(combined, maxBytes-len(suffix)) + suffix
}

func drainScrubbedPipe(r io.Reader, scrubber *byteSecretScrubber, target *boundedScrubbedBuffer) {
	buf := make([]byte, 4096)
	defer clear(buf)
	for {
		n, err := r.Read(buf)
		if n > 0 {
			cleaned := scrubber.WriteChunk(buf[:n])
			if len(cleaned) > 0 {
				target.Append(cleaned)
			}
		}
		if err != nil {
			break
		}
	}
	if tail := scrubber.Flush(); len(tail) > 0 {
		target.Append(tail)
	}
}
