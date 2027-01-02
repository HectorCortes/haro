// Package config reads the project configuration in .haro/config.yaml.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/HectorCortes/haro/internal/agent"
)

// Version is the only supported configuration version.
const Version = 1

// DefaultStopSilentAfterSeconds is the agent silence limit for an omitted setting.
const DefaultStopSilentAfterSeconds = 1200

// Harness configures one agent CLI.
type Harness struct {
	Binary string            `yaml:"binary"`
	Agent  string            `yaml:"agent"`
	Allow  []string          `yaml:"allow"`
	Git    Git               `yaml:"git"`
	Env    map[string]string `yaml:"env"`
	// Optional lists tools, by name or pattern, whose denial is recorded but
	// does not fail a step.
	Optional      []string `yaml:"optional"`
	PersonalSetup *bool    `yaml:"personal_setup"`
}

// NoPersonalSetup reports whether the project opts out of personal setup.
func (h Harness) NoPersonalSetup() bool {
	return h.PersonalSetup != nil && !*h.PersonalSetup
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
		case agent.GitReadMode:
			*g = Git{agent.GitReadMode}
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

// Commands says which shell commands the agents can run.
type Commands struct {
	// Allow is "all", or "" to ask about the ones that nothing else allows.
	Allow string `yaml:"allow"`
	// Forbid lists the ones that always need the user, as patterns with *. With
	// Allow, nil means DefaultForbid.
	Forbid []string `yaml:"forbid"`
}

// DefaultForbid are commands whose effects leave the computer.
var DefaultForbid = []string{"git push *", "gh pr merge *", "gh release *", "gh repo *", "npm publish *"}

// Worktree configures how each execution's folder is prepared.
type Worktree struct {
	// Copy lists git-ignored files to copy from the main checkout.
	Copy []string `yaml:"copy"`
	// Setup lists commands to run once in a new worktree.
	Setup []string `yaml:"setup"`
	// Ignore lists paths that are never committed.
	Ignore []string `yaml:"ignore"`
}

// Prices maps a model id to its list price, in USD per million tokens.
type Prices map[string]agent.Price

// UnmarshalYAML rejects an entry without rates: yaml would leave it at zero.
func (p *Prices) UnmarshalYAML(n *yaml.Node) error {
	var entries map[string]yaml.Node
	if err := n.Decode(&entries); err != nil {
		return err
	}
	*p = Prices{}
	for model, entry := range entries {
		var price *agent.Price
		if err := entry.Decode(&price); err != nil {
			return fmt.Errorf("prices.%s: %w", model, err)
		}
		if price == nil {
			return fmt.Errorf("prices.%s: price needs input, output and cache_read", model)
		}
		(*p)[model] = *price
	}
	return nil
}

func deref(rate *float64) float64 {
	if rate == nil {
		return 0
	}
	return *rate
}

// Config is the project configuration.
type Config struct {
	Version   int                `yaml:"version"`
	Harnesses map[string]Harness `yaml:"harnesses"`
	Commands  Commands           `yaml:"commands"`
	Worktree  Worktree           `yaml:"worktree"`
	// ShowUsage adds what a step used to the answer of the command that ends it.
	ShowUsage bool `yaml:"show_usage"`
	// MaxParallel is how many read-only steps of one execution can run at once.
	MaxParallel int `yaml:"max_parallel"`
	// StopSilentAfterSeconds is zero when silence should only be reported.
	StopSilentAfterSeconds int `yaml:"stop_silent_after_seconds"`
	// Prices replaces or adds the list prices of models, in USD per million
	// tokens, on top of the ones Haro includes.
	Prices Prices `yaml:"prices"`
}

// Load reads and validates the configuration under root.
func Load(root string) (*Config, error) {
	data, err := os.ReadFile(filepath.Join(root, ".haro", "config.yaml"))
	if err != nil {
		return nil, err
	}
	c := Config{MaxParallel: 2, StopSilentAfterSeconds: DefaultStopSilentAfterSeconds}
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
	if c.MaxParallel < 1 {
		return nil, fmt.Errorf(".haro/config.yaml: max_parallel must be at least 1, found %d", c.MaxParallel)
	}
	if n := c.StopSilentAfterSeconds; n < 0 || int64(n) > math.MaxInt64/int64(time.Second) {
		return nil, fmt.Errorf(".haro/config.yaml: stop_silent_after_seconds is out of range: %d", n)
	}
	for model, price := range c.Prices {
		for _, rate := range []struct {
			name  string
			value float64
		}{{"input", price.Input}, {"output", price.Output}, {"cache_read", price.CacheRead}, {"cache_write", deref(price.CacheWrite)}} {
			if rate.value < 0 || math.IsNaN(rate.value) || math.IsInf(rate.value, 0) {
				return nil, fmt.Errorf(".haro/config.yaml: prices.%s.%s must be a finite number of at least 0", model, rate.name)
			}
		}
	}
	if c.Commands.Allow != "" && c.Commands.Allow != "all" {
		return nil, fmt.Errorf(".haro/config.yaml: commands.allow must be all, or not be there, found %q", c.Commands.Allow)
	}
	for _, p := range c.Commands.Forbid {
		if strings.TrimSpace(p) != p || p == "" {
			return nil, fmt.Errorf(".haro/config.yaml: commands.forbid: invalid pattern %q", p)
		}
	}
	if c.Commands.Allow != "" && c.Commands.Forbid == nil {
		c.Commands.Forbid = slices.Clone(DefaultForbid)
	}
	for field, paths := range map[string][]string{"copy": c.Worktree.Copy, "ignore": c.Worktree.Ignore} {
		for _, p := range paths {
			if !filepath.IsLocal(filepath.FromSlash(p)) || filepath.Clean(p) == "." {
				return nil, fmt.Errorf(".haro/config.yaml: worktree.%s: %q must be a path inside the repository", field, p)
			}
		}
	}
	for i, p := range c.Worktree.Ignore {
		c.Worktree.Ignore[i] = filepath.ToSlash(filepath.Clean(p))
	}
	return &c, nil
}
