package plugins

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/platform/privatefs"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/process"
	"github.com/zalando/go-keyring"
)

const pluginVaultName = "Linger Local Plugins"
const vaultTimeout = 4 * time.Second

func (m *Manager) keyAccount() string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(filepath.Clean(m.storePath()))))
}

// The writer owns the unwrapped key for the daemon lifetime. A failed lookup
// must never turn into key creation for an existing encrypted file.
func (m *Manager) storeCipher(create, fileKey bool) (cipher.AEAD, error) {
	if m.wrappingKey != nil && (create || fileKey == m.fileKey) {
		return m.wrappingKey, nil
	}
	if m.vaultUnavailable {
		return nil, lockedCredentialsError()
	}
	path := filepath.Join(m.stateDir, "local-plugins.key")
	if create && runtime.GOOS == "linux" {
		// Provisioning the private key file opts a headless host in explicitly.
		_, err := os.Lstat(path)
		fileKey = !errors.Is(err, os.ErrNotExist)
	}
	var key []byte
	var err error
	if fileKey {
		key, err = readFileKey(path)
	} else {
		action := "open"
		if create {
			action = "create"
		}
		key, err = accessVault(action, m.keyAccount())
	}
	if err != nil || len(key) != 32 {
		m.vaultUnavailable = true
		return nil, lockedCredentialsError()
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	m.fileKey = fileKey
	m.wrappingKey, err = cipher.NewGCMWithRandomNonce(block)
	return m.wrappingKey, err
}

func readFileKey(path string) ([]byte, error) {
	raw, err := privatefs.ReadFile(path, 128)
	if err != nil {
		return nil, err
	}
	return base64.StdEncoding.DecodeString(strings.TrimSpace(string(raw)))
}

// The owner manages a provisioned file key. Never delete it or fall back to it
// when the OS vault cannot be opened.
func (m *Manager) forgetWrappingKey(fileKey bool) {
	m.wrappingKey = nil
	m.fileKey = false
	m.vaultUnavailable = false
	if !fileKey {
		_, _ = accessVault("delete", m.keyAccount())
	}
}

// Only this daemon accesses the wrapping key. There is no key-export command.
var accessVault = func(action, account string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), vaultTimeout)
	defer cancel()
	if runtime.GOOS == "darwin" {
		return keychainVault(ctx, action, account)
	}
	return boundedVault(ctx, func() ([]byte, error) { return systemVault(action, account) })
}

// Native keyring calls have no cancellation hook. Keep the slot until a late
// operation finishes so a timed-out deletion cannot race a new credential.
var vaultSlot = make(chan struct{}, 1)

func boundedVault(ctx context.Context, call func() ([]byte, error)) ([]byte, error) {
	select {
	case vaultSlot <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	type result struct {
		key []byte
		err error
	}
	done := make(chan result, 1)
	go func() {
		defer func() { <-vaultSlot }()
		key, err := call()
		done <- result{key, err}
	}()
	select {
	case r := <-done:
		return r.key, r.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// Keep the existing go-keyring encoding. Run security directly so a blocked
// Keychain prompt is reaped at the deadline, including on a locked desktop.
func keychainVault(ctx context.Context, action, account string) ([]byte, error) {
	if _, err := hex.DecodeString(account); err != nil || len(account) != 64 {
		return nil, errors.New("invalid vault account")
	}
	run := func(input string, args ...string) (string, error) {
		cmd := exec.Command("/usr/bin/security", args...)
		cmd.Stdin = strings.NewReader(input)
		var out bytes.Buffer
		cmd.Stdout = &out
		err := process.Run(ctx, cmd, 250*time.Millisecond)
		if cmd.ProcessState != nil && cmd.ProcessState.ExitCode() == 44 {
			return "", keyring.ErrNotFound
		}
		return strings.TrimSpace(out.String()), err
	}
	const prefix = "go-keyring-base64:"
	get := func(service, user string) (string, error) {
		s, err := run("", "find-generic-password", "-s", service, "-wa", user)
		if err == nil && strings.HasPrefix(s, prefix) {
			raw, e := base64.StdEncoding.DecodeString(strings.TrimPrefix(s, prefix))
			return string(raw), e
		}
		return s, err
	}
	put := func(service, user, value string) error {
		if _, err := run("", "default-keychain"); err != nil {
			return err
		}
		encoded := prefix + base64.StdEncoding.EncodeToString([]byte(value))
		_, err := run(fmt.Sprintf("add-generic-password -s '%s' -a %s -w %s\n", service, user, encoded), "-i")
		return err
	}
	del := func(service, user string) error {
		_, err := run("", "delete-generic-password", "-s", service, "-a", user)
		return err
	}
	return vaultOperation(action, account, get, put, del)
}

func systemVault(action, account string) ([]byte, error) {
	return vaultOperation(action, account, keyring.Get, keyring.Set, keyring.Delete)
}

func vaultOperation(action, account string, get func(string, string) (string, error), put func(string, string, string) error, del func(string, string) error) ([]byte, error) {
	switch action {
	case "delete":
		return nil, del(pluginVaultName, account)
	case "open", "create":
	default:
		return nil, errors.New("invalid vault operation")
	}
	encoded, err := get(pluginVaultName, account)
	if action == "create" && errors.Is(err, keyring.ErrNotFound) {
		key := make([]byte, 32)
		if _, err := rand.Read(key); err != nil {
			return nil, err
		}
		encoded = base64.StdEncoding.EncodeToString(key)
		if err := put(pluginVaultName, account, encoded); err != nil {
			return nil, err
		}
		if saved, err := get(pluginVaultName, account); err != nil || saved != encoded {
			return nil, errors.New("could not verify plugin key")
		}
		return key, nil
	}
	if err != nil {
		return nil, err
	}
	return base64.StdEncoding.DecodeString(encoded)
}
