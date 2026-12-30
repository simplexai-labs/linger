package permission

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPowerShellTextProblemBlocksPS51QuotesAndHeredocs(t *testing.T) {
	for _, command := range []string{
		`teamhub message ask-user --title "Pick" --questions '[{"question":"Where?","options":["A","B"]}]'`,
		`teamhub.exe message send --content 'He said "hi"'`,
		"& 'C:\\Users\\alice\\cli\\teamhub.cmd' message send --content \"He said `\"hi`\"\"",
		`& "C:\Program Files\Linger\teamhub.exe" message ask-user --title "Pick" --questions '[{"question":"A"}]'`,
		`teamhub message send --content "He said \"hi\""`,
		`teamhub message send --content "He said \"hi there\""`,
		`teamhub docs update doc_1 --command str_replace --pattern "He said \"hi there\"" --content "Done"`,
		`teamhub message ask-user --title "Pick" --questions "[{\"question\":\"hi\"}]"`,
		`teamhub message ask-user --title "Pick" --questions="{\"a\":1}"`,
		`teamhub message ask-user --title "Pick" --questions [{"question":"Where?","options":["A","B"]}]`,
		`teamhub message send --message {"segments":[{"type":"text","content":"hi"}]}`,
		`try { teamhub message ask-user --questions '[{"question":"A"}]' } catch { echo err }`,
		"teamhub message send --content `\"hello`\"",
		`teamhub message send --content "He said ""hi"""`,
		`(teamhub message ask-user --title "Pick" --questions '[{"question":"Where?"}]')`,
		"teamhub message ask-user `\n  --title \"Pick\" `\n  --questions '[{\"question\":\"Where?\"}]'",
	} {
		got := PowerShellTextProblem(command, true)
		if got != PowerShell51QuotesMessage {
			t.Errorf("PowerShellTextProblem(%q, true) = %q, want PowerShell51QuotesMessage", command, got)
		}
		if !strings.Contains(got, "$q") || !strings.Contains(got, "@args") {
			t.Errorf("PowerShell51QuotesMessage should warn about PowerShell variable assignment: %q", got)
		}
	}

	// POSIX heredocs are invalid on both PowerShell 5.1 and PowerShell 7.
	for _, command := range []string{
		"teamhub message send --file - <<'EOF'\nHello\nEOF",
		"teamhub message send --file - <<\"EOF\"\nHello\nEOF",
		"teamhub message send --file - <<EOF\nHello\nEOF",
		"cat <<-EOF | teamhub message send --file -\nHello\nEOF",
	} {
		for _, ps51 := range []bool{false, true} {
			if got := PowerShellTextProblem(command, ps51); got != PowerShellHeredocMessage {
				t.Errorf("PowerShellTextProblem(%q, %v) = %q, want PowerShellHeredocMessage", command, ps51, got)
			}
		}
	}
}

func TestPowerShellTextProblemAllowsSafeCommandsAndPS7(t *testing.T) {
	for _, command := range []string{
		`teamhub message ask-user --title "Friday team outing" --questions-file ./q.json`,
		`teamhub message ask-user --title="Friday outing" --questions-file ./q.json`,
		`teamhub docs create --title "Path: C:\"`,
		`teamhub message send --file "C:\work\" --content "hi"`,
		`teamhub message send --file ("C:\a\"+"b.md")`,
		`teamhub message send --content "Date: $(Get-Date -Format "yyyy-MM-dd")"`,
		`teamhub apps execute --connectionId c1 --toolSlug s1 --toolVersion v1 --arguments "{}"`,
		`teamhub apps execute --connectionId c1 --toolSlug s1 --toolVersion v1 --arguments {}`,
		`if ($ok) { teamhub message send --content "hi" }`,
		"(@'\nIt's fine\n'@) | teamhub message send --file -",
		`$body = "teamhub" + ' says "hello"'`,
		`$body="teamhub" + ' says "hello"'`,
		`$x = 'teamhub' -replace 'a', '"b"'`,
		`teamhub message send --content "Done."`,
		`teamhub message send --content ""`,
		`teamhub message send --content 'It''s fine'`,
		"@'\n[{\"question\":\"Where?\",\"options\":[\"Hotpot\",\"BBQ\"]}]\n'@ | teamhub message ask-user --title \"Pick\" --questions-file -",
		"@\"\n{\"a\":\"b\"}\n\"@ | teamhub message send --message-file -",
		"@'\nIn bash, use <<'EOF' for heredocs.\n'@ | teamhub message send --file -",
		`teamhub message send --content "In bash use <<'EOF'"`,
		`teamhub docs update doc_1 --command str_replace --pattern-file ./p.txt --file ./body.md`,
		`node -e 'console.log("ok")'; teamhub message send --content "Done."`,
		`Write-Output 'He said "hi"' | teamhub message send --file -`,
		`node -e 'console.log("hi")'`,
		"@'\nteamhub message send --content '\"hi\"'\n'@ | Set-Content a.txt",
		"$items = \"a\",@'\n{\"k\":\"v\"}\n'@\n$items | teamhub message send --file -",
	} {
		if got := PowerShellTextProblem(command, true); got != "" {
			t.Errorf("PowerShellTextProblem(%q, true) = %q, want empty", command, got)
		}
	}

	// PowerShell 7 preserves embedded double quotes in native arguments.
	if got := PowerShellTextProblem(`teamhub message ask-user --title "Pick" --questions '[{"question":"Where?"}]'`, false); got != "" {
		t.Errorf("PowerShellTextProblem(..., false) = %q, want empty", got)
	}
}

func TestPowerShellTextProblemBlocksCorruptedDollarsOnAllVersions(t *testing.T) {
	for _, command := range []string{
		`teamhub message send --content "ARR is $6.4M"`,
		`teamhub message send --content "200 seats @ \$540"`,
		`teamhub message send --content "\$28,080"`,
		`teamhub message send --content "Total \$ARR"`,
		`teamhub message send --content "Computed \$(Get-Date)"`,
		`teamhub message send --content $180`,
		`Write-Output "Quote: $180" | teamhub message send --file -`,
		"@\"\nARR is $6.4M\n\"@ | teamhub message send --file -",
		"@\"\nARR is $6.4M\n\"@ |\nteamhub message send --file -",
		"Write-Output \"Quote: $180\" |&\n# comment\nteamhub message send --file -",
		"@\"\nPrice is \\$28,080\n\"@ | teamhub message send --file -",
	} {
		for _, ps51 := range []bool{false, true} {
			if got := PowerShellTextProblem(command, ps51); got != PowerShellDollarMessage {
				t.Errorf("PowerShellTextProblem(%q, %v) = %q, want PowerShellDollarMessage", command, ps51, got)
			}
		}
	}

	// Single quotes, backtick-escaped $, single-quoted here-strings, named
	// variables, drive paths, and separate statements remain allowed.
	for _, command := range []string{
		`teamhub message send --content 'ARR is $6.4M and \$28,080'`,
		"teamhub message send --content \"Price is `$180\"",
		"@'\nARR is $6.4M and \\$28,080\n'@ | teamhub message send --file -",
		`teamhub message send --content "Total: $total"`,
		`teamhub message send --content "Date: $(Get-Date -Format 'yyyy-MM-dd')"`,
		`teamhub docs create --title "Path: C:\$Recycle.Bin"`,
		`Write-Output "$180"; teamhub message send --content "Done."`,
		`node -e 'console.log("$180")'`,
	} {
		for _, ps51 := range []bool{false, true} {
			if got := PowerShellTextProblem(command, ps51); got != "" {
				t.Errorf("PowerShellTextProblem(%q, %v) = %q, want empty", command, ps51, got)
			}
		}
	}
}

func TestWindowsPowerShellCommandProblemWideTraversal(t *testing.T) {
	blocked := []string{
		`gci -r ~`,
		`Get-ChildItem -Recurse ~`,
		`Get-ChildItem -rec ~`,
		`Get-ChildItem -Recurse -FollowSymlink ~`,
		`Get-ChildItem -Recurse -FollowSymlinks C:\ -Depth 1`,
		`Get-ChildItem -Recurse -FollowSymlink ~ -Depth 1`,
		`Microsoft.PowerShell.Management\Get-ChildItem -Recurse ~`,
		`& gci -r $HOME`,
		`gci -r $env:USERPROFILE`,
		`gci -r ${env:USERPROFILE}`,
		`gci -r C:\Users\$env:USERNAME`,
		`gci -r C:\Users`,
		`gci -r C:\`,
		`gci -r C:/`,
		`gci -r C:`,
		`gci -r \`,
		`gci -r /`,
		`gci -r C:\*`,
		`gci -r ~\..`,
		`gci -r $HOME\..`,
		`gci -r ~ -Depth 3`,
		`gci -r C:\ -Depth 2`,
		`gci ~ -Depth 4`,
		`dir -r C:\`,
		`ls -Recurse ~`,
		`dir /s C:\`,
		`dir /s/b C:\`,
		`dir /b/s C:\`,
		`dir /4/s C:\`,
		`dir C:\ /s /b`,
		`cmd /c dir /s C:\`,
		`cmd /c dir /4/s C:\`,
		`cmd /c "dir /s/b C:\"`,
		`(cmd /c "dir /s C:\")`,
		`cmd /c dir /s "C:\Users\John Doe"`,
		`cmd.exe /c "dir /s C:\"`,
		`cmd /c "cd /d C:\ && dir /s"`,
		`(gci -r ~)`,
		`$(gci -r ~)`,
		`echo $(gci -r ~)`,
		`gci ($HOME) -r`,
		`gci -r ($env:USERPROFILE)`,
		`gci -r ('./safe', '~')`,
		`gci -r './safe','~'`,
		`(cd ~); gci -r`,
		`cd ($HOME); gci -r`,
		`gci -r -Path:($HOME)`,
		`gci -r @('~')`,
		`gci -r -Path:@('~')`,
		`gci -r -Path './safe', '~'`,
		`gci -r './safe', '~'`,
		`gci -r ./safe , ~`,
		`gci -r -Path: C:\`,
		`Get-ChildItem -Recurse -Exclude '*.tmp', '*.bak' ~`,
		`gci -r \Users`,
		`gci -r \Users\Alice`,
		`gci -r \Users\$env:USERNAME`,
		`cd ~; gci -r`,
		`Set-Location $env:USERPROFILE; gci -Recurse`,
		`Push-Location C:\; dir -r`,
		`Select-String foo C:\*`,
		`Select-String -Pattern foo -Path ~\*`,
		`Get-Content app.log | Select-String -Path C:\* "foo"`,
		`sls foo ~\*`,
		`cd ~; Select-String foo *`,
		`cd C:\; sls -Pattern foo -Path .`,
		`& 'gci' -r ~`,
		`. 'cd' ~; gci -r`,
		`if ($ok) {gci ~ -r}`,
	}
	for _, command := range blocked {
		for _, ps51 := range []bool{false, true} {
			if got := WindowsPowerShellCommandProblem(command, ps51); got != WindowsPowerShellRootTraversalMessage {
				t.Errorf("WindowsPowerShellCommandProblem(%q, %v) = %q, want WindowsPowerShellRootTraversalMessage", command, ps51, got)
			}
		}
	}

	allowed := []string{
		`Get-ChildItem -LiteralPath './playground/room1/' -Recurse`,
		`gci ~/Downloads -r`,
		`gci $env:USERPROFILE\Desktop -Recurse`,
		`gci ~ -Depth 1`,
		`gci ~ -Depth: 1 -Recurse`,
		`gci ~ -Depth 2 -Recurse`,
		`gci C:\ -Depth 1 -Recurse`,
		`gci C:\Users -Depth 1 -Recurse`,
		`gci ~`,
		`Get-ChildItem ~`,
		`dir C:\`,
		`ls ~`,
		`Select-String -Path './playground/room1/*.log' -Pattern error`,
		`Select-String -Path '~/Downloads/*.txt' -Pattern ok`,
		`Select-String -ErrorAction SilentlyContinue "C:\*" ./playground/room1/a.log`,
		`cd ~; Get-Content ~/Downloads/app.log | Select-String error`,
		`Get-Content app.log | Select-String "foo", "C:\"`,
		`pushd ~; popd; gci -r`,
		`cmd /c "dir /s .\playground\room1"`,
		`cmd /c dir /s "C:\Users\John Doe\Downloads"`,
		`gci -r \Users\Alice\Downloads`,
		`gci -r \\server\share\Users`,
		`gci -ReadOnly ~`,
		`(gci -r ./src)`,
		`gci -r ('./a', './b')`,
		`gci -r ($HOME + '\Downloads')`,
		`gci -r (Join-Path $HOME 'Downloads')`,
		`cd ~; gci -r -Path (Join-Path $HOME 'Downloads')`,
		`cd ~; gci -r (Join-Path $HOME 'Downloads')`,
		`cd ~; Select-String -Recurse -Path (Join-Path $HOME 'Downloads') foo`,
		`$cmds = 'cd', '~'; gci -r`,
		`gci -r -Path:($HOME) -Depth 1`,
		`Write-Output "gci -r ~"`,
		`# gci -r ~`,
		`<# gci -r ~ #> echo ok`,
	}
	for _, command := range allowed {
		for _, ps51 := range []bool{false, true} {
			if got := WindowsPowerShellCommandProblem(command, ps51); got != "" {
				t.Errorf("WindowsPowerShellCommandProblem(%q, %v) = %q, want empty", command, ps51, got)
			}
		}
	}
}

func TestWindowsPowerShellCommandProblemDevNullAndPS51Pitfalls(t *testing.T) {
	devNullBlocked := []string{
		`echo hi >/dev/null`,
		`echo hi > /dev/null`,
		`echo hi 2>/dev/null`,
		`echo hi 2> /dev/null`,
		`echo hi 1>/dev/null`,
		`echo hi *>/dev/null`,
		`echo hi &>/dev/null`,
		`echo hi >> /dev/null`,
		`echo hi 2> '/dev/null'`,
	}
	for _, command := range devNullBlocked {
		for _, ps51 := range []bool{false, true} {
			if got := WindowsPowerShellCommandProblem(command, ps51); got != WindowsPowerShellDevNullMessage {
				t.Errorf("WindowsPowerShellCommandProblem(%q, %v) = %q, want WindowsPowerShellDevNullMessage", command, ps51, got)
			}
		}
	}

	// Quoted /dev/null, comments, here-strings, and PowerShell $null are allowed.
	for _, command := range []string{
		`echo "/dev/null"`,
		`echo '/dev/null'`,
		`bash -c "cmd 2>/dev/null"`,
		`# echo hi 2>/dev/null`,
		`<# echo hi 2>/dev/null #> echo ok`,
		"@'\ncmd 2>/dev/null\n'@ | Set-Content f.txt",
		`echo hi 2>$null`,
		`echo hi >$null`,
		`echo hi | Out-Null`,
		`echo hi 2>&1`,
	} {
		for _, ps51 := range []bool{false, true} {
			if got := WindowsPowerShellCommandProblem(command, ps51); got != "" {
				t.Errorf("WindowsPowerShellCommandProblem(%q, %v) = %q, want empty", command, ps51, got)
			}
		}
	}

	// PS 5.1 && / || operators are blocked on PS 5.1 and allowed on PS 7.
	for _, command := range []string{
		`echo a && echo b`,
		`echo a || echo b`,
		`Write-Output a && Write-Output b`,
		`echo ok <# comment #> && echo next`,
	} {
		if got := WindowsPowerShellCommandProblem(command, true); got != WindowsPowerShell51ChainMessage {
			t.Errorf("WindowsPowerShellCommandProblem(%q, true) = %q, want WindowsPowerShell51ChainMessage", command, got)
		}
		if got := WindowsPowerShellCommandProblem(command, false); got != "" {
			t.Errorf("WindowsPowerShellCommandProblem(%q, false) = %q, want empty", command, got)
		}
	}

	// Quoted && / || and cmd /c strings are allowed even on PS 5.1.
	for _, command := range []string{
		`cmd /c "a && b"`,
		`Write-Output 'a || b'`,
		`# echo a && echo b`,
		`<# echo a && echo b #> echo ok`,
		"@'\na && b\n'@ | Set-Content f.txt",
		`echo a; echo b`,
	} {
		if got := WindowsPowerShellCommandProblem(command, true); got != "" {
			t.Errorf("WindowsPowerShellCommandProblem(%q, true) = %q, want empty", command, got)
		}
	}

	// PS 5.1 bare curl with POSIX flags is blocked on PS 5.1 and allowed on PS 7.
	for _, command := range []string{
		`curl -fsSL https://example.com`,
		`curl -sS https://example.com`,
		`curl -sL https://example.com`,
		`curl -skL https://example.com`,
		`curl -X POST -H "Content-Type: application/json" -d '{}' https://example.com`,
		`curl --silent --location https://example.com`,
		`curl --data-raw '{}' --header "X-Test: 1" https://example.com`,
		`curl -o out.txt https://example.com`,
		`curl -O https://example.com/file.zip`,
		`curl -i https://example.com`,
		`curl -I https://example.com`,
		`(curl -fsSL https://example.com)`,
		`echo $(curl -i https://example.com)`,
	} {
		if got := WindowsPowerShellCommandProblem(command, true); got != WindowsPowerShell51CurlMessage {
			t.Errorf("WindowsPowerShellCommandProblem(%q, true) = %q, want WindowsPowerShell51CurlMessage", command, got)
		}
		if got := WindowsPowerShellCommandProblem(command, false); got != "" {
			t.Errorf("WindowsPowerShellCommandProblem(%q, false) = %q, want empty", command, got)
		}
	}

	// curl.exe, quoted string data (not invoked via &/.), and native
	// Invoke-WebRequest flags (including -ia/-iv/-ob/-ov aliases) are allowed on PS 5.1.
	for _, command := range []string{
		`curl.exe -fsSL https://example.com`,
		`& 'C:\Windows\System32\curl.exe' -fsSL https://example.com`,
		`$s = 'curl' -f $x`,
		`curl -Uri https://example.com -OutFile out.txt`,
		`curl -Uri https://example.com -IA SilentlyContinue`,
		`curl -Uri https://example.com -ia SilentlyContinue`,
		`curl -Uri https://example.com -iv info`,
		`curl -Uri https://example.com -Ob 1`,
		`curl -Uri https://example.com -ob 1`,
		`curl -Uri https://example.com -Ov out`,
		`curl -Uri https://example.com -ov out`,
		`curl -Uri https://example.com -OV out`,
		`Invoke-WebRequest -Uri https://example.com -OutFile out.txt`,
	} {
		if got := WindowsPowerShellCommandProblem(command, true); got != "" {
			t.Errorf("WindowsPowerShellCommandProblem(%q, true) = %q, want empty", command, got)
		}
	}
}

func TestIsWindowsPowerShell51Detection(t *testing.T) {
	emptyDir := t.TempDir()
	pwshDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(pwshDir, "pwsh.exe"), []byte("stub"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !IsWindowsPowerShell51Map(map[string]string{"PATH": emptyDir}) {
		t.Error("expected PS 5.1 when pwsh.exe is absent")
	}
	if IsWindowsPowerShell51Map(map[string]string{"Path": pwshDir}) {
		t.Error("expected PS 7 when pwsh.exe is present on Path")
	}
	// Deterministic precedence when both PATH and Path keys exist in a map.
	if IsWindowsPowerShell51Map(map[string]string{"PATH": pwshDir, "Path": emptyDir}) {
		t.Error("expected exact PATH key to take deterministic precedence over Path")
	}
	// Last case-insensitive PATH entry wins in environ slices.
	if !IsWindowsPowerShell51Env([]string{"PATH=" + pwshDir, "Path=" + emptyDir}) {
		t.Error("expected last PATH entry (emptyDir) to win")
	}
	if IsWindowsPowerShell51Env([]string{"PATH=" + emptyDir, "Path=" + pwshDir}) {
		t.Error("expected last PATH entry (pwshDir) to win")
	}
	if !IsWindowsPowerShell51Env([]string{"PATH=" + emptyDir}) {
		t.Error("expected PS 5.1 env when pwsh.exe is absent")
	}
	if IsWindowsPowerShell51Env([]string{"Path=" + emptyDir + string(os.PathListSeparator) + pwshDir}) {
		t.Error("expected PS 7 env when pwsh.exe is present")
	}
	// An override map without a PATH key falls back to process environment,
	// whereas an explicit empty PATH does not fall back.
	t.Setenv("PATH", pwshDir)
	if IsWindowsPowerShell51Map(map[string]string{"GEMINI_API_KEY": "test"}) {
		t.Error("expected map without PATH key to fall back to process PATH containing pwsh.exe")
	}
	if !IsWindowsPowerShell51Map(map[string]string{"PATH": ""}) {
		t.Error("expected explicit empty PATH to stay PS 5.1 without falling back")
	}
}
