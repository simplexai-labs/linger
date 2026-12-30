package workspace

import (
	"os"
	"path/filepath"
	"testing"
)

func writeTestGitConfig(t *testing.T, root, content string) {
	t.Helper()
	etcDir := filepath.Join(root, "etc")
	if err := os.MkdirAll(etcDir, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", etcDir, err)
	}
	if err := os.WriteFile(filepath.Join(etcDir, "gitconfig"), []byte(content), 0o644); err != nil {
		t.Fatalf("write gitconfig: %v", err)
	}
}

func TestGitInstallUsesCredentialHelperSelector(t *testing.T) {
	t.Run("detects helper-selector via ../etc/gitconfig", func(t *testing.T) {
		root := filepath.Join(t.TempDir(), "runtime", "git-bash")
		writeTestGitConfig(t, root, "[core]\r\n\tautocrlf = true\r\n[credential]\r\n\thelper = helper-selector\r\n")

		if !GitInstallUsesCredentialHelperSelector(filepath.Join(root, "bin", "bash.exe")) {
			t.Fatal("expected helper-selector detection for bin/bash.exe")
		}
		if !GitInstallUsesCredentialHelperSelector(filepath.Join(root, "cmd", "git.exe")) {
			t.Fatal("expected helper-selector detection for cmd/git.exe")
		}
	})

	t.Run("detects helper-selector via ../../etc/gitconfig with quotes, case, subsection, and comments", func(t *testing.T) {
		root := filepath.Join(t.TempDir(), "runtime", "git-bash")
		writeTestGitConfig(t, root, "\uFEFF[CREDENTIAL \"https://example.com\"] # comment\n\tHELPER = \"HELPER-SELECTOR\" ; inline\n")

		if !GitInstallUsesCredentialHelperSelector(filepath.Join(root, "usr", "bin", "bash.exe")) {
			t.Fatal("expected helper-selector detection for usr/bin/bash.exe")
		}
	})

	t.Run("stops at first existing etc/gitconfig without falling through", func(t *testing.T) {
		parent := filepath.Join(t.TempDir(), "runtime")
		root := filepath.Join(parent, "git-bash")
		writeTestGitConfig(t, parent, "[credential]\n\thelper = helper-selector\n")
		writeTestGitConfig(t, root, "[credential]\n\thelper = manager\n")

		if GitInstallUsesCredentialHelperSelector(filepath.Join(root, "bin", "bash.exe")) {
			t.Fatal("unexpected helper-selector detection when first existing etc/gitconfig uses manager")
		}
	})

	t.Run("ignores non-credential sections, comments, and missing config", func(t *testing.T) {
		root := filepath.Join(t.TempDir(), "runtime", "git-bash")
		writeTestGitConfig(t, root, "[other]\n\thelper = helper-selector\n[credential]\n\t# helper = helper-selector\n\t; helper = helper-selector\n\thelper = manager\n[core]\n\thelper = helper-selector\n")

		if GitInstallUsesCredentialHelperSelector(filepath.Join(root, "bin", "bash.exe")) {
			t.Fatal("unexpected helper-selector detection for non-credential/commented config")
		}
		if GitInstallUsesCredentialHelperSelector(filepath.Join(t.TempDir(), "missing", "bin", "bash.exe")) {
			t.Fatal("unexpected helper-selector detection when etc/gitconfig is missing")
		}
		if GitInstallUsesCredentialHelperSelector("   ") {
			t.Fatal("unexpected helper-selector detection for blank path")
		}
	})

	t.Run("memoizes results per cleaned path while keeping distinct paths independent", func(t *testing.T) {
		root := filepath.Join(t.TempDir(), "cached-git")
		writeTestGitConfig(t, root, "[credential]\n\thelper = helper-selector\n")
		bashPath := filepath.Join(root, "bin", "bash.exe")

		if !GitInstallUsesCredentialHelperSelector(bashPath) {
			t.Fatal("expected initial helper-selector detection")
		}

		// Removing etc/gitconfig does not cause subsequent lookups to re-read disk.
		if err := os.Remove(filepath.Join(root, "etc", "gitconfig")); err != nil {
			t.Fatalf("remove gitconfig: %v", err)
		}
		if !GitInstallUsesCredentialHelperSelector(bashPath) {
			t.Fatal("expected memoized result for same path after removing gitconfig")
		}
		uncleaned := filepath.Join(root, "bin") + string(filepath.Separator) + "." + string(filepath.Separator) + "bash.exe"
		if !GitInstallUsesCredentialHelperSelector(uncleaned) {
			t.Fatal("expected memoized result for equivalent uncleaned path")
		}
		if gitInstallUsesCredentialHelperSelectorUncached(bashPath) {
			t.Fatal("expected uncached helper to observe removed gitconfig")
		}

		otherRoot := filepath.Join(t.TempDir(), "distinct-git")
		writeTestGitConfig(t, otherRoot, "[credential]\n\thelper = manager\n")
		if GitInstallUsesCredentialHelperSelector(filepath.Join(otherRoot, "bin", "bash.exe")) {
			t.Fatal("distinct sanitized path should evaluate independently")
		}
	})
}

func TestResolveFirstWindowsGitOnPath(t *testing.T) {
	t.Run("returns first existing git.exe on semicolon-delimited Windows PATH", func(t *testing.T) {
		hostGit := `C:\Program Files\Git\cmd\git.exe`
		bundledGit := `C:\Linger\resources\runtime\git-bash\bin\git.exe`
		existing := map[string]bool{
			hostGit:    true,
			bundledGit: true,
		}
		got := resolveFirstWindowsGitOnPathWithStat(map[string]string{
			"Path": `C:\Windows\System32; "C:\Program Files\Git\cmd" ; C:\Linger\resources\runtime\git-bash\bin`,
		}, func(candidate string) bool {
			return existing[candidate]
		})
		if got != hostGit {
			t.Fatalf("resolved git.exe = %q, want %q", got, hostGit)
		}
	})

	t.Run("resolves real files on semicolon and colon PATH entries", func(t *testing.T) {
		root := t.TempDir()
		hostCmd := filepath.Join(root, "host-git", "cmd")
		bundledBin := filepath.Join(root, "bundled-git", "bin")
		for _, dir := range []string{hostCmd, bundledBin} {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatalf("mkdir %s: %v", dir, err)
			}
			if err := os.WriteFile(filepath.Join(dir, "git.exe"), []byte("MZ"), 0o755); err != nil {
				t.Fatalf("write git.exe: %v", err)
			}
		}

		wantHost := filepath.Join(hostCmd, "git.exe")
		if got := ResolveFirstWindowsGitOnPath(map[string]string{
			"PATH": hostCmd + ";" + bundledBin,
		}); got != wantHost {
			t.Fatalf("semicolon PATH resolved = %q, want %q", got, wantHost)
		}

		wantBundled := filepath.Join(bundledBin, "git.exe")
		if got := ResolveFirstWindowsGitOnPath(map[string]string{
			"PATH": filepath.Join(root, "empty") + ";" + bundledBin,
		}); got != wantBundled {
			t.Fatalf("fallback bundled PATH resolved = %q, want %q", got, wantBundled)
		}

		if got := ResolveFirstWindowsGitOnPath(map[string]string{"PATH": filepath.Join(root, "empty")}); got != "" {
			t.Fatalf("missing git.exe resolved = %q, want empty", got)
		}
	})
}
