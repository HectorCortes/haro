// Package redact removes credentials from text that Haro shows or stores as
// evidence, and bounds its size.
package redact

import (
	"regexp"
	"strings"
	"unicode/utf8"
)

// VisibleLimit bounds the text shown for one attempt.
const VisibleLimit = 16 * 1024

const notice = "\n[truncated]"

var rules = []struct {
	re   *regexp.Regexp
	with string
}{
	{regexp.MustCompile(`(?i)\b(bearer|basic)\s+[A-Za-z0-9+/=_.\-]{8,}`), "$1 ***"},
	{regexp.MustCompile(`\bsk-[A-Za-z0-9_\-]{10,}`), "***"},
	{regexp.MustCompile(`\bgh[pousr]_[A-Za-z0-9]{10,}`), "***"},
	{regexp.MustCompile(`\bgithub_pat_[A-Za-z0-9_]{10,}`), "***"},
	{regexp.MustCompile(`\bAKIA[A-Z0-9]{16}\b`), "***"},
	{regexp.MustCompile(`(?i)\b([a-z0-9_\-]*(?:token|secret|api[_-]?key|password|passwd))(["']?\s*[:=]\s*["']?)([^\s"',;]{6,})`), "$1$2***"},
}

// Text replaces credentials in s.
func Text(s string) string {
	for _, r := range rules {
		s = r.re.ReplaceAllString(s, r.with)
	}
	return s
}

// Visible replaces credentials in s and bounds it to VisibleLimit.
func Visible(s string) string { return Bound(Text(s), VisibleLimit) }

// Bound cuts s to at most limit bytes, on a character boundary, and says so.
func Bound(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	cut := s[:max(0, limit-len(notice))]
	for len(cut) > 0 && !utf8.ValidString(cut[max(0, len(cut)-utf8.UTFMax):]) {
		if r, _ := utf8.DecodeLastRuneInString(cut); r != utf8.RuneError {
			break
		}
		cut = cut[:len(cut)-1]
	}
	return strings.ToValidUTF8(cut, "") + notice
}
