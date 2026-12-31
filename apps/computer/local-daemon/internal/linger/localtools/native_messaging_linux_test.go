//go:build linux

package localtools

import (
	"encoding/json"
	"flag"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
)

func TestInstallNativeMessagingHostLinuxGroupWritableDirectory(t *testing.T) {
	// A process-wide umask must not affect other tests.
	if flag.Arg(0) != "test-umask" {
		cmd := exec.Command(os.Args[0], "-test.run=^"+t.Name()+"$", "--", "test-umask")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("native host installation: %v\n%s", err, out)
		}
		return
	}
	testNativeHostWithUmask(t, 0o002, 0o775, 0o755)
	testNativeHostWithUmask(t, 0o007, 0o770, 0o750)
}

func testNativeHostWithUmask(t *testing.T, mask int, before, after os.FileMode) {
	t.Helper()
	syscall.Umask(mask)
	home, config := t.TempDir(), t.TempDir()
	env := ChildEnvironment(map[string]string{"HOME": home, "XDG_CONFIG_HOME": config})
	dir := filepath.Join(config, "google-chrome", "NativeMessagingHosts")
	if err := os.MkdirAll(dir, 0o777); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, NativeMessagingHostName+".json")
	for i, executable := range []string{"/bin/first", "/bin/updated"} {
		if i > 0 {
			if err := os.Chmod(dir, before); err != nil {
				t.Fatal(err)
			}
		}
		checkNativeHostMode(t, dir, before)
		if err := InstallNativeMessagingHost(home, executable, env); err != nil {
			t.Fatal(err)
		}
		checkNativeHostMode(t, dir, after)
		checkNativeHostMode(t, path, 0o600)
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var manifest nativeMessagingManifest
		if err := json.Unmarshal(data, &manifest); err != nil {
			t.Fatal(err)
		}
		if manifest.Path != executable {
			t.Fatalf("manifest path = %q, want %q", manifest.Path, executable)
		}
	}
	if _, err := os.Stat(filepath.Join(home, ".config")); !os.IsNotExist(err) {
		t.Fatalf("unexpected fallback to ~/.config with XDG_CONFIG_HOME set: %v", err)
	}
}

func TestInstallNativeMessagingHostLinuxRejectsUnsafeDirectory(t *testing.T) {
	for _, tc := range []struct {
		name string
		mode os.FileMode
		link bool
	}{
		{"world writable", 0o777, false},
		{"setgid", os.ModeSetgid | 0o770, false},
		{"sticky", os.ModeSticky | 0o775, false},
		{"symlink", 0o775, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			parent := filepath.Join(home, ".config", "google-chrome")
			if err := os.MkdirAll(parent, 0o700); err != nil {
				t.Fatal(err)
			}
			dir := filepath.Join(parent, "NativeMessagingHosts")
			if tc.link {
				target := t.TempDir()
				if err := os.Symlink(target, dir); err != nil {
					t.Fatal(err)
				}
				dir = target
			} else if err := os.Mkdir(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(dir, tc.mode); err != nil {
				t.Fatal(err)
			}
			if err := InstallNativeMessagingHost(home, "/bin/host", nil); err == nil {
				t.Fatal("expected unsafe directory to be refused")
			}
			checkNativeHostMode(t, dir, tc.mode)
			if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
				t.Fatalf("unsafe directory contents = %v, %v", entries, err)
			}
		})
	}
}

func checkNativeHostMode(t *testing.T, path string, want os.FileMode) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode() &^ os.ModeType; got != want {
		t.Fatalf("%s permissions = %o, want %o", path, got, want)
	}
}
