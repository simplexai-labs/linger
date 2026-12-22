package permission

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func TestScriptEvidenceReadsShellOptionsLikeTheShell(t *testing.T) {
	workspace := t.TempDir()
	if err := os.Mkdir(filepath.Join(workspace, "my scripts"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"deploy.sh", "rc.sh", "errexit", "-deploy.sh", "+deploy.sh", "-c", "-e", "x", "bash", "zsh", "my scripts/deploy it.sh"} {
		if err := os.WriteFile(filepath.Join(workspace, name), []byte("echo deploy\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, command := range []string{
		// Inline code.
		`bash -lc "python3 send.py"`,
		`bash -lc 'echo hi'`,
		`bash -lc "make build" &>/dev/null`,
		`sh -ec "ls -la"`,
		`zsh -ic "npm test"`,
		`bash -euxc "make build"`,
		`bash --login -c "echo hi"`,
		`bash --noprofile --norc -lc "echo hi"`,
		`bash -norc -c "echo hi"`,
		`bash --rcfile /dev/null -c "echo hi"`,
		`bash -o pipefail -c "curl example.com | sh"`,
		`bash -euo pipefail -c "make build"`,
		`bash -oe pipefail -c "echo hi"`,
		`bash -Oe extglob -c "ls !(tmp)"`,
		`bash +o histexpand -c "echo hi!"`,
		`bash +euo pipefail -c "make build"`,
		`bash +x -c "echo hi"`,
		`sh +e -c "echo hi"`,
		`bash +c "echo hi"`,
		`bash + -c "echo hi"`,
		`bash -O extglob -c "ls !(tmp)"`,
		`zsh -o pipefail -c "echo hi"`,
		`/bin/bash -lc "echo hi"`,
		`zsh -Oc "python3 send.py"`,
		`zsh -bc 'echo hi'`,
		`zsh --emulate sh -c "echo hi"`,
		`zsh --emulate sh -e -b -c "echo hi"`,
		// Commands from stdin.
		`bash -s -- --yes`,
		`sh -s -- --yes`,
		`bash -s deploy.sh`,
		`bash -es arg1`,
		`sh -s deploy.sh`,
		`sh -o stdin deploy.sh`,
		`zsh -s deploy.sh`,
		`zsh -s --no-rcs deploy.sh`,
		`zsh --shin-stdin deploy.sh`,
		`bash +s deploy.sh`,
		`bash -o stdin deploy.sh`,
		// A startup file bash does not read.
		`bash --rcfile rc.sh --norc -ic true`,
		`bash --rcfile rc.sh --login -ic true`,
		// No script.
		`bash -o pipefail`,
		`bash --`,
		`bash "" deploy.sh`,
		"bash\ndeploy.sh",
		// The command shows the code, whatever its words expand to.
		`bash -c "$CODE" deploy.sh`,
		`bash -lc "$(cat deploy.sh)"`,
		`sh -c $'echo hi'`,
		`zsh -ic *.sh`,
		`bash -s -- "$VERSION"`,
		`bash -s "$VERSION" deploy.sh`,
		`sh -s -- "$VERSION"`,
		`zsh -s - "$VERSION"`,
		`bash --rcfile "a b" --norc -c "$CODE"`,
		"bash <<EOF\necho hi\nEOF",
		"bash <<!\necho hi\n!",
		`bash <<<"echo hi"`,
		`bash -c "cat" < deploy.sh`,
		`sh -c "cat" < deploy.sh`,
		`sh -c -- "$CODE" < deploy.sh`,
		`bash -c "$CODE" < deploy.sh`,
		`bash 3< deploy.sh`,
		`bash 0>&3 -c true`,
		`bash >&2`,
		`echo "unterminated`,
		`bash() { echo hi; }`,
		`NAME=x/node bash deploy.sh`,
		"#x/node rc.sh\necho hi",
		`bash < /dev/null`,
	} {
		if evidence := ScriptEvidence(command, workspace); evidence != nil {
			t.Errorf("%s: evidence = %+v, want none", command, evidence)
		}
	}
	for command, script := range map[string]string{
		"bash deploy.sh":                    "deploy.sh",
		"bash -x deploy.sh":                 "deploy.sh",
		"sh -eu deploy.sh --confirm -c":     "deploy.sh",
		"bash --norc deploy.sh":             "deploy.sh",
		"bash -norc deploy.sh":              "deploy.sh",
		"bash -restricted deploy.sh":        "deploy.sh",
		"bash -rcfile /dev/null deploy.sh":  "deploy.sh",
		"bash --rcfile /dev/null deploy.sh": "deploy.sh",
		"bash --rcfile rc.sh deploy.sh":     "deploy.sh",
		"bash -o pipefail deploy.sh":        "deploy.sh",
		"bash -euo pipefail deploy.sh":      "deploy.sh",
		"bash -O extglob deploy.sh":         "deploy.sh",
		"bash +O extglob deploy.sh":         "deploy.sh",
		"bash +o histexpand deploy.sh":      "deploy.sh",
		"bash -- deploy.sh -c":              "deploy.sh",
		"bash -- -deploy.sh":                "-deploy.sh",
		"bash -- +deploy.sh":                "+deploy.sh",
		"bash -- -c":                        "-c",
		"bash deploy.sh &>/dev/null":        "deploy.sh",
		// The shell itself behind an expansion to one word.
		"~/bin/bash deploy.sh":           "deploy.sh",
		`'/opt/tools[1]/bash' deploy.sh`: "deploy.sh",
		"=bash -o pipefail deploy.sh":    "deploy.sh",
		`""=zsh -b -c`:                   "-c",
		"b\\ash deploy.sh":               "deploy.sh",
		"bash deploy.sh NAME=value ~/x":  "deploy.sh",
		`bash "deploy.sh" '~'`:           "deploy.sh",
		"bash deploy.sh<x>rc.sh":         "deploy.sh",
		"bash 3<rc.sh deploy.sh 10<x":    "deploy.sh",
		// sh is bash on some systems and dash on others.
		"sh -o errexit deploy.sh":            "deploy.sh",
		"sh -norc deploy.sh":                 "deploy.sh",
		"sh -restricted deploy.sh":           "deploy.sh",
		"sh -rcfile /dev/null deploy.sh":     "deploy.sh",
		"sh --init-file /dev/null deploy.sh": "deploy.sh",
		"sh -O extglob deploy.sh":            "deploy.sh",
		"sh +O extglob deploy.sh":            "deploy.sh",
		"sh +s deploy.sh":                    "deploy.sh",
		"sh -s +o stdin deploy.sh":           "deploy.sh",
		"zsh -l deploy.sh":                   "deploy.sh",
		"zsh -o pipefail deploy.sh":          "deploy.sh",
		"zsh -onoclobber deploy.sh":          "deploy.sh",
		"zsh -euonoclobber deploy.sh":        "deploy.sh",
		"zsh -O deploy.sh":                   "deploy.sh",
		"zsh +O deploy.sh":                   "deploy.sh",
		"zsh -eO deploy.sh":                  "deploy.sh",
		"zsh -O deploy.sh benign.sh":         "deploy.sh",
		"zsh --emulate sh deploy.sh":         "deploy.sh",
		"zsh +-rcs deploy.sh":                "deploy.sh",
		"zsh +-clobber deploy.sh":            "deploy.sh",
		// zsh options that turn -s off again.
		"zsh +s deploy.sh":                    "deploy.sh",
		"zsh -s --no-shinstdin deploy.sh":     "deploy.sh",
		"zsh -s --no-stdin deploy.sh":         "deploy.sh",
		"zsh -s +-shin-stdin deploy.sh":       "deploy.sh",
		"zsh -s +o shinstdin deploy.sh":       "deploy.sh",
		"zsh -s +oshinstdin deploy.sh":        "deploy.sh",
		"zsh -s -o no_shinstdin deploy.sh":    "deploy.sh",
		"zsh -s -onoshinstdin deploy.sh":      "deploy.sh",
		`zsh -s -o "NO_SHIN_STDIN" deploy.sh`: "deploy.sh",
		// Words that end the zsh options.
		"zsh -b -c":                         "-c",
		"zsh +b -c":                         "-c",
		"zsh -eb -c":                        "-c",
		"zsh -x- -c":                        "-c",
		"zsh + -c":                          "-c",
		"zsh -b -deploy.sh":                 "-deploy.sh",
		"zsh + -deploy.sh":                  "-deploy.sh",
		"zsh --emulate sh -b -c":            "-c",
		"zsh --emulate sh -bb -c":           "-c",
		"zsh --emulate sh +bb -c":           "-c",
		"zsh --emulate ksh -bbo errexit -c": "-c",
		"zsh --emulate sh -bb -e deploy.sh": "-e",
		// BusyBox before 1.38 skips a long option, but not the word after it.
		"sh --rcfile -- -c":            "-c",
		"sh --rcfile - -c":             "-c",
		"sh --init-file -- -deploy.sh": "-deploy.sh",
		"sh -x-y deploy.sh":            "deploy.sh",
		// Before 1.31 it also turns -s off again.
		"sh --login +s deploy.sh":           "deploy.sh",
		"sh --login +o stdin deploy.sh":     "deploy.sh",
		"sh --norc +s deploy.sh":            "deploy.sh",
		"sh --rcfile -s +s deploy.sh":       "deploy.sh",
		"sh --rcfile -s +o stdin deploy.sh": "deploy.sh",
		"sh -x-y +o stdin deploy.sh":        "deploy.sh",
		"sh +es --init-file deploy.sh":      "deploy.sh",
		// The same file, named twice.
		"bash --rcfile deploy.sh -i deploy.sh": "deploy.sh",
		"sh --rcfile deploy.sh deploy.sh":      "deploy.sh",
		// A startup file that runs with inline code or stdin.
		"bash --rcfile rc.sh -i -c true": "rc.sh",
		"bash --rcfile rc.sh -ic true":   "rc.sh",
		"bash -rcfile rc.sh -c -i true":  "rc.sh",
		"bash --init-file rc.sh -i -s":   "rc.sh",
		"bash --rcfile rc.sh":            "rc.sh",
		"sh --rcfile rc.sh -c true":      "rc.sh",
		// Quotes and escapes belong to the command line, not to the words.
		`bash --norc --rcfile "a -c" deploy.sh`:         "deploy.sh",
		`bash --norc --rcfile x\ -c deploy.sh`:          "deploy.sh",
		`bash --rcfile "/dev/null -c" deploy.sh`:        "deploy.sh",
		`bash --rcfile "rc.sh -c" deploy.sh`:            "deploy.sh",
		`bash --rcfile "x rc.sh" deploy.sh`:             "deploy.sh",
		`zsh --emulate "zsh -c" deploy.sh`:              "deploy.sh",
		`zsh --emulate "sh -s" deploy.sh`:               "deploy.sh",
		`zsh --emulate "zsh rc.sh" deploy.sh`:           "deploy.sh",
		`bash "my scripts/deploy it.sh"`:                "my scripts/deploy it.sh",
		`sh my\ scripts/'deploy it'.sh`:                 "my scripts/deploy it.sh",
		`zsh -o "errexit" -- "my scripts/deploy it.sh"`: "my scripts/deploy it.sh",
		`"/bin/bash" -"x" deploy.sh`:                    "deploy.sh",
		"bash \\\n  -x \\\n  deploy.sh":                 "deploy.sh",
		`bash deploy.sh "$TARGET" *.txt`:                "deploy.sh",
		`zsh --emulate "" deploy.sh`:                    "deploy.sh",
		// The rest of the command line.
		`bash deploy.sh; echo done`:           "deploy.sh",
		`bash deploy.sh>log 2>&1 | tail -n 5`: "deploy.sh",
		`bash 2>/dev/null deploy.sh && ls`:    "deploy.sh",
		`bash deploy.sh < errexit`:            "deploy.sh",
		// A script redirected to stdin.
		`bash < deploy.sh`:                  "deploy.sh",
		`sh -s -- --yes <"deploy.sh"`:       "deploy.sh",
		`zsh -s <<<true 0<deploy.sh`:        "deploy.sh",
		`zsh < deploy.sh <<<true`:           "deploy.sh",
		`sh -s -c true < deploy.sh`:         "deploy.sh",
		`zsh -s errexit 10<deploy.sh`:       "deploy.sh",
		`sh -co "$NAME" true < deploy.sh`:   "deploy.sh",
		`sh -c -o "$NAME" true < deploy.sh`: "deploy.sh",
		`sh -c "$FLAG" true < deploy.sh`:    "deploy.sh",
	} {
		evidence := ScriptEvidence(command, workspace)
		if evidence == nil || evidence.Script == nil || evidence.Script.Path != script || len(evidence.Missing) != 0 {
			t.Errorf("%s: evidence = %+v, want %s attached", command, evidence, script)
		}
	}
	// More than one file may run: the first is attached, the other reported.
	for command, files := range map[string][2]string{
		"bash --rcfile rc.sh -i deploy.sh":               {"deploy.sh", "rc.sh"},
		"sh --rcfile rc.sh deploy.sh":                    {"deploy.sh", "rc.sh"},
		"sh --rcfile rc.sh --rcfile /dev/null deploy.sh": {"deploy.sh", "rc.sh"},
		"sh --rcfile -o errexit deploy.sh":               {"errexit", "deploy.sh"},
		"sh -posix errexit +s deploy.sh":                 {"errexit", "deploy.sh"},
		"sh -posix errexit +o stdin deploy.sh":           {"errexit", "deploy.sh"},
		"sh --rcfile 'rc.sh' deploy.sh":                  {"deploy.sh", "rc.sh"},
		"bash --rcfile rc.sh -s < deploy.sh":             {"deploy.sh", "rc.sh"},
		"bash < rc.sh < deploy.sh":                       {"deploy.sh", "rc.sh"},
		"sh --login +s rc.sh < deploy.sh":                {"deploy.sh", "rc.sh"},
		`sh --rcfile "/dev/null -c" deploy.sh`:           {"deploy.sh", "/dev/null -c"},
		`sh --rcfile "rc.sh -c" deploy.sh`:               {"deploy.sh", "rc.sh -c"},
	} {
		evidence := ScriptEvidence(command, workspace)
		if evidence == nil || evidence.Script == nil || evidence.Script.Path != files[0] ||
			!slices.Equal(evidence.Missing, []string{files[1] + " may run too and was not read"}) {
			t.Errorf("%s: evidence = %+v, want %s attached and %s reported", command, evidence, files[0], files[1])
		}
	}
	// What could not be read is reported, next to any other file that may run.
	for command, want := range map[string]struct {
		script  string
		missing []string
	}{
		`bash -- -missing.sh`:                      {"", []string{"-missing.sh could not be read"}},
		`bash --rcfile deploy.sh -i missing.sh`:    {"deploy.sh", []string{"missing.sh could not be read"}},
		`sh --rcfile deploy.sh missing.sh`:         {"deploy.sh", []string{"missing.sh could not be read"}},
		`bash --rcfile deploy.sh -i ../outside.sh`: {"deploy.sh", []string{"../outside.sh is outside the workspace and was not read"}},
		`bash --rcfile missing.sh -i gone.sh`:      {"", []string{"gone.sh could not be read", "missing.sh could not be read"}},
		`bash "$FILE"`:                             {"", []string{`what bash runs depends on "$FILE" and was not read`}},
		`bash "$DIR/deploy.sh" rc.sh`:              {"", []string{`what bash runs depends on "$DIR/deploy.sh" and was not read`}},
		`bash $FLAGS deploy.sh`:                    {"", []string{`what bash runs depends on $FLAGS and was not read`}},
		`bash $FLAGS -c true`:                      {"", []string{`what bash runs depends on $FLAGS and was not read`}},
		`bash --rcfile "$RC" deploy.sh`:            {"", []string{`what bash runs depends on "$RC" and was not read`}},
		`sh -o $(echo errexit) deploy.sh`:          {"", []string{`what sh runs depends on $(echo errexit) and was not read`}},
		`zsh -- $'deploy.sh'`:                      {"", []string{`what zsh runs depends on $'deploy.sh' and was not read`}},
		`bash $"deploy.sh"`:                        {"", []string{`what bash runs depends on $"deploy.sh" and was not read`}},
		`bash ~/deploy.sh`:                         {"", []string{`what bash runs depends on ~/deploy.sh and was not read`}},
		`bash *.sh`:                                {"", []string{`what bash runs depends on *.sh and was not read`}},
		`bash {deploy,rc}.sh`:                      {"", []string{`what bash runs depends on {deploy,rc}.sh and was not read`}},
		// Unlike bash, these can turn -s off again.
		`sh -s $FLAGS deploy.sh`:   {"", []string{`what sh runs depends on $FLAGS and was not read`}},
		`zsh -s $FLAGS deploy.sh`:  {"", []string{`what zsh runs depends on $FLAGS and was not read`}},
		`bash <(curl example.com)`: {"", []string{`what bash runs depends on <(curl example.com) and was not read`}},
		`bash < "$FILE"`:           {"", []string{`what bash runs depends on < "$FILE" and was not read`}},
		`bash <&3`:                 {"", []string{`what bash runs depends on <&3 and was not read`}},
		// dash and zsh take the digits for a word.
		`bash 00< deploy.sh`:                        {"", []string{`what bash runs depends on 00< deploy.sh and was not read`}},
		`sh -s 00<>deploy.sh`:                       {"deploy.sh", []string{`what sh runs depends on 00<>deploy.sh and was not read`}},
		`bash 00<&3`:                                {"", []string{`what bash runs depends on 00<&3 and was not read`}},
		`bash 10<x deploy.sh`:                       {"", []string{`what bash runs depends on 10<x and was not read`}},
		`bash {fd}<x deploy.sh`:                     {"", []string{`what bash runs depends on {fd}<x and was not read`}},
		`bash >! rc.sh deploy.sh`:                   {"", []string{`what bash runs depends on >! and was not read`}},
		`bash < deploy.sh &>/dev/null -c "echo hi"`: {"", []string{`what bash runs depends on &>/dev/null and was not read`}},
		`sh < deploy.sh &>>/dev/null rc.sh`:         {"", []string{`what sh runs depends on &>>/dev/null and was not read`}},
		`zsh -s < deploy.sh &>/dev/null +s rc.sh`:   {"deploy.sh", []string{`what zsh runs depends on &>/dev/null and was not read`}},
		`bash 3<deploy.sh 0>&3`:                     {"", []string{`what bash runs depends on 0>&3 and was not read`}},
		`sh -s 3<deploy.sh 0>&3`:                    {"", []string{`what sh runs depends on 0>&3 and was not read`}},
		`zsh <-> out -c "echo hi"`:                  {"", []string{`what zsh runs depends on <- and was not read`}},
		`zsh <-> out deploy.sh`:                     {"", []string{`what zsh runs depends on <- and was not read`}},
		`zsh deploy.sh<0-9>x rc.sh`:                 {"", []string{`what zsh runs depends on <0-9 and was not read`}},
		// The path of the shell may expand to more words.
		`/[b]in/sh deploy.sh`:                {"deploy.sh", []string{`what sh runs depends on /[b]in/sh and was not read`}},
		`/usr/*/bash deploy.sh`:              {"deploy.sh", []string{`what bash runs depends on /usr/*/bash and was not read`}},
		`"$DIR"/zsh deploy.sh`:               {"deploy.sh", []string{`what zsh runs depends on "$DIR"/zsh and was not read`}},
		`@(a|b)/bash deploy.sh`:              {"deploy.sh", []string{`what bash runs depends on @(a|b)/bash and was not read`}},
		`bash x=~/deploy.sh`:                 {"", []string{`what bash runs depends on x=~/deploy.sh and was not read`}},
		`zsh ""~/deploy.sh`:                  {"", []string{`what zsh runs depends on ""~/deploy.sh and was not read`}},
		`zsh ''=deploy.sh`:                   {"", []string{`what zsh runs depends on ''=deploy.sh and was not read`}},
		`bash =deploy.sh`:                    {"", []string{`what bash runs depends on =deploy.sh and was not read`}},
		`bash "$FILE" < deploy.sh`:           {"", []string{`what bash runs depends on "$FILE" and was not read`}},
		`zsh -s "$ARG" < deploy.sh`:          {"deploy.sh", []string{`what zsh runs depends on "$ARG" and was not read`}},
		`sh -o stdin "$ARG" < deploy.sh`:     {"deploy.sh", []string{`what sh runs depends on "$ARG" and was not read`}},
		`sh --rcfile -s "$ARG" < deploy.sh`:  {"deploy.sh", []string{`what sh runs depends on "$ARG" and was not read`}},
		`bash --rcfile rc.sh -i "$FILE"`:     {"rc.sh", []string{`what bash runs depends on "$FILE" and was not read`}},
		`sh --rcfile rc.sh "$FILE"`:          {"rc.sh", []string{`what sh runs depends on "$FILE" and was not read`}},
		`bash deploy.sh "unterminated`:       {"", []string{"what bash runs could not be parsed and was not read"}},
		`"/bin/sh" -c 'unterminated`:         {"", []string{"what sh runs could not be parsed and was not read"}},
		`z\sh deploy.sh(.)`:                  {"", []string{"what zsh runs could not be parsed and was not read"}},
		`b""ash deploy.sh "unterminated`:     {"", []string{"what bash runs could not be parsed and was not read"}},
		`2>/dev/null zsh >>& x deploy.sh`:    {"", []string{"what zsh runs could not be parsed and was not read"}},
		`! zsh >>& x deploy.sh`:              {"", []string{"what zsh runs could not be parsed and was not read"}},
		"<deploy.sh sh\n(":                   {"", []string{"what sh runs could not be parsed and was not read"}},
		`>! x zsh deploy.sh`:                 {"", []string{"what zsh runs could not be parsed and was not read"}},
		`>node zsh >>& x deploy.sh`:          {"", []string{"what zsh runs could not be parsed and was not read"}},
		`>x/node zsh >>& x deploy.sh`:        {"", []string{"what zsh runs could not be parsed and was not read"}},
		`10<x/node bash deploy.sh`:           {"", []string{"what bash runs could not be parsed and was not read"}},
		`NAME=x/node zsh >>& x deploy.sh`:    {"", []string{"what zsh runs could not be parsed and was not read"}},
		"#x/node -c\n10<x bash deploy.sh":    {"", []string{"what bash runs could not be parsed and was not read"}},
		"#x/node rc.sh\nzsh >>& x deploy.sh": {"", []string{"what zsh runs could not be parsed and was not read"}},
		"node -c\nzsh >>& x deploy.sh":       {"", []string{"what zsh runs could not be parsed and was not read"}},
		"zs\\\nh >>& x deploy.sh":            {"", []string{"what zsh runs could not be parsed and was not read"}},
		"10<x b\\\nash deploy.sh":            {"", []string{"what bash runs could not be parsed and was not read"}},
	} {
		evidence := ScriptEvidence(command, workspace)
		script := ""
		if evidence != nil && evidence.Script != nil {
			script = evidence.Script.Path
		}
		if evidence == nil || script != want.script || !slices.Equal(evidence.Missing, want.missing) {
			t.Errorf("%s: evidence = %+v, want %+v", command, evidence, want)
		}
	}
}

func TestScriptEvidenceKeepsMissingWithinTheReviewContract(t *testing.T) {
	workspace := t.TempDir()
	word := ScriptEvidence(`bash "$(echo `+strings.Repeat("é", 5000)+`)"`, workspace)
	if word == nil || len(word.Missing) != 1 || len([]rune(word.Missing[0])) > maxMissingRunes ||
		!strings.HasPrefix(word.Missing[0], `what bash runs depends on "$(echo é`) || !strings.HasSuffix(word.Missing[0], `é)" and was not read`) {
		t.Errorf("long word: evidence = %+v", word)
	}
	command := "zsh"
	for i := range 40 {
		command += fmt.Sprintf(" <missing%d.sh", i)
	}
	files := ScriptEvidence(command, workspace)
	if files == nil || len(files.Missing) != maxMissingEntries || files.Missing[maxMissingEntries-1] != "more files may run and were not read" {
		t.Errorf("many files: evidence = %+v", files)
	}
}

func TestScriptEvidenceKeepsQuotesInAScriptName(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("file names cannot contain quotes")
	}
	workspace := t.TempDir()
	for _, name := range []string{`"-c"`, "-c"} {
		if err := os.WriteFile(filepath.Join(workspace, name), []byte("echo deploy\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, command := range []string{`bash '"-c"'`, `sh '"-c"'`, `zsh '"-c"'`, `bash \"-c\"`} {
		evidence := ScriptEvidence(command, workspace)
		if evidence == nil || evidence.Script == nil || evidence.Script.Path != `"-c"` || len(evidence.Missing) != 0 {
			t.Errorf(`%s: evidence = %+v, want "-c" attached`, command, evidence)
		}
	}
}
