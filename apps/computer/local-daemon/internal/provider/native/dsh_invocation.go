package native

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// FirstDSHComputerVersion is the first Linger Computer release with a native
// DeepSeek Harness Runtime adapter. It versions the adapter, not the external
// DSH CLI, whose compatibility is established by ACP capability probing.
const FirstDSHComputerVersion = "0.76.0"

// DSHInvocation builds the command used by every DSH surface. The Desktop
// carrier is an Electron executable, so Windows launches it in Node mode
// against the packaged CLI rather than invoking the .cmd through a shell.
func DSHInvocation(program string, env map[string]string) Invocation {
	if strings.TrimSpace(program) == "" {
		program = "dsh"
	}
	leading := []string{"--patch", env["DSH_PATCH_PATH"]}
	if strings.TrimSpace(env["DSH_PATCH_PATH"]) == "" {
		leading = nil
	}
	leading = append(leading, "--profile", dshProfile(env))
	windowsElectron := false
	if runtime.GOOS == "windows" {
		if executable, cli, ok := dshWindowsExecutable(program); ok {
			program = executable
			leading = append([]string{"--expose-internals", cli}, leading...)
			windowsElectron = true
		}
	}
	out := NewInvocation(program, leading)
	if env != nil {
		out = out.WithEnvironment(env)
	}
	if windowsElectron {
		out.Env = append(out.Env, "ELECTRON_RUN_AS_NODE=1")
		// Electron's Node carrier sets PreferSystem32Images. The ACL runner
		// starts another Electron carrier, so the inherited bit prevents that
		// grandchild from loading at all (STATUS_DLL_INIT_FAILED). Clear it
		// once at the DSH boundary; the restricted token is still applied by
		// DSH's runner when each tool command starts.
		if launcher := strings.TrimSpace(env["DSH_LAUNCHER_PATH"]); launcher != "" {
			out.Leading = append([]string{program}, out.Leading...)
			out.Program = launcher
		}
	}
	return out
}

// DSHHeadlessInvocation builds the one-shot JSON event-stream command.
func DSHHeadlessInvocation(program string, env map[string]string) Invocation {
	headlessEnv := environmentMap(env)
	headlessEnv["DSH_PROFILE"] = "headless"
	return DSHInvocation(program, headlessEnv)
}

func dshInvocationWithProfile(inv Invocation, profile string) Invocation {
	for index := 0; index+1 < len(inv.Leading); index++ {
		if inv.Leading[index] == "--profile" {
			inv.Leading[index+1] = profile
			return inv
		}
	}
	inv.Leading = append(inv.Leading, "--profile", profile)
	return inv
}

func dshProfile(env map[string]string) string {
	if profile := strings.TrimSpace(env["DSH_PROFILE"]); profile != "" {
		return profile
	}
	return "acp"
}

func dshWindowsExecutable(program string) (string, string, bool) {
	lower := strings.ToLower(program)
	if !strings.HasSuffix(lower, ".cmd") && !strings.HasSuffix(lower, "deepseek harness.exe") {
		return "", "", false
	}
	executable := program
	if strings.HasSuffix(lower, ".cmd") {
		executable = filepath.Join(filepath.Dir(program), "..", "..", "..", "..", "DeepSeek Harness.exe")
	}
	executable, err := filepath.Abs(executable)
	if err != nil {
		return "", "", false
	}
	archive := filepath.Join(filepath.Dir(executable), "resources", "app.asar")
	// Native Windows filesystem APIs cannot see inside ASAR. The Electron
	// runtime resolves cli.js after launch, so validate the archive itself.
	if info, err := os.Stat(archive); err != nil || info.IsDir() {
		return "", "", false
	}
	if info, err := os.Stat(executable); err != nil || info.IsDir() {
		return "", "", false
	}
	cli := filepath.Join(filepath.Dir(executable), "resources", "app.asar", "dsh", "node_modules", "@deepseek-ai", "dsh-desktop-host", "lib", "cli.js")
	return executable, cli, true
}

// DSHRequiresWindowsLauncher reports whether program is the packaged Electron
// carrier that must start through linger-dsh-launcher on Windows.
func DSHRequiresWindowsLauncher(program string) bool {
	if runtime.GOOS != "windows" {
		return false
	}
	_, _, ok := dshWindowsExecutable(program)
	return ok
}

// DSHLauncherPath returns the verified-bundle launcher path for a daemon
// executable. Both the standalone bundle and Desktop keep Computer tools at
// ../cli/computer-tools relative to the daemon.
func DSHLauncherPath(daemonExecutable string) string {
	if strings.TrimSpace(daemonExecutable) == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(daemonExecutable), "..", "cli", "computer-tools", "bin", "linger-dsh-launcher.exe")
}

// PrependDSHPatch adds a patch after the Windows launcher's Electron carrier
// and before the invocation's existing patches. Putting it before the carrier
// makes linger-dsh-launcher interpret it as a PowerShell option.
func PrependDSHPatch(inv Invocation, patchPath string) Invocation {
	position := 0
	if len(inv.Leading) >= 3 && inv.Leading[1] == "--expose-internals" {
		position = 3
	}
	leading := make([]string, 0, len(inv.Leading)+2)
	leading = append(leading, inv.Leading[:position]...)
	leading = append(leading, "--patch", patchPath)
	leading = append(leading, inv.Leading[position:]...)
	inv.Leading = leading
	return inv
}

// AppendDSHPatch adds a patch after the existing provider overlay and before
// the profile flag. DSH applies patches in order, so a per-Run ACP route must
// come last to override the operator's default model.
func AppendDSHPatch(inv Invocation, patchPath string) Invocation {
	position := len(inv.Leading)
	for index := 0; index+1 < len(inv.Leading); index++ {
		if inv.Leading[index] == "--profile" {
			position = index
			break
		}
	}
	leading := make([]string, 0, len(inv.Leading)+2)
	leading = append(leading, inv.Leading[:position]...)
	leading = append(leading, "--patch", patchPath)
	leading = append(leading, inv.Leading[position:]...)
	inv.Leading = leading
	return inv
}

// DSHHeadlessArgs returns the profile's own arguments after the launcher flags.
// DSH 0.2.2 headless stalls when the interactive permission flags are supplied;
// the read-only preset is selected through DSH_PERMISSION_MODE instead.
func DSHHeadlessArgs(prompt string) []string {
	return []string{"--json", prompt}
}

// DSHHeadlessPrompt carries a live-check task without relying on shell quoting.
func DSHHeadlessPrompt(prompt string) (string, error) {
	if strings.TrimSpace(prompt) == "" {
		return "", errors.New("DSH headless prompt is required")
	}
	return prompt, nil
}
