package permission

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

type stubAllowRequester struct{}

func (stubAllowRequester) Request(_ string, _ map[string]any, deliver func(json.RawMessage) error) error {
	return deliver(json.RawMessage(`{"decision":"allow"}`))
}

func (stubAllowRequester) Forget(string) {}

func TestSystemPrivilegeElevationBlocksInteractiveEscalation(t *testing.T) {
	t.Parallel()
	blocked := []string{
		`sudo apt-get install -y ffmpeg`,
		`/usr/bin/sudo launchctl load /Library/LaunchDaemons/com.example.plist`,
		`/usr/bin/SUDO id`,
		`sudo.exe id`,
		`runas.exe /user:Administrator cmd`,
		`gsudo.exe whoami`,
		`FOO=1 BAR=2 sudo -E npm install -g typescript`,
		`env FOO=1 sudo id`,
		`env -u HOME /usr/bin/sudo whoami`,
		`env - sudo id`,
		`env -iS "sudo id"`,
		`env --argv0 foo sudo id`,
		`env -S "sudo id"`,
		`env -S "osascript -e \"do shell script 'id' with administrator privileges\""`,
		`env --split-string="sudo id"`,
		`command sudo id`,
		`exec -ca foo sudo id`,
		`nohup sudo systemctl restart nginx`,
		`nohup -- sudo id`,
		`setsid -w sudo id`,
		`su\do id`,
		`echo hi && sudo id`,
		`echo hi & sudo id`,
		`echo hi || /usr/bin/pkexec apt install jq`,
		`if true; then sudo id; fi`,
		`for x in 1; do sudo id; done`,
		`{ sudo id; }`,
		`! sudo id`,
		`echo "$(sudo id)"`,
		"echo \"`sudo id`\"",
		`pkexec visudo`,
		`doas pkg_add jq`,
		`su - root -c "id"`,
		`osascript -e 'do shell script "installer -pkg foo.pkg -target /" with administrator privileges'`,
		`OSASCRIPT -e 'do shell script "id" with administrator privileges'`,
		`osascript -e "do shell script \"echo hi\" with   administrator   privileges"`,
		"osascript <<'EOF'\ndo shell script \"id\" with administrator privileges\nEOF",
		`echo 'do shell script "id" with administrator privileges' | osascript`,
		`printf '%s\n' 'do shell script "id" with administrator privileges' | /usr/bin/osascript`,
		`sh -c 'sudo apt update'`,
		`sh -c "osascript -e \"do shell script 'id' with administrator privileges\""`,
		`sh -c "echo \"don't\" && sudo id"`,
		`bash -lc "osascript -e 'do shell script \"id\" with administrator privileges'"`,
		`bash -c "powershell -Command \"Start-Process cmd -Verb RunAs\""`,
		`bash -c -- 'sudo id'`,
		`sh -eu -c -- "pkexec id"`,
		"bash <<'EOF'\nsudo id\nEOF",
		`sh <<< 'sudo id'`,
		`zsh -c 'doas id'`,
		`cmd /c "runas /user:Administrator cmd"`,
		`cmd.exe /c "gsudo whoami"`,
		`powershell -Command "Start-Process cmd -Verb RunAs"`,
		`powershell -NoProfile "Start-Process cmd -Verb RunAs"`,
	}
	for _, cmd := range blocked {
		if !SystemPrivilegeElevation(cmd) {
			t.Errorf("SystemPrivilegeElevation(%q) = false, want true", cmd)
		}
	}
}

func TestSystemPrivilegeElevationAllowsBenignCommandsAndProse(t *testing.T) {
	t.Parallel()
	allowed := []string{
		`npm --prefix ./agent install eslint`,
		`uv --directory ./agent add requests`,
		`osascript -e 'tell application "Finder" to get name of front window'`,
		"osascript <<'EOF'\ntell application \"Finder\" to activate\nEOF",
		"echo \"avoid with administrator privileges\" && osascript <<'EOF'\ntell application \"Finder\" to activate\nEOF",
		`echo "$HOME: with administrator privileges" && osascript -e 'tell application "Finder" to activate'`,
		`echo "Do not run sudo apt-get install"`,
		`grep -rn "with administrator privileges" apps/`,
		`git commit -m "Avoid osascript with administrator privileges and sudo"`,
		`teamhub message send --content "Never run sudo or pkexec in remote control"`,
		"X=\"$USER\"\nteamhub message send --file - <<'EOF'\nsudo apt install\nEOF",
		"# avoid; sudo is blocked\nls -la",
		`command -v sudo`,
		`which sudo`,
		`tar --no-same-owner -xzf archive.tar.gz`,
	}
	for _, cmd := range allowed {
		if SystemPrivilegeElevation(cmd) {
			t.Errorf("SystemPrivilegeElevation(%q) = true, want false", cmd)
		}
	}
}

func TestPowerShellPrivilegeElevationBlocksAndAllows(t *testing.T) {
	t.Parallel()
	blocked := []string{
		`Start-Process powershell -Verb RunAs -ArgumentList '-Command whoami'`,
		`Start-Process powershell -Verb:RunAs`,
		`Start-Process powershell -Verb:'RunAs'`,
		`Microsoft.PowerShell.Management\Start-Process powershell -Verb RunAs`,
		`saps cmd.exe -Verb 'runas'`,
		`if ($true) { Start-Process cmd -Verb RunAs }`,
		`$(sudo whoami)`,
		`echo "$(sudo whoami)"`,
		`&'sudo' id`,
		`& "C:\Tools\gsudo.exe" whoami`,
		`$psi = New-Object System.Diagnostics.ProcessStartInfo; $psi.Verb = 'runas'`,
		`$psi.Verb='runas'`,
		`$psi.Verb= 'runas'`,
		`$psi.Verb ='runas'`,
		`[System.Diagnostics.ProcessStartInfo]@{ FileName = 'cmd'; Verb = 'runas' }`,
		`[System.Diagnostics.ProcessStartInfo]@{Verb = 'runas'}`,
		`@{ Verb= 'runas' }`,
		`@{ Verb ='runas' }`,
		`powershell -Command "Start-Process cmd -Verb RunAs"`,
		`powershell "Start-Process cmd -Verb RunAs"`,
		`powershell -NoProfile "Start-Process cmd -Verb RunAs"`,
		`pwsh -c "gsudo whoami"`,
		`runas /user:Administrator cmd`,
		`C:\Windows\System32\runas.exe /user:Administrator cmd`,
		`sudo winget install jq`,
		`gsudo.exe choco install git`,
	}
	for _, cmd := range blocked {
		if !PowerShellPrivilegeElevation(cmd) {
			t.Errorf("PowerShellPrivilegeElevation(%q) = false, want true", cmd)
		}
	}

	allowed := []string{
		`Start-Process notepad.exe`,
		`git commit -m "block .Verb = 'runas'"`,
		`Select-String -Pattern "\.Verb = 'runas'" elevation.go`,
		`Write-Output "never run; sudo id"`,
		"Write-Output \"avoid `$(sudo whoami)\"",
		"Write-Output @'\nsudo winget install jq\n'@",
		`powershell -File runas-report.ps1`,
		`teamhub message send --content 'Avoid $psi.Verb = "runas"'`,
		`teamhub message send --content "note; sudo fails"`,
		`teamhub message send --content "Avoid Start-Process -Verb RunAs"`,
		`npm --prefix ./agent install typescript`,
	}
	for _, cmd := range allowed {
		if PowerShellPrivilegeElevation(cmd) {
			t.Errorf("PowerShellPrivilegeElevation(%q) = true, want false", cmd)
		}
	}
}

func TestShellTextHookUnconditionallyBlocksPrivilegeElevation(t *testing.T) {
	t.Parallel()

	t.Run("POSIX bash blocks sudo", func(t *testing.T) {
		var stderr bytes.Buffer
		code := shellTextHookForOSArgs(
			"darwin",
			nil,
			nil,
			strings.NewReader(`{"tool_name":"Bash","tool_input":{"command":"sudo apt-get update"}}`),
			&stderr,
		)
		if code != 2 || !strings.Contains(stderr.String(), "PRIVILEGED_SHELL_BLOCKED") {
			t.Fatalf("got code=%d stderr=%q, want exit 2 with PRIVILEGED_SHELL_BLOCKED", code, stderr.String())
		}
	})

	t.Run("Windows Codex --shell powershell blocks Start-Process -Verb RunAs even with tool_name Bash", func(t *testing.T) {
		var stderr bytes.Buffer
		code := shellTextHookForOSArgs(
			"windows",
			[]string{"--shell", "powershell"},
			nil,
			strings.NewReader(`{"tool_name":"Bash","tool_input":{"command":"Start-Process cmd -Verb:RunAs"}}`),
			&stderr,
		)
		if code != 2 || !strings.Contains(stderr.String(), "PRIVILEGED_SHELL_BLOCKED") {
			t.Fatalf("got code=%d stderr=%q, want exit 2 with PRIVILEGED_SHELL_BLOCKED", code, stderr.String())
		}
	})

	t.Run("Reviewer blocks PowerShell elevation on Windows Codex Bash tool with PowerShell message", func(t *testing.T) {
		reviewer := &Reviewer{
			Environment: Environment{Platform: "windows", Workspace: `C:\work`},
		}
		for _, cmd := range []string{
			`Start-Process powershell -Verb:RunAs`,
			`sudo winget install jq`,
		} {
			verdict := reviewer.Review(t.Context(), Request{
				Action: Action{
					Runtime: "codex",
					Tool:    "Bash",
					Command: cmd,
				},
			})
			if verdict.Decision != Deny || verdict.Message != PowerShellPrivilegeElevationMessage {
				t.Fatalf("cmd=%q got verdict %+v, want Deny with PowerShellPrivilegeElevationMessage", cmd, verdict)
			}
		}
	})

	t.Run("Reviewer allows Windows Git Bash heredocs and escaped quotes without PowerShell false positives", func(t *testing.T) {
		reviewer := &Reviewer{
			Environment: Environment{Platform: "windows", Workspace: `C:\work`},
			Requester:   stubAllowRequester{},
		}
		for _, cmd := range []string{
			"cat <<'EOF' > notes.md\nsudo apt install jq\nEOF",
			`git commit -m "fix: block \"$psi.Verb = 'runas'\""`,
		} {
			verdict := reviewer.Review(t.Context(), Request{
				Action: Action{
					Runtime: "claude",
					Tool:    "Bash",
					Command: cmd,
				},
			})
			if verdict.Decision != Allow {
				t.Fatalf("cmd=%q got verdict %+v, want Allow", cmd, verdict)
			}
		}
	})

	t.Run("Reviewer allows Windows Codex PowerShell here-strings with apostrophes without Bash false positives", func(t *testing.T) {
		reviewer := &Reviewer{
			Environment: Environment{Platform: "windows", Workspace: `C:\work`},
			Requester:   stubAllowRequester{},
		}
		cmd := "@'\nDon't run\nsudo winget install jq\nwe're using userspace\n'@ | teamhub message send --file -"
		verdict := reviewer.Review(t.Context(), Request{
			Action: Action{
				Runtime: "codex",
				Tool:    "Bash",
				Command: cmd,
			},
		})
		if verdict.Decision != Allow {
			t.Fatalf("cmd=%q got verdict %+v, want Allow", cmd, verdict)
		}
	})
}
