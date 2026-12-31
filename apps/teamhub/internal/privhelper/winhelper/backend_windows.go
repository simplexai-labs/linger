//go:build windows

package winhelper

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"sync"
	"time"
	"unsafe"

	"github.com/Microsoft/go-winio"
	"golang.org/x/sys/windows"

	"github.com/simplexai-labs/linger/apps/teamhub/internal/privhelper/daemon"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/privhelper/ipc"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/privhelper/proto"
)

var (
	procWTSGetActiveConsoleSessionId = modKernel32.NewProc("WTSGetActiveConsoleSessionId")
)

// WindowsSystemBackend runs in Session 0 (NT AUTHORITY\SYSTEM), spawns
// LingerDesktopWorker.exe on demand inside the active console session under a
// KILL_ON_JOB_CLOSE Job Object, and executes Scoped SendSAS from Session 0.
type WindowsSystemBackend struct {
	WorkerExePath string
	SASEngine     *ScopedSASPolicyEngine
}

// Mode returns the frozen wire mode for Windows Phase B-1.
func (b *WindowsSystemBackend) Mode() string { return "native_system_service" }

// Capabilities reports Windows 11 Phase B-1 capabilities.
func (b *WindowsSystemBackend) Capabilities() ipc.Capabilities {
	sasOK := true
	if b.SASEngine != nil {
		if allowed, err := b.SASEngine.ProbeSASAllowed(); err == nil {
			sasOK = allowed
		}
	}
	return ipc.Capabilities{
		ElevatedWindows:     true,
		UACSecureDesktop:    true,
		LockScreen:          true,
		SendSAS:             sasOK,
		SecurityAgent:       false,
		ScreenSharingBridge: false,
	}
}

// ProbeOSPermission reports ready unless the worker binary is missing.
func (b *WindowsSystemBackend) ProbeOSPermission() (bool, string, string) {
	if b.WorkerExePath == "" {
		return false, "upgrade_helper", "WORKER_BINARY_MISSING"
	}
	return true, "", ""
}

// StartSession launches a fresh Session-N LocalSystem worker attached to a Job
// Object and bridges frames/inputs over a SYSTEM-only Named Pipe.
func (b *WindowsSystemBackend) StartSession(ctx context.Context, trigger string, sink daemon.SessionSink) (daemon.ActiveBackendSession, daemon.StartInfo, error) {
	var randBuf [12]byte
	_, _ = rand.Read(randBuf[:])
	pipeName := `\\.\pipe\LingerPrivWorker-` + hex.EncodeToString(randBuf[:])

	ln, err := winio.ListenPipe(pipeName, &winio.PipeConfig{
		SecurityDescriptor: WindowsSystemOnlySDDL,
		InputBufferSize:    512 * 1024,
		OutputBufferSize:   512 * 1024,
	})
	if err != nil {
		return nil, daemon.StartInfo{}, fmt.Errorf("listen worker pipe: %w", err)
	}

	hJob, hProc, err := launchWorkerInActiveConsoleSession(b.WorkerExePath, pipeName)
	if err != nil {
		_ = ln.Close()
		return nil, daemon.StartInfo{}, err
	}

	acceptCh := make(chan net.Conn, 1)
	errCh := make(chan error, 1)
	go func() {
		conn, aErr := ln.Accept()
		if aErr != nil {
			errCh <- aErr
			return
		}
		acceptCh <- conn
	}()

	var workerConn net.Conn
	select {
	case workerConn = <-acceptCh:
		_ = ln.Close()
	case aErr := <-errCh:
		_ = ln.Close()
		_ = windows.CloseHandle(hProc)
		_ = windows.CloseHandle(hJob)
		return nil, daemon.StartInfo{}, fmt.Errorf("accept worker pipe: %w", aErr)
	case <-time.After(8 * time.Second):
		_ = ln.Close()
		_ = windows.CloseHandle(hProc)
		_ = windows.CloseHandle(hJob)
		return nil, daemon.StartInfo{}, errors.New("timed out waiting for Session-N desktop worker")
	case <-ctx.Done():
		_ = ln.Close()
		_ = windows.CloseHandle(hProc)
		_ = windows.CloseHandle(hJob)
		return nil, daemon.StartInfo{}, ctx.Err()
	}

	desktopCtx := "winlogon"
	if trigger == "DESKTOP_LOCKED" {
		desktopCtx = "lock_screen"
	}
	sessCtx, cancel := context.WithCancel(ctx)
	ws := &windowsWorkerSession{
		ctx:    sessCtx,
		cancel: cancel,
		conn:   workerConn,
		hJob:   hJob,
		hProc:  hProc,
		sink:   sink,
		sas:    b.SASEngine,
		done:   make(chan struct{}),
	}
	go ws.readLoop()

	return ws, daemon.StartInfo{
		DesktopContext: desktopCtx,
		RequiresRFB:    false,
	}, nil
}

type windowsWorkerSession struct {
	ctx    context.Context
	cancel context.CancelFunc
	conn   net.Conn
	hJob   windows.Handle
	hProc  windows.Handle
	sink   daemon.SessionSink
	sas    *ScopedSASPolicyEngine

	writeMu sync.Mutex
	closeMu sync.Mutex
	closed  bool
	done    chan struct{}
}

func (s *windowsWorkerSession) readLoop() {
	defer close(s.done)
	for {
		kind, payload, err := ReadWorkerPacket(s.conn)
		if err != nil {
			return
		}
		switch kind {
		case WorkerMsgFrame:
			hdr, jpegBytes, err := DecodeWorkerFrame(payload)
			if err != nil {
				continue
			}
			_ = s.sink.SendVideoFrame(hdr, jpegBytes)
		case WorkerMsgState:
			var ev proto.SessionStateEvent
			if json.Unmarshal(payload, &ev) == nil {
				_ = s.sink.SendSessionState(ev)
			}
		case WorkerMsgClose:
			return
		}
	}
}

func (s *windowsWorkerSession) HandlePointer(ev proto.PointerEvent) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	return WriteWorkerJSON(s.conn, WorkerMsgPointer, ev)
}

func (s *windowsWorkerSession) HandleKey(ev proto.KeyEvent) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	return WriteWorkerJSON(s.conn, WorkerMsgKey, ev)
}

func (s *windowsWorkerSession) HandleText(ev proto.TextInput) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	return WriteWorkerJSON(s.conn, WorkerMsgText, ev)
}

func (s *windowsWorkerSession) HandleSendSAS() error {
	if s.sas == nil {
		return errors.New("SAS engine not configured")
	}
	err := s.sas.TriggerSAS()
	if errors.Is(err, ErrSASPolicyDisabled) {
		_ = s.sink.SendSessionState(proto.SessionStateEvent{
			State:  "sas_policy_disabled",
			Reason: "SoftwareSASGeneration disabled by Group Policy",
		})
	}
	return err
}

func (s *windowsWorkerSession) HandleRFBAuth(_, _ []byte) error {
	return errors.New("RFB auth is not used on Windows")
}

func (s *windowsWorkerSession) Close(_ string) error {
	s.closeMu.Lock()
	if s.closed {
		s.closeMu.Unlock()
		return nil
	}
	s.closed = true
	s.closeMu.Unlock()

	s.cancel()
	s.writeMu.Lock()
	_ = WriteWorkerPacket(s.conn, WorkerMsgClose, nil)
	s.writeMu.Unlock()
	_ = s.conn.Close()
	// Closing the Job Object with JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE guarantees
	// kernel termination of LingerDesktopWorker.exe with zero orphan processes.
	_ = windows.CloseHandle(s.hJob)
	_ = windows.CloseHandle(s.hProc)
	<-s.done
	return nil
}

// launchWorkerInActiveConsoleSession duplicates the LocalSystem Session 0 token,
// retargets TokenSessionId to WTSGetActiveConsoleSessionId(), spawns the worker
// on winsta0\default, and assigns it to a KILL_ON_JOB_CLOSE Job Object.
func launchWorkerInActiveConsoleSession(workerExe, pipeName string) (windows.Handle, windows.Handle, error) {
	r1, _, _ := procWTSGetActiveConsoleSessionId.Call()
	sessionID := uint32(r1)
	if sessionID == 0xFFFFFFFF {
		return 0, 0, errors.New("no active Windows console session")
	}

	var curTok windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_DUPLICATE|windows.TOKEN_ASSIGN_PRIMARY|windows.TOKEN_QUERY|windows.TOKEN_ADJUST_SESSIONID|windows.TOKEN_ADJUST_PRIVILEGES, &curTok); err != nil {
		return 0, 0, fmt.Errorf("OpenProcessToken: %w", err)
	}
	defer curTok.Close()

	var dupTok windows.Token
	if err := windows.DuplicateTokenEx(curTok, windows.MAXIMUM_ALLOWED, nil, windows.SecurityImpersonation, windows.TokenPrimary, &dupTok); err != nil {
		return 0, 0, fmt.Errorf("DuplicateTokenEx: %w", err)
	}
	defer dupTok.Close()

	if err := windows.SetTokenInformation(dupTok, windows.TokenSessionId, (*byte)(unsafe.Pointer(&sessionID)), uint32(unsafe.Sizeof(sessionID))); err != nil {
		return 0, 0, fmt.Errorf("SetTokenInformation(TokenSessionId=%d): %w", sessionID, err)
	}

	hJob, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return 0, 0, fmt.Errorf("CreateJobObject: %w", err)
	}
	info := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{
		BasicLimitInformation: windows.JOBOBJECT_BASIC_LIMIT_INFORMATION{
			LimitFlags: windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE,
		},
	}
	if _, err := windows.SetInformationJobObject(
		hJob,
		windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)),
		uint32(unsafe.Sizeof(info)),
	); err != nil {
		_ = windows.CloseHandle(hJob)
		return 0, 0, fmt.Errorf("SetInformationJobObject: %w", err)
	}

	desktopPtr, _ := windows.UTF16PtrFromString(`winsta0\default`)
	cmdLine, err := windows.UTF16PtrFromString(fmt.Sprintf(`"%s" --pipe "%s"`, filepath.Clean(workerExe), pipeName))
	if err != nil {
		_ = windows.CloseHandle(hJob)
		return 0, 0, err
	}
	var si windows.StartupInfo
	si.Cb = uint32(unsafe.Sizeof(si))
	si.Desktop = desktopPtr
	var pi windows.ProcessInformation

	flags := uint32(windows.CREATE_NO_WINDOW | windows.CREATE_SUSPENDED)
	if err := windows.CreateProcessAsUser(dupTok, nil, cmdLine, nil, nil, false, flags, nil, nil, &si, &pi); err != nil {
		_ = windows.CloseHandle(hJob)
		return 0, 0, fmt.Errorf("CreateProcessAsUser: %w", err)
	}
	if err := windows.AssignProcessToJobObject(hJob, pi.Process); err != nil {
		_ = windows.TerminateProcess(pi.Process, 1)
		_ = windows.CloseHandle(pi.Thread)
		_ = windows.CloseHandle(pi.Process)
		_ = windows.CloseHandle(hJob)
		return 0, 0, fmt.Errorf("AssignProcessToJobObject: %w", err)
	}
	if _, err := windows.ResumeThread(pi.Thread); err != nil {
		_ = windows.TerminateProcess(pi.Process, 1)
		_ = windows.CloseHandle(pi.Thread)
		_ = windows.CloseHandle(pi.Process)
		_ = windows.CloseHandle(hJob)
		return 0, 0, fmt.Errorf("ResumeThread: %w", err)
	}
	_ = windows.CloseHandle(pi.Thread)
	return hJob, pi.Process, nil
}
