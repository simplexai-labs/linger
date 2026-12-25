package permission

import (
	"path/filepath"
	"slices"
	"strings"
)

// bashLongOptions are the options bash accepts with one dash or two, ahead of
// its one-letter options. The value says whether the next word belongs to the
// option.
var bashLongOptions = map[string]bool{
	"debug": false, "debugger": false, "dump-po-strings": false, "dump-strings": false,
	"help": false, "init-file": true, "login": false, "noediting": false,
	"noprofile": false, "norc": false, "posix": false, "pretty-print": false,
	"protected": false, "rcfile": true, "restricted": false, "verbose": false,
	"version": false, "wordexp": false,
}

// shellFiles names the files a bash, sh or zsh command may run, the likeliest
// first. It reads the options the way the shell does, so it names none when the
// shell runs inline code (-c) or reads its commands from stdin (-s, where the
// operands are positional parameters). shell is false for any other
// interpreter.
//
// sh is bash on some systems and dash or BusyBox on others. They disagree on
// which words are options, so both readings of an sh command count.
func shellFiles(fields []string) (files []string, shell bool) {
	words := make([]string, len(fields)-1)
	for i, field := range fields[1:] {
		words[i] = strings.NewReplacer(`"`, "", `'`, "").Replace(field)
	}
	var named []string
	switch filepath.Base(fields[0]) {
	case "bash":
		script, rcfile := bashFiles(words)
		named = []string{script, rcfile}
	case "sh":
		script, _ := bashFiles(words) // bash started as sh ignores --rcfile
		named = []string{script, ashScript(words)}
	case "zsh":
		named = []string{zshScript(words)}
	default:
		return nil, false
	}
	for _, file := range named {
		if file != "" && file != "/dev/null" && !slices.Contains(files, file) {
			files = append(files, file)
		}
	}
	return files, true
}

// bashFiles reads the words after bash. rcfile is the file from --rcfile or
// --init-file when bash may read it.
func bashFiles(words []string) (script, rcfile string) {
	inline, stdin, interactive, skipsRcfile := false, false, false, false
	i := 0
	for ; i < len(words) && strings.HasPrefix(words[i], "-"); i++ {
		option := strings.TrimPrefix(words[i][1:], "-")
		takesValue, known := bashLongOptions[option]
		if !known {
			break
		}
		if takesValue && i+1 < len(words) {
			i++
			rcfile = words[i]
		}
		if option == "norc" || option == "login" {
			skipsRcfile = true
		}
	}
	for i < len(words) && isOption(words[i]) {
		word := words[i]
		i++
		if word == "-" || word == "--" {
			break
		}
		if strings.HasPrefix(word, "--") {
			continue
		}
		for _, letter := range word[1:] {
			switch letter {
			case 'c':
				inline = true
			case 'i':
				interactive = word[0] == '-'
			case 'l':
				skipsRcfile = true
			case 's':
				stdin = true // for +s as well
			case 'o':
				if i < len(words) && words[i] == "stdin" {
					return "", "" // a dash option; bash stops here
				}
				i++
			case 'O':
				i++
			}
		}
	}
	if i < len(words) && !inline && !stdin {
		script = words[i]
	}
	// Without a script, a terminal or an SSH session is enough for bash to read
	// the rcfile, and neither shows in the command.
	if skipsRcfile || script != "" && !interactive {
		rcfile = ""
	}
	return script, rcfile
}

// ashOptions are the one-letter options of dash and BusyBox, including the -p
// that Debian adds. Both stop at any other letter.
const ashOptions = "CEIVabcefilmnopsuvx"

// ashScript reads the words after sh the way dash and BusyBox do. Where they or
// their versions differ, it follows the one that goes on to run a script.
func ashScript(words []string) string {
	inline, stdin := false, false
	i := 0
	for i < len(words) && isOption(words[i]) {
		word := words[i]
		i++
		if word == "-" || word == "--" {
			break
		}
		on, letters := word[0] == '-', word[1:]
		if on {
			// A dash starts a long option, which takes no value. BusyBox before
			// 1.38 skips any, later versions only --login, and dash stops.
			letters, _, _ = strings.Cut(letters, "-")
		}
		for _, letter := range letters {
			switch {
			case !strings.ContainsRune(ashOptions, letter):
				return ""
			case letter == 'c':
				inline = true
			case letter == 's':
				stdin = on // BusyBox since 1.31 reads +s as -s
			case letter == 'o':
				// The next word names the option; stdin is another name for -s.
				if i < len(words) && words[i] == "stdin" {
					stdin = on
				}
				i++
			}
		}
	}
	if i < len(words) && !inline && !stdin {
		return words[i]
	}
	return ""
}

// zshScript reads the words after zsh.
func zshScript(words []string) string {
	inline, ended := false, false
	options := zshOptions{}
	i := 0
	for i < len(words) && isOption(words[i]) && !ended {
		on, word := words[i][0] == '-', words[i][1:]
		i++
		if word == "" {
			break
		}
		if long, found := strings.CutPrefix(word, "-"); found && long != "" {
			if long == "emulate" && i < len(words) {
				options.emulation = words[i]
				i++
			} else {
				options.set(long, on)
			}
			continue
		}
		for j := 0; j < len(word); j++ {
			switch word[j] {
			case '-':
				ended = true
			case 'b':
				// The options end after this cluster.
				if !options.bourneLetters {
					ended = true
				}
				options.emulate()
			case 'c':
				inline = true
				options.emulate()
			case 'o':
				// The rest of the cluster, or else the next word, is the name.
				name := word[j+1:]
				if name == "" && i < len(words) {
					name = words[i]
					i++
				}
				options.set(name, on)
				j = len(word)
			case 's':
				options.set("shinstdin", on)
			default:
				options.emulate()
			}
		}
	}
	if i < len(words) && !inline && !options.stdin {
		return words[i]
	}
	return ""
}

// zshOptions holds the zsh options that change which script runs.
type zshOptions struct {
	stdin         bool   // SHIN_STDIN, the option behind -s
	bourneLetters bool   // SH_OPTION_LETTERS: -b does not end the options
	emulation     string // from --emulate, applied with the first option after it
}

// set turns a named option on or off. zsh ignores case and underscores in the
// name, reads dashes in a long option as underscores, and takes a "no" prefix.
func (options *zshOptions) set(name string, on bool) {
	options.emulate()
	name = strings.ToLower(strings.NewReplacer("_", "", "-", "").Replace(name))
	if positive, negated := strings.CutPrefix(name, "no"); negated {
		name, on = positive, !on
	}
	switch name {
	case "shinstdin", "stdin":
		options.stdin = on
	case "shoptionletters":
		options.bourneLetters = on
	}
}

func (options *zshOptions) emulate() {
	if mode := strings.TrimPrefix(options.emulation, "r"); mode != "" {
		options.bourneLetters = strings.ContainsAny(mode[:1], "bks")
	}
	options.emulation = ""
}

func isOption(word string) bool {
	return strings.HasPrefix(word, "-") || strings.HasPrefix(word, "+")
}
