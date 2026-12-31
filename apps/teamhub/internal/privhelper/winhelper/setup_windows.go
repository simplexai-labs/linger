//go:build windows

package winhelper

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"

	"github.com/simplexai-labs/linger/apps/teamhub/internal/privhelper/daemon"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/privhelper/ipc"
)

// WindowsInstallOptions configures the elevated UAC installer (linger-helper-setup.exe).
type WindowsInstallOptions struct {
	SourceSvcExe        string
	SourceWorkerExe     string
	TeamHubExePath      string
	AuthorizedUserSID   string
	ComputerID          string
	SignerCertSHA256Hex string // empty -> Canary sha256_pinned; non-empty -> winverifytrust_cert
	InitialPhoneID      string
	InitialPhoneName    string
	InitialPhonePub     []byte
}

// DefaultWindowsInstallDir resolves %ProgramFiles%\Linger\PrivilegedHelper.
func DefaultWindowsInstallDir() string {
	pf := os.Getenv("ProgramFiles")
	if pf == "" {
		pf = `C:\Program Files`
	}
	return filepath.Join(pf, "Linger", "PrivilegedHelper")
}

// DefaultWindowsStateDir resolves %ProgramData%\LingerHelper.
func DefaultWindowsStateDir() string {
	pd := os.Getenv("ProgramData")
	if pd == "" {
		pd = `C:\ProgramData`
	}
	return filepath.Join(pd, "LingerHelper")
}

// InstallWindowsHelper performs atomic UAC-elevated installation of the
// LocalSystem helper service, locked directories, pluggable caller verifier
// manifest, SAS backup, and optional initial phone authorization.
func InstallWindowsHelper(opts WindowsInstallOptions) error {
	if _, err := BuildUserPipeSDDL(opts.AuthorizedUserSID); err != nil {
		return err
	}
	installDir := DefaultWindowsInstallDir()
	stateDir := DefaultWindowsStateDir()
	if err := os.MkdirAll(installDir, 0o755); err != nil {
		return err
	}
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		return err
	}
	if err := applyDirectorySDDL(installDir, WindowsInstallDirSDDL); err != nil {
		return fmt.Errorf("lock install dir ACL: %w", err)
	}
	if err := applyDirectorySDDL(stateDir, WindowsStateDirSDDL); err != nil {
		return fmt.Errorf("lock state dir ACL: %w", err)
	}

	svcDst := filepath.Join(installDir, "LingerRemoteHelperSvc.exe")
	workerDst := filepath.Join(installDir, "LingerDesktopWorker.exe")
	if opts.SourceSvcExe != "" && !strings.EqualFold(opts.SourceSvcExe, svcDst) {
		if err := copyBinary(opts.SourceSvcExe, svcDst); err != nil {
			return fmt.Errorf("copy service binary: %w", err)
		}
	}
	if opts.SourceWorkerExe != "" && !strings.EqualFold(opts.SourceWorkerExe, workerDst) {
		if err := copyBinary(opts.SourceWorkerExe, workerDst); err != nil {
			return fmt.Errorf("copy worker binary: %w", err)
		}
	}

	manifest := PinnedCallerManifest{
		AuthorizedUserSID: opts.AuthorizedUserSID,
		UpdatedAt:         time.Now().UTC(),
	}
	if strings.TrimSpace(opts.SignerCertSHA256Hex) != "" {
		manifest.VerifierMode = VerifierModeWinVerifyTrustCert
		manifest.SignerCertSHA256Hex = strings.ToLower(strings.TrimSpace(opts.SignerCertSHA256Hex))
	} else {
		if strings.TrimSpace(opts.TeamHubExePath) == "" {
			return errors.New("--teamhub-exe is required for Canary sha256_pinned mode")
		}
		hashHex, err := HashFileSHA256(opts.TeamHubExePath)
		if err != nil {
			return fmt.Errorf("hash TeamHub executable: %w", err)
		}
		manifest.VerifierMode = VerifierModeSHA256Pinned
		manifest.TeamHubSHA256Hex = hashHex
		manifest.TeamHubPath = filepath.Clean(opts.TeamHubExePath)
	}
	if err := SavePinnedCallerManifest(stateDir, manifest); err != nil {
		return fmt.Errorf("save pinned caller manifest: %w", err)
	}
	if err := SaveSASBackup(WindowsRegistrySASStore{}, stateDir); err != nil {
		return fmt.Errorf("backup SoftwareSASGeneration: %w", err)
	}

	store, err := daemon.OpenTrustStore(stateDir)
	if err != nil {
		return err
	}
	defer store.Close()
	cfg := store.Config()
	if opts.ComputerID != "" {
		cfg.ComputerID = opts.ComputerID
	}
	cfg.EnabledByUser = true
	if err := store.UpdateConfig(cfg); err != nil {
		return err
	}
	audit, err := daemon.OpenAuditLog(filepath.Join(stateDir, "audit.jsonl"), time.Now)
	if err == nil {
		_ = audit.Record(ipc.AuditEntry{Event: "helper_installed", Reason: manifest.VerifierMode})
	}
	if opts.InitialPhoneID != "" && len(opts.InitialPhonePub) == 32 {
		stored, err := store.AuthorizePhone(opts.InitialPhoneID, opts.InitialPhoneName, opts.InitialPhonePub, time.Now().UTC())
		if err != nil {
			return fmt.Errorf("authorize initial phone: %w", err)
		}
		if audit != nil {
			_ = audit.Record(ipc.AuditEntry{
				Event:     "phone_authorized",
				PhoneID:   stored.PhoneID,
				PhoneName: stored.PhoneName,
				Reason:    "install_ceremony",
			})
		}
	}

	return installAndStartWindowsService(svcDst, stateDir, workerDst)
}

// UninstallWindowsHelper performs a zero-orphan removal: stops and deletes the
// SCM service, restores SoftwareSASGeneration from sas_backup.json, and deletes
// both %ProgramFiles%\Linger\PrivilegedHelper and %ProgramData%\LingerHelper.
func UninstallWindowsHelper() error {
	stateDir := DefaultWindowsStateDir()
	installDir := DefaultWindowsInstallDir()

	if err := stopAndDeleteWindowsService(); err != nil {
		return err
	}
	_ = RestoreSASBackup(WindowsRegistrySASStore{}, stateDir)

	var errs []string
	for _, dir := range []string{installDir, stateDir} {
		if err := os.RemoveAll(dir); err != nil && !errors.Is(err, os.ErrNotExist) {
			errs = append(errs, fmt.Sprintf("%s: %v", dir, err))
		}
	}
	if len(errs) > 0 {
		return errors.New("uninstall cleanup errors: " + strings.Join(errs, "; "))
	}
	return nil
}

func installAndStartWindowsService(svcExe, stateDir, workerExe string) error {
	m, err := mgr.Connect()
	if err != nil {
		return fmt.Errorf("connect SCM: %w", err)
	}
	defer m.Disconnect()

	if existing, err := m.OpenService(WindowsServiceName); err == nil {
		_, _ = existing.Control(svc.Stop)
		waitServiceStopped(existing, 10*time.Second)
		_ = existing.Delete()
		_ = existing.Close()
		time.Sleep(500 * time.Millisecond)
	}

	s, err := m.CreateService(
		WindowsServiceName,
		svcExe,
		mgr.Config{
			DisplayName: WindowsServiceDisplayName,
			Description: "Optional Linger system service enabling end-to-end encrypted remote control across UAC, elevated windows, and lock screens.",
			StartType:   mgr.StartAutomatic,
		},
		"--state-dir", stateDir,
		"--worker-exe", workerExe,
	)
	if err != nil {
		return fmt.Errorf("CreateService: %w", err)
	}
	defer s.Close()

	if err := s.Start(); err != nil {
		return fmt.Errorf("StartService: %w", err)
	}
	return nil
}

func stopAndDeleteWindowsService() error {
	m, err := mgr.Connect()
	if err != nil {
		return fmt.Errorf("connect SCM: %w", err)
	}
	defer m.Disconnect()

	s, err := m.OpenService(WindowsServiceName)
	if err != nil {
		return nil // already absent
	}
	defer s.Close()

	_, _ = s.Control(svc.Stop)
	waitServiceStopped(s, 10*time.Second)
	if err := s.Delete(); err != nil {
		return fmt.Errorf("DeleteService: %w", err)
	}
	return nil
}

func waitServiceStopped(s *mgr.Service, timeout time.Duration) {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		st, err := s.Query()
		if err != nil || st.State == svc.Stopped {
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
}

func applyDirectorySDDL(path, sddl string) error {
	sd, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		return err
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		return err
	}
	return windows.SetNamedSecurityInfo(
		path,
		windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION,
		nil,
		nil,
		dacl,
		nil,
	)
}

func copyBinary(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	data, err := io.ReadAll(in)
	if err != nil {
		return err
	}
	return writeFileAtomic(dst, data, 0o755)
}
