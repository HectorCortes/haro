package antigravity

import (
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
		list = append(list, forbiddenText{words, strings.Join(line, `\s+`)})
	}
	if slices.Equal(git, []string{agent.GitAll}) {
		return list
	}
	return append(list,
		forbiddenText{[]string{"git", notAny(git)}, `git\s+` + notWordInLine(git)},
		forbiddenText{line: `git\s[^;&|\n]*\s?` + outputOptionWord()})
}

// lineRules returns the ask rules for commands that are not at the start of
// what the CLI compares.
func lineRules(in agent.Invocation, git []string, approved []approvedPart) []string {
	var lines, shells, wrappers [][]string
	var texts []string
	for _, f := range forbiddenTexts(in, git) {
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
		rules = append(rules, regexRule([]string{notLine(whole)}))
	}
	add(lines, protectedLines, func() []string { return []string{regexRule([]string{notLine(whole)})} })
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
		list = append(list, ap.text)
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

// notWordInLine returns a regex for a word of a line that is not one of the
// given words.
func notWordInLine(words []string) string {
	if len(words) == 0 {
		return `[^` + inWord + `]+`
	}
	return newTrie(words).except(inWord, `[^`+inWord+`]`, true)
}

// except returns a regex for a text without the characters in outside that is
// not in the trie. The other characters are in inside.
func (n *trieNode) except(outside, inside string, root bool) string {
	keys, class := n.keys()
	alternatives := []string{`[^` + class + outside + `]` + inside + `*`}
	for _, r := range keys {
		alternatives = append(alternatives, litRune(r)+n.children[r].except(outside, inside, false))
	}
	// The end needs its own mark: what follows a word is not part of it.
	if !root && !n.terminal {
		alternatives = append(alternatives, "")
	}
	return "(?:" + strings.Join(alternatives, "|") + ")"
}

// notLine returns a regex for a text with a space that is not one of the lines.
func notLine(lines []string) string { return newTrie(lines).exceptLine(false) }

func (n *trieNode) exceptLine(spaced bool) string {
	keys, class := n.keys()
	rest := anyText
	if !spaced {
		rest = anyText + `\s` + anyText
	}
	first := `[\s\S]`
	if class != "" {
		first = `[^` + class + `]`
	}
	alternatives := []string{first + rest}
	if !spaced {
		for _, r := range " \t\n" {
			if n.children[r] == nil {
				alternatives = append(alternatives, litRune(r)+anyText)
			}
		}
	}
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
