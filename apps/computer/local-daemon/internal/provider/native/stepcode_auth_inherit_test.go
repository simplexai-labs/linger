package native

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/platform/privatefs"
)

func TestStepcodeInheritsOfficialAuthLoginAndConfig(t *testing.T) {
	home := t.TempDir()
	source := filepath.Join(home, ".stepcode")
	if err := os.MkdirAll(source, 0o700); err != nil {
		t.Fatal(err)
	}
	files := map[string][]byte{
		"auth.json":       []byte(`{"token":"source-token"}`),
		"step-login.json": []byte(`{"accessToken":"source-token"}`),
		"config.toml":     []byte("[approval]\npreset = 'ask'\n"),
	}
	for name, data := range files {
		if err := os.WriteFile(filepath.Join(source, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	agentDir := filepath.Join(t.TempDir(), "agent")
	if err := stepcodeInheritAuthFiles(map[string]string{"HOME": home}, agentDir); err != nil {
		t.Fatal(err)
	}
	for name, want := range files {
		targetDir := agentDir
		if name == "config.toml" {
			targetDir = filepath.Dir(agentDir)
		}
		got, err := privatefs.ReadFile(filepath.Join(targetDir, name), 4096)
		if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("%s = %q, error = %v", name, got, err)
		}
		if err := privatefs.CheckPath(filepath.Join(targetDir, name), "file", true); err != nil {
			t.Fatalf("%s is not private: %v", name, err)
		}
	}
}

func TestStepcodeInheritanceUsesUserProfileWhenHomeMissing(t *testing.T) {
	home := t.TempDir()
	source := filepath.Join(home, ".stepcode")
	if err := os.MkdirAll(source, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "auth.json"), []byte(`{"token":"source"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	agentDir := filepath.Join(t.TempDir(), "agent")
	if err := stepcodeInheritAuthFiles(map[string]string{"UserProfile": home}, agentDir); err != nil {
		t.Fatal(err)
	}
	got, err := privatefs.ReadFile(filepath.Join(agentDir, "auth.json"), 4096)
	if err != nil || !bytes.Equal(got, []byte(`{"token":"source"}`)) {
		t.Fatalf("auth = %q, error = %v", got, err)
	}
}

func TestStepcodeInheritancePreservesExistingAndRefreshedTargets(t *testing.T) {
	home := t.TempDir()
	source := filepath.Join(home, ".stepcode")
	if err := os.MkdirAll(source, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "auth.json"), []byte(`{"token":"source"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	agentDir := filepath.Join(t.TempDir(), "agent")
	if err := stepcodeInheritAuthFiles(map[string]string{"HOME": home}, agentDir); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(agentDir, "auth.json")
	refreshed := []byte(`{"token":"runtime-refreshed"}`)
	if err := privatefs.WriteFile(target, refreshed, false); err != nil {
		t.Fatal(err)
	}
	if err := stepcodeInheritAuthFiles(map[string]string{"HOME": home}, agentDir); err != nil {
		t.Fatal(err)
	}
	got, err := privatefs.ReadFile(target, 4096)
	if err != nil || !bytes.Equal(got, refreshed) {
		t.Fatalf("unchanged source replaced refreshed target: %q, error = %v", got, err)
	}
	if err := os.WriteFile(filepath.Join(source, "auth.json"), []byte(`{"token":"explicit-relogin"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := stepcodeInheritAuthFiles(map[string]string{"HOME": home}, agentDir); err != nil {
		t.Fatal(err)
	}
	got, err = privatefs.ReadFile(target, 4096)
	if err != nil || !bytes.Equal(got, []byte(`{"token":"explicit-relogin"}`)) {
		t.Fatalf("changed source did not replace target: %q, error = %v", got, err)
	}
}

func TestStepcodeInheritanceDoesNotDeleteWhenSourceDisappears(t *testing.T) {
	home := t.TempDir()
	source := filepath.Join(home, ".stepcode")
	if err := os.MkdirAll(source, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "auth.json"), []byte(`{"token":"source"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	agentDir := filepath.Join(t.TempDir(), "agent")
	if err := stepcodeInheritAuthFiles(map[string]string{"HOME": home}, agentDir); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(source, "auth.json")); err != nil {
		t.Fatal(err)
	}
	if err := stepcodeInheritAuthFiles(map[string]string{"HOME": home}, agentDir); err != nil {
		t.Fatal(err)
	}
	if _, err := privatefs.ReadFile(filepath.Join(agentDir, "auth.json"), 4096); err != nil {
		t.Fatalf("retained auth was removed: %v", err)
	}
}

func TestStepcodeInheritanceExistingTargetWithoutDigestIsPreserved(t *testing.T) {
	home := t.TempDir()
	source := filepath.Join(home, ".stepcode")
	if err := os.MkdirAll(source, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "auth.json"), []byte(`{"token":"source"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	agentDir := filepath.Join(t.TempDir(), "agent")
	if err := privatefs.EnsureDir(agentDir); err != nil {
		t.Fatal(err)
	}
	retained := []byte(`{"token":"retained"}`)
	if err := privatefs.WriteFile(filepath.Join(agentDir, "auth.json"), retained, true); err != nil {
		t.Fatal(err)
	}
	if err := stepcodeInheritAuthFiles(map[string]string{"HOME": home}, agentDir); err != nil {
		t.Fatal(err)
	}
	got, err := privatefs.ReadFile(filepath.Join(agentDir, "auth.json"), 4096)
	if err != nil || !bytes.Equal(got, retained) {
		t.Fatalf("existing target was overwritten: %q, error = %v", got, err)
	}
}

func TestStepcodeInheritanceMissingSourceAndInvalidHome(t *testing.T) {
	agentDir := filepath.Join(t.TempDir(), "agent")
	if err := stepcodeInheritAuthFiles(map[string]string{"HOME": t.TempDir()}, agentDir); err != nil {
		t.Fatal(err)
	}
	if err := stepcodeInheritAuthFiles(map[string]string{"HOME": "relative"}, agentDir); err == nil {
		t.Fatal("relative HOME was accepted")
	}
	if err := stepcodeInheritAuthFiles(map[string]string{"HOME": t.TempDir()}, "relative"); err == nil {
		t.Fatal("relative agent directory was accepted")
	}
	if err := stepcodeInheritAuthFiles(map[string]string{"HOME": t.TempDir()}, agentDir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(agentDir, "auth.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing source created auth: %v", err)
	}
}
