package plugins

import (
	"crypto/cipher"
	"encoding/json"
	"errors"
	"strings"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/platform/privatefs"
)

const sealedSchema = "linger.local-plugins/sealed-v2"

// One atomic file keeps consent and credentials in sync without plaintext secrets.
type sealedStore struct {
	Schema          string                 `json:"schema"`
	AllowUnverified bool                   `json:"allow_unverified,omitempty"`
	KeyFile         bool                   `json:"key_file,omitempty"`
	Plugins         map[string]sealedEntry `json:"plugins"`
}

type sealedEntry struct {
	PublicIssues map[string]accessIssue `json:"public_issues,omitempty"`
	Fingerprint  string                 `json:"fingerprint,omitempty"`
	Enabled      *bool                  `json:"enabled,omitempty"`
	SignedIn     bool                   `json:"signed_in,omitempty"`
	Credentials  []byte                 `json:"credentials,omitempty"`
}

type pluginSecrets struct {
	AccessIssues map[string]accessIssue `json:"access_issues,omitempty"`
	Env          map[string]string      `json:"env,omitempty"`
	OAuth        map[string]oauthGrant  `json:"oauth,omitempty"`
}

func lockedCredentialsError() *PluginError {
	return &PluginError{Code: CodeProbeFailed, Message: "Cannot access plugin credentials. Unlock the credential store or restore its key and retry.", Retryable: true}
}

func credentialBinding(id, fingerprint string) []byte {
	return []byte(sealedSchema + "\x00" + id + "\x00" + fingerprint)
}

func (m *Manager) decodeStore(data []byte) (storedState, error) {
	var disk sealedStore
	if err := json.Unmarshal(data, &disk); err != nil {
		return storedState{}, err
	}
	if disk.Schema != sealedSchema || disk.Plugins == nil {
		return storedState{}, errors.New("invalid sealed plugin store")
	}
	state := storedState{
		AllowUnverified: disk.AllowUnverified,
		Plugins:         make(map[string]storedPluginEntry, len(disk.Plugins)),
		keyFile:         disk.KeyFile,
	}
	var key cipher.AEAD
	verified := false
	for id, record := range disk.Plugins {
		entry := storedPluginEntry{Fingerprint: record.Fingerprint, Enabled: record.Enabled, SignedIn: record.SignedIn, AccessIssues: record.PublicIssues}
		if record.Credentials != nil {
			if !state.hadCredentials {
				key, _ = m.storeCipher(false, disk.KeyFile)
				state.hadCredentials = true
			}
			// Preserve the original bytes even if this key or record is unavailable.
			entry.locked = record.Credentials
			if key != nil {
				plain, err := key.Open(nil, nil, record.Credentials, credentialBinding(id, record.Fingerprint))
				var secrets pluginSecrets
				if err == nil && json.Unmarshal(plain, &secrets) == nil {
					verified = true
					entry.Env, entry.OAuth, entry.AccessIssues, entry.locked = secrets.Env, secrets.OAuth, secrets.AccessIssues, nil
				}
			}
		}
		state.Plugins[id] = entry
	}
	// All records share one key. A single successful open proves the key
	// works, even when a different record is unreadable.
	if key != nil && !verified {
		m.wrappingKey = nil
		m.vaultUnavailable = true
	}
	return state, nil
}

// Anonymous discovery can require a login before a vault exists. Keep
// account challenges and any non-public metadata inside the sealed envelope.
func (entry storedPluginEntry) needsKey() bool {
	if len(entry.Env)+len(entry.OAuth) > 0 {
		return true
	}
	for _, issue := range entry.AccessIssues {
		if issue.State == "expired" || (issue.Metadata != "" && (!publicEndpoint(issue.Metadata) || strings.Contains(issue.Metadata, "?"))) {
			return true
		}
	}
	return false
}

func (s storedState) hasCredentials() bool {
	for _, entry := range s.Plugins {
		if entry.locked != nil || entry.needsKey() {
			return true
		}
	}
	return false
}

func (m *Manager) sealEntries(state storedState) ([]byte, error) {
	disk := sealedStore{Schema: sealedSchema, AllowUnverified: state.AllowUnverified, Plugins: make(map[string]sealedEntry, len(state.Plugins))}
	var key cipher.AEAD
	for id, entry := range state.Plugins {
		record := sealedEntry{Fingerprint: entry.Fingerprint, Enabled: entry.Enabled, SignedIn: entry.SignedIn, Credentials: entry.locked}
		if entry.locked != nil {
			disk.KeyFile = state.keyFile
		}
		if entry.needsKey() {
			if entry.locked != nil {
				return nil, lockedCredentialsError()
			}
			plain, err := json.Marshal(pluginSecrets{Env: entry.Env, OAuth: entry.OAuth, AccessIssues: entry.AccessIssues})
			if err != nil {
				return nil, err
			}
			if key == nil {
				key, err = m.storeCipher(!state.hadCredentials, state.keyFile)
				if err != nil {
					return nil, lockedCredentialsError()
				}
				disk.KeyFile = m.fileKey
			}
			record.Credentials = key.Seal(nil, nil, plain, credentialBinding(id, entry.Fingerprint))
		} else {
			record.PublicIssues = entry.AccessIssues
		}
		disk.Plugins[id] = record
	}
	return json.Marshal(disk)
}

func (m *Manager) writeStore(state storedState) error {
	path := m.storePath()
	if path == "" {
		return &PluginError{Code: CodeProbeFailed, Message: "Computer state directory is not configured."}
	}
	if state.Plugins == nil {
		state.Plugins = map[string]storedPluginEntry{}
	}
	encoded, err := json.Marshal(state)
	if err != nil {
		return err
	}
	size := len(encoded)
	for _, entry := range state.Plugins {
		size += len(entry.locked)
	}
	if size > maxStoreBytes {
		return &PluginError{Code: CodeInvalidConfig, Message: "Local plugin settings exceed the size limit."}
	}
	encoded, err = m.sealEntries(state)
	if err != nil {
		return err
	}
	if len(encoded) >= 2*maxStoreBytes {
		return errors.New("sealed plugin settings exceed the size limit")
	}
	if err := privatefs.WriteFile(path, append(encoded, '\n'), false); err != nil {
		return err
	}
	clear(m.pendingAccess)
	if state.hadCredentials && !state.hasCredentials() {
		m.forgetWrappingKey(state.keyFile)
	}
	return nil
}
