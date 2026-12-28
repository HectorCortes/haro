package antigravity

import (
	"encoding/json"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/HectorCortes/haro/internal/agent/shell"
)

// Simulate answers what a CLI that follows the rules in settings would do with
// a command or a file action: "allow", "ask" or "deny". It is used by tests to
// check the rules Haro writes.
func Simulate(settings, kind, target string) string {
	var cfg struct {
		Permissions struct {
			Allow []string `json:"allow"`
			Ask   []string `json:"ask"`
			Deny  []string `json:"deny"`
		} `json:"permissions"`
	}
	if json.Unmarshal([]byte(settings), &cfg) != nil {
		return "ask"
	}
	if kind == "command" {
		parts := shell.Segments(target)
		if len(parts) == 0 {
			parts = []string{target}
		}
		worst := "allow"
		whole := redirects(target) && (len(parts) > 1 || strings.HasPrefix(target, "("))
		if whole {
			parts = []string{target}
		}
		for _, part := range parts {
			tokens := tokenize(part)
			if whole {
				tokens = []string{target}
			}
			decision := decide(cfg.Permissions.Allow, cfg.Permissions.Ask, cfg.Permissions.Deny, func(rule string) bool {
				k, t, ok := ruleTarget(rule)
				return ok && k == "command" && matchCommandTarget(t, tokens)
			})
			if decision == "deny" {
				return "deny"
			}
			if decision == "ask" {
				worst = "ask"
			}
		}
		return worst
	}
	ruleKind := kind
	if ruleKind == "edit_file" {
		ruleKind = "write_file"
	}
	return decide(cfg.Permissions.Allow, cfg.Permissions.Ask, cfg.Permissions.Deny, func(rule string) bool {
		k, t, ok := ruleTarget(rule)
		return ok && k == ruleKind && matchFileTarget(t, target)
	})
}

// redirects reports whether a line has < or > outside quotes. The real CLI does
// not separate a line that joins commands and redirects: it compares the whole
// line as a single word.
func redirects(line string) bool {
	var quote byte
	for i := 0; i < len(line); i++ {
		switch c := line[i]; {
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '\\':
			i++
		case c == '\'' || c == '"' || c == '`':
			quote = c
		case c == '<' || c == '>':
			return true
		}
	}
	return false
}

func decide(allow, ask, deny []string, matches func(string) bool) string {
	for _, r := range deny {
		if matches(r) {
			return "deny"
		}
	}
	for _, r := range ask {
		if matches(r) {
			return "ask"
		}
	}
	for _, r := range allow {
		if matches(r) {
			return "allow"
		}
	}
	return "ask"
}

func ruleTarget(rule string) (kind, target string, ok bool) {
	i := strings.IndexByte(rule, '(')
	if i <= 0 || !strings.HasSuffix(rule, ")") {
		return "", "", false
	}
	kind, target = rule[:i], rule[i+1:len(rule)-1]
	if !slicesContains(validKinds, kind) || target == "" {
		return "", "", false
	}
	return kind, target, true
}

func slicesContains(list []string, value string) bool {
	for _, v := range list {
		if v == value {
			return true
		}
	}
	return false
}

func matchCommandTarget(target string, tokens []string) bool {
	if target == "*" {
		return true
	}
	if rest, ok := strings.CutPrefix(target, "regex:"); ok {
		words := strings.Fields(rest)
		if len(words) == 0 || len(words) > len(tokens) {
			return false
		}
		compiled := make([]*regexp.Regexp, 0, len(words))
		for _, w := range words {
			re, err := compileWord(w)
			if err != nil {
				return false // an invalid rule is ignored
			}
			compiled = append(compiled, re)
		}
		for i, re := range compiled {
			// The last word of a rule is also compared with the rest of the command.
			last := i == len(compiled)-1 && re.MatchString(strings.Join(tokens[i:], " "))
			if !last && !re.MatchString(tokens[i]) {
				return false
			}
		}
		return true
	}
	words := tokenize(target)
	if len(words) == 0 || len(words) > len(tokens) {
		return false
	}
	for i, w := range words {
		if w != "*" && w != tokens[i] {
			return false
		}
	}
	return true
}

func matchFileTarget(target, path string) bool {
	if target == "*" {
		return true
	}
	t := filepath.Clean(target)
	p := filepath.Clean(path)
	if p == t {
		return true
	}
	sep := string(filepath.Separator)
	t = strings.TrimRight(t, sep)
	if t == "" {
		t = sep
	}
	return strings.HasPrefix(p, t+sep)
}
