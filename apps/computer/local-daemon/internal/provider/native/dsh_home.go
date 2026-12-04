package native

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/platform/privatefs"
	"gopkg.in/yaml.v3"
)

var dshProfileMetadataFiles = []string{"cordis.yml", "cordis.patch.yml", "package.json", "pnpm-workspace.yaml"}

// prepareDSHRuntimeHome projects the operator-managed profile metadata into an
// Agent-owned DSH_HOME. Sessions, storages, caches, and unrelated credentials
// are never copied. Only the DeepSeek account grant is projected so account
// models work without sharing the operator's full credential store.
func prepareDSHRuntimeHome(env map[string]string, runtimeHome string) error {
	if runtimeHome == "" || !filepath.IsAbs(runtimeHome) {
		return errors.New("DSH Runtime home must be absolute")
	}
	if err := protectPrivateDir(runtimeHome); err != nil {
		return fmt.Errorf("protect DSH Runtime home: %w", err)
	}
	sourceHome := strings.TrimSpace(env["DSH_HOME"])
	if sourceHome == "" {
		return nil
	}
	if !filepath.IsAbs(sourceHome) {
		return errors.New("DSH_HOME must be absolute")
	}
	if samePath(sourceHome, runtimeHome) {
		return errors.New("DSH Runtime home must differ from the shared profile home")
	}
	profile := strings.TrimSpace(env["DSH_PROFILE"])
	if profile == "" {
		profile = "acp"
	}
	if !validCatalogToken(profile) {
		return errors.New("DSH profile name is invalid")
	}
	sourceDir := filepath.Join(sourceHome, "profiles", profile)
	targetDir := filepath.Join(runtimeHome, "profiles", profile)
	if err := protectPrivateDir(targetDir); err != nil {
		return fmt.Errorf("protect DSH profile: %w", err)
	}
	for _, name := range dshProfileMetadataFiles {
		source := filepath.Join(sourceDir, name)
		target := filepath.Join(targetDir, name)
		if samePath(source, target) {
			continue
		}
		content, err := readDSHProfileMetadata(source)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return fmt.Errorf("read DSH profile %s: %w", name, err)
		}
		existing, readErr := privatefs.ReadFile(target, 4<<20)
		if readErr == nil && string(existing) == string(content) {
			continue
		}
		if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
			return fmt.Errorf("read isolated DSH profile %s: %w", name, readErr)
		}
		if err := privatefs.WriteFile(target, content, errors.Is(readErr, os.ErrNotExist)); err != nil {
			return fmt.Errorf("prepare isolated DSH profile %s: %w", name, err)
		}
	}
	return projectDSHAccountCredential(sourceHome, runtimeHome)
}

const dshDeepSeekAccountCredentialKey = "deepseek-account-platform/default"

// projectDSHAccountCredential copies exactly one grant record into the private
// Runtime home. The source path is operator-owned and may contain other
// credentials; those records are never serialized into the destination.
func projectDSHAccountCredential(sourceHome, runtimeHome string) error {
	if strings.TrimSpace(sourceHome) == "" {
		return nil
	}
	content, err := readDSHProfileMetadata(filepath.Join(sourceHome, ".credentials.yaml"))
	if errors.Is(err, os.ErrNotExist) {
		return removeDSHProjectedCredential(runtimeHome)
	}
	if err != nil {
		return fmt.Errorf("read DSH account credential: %w", err)
	}
	var source struct {
		Version int                  `yaml:"version"`
		Records map[string]yaml.Node `yaml:"records"`
	}
	if err := yaml.Unmarshal(content, &source); err != nil {
		return fmt.Errorf("parse DSH account credential: %w", err)
	}
	record, ok := source.Records[dshDeepSeekAccountCredentialKey]
	if !ok {
		return removeDSHProjectedCredential(runtimeHome)
	}
	var envelope struct {
		Kind    string         `yaml:"kind"`
		Payload map[string]any `yaml:"payload"`
	}
	if err := record.Decode(&envelope); err != nil || envelope.Kind != "grant" {
		return removeDSHProjectedCredential(runtimeHome)
	}
	if token, _ := envelope.Payload["token"].(string); strings.TrimSpace(token) == "" {
		return removeDSHProjectedCredential(runtimeHome)
	}
	projected := struct {
		Version int                  `yaml:"version"`
		Records map[string]yaml.Node `yaml:"records"`
	}{Version: source.Version, Records: map[string]yaml.Node{dshDeepSeekAccountCredentialKey: record}}
	encoded, err := yaml.Marshal(projected)
	if err != nil {
		return fmt.Errorf("encode DSH account credential: %w", err)
	}
	if err := privatefs.WriteFile(filepath.Join(runtimeHome, ".credentials.yaml"), encoded, false); err != nil {
		return fmt.Errorf("prepare isolated DSH account credential: %w", err)
	}
	return nil
}

func removeDSHProjectedCredential(runtimeHome string) error {
	if strings.TrimSpace(runtimeHome) == "" {
		return nil
	}
	if err := os.Remove(filepath.Join(runtimeHome, ".credentials.yaml")); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove revoked DSH account credential: %w", err)
	}
	return nil
}

// PrepareDSHRuntimeHome projects only profile metadata into an isolated DSH
// home. Model invocation uses it before switching DSH_HOME so the selected
// headless profile can boot without sharing sessions or credentials.
func PrepareDSHRuntimeHome(env map[string]string, runtimeHome string) error {
	return prepareDSHRuntimeHome(env, runtimeHome)
}

// dshManagedPermissionMode refuses operator settings that would bypass the
// Linger reviewer. read-only is retained for probes; managed Runs default to
// workspace-write when no mode is supplied.
func dshManagedPermissionMode(env map[string]string) error {
	mode := strings.ToLower(strings.TrimSpace(env["DSH_PERMISSION_MODE"]))
	switch mode {
	case "", "read-only", "workspace-write":
		if mode == "" {
			env["DSH_PERMISSION_MODE"] = "workspace-write"
		}
		return nil
	default:
		return fmt.Errorf("DSH permission mode %q is not compatible with Linger permission review", mode)
	}
}

// readDSHProfileMetadata accepts an operator-owned profile with inherited
// Windows ACLs, while refusing links, special files, and files that change
// between the metadata check and the read. The published copy is owner-only.
func readDSHProfileMetadata(path string) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return nil, errors.New("DSH profile metadata is not a regular file")
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !opened.Mode().IsRegular() || !os.SameFile(info, opened) {
		return nil, errors.New("DSH profile metadata changed while opening")
	}
	content, err := io.ReadAll(io.LimitReader(file, 4<<20+1))
	if err != nil {
		return nil, err
	}
	if len(content) > 4<<20 {
		return nil, errors.New("DSH profile metadata exceeds size limit")
	}
	return content, nil
}
