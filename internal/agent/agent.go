package agent

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/jpenagg/wreckage/internal/config"
	"github.com/jpenagg/wreckage/internal/export"
	"github.com/jpenagg/wreckage/internal/model"
	"github.com/jpenagg/wreckage/internal/safety"
)

// Request bundles the active incident context, conversation history, and user prompt.
type Request struct {
	Incident      model.Incident
	Cluster       model.ClusterInfo
	History       []model.AgentMessage
	Prompt        string
	PrivilegeMode model.PrivilegeMode
}

// Response is returned by an Agent Backend for rendering in the TUI or CLI.
type Response struct {
	Text    string
	Backend string
	Actions []model.ProposedAction
}

// Backend abstracts direct LLM APIs, local CLI coding agents, and the offline demo responder.
type Backend interface {
	Name() string
	Ask(ctx context.Context, req Request) (Response, error)
}

// StreamingBackend is optionally implemented by backends that emit incremental text chunks.
type StreamingBackend interface {
	Backend
	AskStream(ctx context.Context, req Request, onChunk func(chunk string)) (Response, error)
}

// Resolve selects the best available agent backend based on config, env vars, and installed CLIs.
func Resolve(cfg config.AgentConfig, demoMode bool) Backend {
	provider := strings.ToLower(strings.TrimSpace(cfg.Provider))
	if provider == "" {
		provider = "auto"
	}

	switch provider {
	case "anthropic":
		return NewAnthropicBackend(firstNonEmpty(cfg.APIKey, os.Getenv("ANTHROPIC_API_KEY")), cfg.Model, cfg.BaseURL, cfg.SystemExtra)
	case "gemini":
		return NewGeminiBackend(firstNonEmpty(cfg.APIKey, os.Getenv("GEMINI_API_KEY"), os.Getenv("GOOGLE_API_KEY")), cfg.Model, cfg.BaseURL, cfg.SystemExtra)
	case "openai":
		return NewOpenAIBackend("openai", firstNonEmpty(cfg.APIKey, os.Getenv("OPENAI_API_KEY")), cfg.Model, cfg.BaseURL, cfg.SystemExtra)
	case "ollama":
		base := firstNonEmpty(cfg.BaseURL, "http://localhost:11434/v1")
		mdl := firstNonEmpty(cfg.Model, "llama3.2")
		return NewOpenAIBackend("ollama", "ollama", mdl, base, cfg.SystemExtra)
	case "claude-cli", "claude":
		return NewCLIBackend("claude-cli", "claude", []string{"-p"}, cfg.SystemExtra)
	case "opencode-cli", "opencode":
		return NewCLIBackend("opencode-cli", "opencode", []string{"run"}, cfg.SystemExtra)
	case "agy-cli", "agy":
		return NewCLIBackend("agy-cli", "agy", []string{"-p"}, cfg.SystemExtra)
	case "exec":
		return NewCLIBackend("exec-agent", cfg.Command, cfg.Args, cfg.SystemExtra)
	case "demo":
		return NewDemoBackend()
	}

	// Auto-detection order:
	// 1. Direct LLM API keys (fastest native UX)
	if key := os.Getenv("ANTHROPIC_API_KEY"); key != "" {
		return NewAnthropicBackend(key, cfg.Model, cfg.BaseURL, cfg.SystemExtra)
	}
	if key := firstNonEmpty(os.Getenv("GEMINI_API_KEY"), os.Getenv("GOOGLE_API_KEY")); key != "" {
		return NewGeminiBackend(key, cfg.Model, cfg.BaseURL, cfg.SystemExtra)
	}
	if key := os.Getenv("OPENAI_API_KEY"); key != "" {
		return NewOpenAIBackend("openai", key, cfg.Model, cfg.BaseURL, cfg.SystemExtra)
	}

	// 2. Local CLI agents already authenticated on the machine (unless demo mode prefers zero-latency local demo)
	if !demoMode {
		if _, err := exec.LookPath("claude"); err == nil {
			return NewCLIBackend("claude-cli", "claude", []string{"-p"}, cfg.SystemExtra)
		}
		if _, err := exec.LookPath("opencode"); err == nil {
			return NewCLIBackend("opencode-cli", "opencode", []string{"run"}, cfg.SystemExtra)
		}
		if _, err := exec.LookPath("agy"); err == nil {
			return NewCLIBackend("agy-cli", "agy", []string{"-p"}, cfg.SystemExtra)
		}
	}

	// 3. Always-available context-aware local responder
	return NewDemoBackend()
}

// BuildSystemPrompt creates a focused, secret-redacted SRE triage system prompt for any backend.
func BuildSystemPrompt(req Request, extra string) string {
	var b strings.Builder
	b.WriteString("You are an expert Site Reliability Engineer embedded inside the `wreckage` terminal triage workbench.\n")
	b.WriteString("Give concise, direct, actionable root-cause analysis tailored for a terminal pane (avoid fluff).\n")
	b.WriteString("Answer directly from the attached incident context; do not inspect local repository files or run shell tools.\n")
	b.WriteString("Current privilege mode: " + string(req.PrivilegeMode) + ".\n")
	if kp := req.Cluster.KubectlPrefix(); kp != "kubectl" {
		b.WriteString("Always prefix kubectl commands with `" + kp + "` so actions stay pinned to the active cluster.\n")
	}
	b.WriteString("Never claim to have executed commands yourself. When suggesting an executable remediation or diagnostic command, put the exact single-line shell command inside a fenced ```bash code block so wreckage can offer it as a confirmation-gated action.\n")
	if strings.TrimSpace(extra) != "" {
		b.WriteString("\nAdditional instructions:\n" + strings.TrimSpace(extra) + "\n")
	}
	b.WriteString("\n--- ACTIVE INCIDENT CONTEXT (SECRETS REDACTED) ---\n")
	ctxMD := export.RenderMarkdown(req.Incident, req.Cluster)
	const maxContextBytes = 16 * 1024
	if len(ctxMD) > maxContextBytes {
		ctxMD = truncateUTF8Bytes(ctxMD, maxContextBytes) + "\n\n... (context truncated at 16KB)\n"
	}
	b.WriteString(ctxMD)
	return b.String()
}

var fencedBashRe = regexp.MustCompile("(?s)```(?:bash|sh|shell|action)\\s*\\n(.*?)\\n```")

// ExtractProposedActions parses single-line shell commands from fenced code blocks in an agent response.
func ExtractProposedActions(text, backendName string) []model.ProposedAction {
	matches := fencedBashRe.FindAllStringSubmatch(text, -1)
	if len(matches) == 0 {
		return nil
	}

	seen := make(map[string]struct{})
	var actions []model.ProposedAction
	for _, m := range matches {
		for _, line := range joinShellContinuations(strings.Split(m[1], "\n")) {
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			if _, dup := seen[line]; dup {
				continue
			}
			seen[line] = struct{}{}
			title := truncateRunes(line, 54)
			actions = append(actions, model.ProposedAction{
				Title:   title,
				Command: line,
				Risk:    safety.ClassifyRisk(line),
				Reason:  fmt.Sprintf("Suggested by %s", backendName),
				Source:  "agent",
			})
		}
	}
	return actions
}

// joinShellContinuations folds backslash-continued multi-line commands inside a fenced block into single commands.
func joinShellContinuations(rawLines []string) []string {
	var out []string
	var cur strings.Builder
	for _, raw := range rawLines {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" || (cur.Len() == 0 && strings.HasPrefix(trimmed, "#")) {
			if cur.Len() > 0 {
				out = append(out, strings.TrimSpace(cur.String()))
				cur.Reset()
			}
			continue
		}
		if strings.HasSuffix(trimmed, `\`) {
			part := strings.TrimSpace(strings.TrimSuffix(trimmed, `\`))
			if part != "" {
				if cur.Len() > 0 {
					cur.WriteByte(' ')
				}
				cur.WriteString(part)
			}
			continue
		}
		if cur.Len() > 0 {
			cur.WriteByte(' ')
		}
		cur.WriteString(trimmed)
		out = append(out, strings.TrimSpace(cur.String()))
		cur.Reset()
	}
	if cur.Len() > 0 {
		out = append(out, strings.TrimSpace(cur.String()))
	}
	return out
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func truncateUTF8Bytes(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	end := maxBytes
	for end > 0 && !utf8.RuneStart(s[end]) {
		end--
	}
	return s[:end]
}

func truncateRunes(s string, maxRunes int) string {
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	if maxRunes <= 3 {
		return string(runes[:maxRunes])
	}
	return string(runes[:maxRunes-3]) + "..."
}
