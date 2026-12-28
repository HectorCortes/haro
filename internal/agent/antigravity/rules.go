package antigravity

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/HectorCortes/haro/internal/agent"
	"github.com/HectorCortes/haro/internal/agent/shell"
)

// permissions is what Haro writes in --settings.
type permissions struct {
	Allow []string `json:"allow"`
	Ask   []string `json:"ask"`
	Deny  []string `json:"deny"`
}

type settingsFile struct {
	Permissions permissions `json:"permissions"`
}

func (p permissions) settingsJSON() ([]byte, error) {
	return json.Marshal(settingsFile{Permissions: p})
}

var validKinds = []string{"read_file", "write_file", "read_url", "command", "mcp"}

// parseRule separates a native rule into its kind, target and whether it has a
// target. A rule is malformed if it is empty, starts with "-", has an unknown
// kind or an unclosed target.
func parseRule(text string) (kind, target string, wrapped bool, err error) {
	bad := fmt.Errorf("invalid rule %q", text)
	if text == "" || strings.TrimSpace(text) != text || strings.HasPrefix(text, "-") {
		return "", "", false, bad
	}
	i := strings.IndexByte(text, '(')
	if i < 0 {
		if strings.ContainsAny(text, " \t\r\n)") || !slices.Contains(validKinds, text) {
			return "", "", false, bad
		}
		return text, "", false, nil
	}
	if i == 0 || !strings.HasSuffix(text, ")") {
		return "", "", false, bad
	}
	kind, target = text[:i], text[i+1:len(text)-1]
	if !slices.Contains(validKinds, kind) || target == "" || strings.ContainsAny(kind, " \t\r\n") {
		return "", "", false, bad
	}
	return kind, target, true, nil
}

// validateAllow reports whether the rules of the project can be written.
func validateAllow(list []string) error {
	for _, text := range list {
		kind, target, wrapped, err := parseRule(text)
		if err != nil {
			return err
		}
		switch kind {
		case "read_file", "write_file":
		case "command":
			if !wrapped {
				return fmt.Errorf("rule %q needs a target", text)
			}
			if err := validateCommand(target); err != nil {
				return fmt.Errorf("rule %q: %w", text, err)
			}
		case "read_url", "mcp":
			if !wrapped {
				return fmt.Errorf("rule %q needs a target", text)
			}
		}
	}
	return nil
}

func validateCommand(target string) error {
	if target == "*" {
		return nil
	}
	if rest, ok := strings.CutPrefix(target, "regex:"); ok {
		words := strings.Fields(rest)
		if len(words) == 0 {
			return errors.New("the regular expression is empty")
		}
		for _, w := range words {
			if _, err := compileWord(w); err != nil {
				return err
			}
		}
		return nil
	}
	if strings.TrimSpace(target) == "" {
		return errors.New("the command is empty")
	}
	return nil
}

func compileWord(word string) (*regexp.Regexp, error) {
	return regexp.Compile("^(?:" + word + ")$")
}

// wordMatcher compares one word of a command or rule.
type wordMatcher struct {
	re      *regexp.Regexp
	literal string
	any     bool
}

func (m wordMatcher) match(token string) bool {
	if m.any {
		return true
	}
	if m.re != nil {
		return m.re.MatchString(token)
	}
	return token == m.literal
}

// tokenPattern is a command rule of the project, used to avoid writing an ask
// rule that would cover something the project allows.
type tokenPattern struct {
	all   bool
	words []wordMatcher
}

func commandPattern(target string) (tokenPattern, error) {
	if target == "*" {
		return tokenPattern{all: true}, nil
	}
	if rest, ok := strings.CutPrefix(target, "regex:"); ok {
		words := strings.Fields(rest)
		if len(words) == 0 {
			return tokenPattern{}, errors.New("the regular expression is empty")
		}
		pattern := tokenPattern{}
		for _, w := range words {
			re, err := compileWord(w)
			if err != nil {
				return tokenPattern{}, err
			}
			pattern.words = append(pattern.words, wordMatcher{re: re})
		}
		return pattern, nil
	}
	if strings.TrimSpace(target) == "" {
		return tokenPattern{}, errors.New("the command is empty")
	}
	pattern := tokenPattern{}
	for _, w := range tokenize(target) {
		switch w {
		case "*":
			pattern.words = append(pattern.words, wordMatcher{any: true})
		default:
			pattern.words = append(pattern.words, wordMatcher{literal: w})
		}
	}
	return pattern, nil
}

// allowsLonger reports whether this pattern covers a command with prefix words
// and at least one more word.
func (p tokenPattern) allowsLonger(prefix []string) bool {
	if p.all {
		return true
	}
	for i := 0; i < min(len(p.words), len(prefix)); i++ {
		if !p.words[i].match(prefix[i]) {
			return false
		}
	}
	return true
}

// tokenize separates a command or plain rule into words, keeping quotes as part
// of the word.
func tokenize(s string) []string {
	var tokens []string
	var b strings.Builder
	started, escaped := false, false
	var quote byte
	for i := 0; i < len(s); i++ {
		c := s[i]
		if escaped {
			b.WriteByte(c)
			escaped, started = false, true
			continue
		}
		if quote != 0 {
			b.WriteByte(c)
			started = true
			if quote != '\'' && c == '\\' {
				escaped = true
			} else if c == quote {
				quote = 0
			}
			continue
		}
		switch c {
		case '\'', '"':
			quote = c
			b.WriteByte(c)
			started = true
		case '\\':
			b.WriteByte(c)
			escaped, started = true, true
		case ' ', '\t', '\n', '\r':
			if started {
				tokens = append(tokens, b.String())
				b.Reset()
				started = false
			}
		default:
			b.WriteByte(c)
			started = true
		}
	}
	if started {
		tokens = append(tokens, b.String())
	}
	return tokens
}

// litRune returns a regex that matches exactly this rune without a literal
// space, which would split a regex rule into another word.
func litRune(r rune) string {
	if r <= ' ' || r == 0x7f {
		return fmt.Sprintf(`\x{%x}`, r)
	}
	return regexp.QuoteMeta(string(r))
}

func classRune(r rune) string {
	if r <= ' ' || r == 0x7f {
		return fmt.Sprintf(`\x{%x}`, r)
	}
	if strings.ContainsRune(`\]^-`, r) {
		return `\` + string(r)
	}
	return string(r)
}

// escapeToken writes a token literally as one regex rule word.
func escapeToken(token string) string {
	var b strings.Builder
	for _, r := range token {
		b.WriteString(litRune(r))
	}
	return b.String()
}

// globToken writes a token with * as any text inside that word.
func globToken(token string) string {
	parts := strings.Split(token, "*")
	var b strings.Builder
	for i, p := range parts {
		if i > 0 {
			b.WriteString(".*")
		}
		b.WriteString(escapeToken(p))
	}
	return b.String()
}

type trieNode struct {
	children map[rune]*trieNode
	terminal bool
	// long is the last node of a word cut at maxDepth.
	long bool
}

// maxDepth is how many letters of a word are compared. A regex has a limit of
// nesting, and the CLI ignores a rule that exceeds it: what begins with the
// same letters as a longer approved text is taken for it.
const maxDepth = 150

// notAny returns a regex for a word that is not exactly one of the given words.
// It has no lookahead: it diverges letter by letter.
func notAny(words []string) string {
	if len(words) == 0 {
		return ".*"
	}
	return renderNot(newTrie(words), true)
}

func newTrie(words []string) *trieNode {
	root := &trieNode{children: map[rune]*trieNode{}}
	for _, word := range words {
		node := root
		for i, r := range []rune(word) {
			if i == maxDepth {
				node.long = true
				break
			}
			child := node.children[r]
			if child == nil {
				child = &trieNode{children: map[rune]*trieNode{}}
				node.children[r] = child
			}
			node = child
		}
		node.terminal = node.terminal || !node.long
	}
	return root
}

// keys returns the letters that follow, in order, and the same ones to be
// written in a class of characters.
func (n *trieNode) keys() ([]rune, string) {
	keys := slices.Sorted(maps.Keys(n.children))
	var class strings.Builder
	for _, r := range keys {
		class.WriteString(classRune(r))
	}
	return keys, class.String()
}

func renderNot(node *trieNode, root bool) string {
	var alternatives []string
	keys, class := node.keys()
	if len(keys) == 0 {
		alternatives = append(alternatives, ".+")
	} else {
		alternatives = append(alternatives, "[^"+class+"]"+".*")
		for _, r := range keys {
			if child := node.children[r]; !child.long {
				alternatives = append(alternatives, litRune(r)+"(?:"+renderNot(child, false)+")")
			}
		}
	}
	expr := strings.Join(alternatives, "|")
	if len(alternatives) > 1 {
		expr = "(?:" + expr + ")"
	}
	if !root && !node.terminal {
		return "(?:" + expr + ")?"
	}
	return expr
}

func notWord(word string) string { return notAny([]string{word}) }

func regexRule(words []string) string {
	return "command(regex:" + strings.Join(words, " ") + ")"
}

// matchForbid reports whether a command matches a command pattern of the
// project, where * is any text and a * at the end is free.
func matchForbid(pattern, command string) bool {
	end := ""
	if rest, ok := strings.CutSuffix(pattern, " *"); ok {
		pattern, end = rest, "( .*)?"
	}
	ok, _ := regexp.MatchString("(?s)^"+strings.ReplaceAll(regexp.QuoteMeta(pattern), `\*`, ".*")+end+"$", command)
	return ok
}

// approvedPart is one simple command that the user approved.
type approvedPart struct {
	text   string
	tokens []string
}

func approvedParts(in agent.Invocation) []approvedPart {
	var list []approvedPart
	seen := map[string]bool{}
	add := func(text string) {
		text = strings.TrimSpace(text)
		if text == "" || seen[text] {
			return
		}
		seen[text] = true
		list = append(list, approvedPart{text, tokenize(text)})
	}
	for _, c := range in.Commands {
		parts := c.Parts
		if len(parts) == 0 && c.Command != "" {
			parts = shell.Segments(c.Command)
		}
		for _, p := range parts {
			add(p)
		}
	}
	return list
}

// splitForbid returns the words of a forbid pattern, whether * appears anywhere
// except at its end, and whether a * at the end was attached to the last word.
func splitForbid(pattern string) (tokens []string, internal, attached bool) {
	p := pattern
	if strings.HasSuffix(p, "*") {
		p = strings.TrimSuffix(p, "*")
		if p != "" && !strings.HasSuffix(p, " ") {
			attached = true
		} else {
			p = strings.TrimRight(p, " ")
		}
	}
	internal = strings.Contains(p, "*")
	tokens = tokenize(p)
	if attached && len(tokens) > 0 {
		tokens[len(tokens)-1] += "*"
	}
	return tokens, internal, attached
}

// maxForbidExtraWords is how many words all the * of one pattern may cover
// together beyond the words they already share with the pattern's literals.
const maxForbidExtraWords = 6

// tokenExpansions writes a pattern token that may contain * for a given number
// of words it covers. A * is any text, also several words, and may be inside a
// word. Each literal part is placed in the word it covers, in order.
func tokenExpansions(tok string, words int) [][]string {
	parts := strings.Split(tok, "*")
	if len(parts) == 1 {
		if words != 1 {
			return nil
		}
		return [][]string{{escapeToken(tok)}}
	}
	last := len(parts) - 1
	type segment struct {
		index int
		text  string
	}
	var segments []segment
	for i, part := range parts {
		if part != "" {
			segments = append(segments, segment{i, part})
		}
	}
	if len(segments) == 0 {
		seq := make([]string, words)
		for i := range seq {
			seq[i] = ".*"
		}
		return [][]string{seq}
	}
	var results [][]string
	assigned := make([]int, len(segments))
	var assign func(pos, minWord int)
	assign = func(pos, minWord int) {
		if pos == len(segments) {
			byWord := make([][]int, words)
			for i, word := range assigned {
				byWord[word] = append(byWord[word], i)
			}
			seq := make([]string, words)
			for w, list := range byWord {
				if len(list) == 0 {
					seq[w] = ".*"
					continue
				}
				var b strings.Builder
				if segments[list[0]].index > 0 {
					b.WriteString(".*")
				}
				for i, si := range list {
					if i > 0 {
						b.WriteString(".*")
					}
					b.WriteString(escapeToken(segments[si].text))
				}
				if segments[list[len(list)-1]].index < last {
					b.WriteString(".*")
				}
				seq[w] = b.String()
			}
			results = append(results, seq)
			return
		}
		seg := segments[pos]
		low, high := minWord, words-1
		if seg.index == 0 {
			low, high = 0, 0
		}
		if seg.index == last {
			low, high = words-1, words-1
		}
		for w := low; w <= high; w++ {
			if w < minWord {
				continue
			}
			assigned[pos] = w
			assign(pos+1, w)
		}
	}
	assign(0, 0)
	return results
}

func ruleKey(words []string) string { return strings.Join(words, "\x00") }

func ruleSubsumes(a, b []string) bool {
	if len(a) > len(b) {
		return false
	}
	for i := range a {
		if a[i] == ".*" || a[i] == b[i] {
			continue
		}
		return false
	}
	return true
}

// removeSubsumed drops duplicates and rules that a shorter or broader rule
// already asks about.
func removeSubsumed(rules [][]string) [][]string {
	seen := map[string]bool{}
	var kept [][]string
	for _, r := range rules {
		key := ruleKey(r)
		if seen[key] {
			continue
		}
		seen[key] = true
		subsumed := false
		for _, other := range rules {
			if ruleKey(other) == key || len(other) > len(r) {
				continue
			}
			if ruleSubsumes(other, r) {
				subsumed = true
				break
			}
		}
		if !subsumed {
			kept = append(kept, r)
		}
	}
	return kept
}

// expandForbid writes a pattern with * in places other than the end as rules
// over 0 to 6 extra words, sharing that budget among all its *.
func expandForbid(tokens []string) [][]string {
	var results [][]string
	var walk func(i, extraLeft int, prefix []string)
	walk = func(i, extraLeft int, prefix []string) {
		if i == len(tokens) {
			results = append(results, slices.Clone(prefix))
			return
		}
		tok := tokens[i]
		hasStar := strings.Contains(tok, "*")
		maxWords := 1
		if hasStar {
			maxWords = 1 + extraLeft
		}
		for words := 1; words <= maxWords; words++ {
			extra := 0
			if hasStar {
				extra = words - 1
			}
			for _, exp := range tokenExpansions(tok, words) {
				walk(i+1, extraLeft-extra, append(prefix, exp...))
			}
		}
	}
	walk(0, maxForbidExtraWords, nil)
	return removeSubsumed(results)
}

func ruleMatchesTokens(words, tokens []string) bool {
	if len(words) > len(tokens) {
		return false
	}
	for i, word := range words {
		re, err := compileWord(word)
		if err != nil || !re.MatchString(tokens[i]) {
			return false
		}
	}
	return true
}

// forbidRules writes the ask rules for the patterns of commands.forbid. It
// leaves a pattern out if an internal * makes it impossible to exclude an
// approved command without shadowing it.
func forbidRules(in agent.Invocation, approved []approvedPart) []string {
	var rules []string
	for _, pattern := range in.Forbid {
		trailing := strings.HasSuffix(pattern, "*")
		tokens, internal, _ := splitForbid(pattern)
		if internal {
			variants := expandForbid(tokens)
			shadowed := false
			for _, ap := range approved {
				if matchForbid(pattern, ap.text) {
					shadowed = true
					break
				}
				for _, v := range variants {
					if ruleMatchesTokens(v, ap.tokens) {
						shadowed = true
						break
					}
				}
				if shadowed {
					break
				}
			}
			if shadowed {
				continue
			}
			for _, v := range variants {
				if len(v) == 0 {
					rules = append(rules, "command(*)")
				} else {
					rules = append(rules, regexRule(v))
				}
			}
			continue
		}
		if len(tokens) == 0 {
			if len(approved) == 0 {
				rules = append(rules, "command(*)")
				continue
			}
			var protected [][]string
			for _, ap := range approved {
				protected = append(protected, ap.tokens)
			}
			rules = append(rules, protectedRules(nil, protected, 0)...)
			continue
		}
		var words []string
		var matchers []*regexp.Regexp
		for _, tok := range tokens {
			word := globToken(tok)
			re, err := compileWord(word)
			if err != nil {
				continue
			}
			words = append(words, word)
			matchers = append(matchers, re)
		}
		if len(words) == 0 {
			continue
		}
		var protected [][]string
		for _, ap := range approved {
			if len(ap.tokens) < len(matchers) {
				continue
			}
			matches := true
			for i, re := range matchers {
				if !re.MatchString(ap.tokens[i]) {
					matches = false
					break
				}
			}
			if matches {
				protected = append(protected, ap.tokens)
			}
		}
		if len(protected) == 0 {
			rules = append(rules, regexRule(words))
			continue
		}
		if !trailing {
			// The pattern forbids only its exact words. An ask rule for those
			// words would also match an approved command that shares them, and
			// rules cannot end at a word, so leave the pattern out for this run.
			continue
		}
		rules = append(rules, protectedRules(words, protected, len(words))...)
	}
	return rules
}

// protectedRules writes ask rules for every command with the prefix words,
// except the approved commands and their prefixes, which an ask rule would also
// match.
func protectedRules(words []string, protected [][]string, depth int) []string {
	groups := map[string][][]string{}
	for _, tokens := range protected {
		if len(tokens) <= depth {
			continue
		}
		groups[tokens[depth]] = append(groups[tokens[depth]], tokens)
	}
	if len(groups) == 0 {
		return []string{regexRule(append(slices.Clone(words), ".*"))}
	}
	keys := slices.Sorted(maps.Keys(groups))
	rules := []string{regexRule(append(slices.Clone(words), notAny(keys)))}
	for _, key := range keys {
		rules = append(rules, protectedRules(append(slices.Clone(words), escapeToken(key)), groups[key], depth+1)...)
	}
	return rules
}

func outputOptionWord() string {
	// --o through --output, with an optional =value.
	return `--o(?:u(?:t(?:p(?:u(?:t)?)?)?)?)?(?:=.*)?`
}

func addUnique(list *[]string, seen map[string]bool, rule string) {
	if rule == "" || seen[rule] {
		return
	}
	seen[rule] = true
	*list = append(*list, rule)
}

// buildPermissions returns the rules that Haro writes for one run.
func buildPermissions(in agent.Invocation) (permissions, error) {
	if err := validateAllow(in.Allow); err != nil {
		return permissions{}, err
	}
	allow, ask := []string{}, []string{}
	allowSeen, askSeen := map[string]bool{}, map[string]bool{}
	addAllow := func(rule string) { addUnique(&allow, allowSeen, rule) }
	addAsk := func(rule string) { addUnique(&ask, askSeen, rule) }
	approved := approvedParts(in)
	askMatchesApproved := func(words []string) bool {
		for _, ap := range approved {
			if ruleMatchesTokens(words, ap.tokens) {
				return true
			}
		}
		return false
	}

	var projectCommandPatterns []tokenPattern
	addPaths := func(write bool) {
		if in.Worktree != "" {
			addAllow("read_file(" + in.Worktree + ")")
			if write {
				addAllow("write_file(" + in.Worktree + ")")
			}
		}
		for _, a := range in.Places() {
			for _, p := range a.Paths() {
				if p == "" {
					continue
				}
				addAllow("read_file(" + p + ")")
				if write && a.Mode == agent.Write {
					addAllow("write_file(" + p + ")")
				}
			}
		}
	}
	for _, text := range in.Allow {
		kind, target, wrapped, _ := parseRule(text)
		if !wrapped || target == "*" {
			switch kind {
			case "read_file":
				addPaths(false)
				continue
			case "write_file":
				addPaths(true)
				continue
			}
		}
		addAllow(text)
		if kind == "command" {
			pattern, err := commandPattern(target)
			if err != nil {
				return permissions{}, err
			}
			projectCommandPatterns = append(projectCommandPatterns, pattern)
		}
	}

	git := Adapter{}.Git(in)
	if slices.Equal(git, []string{agent.GitAll}) {
		addAllow("command(git)")
		pattern, _ := commandPattern("git")
		projectCommandPatterns = append(projectCommandPatterns, pattern)
	} else {
		for _, sub := range git {
			addAllow("command(git " + sub + ")")
			pattern, _ := commandPattern("git " + sub)
			projectCommandPatterns = append(projectCommandPatterns, pattern)
		}
		var approvedGit []approvedPart
		for _, ap := range approved {
			if len(ap.tokens) >= 2 && ap.tokens[0] == "git" && !slices.Contains(git, ap.tokens[1]) {
				approvedGit = append(approvedGit, ap)
			}
		}
		if len(approvedGit) == 0 {
			if len(git) == 0 {
				addAsk(regexRule([]string{"git", ".*"}))
			} else {
				addAsk(regexRule([]string{"git", notAny(git)}))
			}
		} else {
			groups := map[string][][]string{}
			var seconds []string
			for _, ap := range approvedGit {
				s := ap.tokens[1]
				if _, ok := groups[s]; !ok {
					seconds = append(seconds, s)
				}
				groups[s] = append(groups[s], ap.tokens)
			}
			addAsk(regexRule([]string{"git", notAny(slices.Concat(git, seconds))}))
			for _, s := range slices.Sorted(maps.Keys(groups)) {
				for _, rule := range protectedRules([]string{"git", escapeToken(s)}, groups[s], 2) {
					addAsk(rule)
				}
			}
		}
		opt := outputOptionWord()
		for pos := 1; pos <= 6; pos++ {
			words := []string{"git"}
			for i := 1; i < pos; i++ {
				words = append(words, ".*")
			}
			words = append(words, opt)
			if !askMatchesApproved(words) {
				addAsk(regexRule(words))
			}
		}
	}

	if in.AnyCommand {
		addAllow("command(*)")
	}

	if in.Worktree != "" {
		addAllow("read_file(" + in.Worktree + ")")
		addAllow("write_file(" + in.Worktree + ")")
	}
	for _, a := range in.Places() {
		for _, p := range a.Paths() {
			if p == "" {
				continue
			}
			addAllow("read_file(" + p + ")")
			if a.Mode == agent.Write {
				addAllow("write_file(" + p + ")")
			}
		}
	}

	// An ask rule for a longer form must not cover another approved command or
	// a command that the project allows by name.
	allowsLonger := func(part approvedPart) bool {
		for _, other := range approved {
			if len(other.tokens) > len(part.tokens) && slices.Equal(part.tokens, other.tokens[:len(part.tokens)]) {
				return true
			}
		}
		for _, p := range projectCommandPatterns {
			if p.allowsLonger(part.tokens) {
				return true
			}
		}
		return false
	}
	for _, part := range approved {
		literal := make([]string, 0, len(part.tokens))
		for _, tok := range part.tokens {
			literal = append(literal, escapeToken(tok))
		}
		if strings.Contains(part.text, "*") {
			// A plain rule would read * as a wildcard and allow more than the
			// exact text the user approved.
			addAllow(regexRule(literal))
		} else {
			addAllow("command(" + part.text + ")")
		}
		if in.AnyCommand || allowsLonger(part) {
			continue
		}
		words := append(slices.Clone(literal), ".*")
		addAsk(regexRule(words))
	}

	for _, r := range approvedLineRules(in) {
		addAllow(r)
	}
	for _, r := range forbidRules(in, approved) {
		addAsk(r)
	}
	for _, r := range lineRules(in, git, approved) {
		addAsk(r)
	}

	if in.Checkout != "" {
		for _, r := range []struct{ kind, mode string }{{"read_file", agent.Read}, {"write_file", agent.Write}} {
			if !slices.ContainsFunc(in.Access, func(a agent.Access) bool {
				return (a.Mode == agent.Write || r.mode == agent.Read) && slices.ContainsFunc(a.Paths(), func(p string) bool {
					return contains(in.Checkout, p) || contains(p, in.Checkout)
				})
			}) {
				addAsk(r.kind + "(" + in.Checkout + ")")
			}
		}
	}
	return permissions{Allow: allow, Ask: ask, Deny: []string{}}, nil
}

func contains(dir, path string) bool {
	if dir == "" || path == "" {
		return false
	}
	rel, err := filepath.Rel(dir, path)
	return err == nil && filepath.IsLocal(rel)
}
