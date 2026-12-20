package redact

import (
	"regexp"
	"strings"
)

var (
	// Matches Bearer/Basic auth headers, JWTs, PEM keys, AWS/Google/Stripe/Anthropic/OpenAI/GitHub/Slack/GitLab tokens.
	rePEM       = regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----[\s\S]*?-----END [A-Z0-9 ]*PRIVATE KEY-----`)
	reBearer    = regexp.MustCompile(`(?i)(authorization\s*[:=]\s*bearer\s+|bearer\s+)[A-Za-z0-9._\-+/=]{12,}`)
	reBasicAuth = regexp.MustCompile(`(?i)(authorization\s*[:=]\s*basic\s+)[A-Za-z0-9+/=]{8,}`)
	reJWT       = regexp.MustCompile(`\beyJ[A-Za-z0-9_\-]{10,}\.[A-Za-z0-9_\-]{10,}\.[A-Za-z0-9_\-]{10,}\b`)
	reAWSKey    = regexp.MustCompile(`\b(?:AKIA|ASIA)[0-9A-Z]{16}\b`)
	reKnownTok  = regexp.MustCompile(`\b(?:sk_live_|sk_test_|pk_live_|sk-ant-|sk-proj-|github_pat_|ghp_|gho_|ghu_|ghs_|xoxb-|xoxp-|glpat-|AIza)[A-Za-z0-9_\-]{10,}\b`)

	// Matches URL credentials like postgres://user:supersecret@db.internal:5432/app
	reURLCreds = regexp.MustCompile(`([a-zA-Z][a-zA-Z0-9+.\-]*://[^:\s/@]+:)([^@\s/]+)(@)`)

	// Matches key=value or "key":"value" for secret-looking keys in logs.
	reKVSecret = regexp.MustCompile(`(?i)(\b(?:password|passwd|pwd|secret|api[_-]?key|access[_-]?key|auth[_-]?token|private[_-]?key|client[_-]?secret|token)\b\s*[:=]\s*["']?)([^\s"',;}{]{4,})(["']?)`)
)

var nonSecretProseWords = map[string]struct{}{
	"true": {}, "false": {}, "null": {}, "none": {}, "empty": {},
	"unexpected": {}, "invalid": {}, "missing": {}, "expired": {},
	"failed": {}, "error": {}, "denied": {}, "forbidden": {},
	"required": {}, "unknown": {}, "unauthorized": {}, "unavailable": {},
}

// Scrub replaces secret tokens, credentials, and password key-value pairs with [REDACTED]
// so logs and triage bundles are safe to save to disk or send to an external AI agent.
func Scrub(input string) string {
	if input == "" {
		return input
	}
	s := input
	if strings.Contains(s, "PRIVATE KEY-----") {
		s = rePEM.ReplaceAllString(s, "[REDACTED_PRIVATE_KEY]")
	}
	if strings.Contains(s, "eyJ") {
		s = reJWT.ReplaceAllString(s, "[REDACTED_JWT]")
	}
	if containsFoldASCII(s, "bearer") {
		s = reBearer.ReplaceAllString(s, "${1}[REDACTED]")
	}
	if containsFoldASCII(s, "basic") {
		s = reBasicAuth.ReplaceAllString(s, "${1}[REDACTED]")
	}
	if strings.Contains(s, "AKIA") || strings.Contains(s, "ASIA") {
		s = reAWSKey.ReplaceAllString(s, "[REDACTED_AWS_KEY]")
	}
	s = reKnownTok.ReplaceAllString(s, "[REDACTED_TOKEN]")
	if strings.Contains(s, "://") && strings.Contains(s, "@") {
		s = reURLCreds.ReplaceAllString(s, "${1}[REDACTED]${3}")
	}
	if strings.ContainsAny(s, ":=") {
		s = scrubKVSecrets(s)
	}
	return s
}

func scrubKVSecrets(s string) string {
	matches := reKVSecret.FindAllStringSubmatchIndex(s, -1)
	if len(matches) == 0 {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	last := 0
	for _, m := range matches {
		b.WriteString(s[last:m[0]])
		val := strings.TrimSpace(s[m[4]:m[5]])
		if strings.HasPrefix(val, "[REDACTED") || val == "••••••••" || isNonSecretProse(val) {
			b.WriteString(s[m[0]:m[1]])
		} else {
			b.WriteString(s[m[2]:m[3]])
			b.WriteString("[REDACTED]")
			b.WriteString(s[m[6]:m[7]])
		}
		last = m[1]
	}
	b.WriteString(s[last:])
	return b.String()
}

func isNonSecretProse(val string) bool {
	_, ok := nonSecretProseWords[strings.ToLower(val)]
	return ok
}

// containsFoldASCII reports whether s contains ASCII needle (lowercase) case-insensitively without allocating.
func containsFoldASCII(s, needle string) bool {
	n := len(needle)
	if n == 0 || len(s) < n {
		return false
	}
	for i := 0; i <= len(s)-n; i++ {
		matched := true
		for j := 0; j < n; j++ {
			c := s[i+j]
			if c >= 'A' && c <= 'Z' {
				c += 'a' - 'A'
			}
			if c != needle[j] {
				matched = false
				break
			}
		}
		if matched {
			return true
		}
	}
	return false
}
