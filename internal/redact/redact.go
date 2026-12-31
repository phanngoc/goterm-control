// Package redact takes credentials out of text that is about to be logged or
// shown: a program's log lines, above all, which carry whatever a library
// chose to print — a failed Telegram poll prints its URL, and the URL is the
// bot's token.
package redact

import (
	"io"
	"regexp"
)

const mask = "‹ẩn›"

var rules = []struct {
	re   *regexp.Regexp
	with string
}{
	// Telegram: api.telegram.org/bot<id>:<token>/method, or the bare token.
	{regexp.MustCompile(`\b(bot)?\d{6,12}:[A-Za-z0-9_-]{30,}`), "${1}" + mask},
	{regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----[\s\S]*?(-----END [A-Z ]*PRIVATE KEY-----|$)`), mask},
	{regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]*`), mask},
	{regexp.MustCompile(`\b(sk|pk|rk|whsec|ghp|gho|ghs|ghu|github_pat|glpat|xox[a-z]|re|cfut|cfat|shpat)[-_][A-Za-z0-9_-]{16,}`), "${1}_" + mask},
	{regexp.MustCompile(`\b(AKIA|ASIA)[A-Z0-9]{16}\b`), mask},
	{regexp.MustCompile(`\bAIza[A-Za-z0-9_-]{30,}`), mask},
	{regexp.MustCompile(`(?i)\b(bearer|basic)\s+[A-Za-z0-9._~+/=-]{12,}`), "${1} " + mask},
	// scheme://user:password@host
	{regexp.MustCompile(`([a-z][a-z0-9+.-]*://[^\s:/@]*:)[^\s/@]+@`), "${1}" + mask + "@"},
	// token=…, "api_key": "…", PASSWORD: …, X-Api-Key: …
	{regexp.MustCompile(`(?i)([a-z0-9_-]*(?:token|secret|password|passwd|api[_-]?key|access[_-]?key|private[_-]?key|authorization|cookie|signature)"?\s*[=:]\s*"?)([^\s"'&,;}\\]{6,})`), "${1}" + mask},
}

// Text is s with the credentials it recognises masked. It knows shapes, not
// values: a secret with no telling shape or name passes through.
func Text(s string) string {
	for _, r := range rules {
		s = r.re.ReplaceAllString(s, r.with)
	}
	return s
}

// Writer masks each write before passing it on. For a logger, which writes a
// line at a time; a secret split across two writes would pass.
func Writer(w io.Writer) io.Writer { return writer{w} }

type writer struct{ w io.Writer }

func (r writer) Write(p []byte) (int, error) {
	if _, err := io.WriteString(r.w, Text(string(p))); err != nil {
		return 0, err
	}
	return len(p), nil
}
