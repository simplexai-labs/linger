//go:build windows

package winhelper

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/simplexai-labs/linger/apps/teamhub/internal/privhelper/daemon"
)

var (
	modKernel32                     = windows.NewLazySystemDLL("kernel32.dll")
	procGetNamedPipeClientProcessId = modKernel32.NewProc("GetNamedPipeClientProcessId")
	modWintrust                     = windows.NewLazySystemDLL("wintrust.dll")
	procWinVerifyTrust              = modWintrust.NewProc("WinVerifyTrust")
	modCrypt32                      = windows.NewLazySystemDLL("crypt32.dll")
	procCryptQueryObject            = modCrypt32.NewProc("CryptQueryObject")
	procCertEnumCertificatesInStore = modCrypt32.NewProc("CertEnumCertificatesInStore")
	procCertCloseStore              = modCrypt32.NewProc("CertCloseStore")
	procCryptMsgClose               = modCrypt32.NewProc("CryptMsgClose")
)

// WINTRUST_ACTION_GENERIC_VERIFY_V2 {00AAC56B-CD44-11d0-8CC2-00C04FC295EE}
var winTrustActionGenericVerifyV2 = windows.GUID{
	Data1: 0x00AAC56B,
	Data2: 0xCD44,
	Data3: 0x11d0,
	Data4: [8]byte{0x8C, 0xC2, 0x00, 0xC0, 0x4F, 0xC2, 0x95, 0xEE},
}

const (
	wtdUINone             = 2
	wtdRevokeNone         = 0
	wtdChoiceFile         = 1
	wtdStateActionVerify  = 1
	wtdStateActionClose   = 2
	wtdCacheOnlyURLRet    = 0x00000004
	certQueryObjectFile   = 1
	certQueryContentPKCS7 = 10
	certQueryFormatBinary = 1
)

type winTrustFileInfo struct {
	cbStruct      uint32
	pcwszFilePath *uint16
	hFile         windows.Handle
	pgKnownSubj   *windows.GUID
}

type winTrustData struct {
	cbStruct            uint32
	pPolicyCallbackData uintptr
	pSIPClientData      uintptr
	dwUIChoice          uint32
	fdwRevocationChecks uint32
	dwUnionChoice       uint32
	pFile               *winTrustFileInfo
	dwStateAction       uint32
	hWVTStateData       windows.Handle
	pwszURLReference    *uint16
	dwProvFlags         uint32
	dwUIContext         uint32
	pSignatureSettings  uintptr
}

// WindowsPipeVerifier implements daemon.PeerVerifier for Windows Named Pipes
// with pluggable sha256_pinned (Canary) and winverifytrust_cert (Production)
// modes, using handle-pinned anti-TOCTOU verification.
type WindowsPipeVerifier struct {
	Manifest PinnedCallerManifest
}

// Mode returns the configured frozen verifier_mode string.
func (v *WindowsPipeVerifier) Mode() string {
	if v == nil || v.Manifest.VerifierMode == "" {
		return "none"
	}
	return v.Manifest.VerifierMode
}

type pipeHandleProvider interface {
	Fd() uintptr
}

// Verify authenticates a Named Pipe peer via double-checked PID + Token SID +
// FILE_SHARE_READ-locked executable handle hashing or WinVerifyTrust.
func (v *WindowsPipeVerifier) Verify(conn net.Conn) (daemon.PeerIdentity, error) {
	if v == nil {
		return daemon.PeerIdentity{}, ErrCallerNotVerified
	}
	if err := v.Manifest.Validate(); err != nil {
		return daemon.PeerIdentity{}, fmt.Errorf("%w: %v", ErrCallerNotVerified, err)
	}
	hPipe, err := extractPipeHandle(conn)
	if err != nil {
		return daemon.PeerIdentity{}, fmt.Errorf("%w: %v", ErrCallerNotVerified, err)
	}
	pid, err := getNamedPipeClientPID(hPipe)
	if err != nil {
		return daemon.PeerIdentity{}, fmt.Errorf("%w: GetNamedPipeClientProcessId: %v", ErrCallerNotVerified, err)
	}

	hProc, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return daemon.PeerIdentity{PID: int(pid)}, fmt.Errorf("%w: OpenProcess: %v", ErrCallerNotVerified, err)
	}
	defer windows.CloseHandle(hProc)

	exePath, err := queryProcessImagePath(hProc)
	if err != nil {
		return daemon.PeerIdentity{PID: int(pid)}, fmt.Errorf("%w: QueryFullProcessImageNameW: %v", ErrCallerNotVerified, err)
	}
	peer := daemon.PeerIdentity{PID: int(pid), Path: exePath}

	// Verify process user SID matches the single authorized owner SID.
	userSID, err := queryProcessUserSID(hProc)
	if err != nil {
		return peer, fmt.Errorf("%w: query user SID: %v", ErrCallerNotVerified, err)
	}
	if userSID != v.Manifest.AuthorizedUserSID {
		return peer, fmt.Errorf("%w: peer SID %s does not match authorized SID", ErrCallerNotVerified, userSID)
	}

	// Open the executable image with FILE_SHARE_READ only (denying write-sharing)
	// and re-verify PID + process liveness to close path TOCTOU windows.
	hExe, err := openShareReadOnlyHandle(exePath)
	if err != nil {
		return peer, fmt.Errorf("%w: open executable handle: %v", ErrCallerNotVerified, err)
	}
	defer windows.CloseHandle(hExe)

	pidAfter, err := getNamedPipeClientPID(hPipe)
	if err != nil || pidAfter != pid {
		return peer, fmt.Errorf("%w: pipe client PID changed during verification", ErrCallerNotVerified)
	}
	var exitCode uint32
	if err := windows.GetExitCodeProcess(hProc, &exitCode); err != nil || exitCode != 259 /* STILL_ACTIVE */ {
		return peer, fmt.Errorf("%w: caller process exited during verification", ErrCallerNotVerified)
	}

	switch v.Manifest.VerifierMode {
	case VerifierModeSHA256Pinned:
		if _, err := v.Manifest.VerifyPinnedSHA256Reader(&handleReader{h: hExe}); err != nil {
			return peer, err
		}
		return peer, nil
	case VerifierModeWinVerifyTrustCert:
		if err := verifyHandleAuthenticode(hExe, exePath, v.Manifest); err != nil {
			return peer, err
		}
		return peer, nil
	default:
		return peer, fmt.Errorf("%w: unsupported mode %q", ErrCallerNotVerified, v.Manifest.VerifierMode)
	}
}

func extractPipeHandle(conn net.Conn) (windows.Handle, error) {
	if hp, ok := conn.(pipeHandleProvider); ok {
		return windows.Handle(hp.Fd()), nil
	}
	return 0, errors.New("connection does not expose Windows pipe handle")
}

func getNamedPipeClientPID(hPipe windows.Handle) (uint32, error) {
	var pid uint32
	r1, _, err := procGetNamedPipeClientProcessId.Call(uintptr(hPipe), uintptr(unsafe.Pointer(&pid)))
	if r1 == 0 {
		return 0, err
	}
	return pid, nil
}

func queryProcessImagePath(hProc windows.Handle) (string, error) {
	buf := make([]uint16, 1024)
	n := uint32(len(buf))
	if err := windows.QueryFullProcessImageName(hProc, 0, &buf[0], &n); err != nil {
		return "", err
	}
	return windows.UTF16ToString(buf[:n]), nil
}

func queryProcessUserSID(hProc windows.Handle) (string, error) {
	var tok windows.Token
	if err := windows.OpenProcessToken(hProc, windows.TOKEN_QUERY, &tok); err != nil {
		return "", err
	}
	defer tok.Close()
	tu, err := tok.GetTokenUser()
	if err != nil {
		return "", err
	}
	return tu.User.Sid.String(), nil
}

func openShareReadOnlyHandle(path string) (windows.Handle, error) {
	p16, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return 0, err
	}
	return windows.CreateFile(
		p16,
		windows.GENERIC_READ,
		windows.FILE_SHARE_READ,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_ATTRIBUTE_NORMAL,
		0,
	)
}

type handleReader struct {
	h windows.Handle
}

func (r *handleReader) Read(p []byte) (int, error) {
	var n uint32
	err := windows.ReadFile(r.h, p, &n, nil)
	if n == 0 && err == nil {
		return 0, io.EOF
	}
	return int(n), err
}

// verifyHandleAuthenticode runs handle-pinned WinVerifyTrust(WTD_CHOICE_FILE)
// and verifies that at least one embedded signer certificate matches the pinned
// SHA-256 thumbprint in manifest.
func verifyHandleAuthenticode(hExe windows.Handle, exePath string, manifest PinnedCallerManifest) error {
	pathPtr, err := windows.UTF16PtrFromString(exePath)
	if err != nil {
		return err
	}
	fi := winTrustFileInfo{
		cbStruct:      uint32(unsafe.Sizeof(winTrustFileInfo{})),
		pcwszFilePath: pathPtr,
		hFile:         hExe,
	}
	data := winTrustData{
		cbStruct:            uint32(unsafe.Sizeof(winTrustData{})),
		dwUIChoice:          wtdUINone,
		fdwRevocationChecks: wtdRevokeNone,
		dwUnionChoice:       wtdChoiceFile,
		pFile:               &fi,
		dwStateAction:       wtdStateActionVerify,
		dwProvFlags:         wtdCacheOnlyURLRet,
	}
	r1, _, _ := procWinVerifyTrust.Call(
		0,
		uintptr(unsafe.Pointer(&winTrustActionGenericVerifyV2)),
		uintptr(unsafe.Pointer(&data)),
	)
	data.dwStateAction = wtdStateActionClose
	_, _, _ = procWinVerifyTrust.Call(
		0,
		uintptr(unsafe.Pointer(&winTrustActionGenericVerifyV2)),
		uintptr(unsafe.Pointer(&data)),
	)
	if r1 != 0 {
		return fmt.Errorf("%w: WinVerifyTrust failed (0x%08x)", ErrCallerNotVerified, uint32(r1))
	}

	// Extract embedded certificate store and verify signer certificate SHA-256 thumbprint.
	var hStore windows.Handle
	var hMsg windows.Handle
	ok, _, qErr := procCryptQueryObject.Call(
		certQueryObjectFile,
		uintptr(unsafe.Pointer(pathPtr)),
		1<<certQueryContentPKCS7,
		1<<certQueryFormatBinary,
		0,
		0,
		0,
		0,
		uintptr(unsafe.Pointer(&hStore)),
		uintptr(unsafe.Pointer(&hMsg)),
		0,
	)
	if ok == 0 || hStore == 0 {
		return fmt.Errorf("%w: CryptQueryObject failed: %v", ErrCallerNotVerified, qErr)
	}
	defer procCertCloseStore.Call(uintptr(hStore), 0)
	if hMsg != 0 {
		defer procCryptMsgClose.Call(uintptr(hMsg))
	}

	var prevCtx *windows.CertContext
	for {
		nextPtr, _, _ := procCertEnumCertificatesInStore.Call(uintptr(hStore), uintptr(unsafe.Pointer(prevCtx)))
		if nextPtr == 0 {
			break
		}
		certCtx := (*windows.CertContext)(unsafe.Pointer(nextPtr))
		rawCert := unsafe.Slice(certCtx.EncodedCert, certCtx.Length)
		sum := sha256.Sum256(rawCert)
		if manifest.VerifyCertThumbprint(hex.EncodeToString(sum[:])) == nil {
			// Free final context via CertFreeCertificateContext on exit.
			_ = windows.CertFreeCertificateContext(certCtx)
			return nil
		}
		prevCtx = certCtx
	}
	return fmt.Errorf("%w: no signer certificate matched pinned thumbprint", ErrCallerNotVerified)
}
