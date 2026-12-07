//go:build windows

package winupdate

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const fixtureRelaunchMarker = "GO_WINUPDATE_FIXTURE_RELAUNCH_MARKER"

func TestMain(m *testing.M) {
	// The staged fixture is a copy of this test binary. When the real update
	// launcher starts it without arguments, attest which install it ran from.
	if marker := os.Getenv(fixtureRelaunchMarker); marker != "" && len(os.Args) == 1 && strings.EqualFold(filepath.Base(os.Args[0]), "Linger.exe") {
		exe, err := os.Executable()
		if err == nil {
			err = os.WriteFile(marker, []byte(exe), 0o600)
		}
		if err != nil {
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func TestWinUpdateFixtureHoldImage(t *testing.T) {
	if filepath.Base(os.Args[0]) != "linger-computer-daemon.exe" {
		return
	}
	fmt.Println("ready")
	_, _ = io.Copy(io.Discard, os.Stdin)
	os.Exit(0)
}

func TestRetrySnapshotMatchesExecutableIdentityAndMetadata(t *testing.T) {
	_, installDir, _, stagedDir := setupDirs(t, true)
	before, err := captureRetrySnapshot(installDir, stagedDir)
	if err != nil {
		t.Fatal(err)
	}
	same, err := captureRetrySnapshot(installDir, stagedDir)
	if err != nil || !before.matches(same) {
		t.Fatalf("expected unchanged paths to match: %v", err)
	}

	// Keep the directories fixed while varying one executable property at a time.
	for _, tc := range []struct {
		name   string
		change func(*retrySnapshot)
	}{
		{"installed executable identity", func(s *retrySnapshot) { s.executables[0].FileIndexLow++ }},
		{"staged executable identity", func(s *retrySnapshot) { s.executables[1].FileIndexLow++ }},
		{"staged executable size", func(s *retrySnapshot) { s.executables[1].FileSizeLow++ }},
		{"staged executable write time", func(s *retrySnapshot) { s.executables[1].LastWriteTime.LowDateTime++ }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			after := before
			tc.change(&after)
			if before.matches(after) {
				t.Fatal("expected the retry snapshot to detect the executable change")
			}
		})
	}
}

func TestRetryAfterInstalledDaemonExits(t *testing.T) {
	for _, mode := range []string{"image only", "legacy apply", "cancel", "retry", "still blocked", "staging changed", "staging missing"} {
		t.Run(mode, func(t *testing.T) {
			parent, installDir, _, stagedDir := setupDirs(t, true)
			root := filepath.Dir(parent)
			data := filepath.Join(root, "profile.db")
			marker := filepath.Join(root, "relaunched")
			if err := os.WriteFile(data, []byte("existing user data"), 0o600); err != nil {
				t.Fatal(err)
			}
			t.Setenv(fixtureRelaunchMarker, marker)

			binary, err := os.ReadFile(os.Args[0])
			if err != nil {
				t.Fatal(err)
			}
			exeName := "Linger.exe"
			installedExe := filepath.Join(installDir, exeName)
			if err := os.WriteFile(filepath.Join(stagedDir, exeName), binary, 0o755); err != nil {
				t.Fatal(err)
			}
			blockerExe := filepath.Join(installDir, "resources", "linger-computer-daemon.exe")
			if err := os.WriteFile(blockerExe, binary, 0o755); err != nil {
				t.Fatal(err)
			}
			blocker := exec.Command(blockerExe, "-test.run=^TestWinUpdateFixtureHoldImage$")
			blocker.Dir = installDir
			if mode == "image only" {
				blocker.Dir = root // Mapping an image alone need not block a directory rename.
			}
			input, err := blocker.StdinPipe()
			if err != nil {
				t.Fatal(err)
			}
			output, err := blocker.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			if err := blocker.Start(); err != nil {
				t.Fatal(err)
			}
			release := sync.OnceValue(func() error {
				_ = input.Close()
				return blocker.Wait()
			})
			t.Cleanup(func() { _ = release() })
			line, err := bufio.NewReader(output).ReadString('\n')
			if err != nil || strings.TrimSpace(line) != "ready" {
				t.Fatalf("installed daemon fixture did not start: %q (%v)", line, err)
			}
			oldApp := exec.Command(os.Args[0], "-test.run=^TestWinUpdateHelperSleep$")
			oldApp.Dir = root
			oldApp.Env = append(os.Environ(), "GO_WANT_WINUPDATE_SLEEP=1")
			if err := oldApp.Start(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = oldApp.Wait() })

			deps := defaultApplyDeps()
			deps.chdirFn = func(string) error { return nil }
			deps.rename1Timeout = 80 * time.Millisecond
			deps.retryInterval = 10 * time.Millisecond
			var prompts, reopenOld int
			backupTargets := map[string]bool{}
			if mode == "still blocked" {
				backupTime := time.UnixMilli(100)
				deps.nowFn = func() time.Time { return backupTime }
				deps.renameFn = func(from, to string) error {
					backupTargets[to] = true
					// Distinct times let the test check that Retry chooses a fresh backup name.
					backupTime = backupTime.Add(time.Millisecond)
					return os.Rename(from, to)
				}
			}
			if mode != "retry" && mode != "image only" {
				deps.relaunchFn = func(_, _ string) error { reopenOld++; return nil }
			}
			if mode != "legacy apply" && mode != "image only" {
				deps.retryBlockedMove = func(dir string) bool {
					prompts++
					if dir != installDir || reopenOld != 0 {
						t.Fatalf("expected prompt before relaunch for %s", installDir)
					}
					processes := strings.Join(runningLingerImages(dir), "\n")
					want := fmt.Sprintf("linger-computer-daemon.exe (PID %d)", blocker.Process.Pid)
					if !strings.Contains(processes, want) {
						t.Fatalf("expected installed image %s in %q", want, processes)
					}
					if mode == "cancel" {
						return false
					}
					if mode == "still blocked" {
						return true
					}
					if err := release(); err != nil {
						t.Fatal(err)
					}
					if mode == "staging changed" || mode == "staging missing" {
						if err := os.Rename(stagedDir, stagedDir+"-previous"); err != nil {
							t.Fatal(err)
						}
					}
					if mode == "staging changed" {
						if err := os.Mkdir(stagedDir, 0o755); err != nil {
							t.Fatal(err)
						}
						if err := os.WriteFile(filepath.Join(stagedDir, exeName), binary, 0o755); err != nil {
							t.Fatal(err)
						}
					}
					return true
				}
			}

			logPath := filepath.Join(root, "apply.log")
			request, err := json.Marshal(Request{
				ParentPID: oldApp.Process.Pid, InstallDir: installDir, StagedDir: stagedDir,
				Version: "0.17.0", SkipRegistry: true, LogPath: logPath,
			})
			if err != nil {
				t.Fatal(err)
			}
			configPath := filepath.Join(root, "apply.json")
			if err := os.WriteFile(configPath, request, 0o600); err != nil {
				t.Fatal(err)
			}
			err = applyConfigFile(context.Background(), configPath, deps)
			if _, statErr := os.Stat(configPath); !os.IsNotExist(statErr) {
				t.Fatalf("update config not removed: %v", statErr)
			}
			if mode != "retry" && mode != "image only" {
				if mode == "staging changed" || mode == "staging missing" {
					if !errors.Is(err, errRetryFilesChanged) || reopenOld != 0 {
						t.Fatalf("expected no swap or relaunch after staging changed, got %v, reopen=%d", err, reopenOld)
					}
				} else if !isTransientLockError(err) || reopenOld != 1 {
					t.Fatalf("expected old app fallback after real image lock, got %v, reopen=%d", err, reopenOld)
				}
				if mode == "legacy apply" {
					t.Logf("unmodified recovery behavior: %v", err)
				}
				if b, readErr := os.ReadFile(installedExe); readErr != nil || string(b) != "old-linger" {
					t.Fatalf("old executable changed: %v", readErr)
				}
			} else {
				if err != nil {
					t.Fatalf("expected successful apply after blocker exits: %v", err)
				}
				for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(20 * time.Millisecond) {
					got, err := os.ReadFile(marker)
					if err == nil && strings.EqualFold(string(got), installedExe) {
						break
					}
					if time.Now().After(deadline) {
						t.Fatalf("staged fixture did not run from installDir: %q, %v", got, err)
					}
				}
				backups, globErr := filepath.Glob(filepath.Join(parent, oldDirPrefix+"*"))
				if globErr != nil || len(backups) != 1 {
					t.Fatalf("expected one retained backup: %q (%v)", backups, globErr)
				}
				if got, err := os.ReadFile(filepath.Join(backups[0], exeName)); err != nil || string(got) != "old-linger" {
					t.Fatalf("previous installation not retained: %q (%v)", got, err)
				}
			}
			var warnings []string
			reportMoveAsideFailure(err, func(message string) { warnings = append(warnings, message) })
			switch mode {
			case "cancel":
				if len(warnings) != 0 {
					t.Fatalf("Cancel should stay silent, got %q", warnings)
				}
			case "still blocked":
				if len(backupTargets) != 2 {
					t.Fatalf("expected one fresh backup path for Retry, got %v", backupTargets)
				}
				if len(warnings) != 1 || !strings.Contains(warnings[0], "The previous version is reopening.") {
					t.Fatalf("expected a warning after the second blocked rename, got %q", warnings)
				}
			case "staging changed", "staging missing":
				if len(warnings) != 1 || !strings.Contains(warnings[0], "installation or staged files changed") {
					t.Fatalf("expected a warning after aborting a stale retry, got %q", warnings)
				}
			}
			if want := map[string]int{"cancel": 1, "retry": 1, "still blocked": 1, "staging changed": 1, "staging missing": 1}[mode]; prompts != want {
				t.Fatalf("prompted %d times; want %d", prompts, want)
			}
			if b, readErr := os.ReadFile(data); readErr != nil || string(b) != "existing user data" {
				t.Fatalf("external data changed: %q (%v)", b, readErr)
			}
		})
	}
}
