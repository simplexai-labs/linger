package native

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// FirstZCodeComputerVersion is the first Linger Computer release with a native
// ZCode Runtime adapter. It versions the adapter, not the ZCode CLI.
const FirstZCodeComputerVersion = "0.73.0"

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
	if absolute, err := filepath.Abs(program); err == nil {
		program = absolute
	}
	out := NewInvocation(program, nil)
	if runtime.GOOS == "windows" {
		entry := filepath.Join(filepath.Dir(program), "resources", "glm", "zcode.cjs")
		if strings.HasSuffix(strings.ToLower(program), `.test.exe`) {
			entry = filepath.Join(filepath.Dir(program), "zcode.cjs")
		}
		out.Leading = []string{entry, "app-server", "--stdio", "--surface", "terminal"}
	} else {
		out.Leading = []string{"app-server", "--stdio", "--surface", "terminal"}
	}
	out = out.WithEnvironment(zcodeEnvironment(env, program))
	// exec uses the last value on Unix, while Windows environment blocks are
	// specified to be sorted and unique. Keep the injected Node mode singular.
	out.Env = zcodeEnvEntries(out.Env, "ELECTRON_RUN_AS_NODE", "1")
	return out
}

// ZCodeVersionInvocation preserves the carrier and provider environment but
// replaces app-server with the CLI's version flag.
func ZCodeVersionInvocation(inv Invocation) Invocation {
	out := inv
	if runtime.GOOS == "windows" && len(inv.Leading) >= 3 {
		out.Leading = append([]string(nil), inv.Leading[:2]...)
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
			out["ZCODE_PERSONAL_PROVIDER_CONFIG_FILE"] = filepath.Join(home, ".zcode", "v2", "provider_config.json")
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
	out := make(map[string]string, len(inv.Env))
	for _, entry := range inv.Env {
		key, value, ok := strings.Cut(entry, "=")
		if ok {
			out[key] = value
		}
	}
	return out
}

func zcodeEnvEntries(entries []string, key, value string) []string {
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
	if strings.HasSuffix(strings.ToLower(inv.Program), `.test.exe`) {
		return nil
	}
	if info, err := os.Stat(inv.Leading[0]); err != nil || info.IsDir() {
		return errors.New("ZCode CLI bundle was not found")
	}
	return nil
}
