package native

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/platform/privatefs"
)

const stepcodeAuthInheritMaxBytes = 4 << 20

var stepcodeInheritedAuthFiles = []string{"auth.json", "step-login.json", "config.toml"}

// stepcodeInheritAuthFiles copies the official login files from the HOME in
// the trusted child environment into the private agent directory. A per-file
// source digest lets a later launch distinguish an explicit re-login from a
// token refreshed by the running SDK: unchanged sources never replace targets.
func stepcodeInheritAuthFiles(env map[string]string, agentDir string) error {
	if agentDir == "" || !filepath.IsAbs(agentDir) {
		return errors.New("Stepcode agent directory must be absolute")
	}
	if err := privatefs.EnsureDir(agentDir); err != nil {
		return fmt.Errorf("prepare Stepcode agent directory: %w", err)
	}
	home := strings.TrimSpace(env["HOME"])
	if home == "" {
		for key, value := range env {
			if strings.EqualFold(key, "USERPROFILE") {
				home = strings.TrimSpace(value)
				break
			}
		}
	}
	if home == "" {
		return nil
	}
	if !filepath.IsAbs(home) {
		return errors.New("Stepcode HOME must be absolute")
	}
	sourceRoot := filepath.Join(home, ".stepcode")
	for _, name := range stepcodeInheritedAuthFiles {
		targetDir := agentDir
		if name == "config.toml" {
			// StepCode resolves its global config beside STEP_CODING_AGENT_DIR.
			targetDir = filepath.Dir(agentDir)
		}
		if err := stepcodeInheritAuthFile(sourceRoot, targetDir, name); err != nil {
			return err
		}
	}
	return nil
}

func stepcodeInheritAuthFile(sourceRoot, agentDir, name string) error {
	source := filepath.Join(sourceRoot, name)
	target := filepath.Join(agentDir, name)
	if samePath(source, target) {
		return nil
	}
	data, err := stepcodeReadInheritedFile(source)
	if errors.Is(err, os.ErrNotExist) {
		// Removal from the source never removes a retained private credential.
		return nil
	}
	if err != nil {
		return fmt.Errorf("read Stepcode %s: %w", name, err)
	}
	digest := sha256.Sum256(data)
	sourceDigest := hex.EncodeToString(digest[:])
	digestPath := target + ".linger-source-sha256"
	targetExists := false
	if err := privatefs.CheckPath(target, "file", true); err == nil {
		targetExists = true
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("check Stepcode %s: %w", name, err)
	}
	previousDigest, err := privatefs.ReadFile(digestPath, 128)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("read Stepcode %s source digest: %w", name, err)
	}
	unchangedSource := err == nil && strings.TrimSpace(string(previousDigest)) == sourceDigest
	if targetExists && (unchangedSource || errors.Is(err, os.ErrNotExist)) {
		// An existing target without a digest predates inheritance. Preserve it
		// and establish the baseline rather than overwriting a refreshed token.
		return stepcodeWriteSourceDigest(digestPath, sourceDigest)
	}
	if !targetExists || !unchangedSource {
		if err := privatefs.WriteFile(target, data, !targetExists); err != nil {
			return fmt.Errorf("write Stepcode %s: %w", name, err)
		}
	}
	return stepcodeWriteSourceDigest(digestPath, sourceDigest)
}

// stepcodeReadInheritedFile validates a source opened without following a
// final symlink and refuses unsafe file types or hard links. It intentionally
// does not require owner-only ACLs on the user's existing source: a legitimate
// login file may carry inherited Windows permissions, while the published
// private copy is always owner-only.
func stepcodeReadInheritedFile(path string) ([]byte, error) {
	return readNativeMetadataFile(path, "Stepcode source", stepcodeAuthInheritMaxBytes)
}

func stepcodeWriteSourceDigest(path, digest string) error {
	current, err := privatefs.ReadFile(path, 128)
	if err == nil && strings.TrimSpace(string(current)) == digest {
		return nil
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return privatefs.WriteFile(path, []byte(digest+"\n"), errors.Is(err, os.ErrNotExist))
}
