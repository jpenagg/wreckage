package agent

import (
	"os"
	"os/exec"

	"github.com/jpenagg/wreckage/internal/config"
)

// BackendOption describes a connectable AI backend discovered on the host or configured via env/YAML.
type BackendOption struct {
	ID        string
	Label     string
	Available bool
	Detail    string
	Backend   Backend
}

// DiscoverBackends inspects env vars, local CLI agents on $PATH, and config to populate
// the in-TUI "Connect AI" switcher without requiring a restart.
func DiscoverBackends(cfg config.AgentConfig) []BackendOption {
	var opts []BackendOption

	// 1. Local CLI agents (zero API keys needed — uses user's existing subscription/auth)
	cliSpecs := []struct {
		id    string
		label string
		bin   string
		args  []string
	}{
		{"opencode-cli", "OpenCode CLI", "opencode", []string{"run"}},
		{"claude-cli", "Claude Code CLI", "claude", []string{"-p"}},
		{"agy-cli", "Antigravity CLI (agy)", "agy", []string{"-p"}},
	}
	for _, spec := range cliSpecs {
		path, err := exec.LookPath(spec.bin)
		avail := err == nil
		detail := "not found on $PATH"
		if avail {
			detail = "ready (" + path + ")"
		}
		opts = append(opts, BackendOption{
			ID:        spec.id,
			Label:     spec.label,
			Available: avail,
			Detail:    detail,
			Backend:   NewCLIBackend(spec.id, spec.bin, spec.args, cfg.SystemExtra),
		})
	}

	// 2. Direct LLM APIs (fast native HTTP)
	anthKey := firstNonEmpty(cfg.APIKey, os.Getenv("ANTHROPIC_API_KEY"))
	opts = append(opts, BackendOption{
		ID:        "anthropic",
		Label:     "Anthropic API",
		Available: anthKey != "",
		Detail:    apiDetail(anthKey != "", "ANTHROPIC_API_KEY"),
		Backend:   NewAnthropicBackend(anthKey, cfg.Model, cfg.BaseURL, cfg.SystemExtra),
	})

	gemKey := firstNonEmpty(cfg.APIKey, os.Getenv("GEMINI_API_KEY"), os.Getenv("GOOGLE_API_KEY"))
	opts = append(opts, BackendOption{
		ID:        "gemini",
		Label:     "Google Gemini API",
		Available: gemKey != "",
		Detail:    apiDetail(gemKey != "", "GEMINI_API_KEY"),
		Backend:   NewGeminiBackend(gemKey, cfg.Model, cfg.BaseURL, cfg.SystemExtra),
	})

	oaiKey := firstNonEmpty(cfg.APIKey, os.Getenv("OPENAI_API_KEY"))
	opts = append(opts, BackendOption{
		ID:        "openai",
		Label:     "OpenAI API",
		Available: oaiKey != "",
		Detail:    apiDetail(oaiKey != "", "OPENAI_API_KEY"),
		Backend:   NewOpenAIBackend("openai", oaiKey, cfg.Model, cfg.BaseURL, cfg.SystemExtra),
	})

	// 3. Local Ollama
	ollamaPath, ollamaErr := exec.LookPath("ollama")
	ollamaBase := firstNonEmpty(cfg.BaseURL, "http://localhost:11434/v1")
	ollamaModel := firstNonEmpty(cfg.Model, "llama3.2")
	ollamaDetail := "local server at " + ollamaBase
	if ollamaErr == nil {
		ollamaDetail = "ready (" + ollamaPath + " · " + ollamaModel + ")"
	}
	opts = append(opts, BackendOption{
		ID:        "ollama",
		Label:     "Ollama (Local)",
		Available: true, // allow connecting even if Ollama runs on another host/container
		Detail:    ollamaDetail,
		Backend:   NewOpenAIBackend("ollama", "ollama", ollamaModel, ollamaBase, cfg.SystemExtra),
	})

	// 4. Built-in offline context-aware responder (always available)
	opts = append(opts, BackendOption{
		ID:        "demo",
		Label:     "Offline Demo AI",
		Available: true,
		Detail:    "built-in context-aware responder (no network)",
		Backend:   NewDemoBackend(),
	})

	return opts
}

func apiDetail(hasKey bool, envName string) string {
	if hasKey {
		return "ready (" + envName + " set)"
	}
	return "set " + envName + " to enable"
}
