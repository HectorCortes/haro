package agent

import (
	"io"
	"regexp"
	"strconv"
	"strings"
)

// Examiner offers local CLI diagnostics without making an agent request.
type Examiner interface {
	Examine(CLIQuery) (Condition, error)
}

type CLIQuery struct {
	Run func(env map[string]string, args []string, talk func(io.Reader, io.Writer) ([]byte, error)) ([]byte, error)
	Env map[string]string
}

type Condition struct {
	Version  string
	Unusable string
	SignedIn *bool
	Do       string
}

var cliVersion = regexp.MustCompile(`\b[0-9]+\.[0-9]+\.[0-9]+\b`)

// Versions declares the CLI's required and last tested versions.
type Versions struct{ Minimum, Tested string }

// FindVersion extracts only a numeric version from CLI output.
func FindVersion(text string) string { return cliVersion.FindString(text) }

// VersionAtLeast compares the three numeric components of a parsed version.
func VersionAtLeast(version, minimum string) bool {
	have, need := FindVersion(version), FindVersion(minimum)
	if have == "" || need == "" {
		return false
	}
	parts := strings.Split(need, ".")
	for i, part := range strings.Split(have, ".") {
		a, err := strconv.Atoi(part)
		b, otherErr := strconv.Atoi(parts[i])
		if err != nil || otherErr != nil {
			return false
		}
		if a != b {
			return a > b
		}
	}
	return true
}

// Version identifies a CLI without passing its raw output to the report.
func (q CLIQuery) Version() (Condition, error) {
	out, err := q.Run(nil, []string{"--version"}, nil)
	if err != nil {
		return Condition{}, err
	}
	return Condition{Version: FindVersion(string(out))}, nil
}
