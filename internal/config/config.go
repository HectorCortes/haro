// Package config reads the project configuration in .haro/config.yaml.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/HectorCortes/haro/internal/agent"
)

// Version is the only supported configuration version.
const Version = 1

// Harness configures one agent CLI.
type Harness struct {
	Binary string            `yaml:"binary"`
	Agent  string            `yaml:"agent"`
	Allow  []string          `yaml:"allow"`
	Git    Git               `yaml:"git"`
	Env    map[string]string `yaml:"env"`
	// Optional lists tools, by name or pattern, whose denial is recorded but
	// does not fail a step.
	Optional []string `yaml:"optional"`
}

// Git lists the git commands an agent may use. In the configuration it is a
// list, or one of the words read, all and none. It is nil when it is not set.
type Git []string

var gitCommand = regexp.MustCompile(`^[a-z][a-z-]*$`)

// UnmarshalYAML implements yaml.Unmarshaler.
func (g *Git) UnmarshalYAML(n *yaml.Node) error {
	invalid := errors.New("git must be read, all, none or a list of git commands such as [log, diff]")
	var list []string
	switch n.Kind {
	case yaml.ScalarNode:
		switch n.Value {
		case "read":
			*g = slices.Clone(agent.GitRead)
		case agent.GitAll:
			*g = Git{agent.GitAll}
		case "none":
			*g = Git{}
		default:
			return invalid
		}
		return nil
	case yaml.SequenceNode:
		if n.Decode(&list) != nil {
			return invalid
		}
	default:
		return invalid
	}
	for _, c := range list {
		if !gitCommand.MatchString(c) || slices.Contains([]string{"read", agent.GitAll, "none"}, c) {
			return invalid
		}
	}
	*g = append(Git{}, list...)
	return nil
}

// Worktree configures how each execution's folder is prepared.
type Worktree struct {
	// Copy lists git-ignored files to copy from the main checkout.
	Copy []string `yaml:"copy"`
	// Setup lists commands to run once in a new worktree.
	Setup []string `yaml:"setup"`
	// Ignore lists paths that are never committed.
	Ignore []string `yaml:"ignore"`
}

// Config is the project configuration.
type Config struct {
	Version   int                `yaml:"version"`
	Harnesses map[string]Harness `yaml:"harnesses"`
	Worktree  Worktree           `yaml:"worktree"`
	// ShowUsage adds what a step used to the answer of the command that ends it.
	ShowUsage bool `yaml:"show_usage"`
}

// Load reads and validates the configuration under root.
func Load(root string) (*Config, error) {
	data, err := os.ReadFile(filepath.Join(root, ".haro", "config.yaml"))
	if err != nil {
		return nil, err
	}
	var c Config
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&c); err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf(".haro/config.yaml: %w", err)
	}
	if c.Version != Version {
		return nil, fmt.Errorf(".haro/config.yaml: version must be %d, found %d", Version, c.Version)
	}
	for name, h := range c.Harnesses {
		for _, pattern := range h.Optional {
			if _, err := path.Match(pattern, ""); err != nil {
				return nil, fmt.Errorf(".haro/config.yaml: harnesses.%s.optional: invalid pattern %q", name, pattern)
			}
		}
		for _, rule := range h.Allow {
			if strings.TrimSpace(rule) == "" || strings.HasPrefix(rule, "-") {
				return nil, fmt.Errorf(".haro/config.yaml: harnesses.%s.allow: invalid rule %q", name, rule)
			}
		}
		if strings.HasPrefix(h.Agent, "-") {
			return nil, fmt.Errorf(".haro/config.yaml: harnesses.%s.agent: invalid value %q", name, h.Agent)
		}
	}
	for field, paths := range map[string][]string{"copy": c.Worktree.Copy, "ignore": c.Worktree.Ignore} {
		for _, p := range paths {
			if !filepath.IsLocal(filepath.FromSlash(p)) || filepath.Clean(p) == "." {
				return nil, fmt.Errorf(".haro/config.yaml: worktree.%s: %q must be a path inside the repository", field, p)
			}
		}
	}
	return &c, nil
}
