//go:build darwin

package localtools

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unicode/utf8"

	"golang.org/x/sys/unix"
)

const (
	darwinLaunchctlPath         = "/bin/launchctl"
	darwinBackgroundDrainLimit  = 2 * time.Second
	darwinBackgroundDrainTicker = 5 * time.Millisecond
)

// isDarwinAquaSession reports whether the current process runs in the macOS
// Aqua GUI launchd session. Apple's pam_tid.so checks vproc_swap_string(6) ==
// "Aqua" before prompting Touch ID / Apple Watch; running sudo in the user's
// Background session (user/<uid>) causes pam_tid.so to return PAM_IGNORE so
// pam_opendirectory.so authenticates strictly via SUDO_ASKPASS without popping
// a local Touch ID dialog on an unattended Mac.
func isDarwinAquaSession() bool {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, darwinLaunchctlPath, "managername").Output()
	if err != nil {
		return false
	}
	return strings.TrimSpace(string(out)) == "Aqua"
}

func (b *takeoverBridge) shouldRunSudoInBackgroundSession(sudoBin string) bool {
	if b != nil && b.privilegedExecForceBackground {
		return true
	}
	return sudoBin == defaultUnixSudoPath && isDarwinAquaSession()
}

func isValidXML10Rune(r rune) bool {
	return r == 0x09 || r == 0x0A || r == 0x0D ||
		(r >= 0x20 && r <= 0xD7FF) ||
		(r >= 0xE000 && r <= 0xFFFD) ||
		(r >= 0x10000 && r <= 0x10FFFF)
}

func validateXML10String(s string) error {
	if !utf8.ValidString(s) {
		return errors.New("invalid UTF-8 sequence cannot be encoded in launchd plist")
	}
	for _, r := range s {
		if !isValidXML10Rune(r) {
			return fmt.Errorf("control character U+%04X cannot be preserved in XML 1.0 launchd plist", r)
		}
	}
	return nil
}

func buildBackgroundLaunchdPlist(label, cwd string, childEnv map[string]string, programArgs []string) ([]byte, error) {
	var buf bytes.Buffer
	writeEscaped := func(s string) error {
		if err := validateXML10String(s); err != nil {
			return err
		}
		return xml.EscapeText(&buf, []byte(s))
	}
	writeStringElem := func(indent, value string) error {
		buf.WriteString(indent)
		buf.WriteString("<string>")
		if err := writeEscaped(value); err != nil {
			return err
		}
		buf.WriteString("</string>\n")
		return nil
	}

	buf.WriteString(`<?xml version="1.0" encoding="UTF-8"?>` + "\n")
	buf.WriteString(`<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">` + "\n")
	buf.WriteString(`<plist version="1.0">` + "\n<dict>\n")

	buf.WriteString("  <key>Label</key>\n")
	if err := writeStringElem("  ", label); err != nil {
		return nil, err
	}
	buf.WriteString("  <key>LimitLoadToSessionType</key>\n")
	buf.WriteString("  <string>Background</string>\n")
	buf.WriteString("  <key>WorkingDirectory</key>\n")
	if err := writeStringElem("  ", cwd); err != nil {
		return nil, err
	}
	buf.WriteString("  <key>StandardInPath</key>\n")
	buf.WriteString("  <string>/dev/null</string>\n")
	buf.WriteString("  <key>RunAtLoad</key>\n")
	buf.WriteString("  <true/>\n")
	buf.WriteString("  <key>AbandonProcessGroup</key>\n")
	buf.WriteString("  <false/>\n")
	buf.WriteString("  <key>ExitTimeOut</key>\n")
	buf.WriteString("  <integer>1</integer>\n")

	keys := make([]string, 0, len(childEnv))
	for k := range childEnv {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	buf.WriteString("  <key>EnvironmentVariables</key>\n  <dict>\n")
	for _, k := range keys {
		buf.WriteString("    <key>")
		if err := writeEscaped(k); err != nil {
			return nil, err
		}
		buf.WriteString("</key>\n")
		if err := writeStringElem("    ", childEnv[k]); err != nil {
			return nil, err
		}
	}
	buf.WriteString("  </dict>\n")

	buf.WriteString("  <key>ProgramArguments</key>\n  <array>\n")
	for _, arg := range programArgs {
		if err := writeStringElem("    ", arg); err != nil {
			return nil, err
		}
	}
	buf.WriteString("  </array>\n</dict>\n</plist>\n")
	return buf.Bytes(), nil
}

func randomBackgroundJobLabel() (string, error) {
	var raw [8]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return fmt.Sprintf("com.linger.pe.%d.%s", os.Getpid(), hex.EncodeToString(raw[:])), nil
}

func openBlockingReadFIFO(fifoPath string, cancelled *atomic.Bool) (int, error) {
	for {
		if cancelled.Load() {
			return -1, os.ErrClosed
		}
		fd, err := syscall.Open(fifoPath, syscall.O_RDONLY|syscall.O_CLOEXEC, 0)
		if errors.Is(err, syscall.EINTR) {
			continue
		}
		if err != nil {
			return -1, err
		}
		if cancelled.Load() {
			_ = syscall.Close(fd)
			return -1, os.ErrClosed
		}
		return fd, nil
	}
}

func unblockReadFIFO(fifoPath string) {
	fd, err := syscall.Open(fifoPath, syscall.O_WRONLY|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err == nil {
		_ = syscall.Close(fd)
	}
}

// readPollableFIFO reads from a non-blocking FIFO fd while simultaneously
// watching cancelRFd with unix.Poll so DrainBounded can interrupt active
// readers immediately (even if a surviving descendant still holds the FIFO
// write end open) strictly before defer scrubber.Zero() executes.
func readPollableFIFO(fd, cancelRFd int, cancelled *atomic.Bool, onChunk func([]byte)) {
	if err := unix.SetNonblock(fd, true); err != nil {
		return
	}
	buf := make([]byte, 4096)
	defer clear(buf)
	pfds := []unix.PollFd{
		{Fd: int32(fd), Events: unix.POLLIN},
		{Fd: int32(cancelRFd), Events: unix.POLLIN},
	}
	for {
		if cancelled.Load() {
			return
		}
		pfds[0].Revents = 0
		pfds[1].Revents = 0
		_, err := unix.Poll(pfds, -1)
		if errors.Is(err, syscall.EINTR) {
			continue
		}
		if err != nil {
			return
		}
		if pfds[1].Revents != 0 || cancelled.Load() {
			return
		}
		if pfds[0].Revents == 0 {
			continue
		}
		for {
			if cancelled.Load() {
				return
			}
			n, readErr := unix.Read(fd, buf)
			if n > 0 {
				onChunk(buf[:n])
			}
			if n == 0 && readErr == nil {
				return
			}
			if readErr != nil {
				if errors.Is(readErr, syscall.EINTR) {
					continue
				}
				if errors.Is(readErr, syscall.EAGAIN) || errors.Is(readErr, syscall.EWOULDBLOCK) {
					break
				}
				return
			}
		}
		if pfds[0].Revents&(unix.POLLHUP|unix.POLLERR|unix.POLLNVAL) != 0 {
			return
		}
	}
}

func stopDarwinBackgroundJob(domainTarget, serviceTarget, plistPath string, forceKill bool) {
	if forceKill {
		killCtx, killCancel := context.WithTimeout(context.Background(), 3*time.Second)
		_ = exec.CommandContext(killCtx, darwinLaunchctlPath, "kill", "SIGKILL", serviceTarget).Run()
		killCancel()
	}
	bootoutCtx, bootoutCancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer bootoutCancel()
	if err := exec.CommandContext(bootoutCtx, darwinLaunchctlPath, "bootout", serviceTarget).Run(); err != nil {
		// Fall back to the 2-arg domain + plist-path form if the service transitioned to inactive.
		_ = exec.CommandContext(bootoutCtx, darwinLaunchctlPath, "bootout", domainTarget, plistPath).Run()
	}
}

type darwinBackgroundSpec struct {
	label      string
	stdoutFIFO string
	stderrFIFO string
	exitFIFO   string
	plistPath  string
}

func (b *takeoverBridge) prepareDarwinBackgroundSpec(
	dir string,
	sudoBin string,
	argv []string,
	cwd string,
	askpassScript string,
) (darwinBackgroundSpec, error) {
	spec := darwinBackgroundSpec{
		stdoutFIFO: filepath.Join(dir, "stdout.fifo"),
		stderrFIFO: filepath.Join(dir, "stderr.fifo"),
		exitFIFO:   filepath.Join(dir, "exit.fifo"),
		plistPath:  filepath.Join(dir, "job.plist"),
	}
	for _, fifo := range []string{spec.stdoutFIFO, spec.stderrFIFO, spec.exitFIFO} {
		if err := syscall.Mkfifo(fifo, 0o600); err != nil {
			return darwinBackgroundSpec{}, fmt.Errorf("create fifo: %w", err)
		}
	}

	// Zero-secret trampoline: argv[] flows through launchd ProgramArguments as
	// discrete XML strings (no shell interpolation), stdin is unconditionally
	// /dev/null, stdout/stderr flow directly through kernel FIFOs into RAM
	// scrubbers, and sudo -k clears any Background session timestamp ticket.
	runScriptPath := filepath.Join(dir, "run.sh")
	runScript := fmt.Sprintf("#!/bin/sh\nexec < /dev/null\n%s -k -A -- \"$@\" > %s 2> %s\nrc=$?\n%s -k >/dev/null 2>&1 || true\nprintf '%%d\\n' \"$rc\" > %s\nexit 0\n",
		posixSingleQuote(sudoBin),
		posixSingleQuote(spec.stdoutFIFO),
		posixSingleQuote(spec.stderrFIFO),
		posixSingleQuote(sudoBin),
		posixSingleQuote(spec.exitFIFO),
	)
	if err := os.WriteFile(runScriptPath, []byte(runScript), 0o700); err != nil {
		return darwinBackgroundSpec{}, fmt.Errorf("write runner script: %w", err)
	}

	label, err := randomBackgroundJobLabel()
	if err != nil {
		return darwinBackgroundSpec{}, fmt.Errorf("generate label: %w", err)
	}
	spec.label = label

	childEnv := make(map[string]string, 8)
	for _, entry := range b.sanitizedPrivilegedEnv(askpassScript) {
		if k, v, ok := strings.Cut(entry, "="); ok {
			childEnv[k] = v
		}
	}

	programArgs := make([]string, 0, len(argv)+2)
	programArgs = append(programArgs, "/bin/sh", runScriptPath)
	programArgs = append(programArgs, argv...)
	plistBytes, err := buildBackgroundLaunchdPlist(label, cwd, childEnv, programArgs)
	if err != nil {
		return darwinBackgroundSpec{}, fmt.Errorf("build plist: %w", err)
	}
	if err := os.WriteFile(spec.plistPath, plistBytes, 0o600); err != nil {
		return darwinBackgroundSpec{}, fmt.Errorf("write plist: %w", err)
	}
	return spec, nil
}

type darwinBackgroundExit struct {
	code int
	ok   bool
}

type darwinBackgroundIO struct {
	stdoutBuf  *boundedScrubbedBuffer
	stderrBuf  *boundedScrubbedBuffer
	exitDone   chan darwinBackgroundExit
	cancelR    *os.File
	cancelW    *os.File
	cancelOnce sync.Once
	cancelled  atomic.Bool
	ioWG       sync.WaitGroup
	spec       darwinBackgroundSpec
	closeROnce sync.Once
}

func startDarwinBackgroundIO(
	spec darwinBackgroundSpec,
	stdoutScrubber *byteSecretScrubber,
	stderrScrubber *byteSecretScrubber,
) (*darwinBackgroundIO, error) {
	cancelR, cancelW, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	bio := &darwinBackgroundIO{
		stdoutBuf: newBoundedScrubbedBuffer(privilegedExecMaxOutputBytes),
		stderrBuf: newBoundedScrubbedBuffer(privilegedExecMaxOutputBytes),
		exitDone:  make(chan darwinBackgroundExit, 1),
		cancelR:   cancelR,
		cancelW:   cancelW,
		spec:      spec,
	}
	cancelRFd := int(cancelR.Fd())

	bio.ioWG.Add(3)
	go func() {
		defer bio.ioWG.Done()
		fd, openErr := openBlockingReadFIFO(spec.stdoutFIFO, &bio.cancelled)
		if openErr != nil {
			return
		}
		defer func() { _ = syscall.Close(fd) }()
		readPollableFIFO(fd, cancelRFd, &bio.cancelled, func(chunk []byte) {
			if cleaned := stdoutScrubber.WriteChunk(chunk); len(cleaned) > 0 {
				bio.stdoutBuf.Append(cleaned)
			}
		})
		if tail := stdoutScrubber.Flush(); len(tail) > 0 {
			bio.stdoutBuf.Append(tail)
		}
	}()
	go func() {
		defer bio.ioWG.Done()
		fd, openErr := openBlockingReadFIFO(spec.stderrFIFO, &bio.cancelled)
		if openErr != nil {
			return
		}
		defer func() { _ = syscall.Close(fd) }()
		readPollableFIFO(fd, cancelRFd, &bio.cancelled, func(chunk []byte) {
			if cleaned := stderrScrubber.WriteChunk(chunk); len(cleaned) > 0 {
				bio.stderrBuf.Append(cleaned)
			}
		})
		if tail := stderrScrubber.Flush(); len(tail) > 0 {
			bio.stderrBuf.Append(tail)
		}
	}()
	go func() {
		defer bio.ioWG.Done()
		fd, openErr := openBlockingReadFIFO(spec.exitFIFO, &bio.cancelled)
		if openErr != nil {
			bio.exitDone <- darwinBackgroundExit{code: 1, ok: false}
			return
		}
		defer func() { _ = syscall.Close(fd) }()
		var raw bytes.Buffer
		readPollableFIFO(fd, cancelRFd, &bio.cancelled, func(chunk []byte) {
			if rem := 64 - raw.Len(); rem > 0 {
				if len(chunk) > rem {
					chunk = chunk[:rem]
				}
				raw.Write(chunk)
			}
		})
		code, parseErr := strconv.Atoi(strings.TrimSpace(raw.String()))
		if parseErr != nil {
			bio.exitDone <- darwinBackgroundExit{code: 1, ok: false}
			return
		}
		bio.exitDone <- darwinBackgroundExit{code: code, ok: true}
	}()
	return bio, nil
}

func (bio *darwinBackgroundIO) signalCancel() {
	bio.cancelled.Store(true)
	bio.cancelOnce.Do(func() {
		_ = bio.cancelW.Close()
	})
}

// DrainBounded waits up to darwinBackgroundDrainLimit for normal EOF when
// forceImmediate is false, then signals cancelW and unblocks any pending
// open(O_RDONLY) until all 3 FIFO reader goroutines have exited completely.
// It never returns while any reader goroutine could still touch a scrubber.
func (bio *darwinBackgroundIO) DrainBounded(forceImmediate bool) {
	done := make(chan struct{})
	go func() {
		bio.ioWG.Wait()
		close(done)
	}()

	if !forceImmediate {
		select {
		case <-done:
			bio.signalCancel()
			bio.closeROnce.Do(func() { _ = bio.cancelR.Close() })
			return
		case <-time.After(darwinBackgroundDrainLimit):
		}
	}

	bio.signalCancel()
	ticker := time.NewTicker(darwinBackgroundDrainTicker)
	defer ticker.Stop()
	for {
		unblockReadFIFO(bio.spec.stdoutFIFO)
		unblockReadFIFO(bio.spec.stderrFIFO)
		unblockReadFIFO(bio.spec.exitFIFO)
		select {
		case <-done:
			bio.closeROnce.Do(func() { _ = bio.cancelR.Close() })
			return
		case <-ticker.C:
		}
	}
}

func (b *takeoverBridge) runPrivilegedExecDarwinBackground(
	ctx context.Context,
	started time.Time,
	sudoBin string,
	argv []string,
	cwd string,
	askpass *askpassSession,
	stdoutScrubber *byteSecretScrubber,
	stderrScrubber *byteSecretScrubber,
) privilegedExecResponse {
	spec, err := b.prepareDarwinBackgroundSpec(askpass.dir, sudoBin, argv, cwd, askpass.scriptPath)
	if err != nil {
		return privilegedExecResponse{
			Outcome:      "exec_failed",
			ExitCode:     1,
			DurationMS:   time.Since(started).Milliseconds(),
			ErrorCode:    "EXEC_START_FAILED",
			ErrorMessage: "Failed to initialize privileged background session",
		}
	}

	bio, err := startDarwinBackgroundIO(spec, stdoutScrubber, stderrScrubber)
	if err != nil {
		return privilegedExecResponse{
			Outcome:      "exec_failed",
			ExitCode:     1,
			DurationMS:   time.Since(started).Milliseconds(),
			ErrorCode:    "EXEC_START_FAILED",
			ErrorMessage: "Failed to initialize privileged background I/O",
		}
	}

	domainTarget := fmt.Sprintf("user/%d", os.Getuid())
	serviceTarget := fmt.Sprintf("%s/%s", domainTarget, spec.label)

	bootCtx, bootCancel := context.WithTimeout(ctx, 5*time.Second)
	bootErr := exec.CommandContext(bootCtx, darwinLaunchctlPath, "bootstrap", domainTarget, spec.plistPath).Run()
	bootCancel()
	if bootErr != nil {
		stopDarwinBackgroundJob(domainTarget, serviceTarget, spec.plistPath, true)
		bio.DrainBounded(true)
		return privilegedExecResponse{
			Outcome:      "exec_failed",
			ExitCode:     1,
			DurationMS:   time.Since(started).Milliseconds(),
			ErrorCode:    "EXEC_START_FAILED",
			ErrorMessage: "Failed to start privileged command in background session",
		}
	}

	jobStopped := false
	defer func() {
		if !jobStopped {
			stopDarwinBackgroundJob(domainTarget, serviceTarget, spec.plistPath, false)
		}
	}()

	// Clear Aqua-session sudo timestamp defensively as well.
	defer func() {
		clearCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		kCmd := exec.CommandContext(clearCtx, sudoBin, "-k")
		kCmd.Env = b.sanitizedPrivilegedEnv("")
		_ = kCmd.Run()
	}()

	var res darwinBackgroundExit
	timedOut := false
	select {
	case res = <-bio.exitDone:
		bio.DrainBounded(false)
	case <-ctx.Done():
		timedOut = true
		stopDarwinBackgroundJob(domainTarget, serviceTarget, spec.plistPath, true)
		jobStopped = true
		bio.DrainBounded(true)
	}

	exitCode := res.code
	if !res.ok && !timedOut {
		exitCode = 1
	}
	return finalizePrivilegedExecResponse(
		started,
		bio.stdoutBuf,
		bio.stderrBuf,
		timedOut,
		askpass.AuthRejected(),
		!timedOut && res.ok && res.code == 0,
		exitCode,
	)
}
