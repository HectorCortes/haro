package antigravity

import (
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/HectorCortes/haro/internal/agent"
)

// The CLI separates the simple commands of a line, except when the line also
// redirects (a > x && b): it then compares the whole line as a single word, and
// a rule that allows any command covers it. These rules look for a command
// inside such a line, inside the argument of sh -c and after programs that run
// another one. Like the rest, they are a guide for the agent, not a barrier.

const (
	anyText = `[\s\S]*`
	// lineStart is where a command can begin in a line: at its start, after a
	// separator or a quote, or after a word that runs or precedes a command. It
	// can have variables and a path before its name.
	lineStart = `(?:` + anyText + `(?:[;&|(){}!\n\x60\x22\x27]|` +
		`(?:^|[\s;&|(])(?:then|do|else|if|while|until|exec|command|nohup|setsid)\s|` +
		`(?:^|[\s;&|(])(?:env|nice|stdbuf|sudo|time|timeout|xargs)\s+(?:[^\s;&|]+\s+){0,3}))?` +
		`\s*(?:\w+=[^\s;&|]*\s+)*(?:[^\s;&|()\x22\x27]*/)?`
	// lineEnd is what can follow the last word of a command.
	lineEnd = `(?:[\s;&|()<>\x60\x22\x27]` + anyText + `)?`
	// inWord is what a class of characters cannot have to stay in a word.
	inWord = `\s;&|()<>\x60\x22\x27`

	shellWord   = `(?:.*/)?(?:ba|da|z)?sh`
	shellOption = `-[a-z]*c`
	wrapperWord = `(?:(?:.*/)?(?:command|env|exec|nice|nohup|setsid|stdbuf|sudo|time|timeout|xargs)|\w+=.*)`
	// maxWrapperWords is how many words can be between a wrapper and its command.
	maxWrapperWords = 3
)

// forbiddenText is a command that needs approval, as the words of a rule and as
// a regex for a line. Neither has where a command starts and ends.
type forbiddenText struct {
	words []string
	line  string
	git   bool // any git command that the project does not allow
}

// forbiddenTexts returns the commands that need approval: the ones of the
// project and the git commands it does not allow.
func forbiddenTexts(in agent.Invocation, git []string) []forbiddenText {
	var list []forbiddenText
	for _, pattern := range in.Forbid {
		tokens, _, _ := splitForbid(pattern)
		if len(tokens) == 0 {
			continue // everything is forbidden, also the lines
		}
		var words, line []string
		for _, tok := range tokens {
			words = append(words, globToken(tok))
			line = append(line, strings.ReplaceAll(globToken(tok), ".*", `[^;&|\n]*`))
		}
		list = append(list, forbiddenText{words: words, line: strings.Join(line, `\s+`)})
	}
	if slices.Equal(git, []string{agent.GitAll}) {
		return list
	}
	return append(list,
		forbiddenText{words: []string{"git", notAny(git)}, line: `git\s+` + notWordInLine(git), git: true},
		forbiddenText{line: `git\s[^;&|\n]*\s?` + outputOptionWord()})
}

// lineRules returns the ask rules for commands that are not at the start of
// what the CLI compares.
func lineRules(in agent.Invocation, git []string, approved []approvedPart) []string {
	var lines, shells, wrappers [][]string
	var texts []string
	forbidden := forbiddenTexts(in, git)
	for _, f := range forbidden {
		texts = append(texts, f.line)
		if f.words == nil {
			continue
		}
		for n := 0; n <= maxWrapperWords; n++ {
			words := []string{wrapperWord}
			for range n {
				words = append(words, ".*")
			}
			wrappers = append(wrappers, append(words, f.words...))
		}
	}
	if len(texts) > 0 {
		line := lineStart + "(?:" + strings.Join(texts, "|") + ")" + lineEnd
		lines, shells = [][]string{{line}}, [][]string{{shellWord, shellOption, line}}
	}
	// A rule cannot except the command that the user approved. If one covers
	// it, everything of its kind is asked about, except the approved ones.
	whole := approvedLines(in, approved)
	var protectedLines [][]string
	for _, text := range whole {
		protectedLines = append(protectedLines, []string{text})
	}
	var rules []string
	add := func(list, protected [][]string, instead func() []string) {
		for _, words := range list {
			if slices.ContainsFunc(protected, func(tokens []string) bool { return ruleMatchesTokens(words, tokens) }) {
				rules = append(rules, instead()...)
				return
			}
		}
		for _, words := range list {
			rules = append(rules, regexRule(words))
		}
	}
	forbidsAll := slices.ContainsFunc(in.Forbid, func(p string) bool { tokens, _, _ := splitForbid(p); return len(tokens) == 0 })
	if forbidsAll && len(approved) > 0 {
		rules = append(rules, regexRule([]string{newTrie(whole).exceptLine(false)}))
	}
	add(lines, protectedLines, func() (list []string) {
		for _, text := range otherLines(forbidden, git, whole) {
			list = append(list, regexRule([]string{text}))
		}
		return list
	})
	var parts [][]string
	for _, ap := range approved {
		parts = append(parts, ap.tokens)
	}
	starting := func(words ...string) [][]string {
		return slices.DeleteFunc(slices.Clone(parts), func(tokens []string) bool { return !ruleMatchesTokens(words, tokens) })
	}
	add(shells, parts, func() []string {
		return protectedRules([]string{shellWord, shellOption}, starting(shellWord, shellOption), 2)
	})
	add(wrappers, parts, func() []string {
		return protectedRules([]string{wrapperWord}, starting(wrapperWord), 1)
	})
	return rules
}

// approvedLines returns the texts that the CLI could compare as a single word
// and that the user approved.
func approvedLines(in agent.Invocation, approved []approvedPart) []string {
	var list []string
	for _, c := range in.Commands {
		if text := strings.TrimSpace(c.Command); text != "" {
			list = append(list, text)
		}
	}
	for _, ap := range approved {
		list = append(list, ap.text, strings.Join(ap.tokens, " "))
	}
	slices.Sort(list)
	return slices.Compact(list)
}

// approvedLineRules allows the exact lines that the CLI compares as one word.
func approvedLineRules(in agent.Invocation) []string {
	var rules []string
	for _, c := range in.Commands {
		text := strings.TrimSpace(c.Command)
		if strings.ContainsAny(text, "<>") && strings.ContainsAny(text, ";&|(\n") {
			rules = append(rules, regexRule([]string{escapeToken(text)}))
		}
	}
	return rules
}

var redirection = regexp.MustCompile(`^(\d*(?:&>>?|>>|>\||>&|<<<|<&|<>|>|<))(.*)$`)

// redirectionForms returns the ways in which the CLI can compare the words of a
// command that redirects: with the file as another word, joined to the operator
// with and without a space, or without the redirection. It uses more than one.
func redirectionForms(tokens []string) [][]string {
	forms := make([][]string, 4)
	found := false
	for i := 0; i < len(tokens); i++ {
		m := redirection.FindStringSubmatch(tokens[i])
		if m == nil {
			for f := range forms {
				forms[f] = append(forms[f], tokens[i])
			}
			continue
		}
		found = true
		operator, file := m[1], m[2]
		if file == "" && i+1 < len(tokens) {
			i++
			file = tokens[i]
		}
		forms[0] = append(forms[0], operator, file)
		forms[1] = append(forms[1], operator+file)
		forms[2] = append(forms[2], operator+" "+file)
	}
	if !found {
		return forms[:1]
	}
	return forms
}

// notWordInLine returns a regex for a word of a line that is not one of the
// given words.
func notWordInLine(words []string) string {
	if len(words) == 0 {
		return `[^` + inWord + `]+`
	}
	return newTrie(words).except(inWord, `[^`+inWord+`]`, "", true)
}

// except returns a regex for a text that is not in the trie. The characters in
// outside cannot be in it, inside is the class of the ones that can follow, and
// after are the ones that can follow a word of the trie without a match.
func (n *trieNode) except(outside, inside, after string, root bool) string {
	keys, class := n.keys()
	if n.terminal {
		class += after
	}
	first := `[\s\S]`
	if class+outside != "" {
		first = `[^` + class + outside + `]`
	}
	alternatives := []string{first + inside + `*`}
	for _, r := range keys {
		if child := n.children[r]; !child.long {
			alternatives = append(alternatives, litRune(r)+child.except(outside, inside, after, false))
		}
	}
	if !root && !n.terminal {
		alternatives = append(alternatives, "")
	}
	return "(?:" + strings.Join(alternatives, "|") + ")"
}

// otherLines returns regexes for the lines that have a forbidden command and
// are not one of the approved ones, which have some too.
func otherLines(texts []forbiddenText, git, approved []string) []string {
	var forbidden []string
	for _, f := range texts {
		forbidden = append(forbidden, f.line)
	}
	command := "(?:" + strings.Join(forbidden, "|") + ")" + lineEnd
	reached := regexp.MustCompile("^" + lineStart + command + "$")
	trie := newTrie(approved)
	var rules []string
	// It has a forbidden command after it stops being like an approved one.
	if before := trie.leave("", func(p string) bool { return !reached.MatchString(p) }, false); before != "" {
		rules = append(rules, before+lineStart+command)
	}
	// It has the forbidden command of an approved one and then it is different.
	if after := trie.leave("", reached.MatchString, true); after != "" {
		rules = append(rules, after)
	}
	// It has a forbidden command where an approved one has another command.
	for _, line := range approved {
		for _, at := range commandStarts(line) {
			if len([]rune(line[:at])) >= maxDepth {
				break
			}
			start := escapeToken(line[:at]) + `\s*`
			var list []string
			add := func(text string) {
				rule := regexp.MustCompile("^" + start + "(?:" + text + ")" + lineEnd + "$")
				if !slices.ContainsFunc(approved, rule.MatchString) {
					list = append(list, text)
				}
			}
			for _, f := range texts {
				add(f.line)
				if m := gitCommand.FindStringSubmatch(line[at:]); m != nil && f.git {
					add(`git\s+` + notWordInLine(append(slices.Clone(git), m[1])))
				}
			}
			if len(list) > 0 {
				rules = append(rules, start+"(?:"+strings.Join(list, "|")+")"+lineEnd)
			}
		}
	}
	slices.Sort(rules)
	return slices.Compact(rules)
}

var gitCommand = regexp.MustCompile(`^\s*git\s+([^` + inWord + `]+)`)

// commandStarts returns where the commands of a line can begin.
func commandStarts(line string) []int {
	starts := []int{0}
	for i := 0; i < len(line); i++ {
		if strings.IndexByte(";&|(\n", line[i]) >= 0 && i+1 < len(line) && strings.IndexByte(";&|(\n", line[i+1]) < 0 {
			starts = append(starts, i+1)
		}
	}
	return starts
}

// leave returns a regex for the texts that follow the trie up to a node whose
// text satisfies at, and then have a letter that does not. With rest they
// continue in any way, or end there without being in the trie. It is "" if
// there are none.
func (n *trieNode) leave(text string, at func(string) bool, rest bool) string {
	keys, class := n.keys()
	var alternatives []string
	if at(text) {
		first := `[\s\S]`
		if class != "" {
			first = `[^` + class + `]`
		}
		if rest {
			first += anyText
		}
		alternatives = append(alternatives, first)
		if rest && !n.terminal {
			alternatives = append(alternatives, "")
		}
	}
	for _, r := range keys {
		if child := n.children[r]; !child.long {
			if next := child.leave(text+string(r), at, rest); next != "" {
				alternatives = append(alternatives, litRune(r)+next)
			}
		}
	}
	if len(alternatives) == 0 {
		return ""
	}
	return "(?:" + strings.Join(alternatives, "|") + ")"
}

// exceptLine returns a regex for a text with a space that is not in the trie.
func (n *trieNode) exceptLine(spaced bool) string {
	keys, class := n.keys()
	first, rest := `[\s\S]`, anyText
	if class != "" {
		first = `[^` + class + `]`
	}
	if !spaced {
		rest = anyText + `\s` + anyText
	}
	alternatives := []string{first + rest}
	for _, r := range keys {
		if child := n.children[r]; !child.long {
			alternatives = append(alternatives, litRune(r)+child.exceptLine(spaced || unicode.IsSpace(r)))
		}
	}
	if spaced && !n.terminal {
		alternatives = append(alternatives, "")
	}
	return "(?:" + strings.Join(alternatives, "|") + ")"
}
