package native

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

// FirstZCodeComputerVersion is the first Linger Computer release with a native
// ZCode Runtime adapter. It versions the adapter, not the ZCode CLI.
const FirstZCodeComputerVersion = "0.75.0"

const (
	zcodeProtocol      = "zcode-v4-ndjson"
	zcodeWireVersion   = 3
	zcodeMaxFrameBytes = 32 << 20
)

// ZCodeInvocation builds the stdio app-server command. On Windows the Electron
// carrier runs in Node mode against the packaged CLI; the absolute entry path
// is required because the child runs in the Operation workspace.
func ZCodeInvocation(program string, env map[string]string) Invocation {
	program = strings.TrimSpace(program)
	if program == "" {
		program = "ZCode.exe"
	}
	program = zcodeProgramPath(program)
	out := NewInvocation(program, nil)
	if runtime.GOOS == "windows" {
		entry := filepath.Join(filepath.Dir(program), "resources", "glm", "zcode.cjs")
		out.Leading = []string{entry, "app-server", "--stdio", "--surface", "terminal"}
	} else {
		out.Leading = []string{"app-server", "--stdio", "--surface", "terminal"}
	}
	out = out.WithEnvironment(zcodeEnvironment(env, program))
	// exec uses the last value on Unix, while Windows environment blocks are
	// specified to be sorted and unique. Keep the injected Node mode singular.
	out.Env = envEntries(out.Env, "ELECTRON_RUN_AS_NODE", "1")
	return out
}

func zcodeProgramPath(program string) string {
	if strings.ContainsAny(program, `/\`) {
		if absolute, err := filepath.Abs(program); err == nil {
			return absolute
		}
		return program
	}
	if resolved, err := exec.LookPath(program); err == nil {
		if absolute, err := filepath.Abs(resolved); err == nil {
			return absolute
		}
		return resolved
	}
	return program
}

// ZCodeVersionInvocation preserves the carrier and provider environment but
// replaces app-server with the CLI's version flag.
func ZCodeVersionInvocation(inv Invocation) Invocation {
	out := inv
	if runtime.GOOS == "windows" && len(inv.Leading) >= 1 {
		out.Leading = append([]string(nil), inv.Leading[:1]...)
		out.Leading = append(out.Leading, "--version")
	} else {
		out.Leading = []string{"--version"}
	}
	return out
}

func zcodeEnvironment(env map[string]string, program string) map[string]string {
	out := environmentMap(env)
	if strings.TrimSpace(out["ZCODE_BUILTIN_PROVIDER_CONFIG_FILE"]) == "" {
		out["ZCODE_BUILTIN_PROVIDER_CONFIG_FILE"] = zcodeBuiltinProviderConfig(program)
	}
	if strings.TrimSpace(out["ZCODE_PERSONAL_PROVIDER_CONFIG_FILE"]) == "" {
		if home, err := os.UserHomeDir(); err == nil && strings.TrimSpace(home) != "" {
			candidate := filepath.Join(home, ".zcode", "v2", "provider_config.json")
			if _, err := os.Stat(candidate); err == nil {
				out["ZCODE_PERSONAL_PROVIDER_CONFIG_FILE"] = candidate
			}
		}
	}
	return out
}

func zcodeBuiltinProviderConfig(program string) string {
	root := filepath.Dir(program)
	if runtime.GOOS == "windows" {
		return filepath.Join(root, "resources", "config", "provider", "zcode-builtin.json")
	}
	return filepath.Join(root, "resources", "config", "provider", "zcode-builtin.json")
}

func zcodeInvocationEnvironment(inv Invocation) map[string]string {
	return InvocationEnvironment(inv)
}

func zcodeInstallationError(inv Invocation) error {
	if runtime.GOOS != "windows" {
		return nil
	}
	if info, err := os.Stat(inv.Program); err != nil || info.IsDir() {
		return errors.New("ZCode executable was not found")
	}
	if len(inv.Leading) < 3 {
		return errors.New("ZCode app-server entry is missing")
	}
	if info, err := os.Stat(inv.Leading[0]); err != nil || info.IsDir() {
		return errors.New("ZCode CLI bundle was not found")
	}
	return nil
}
