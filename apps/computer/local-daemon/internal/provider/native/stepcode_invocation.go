package native

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
)

// FirstStepcodeComputerVersion is the first Linger Computer release with a
// native Stepcode Runtime adapter. It versions the adapter, not Stepcode itself.
const FirstStepcodeComputerVersion = "0.74.0"

const (
	stepcodeProtocol = "step-agent-sdk"
	stepcodeVersion  = 1
	stepcodeMaxFrame = 8 << 20
)

// StepcodeInvocation builds the Electron-in-Node SDK stdio command using the
// bundle beside program, as used by the installed Windows Desktop carrier.
func StepcodeInvocation(program string, env map[string]string) Invocation {
	return StepcodeInvocationWithBundle(program, StepcodeBundlePath(program), env)
}

// StepcodeInvocationWithBundle uses an explicit SDK host path resolved by
// trusted Computer discovery. The path is kept absolute by the caller.
func StepcodeInvocationWithBundle(program, bundlePath string, env map[string]string) Invocation {
	if strings.TrimSpace(program) == "" {
		program = "StepCode.exe"
	}
	out := NewInvocation(program, nil)
	if strings.TrimSpace(bundlePath) != "" {
		if absolute, err := filepath.Abs(bundlePath); err == nil {
			bundlePath = absolute
		}
		out.Leading = []string{bundlePath}
	}
	out = out.WithEnvironment(env)
	out.Env = stepcodeEnvironment(out.Env, "ELECTRON_RUN_AS_NODE", "1")
	return out
}

// StepcodeBundlePath returns the SDK host bundled beside a StepCode.exe.
func StepcodeBundlePath(program string) string {
	return filepath.Join(filepath.Dir(program), "resources", "server", "node_modules", "@step-harness", "web", "dist", "bundle", "step.js")
}

// StepcodeStartArgs returns the safety and session arguments for one child.
// sessionDir must be a Linger-owned absolute private directory.
func StepcodeStartArgs(dir, sessionDir, resumeID, model, effort string) ([]string, error) {
	if dir == "" || !filepath.IsAbs(dir) {
		return nil, errors.New("Stepcode requires an absolute working directory")
	}
	if sessionDir == "" || !filepath.IsAbs(sessionDir) {
		return nil, errors.New("Stepcode requires an absolute private session directory")
	}
	if resumeID != "" && !validStepcodeSessionID(resumeID) {
		return nil, errors.New("Stepcode resume session id is invalid")
	}
	if model != "" && !validCatalogToken(model) {
		return nil, errors.New("Stepcode model selector is invalid")
	}
	if effort != "" && !ValidEffortToken(effort) {
		return nil, errors.New("Stepcode reasoning effort is invalid")
	}
	args := []string{
		"--sdk-stdio", "--cwd", dir, "--session-dir", sessionDir,
		"--approval-mode", "confirm", "--non-interactive-approval", "deny",
		"--non-interactive-denial", "terminate", "--no-update-check",
	}
	if resumeID != "" {
		args = append(args, "--session", resumeID)
	}
	if model != "" {
		args = append(args, "--model", model)
	}
	if effort != "" {
		args = append(args, "--thinking", effort)
	}
	return args, nil
}

// StepcodeEnvironment overrides every user preset that could turn a managed
// run into full-access or unattended approval. Inputs are copied, never edited.
func StepcodeEnvironment(env map[string]string) map[string]string {
	out := environmentMap(env)
	for key, value := range map[string]string{
		"STEP_PERMISSION_PRESET":        "ask",
		"STEP_APPROVAL_MODE":            "confirm",
		"STEP_NON_INTERACTIVE_APPROVAL": "deny",
		"STEP_NON_INTERACTIVE_DENIAL":   "terminate",
		"STEP_AUTOPILOT":                "0",
	} {
		out[key] = value
	}
	return out
}

func stepcodeEnvironment(entries []string, key, value string) []string {
	out := make([]string, 0, len(entries)+1)
	for _, entry := range entries {
		name, _, ok := strings.Cut(entry, "=")
		if ok && strings.EqualFold(name, key) {
			continue
		}
		out = append(out, entry)
	}
	return append(out, key+"="+value)
}

func validStepcodeSessionID(id string) bool {
	// UUIDv7 emitted by Stepcode. IDs are opaque selectors, not Linger UUIDs.
	if len(id) != 36 || id[8] != '-' || id[13] != '-' || id[18] != '-' || id[23] != '-' || id[14] != '7' {
		return false
	}
	for index, char := range id {
		if index == 8 || index == 13 || index == 18 || index == 23 {
			continue
		}
		if !(char >= '0' && char <= '9' || char >= 'a' && char <= 'f' || char >= 'A' && char <= 'F') {
			return false
		}
	}
	return true
}

func stepcodeEnvironmentMap(inv Invocation) map[string]string {
	out := make(map[string]string, len(inv.Env))
	for _, entry := range inv.Env {
		key, value, ok := strings.Cut(entry, "=")
		if ok && key != "ELECTRON_RUN_AS_NODE" {
			out[key] = value
		}
	}
	return out
}

func stepcodeInstallationError(executable, bundlePath string) error {
	executable, err := filepath.Abs(executable)
	if err != nil {
		return err
	}
	if info, err := os.Stat(executable); err != nil || info.IsDir() {
		return errors.New("Stepcode executable was not found")
	}
	bundlePath, err = filepath.Abs(bundlePath)
	if err != nil {
		return err
	}
	if info, err := os.Stat(bundlePath); err != nil || info.IsDir() {
		return errors.New("Stepcode SDK bundle was not found")
	}
	return nil
}
