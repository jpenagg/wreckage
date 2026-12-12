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
