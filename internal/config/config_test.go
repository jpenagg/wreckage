package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadExpandsEnvAndParsesSources(t *testing.T) {
	t.Setenv("WRECKAGE_TEST_PROM_URL", "http://prom.internal:9090")
	t.Setenv("WRECKAGE_TEST_TOKEN", "tok-123")

	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	yamlContent := `
sources:
  - name: k8s
    type: kubernetes
    enabled: true
  - name: prom
    type: prometheus
    enabled: true
    url: ${WRECKAGE_TEST_PROM_URL}
    headers:
      Authorization: "Bearer ${WRECKAGE_TEST_TOKEN}"
  - name: custom
    type: exec
    enabled: false
    command: /usr/local/bin/my-plugin
agent:
  provider: anthropic
  model: claude-sonnet-4-20250514
safety:
  allow_actions: false
`
	if err := os.WriteFile(path, []byte(yamlContent), 0o600); err != nil {
		t.Fatal(err)
	}

	cfg, loaded, err := Load(path)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	if !loaded {
		t.Fatal("expected loaded=true")
	}
	if len(cfg.Sources) != 3 {
		t.Fatalf("expected 3 sources, got %d", len(cfg.Sources))
	}
	if cfg.Sources[1].URL != "http://prom.internal:9090" {
		t.Errorf("env var not expanded in URL: %q", cfg.Sources[1].URL)
	}
	if cfg.Sources[1].Headers["Authorization"] != "Bearer tok-123" {
		t.Errorf("env var not expanded in header: %q", cfg.Sources[1].Headers["Authorization"])
	}
	if cfg.Sources[2].IsEnabled() {
		t.Errorf("expected disabled plugin to report IsEnabled()=false")
	}
	if cfg.Agent.Provider != "anthropic" {
		t.Errorf("expected agent provider anthropic, got %q", cfg.Agent.Provider)
	}
}

func TestLoadExpandsEnvAfterYAMLAndPreservesBareDollarVars(t *testing.T) {
	// Value contains YAML-significant characters (colon + newline) that would corrupt raw YAML if expanded pre-parse.
	t.Setenv("WRECKAGE_SPECIAL_SECRET", "pass:with:colons\nand-newline")

	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	yamlContent := `
sources:
  - name: loki
    type: loki
    url: http://loki.internal:3100
    headers:
      X-Secret: "${WRECKAGE_SPECIAL_SECRET}"
    options:
      query: '{namespace="prod"} |~ "err=$1" # keep $__rate_interval'
`
	if err := os.WriteFile(path, []byte(yamlContent), 0o600); err != nil {
		t.Fatal(err)
	}

	cfg, _, err := Load(path)
	if err != nil {
		t.Fatalf("Load failed on YAML-special env value: %v", err)
	}
	if cfg.Sources[0].Headers["X-Secret"] != "pass:with:colons\nand-newline" {
		t.Fatalf("unexpected expanded header: %q", cfg.Sources[0].Headers["X-Secret"])
	}
	wantQuery := `{namespace="prod"} |~ "err=$1" # keep $__rate_interval`
	if cfg.Sources[0].Options["query"] != wantQuery {
		t.Fatalf("bare $ references were corrupted: got %q, want %q", cfg.Sources[0].Options["query"], wantQuery)
	}
}
