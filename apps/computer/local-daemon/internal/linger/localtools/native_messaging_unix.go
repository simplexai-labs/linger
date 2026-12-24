//go:build !windows

package localtools

import (
	"os"
	"path/filepath"
	"runtime"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/platform/privatefs"
)

// InstallNativeMessagingHost writes Chrome's user-level Native Messaging host
// manifest for the Linger browser extension. On macOS and Linux it writes into
// Chrome's default location and any installed Chromium-family browser folders.
func InstallNativeMessagingHost(homeDir, executable string, env []string) error {
	if homeDir == "" || executable == "" {
		return nil
	}
	manifest, err := buildNativeMessagingManifest(executable)
	if err != nil {
		return err
	}
	targets := nativeMessagingManifestDirs(runtime.GOOS, homeDir, env)
	var firstErr error
	for _, target := range targets {
		if target.onlyIfParentExists {
			if _, statErr := os.Stat(filepath.Dir(target.dir)); statErr != nil {
				continue
			}
		}
		if mkErr := os.MkdirAll(target.dir, 0o750); mkErr != nil {
			if firstErr == nil {
				firstErr = mkErr
			}
			continue
		}
		manifestPath := filepath.Join(target.dir, NativeMessagingHostName+".json")
		if writeErr := privatefs.WriteFile(manifestPath, append(manifest, '\n'), false); writeErr != nil && firstErr == nil {
			firstErr = writeErr
		}
	}
	return firstErr
}

type nativeManifestTarget struct {
	dir                string
	onlyIfParentExists bool
}

func nativeMessagingManifestDirs(goos, homeDir string, env []string) []nativeManifestTarget {
	switch goos {
	case "darwin":
		appSupport := filepath.Join(homeDir, "Library", "Application Support")
		return []nativeManifestTarget{
			{dir: filepath.Join(appSupport, "Google", "Chrome", "NativeMessagingHosts"), onlyIfParentExists: false},
			{dir: filepath.Join(appSupport, "Google", "Chrome Beta", "NativeMessagingHosts"), onlyIfParentExists: true},
			{dir: filepath.Join(appSupport, "Google", "Chrome Canary", "NativeMessagingHosts"), onlyIfParentExists: true},
			{dir: filepath.Join(appSupport, "Chromium", "NativeMessagingHosts"), onlyIfParentExists: true},
			{dir: filepath.Join(appSupport, "Microsoft Edge", "NativeMessagingHosts"), onlyIfParentExists: true},
			{dir: filepath.Join(appSupport, "BraveSoftware", "Brave-Browser", "NativeMessagingHosts"), onlyIfParentExists: true},
			{dir: filepath.Join(appSupport, "Arc", "User Data", "NativeMessagingHosts"), onlyIfParentExists: true},
		}
	case "linux":
		// The browser runs with the person's own XDG config directory, so the
		// manifest goes there; the profile folder has to exist first, which
		// keeps this from creating an empty google-chrome that a Chromium-only
		// desktop would then resolve to.
		config := linuxConfigHome(env)
		if config == "" {
			config = filepath.Join(homeDir, ".config")
		}
		return []nativeManifestTarget{
			{dir: filepath.Join(config, "google-chrome", "NativeMessagingHosts"), onlyIfParentExists: true},
			{dir: filepath.Join(config, "chromium", "NativeMessagingHosts"), onlyIfParentExists: true},
			{dir: filepath.Join(config, "microsoft-edge", "NativeMessagingHosts"), onlyIfParentExists: true},
			{dir: filepath.Join(config, "BraveSoftware", "Brave-Browser", "NativeMessagingHosts"), onlyIfParentExists: true},
		}
	default:
		return nil
	}
}
