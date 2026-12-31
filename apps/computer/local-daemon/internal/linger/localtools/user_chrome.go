package localtools

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
)

// childEnvironmentKeys are the only variables browser and desktop children
// inherit. Windows needs its folder variables: Playwright locates chrome.exe
// and Node resolves system paths through them.
var childEnvironmentKeys = []string{"HOME", "USER", "PATH", "TMPDIR", "TEMP", "TMP", "LANG", "LC_ALL", "TZ", "XDG_RUNTIME_DIR", "XDG_CONFIG_HOME",
	"DISPLAY", "WAYLAND_DISPLAY", "XAUTHORITY", "DBUS_SESSION_BUS_ADDRESS", "XDG_SESSION_TYPE",
	"USERPROFILE", "USERNAME", "LOCALAPPDATA", "APPDATA", "PROGRAMFILES", "PROGRAMFILES(X86)", "PROGRAMW6432", "PROGRAMDATA",
	"SYSTEMROOT", "SYSTEMDRIVE", "WINDIR", "COMSPEC", "PATHEXT", "HOMEDRIVE", "HOMEPATH"}

// ChildEnvironment filters source to the OS and display variables browser and
// desktop child processes need, omitting ambient secrets and proxy overrides.
func ChildEnvironment(source map[string]string) []string {
	return childEnvironment(source)
}

func childEnvironment(source map[string]string) []string {
	var result []string
	for _, key := range childEnvironmentKeys {
		for name, value := range source {
			// Windows variable names are case-insensitive: ProgramFiles, Path.
			if value != "" && (name == key || (runtime.GOOS == "windows" && strings.EqualFold(name, key))) {
				result = append(result, name+"="+value)
				break
			}
		}
	}
	return result
}

func environmentValue(env []string, key string) string {
	return environmentValueForOS(runtime.GOOS, env, key)
}

func environmentValueForOS(goos string, env []string, key string) string {
	for _, entry := range env {
		name, value, _ := strings.Cut(entry, "=")
		if name == key || (goos == "windows" && strings.EqualFold(name, key)) {
			return value
		}
	}
	return ""
}

func (m *Manager) browserCandidates(includeChromiumFamily bool) (chrome, edge []string) {
	if m.browserCandidatesFn != nil {
		return m.browserCandidatesFn(m.env), nil
	}
	if includeChromiumFamily {
		return ChromiumBrowserCandidates(runtime.GOOS, m.env), nil
	}
	return BrowserCandidates(runtime.GOOS, m.env)
}

func (m *Manager) extensionChromeExecutable() string {
	chrome, _ := m.browserCandidates(false)
	return FirstExtensionBrowser(runtime.GOOS, chrome)
}

// FirstExtensionBrowser finds the first installed candidate for extension pairing.
// Linux profile discovery targets Google Chrome. Chromium has its own
// profile, and its Snap build cannot launch the native host.
func FirstExtensionBrowser(goos string, candidates []string) string {
	for _, path := range candidates {
		if goos == "linux" && isLinuxChromium(path) {
			continue
		}
		if isBrowserExecutable(goos, path) {
			return path
		}
	}
	return ""
}

func isLinuxChromium(path string) bool {
	name := filepath.Base(path)
	return name == "chromium" || name == "chromium-browser"
}

// A paired Linger extension can lack a browser path when /proc is restricted.
// Snap cannot start the native host. On Ubuntu chromium-browser can also be
// a wrapper around the Snap launcher, so only use it when Snap is absent.
func linuxPairedChromium(candidates []string) string {
	var alternate string
	var hasSnap bool
	for _, path := range candidates {
		if !isLinuxChromium(path) || !isBrowserExecutable("linux", path) {
			continue
		}
		target, err := filepath.EvalSymlinks(path)
		if err != nil {
			continue
		}
		if filepath.Base(target) == "snap" || filepath.Dir(path) == "/snap/bin" ||
			strings.HasPrefix(target, "/snap/") || strings.HasPrefix(target, "/var/lib/snapd/snap/") {
			hasSnap = true
			continue
		}
		if filepath.Base(target) != "chromium-browser" {
			return path
		}
		if alternate == "" {
			alternate = path
		}
	}
	if hasSnap {
		return ""
	}
	return alternate
}

// ChromiumBrowserCandidates returns, in lookup order, where Google Chrome and
// other Chromium-family browsers registered for Linger Native Messaging may be
// installed on goos.
func ChromiumBrowserCandidates(goos string, env []string) []string {
	chrome, edge := BrowserCandidates(goos, env)
	candidates := append([]string(nil), chrome...)
	switch goos {
	case "darwin":
		apps := []struct{ app, bin string }{
			{"Google Chrome Beta.app", "Google Chrome Beta"},
			{"Google Chrome Canary.app", "Google Chrome Canary"},
			{"Chromium.app", "Chromium"},
			{"Microsoft Edge.app", "Microsoft Edge"},
			{"Brave Browser.app", "Brave Browser"},
			{"Arc.app", "Arc"},
		}
		for _, entry := range apps {
			candidates = append(candidates, filepath.Join("/Applications", entry.app, "Contents", "MacOS", entry.bin))
		}
		if home := environmentValueForOS(goos, env, "HOME"); home != "" {
			for _, entry := range apps {
				candidates = append(candidates, filepath.Join(home, "Applications", entry.app, "Contents", "MacOS", entry.bin))
			}
		}
	case "windows":
		roots := []string{"LOCALAPPDATA", "PROGRAMFILES", "PROGRAMFILES(X86)", "PROGRAMW6432"}
		relatives := [][]string{
			{"Google", "Chrome Beta", "Application", "chrome.exe"},
			{"Google", "Chrome SxS", "Application", "chrome.exe"},
			{"BraveSoftware", "Brave-Browser", "Application", "brave.exe"},
			{"Chromium", "Application", "chrome.exe"},
		}
		for _, root := range roots {
			base := environmentValueForOS(goos, env, root)
			if base == "" {
				continue
			}
			for _, rel := range relatives {
				parts := append([]string{base}, rel...)
				candidates = append(candidates, filepath.Join(parts...))
			}
		}
		candidates = append(candidates, edge...)
	case "linux":
		candidates = append(candidates,
			"/usr/bin/microsoft-edge",
			"/usr/bin/microsoft-edge-stable",
			"/usr/bin/brave-browser",
			"/usr/bin/brave-browser-stable",
		)
		for _, folder := range filepath.SplitList(environmentValueForOS(goos, env, "PATH")) {
			if !filepath.IsAbs(folder) {
				continue
			}
			for _, name := range []string{"microsoft-edge-stable", "microsoft-edge", "brave-browser-stable", "brave-browser"} {
				candidates = append(candidates, filepath.Join(folder, name))
			}
		}
	}
	return candidates
}

// validatedBrowserExecutable returns path when it refers to an existing
// absolute executable file that is not a shell, init, test runner, or Linger
// host binary.
func validatedBrowserExecutable(path string) string {
	cleaned := strings.TrimSpace(path)
	if cleaned == "" || !filepath.IsAbs(cleaned) {
		return ""
	}
	base := strings.ToLower(filepath.Base(cleaned))
	switch base {
	case "", ".", "..",
		"go", "go.exe",
		"sh", "bash", "zsh", "fish", "dash", "csh", "tcsh",
		"launchd", "systemd", "init",
		"node", "node.exe",
		"python", "python3", "python.exe",
		"cmd.exe", "powershell.exe", "pwsh", "pwsh.exe":
		return ""
	}
	if strings.HasSuffix(base, ".test") || strings.HasSuffix(base, ".test.exe") || strings.HasPrefix(base, "linger-computer") {
		return ""
	}
	if !isBrowserExecutable(runtime.GOOS, cleaned) {
		return ""
	}
	return cleaned
}

// ManagedBrowserExecutable locates a browser for the isolated Agent profile,
// including Chromium on Linux and Edge on macOS and Windows.
func ManagedBrowserExecutable(env []string) string {
	return managedBrowserExecutable(BrowserCandidates(runtime.GOOS, env))
}

// DesktopSessionReady reports whether an interactive, unlocked desktop session
// is available on the current host.
func DesktopSessionReady() error {
	if err := interactiveSession(); err != nil {
		return err
	}
	return desktopReady()
}

func managedBrowserExecutable(chrome, edge []string) string {
	if executable := firstFile(chrome); executable != "" {
		return executable
	}
	return firstFile(edge)
}

func linuxBrowsersOnPath(env []string) []string {
	var paths []string
	for _, folder := range filepath.SplitList(environmentValueForOS("linux", env, "PATH")) {
		if !filepath.IsAbs(folder) {
			continue
		}
		for _, name := range []string{"google-chrome-stable", "google-chrome", "chromium", "chromium-browser"} {
			paths = append(paths, filepath.Join(folder, name))
		}
	}
	return paths
}

// BrowserCandidates returns, in lookup order, where Google Chrome and
// Microsoft Edge may be installed on goos. Edge has no Linux candidates
// because the Agent profile falls back to it only on macOS and Windows.
// doctor and the browser launch share these lists so they agree on whether
// a browser is installed.
func BrowserCandidates(goos string, env []string) (chrome, edge []string) {
	switch goos {
	case "linux":
		// Prefer Snap Chromium over Ubuntu's chromium-browser wrapper so the
		// isolated profile uses the confined browser's directory.
		chrome = []string{
			"/usr/bin/google-chrome", "/usr/bin/google-chrome-stable", "/opt/google/chrome/chrome",
			"/snap/bin/chromium", "/usr/bin/chromium", "/usr/bin/chromium-browser",
		}
		chrome = append(chrome, linuxBrowsersOnPath(env)...)
	case "darwin":
		chrome = []string{"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome"}
		edge = []string{"/Applications/Microsoft Edge.app/Contents/MacOS/Microsoft Edge"}
		if home := environmentValueForOS(goos, env, "HOME"); home != "" {
			chrome = append(chrome, filepath.Join(home, "Applications/Google Chrome.app/Contents/MacOS/Google Chrome"))
			edge = append(edge, filepath.Join(home, "Applications/Microsoft Edge.app/Contents/MacOS/Microsoft Edge"))
		}
	case "windows":
		for _, root := range []string{"LOCALAPPDATA", "PROGRAMFILES", "PROGRAMFILES(X86)", "PROGRAMW6432"} {
			if base := environmentValueForOS(goos, env, root); base != "" {
				chrome = append(chrome, filepath.Join(base, "Google", "Chrome", "Application", "chrome.exe"))
			}
		}
		for _, root := range []string{"PROGRAMFILES(X86)", "PROGRAMFILES", "PROGRAMW6432", "LOCALAPPDATA"} {
			if base := environmentValueForOS(goos, env, root); base != "" {
				edge = append(edge, filepath.Join(base, "Microsoft", "Edge", "Application", "msedge.exe"))
			}
		}
	}
	return chrome, edge
}

func firstFile(candidates []string) string {
	return FirstBrowserExecutable(runtime.GOOS, candidates)
}

// FirstBrowserExecutable selects the first usable browser, preserving the
// original path because Snap dispatches on the name of the symlink.
func FirstBrowserExecutable(goos string, candidates []string) string {
	for _, candidate := range candidates {
		if isBrowserExecutable(goos, candidate) {
			return candidate
		}
	}
	return ""
}

func isBrowserExecutable(goos, path string) bool {
	if !isRegularFile(path) {
		return false
	}
	if goos != "linux" || runtime.GOOS == "windows" {
		return true
	}
	// An absolute path checks execute access without consulting the host PATH.
	if !filepath.IsAbs(path) {
		return false
	}
	_, err := exec.LookPath(path)
	return err == nil
}

func linuxConfigHome(home string, env []string) string {
	if config := environmentValueForOS("linux", env, "XDG_CONFIG_HOME"); filepath.IsAbs(config) {
		return config
	}
	if home == "" {
		return ""
	}
	return filepath.Join(home, ".config")
}

func chromeUserDataDirectory(env []string) string {
	return ChromeUserDataDirectory(runtime.GOOS, env)
}

// ChromeUserDataDirectory returns the Google Chrome profile root for the
// requested platform, or an empty path when its home directory is unknown.
func ChromeUserDataDirectory(goos string, env []string) string {
	switch goos {
	case "linux":
		if config := linuxConfigHome(environmentValueForOS(goos, env, "HOME"), env); config != "" {
			return filepath.Join(config, "google-chrome")
		}
	case "darwin":
		if home := environmentValueForOS(goos, env, "HOME"); home != "" {
			return filepath.Join(home, "Library", "Application Support", "Google", "Chrome")
		}
	case "windows":
		if local := environmentValueForOS(goos, env, "LOCALAPPDATA"); local != "" {
			return filepath.Join(local, "Google", "Chrome", "User Data")
		}
	}
	return ""
}

type userChromeInstall struct{ executable, profile string }

// manyClientsExtension is the first Playwright Extension version that keeps
// several Playwright clients connected at once, each in its own tab group.
// An earlier version may drop one client when the next connects.
var manyClientsExtension = [3]int{0, 5, 0}

// extensionTakesManyClients reports whether every installed version of the
// Playwright Extension in profile is at least manyClientsExtension. Chrome may
// keep an old version folder until it restarts, so any older or unreadable
// folder counts against it.
func extensionTakesManyClients(env []string, profile string) bool {
	data := chromeUserDataDirectory(env)
	if data == "" {
		return false
	}
	entries, err := os.ReadDir(filepath.Join(data, profile, "Extensions", playwrightExtensionID))
	if err != nil {
		return false
	}
	found := false
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		version, _, _ := strings.Cut(entry.Name(), "_")
		if !versionAtLeast(version, manyClientsExtension) {
			return false
		}
		found = true
	}
	return found
}

func versionAtLeast(version string, minimum [3]int) bool {
	parts := strings.Split(version, ".")
	for i, want := range minimum {
		got := 0
		if i < len(parts) {
			var err error
			if got, err = strconv.Atoi(parts[i]); err != nil {
				return false
			}
		}
		if got != want {
			return got > want
		}
	}
	return true
}

// extensionFileAccessOff reports whether the preferences in the Chrome
// profile directory show the Playwright Extension without file access. Chrome
// rejects the extension's DOM.setFileInputFiles without it, and only the user
// can turn it on. Chrome keeps the switch, off by default, in Secure
// Preferences or Preferences. Unreadable preferences report false so that
// Chrome decides.
func extensionFileAccessOff(profileDirectory string) bool {
	return extensionFileAccessOffFor(profileDirectory, playwrightExtensionID)
}

func extensionFileAccessOffFor(profileDirectory, extensionID string) bool {
	read := false
	for _, name := range []string{"Secure Preferences", "Preferences"} {
		encoded, err := os.ReadFile(filepath.Join(profileDirectory, name))
		if err != nil {
			continue
		}
		var prefs struct {
			Extensions struct {
				Settings map[string]struct {
					AllowFileAccess *bool `json:"newAllowFileAccess"`
				} `json:"settings"`
			} `json:"extensions"`
		}
		if json.Unmarshal(encoded, &prefs) != nil {
			continue
		}
		read = true
		if setting := prefs.Extensions.Settings[extensionID].AllowFileAccess; setting != nil && *setting {
			return false
		}
	}
	return read
}

// ExtensionInstalledInProfile reports whether extensionID is installed in
// profile under Chrome's user data directory. In addition to the standard
// Extensions/<id> folder used by store installs, it inspects Preferences and
// Secure Preferences so Developer Mode unpacked extensions are detected too.
func ExtensionInstalledInProfile(data, profile, extensionID string) bool {
	if data == "" || profile == "" || extensionID == "" {
		return false
	}
	if info, err := os.Stat(filepath.Join(data, profile, "Extensions", extensionID)); err == nil && info.IsDir() {
		return true
	}
	for _, name := range []string{"Secure Preferences", "Preferences"} {
		encoded, err := os.ReadFile(filepath.Join(data, profile, name))
		if err != nil {
			continue
		}
		var prefs struct {
			Extensions struct {
				Settings map[string]struct {
					State    *int   `json:"state"`
					Location int    `json:"location"`
					Path     string `json:"path"`
				} `json:"settings"`
			} `json:"extensions"`
		}
		if json.Unmarshal(encoded, &prefs) != nil {
			continue
		}
		entry, ok := prefs.Extensions.Settings[extensionID]
		if !ok {
			continue
		}
		if entry.State != nil && *entry.State != 1 {
			continue
		}
		if entry.Path != "" || entry.Location != 0 {
			return true
		}
	}
	return false
}

// userChromeSeat names what one task holds in the owner's everyday Chrome:
// its Agent's own tabs when the extension keeps several clients, or else the
// whole profile. Tasks of one seat take turns; seats of one profile do not.
func userChromeSeat(env []string, profile, agentID string) string {
	if extensionTakesManyClients(env, profile) {
		return profile + "\x00" + agentID
	}
	return profile
}

func userChromeSeatForConnection(env []string, chrome *browserConnection, agentID string) string {
	if chrome != nil && chrome.effectiveExtensionKind() == browserExtensionLinger {
		return chrome.Profile + "\x00" + agentID
	}
	return userChromeSeat(env, chrome.Profile, agentID)
}

// findUserChromeForLinger resolves the Chrome profile with an installed Linger
// extension, preferring the Chrome Web Store build over the unpacked dev build.
func (m *Manager) findUserChromeForLinger(requested string) (userChromeInstall, string, error) {
	var lastErr error
	for _, extensionID := range LingerExtensionIDs() {
		chrome, err := m.findUserChromeForExtension(requested, extensionID)
		if err == nil {
			return chrome, extensionID, nil
		}
		lastErr = err
		var browserErr *BrowserCommandError
		if errors.As(err, &browserErr) && browserErr.Code == "BROWSER_UNAVAILABLE" {
			return userChromeInstall{}, "", err
		}
	}
	return userChromeInstall{}, "", lastErr
}

// installedLingerExtensionID returns the Linger extension ID installed in
// profile (preferring the Chrome Web Store build over the unpacked dev build),
// falling back to PrimaryLingerExtensionID when none is detected on disk.
func installedLingerExtensionID(env []string, profile string) string {
	if data := chromeUserDataDirectory(env); data != "" && profile != "" {
		for _, extensionID := range LingerExtensionIDs() {
			if ExtensionInstalledInProfile(data, profile, extensionID) {
				return extensionID
			}
		}
	}
	return PrimaryLingerExtensionID()
}

func (m *Manager) findUserChromeForExtension(requested, extensionID string) (userChromeInstall, error) {
	executable := m.extensionChromeExecutable()
	if executable == "" {
		return userChromeInstall{}, &BrowserCommandError{"BROWSER_UNAVAILABLE", "install Google Chrome to connect the everyday browser", false}
	}
	data := chromeUserDataDirectory(m.env)
	installed := func(profile string) bool {
		return ExtensionInstalledInProfile(data, profile, extensionID)
	}
	extensionLabel := "Playwright Extension"
	installHint := "install the Playwright Extension in Chrome, then copy its token"
	if extensionID != playwrightExtensionID {
		extensionLabel = "Linger Chrome extension"
		installHint = "install the Linger Chrome extension in Chrome and try again"
	}
	if requested != "" {
		if !installed(requested) {
			return userChromeInstall{}, &BrowserCommandError{"BROWSER_EXTENSION_UNAVAILABLE", "install the " + extensionLabel + " in the Chrome profile " + requested, false}
		}
		return userChromeInstall{executable, requested}, nil
	}
	var state struct {
		Profile struct {
			LastUsed string `json:"last_used"`
		} `json:"profile"`
	}
	if encoded, err := os.ReadFile(filepath.Join(data, "Local State")); err == nil {
		_ = json.Unmarshal(encoded, &state)
	}
	candidates := []string{state.Profile.LastUsed, "Default"}
	if entries, err := os.ReadDir(data); err == nil {
		for _, entry := range entries {
			candidates = append(candidates, entry.Name())
		}
	}
	for _, profile := range candidates {
		if chromeProfilePattern.MatchString(profile) && installed(profile) {
			return userChromeInstall{executable, profile}, nil
		}
	}
	return userChromeInstall{}, &BrowserCommandError{"BROWSER_EXTENSION_UNAVAILABLE", installHint, false}
}
