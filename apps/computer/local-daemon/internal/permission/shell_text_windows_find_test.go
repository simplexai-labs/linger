package permission

import (
	"bytes"
	"strings"
	"testing"
)

func TestWindowsGitBashRootFind(t *testing.T) {
	positives := []string{
		`find / -name "CHANGELOG*"`,
		`find -L / -maxdepth 6 -type d -iname "replay-review"`,
		`ls -la; find -L / -maxdepth 6 -iname "*foo*"`,
		`"C:\Program Files\Git\usr\bin\find.exe" -L / -maxdepth 6 -iname CHANGELOG*`,
		`find /proc/registry -maxdepth 2`,
		`pwd && LC_ALL=C command find.exe -H . // -print`,
		`false || exec "/usr/bin/find" -P "/proc"`,
		`echo x | find -O0 ./src /proc/ -print`,
		"pwd\nfind -O1 /",
		`env LC_ALL=C find $(pwd) /`,
		`(MODE='a b' exec find -D tree,stat -O2 -L . /)`,
		`find -O3 -D tree -P ./safe '/'`,
		`find '\' -print`,
		`find \\ -print`,
		"find \\\n  /",
		"cat <<'EOF'\nfind .\nEOF\nfind /",
		// Root-equivalent paths
		`find /.`,
		`find /./`,
		`find /..`,
		`find /../`,
		`find ///proc/registry`,
		`find /./proc/registry`,
		`find /tmp/..`,
		`find '\.' -maxdepth 1`,
		// Compound commands and prefixes
		`{ find /; }`,
		`if true; then find /; fi`,
		`for x in a; do find /; done`,
		`! find /`,
		`time find /`,
		`command -- find /`,
		`command -p find /`,
		`exec -a f -- find /`,
		`env -u FOO find /`,
		`env -i -u FOO --chdir=/tmp BAR="$BAZ" find /`,
		`env -C "$(pwd)" find /`,
		`nohup -- find /`,
		// Double-quoted command substitutions, backticks, and unquoted heredocs
		`echo "$(find /)"`,
		"echo `find /`",
		"cat <<EOF\n$(find /)\nEOF",
		// CRLF line endings
		"find /\r\n",
		"find /proc\r\n",
		"cat <<'EOF' | wc -l\r\nhello\r\nEOF\r\nfind /",
		// Windows drive roots (always blocked, even with -maxdepth)
		`find /c`,
		`find /c/`,
		`find /d`,
		`find /d/`,
		`find /c/.`,
		`find ///c/`,
		`find /C/ -maxdepth 1`,
		`find /c/tmp/.. -maxdepth 1`,
		`find C:/`,
		`find 'C:\'`,
		`find "C:\\"`,
		`find C:`,
		`find c:/`,
		`find 'c:\'`,
		`find c:/.`,
		`find C:/ -maxdepth 1`,
		// User-home roots: tilde (unbounded, -maxdepth > 2, -L/-follow, or named user)
		`find ~`,
		`find ~/`,
		`find ~/.`,
		`find ~/Downloads/..`,
		`find ~alice`,
		`find ~alice/`,
		`find -L ~`,
		`find -L ~/ -maxdepth 1`,
		`find -L ~ -maxdepth 1`,
		`find -P -L ~ -maxdepth 1`,
		`find ~ -follow -maxdepth 1`,
		`find ~ -maxdepth`,
		`find ~ -maxdepth foo`,
		`find ~ -maxdepth 3`,
		`find ~ -maxdepth 6`,
		`find ~ -maxdepth 1 -maxdepth 5`,
		`find ~ -name "*.md"`,
		`find ~ -exec find . -maxdepth 1 {} +`,
		`find ~ -exec find . -maxdepth 1 {} \;`,
		`find ~ -name -maxdepth 1`,
		// Parent traversal climbing above home (always blocked, even with -maxdepth 1)
		`find ~/..`,
		`find ~/.. -maxdepth 1`,
		`find ~/../.. -maxdepth 1`,
		`find ~/../../.. -maxdepth 1`,
		`find ~/../asus -maxdepth 1`,
		`find ~/Downloads/../.. -maxdepth 1`,
		`find "$USERPROFILE/.." -maxdepth 1`,
		`find "$USERPROFILE/../.." -maxdepth 1`,
		`find "$HOME/.." -maxdepth 1`,
		`find "$(cygpath -u "$USERPROFILE")/.." -maxdepth 1`,
		// User-home roots: $HOME, $USERPROFILE, cygpath, ${USERPROFILE//\\//}, /c/Users/$USERNAME
		`find $HOME`,
		`find ${HOME}`,
		`find "$HOME"`,
		`find "${HOME}"`,
		`find "$HOME/"`,
		`find "$HOME"/`,
		`find "$HOME/."`,
		`find $USERPROFILE`,
		`find ${USERPROFILE}`,
		`find "$USERPROFILE"`,
		`find "${USERPROFILE}"`,
		`find "$USERPROFILE/"`,
		`find "$USERPROFILE\\"`,
		`find "${USERPROFILE//\\//}"`,
		`find "${HOME//\\//}"`,
		`find "$(cygpath -u "$USERPROFILE")"`,
		`find $(cygpath -u "$USERPROFILE")`,
		`find $(cygpath -u "$HOME")/`,
		`find -L $(cygpath -u "$USERPROFILE")/ -maxdepth 2`,
		`find $(cygpath -u "$USERPROFILE")/ -maxdepth 3`,
		`find "/c/Users/$USERNAME"`,
		`find /c/Users/$USER`,
		`find "C:/Users/$USERNAME"`,
		`find "/c/Users/${USERNAME}/"`,
		`find -L "$HOME" -maxdepth 2`,
		`find -L "$USERPROFILE" -maxdepth 2`,
		`find -L ${USERPROFILE}/ -maxdepth 1`,
		// User-home roots: literal Windows Users and user profile roots
		`find /c/Users`,
		`find /c/Users/`,
		`find C:/Users`,
		`find 'C:\Users\'`,
		`find /c/Users/asus`,
		`find /c/Users/asus/`,
		`find /c/Users/asus/.`,
		`find /c/Users/asus/Downloads/..`,
		`find "C:/Users/ASUS"`,
		`find "C:/Users/ASUS/"`,
		`find 'C:\Users\asus'`,
		`find "C:\Users\asus"`,
		`find -L /c/Users/asus -maxdepth 2`,
		`find -L /c/Users -maxdepth 1`,
		`find -L "C:/Users/ASUS" -maxdepth 2`,
		// Chained cd / pushd into root, Users, or user-home root followed by relative/default find
		`cd ~ && find .`,
		`cd && find .`,
		`cd; find .`,
		`cd -- && find .`,
		`cd -P && find -name "*.pdf"`,
		`cd ~ && find -name "*.pdf"`,
		`cd ~ && find . -maxdepth 3`,
		`cd ~ && find -L . -maxdepth 1`,
		`cd /c && find . -maxdepth 2`,
		`cd / && find . -maxdepth 1`,
		`cd C:/ && find .`,
		`pushd ~ && find .`,
		`pushd /c && find . -maxdepth 1`,
		`cd "$USERPROFILE" && find .`,
		`cd "/c/Users/$USERNAME" && find .`,
		`cd "$(cygpath -u "$USERPROFILE")" && find .`,
		`cd ~ && cd .. && find . -maxdepth 1`,
		`cd ~ && cd ./Downloads && cd - && find .`,
		`cd /c || exit 1; find .`,
		`cd ~ && echo "$(find .)"`,
		`(cd ~ && find .)`,
		`if true; then cd ~; find .; fi`,
		// Descent through Users parent directory and from /
		`cd /c/Users && cd asus && find .`,
		`cd /c/Users && find -L asus`,
		`cd C:/Users && find "$USERNAME"`,
		`cd /c/Users && cd .. && find . -maxdepth 1`,
		`cd /c && cd Users && cd asus && find .`,
		`cd / && find c/Users/asus`,
		`cd / && cd c/Users && find asus`,
		// Static and dynamic env --chdir / -C
		`env -C ~ find .`,
		`env --chdir=/c find . -maxdepth 1`,
		`env --chdir="$USERPROFILE" find .`,
		`env --chdir="$HOME" find -L .`,
		`env --chdir="/c/Users/$USERNAME" find .`,
		`env --chdir="$(cygpath -u "$USERPROFILE")" find .`,
		`env -C"$USERPROFILE" find .`,
		`env -iC"$USERPROFILE" find .`,
		// Wrappers combined with drive/home roots
		`command find ~`,
		`env FOO=1 find /c/`,
		`nohup find -L "$USERPROFILE"`,
		`echo "$(find ~)"`,
	}
	for _, command := range positives {
		if got := WindowsGitBashCommandProblem(command); got != WindowsGitBashRootFindMessage {
			t.Errorf("WindowsGitBashCommandProblem(%q) = %q, want WindowsGitBashRootFindMessage", command, got)
		}
	}

	negatives := []string{
		// Command-substitution and parameter-expansion suffixes
		`find $(pwd)/ -maxdepth 2`,
		`find $(git rev-parse --show-toplevel)/ -name "*.ts"`,
		`find $(cygpath -u "$USERPROFILE")/ -maxdepth 2`,
		`find $(pwd)/proc/foo -type f`,
		`find "$PWD"/ -maxdepth 2`,
		`find "${ROOT}/proc" -type f`,
		`find "$(pwd)/" -maxdepth 2`,
		// Explicit subdirectories under drives and user homes
		`find . -maxdepth 3 -name "*.ts"`,
		`find . -maxdepth 3 -name "*.py"`,
		`find -L . -maxdepth 3 -iname "*replay*"`,
		`find ./playground/task -type f`,
		`find ./playground/task_123 -maxdepth 2`,
		`find -L ./playground/task_123 -maxdepth 2`,
		`find /c/Users/ASUS/project -maxdepth 2`,
		`find /c/Users/asus/Downloads -maxdepth 2`,
		`find /c/Users/asus/Downloads -type f`,
		`find -L /c/Users/asus/Downloads -maxdepth 2`,
		`find C:/workspace/project -maxdepth 2`,
		`find /c/tmp/logs -type f`,
		`find ~/Downloads -maxdepth 2`,
		`find ~/Desktop -type f`,
		`find -L ~/Downloads -maxdepth 2`,
		`find "$HOME/Downloads" -maxdepth 2`,
		`find "$USERPROFILE/Downloads" -maxdepth 2`,
		`find "$USERPROFILE/Documents" -type f`,
		`find -L "$USERPROFILE/Downloads" -maxdepth 2`,
		`find "$HOME/$SUBDIR" -type f`,
		`find "/c/Users/$USERNAME/Downloads" -type f`,
		`find "$(cygpath -u "$USERPROFILE")/Downloads" -type f`,
		`find "${USERPROFILE//\\//}/Downloads" -type f`,
		`find ~alice/Downloads -type f`,
		`find "C:/Users/asus/Desktop/meetings" -type f`,
		// Shallow non-symlink user-home finds (-maxdepth <= 2)
		`find ~ -maxdepth 1`,
		`find ~/ -maxdepth 2 -type d`,
		`find ~alice -maxdepth 2`,
		`find "$HOME" -maxdepth 1`,
		`find "$USERPROFILE" -maxdepth 2`,
		`find "${USERPROFILE//\\//}" -maxdepth 2`,
		`find "/c/Users/$USERNAME" -maxdepth 2`,
		`find /c/Users/asus -maxdepth 1`,
		`find /c/Users -maxdepth 1`,
		`find -L -P ~ -maxdepth 1`,
		`find ~ -maxdepth 5 -maxdepth 2`,
		`find ~ -maxdepth 1 -name -follow`,
		// Chained cd / env into safe subdirectories or scoped subshells
		`cd ~ && cd ./Downloads && find .`,
		`cd ~ && find ./Downloads -type f`,
		`cd ~ && find . -maxdepth 2`,
		`cd ~; cd ./Downloads || exit 1; find .`,
		`cd ~/Downloads && find .`,
		`cd ./playground/task && find . -maxdepth 3`,
		`cd /c/Users && cd asus/Downloads && find .`,
		`cd /c/Users && find asus -maxdepth 2`,
		`env --chdir="$USERPROFILE/Downloads" find .`,
		`env -u"$USERPROFILE" find .`,
		`env -uC"$USERPROFILE" find .`,
		`(cd ~); find .`,
		`if false; then cd ~; fi; find .`,
		`cd ~ | find .`,
		`cd /c || find .`,
		// Windows System32 / SysWOW64 text-filter find.exe calls
		`"C:\Windows\System32\find.exe" /i "error" app.log`,
		`/c/Windows/System32/find.exe /c "ESTABLISHED"`,
		`C:/Windows/SysWOW64/find.exe /c "foo" bar.txt`,
		// Literal quoted tilde / non-expanding dollar and unrelated commands
		`find ~+ -type f`,
		`find '~' -type f`,
		`find "~" -type f`,
		`find '$HOME' -type f`,
		`echo "find ~"`,
		`echo "find / -name foo"`,
		`grep "find /" file.txt`,
		`python -c "x.find('/')"`,
		`find -name foo`,
		`printf "%s" "x; find /"`,
		"echo 'a\nfind /\nb'",
		`echo $(pwd) find /`,
		`command -v find /`,
		`command -V find /`,
		`find //server/share -type f`,
		`find -D tree /process -path /proc/registry`,
		`find . ! -path /proc`,
		`find . \( -path / \)`,
		`find . , -path /`,
		`find . -path /c -o -path ~`,
		`find . 2>/proc/registry # ; find /`,
		"cat <<-'EOF'\n\tfind /\n\tEOF\nfind .",
		"cat <<'EOF'\r\nfind /\r\nEOF\r\nfind .",
		`find / "unterminated`,
		"",
	}
	for _, command := range negatives {
		if got := WindowsGitBashCommandProblem(command); got != "" {
			t.Errorf("WindowsGitBashCommandProblem(%q) = %q, want empty", command, got)
		}
	}
}

func TestShellTextHookWindowsGitBashRootFind(t *testing.T) {
	var stderr bytes.Buffer

	for _, blocked := range []string{
		`{"tool_name":"bash","tool_input":{"command":"find -L / -iname CHANGELOG*"}}`,
		`{"tool_name":"Bash","tool_input":{"command":"env -u FOO find /."}}`,
		`{"tool_input":{"command":"echo \"$(find ///proc/registry)\""}}`,
		"{\"tool_name\":\"bash\",\"tool_input\":{\"command\":\"find /\\r\\n\"}}",
		`{"tool_name":"bash","tool_input":{"command":"find /c"}}`,
		`{"tool_name":"bash","tool_input":{"command":"find C:"}}`,
		`{"tool_name":"bash","tool_input":{"command":"find ~"}}`,
		`{"tool_name":"bash","tool_input":{"command":"cd && find ."}}`,
		`{"tool_name":"bash","tool_input":{"command":"cd /c/Users && cd asus && find ."}}`,
		`{"tool_name":"bash","tool_input":{"command":"env --chdir=\"$USERPROFILE\" find ."}}`,
		`{"tool_name":"bash","tool_input":{"command":"find -L \"$USERPROFILE\" -maxdepth 2"}}`,
		`{"tool_name":"bash","tool_input":{"command":"find /c/Users/asus"}}`,
	} {
		stderr.Reset()
		if code := shellTextHookForOS("windows", strings.NewReader(blocked), &stderr); code != 2 {
			t.Errorf("windows shellTextHookForOS(%q) = %d, want 2", blocked, code)
		}
		if strings.TrimSpace(stderr.String()) != WindowsGitBashRootFindMessage {
			t.Errorf("windows shellTextHookForOS(%q) stderr = %q, want %q", blocked, stderr.String(), WindowsGitBashRootFindMessage)
		}
	}

	// Valid workspace searches, bounded home finds, non-bash tools, and non-Windows hosts pass.
	for _, tc := range []struct {
		goos, input string
	}{
		{"windows", `{"tool_name":"bash","tool_input":{"command":"find $(pwd)/ -maxdepth 2"}}`},
		{"windows", `{"tool_name":"bash","tool_input":{"command":"find . -maxdepth 3 -name \"*.ts\""}}`},
		{"windows", `{"tool_name":"bash","tool_input":{"command":"find ~ -maxdepth 1"}}`},
		{"windows", `{"tool_name":"bash","tool_input":{"command":"find /c/Users/asus/Downloads -maxdepth 2"}}`},
		{"windows", `{"tool_name":"apply_patch","tool_input":{"command":"find /"}}`},
		{"windows", `{"tool_name":"powershell","tool_input":{"command":"find /"}}`},
		{"linux", `{"tool_name":"bash","tool_input":{"command":"find / -name foo"}}`},
		{"darwin", `{"tool_name":"bash","tool_input":{"command":"find / -name foo"}}`},
	} {
		stderr.Reset()
		if code := shellTextHookForOS(tc.goos, strings.NewReader(tc.input), &stderr); code != 0 || stderr.Len() != 0 {
			t.Errorf("shellTextHookForOS(%q, %q) = %d with %q, want 0 and no output", tc.goos, tc.input, code, stderr.String())
		}
	}
}

func TestWindowsGitBashCommandProblem(t *testing.T) {
	wideTraversal := []string{
		`grep -R foo ~`,
		`grep -r foo /`,
		`grep -r foo /*`,
		`grep -rni foo /c/*`,
		`grep -rn -e foo ~`,
		`grep -r --color foo ~`,
		`grep -r --colour foo /`,
		`grep -r -e"$PAT" ~`,
		`grep -rC2 foo ~`,
		`grep -rA3 foo /`,
		`grep -rm5 foo ~`,
		`grep -re"foo" ~`,
		`grep --directories="recurse" foo ~`,
		`egrep -r foo C:/`,
		`fgrep -R foo C:\*`,
		`cd ~ && grep -r foo`,
		`grep --recursive --include="*.ts" foo ~`,
		`rg -L foo C:/`,
		`rg -L --max-depth 1 foo ~`,
		`rg -L -d 1 foo ~`,
		`rg --follow --max-depth 1 foo /`,
		`rg foo /`,
		`rg foo ~`,
		`rg --max-depth 2 foo /`,
		`rg -d 2 foo C:/`,
		`rg --max-depth 3 foo ~`,
		`rg -d 3 foo ~`,
		`rg --max-depth "$D" foo ~`,
		`rg -d 2 --max-depth="$D" foo ~`,
		`rg --files ~`,
		`rg -g "*.ts" foo ~`,
		`rg -g"$G" foo ~`,
		`cd / && rg foo`,
		`du -sh /*`,
		`du -sh /`,
		`du -d 1 ~`,
		`du --max-depth=1 ~`,
		`du --time /`,
		`du --time ~`,
		`du C:/`,
		`cd / && du -sh .`,
		`cd / && du -d"$N"`,
		`ls -R /`,
		`ls -Rl /`,
		`ls -Rla ~`,
		`ls -laR ~`,
		`ls -R1 /`,
		`ls -1R ~`,
		`ls -la1R /`,
		`ls -R --color /`,
		`ls -R --hyperlink ~`,
		`ls --recursive C:/Users`,
		`cd ~ && ls -R`,
		`tree /`,
		`tree ~`,
		`tree C:/`,
		`cd / && tree`,
	}
	for _, cmd := range wideTraversal {
		if got := WindowsGitBashCommandProblem(cmd); got != WindowsGitBashWideTraversalMessage {
			t.Errorf("WindowsGitBashCommandProblem(%q) = %q, want WindowsGitBashWideTraversalMessage", cmd, got)
		}
	}

	literalNul := []string{
		`echo hi > NUL`,
		`echo hi >| NUL`,
		`echo hi > C:NUL`,
		`echo hi > ./nul/`,
		`echo hi 2> nul`,
		`echo hi 2> ./nul`,
		`echo hi &> ./NUL`,
		`echo hi >> foo/NUL`,
		`echo hi > \\.\NUL`,
		`echo hi > '\\.\NUL'`,
		`echo hi > "NUL"`,
	}
	for _, cmd := range literalNul {
		if got := WindowsGitBashCommandProblem(cmd); got != WindowsGitBashLiteralNulMessage {
			t.Errorf("WindowsGitBashCommandProblem(%q) = %q, want WindowsGitBashLiteralNulMessage", cmd, got)
		}
	}

	// Deterministic priority: find > wide traversal > literal NUL.
	if got := WindowsGitBashCommandProblem(`echo hi > NUL && find /`); got != WindowsGitBashRootFindMessage {
		t.Errorf("priority find > nul = %q", got)
	}
	if got := WindowsGitBashCommandProblem(`echo hi > NUL && du -sh /*`); got != WindowsGitBashWideTraversalMessage {
		t.Errorf("priority wide > nul = %q", got)
	}

	allowed := []string{
		`grep -r foo ./playground/room1`,
		`grep -r foo ~/Downloads`,
		`grep -r --color "/" ./playground/room1`,
		`grep -r --include="$EXT" "/" ./playground/room1`,
		`grep foo /etc/hosts`,
		`grep -e / file.txt`,
		`rg --max-depth 2 foo ~`,
		`rg -d 2 foo ~`,
		`rg -d2 foo ~`,
		`rg -id2 foo ~`,
		`rg -d 1 foo C:/`,
		`rg -d 2 "C:/" ./playground/room1`,
		`rg --glob="$G" "C:/" ./playground/room1`,
		`rg --max-depth=1 foo /`,
		`rg foo .`,
		`rg foo ./playground/room1`,
		`rg foo ~/Downloads`,
		`du -sh .`,
		`du -sh ./playground/room1`,
		`du -sh ~/Downloads`,
		`ls /`,
		`ls -la ~`,
		`ls -r ~`,
		`ls -R ./playground/room1`,
		`tree .`,
		`tree ./sub`,
		`tree /f`,
		`echo NUL`,
		`grep NUL file.txt`,
		`echo hi > /dev/null`,
		`echo hi 2>/dev/null`,
		`echo hi > null.txt`,
	}
	for _, cmd := range allowed {
		if got := WindowsGitBashCommandProblem(cmd); got != "" {
			t.Errorf("WindowsGitBashCommandProblem(%q) = %q, want empty", cmd, got)
		}
	}
}
