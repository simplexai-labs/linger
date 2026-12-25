// Command linger-win-launcher is the thin outer Windows executable placed at
// %LOCALAPPDATA%\Programs\Linger\Linger.exe. It resolves the active versioned
// app-<version>\Linger.exe via current.json (with highest-semver fallback),
// forwards arguments, and exits immediately in GUI mode so the root install
// directory holds zero long-lived executable handles across in-place updates.
package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/platform/winupdate"
)

type launchMode int

const (
	modeDetachedGUI launchMode = iota
	modeSyncPassthrough
)

type launchPlan struct {
	program    string
	args       []string
	env        []string
	workDir    string
	mode       launchMode
	versionDir string
}

type envLookup func(key string) (string, bool)

func isElectronRunAsNode(getenv envLookup) bool {
	val, ok := getenv("ELECTRON_RUN_AS_NODE")
	if !ok {
		return false
	}
	trimmed := strings.TrimSpace(val)
	return trimmed != "" && trimmed != "0"
}

func hasQuitFlag(args []string) bool {
	for _, arg := range args {
		if arg == "--quit" {
			return true
		}
	}
	return false
}

func isLegacyRootInstallerScript(installDir, arg string) bool {
	if strings.TrimSpace(arg) == "" {
		return false
	}
	expected := filepath.Clean(filepath.Join(append([]string{installDir}, winupdate.LegacyInstallerScriptRelParts...)...))
	candidate := filepath.Clean(arg)
	if !filepath.IsAbs(candidate) {
		candidate = filepath.Clean(filepath.Join(installDir, candidate))
	}
	return strings.EqualFold(candidate, expected)
}

func resolveSharedNodeExe(installDir string, getenv envLookup, isRegular func(string) bool) string {
	var homes []string
	if raw, ok := getenv("LINGER_HOME"); ok && strings.TrimSpace(raw) != "" {
		homes = append(homes, strings.TrimSpace(raw))
	}
	if home, ok := getenv("USERPROFILE"); ok && strings.TrimSpace(home) != "" {
		homes = append(homes, filepath.Join(strings.TrimSpace(home), ".simplexai"))
	} else if home, err := os.UserHomeDir(); err == nil && home != "" {
		homes = append(homes, filepath.Join(home, ".simplexai"))
	}

	cleanInstall := filepath.Clean(installDir)
	for _, home := range homes {
		nodeRoot := filepath.Join(home, "desktop", "node")
		entries, err := os.ReadDir(nodeRoot)
		if err != nil {
			continue
		}
		type nodeCandidate struct {
			version string
			path    string
		}
		var found []nodeCandidate
		for _, entry := range entries {
			if !entry.IsDir() {
				continue
			}
			ver := strings.TrimPrefix(entry.Name(), "v")
			candidate := filepath.Join(nodeRoot, entry.Name(), "node.exe")
			// Never pick a binary located inside installDir.
			if isPathInside(candidate, cleanInstall) {
				continue
			}
			if isRegular(candidate) {
				found = append(found, nodeCandidate{version: ver, path: candidate})
			}
		}
		if len(found) == 0 {
			continue
		}
		sort.Slice(found, func(i, j int) bool {
			return winupdate.CompareSemver(found[i].version, found[j].version) > 0
		})
		return found[0].path
	}
	return ""
}

func isPathInside(candidate, root string) bool {
	cleanCandidate := filepath.Clean(candidate)
	cleanRoot := filepath.Clean(root)
	if strings.EqualFold(cleanCandidate, cleanRoot) {
		return true
	}
	sep := string(filepath.Separator)
	prefix := cleanRoot
	if !strings.HasSuffix(prefix, sep) {
		prefix += sep
	}
	return len(cleanCandidate) > len(prefix) && strings.EqualFold(cleanCandidate[:len(prefix)], prefix)
}

func chooseSafeWorkingDir(installDir string, getenv envLookup, isDir func(string) bool) string {
	if ud, ok := getenv("LINGER_DESKTOP_USER_DATA"); ok && strings.TrimSpace(ud) != "" {
		clean := filepath.Clean(strings.TrimSpace(ud))
		if !isPathInside(clean, installDir) && isDir(clean) {
			return clean
		}
	}
	if appData, ok := getenv("APPDATA"); ok && strings.TrimSpace(appData) != "" {
		lingerData := filepath.Join(strings.TrimSpace(appData), "Linger")
		if !isPathInside(lingerData, installDir) && isDir(lingerData) {
			return lingerData
		}
	}
	if tmp := os.TempDir(); tmp != "" && !isPathInside(tmp, installDir) && isDir(tmp) {
		return tmp
	}
	return ""
}

func filterOutEnvKey(environ []string, key string) []string {
	out := make([]string, 0, len(environ))
	for _, entry := range environ {
		k, _, ok := strings.Cut(entry, "=")
		if ok && strings.EqualFold(k, key) {
			continue
		}
		out = append(out, entry)
	}
	return out
}

func buildLaunchPlan(
	executable string,
	args []string,
	environ []string,
	getenv envLookup,
	readPointer func(string) ([]byte, error),
	validateVersionTarget func(versionDir, exePath string) bool,
	isRegular func(string) bool,
	isDir func(string) bool,
) (launchPlan, error) {
	installDir := filepath.Dir(filepath.Clean(executable))
	versionDir, _, err := winupdate.ResolveActiveVersionDir(installDir, readPointer, validateVersionTarget)
	if err != nil {
		return launchPlan{}, err
	}
	targetExe := filepath.Join(versionDir, "Linger.exe")
	forwardedArgs := append([]string(nil), args...)

	runAsNode := isElectronRunAsNode(getenv)
	if runAsNode && len(forwardedArgs) > 0 && isLegacyRootInstallerScript(installDir, forwardedArgs[0]) {
		versionedScript := filepath.Join(append([]string{versionDir}, winupdate.LegacyInstallerScriptRelParts...)...)
		if !isRegular(versionedScript) {
			return launchPlan{}, fmt.Errorf("versioned installer script missing at %s", versionedScript)
		}
		forwardedArgs[0] = versionedScript
		if sharedNode := resolveSharedNodeExe(installDir, getenv, isRegular); sharedNode != "" {
			return launchPlan{
				program:    sharedNode,
				args:       forwardedArgs,
				env:        filterOutEnvKey(environ, "ELECTRON_RUN_AS_NODE"),
				workDir:    chooseSafeWorkingDir(installDir, getenv, isDir),
				mode:       modeSyncPassthrough,
				versionDir: versionDir,
			}, nil
		}
		// Shared Node is unavailable (for example, uninstalling before runtime
		// setup completed); keep the rewritten versioned installer.js when
		// falling back to the versioned Electron binary under
		// ELECTRON_RUN_AS_NODE=1 so --stop never executes the root stub.
		return launchPlan{
			program:    targetExe,
			args:       forwardedArgs,
			env:        environ,
			workDir:    chooseSafeWorkingDir(installDir, getenv, isDir),
			mode:       modeSyncPassthrough,
			versionDir: versionDir,
		}, nil
	}

	if runAsNode || hasQuitFlag(forwardedArgs) {
		return launchPlan{
			program:    targetExe,
			args:       forwardedArgs,
			env:        environ,
			mode:       modeSyncPassthrough,
			versionDir: versionDir,
		}, nil
	}

	return launchPlan{
		program:    targetExe,
		args:       forwardedArgs,
		env:        environ,
		workDir:    chooseSafeWorkingDir(installDir, getenv, isDir),
		mode:       modeDetachedGUI,
		versionDir: versionDir,
	}, nil
}

func runLauncher(executable string, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	plan, err := buildLaunchPlan(
		executable,
		args,
		os.Environ(),
		os.LookupEnv,
		readPointerNoReparse,
		validateVersionedTargetNoReparse,
		isRegularFileNoReparse,
		isDirectoryNoReparse,
	)
	if err != nil {
		return err
	}
	return executeLaunchPlan(plan, stdin, stdout, stderr)
}

func main() {
	executable, err := os.Executable()
	if err == nil {
		err = runLauncher(executable, os.Args[1:], os.Stdin, os.Stdout, os.Stderr)
	}
	if err == nil {
		return
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && exitErr.ExitCode() >= 0 {
		os.Exit(exitErr.ExitCode())
	}
	_, _ = fmt.Fprintf(os.Stderr, "linger-win-launcher: %v\n", err)
	os.Exit(1)
}
