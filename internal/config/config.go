package config

import (
	"fmt"
	"os"
	"path/filepath"

	"go.yaml.in/yaml/v3"
)

// Config is the top-level ~/.config/wreckage/config.yaml schema.
type Config struct {
	Sources []SourceConfig `yaml:"sources"`
	Agent   AgentConfig    `yaml:"agent"`
	Safety  SafetyConfig   `yaml:"safety"`
}

// SourceConfig configures one plug-and-play observability or incident source.
type SourceConfig struct {
	Name    string            `yaml:"name"`
	Type    string            `yaml:"type"` // kubernetes, prometheus, loki, tempo, exec
	Enabled *bool             `yaml:"enabled,omitempty"`
	URL     string            `yaml:"url,omitempty"`
	Headers map[string]string `yaml:"headers,omitempty"`
	Command string            `yaml:"command,omitempty"` // for type: exec
	Args    []string          `yaml:"args,omitempty"`    // for type: exec
	Env     map[string]string `yaml:"env,omitempty"`     // for type: exec
	Options map[string]string `yaml:"options,omitempty"` // source-specific knobs (e.g., query, timeout, kubeconfig, context)
}

// IsEnabled defaults to true unless explicitly set to false.
func (s SourceConfig) IsEnabled() bool {
	if s.Enabled == nil {
		return true
	}
	return *s.Enabled
}

// AgentConfig selects and tunes the embedded AI agent backend.
type AgentConfig struct {
	Provider    string   `yaml:"provider,omitempty"` // auto, anthropic, gemini, openai, ollama, claude-cli, opencode-cli, agy-cli, exec, demo
	Model       string   `yaml:"model,omitempty"`
	BaseURL     string   `yaml:"base_url,omitempty"`
	APIKey      string   `yaml:"api_key,omitempty"`
	Command     string   `yaml:"command,omitempty"` // for provider: exec
	Args        []string `yaml:"args,omitempty"`
	SystemExtra string   `yaml:"system_extra,omitempty"`
}

// SafetyConfig governs privilege mode and audit logging.
type SafetyConfig struct {
	AllowActions bool   `yaml:"allow_actions,omitempty"`
	AuditLogPath string `yaml:"audit_log_path,omitempty"`
}

// DefaultPath returns ~/.config/wreckage/config.yaml.
func DefaultPath() string {
	if xdg := os.Getenv("XDG_CONFIG_HOME"); xdg != "" {
		return filepath.Join(xdg, "wreckage", "config.yaml")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "wreckage.yaml"
	}
	return filepath.Join(home, ".config", "wreckage", "config.yaml")
}

// DefaultAuditLogPath returns ~/.local/share/wreckage/audit.log.
func DefaultAuditLogPath() string {
	if xdg := os.Getenv("XDG_DATA_HOME"); xdg != "" {
		return filepath.Join(xdg, "wreckage", "audit.log")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "wreckage-audit.log"
	}
	return filepath.Join(home, ".local", "share", "wreckage", "audit.log")
}

// Default returns a zero-config baseline (Kubernetes enabled, agent auto-detected, read-only).
func Default() Config {
	t := true
	return Config{
		Sources: []SourceConfig{
			{
				Name:    "kubernetes",
				Type:    "kubernetes",
				Enabled: &t,
			},
		},
		Agent: AgentConfig{
			Provider: "auto",
		},
		Safety: SafetyConfig{
			AllowActions: false,
			AuditLogPath: DefaultAuditLogPath(),
		},
	}
}

// Load reads a YAML config file (expanding ${ENV_VAR} references) or returns Default() if missing.
func Load(path string) (Config, bool, error) {
	explicit := path != ""
	if path == "" {
		path = DefaultPath()
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) && !explicit {
			return Default(), false, nil
		}
		return Config{}, false, fmt.Errorf("reading config %s: %w", path, err)
	}

	expanded := os.ExpandEnv(string(raw))
	cfg := Default()
	cfg.Sources = nil // replace default source list when user provides config
	if err := yaml.Unmarshal([]byte(expanded), &cfg); err != nil {
		return Config{}, true, fmt.Errorf("parsing config %s: %w", path, err)
	}

	if len(cfg.Sources) == 0 {
		t := true
		cfg.Sources = []SourceConfig{{Name: "kubernetes", Type: "kubernetes", Enabled: &t}}
	}
	if cfg.Agent.Provider == "" {
		cfg.Agent.Provider = "auto"
	}
	if cfg.Safety.AuditLogPath == "" {
		cfg.Safety.AuditLogPath = DefaultAuditLogPath()
	}

	return cfg, true, nil
}

// SampleYAML returns a well-commented starter config file for `wreckage --init-config`.
func SampleYAML() string {
	return `# wreckage configuration (~/.config/wreckage/config.yaml)
# Environment variables like ${PROM_TOKEN} or ${ANTHROPIC_API_KEY} are expanded automatically.

sources:
  # Zero-instrumentation baseline: works with any kubeconfig
  - name: kubernetes
    type: kubernetes
    enabled: true

  # Optional: Prometheus / Alertmanager firing alerts + golden signal metrics
  - name: prometheus
    type: prometheus
    enabled: false
    url: http://localhost:9090
    # headers:
    #   Authorization: "Bearer ${PROM_TOKEN}"

  # Optional: Grafana Loki aggregated critical error logs
  - name: loki
    type: loki
    enabled: false
    url: http://localhost:3100
    # options:
    #   lookback: 30m

  # Optional: Grafana Tempo / Jaeger errored & slow distributed traces
  - name: tempo
    type: tempo
    enabled: false
    url: http://localhost:3200
    # options:
    #   min_duration: 500ms

  # Optional: Custom executable plugin (plug in Datadog, Sentry, PagerDuty, CloudWatch, etc.)
  # Contract: receives JSON {"action":"list"|"enrich","namespace":"...","service":"..."} on stdin,
  # outputs JSON {"incidents":[...],"alerts":[...],"traces":[...],"errorClusters":[...],"metrics":[...]} on stdout.
  - name: sentry-plugin
    type: exec
    enabled: false
    command: ./examples/plugins/sample-sentry.sh

agent:
  # auto | anthropic | gemini | openai | ollama | claude-cli | opencode-cli | agy-cli | exec | demo
  provider: auto
  # model: claude-sonnet-4-20250514
  # base_url: http://localhost:11434/v1

safety:
  # Strictly read-only by default. Set true (or press Ctrl+E in TUI) to enable
  # confirmation-gated command execution with audit logging.
  allow_actions: false
`
}
