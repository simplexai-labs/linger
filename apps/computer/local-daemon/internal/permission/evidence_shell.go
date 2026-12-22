package permission

import (
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"mvdan.cc/sh/v3/syntax"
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

// shellRun is what one reading of the words after a shell makes it run.
type shellRun struct {
	script string // the file that holds its commands
	rcfile string // a startup file it may read
	stdin  bool   // it reads commands from stdin
	open   bool   // the words ended first; it reads stdin unless one more follows
}

// shellEvidence attaches the file a bash, sh or zsh command runs, and reports
// any other file it may run. It attaches none when the shell runs inline code
// (-c). shell is false for any other command.
//
// It reads the words the shell receives, after quotes and escapes. A word whose
// value only the running command knows, such as "$FILE" or *.sh, is reported
// when it could decide what runs.
//
// sh is bash on some systems and dash or BusyBox on others. They disagree on
// which words are options, so both readings of an sh command count.
func shellEvidence(command, workspace string) (evidence *Evidence, shell bool) {
	source := func(node syntax.Node) string {
		return command[node.Pos().Offset():node.End().Offset()]
	}
	call, redirects, err := leadingCommand(command)
	if err != nil {
		return unparsedEvidence(command)
	}
	if call == nil {
		return nil, false
	}
	var ambiguous *syntax.Redirect // the first that some shells take for words
	for _, redirect := range redirects {
		if isAmbiguous(redirect, source(redirect.Word)) {
			ambiguous = redirect
			break
		}
	}
	if ambiguous != nil && call.Args[0].End().Offset() >= ambiguous.Pos().Offset() {
		return unparsedEvidence(command)
	}
	program := unquote.Replace(source(call.Args[0]))
	name := filepath.Base(strings.TrimPrefix(program, "=")) // =bash is the path of bash in zsh
	if !isShell(name) {
		return nil, false
	}
	var words []string
	unknown := "" // the first word whose value is not known
	for _, arg := range call.Args[1:] {
		if ambiguous != nil && arg.End().Offset() >= ambiguous.Pos().Offset() {
			break
		}
		word, literal := shellWord(arg)
		if !literal {
			unknown = source(arg)
			break
		}
		words = append(words, word)
	}
	if unknown == "" && ambiguous != nil {
		unknown = source(ambiguous)
	}
	var runs []shellRun
	switch name {
	case "bash":
		runs = []shellRun{readBash(words)}
	case "sh":
		asBash := readBash(words)
		asBash.rcfile = "" // bash started as sh ignores --rcfile
		runs = []shellRun{asBash, readAsh(words)}
	case "zsh":
		runs = []shellRun{readZsh(words)}
	}
	var files, unread []string
	if _, single := wordValue(call.Args[0], "*?[{"); !single {
		unread = append(unread, source(call.Args[0])) // it may expand to more words
	}
	add := func(list *[]string, item string) {
		if item != "" && item != "/dev/null" && !slices.Contains(*list, item) {
			*list = append(*list, item)
		}
	}
	for _, run := range runs {
		add(&files, run.script)
		if run.open && unknown != "" {
			add(&unread, unknown)
		}
		if run.stdin || run.open && unknown == "" {
			// The last redirect counts in most shells, and zsh reads them all.
			for _, redirect := range slices.Backward(redirects) {
				if !readsStdin(redirect) {
					continue
				}
				if file, literal := shellWord(redirect.Word); literal && redirect.Op != syntax.DplIn && redirect.Op != syntax.DplOut {
					add(&files, file)
				} else {
					add(&unread, source(redirect))
				}
			}
		}
		add(&files, run.rcfile)
	}
	evidence = &Evidence{}
	for _, file := range files {
		if evidence.Script != nil {
			evidence.Missing = append(evidence.Missing, file+" may run too and was not read")
			continue
		}
		read := readScript(file, workspace)
		evidence.Script = read.Script
		evidence.Missing = append(evidence.Missing, read.Missing...)
	}
	for _, word := range unread {
		evidence.Missing = append(evidence.Missing, "what "+name+" runs depends on "+word+" and was not read")
	}
	if evidence.Script == nil && len(evidence.Missing) == 0 {
		return nil, true
	}
	evidence.Missing = boundMissing(evidence.Missing)
	return evidence, true
}

// The review contract limits the missing entries and the characters of each.
const (
	maxMissingEntries = 16
	maxMissingRunes   = 1024
)

// boundMissing keeps the entries within the review contract. An entry quotes
// words of the command, which can be a whole program in $(...); it loses its
// middle.
func boundMissing(missing []string) []string {
	if len(missing) > maxMissingEntries {
		missing = append(missing[:maxMissingEntries-1], "more files may run and were not read")
	}
	for i, entry := range missing {
		if runes := []rune(entry); len(runes) > maxMissingRunes {
			half := maxMissingRunes/2 - 1
			missing[i] = string(runes[:half]) + "…" + string(runes[len(runes)-half:])
		}
	}
	return missing
}

// unquote drops the quotes and escapes from the source of a word.
var unquote = strings.NewReplacer("\\\n", "", `\`, "", `"`, "", `'`, "")

func isShell(name string) bool {
	return name == "bash" || name == "sh" || name == "zsh"
}

// unparsedEvidence reports a command that names a shell but cannot be split into
// words, such as one with syntax that only zsh has.
func unparsedEvidence(command string) (evidence *Evidence, shell bool) {
	separates := func(r rune) bool {
		return unicode.IsSpace(r) || strings.ContainsRune(";&|<>()=`", r)
	}
	for _, word := range strings.FieldsFunc(unquote.Replace(command), separates) {
		if name := filepath.Base(word); isShell(name) {
			return &Evidence{Missing: []string{"what " + name + " runs could not be parsed and was not read"}}, true
		}
	}
	return nil, false
}

// leadingCommand returns the simple command that a command line starts with and
// its redirects. call is nil when the line starts with anything else, such as a
// variable assignment.
func leadingCommand(command string) (call *syntax.CallExpr, redirects []*syntax.Redirect, err error) {
	file, err := syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(command), "")
	if err != nil || len(file.Stmts) == 0 {
		return nil, nil, err
	}
	first := file.Stmts[0]
	for {
		list, ok := first.Cmd.(*syntax.BinaryCmd)
		if !ok {
			break
		}
		first = list.X
	}
	call, ok := first.Cmd.(*syntax.CallExpr)
	if !ok || len(call.Assigns) > 0 || len(call.Args) == 0 {
		return nil, nil, nil
	}
	return call, first.Redirs, nil
}

// readsStdin reports whether a redirect may give the command a file for stdin:
// where 10 or {fd} is a word, what follows it is a plain <. A here-document does
// not count, as the command shows its text.
func readsStdin(redirect *syntax.Redirect) bool {
	switch redirect.Op {
	case syntax.RdrIn, syntax.RdrInOut, syntax.DplIn:
		return redirect.N == nil || redirect.N.Value == "0" || len(redirect.N.Value) > 1
	case syntax.DplOut: // 0>&3 is 0<&3
		return redirect.N != nil && strings.Trim(redirect.N.Value, "0") == ""
	}
	return false
}

// zshRange is what a zsh glob for a range of numbers, such as <1-9>, holds.
var zshRange = regexp.MustCompile(`^[0-9]*-[0-9]*$`)

// isAmbiguous reports whether shells split a redirect to target differently:
// dash takes the 10 of 10< and the {fd} of {fd}< for a word, and zsh takes >!
// for one operator and <1-9> for a glob. dash ends the command at the & of &>.
func isAmbiguous(redirect *syntax.Redirect, target string) bool {
	if redirect.N != nil && len(redirect.N.Value) > 1 {
		return true
	}
	switch redirect.Op {
	case syntax.RdrAll, syntax.AppAll:
		return true
	case syntax.RdrIn:
		return zshRange.MatchString(target)
	case syntax.Hdoc, syntax.DashHdoc, syntax.WordHdoc:
		return false // <<! ends at a line that says !
	}
	return strings.HasPrefix(target, "!")
}

// shellWord returns the word a command receives. literal is false when its
// value may depend on an expansion. That includes an unquoted brace, glob, ~ or
// =, as zsh expands =name to the path of a command.
func shellWord(word *syntax.Word) (value string, literal bool) {
	return wordValue(word, "*?[{~=")
}

// wordValue returns the value of a word. literal is false when the word has a
// $ or command expansion, or an unquoted character from special.
func wordValue(word *syntax.Word, special string) (value string, literal bool) {
	for _, part := range word.Parts {
		switch part := part.(type) {
		case *syntax.Lit:
			for i := 0; i < len(part.Value); i++ {
				if part.Value[i] == '\\' {
					i++
				} else if strings.IndexByte(special, part.Value[i]) >= 0 {
					return "", false
				}
			}
		case *syntax.DblQuoted:
			if part.Dollar {
				return "", false
			}
		}
	}
	return literalBashWord(word)
}

// commandSource says where the commands of a shell come from. rest is the words
// after its options, and settled means that no later option can turn -s off.
func commandSource(rest []string, inline, stdin, settled bool) shellRun {
	switch {
	case inline:
		return shellRun{}
	case stdin:
		return shellRun{stdin: true, open: len(rest) == 0 && !settled}
	case len(rest) > 0:
		return shellRun{script: rest[0]}
	}
	return shellRun{open: true}
}

// readBash reads the words after bash. The rcfile is the file from --rcfile or
// --init-file when bash may read it.
func readBash(words []string) shellRun {
	rcfile := ""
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
					return shellRun{} // a dash option; bash stops here
				}
				i++
			case 'O':
				i++
			}
		}
	}
	run := commandSource(words[min(i, len(words)):], inline, stdin, true)
	// Without a script, a terminal or an SSH session is enough for bash to read
	// the rcfile, and neither shows in the command.
	if !skipsRcfile && (run.script == "" || interactive) {
		run.rcfile = rcfile
	}
	return run
}

// ashOptions are the one-letter options of dash and BusyBox, including the -p
// that Debian adds. Both stop at any other letter.
const ashOptions = "CEIVabcefilmnopsuvx"

// readAsh reads the words after sh the way dash and BusyBox do. Where they or
// their versions differ, it follows the one that goes on to run a script.
func readAsh(words []string) shellRun {
	inline, stdin, mayReadStdin, ended := false, false, false, false
	i := 0
	for i < len(words) && isOption(words[i]) {
		word := words[i]
		i++
		if word == "-" || word == "--" {
			ended = true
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
				return shellRun{}
			case letter == 'c':
				inline = true
			case letter == 's':
				stdin = on
				mayReadStdin = true // BusyBox since 1.31 reads +s as -s
			case letter == 'o':
				// The next word names the option; stdin is another name for -s.
				if i < len(words) && words[i] == "stdin" {
					stdin = on
					mayReadStdin = mayReadStdin || on
				}
				i++
			}
		}
	}
	rest := words[min(i, len(words)):]
	run := commandSource(rest, inline, stdin, ended)
	// With -s, dash and BusyBox before 1.31 read stdin after the code of -c. A
	// word that is only known at run time may hold that -s.
	if mayReadStdin || inline && !ended && len(rest) == 0 {
		run.stdin = true
	}
	return run
}

// readZsh reads the words after zsh.
func readZsh(words []string) shellRun {
	inline, ended := false, false
	options := zshOptions{}
	i := 0
	for i < len(words) && isOption(words[i]) && !ended {
		on, word := words[i][0] == '-', words[i][1:]
		i++
		if word == "" {
			ended = true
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
	return commandSource(words[min(i, len(words)):], inline, options.stdin, ended)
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
