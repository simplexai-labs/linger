package winhelper

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"testing"
	"time"
)

type memSASStore struct {
	exists bool
	value  uint32
	writes []uint32
	dels   int
}

func (m *memSASStore) Read() (uint32, bool, error) { return m.value, m.exists, nil }
func (m *memSASStore) Write(v uint32) error {
	m.exists = true
	m.value = v
	m.writes = append(m.writes, v)
	return nil
}
func (m *memSASStore) Delete() error {
	m.exists = false
	m.value = 0
	m.dels++
	return nil
}

func TestBuildUserPipeSDDLRejectsBroadPrincipals(t *testing.T) {
	sddl, err := BuildUserPipeSDDL("S-1-5-21-3623811015-3361044348-30300820-1001")
	if err != nil {
		t.Fatal(err)
	}
	want := "D:P(A;;GA;;;SY)(A;;GRGW;;;S-1-5-21-3623811015-3361044348-30300820-1001)"
	if sddl != want {
		t.Fatalf("sddl = %q, want %q", sddl, want)
	}
	for _, bad := range []string{"", "WD", "AU", "BU", "S-1-1-0", "S-1-5-18", "S-1-5-21-1-2-3;evil"} {
		if _, err := BuildUserPipeSDDL(bad); err == nil {
			t.Errorf("expected invalid SID %q to be rejected", bad)
		}
	}
}

func TestPluggableCallerVerifierModes(t *testing.T) {
	fakeExe := []byte("MZ-fake-teamhub-binary-v0.2.11")
	sum := sha256.Sum256(fakeExe)
	hashHex := hex.EncodeToString(sum[:])

	t.Run("sha256_pinned Canary mode", func(t *testing.T) {
		m := PinnedCallerManifest{
			VerifierMode:      VerifierModeSHA256Pinned,
			AuthorizedUserSID: "S-1-5-21-100-200-300-1001",
			TeamHubSHA256Hex:  hashHex,
		}
		if err := m.Validate(); err != nil {
			t.Fatal(err)
		}
		if _, err := m.VerifyPinnedSHA256Reader(bytes.NewReader(fakeExe)); err != nil {
			t.Fatalf("expected matching binary to verify: %v", err)
		}
		if _, err := m.VerifyPinnedSHA256Reader(bytes.NewReader([]byte("tampered-binary"))); !errors.Is(err, ErrCallerNotVerified) {
			t.Fatalf("expected ErrCallerNotVerified for tampered binary, got %v", err)
		}
	})

	t.Run("winverifytrust_cert Production mode", func(t *testing.T) {
		certFP := hex.EncodeToString(bytes.Repeat([]byte{0xAB}, 32))
		m := PinnedCallerManifest{
			VerifierMode:        VerifierModeWinVerifyTrustCert,
			AuthorizedUserSID:   "S-1-5-21-100-200-300-1001",
			SignerCertSHA256Hex: certFP,
		}
		if err := m.Validate(); err != nil {
			t.Fatal(err)
		}
		if err := m.VerifyCertThumbprint(certFP); err != nil {
			t.Fatalf("expected matching cert thumbprint to verify: %v", err)
		}
		if err := m.VerifyCertThumbprint(hex.EncodeToString(bytes.Repeat([]byte{0xCD}, 32))); !errors.Is(err, ErrCallerNotVerified) {
			t.Fatalf("expected ErrCallerNotVerified for wrong cert, got %v", err)
		}
	})
}

func TestScopedSASPolicyEngine(t *testing.T) {
	t.Run("absent key temporarily writes 1 and restores deletion", func(t *testing.T) {
		store := &memSASStore{exists: false}
		var observedDuringSAS uint32
		clock := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
		eng := &ScopedSASPolicyEngine{
			Store:    store,
			Cooldown: 2 * time.Second,
			Now:      func() time.Time { return clock },
			SendSAS: func() error {
				observedDuringSAS = store.value
				return nil
			},
		}
		if err := eng.TriggerSAS(); err != nil {
			t.Fatal(err)
		}
		if observedDuringSAS != 1 {
			t.Fatalf("expected SoftwareSASGeneration=1 during SendSAS, got %d", observedDuringSAS)
		}
		if store.exists || store.dels != 1 {
			t.Fatalf("expected registry key deleted after SendSAS, exists=%v dels=%d", store.exists, store.dels)
		}
		// Immediate retry hits 2s rate limit.
		if err := eng.TriggerSAS(); !errors.Is(err, ErrSASRateLimited) {
			t.Fatalf("expected ErrSASRateLimited, got %v", err)
		}
		clock = clock.Add(2100 * time.Millisecond)
		if err := eng.TriggerSAS(); err != nil {
			t.Fatalf("expected SAS allowed after cooldown: %v", err)
		}
	})

	t.Run("enterprise policy 0 is never overridden", func(t *testing.T) {
		store := &memSASStore{exists: true, value: 0}
		called := false
		eng := &ScopedSASPolicyEngine{
			Store: store,
			SendSAS: func() error {
				called = true
				return nil
			},
		}
		allowed, err := eng.ProbeSASAllowed()
		if err != nil || allowed {
			t.Fatalf("expected ProbeSASAllowed=false, got (%v, %v)", allowed, err)
		}
		if err := eng.TriggerSAS(); !errors.Is(err, ErrSASPolicyDisabled) {
			t.Fatalf("expected ErrSASPolicyDisabled, got %v", err)
		}
		if called || len(store.writes) > 0 || store.value != 0 {
			t.Fatalf("enterprise policy 0 must not be touched: called=%v writes=%v val=%d", called, store.writes, store.value)
		}
	})

	t.Run("apps-only policy 2 temporarily sets 3 and restores 2", func(t *testing.T) {
		store := &memSASStore{exists: true, value: 2}
		var seen uint32
		eng := &ScopedSASPolicyEngine{
			Store: store,
			SendSAS: func() error {
				seen = store.value
				return nil
			},
		}
		if err := eng.TriggerSAS(); err != nil {
			t.Fatal(err)
		}
		if seen != 3 || !store.exists || store.value != 2 {
			t.Fatalf("expected seen=3 and restored=2, got seen=%d exists=%v val=%d", seen, store.exists, store.value)
		}
	})

	t.Run("backup and exact restore on uninstall", func(t *testing.T) {
		dir := t.TempDir()
		store := &memSASStore{exists: false}
		if err := SaveSASBackup(store, dir); err != nil {
			t.Fatal(err)
		}
		_ = store.Write(1) // simulate interrupted SAS
		if err := RestoreSASBackup(store, dir); err != nil {
			t.Fatal(err)
		}
		if store.exists {
			t.Fatal("expected uninstall restore to delete previously absent key")
		}
	})
}
