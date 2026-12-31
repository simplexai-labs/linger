// Package winhelper implements the Windows 11 Phase B-1 optional privileged
// remote helper components: pluggable caller verification (sha256_pinned for
// Canary -> winverifytrust_cert for Azure Trusted Signing), Scoped SendSAS
// policy management, Session 0 LocalSystem service orchestration, Session-N
// desktop worker capture/input, and zero-orphan installation/uninstallation.
package winhelper

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

const (
	// WindowsServiceName is the SCM service identifier for the Session 0 helper.
	WindowsServiceName = "LingerRemoteHelper"
	// WindowsServiceDisplayName is shown in Windows Services (services.msc).
	WindowsServiceDisplayName = "Linger Privileged Remote Helper"
	// WindowsSystemOnlySDDL restricts the internal Session 0 <-> Session-N worker pipe strictly to SYSTEM.
	WindowsSystemOnlySDDL = "D:P(A;;GA;;;SY)"
	// WindowsStateDirSDDL locks %ProgramData%\LingerHelper strictly to SYSTEM and Administrators.
	WindowsStateDirSDDL = "D:P(A;OICI;GA;;;SY)(A;OICI;GA;;;BA)"
	// WindowsInstallDirSDDL grants SYSTEM and Administrators full control and Users read-execute only.
	WindowsInstallDirSDDL = "D:P(A;OICI;GA;;;SY)(A;OICI;GA;;;BA)(A;OICI;GRGX;;;BU)"

	// VerifierModeSHA256Pinned pins the TeamHub executable SHA-256 at UAC install time (Canary track).
	VerifierModeSHA256Pinned = "sha256_pinned"
	// VerifierModeWinVerifyTrustCert verifies Handle-Pinned Authenticode + publisher thumbprint (Production track).
	VerifierModeWinVerifyTrustCert = "winverifytrust_cert"

	// PinnedCallerFile is stored inside %ProgramData%\LingerHelper\ (SYSTEM/Admin ACL).
	PinnedCallerFile = "pinned_caller.json"
	// SASBackupFile records the pre-install SoftwareSASGeneration state for exact uninstall restoration.
	SASBackupFile = "sas_backup.json"

	// DefaultSASCooldown limits SendSAS calls to at most once every 2 seconds.
	DefaultSASCooldown = 2 * time.Second
)

var (
	// ErrSASPolicyDisabled indicates enterprise Group Policy explicitly disabled SoftwareSASGeneration (0).
	ErrSASPolicyDisabled = errors.New("enterprise policy disables software SAS generation")
	// ErrSASRateLimited indicates SendSAS was invoked inside the 2-second cooldown window.
	ErrSASRateLimited = errors.New("SendSAS rate limited")
	// ErrCallerNotVerified indicates the connecting Named Pipe peer failed code-integrity checks.
	ErrCallerNotVerified = errors.New("Windows Named Pipe caller failed verification")

	validUserSIDPattern = regexp.MustCompile(`^S-1-5-21-[0-9]+-[0-9]+-[0-9]+-[0-9]+$`)
	validSHA256Hex      = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// BuildUserPipeSDDL constructs a protected non-inheriting Named Pipe DACL
// permitting only NT AUTHORITY\SYSTEM and the single authorized console user SID.
func BuildUserPipeSDDL(authorizedUserSID string) (string, error) {
	sid := strings.TrimSpace(authorizedUserSID)
	if !validUserSIDPattern.MatchString(sid) {
		return "", fmt.Errorf("invalid Windows user SID %q", authorizedUserSID)
	}
	return fmt.Sprintf("D:P(A;;GA;;;SY)(A;;GRGW;;;%s)", sid), nil
}

// PinnedCallerManifest persists the pluggable Windows Named Pipe verifier
// policy inside %ProgramData%\LingerHelper\pinned_caller.json.
type PinnedCallerManifest struct {
	VerifierMode        string    `json:"verifier_mode"`
	AuthorizedUserSID   string    `json:"authorized_user_sid"`
	TeamHubSHA256Hex    string    `json:"teamhub_sha256_hex,omitempty"`
	TeamHubPath         string    `json:"teamhub_path,omitempty"`
	SignerCertSHA256Hex string    `json:"signer_cert_sha256_hex,omitempty"`
	UpdatedAt           time.Time `json:"updated_at"`
}

// Validate ensures the manifest fails closed if any required trust anchor is absent.
func (m PinnedCallerManifest) Validate() error {
	if _, err := BuildUserPipeSDDL(m.AuthorizedUserSID); err != nil {
		return err
	}
	switch m.VerifierMode {
	case VerifierModeSHA256Pinned:
		if !validSHA256Hex.MatchString(strings.ToLower(m.TeamHubSHA256Hex)) {
			return errors.New("sha256_pinned requires a 64-char lowercase hex TeamHub SHA-256")
		}
		return nil
	case VerifierModeWinVerifyTrustCert:
		if !validSHA256Hex.MatchString(strings.ToLower(m.SignerCertSHA256Hex)) {
			return errors.New("winverifytrust_cert requires a 64-char lowercase hex signer certificate SHA-256")
		}
		return nil
	default:
		return fmt.Errorf("unsupported Windows verifier_mode %q", m.VerifierMode)
	}
}

// VerifyPinnedSHA256Reader hashes an already-opened, share-locked executable
// handle (never re-opening by path) and checks constant-time equality with manifest.
func (m PinnedCallerManifest) VerifyPinnedSHA256Reader(r io.Reader) (string, error) {
	if m.VerifierMode != VerifierModeSHA256Pinned {
		return "", fmt.Errorf("%w: manifest mode is %q, not sha256_pinned", ErrCallerNotVerified, m.VerifierMode)
	}
	wantHex := strings.ToLower(strings.TrimSpace(m.TeamHubSHA256Hex))
	if !validSHA256Hex.MatchString(wantHex) {
		return "", fmt.Errorf("%w: invalid pinned hash", ErrCallerNotVerified)
	}
	h := sha256.New()
	if _, err := io.Copy(h, r); err != nil {
		return "", fmt.Errorf("%w: hash caller image: %v", ErrCallerNotVerified, err)
	}
	gotHex := hex.EncodeToString(h.Sum(nil))
	if subtle.ConstantTimeCompare([]byte(gotHex), []byte(wantHex)) != 1 {
		return gotHex, fmt.Errorf("%w: TeamHub binary SHA-256 mismatch", ErrCallerNotVerified)
	}
	return gotHex, nil
}

// VerifyCertThumbprint checks constant-time equality of a WinVerifyTrust-validated
// signer certificate thumbprint against the pinned Azure Trusted Signing / EV cert.
func (m PinnedCallerManifest) VerifyCertThumbprint(certSHA256Hex string) error {
	if m.VerifierMode != VerifierModeWinVerifyTrustCert {
		return fmt.Errorf("%w: manifest mode is %q, not winverifytrust_cert", ErrCallerNotVerified, m.VerifierMode)
	}
	wantHex := strings.ToLower(strings.TrimSpace(m.SignerCertSHA256Hex))
	gotHex := strings.ToLower(strings.TrimSpace(certSHA256Hex))
	if !validSHA256Hex.MatchString(wantHex) || !validSHA256Hex.MatchString(gotHex) {
		return fmt.Errorf("%w: malformed certificate thumbprint", ErrCallerNotVerified)
	}
	if subtle.ConstantTimeCompare([]byte(gotHex), []byte(wantHex)) != 1 {
		return fmt.Errorf("%w: signer certificate thumbprint mismatch", ErrCallerNotVerified)
	}
	return nil
}

// LoadPinnedCallerManifest reads and validates pinned_caller.json from stateDir.
func LoadPinnedCallerManifest(stateDir string) (PinnedCallerManifest, error) {
	raw, err := os.ReadFile(filepath.Join(stateDir, PinnedCallerFile))
	if err != nil {
		return PinnedCallerManifest{}, err
	}
	var m PinnedCallerManifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return PinnedCallerManifest{}, err
	}
	if err := m.Validate(); err != nil {
		return PinnedCallerManifest{}, err
	}
	return m, nil
}

// SavePinnedCallerManifest atomically persists pinned_caller.json in stateDir.
func SavePinnedCallerManifest(stateDir string, m PinnedCallerManifest) error {
	if err := m.Validate(); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	return writeFileAtomic(filepath.Join(stateDir, PinnedCallerFile), raw, 0o600)
}

// HashFileSHA256 computes the lowercase hex SHA-256 of a local executable file.
func HashFileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// SASBackupRecord records the original pre-install SoftwareSASGeneration registry state.
type SASBackupRecord struct {
	Existed bool   `json:"existed"`
	Value   uint32 `json:"value,omitempty"`
}

// SASRegistryStore abstracts HKLM\SOFTWARE\Microsoft\Windows\CurrentVersion\Policies\System\SoftwareSASGeneration.
type SASRegistryStore interface {
	Read() (value uint32, exists bool, err error)
	Write(value uint32) error
	Delete() error
}

// ScopedSASPolicyEngine implements single-use temporary SoftwareSASGeneration
// enablement with immediate restoration and strict respect for enterprise policy=0.
type ScopedSASPolicyEngine struct {
	Store    SASRegistryStore
	SendSAS  func() error
	Cooldown time.Duration
	Now      func() time.Time

	mu       sync.Mutex
	lastSent time.Time
}

// ProbeSASAllowed reports whether Group Policy permits software SAS injection.
func (e *ScopedSASPolicyEngine) ProbeSASAllowed() (bool, error) {
	if e == nil || e.Store == nil {
		return false, errors.New("SAS registry store unconfigured")
	}
	val, exists, err := e.Store.Read()
	if err != nil {
		return false, err
	}
	if exists && val == 0 {
		return false, nil
	}
	return true, nil
}

// TriggerSAS enforces the 2s rate limit, refuses to override enterprise value 0,
// temporarily enables bit 0 (services = 1) when needed, calls SendSAS(FALSE),
// and unconditionally restores the exact prior registry state before returning.
func (e *ScopedSASPolicyEngine) TriggerSAS() error {
	if e == nil || e.Store == nil || e.SendSAS == nil {
		return errors.New("SAS engine unconfigured")
	}
	nowFn := e.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	cooldown := e.Cooldown
	if cooldown <= 0 {
		cooldown = DefaultSASCooldown
	}

	e.mu.Lock()
	defer e.mu.Unlock()

	now := nowFn()
	if !e.lastSent.IsZero() && now.Sub(e.lastSent) < cooldown {
		return ErrSASRateLimited
	}

	origVal, existed, err := e.Store.Read()
	if err != nil {
		return fmt.Errorf("read SoftwareSASGeneration: %w", err)
	}
	if existed && origVal == 0 {
		// Enterprise Group Policy explicitly disabled software SAS; never override.
		return ErrSASPolicyDisabled
	}

	modified := false
	if !existed {
		if err := e.Store.Write(1); err != nil {
			return fmt.Errorf("temporarily enable SoftwareSASGeneration: %w", err)
		}
		modified = true
	} else if origVal&1 == 0 {
		if err := e.Store.Write(origVal | 1); err != nil {
			return fmt.Errorf("temporarily add service SAS bit: %w", err)
		}
		modified = true
	}
	if modified {
		defer func() {
			if !existed {
				_ = e.Store.Delete()
			} else {
				_ = e.Store.Write(origVal)
			}
		}()
	}

	if err := e.SendSAS(); err != nil {
		return err
	}
	e.lastSent = nowFn()
	return nil
}

// RestoreSASBackup restores SoftwareSASGeneration to its pre-install state during uninstall.
func RestoreSASBackup(store SASRegistryStore, stateDir string) error {
	if store == nil {
		return nil
	}
	raw, err := os.ReadFile(filepath.Join(stateDir, SASBackupFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var rec SASBackupRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		return err
	}
	if !rec.Existed {
		return store.Delete()
	}
	return store.Write(rec.Value)
}

// SaveSASBackup snapshots SoftwareSASGeneration before installing the Windows helper.
func SaveSASBackup(store SASRegistryStore, stateDir string) error {
	if store == nil {
		return nil
	}
	val, exists, err := store.Read()
	if err != nil {
		return err
	}
	raw, err := json.MarshalIndent(SASBackupRecord{Existed: exists, Value: val}, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	return writeFileAtomic(filepath.Join(stateDir, SASBackupFile), raw, 0o600)
}

func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	ok := false
	defer func() {
		if !ok {
			_ = os.Remove(tmpPath)
		}
	}()
	_ = tmp.Chmod(perm)
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return err
	}
	ok = true
	return nil
}
