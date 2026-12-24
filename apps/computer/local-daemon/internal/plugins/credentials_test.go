package plugins

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	wire "github.com/simplexai-labs/linger/contracts-go/runnergateway"
	"github.com/zalando/go-keyring"
)

// Unit tests must never modify the developer's system keychain.
func TestMain(m *testing.M) {
	keyring.MockInit()
	accessVault = systemVault
	os.Exit(m.Run())
}

func TestSealedCredentialRestart(t *testing.T) {
	opts := Options{StateDirectory: t.TempDir()}
	m := NewManager(opts)
	if err := m.writeStore(storedState{Plugins: map[string]storedPluginEntry{
		"demo": {Enabled: new(true), Env: map[string]string{"TOKEN": "old-value"}},
	}}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(m.storePath())
	if err != nil || bytes.Contains(data, []byte("old-value")) {
		t.Fatal("unprotected credential")
	}
	state, err := NewManager(opts).readStore()
	if err != nil || state.Plugins["demo"].Env["TOKEN"] != "old-value" {
		t.Fatal("lost credential after restart")
	}
	if err := keyring.Delete(pluginVaultName, m.keyAccount()); err != nil {
		t.Fatal(err)
	}
	if cached, err := m.readStore(); err != nil || cached.Plugins["demo"].Env["TOKEN"] != "old-value" {
		t.Fatal("warm read queried the vault")
	}
	if cold, err := NewManager(opts).readStore(); err != nil || cold.Plugins["demo"].locked == nil || cold.Plugins["demo"].enabled() {
		t.Fatal("cold start authorized inaccessible credentials")
	}
	after, _ := os.ReadFile(m.storePath())
	if !bytes.Equal(after, data) {
		t.Fatal("replaced inaccessible settings")
	}
}

func TestClearLastCredential(t *testing.T) {
	m := NewManager(Options{StateDirectory: t.TempDir()})
	if err := m.writeStore(storedState{Plugins: map[string]storedPluginEntry{"one": {Env: map[string]string{"TOKEN": "private"}}}}); err != nil {
		t.Fatal(err)
	}
	state, err := m.readStore()
	if err != nil {
		t.Fatal(err)
	}
	delete(state.Plugins, "one")
	if err := m.writeStore(state); err != nil {
		t.Fatal(err)
	}
	if _, err := keyring.Get(pluginVaultName, m.keyAccount()); !errors.Is(err, keyring.ErrNotFound) {
		t.Fatal("key retained after last credential cleared")
	}
	if _, err := m.readStore(); err != nil {
		t.Fatal(err)
	}
}

func TestVaultTimeoutSerializesLateCompletion(t *testing.T) {
	unblock := make(chan struct{})
	defer close(unblock)
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if _, err := boundedVault(ctx, func() ([]byte, error) { <-unblock; return nil, nil }); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	if _, err := boundedVault(ctx, func() ([]byte, error) { panic("overlapping keyring writes") }); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
}

func TestKeychainRejectsMalformedAccountsBeforeAccess(t *testing.T) {
	for _, action := range []string{"open", "delete", "create"} {
		if _, err := keychainVault(t.Context(), action, "unused"); err == nil {
			t.Fatal("invalid account accepted")
		}
	}
}

func TestGrantOnlyStoreUsesCurrentFormatWithoutVault(t *testing.T) {
	opts := Options{StateDirectory: t.TempDir()}
	m := NewManager(opts)
	defer m.Close()
	if err := m.writeStore(storedState{Plugins: map[string]storedPluginEntry{"demo": {Enabled: new(true)}}}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(m.storePath())
	if err != nil || !bytes.Contains(data, []byte(sealedSchema)) {
		t.Fatal("unexpected settings format")
	}
	cold := NewManager(opts)
	defer cold.Close()
	state, err := cold.readStore()
	if err != nil || !state.Plugins["demo"].enabled() || cold.vaultUnavailable || cold.wrappingKey != nil {
		t.Fatal("reading a public grant required a vault")
	}
	unsupported := []byte(`{"schema":"unknown","plugins":{"demo":{"enabled":true}}}`)
	if err := os.WriteFile(m.storePath(), unsupported, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := cold.readStore(); err == nil {
		t.Fatal("accepted unknown settings")
	}
	if after, err := os.ReadFile(m.storePath()); err != nil || !bytes.Equal(after, unsupported) {
		t.Fatal("rewrote unsupported settings")
	}
}

func TestProvisionedKeyMustBePrivate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "local-plugins.key")
	if err := os.WriteFile(path, []byte(base64.StdEncoding.EncodeToString(make([]byte, 32))+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if key, err := readFileKey(path); err != nil || len(key) != 32 {
		t.Fatal("private file key rejected")
	}
	if runtime.GOOS == "windows" {
		return
	}
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := readFileKey(path); err == nil {
		t.Fatal("public key file accepted")
	}
}

func lockTestVault(t *testing.T, seed *Manager) func() {
	t.Helper()
	account := seed.keyAccount()
	saved, err := keyring.Get(pluginVaultName, account)
	if err != nil {
		t.Fatal(err)
	}
	if err := keyring.Delete(pluginVaultName, account); err != nil {
		t.Fatal(err)
	}
	return func() {
		if err := keyring.Set(pluginVaultName, account, saved); err != nil {
			t.Fatal(err)
		}
	}
}

func TestLockedCredentialDoesNotSuspendOtherSkills(t *testing.T) {
	opts := Options{StateDirectory: t.TempDir(), PluginsDirectory: t.TempDir()}
	seed := NewManager(opts)
	state := storedState{AllowUnverified: true, Plugins: map[string]storedPluginEntry{}}
	for _, id := range []string{"notes", "sync", "tasks"} {
		pkg := filepath.Join(opts.PluginsDirectory, id)
		dir := filepath.Join(pkg, "skills", id)
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(pkg, "manifest.json"), []byte(`{"id":"`+id+`","name":"Test","allowed_env":[{"key":"TOKEN","label":"Token","secret":true}]}`), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("---\nname: "+id+"\ndescription: A test\n---\nTest."), 0600); err != nil {
			t.Fatal(err)
		}
		entry := storedPluginEntry{Fingerprint: consent(t, seed, id), Enabled: boolPtrForTest(true)}
		if id != "notes" {
			entry.Env = map[string]string{"TOKEN": "private-value"}
			entry.OAuth = map[string]oauthGrant{"example": {ID: "sample", Refresh: "private-refresh"}}
		}
		state.Plugins[id] = entry
	}
	if err := seed.writeStore(state); err != nil {
		t.Fatal(err)
	}
	lookup := accessVault
	defer func() { accessVault = lookup }()
	t.Run("retry of one damaged record preserves the verified key", func(t *testing.T) {
		defer func() { accessVault = lookup }()
		m := NewManager(Options{StateDirectory: t.TempDir(), PluginsDirectory: opts.PluginsDirectory})
		defer m.Close()
		damaged := state
		damaged.Plugins = maps.Clone(state.Plugins)
		entry := damaged.Plugins["sync"]
		entry.Env, entry.OAuth, entry.locked = nil, nil, []byte("unreadable record")
		damaged.Plugins["sync"] = entry
		if err := m.writeStore(damaged); err != nil {
			t.Fatal(err)
		}
		m.Discover(t.Context(), nil)
		accessVault = func(string, string) ([]byte, error) {
			t.Error("retried a verified key")
			return nil, context.Canceled
		}
		diag, err := m.Configure(t.Context(), ConfigureInput{PluginID: "sync", Fingerprint: entry.Fingerprint})
		if err != nil || diag.Enabled || diag.Error == nil || diag.Error.Code != "PLUGIN_CREDENTIALS_LOCKED" {
			t.Fatalf("damaged record was not isolated: %+v, %v", diag, err)
		}
		for _, snap := range []Snapshot{m.MonitorSnapshot(t.Context()), m.Discover(t.Context(), nil)} {
			if sibling := snap.Plugins[2]; !sibling.Enabled || sibling.Status != "ready" || len(sibling.Skills) != 1 {
				t.Fatal("retry revoked a healthy sibling")
			}
		}
	})
	t.Run("retry reloads a stale cached key", func(t *testing.T) {
		defer func() { accessVault = lookup }()
		accessVault = func(string, string) ([]byte, error) { return make([]byte, 32), nil }
		stale := NewManager(opts)
		defer stale.Close()
		stale.Discover(t.Context(), nil)
		if !stale.vaultUnavailable || stale.wrappingKey != nil {
			t.Fatal("retained a key that could not open any credential")
		}
		accessVault = lookup
		diag, err := stale.Configure(t.Context(), ConfigureInput{PluginID: "sync", Fingerprint: state.Plugins["sync"].Fingerprint})
		if err != nil || !diag.Enabled || diag.Error != nil || !stale.MonitorSnapshot(t.Context()).Plugins[2].Enabled {
			t.Fatalf("retry did not restore credentials: %v", err)
		}
	})
	attempts := 0
	accessVault = func(action, account string) ([]byte, error) {
		attempts++
		if attempts <= 2 {
			return nil, context.DeadlineExceeded
		}
		return lookup(action, account)
	}
	cold := NewManager(opts)
	defer cold.Close()
	check := func() {
		t.Helper()
		snap := cold.Discover(t.Context(), nil)
		if snap.PluginInventory == nil || !snap.AllowUnverified || len(snap.Plugins) != 3 || len(snap.Plugins[0].Skills) != 1 || !snap.Plugins[0].Enabled {
			t.Fatal("wrong grant projection while locked")
		}
		for _, diag := range snap.Plugins[1:] {
			if diag.Enabled || diag.Status != "error" || diag.Error == nil || diag.Error.Code != "PLUGIN_CREDENTIALS_LOCKED" || len(diag.Skills) > 0 {
				t.Fatal("locked skill exposed")
			}
		}
	}
	check()
	check()
	if _, err := cold.Configure(t.Context(), ConfigureInput{PluginID: "sync"}); err != nil {
		t.Fatal(err)
	}
	if _, err := cold.Configure(t.Context(), ConfigureInput{PluginID: "sync", Fingerprint: "stale"}); err == nil || attempts != 1 {
		t.Fatal("discovery or a stale request retried the vault")
	}
	sync := ConfigureInput{PluginID: "sync", Fingerprint: state.Plugins["sync"].Fingerprint, Enabled: boolPtrForTest(true)}
	if _, err := cold.Configure(t.Context(), sync); err == nil {
		t.Fatal("overwrote locked credentials")
	}
	notes := ConfigureInput{PluginID: "notes", Fingerprint: state.Plugins["notes"].Fingerprint, Enabled: boolPtrForTest(false)}
	if _, err := cold.Configure(t.Context(), notes); err != nil {
		t.Fatal(err)
	}
	notes.Enabled = boolPtrForTest(true)
	if _, err := cold.Configure(t.Context(), notes); err != nil {
		t.Fatal(err)
	}
	check()
	if attempts != 2 {
		t.Fatal("retried the vault without an owner action")
	}
	sync.Enabled = nil // A retry only refreshes the reviewed package.
	if diag, err := cold.Configure(t.Context(), sync); err != nil || !diag.Enabled || len(diag.Skills) != 1 {
		t.Fatalf("owner retry did not recover: %v", err)
	}
	if sibling := cold.MonitorSnapshot(t.Context()).Plugins[2]; attempts != 3 || !sibling.Enabled || sibling.Status != "ready" || len(sibling.Skills) != 1 {
		t.Fatal("sibling still locked after vault recovery")
	}
	notes.EnvEntries = []wire.PluginEnvEntry{{Key: "TOKEN", Value: "notes-value"}}
	if _, err := cold.Configure(t.Context(), notes); err != nil || attempts != 3 {
		t.Fatalf("healthy credential update reopened the vault: %v", err)
	}
	next := NewManager(opts)
	defer next.Close()
	restored, err := next.readStore()
	if err != nil || restored.Plugins["sync"].Env["TOKEN"] != "private-value" || restored.Plugins["sync"].OAuth["example"].Refresh != "private-refresh" {
		t.Fatal("unrelated write damaged locked credentials")
	}
}

func TestSealedCredentialsBoundToPackageAndPlugin(t *testing.T) {
	m := NewManager(Options{StateDirectory: t.TempDir()})
	state := storedState{Plugins: map[string]storedPluginEntry{
		"one": {Fingerprint: "a", Enabled: boolPtrForTest(true), Env: map[string]string{"TOKEN": "one"}},
		"two": {Fingerprint: "b", Enabled: boolPtrForTest(true), Env: map[string]string{"TOKEN": "two"}},
	}}
	if err := m.writeStore(state); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(m.storePath())
	if err != nil {
		t.Fatal(err)
	}
	var disk sealedStore
	if err := json.Unmarshal(data, &disk); err != nil {
		t.Fatal(err)
	}
	moved := disk.Plugins["one"]
	disk.Plugins["copy"] = moved
	moved.Fingerprint = "b"
	disk.Plugins["one"] = moved
	tampered, err := json.Marshal(disk)
	if err != nil {
		t.Fatal(err)
	}
	got, err := m.decodeStore(tampered)
	if err != nil || got.Plugins["one"].enabled() || got.Plugins["copy"].enabled() || got.Plugins["two"].Env["TOKEN"] != "two" {
		t.Fatal("credential binding did not isolate mismatched grants")
	}
}

func TestFileKeyStoreNeverFallsBackToAnotherKey(t *testing.T) {
	opts := Options{StateDirectory: t.TempDir()}
	path := filepath.Join(opts.StateDirectory, "local-plugins.key")
	raw := []byte(base64.StdEncoding.EncodeToString(make([]byte, 32)))
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	m := NewManager(opts)
	state := storedState{Plugins: map[string]storedPluginEntry{"demo": {Enabled: boolPtrForTest(true), Env: map[string]string{"TOKEN": "test"}}}}
	if runtime.GOOS != "linux" {
		// Exercise a provisioned store even on builders without Linux.
		state.hadCredentials, state.keyFile = true, true
	}
	if err := m.writeStore(state); err != nil {
		t.Fatal(err)
	}
	if !m.fileKey {
		t.Fatal("provisioned key not used")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	cold, err := NewManager(opts).readStore()
	if err != nil || cold.Plugins["demo"].locked == nil {
		t.Fatal("lost key did not suspend grant")
	}
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	next := NewManager(opts)
	restored, err := next.readStore()
	if err != nil || restored.Plugins["demo"].Env["TOKEN"] != "test" {
		t.Fatal("could not restore provisioned key")
	}
	delete(restored.Plugins, "demo")
	if err := next.writeStore(restored); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal("removed owner-managed key file")
	}
}
