// Package daemon implements the optional system-level privileged remote helper
// runtime shared between macOS (LaunchDaemon + Screen Sharing bridge) and
// Windows (LocalSystem service + Session-N worker).
package daemon

import (
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/simplexai-labs/linger/apps/teamhub/internal/privhelper/ipc"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/privhelper/proto"
)

const (
	helperKeyFile        = "helper.key"
	authorizedPhonesFile = "authorized_phones.json"
	helperConfigFile     = "config.json"
)

// HelperConfig holds persistent helper settings stored in the root/SYSTEM directory.
type HelperConfig struct {
	ComputerID    string `json:"computer_id"`
	EnabledByUser bool   `json:"enabled_by_user"`
	AccountHint   string `json:"account_hint,omitempty"`
}

// StoredPhone represents one phone explicitly authorized via a local OS admin ceremony.
type StoredPhone struct {
	PhoneID           string    `json:"phone_id"`
	PhoneName         string    `json:"phone_name"`
	PublicKeyB64      string    `json:"public_key_b64"`
	PubkeyFingerprint string    `json:"pubkey_fingerprint"`
	AuthorizedAt      time.Time `json:"authorized_at"`
	Revoked           bool      `json:"revoked,omitempty"`
}

// TrustStore owns the helper's static X25519 key pair, configuration, and
// authorized phone whitelist inside a root/SYSTEM-only directory.
type TrustStore struct {
	dir string

	mu     sync.RWMutex
	key    proto.StaticKey
	cfg    HelperConfig
	phones []StoredPhone
}

// OpenTrustStore loads or initializes the trust store in dir with 0700/0600 permissions.
func OpenTrustStore(dir string) (*TrustStore, error) {
	if strings.TrimSpace(dir) == "" {
		return nil, errors.New("trust store directory is required")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create trust store dir: %w", err)
	}
	s := &TrustStore{dir: dir}
	if err := s.loadOrCreateKey(); err != nil {
		return nil, err
	}
	if err := s.loadConfig(); err != nil {
		s.key.Zero()
		return nil, err
	}
	if err := s.loadPhones(); err != nil {
		s.key.Zero()
		return nil, err
	}
	return s, nil
}

// Close wipes the static private key from memory.
func (s *TrustStore) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.key.Zero()
}

// StaticKey returns a copy of the helper's X25519 key pair.
func (s *TrustStore) StaticKey() proto.StaticKey {
	s.mu.RLock()
	defer s.mu.RUnlock()
	priv := s.key.Private()
	if len(priv) != 32 {
		return proto.StaticKey{}
	}
	defer clear(priv)
	copied, err := proto.NewStaticKey(priv)
	if err != nil {
		return proto.StaticKey{}
	}
	return copied
}

// PublicBase64 returns the standard base64 32-byte helper static public key.
func (s *TrustStore) PublicBase64() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.key.PublicBase64()
}

// Fingerprint returns the first 8 lowercase hex chars of SHA-256(public_key).
func (s *TrustStore) Fingerprint() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.key.Fingerprint()
}

// Config returns a snapshot of the persisted helper config.
func (s *TrustStore) Config() HelperConfig {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cfg
}

// UpdateConfig persists updated configuration atomically.
func (s *TrustStore) UpdateConfig(cfg HelperConfig) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := writeAtomicJSON(filepath.Join(s.dir, helperConfigFile), cfg, 0o600); err != nil {
		return err
	}
	s.cfg = cfg
	return nil
}

// SetEnabled atomically toggles enabled_by_user.
func (s *TrustStore) SetEnabled(enabled bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := s.cfg
	next.EnabledByUser = enabled
	if err := writeAtomicJSON(filepath.Join(s.dir, helperConfigFile), next, 0o600); err != nil {
		return err
	}
	s.cfg = next
	return nil
}

// AuthorizePhone adds or updates an authorized phone in the root/SYSTEM store.
// This method is intentionally NOT wired to any TeamHub IPC endpoint; it may
// only be called from an elevated local administrator CLI ceremony.
func (s *TrustStore) AuthorizePhone(phoneID, phoneName string, pubKey []byte, now time.Time) (StoredPhone, error) {
	phoneID = strings.TrimSpace(phoneID)
	phoneName = strings.TrimSpace(phoneName)
	if phoneID == "" {
		return StoredPhone{}, errors.New("phone_id is required")
	}
	if len(pubKey) != 32 {
		return StoredPhone{}, errors.New("phone public key must be 32 bytes")
	}
	if phoneName == "" {
		phoneName = "Phone"
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	entry := StoredPhone{
		PhoneID:           phoneID,
		PhoneName:         phoneName,
		PublicKeyB64:      base64.StdEncoding.EncodeToString(pubKey),
		PubkeyFingerprint: proto.PublicKeyFingerprint(pubKey),
		AuthorizedAt:      now.UTC(),
		Revoked:           false,
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	next := make([]StoredPhone, 0, len(s.phones)+1)
	replaced := false
	for _, existing := range s.phones {
		if existing.PhoneID == phoneID {
			next = append(next, entry)
			replaced = true
		} else {
			next = append(next, existing)
		}
	}
	if !replaced {
		next = append(next, entry)
	}
	if err := writeAtomicJSON(filepath.Join(s.dir, authorizedPhonesFile), next, 0o600); err != nil {
		return StoredPhone{}, err
	}
	s.phones = next
	return entry, nil
}

// RevokePhone removes phoneID from active authorization immediately.
// Returns (true, nil) if an active phone was revoked, (false, nil) if already absent.
func (s *TrustStore) RevokePhone(phoneID string) (bool, error) {
	phoneID = strings.TrimSpace(phoneID)
	if phoneID == "" {
		return false, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	changed := false
	next := make([]StoredPhone, 0, len(s.phones))
	for _, p := range s.phones {
		if p.PhoneID == phoneID {
			changed = true
			continue
		}
		next = append(next, p)
	}
	if !changed {
		return false, nil
	}
	if err := writeAtomicJSON(filepath.Join(s.dir, authorizedPhonesFile), next, 0o600); err != nil {
		return false, err
	}
	s.phones = next
	return true, nil
}

// LookupAuthorizedPhone searches the authorized phone list using constant-time
// public key comparison so timing leaks cannot distinguish stored keys.
func (s *TrustStore) LookupAuthorizedPhone(peerStaticPub []byte) (StoredPhone, bool) {
	if len(peerStaticPub) != 32 {
		return StoredPhone{}, false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	var matched StoredPhone
	found := false
	for _, p := range s.phones {
		if p.Revoked {
			continue
		}
		raw, err := proto.ParsePublicKeyBase64(p.PublicKeyB64)
		if err != nil || len(raw) != 32 {
			continue
		}
		if subtle.ConstantTimeCompare(raw, peerStaticPub) == 1 {
			matched = p
			found = true
		}
	}
	return matched, found
}

// IsPhoneIDAuthorized reports whether phoneID is currently active in the trust store.
func (s *TrustStore) IsPhoneIDAuthorized(phoneID string) bool {
	if strings.TrimSpace(phoneID) == "" {
		return false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, p := range s.phones {
		if !p.Revoked && p.PhoneID == phoneID {
			return true
		}
	}
	return false
}

// AuthorizedPhones returns non-revoked phone metadata safe for desktop Settings display.
func (s *TrustStore) AuthorizedPhones() []ipc.AuthorizedPhone {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]ipc.AuthorizedPhone, 0, len(s.phones))
	for _, p := range s.phones {
		if p.Revoked {
			continue
		}
		out = append(out, ipc.AuthorizedPhone{
			PhoneID:           p.PhoneID,
			PhoneName:         p.PhoneName,
			PubkeyFingerprint: p.PubkeyFingerprint,
			AuthorizedAt:      p.AuthorizedAt,
		})
	}
	slices.SortFunc(out, func(a, b ipc.AuthorizedPhone) int {
		if a.AuthorizedAt.After(b.AuthorizedAt) {
			return -1
		}
		if a.AuthorizedAt.Before(b.AuthorizedAt) {
			return 1
		}
		return strings.Compare(a.PhoneID, b.PhoneID)
	})
	return out
}

func (s *TrustStore) loadOrCreateKey() error {
	path := filepath.Join(s.dir, helperKeyFile)
	raw, err := os.ReadFile(path)
	if err == nil {
		defer clear(raw)
		if len(raw) != 32 {
			return fmt.Errorf("invalid helper key length %d", len(raw))
		}
		key, err := proto.NewStaticKey(raw)
		if err != nil {
			return err
		}
		s.key = key
		return nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("read helper key: %w", err)
	}
	key, err := proto.GenerateStaticKey()
	if err != nil {
		return err
	}
	priv := key.Private()
	defer clear(priv)
	if err := writeAtomicBytes(path, priv, 0o600); err != nil {
		key.Zero()
		return err
	}
	s.key = key
	return nil
}

func (s *TrustStore) loadConfig() error {
	path := filepath.Join(s.dir, helperConfigFile)
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		s.cfg = HelperConfig{EnabledByUser: true}
		return nil
	}
	if err != nil {
		return fmt.Errorf("read helper config: %w", err)
	}
	var cfg HelperConfig
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return fmt.Errorf("parse helper config: %w", err)
	}
	s.cfg = cfg
	return nil
}

func (s *TrustStore) loadPhones() error {
	path := filepath.Join(s.dir, authorizedPhonesFile)
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		s.phones = nil
		return nil
	}
	if err != nil {
		return fmt.Errorf("read authorized phones: %w", err)
	}
	var phones []StoredPhone
	if err := json.Unmarshal(raw, &phones); err != nil {
		return fmt.Errorf("parse authorized phones: %w", err)
	}
	s.phones = phones
	return nil
}

func writeAtomicJSON(path string, value any, perm os.FileMode) error {
	raw, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	return writeAtomicBytes(path, raw, perm)
}

func writeAtomicBytes(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	success := false
	defer func() {
		if !success {
			_ = os.Remove(tmpPath)
		}
	}()
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return err
	}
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
	success = true
	return nil
}
