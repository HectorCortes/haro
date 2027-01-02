package claude

import (
	"slices"
	"testing"
)

func TestAccountEnv(t *testing.T) {
	env := []string{
		"CLAUDE_CONFIG_DIR=/main",
		"CLAUDE_CODE_USER_EMAIL=main@example.invalid",
		"claude_code_account_email=main@example.invalid",
		"ANTHROPIC_EMAIL=main@example.invalid",
		"OTHER_SETTING=keep",
	}
	adapter := Adapter{}
	if got := adapter.AccountEnv(env, "/work"); !slices.Equal(got, []string{"OTHER_SETTING=keep", "CLAUDE_CONFIG_DIR=/work"}) {
		t.Errorf("additional account environment: %v", got)
	}
	if got := adapter.AccountEnv(env, ""); !slices.Equal(env, got) || len(env) != 5 || env[0] != "CLAUDE_CONFIG_DIR=/main" {
		t.Errorf("main account environment changed: %v", got)
	}
}
