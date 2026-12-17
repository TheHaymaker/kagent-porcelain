package messaging

import (
	"regexp"
	"strings"
	"unicode"
)

// Credentials are kept out of the sandbox and the transcript by design (PRD
// requirement 10), but an agent can still echo one it read from a file or a
// tool's error. A chat channel is a poor place for that: messages are copied
// to phones, search indexes and compliance archives Workbench cannot reach.
// So everything the driver sends to a channel passes through Redact first.
//
// The patterns favour well-known token shapes (which have few false
// positives) and a few contextual forms (key = value, URL credentials).
// Redaction is a safety net, not the control; the control is that agents
// never hold production credentials.

type redaction struct {
	kind string
	re   *regexp.Regexp
	// group, when set, is the submatch to replace; the rest of the match
	// (a "password=" prefix, say) is kept so the sentence still reads.
	group int
	// accept, when set, must agree that the replaced text is a secret.
	accept func(string) bool
}

var redactions = []redaction{
	{kind: "private-key", re: regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----[\s\S]*?(?:-----END [A-Z0-9 ]*PRIVATE KEY-----|$)`)},
	{kind: "jwt", re: regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{8,}\.eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}`)},
	{kind: "aws-access-key", re: regexp.MustCompile(`\b(?:AKIA|ASIA|AGPA|AIDA|AROA|ANPA|ANVA|AIPA)[A-Z0-9]{16}\b`)},
	{kind: "github-token", re: regexp.MustCompile(`\b(?:gh[pousr]_[A-Za-z0-9]{36,255}|github_pat_[A-Za-z0-9_]{22,255})\b`)},
	{kind: "gitlab-token", re: regexp.MustCompile(`\bgl(?:pat|dt|rt|ptt|cbt|ft|imt|oas|soat)-[A-Za-z0-9_\-]{20,}`)},
	{kind: "slack-token", re: regexp.MustCompile(`\bxox[abposr]-[A-Za-z0-9-]{10,}`)},
	{kind: "google-api-key", re: regexp.MustCompile(`\bAIza[0-9A-Za-z_\-]{35}`)},
	{kind: "google-oauth-token", re: regexp.MustCompile(`\bya29\.[0-9A-Za-z_\-]{20,}`)},
	{kind: "anthropic-key", re: regexp.MustCompile(`\bsk-ant-[A-Za-z0-9_\-]{20,}`)},
	{kind: "openai-key", re: regexp.MustCompile(`\bsk-(?:proj-|svcacct-|admin-)?[A-Za-z0-9_\-]{20,}`)},
	{kind: "stripe-key", re: regexp.MustCompile(`\b(?:sk|rk)_(?:live|test)_[A-Za-z0-9]{16,}`)},
	{kind: "azure-storage-key", re: regexp.MustCompile(`(?i)\bAccountKey=([A-Za-z0-9+/]{40,}={0,2})`), group: 1},
	{kind: "url-credentials", re: regexp.MustCompile(`\b[a-zA-Z][a-zA-Z0-9+.\-]*://[^\s:/@]+:([^\s/@]+)@`), group: 1},
	{kind: "bearer-token", re: regexp.MustCompile(`(?i)\b(?:bearer|token)\s+([A-Za-z0-9\-._~+/]{20,}=*)`), group: 1},
	// key = value, key: value, "key": "value". The value must look like a
	// secret (no spaces, 8+ characters) so "password: required" survives.
	{kind: "secret", re: regexp.MustCompile(`(?i)\b[a-z0-9_\-]*(?:password|passwd|secret|api[_\-]?key|access[_\-]?key|private[_\-]?key|client[_\-]?secret|auth[_\-]?token|access[_\-]?token|refresh[_\-]?token)["']?\s*[:=]\s*["']?([^\s"',;]{8,})`), group: 1, accept: secretLike},
}

// secretLike tells a value from a word: "password: required" is not a
// password, "password: hunter2hunter2" and a long random string are.
func secretLike(v string) bool {
	if len(v) >= 16 {
		return true
	}
	return strings.ContainsFunc(v, func(r rune) bool { return !unicode.IsLetter(r) })
}

// Redact replaces credential-shaped substrings with a marker naming their
// kind, and reports how many it replaced.
func Redact(s string) (string, int) {
	if s == "" {
		return s, 0
	}
	n := 0
	for _, r := range redactions {
		if r.group == 0 {
			s = r.re.ReplaceAllStringFunc(s, func(string) string {
				n++
				return marker(r.kind)
			})
			continue
		}
		s = replaceGroup(s, r, &n)
	}
	return s, n
}

func marker(kind string) string { return "[redacted " + kind + "]" }

func replaceGroup(s string, r redaction, n *int) string {
	idx := r.re.FindAllStringSubmatchIndex(s, -1)
	if len(idx) == 0 {
		return s
	}
	var b strings.Builder
	last := 0
	for _, m := range idx {
		start, end := m[2*r.group], m[2*r.group+1]
		if start < 0 || strings.HasPrefix(s[start:end], "[redacted") || (r.accept != nil && !r.accept(s[start:end])) {
			continue
		}
		b.WriteString(s[last:start])
		b.WriteString(marker(r.kind))
		last = end
		*n++
	}
	b.WriteString(s[last:])
	return b.String()
}

// RedactValue redacts every string inside a JSON-like value (an A2UI
// surface, say) and returns the copy and the count.
func RedactValue(v any) (any, int) {
	switch x := v.(type) {
	case string:
		return Redact(x)
	case map[string]any:
		out := make(map[string]any, len(x))
		total := 0
		for k, val := range x {
			r, n := RedactValue(val)
			out[k] = r
			total += n
		}
		return out, total
	case []any:
		out := make([]any, len(x))
		total := 0
		for i, val := range x {
			r, n := RedactValue(val)
			out[i] = r
			total += n
		}
		return out, total
	}
	return v, 0
}
