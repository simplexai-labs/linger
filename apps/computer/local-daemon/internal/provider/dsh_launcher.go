package provider

import (
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/provider/native"
)

// prepareDSHLauncherEnvironment resolves the Windows DSH launcher shared by
// Runtime Operations and headless model calls. An unwrapped Electron carrier can
// start, but its restricted-token tool children cannot initialize.
func prepareDSHLauncherEnvironment(environment map[string]string, executablePath, teamHubCLIBin string) (map[string]string, error) {
	environment = cloneEnvironment(environment)
	if !native.DSHRequiresWindowsLauncher(executablePath) {
		return environment, nil
	}
	launcherPath := ""
	daemonExecutable, _ := os.Executable()
	var candidates []string
	if strings.TrimSpace(daemonExecutable) != "" && filepath.IsAbs(daemonExecutable) {
		candidates = append(candidates, native.DSHLauncherPath(daemonExecutable))
	}
	if strings.TrimSpace(teamHubCLIBin) != "" && filepath.IsAbs(teamHubCLIBin) {
		candidates = append(candidates, filepath.Join(teamHubCLIBin, "computer-tools", "bin", "linger-dsh-launcher.exe"))
		// Desktop keeps TeamHub at resources/app/dist/teamhub-cli and the
		// Computer tools at resources/cli/computer-tools.
		candidates = append(candidates, filepath.Join(filepath.Dir(filepath.Dir(filepath.Dir(teamHubCLIBin))), "cli", "computer-tools", "bin", "linger-dsh-launcher.exe"))
	}
	for _, candidate := range candidates {
		if strings.TrimSpace(candidate) == "" {
			continue
		}
		if info, err := os.Stat(candidate); err == nil && info.Mode().IsRegular() {
			launcherPath = candidate
			break
		}
	}
	if launcherPath == "" {
		return nil, errors.New("DSH launcher_missing: bundled linger-dsh-launcher.exe is required for the Windows Electron carrier")
	}
	if environment == nil {
		environment = make(map[string]string)
	}
	environment["DSH_LAUNCHER_PATH"] = launcherPath
	if cliDir := dshTeamHubCLIDirectory(daemonExecutable, teamHubCLIBin); cliDir != "" {
		environment["PATH"] = mergeWindowsSearchPath(cliDir, environment["PATH"], "")
	}
	return environment, nil
}

func dshTeamHubCLIDirectory(daemonExecutable, teamHubCLIBin string) string {
	var candidates []string
	if strings.TrimSpace(daemonExecutable) != "" && filepath.IsAbs(daemonExecutable) {
		candidates = append(candidates, filepath.Join(filepath.Dir(daemonExecutable), "..", "cli"))
	}
	if strings.TrimSpace(teamHubCLIBin) != "" && filepath.IsAbs(teamHubCLIBin) {
		candidates = append(candidates, teamHubCLIBin)
		// Desktop keeps TeamHub at resources/app/dist/teamhub-cli.
		candidates = append(candidates, filepath.Join(filepath.Dir(filepath.Dir(filepath.Dir(teamHubCLIBin))), "cli"))
	}
	for _, candidate := range candidates {
		if strings.TrimSpace(candidate) == "" {
			continue
		}
		if info, err := os.Stat(filepath.Join(candidate, "teamhub.exe")); err == nil && info.Mode().IsRegular() {
			return candidate
		}
	}
	return ""
}
