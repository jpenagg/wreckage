package redact

import (
	"regexp"
	"strings"
)

var (
	// Matches Bearer tokens, JWTs, AWS access keys, Stripe keys, GitHub tokens, Slack tokens.
	reBearer   = regexp.MustCompile(`(?i)(authorization\s*[:=]\s*bearer\s+|bearer\s+)[A-Za-z0-9._\-+/=]{12,}`)
	reJWT      = regexp.MustCompile(`\beyJ[A-Za-z0-9_\-]{10,}\.[A-Za-z0-9_\-]{10,}\.[A-Za-z0-9_\-]{10,}\b`)
	reAWSKey   = regexp.MustCompile(`\b(?:AKIA|ASIA)[0-9A-Z]{16}\b`)
	reKnownTok = regexp.MustCompile(`\b(?:sk_live_|sk_test_|pk_live_|ghp_|gho_|ghu_|ghs_|xoxb-|xoxp-|glpat-)[A-Za-z0-9_\-]{10,}\b`)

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
	if strings.Contains(s, "eyJ") {
		s = reJWT.ReplaceAllString(s, "[REDACTED_JWT]")
	}
	if strings.Contains(s, "earer") || strings.Contains(s, "EARER") {
		s = reBearer.ReplaceAllString(s, "${1}[REDACTED]")
	}
	if strings.Contains(s, "AKIA") || strings.Contains(s, "ASIA") {
		s = reAWSKey.ReplaceAllString(s, "[REDACTED_AWS_KEY]")
	}
	s = reKnownTok.ReplaceAllString(s, "[REDACTED_TOKEN]")
	if strings.Contains(s, "://") && strings.Contains(s, "@") {
		s = reURLCreds.ReplaceAllString(s, "${1}[REDACTED]${3}")
	}
	if strings.ContainsAny(s, ":=") {
		s = reKVSecret.ReplaceAllStringFunc(s, func(match string) string {
			sub := reKVSecret.FindStringSubmatch(match)
			if len(sub) != 4 {
				return match
			}
			// Avoid scrubbing already masked placeholders or normal English error prose (e.g. "token: unexpected status").
			val := strings.TrimSpace(sub[2])
			if strings.HasPrefix(val, "[REDACTED") || val == "••••••••" {
				return match
			}
			if _, isProse := nonSecretProseWords[strings.ToLower(val)]; isProse {
				return match
			}
			return sub[1] + "[REDACTED]" + sub[3]
		})
	}
	return s
}
