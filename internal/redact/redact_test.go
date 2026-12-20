package redact

import (
	"strings"
	"testing"
)

func TestScrubRedactsCommonSecretsInLogs(t *testing.T) {
	input := strings.Join([]string{
		`level=error msg="failed auth" Authorization: Bearer eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.abc123def456`,
		`connecting to postgres://admin:SuperSecret99@db.prod.internal:5432/payments`,
		`stripe key=sk_live_998877665544332211 aws=AKIAIOSFODNN7EXAMPLE`,
		`config password="my-db-password" api_key=abc123xyz789 normal_field=ok`,
	}, "\n")

	out := Scrub(input)

	for _, leaked := range []string{
		"eyJhbGciOiJIUzI1NiJ9",
		"SuperSecret99",
		"sk_live_998877665544332211",
		"AKIAIOSFODNN7EXAMPLE",
		"my-db-password",
		"abc123xyz789",
	} {
		if strings.Contains(out, leaked) {
			t.Errorf("secret %q leaked after Scrub:\n%s", leaked, out)
		}
	}

	if !strings.Contains(out, "postgres://admin:[REDACTED]@db.prod.internal:5432/payments") {
		t.Errorf("expected URL structure preserved with redacted password, got:\n%s", out)
	}
	if !strings.Contains(out, "normal_field=ok") {
		t.Errorf("expected non-secret field preserved, got:\n%s", out)
	}

	prose := `failed to fetch anonymous token: unexpected status from GET request`
	if got := Scrub(prose); got != prose {
		t.Errorf("false-positive redaction on error prose: got %q", got)
	}
}

func TestScrubRedactsExtendedSecretFormats(t *testing.T) {
	input := strings.Join([]string{
		`Authorization: Basic dXNlcjpzZWNyZXRwYXNz`,
		`Authorization: BeArEr MyMixedCaseSecretToken12345`,
		`anthropic=sk-ant-api03-abcdef1234567890 openai=sk-proj-xyz987654321000`,
		`gh=github_pat_11AABBCCDD0011223344 google=AIzaSyA1234567890abcdef`,
		"-----BEGIN RSA PRIVATE KEY-----\nMIIEpAIBAAKCAQEAsecretkeydata\n-----END RSA PRIVATE KEY-----",
	}, "\n")

	out := Scrub(input)
	for _, leaked := range []string{
		"dXNlcjpzZWNyZXRwYXNz",
		"MyMixedCaseSecretToken12345",
		"sk-ant-api03-abcdef1234567890",
		"sk-proj-xyz987654321000",
		"github_pat_11AABBCCDD0011223344",
		"AIzaSyA1234567890abcdef",
		"MIIEpAIBAAKCAQEAsecretkeydata",
	} {
		if strings.Contains(out, leaked) {
			t.Errorf("secret %q leaked after Scrub:\n%s", leaked, out)
		}
	}
	if !strings.Contains(out, "[REDACTED_PRIVATE_KEY]") {
		t.Errorf("expected PEM private key placeholder, got:\n%s", out)
	}
}
