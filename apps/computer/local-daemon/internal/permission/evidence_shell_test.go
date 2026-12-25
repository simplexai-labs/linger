package permission

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestScriptEvidenceReadsShellOptionsLikeTheShell(t *testing.T) {
	workspace := t.TempDir()
	for _, name := range []string{"deploy.sh", "rc.sh", "errexit", "-deploy.sh", "+deploy.sh", "-c", "-e"} {
		if err := os.WriteFile(filepath.Join(workspace, name), []byte("echo deploy\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, command := range []string{
		// Inline code.
		`bash -lc "python3 send.py"`,
		`bash -lc 'echo hi'`,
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
	} {
		evidence := ScriptEvidence(command, workspace)
		if evidence == nil || evidence.Script == nil || evidence.Script.Path != files[0] ||
			!slices.Equal(evidence.Missing, []string{files[1] + " may run too and was not read"}) {
			t.Errorf("%s: evidence = %+v, want %s attached and %s reported", command, evidence, files[0], files[1])
		}
	}
	evidence := ScriptEvidence("bash -- -missing.sh", workspace)
	if evidence == nil || evidence.Script != nil || !slices.Equal(evidence.Missing, []string{"-missing.sh could not be read"}) {
		t.Errorf("bash -- -missing.sh: evidence = %+v, want -missing.sh reported", evidence)
	}
}
