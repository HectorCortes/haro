package opencode

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"unicode"

	"github.com/HectorCortes/haro/internal/agent"
)

const quotaKey = "HARO_KEY_OPENCODE_GO"

func goKey() (string, error) {
	if key := strings.TrimSpace(os.Getenv(quotaKey)); key != "" {
		return key, nil
	}
	config := os.Getenv("XDG_CONFIG_HOME")
	if !filepath.IsAbs(config) {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", agent.NewQuotaError("no_key", "Haro cannot find your home folder to look for haro/opencode-go.key. Set HOME, or HARO_KEY_OPENCODE_GO.")
		}
		config = filepath.Join(home, ".config")
	}
	path := filepath.Join(config, "haro", "opencode-go.key")
	unreadable := agent.NewQuotaError("key_unusable", "Haro cannot read "+path+". Check its owner and permissions.")
	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", agent.NewQuotaError("no_key", "Save the OpenCode Go key in "+path+", with permissions 600, or set HARO_KEY_OPENCODE_GO in the environment that starts Haro.")
	}
	if err != nil {
		return "", unreadable
	}
	if err := checkKeyFile(path, info); err != nil {
		return "", err
	}
	file, err := os.Open(path)
	if err != nil {
		return "", unreadable
	}
	defer func() { _ = file.Close() }()
	info, err = file.Stat()
	if err != nil {
		return "", unreadable
	}
	if err := checkKeyFile(path, info); err != nil {
		return "", err
	}
	const maxKey = 4 << 10
	data, err := io.ReadAll(io.LimitReader(file, maxKey+1))
	if err != nil {
		return "", unreadable
	}
	key := strings.TrimSpace(string(data))
	if len(data) > maxKey || strings.ContainsFunc(key, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r)
	}) {
		return "", agent.NewQuotaError("key_unusable", path+" does not hold one key on one line.")
	}
	if key == "" {
		return "", agent.NewQuotaError("no_key", path+" is empty. Save the OpenCode Go key in it, or set HARO_KEY_OPENCODE_GO.")
	}
	return key, nil
}

func checkKeyFile(path string, info os.FileInfo) error {
	if !info.Mode().IsRegular() {
		return agent.NewQuotaError("key_unusable", path+" is not a file.")
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&0o044 != 0 {
		quoted := "'" + strings.ReplaceAll(path, "'", "'\\''") + "'"
		return agent.NewQuotaError("key_unusable", "Other users can read "+path+", so Haro does not use it. Run: chmod 600 "+quoted)
	}
	return nil
}
