package redact

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestText(t *testing.T) {
	for in, want := range map[string]string{
		"Authorization: Bearer abcdefgh1234": "Authorization: Bearer ***",
		`{"api_key": "abcdef123456"}`:        `{"api_key": "***"}`,
		"DB_PASSWORD=hunter22 next":          "DB_PASSWORD=*** next",
		"key sk-ant-REDACTED":                "key ***",
		"the token count is 12":              "the token count is 12",
	} {
		if got := Text(in); got != want {
			t.Errorf("Text(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestVisibleIsBoundedAndValid(t *testing.T) {
	got := Visible(strings.Repeat("ñ", VisibleLimit))
	if len(got) > VisibleLimit || !utf8.ValidString(got) || !strings.HasSuffix(got, notice) {
		t.Fatalf("bad bound: %d bytes", len(got))
	}
}
