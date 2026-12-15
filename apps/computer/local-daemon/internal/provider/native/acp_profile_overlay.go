package native

import (
	"os"
	"path/filepath"
	"strings"
)

const dshInstructionIsolationOverlay = `- id: agent-instructions
  disabled: true
- id: skill
  disabled: true
- id: skill-filesystem
  disabled: true
- id: tool-skill
  disabled: true
- id: commands
  disabled: true
- id: command-feedback
  disabled: true
- id: goal
  disabled: true
- id: goal-round-driver
  disabled: true
- id: command-goal
  disabled: true
- id: plan-mode
  disabled: true
`

// prepareACPProfileOverlay materializes the curated DeepSeek instruction
// boundary without changing the user's profile or credential store.
func prepareACPProfileOverlay(providerID, program, tempBase string, args []string) (string, []string, error) {
	executable := strings.ToLower(filepath.Base(program))
	if providerID != "dsh" && executable != "dsh" && executable != "dsh.exe" {
		return "", args, nil
	}
	if len(args) < 2 || args[0] != "--profile" || args[1] != "acp" {
		return "", args, nil
	}
	dir, err := os.MkdirTemp(tempBase, ".linger-dsh-acp-")
	if err != nil {
		return "", nil, err
	}
	path := filepath.Join(dir, "profile.patch.yml")
	if err := os.WriteFile(path, []byte(dshInstructionIsolationOverlay), 0o600); err != nil {
		_ = os.RemoveAll(dir)
		return "", nil, err
	}
	return dir, append(append([]string(nil), args...), "--patch", path), nil
}
