//go:build !windows

package localtools

import (
	"os"
	"path/filepath"
	"runtime"
	"syscall"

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
		if mkErr := prepareNativeMessagingDir(target.dir); mkErr != nil {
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

func prepareNativeMessagingDir(path string) error {
	if err := os.MkdirAll(path, 0o750); err != nil || runtime.GOOS != "linux" {
		return err
	}
	// Other installers can leave this directory group-writable. Only remove
	// group write on the same directory we inspected.
	dir, err := os.OpenFile(path, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	defer dir.Close()
	info, err := dir.Stat()
	if err != nil {
		return err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	mode := info.Mode()
	if mode&^os.ModePerm == os.ModeDir && mode.Perm()&0o002 == 0 && mode.Perm()&0o020 != 0 &&
		ok && uint64(stat.Uid) == uint64(os.Getuid()) && uint64(stat.Gid) == uint64(os.Getgid()) {
		return dir.Chmod(mode.Perm() &^ 0o020)
	}
	return nil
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
		config := linuxConfigHome(homeDir, env)
		return []nativeManifestTarget{
			{dir: filepath.Join(config, "google-chrome", "NativeMessagingHosts"), onlyIfParentExists: false},
			{dir: filepath.Join(config, "chromium", "NativeMessagingHosts"), onlyIfParentExists: true},
			{dir: filepath.Join(config, "microsoft-edge", "NativeMessagingHosts"), onlyIfParentExists: true},
			{dir: filepath.Join(config, "BraveSoftware", "Brave-Browser", "NativeMessagingHosts"), onlyIfParentExists: true},
		}
	default:
		return nil
	}
}
