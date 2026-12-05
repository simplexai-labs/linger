package native

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/platform/privatefs"
)

func TestDSHRuntimeHomeProjectsProfileMetadataAndAccountGrant(t *testing.T) {
	source := t.TempDir()
	target := t.TempDir()
	profileDir := filepath.Join(source, "profiles", "acp")
	if err := os.MkdirAll(profileDir, 0o700); err != nil {
		t.Fatal(err)
	}
	metadata := []byte(`{"name":"managed-profile"}`)
	if err := os.WriteFile(filepath.Join(profileDir, "package.json"), metadata, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "auth.json"), []byte(`{"token":"must-not-copy"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	credentials := []byte("version: 1\nrecords:\n  deepseek-account-platform/default:\n    kind: grant\n    payload:\n      version: 1\n      token: fixture-account-token\n      issuer: https://platform.deepseek.com\n  unrelated/private:\n    kind: grant\n    payload:\n      token: must-not-copy\n")
	if err := os.WriteFile(filepath.Join(source, ".credentials.yaml"), credentials, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(source, "sessions"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "sessions", "other-agent.json"), []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	env := map[string]string{"DSH_HOME": source, "DSH_PROFILE": "acp"}
	if err := prepareDSHRuntimeHome(env, target); err != nil {
		t.Fatal(err)
	}
	got, err := privatefs.ReadFile(filepath.Join(target, "profiles", "acp", "package.json"), 4096)
	if err != nil || string(got) != string(metadata) {
		t.Fatalf("profile = %q, error = %v", got, err)
	}
	for _, path := range []string{filepath.Join(target, "auth.json"), filepath.Join(target, "sessions", "other-agent.json")} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("private state was copied or created: %s (%v)", path, err)
		}
	}
	projected, err := privatefs.ReadFile(filepath.Join(target, ".credentials.yaml"), 4096)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(projected), "fixture-account-token") || strings.Contains(string(projected), "must-not-copy") || strings.Contains(string(projected), "unrelated/private") {
		t.Fatalf("account credential projection leaked or missed records: %s", projected)
	}
	if err := privatefs.CheckPath(filepath.Join(target, ".credentials.yaml"), "file", true); err != nil {
		t.Fatalf("account credential is not private: %v", err)
	}
	if err := privatefs.CheckPath(filepath.Join(target, "profiles", "acp", "package.json"), "file", true); err != nil {
		t.Fatalf("profile is not private: %v", err)
	}
}

func TestDSHRuntimeHomeRemovesRevokedAccountGrant(t *testing.T) {
	for _, test := range []struct {
		name    string
		content string
		remove  bool
	}{
		{name: "source removed", remove: true},
		{name: "grant removed", content: "version: 1\nrecords: {}\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			source := t.TempDir()
			target := t.TempDir()
			credentials := filepath.Join(source, ".credentials.yaml")
			if err := os.WriteFile(credentials, []byte("version: 1\nrecords:\n  deepseek-account-platform/default:\n    kind: grant\n    payload:\n      token: fixture-token\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := projectDSHAccountCredential(source, target); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(filepath.Join(target, ".credentials.yaml")); err != nil {
				t.Fatalf("initial projection missing: %v", err)
			}
			if test.remove {
				if err := os.Remove(credentials); err != nil {
					t.Fatal(err)
				}
			} else if err := os.WriteFile(credentials, []byte(test.content), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := projectDSHAccountCredential(source, target); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(filepath.Join(target, ".credentials.yaml")); !os.IsNotExist(err) {
				t.Fatalf("revoked credential remained: %v", err)
			}
		})
	}
}

func TestDSHManagedPermissionModeFailsClosed(t *testing.T) {
	for _, mode := range []string{"", "read-only", "workspace-write"} {
		env := map[string]string{"DSH_PERMISSION_MODE": mode}
		if err := dshManagedPermissionMode(env); err != nil {
			t.Fatalf("mode %q: %v", mode, err)
		}
	}
	for _, mode := range []string{"full-access", "danger-full-access", "auto", "yolo"} {
		env := map[string]string{"DSH_PERMISSION_MODE": mode}
		if err := dshManagedPermissionMode(env); err == nil {
			t.Fatalf("unsafe mode %q was accepted", mode)
		}
	}
}
