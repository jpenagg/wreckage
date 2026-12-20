package agent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

var ansiEscapeRe = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]`)

// CLIBackend invokes a local AI CLI agent (claude, opencode, agy, or custom exec)
// using the user's existing local authentication—zero separate API keys required.
type CLIBackend struct {
	name        string
	command     string
	args        []string
	systemExtra string
}

func NewCLIBackend(name, command string, args []string, systemExtra string) *CLIBackend {
	return &CLIBackend{
		name:        firstNonEmpty(name, command),
		command:     command,
		args:        args,
		systemExtra: systemExtra,
	}
}

func (c *CLIBackend) Name() string { return c.name }

func (c *CLIBackend) Ask(ctx context.Context, req Request) (Response, error) {
	return c.AskStream(ctx, req, nil)
}

func (c *CLIBackend) AskStream(ctx context.Context, req Request, onChunk func(chunk string)) (Response, error) {
	if strings.TrimSpace(c.command) == "" {
		return Response{}, fmt.Errorf("agent CLI command is empty")
	}

	fullPrompt := buildCLIPrompt(req, c.systemExtra)
	runCtx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()

	mode := "raw"
	var args []string
	switch c.name {
	case "claude-cli":
		mode = "claude-stream-json"
		args = []string{"-p", "--tools", "", "--output-format", "stream-json", "--verbose", "--include-partial-messages", fullPrompt}
	case "opencode-cli":
		mode = "opencode-json"
		args = []string{"run", "--format", "json", fullPrompt}
	default:
		args = append(append([]string{}, c.args...), fullPrompt)
	}

	cmd := exec.CommandContext(runCtx, c.command, args...)
	cmd.Env = append(os.Environ(), "NO_COLOR=1")

	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		return Response{}, err
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr

	if err := cmd.Start(); err != nil {
		return Response{}, fmt.Errorf("%s failed to start: %w", c.name, err)
	}

	var fullText string
	switch mode {
	case "claude-stream-json":
		fullText = consumeClaudeStreamJSON(stdoutPipe, onChunk)
	case "opencode-json":
		fullText = consumeOpenCodeJSON(stdoutPipe, onChunk)
	default:
		fullText = consumeRawStream(stdoutPipe, onChunk)
	}

	waitErr := cmd.Wait()
	if waitErr != nil {
		errOut := strings.TrimSpace(stripANSI(stderr.String()))
		if errOut != "" {
			return Response{}, fmt.Errorf("%s failed: %s", c.name, errOut)
		}
		return Response{}, fmt.Errorf("%s failed: %w", c.name, waitErr)
	}

	text := strings.TrimSpace(fullText)
	if text == "" {
		text = strings.TrimSpace(stripANSI(stderr.String()))
	}
	return Response{
		Text:    text,
		Backend: c.name,
		Actions: ExtractProposedActions(text, c.name),
	}, nil
}

func buildCLIPrompt(req Request, extra string) string {
	var b strings.Builder
	b.WriteString(BuildSystemPrompt(req, extra))
	if len(req.History) > 0 {
		b.WriteString("\n--- PRIOR CONVERSATION ---\n")
		for _, h := range req.History {
			b.WriteString(fmt.Sprintf("%s: %s\n", strings.ToUpper(h.Role), h.Content))
		}
	}
	b.WriteString("\n--- USER QUESTION ---\n")
	b.WriteString(req.Prompt)
	b.WriteString("\n")
	return b.String()
}

func consumeClaudeStreamJSON(r io.Reader, onChunk func(string)) string {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 2*1024*1024)

	var out strings.Builder
	var fallbackResult string
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || line[0] != '{' {
			continue
		}
		var env struct {
			Type   string `json:"type"`
			Result string `json:"result"`
			Event  *struct {
				Type  string `json:"type"`
				Delta *struct {
					Type string `json:"type"`
					Text string `json:"text"`
				} `json:"delta"`
			} `json:"event"`
		}
		if err := json.Unmarshal([]byte(line), &env); err != nil {
			continue
		}
		if env.Type == "stream_event" && env.Event != nil && env.Event.Delta != nil && env.Event.Delta.Type == "text_delta" && env.Event.Delta.Text != "" {
			out.WriteString(env.Event.Delta.Text)
			if onChunk != nil {
				onChunk(env.Event.Delta.Text)
			}
		} else if env.Type == "result" && env.Result != "" {
			fallbackResult = env.Result
		}
	}
	if out.Len() == 0 && fallbackResult != "" {
		if onChunk != nil {
			onChunk(fallbackResult)
		}
		return fallbackResult
	}
	return out.String()
}

func consumeOpenCodeJSON(r io.Reader, onChunk func(string)) string {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 2*1024*1024)

	var out strings.Builder
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || line[0] != '{' {
			continue
		}
		var env struct {
			Type string `json:"type"`
			Part *struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"part"`
		}
		if err := json.Unmarshal([]byte(line), &env); err != nil {
			continue
		}
		if env.Type == "text" && env.Part != nil && env.Part.Text != "" {
			if out.Len() > 0 {
				out.WriteString("\n")
				if onChunk != nil {
					onChunk("\n")
				}
			}
			out.WriteString(env.Part.Text)
			if onChunk != nil {
				onChunk(env.Part.Text)
			}
		}
	}
	return out.String()
}

func consumeRawStream(r io.Reader, onChunk func(string)) string {
	var out strings.Builder
	var pending []byte
	buf := make([]byte, 512)
	for {
		n, err := r.Read(buf)
		if n > 0 {
			pending = append(pending, buf[:n]...)
			emitLen := safeChunkBoundary(pending)
			if emitLen > 0 {
				chunk := stripANSI(string(pending[:emitLen]))
				if chunk != "" {
					out.WriteString(chunk)
					if onChunk != nil {
						onChunk(chunk)
					}
				}
				pending = append(pending[:0], pending[emitLen:]...)
			}
		}
		if err != nil {
			if len(pending) > 0 {
				chunk := stripANSI(string(pending))
				if chunk != "" {
					out.WriteString(chunk)
					if onChunk != nil {
						onChunk(chunk)
					}
				}
			}
			break
		}
	}
	return out.String()
}

// safeChunkBoundary returns the largest prefix length of b that does not cut through
// a trailing incomplete UTF-8 sequence or an unterminated ANSI CSI escape sequence.
func safeChunkBoundary(b []byte) int {
	cut := len(b)

	// Hold back any trailing incomplete ANSI CSI escape sequence (e.g. "\x1b", "\x1b[31").
	if escIdx := bytes.LastIndexByte(b, 0x1b); escIdx >= 0 && len(b)-escIdx <= 32 {
		tail := b[escIdx:]
		if isIncompleteCSI(tail) {
			cut = escIdx
		}
	}

	// Hold back up to 3 trailing bytes if they form an incomplete multi-byte UTF-8 rune.
	for hold := 1; hold <= 3 && hold <= cut; hold++ {
		if utf8.RuneStart(b[cut-hold]) {
			if !utf8.FullRune(b[cut-hold : cut]) {
				cut -= hold
			}
			break
		}
	}
	return cut
}

func isIncompleteCSI(tail []byte) bool {
	if len(tail) == 1 {
		return true // bare ESC
	}
	if tail[1] != '[' {
		return false
	}
	for i := 2; i < len(tail); i++ {
		c := tail[i]
		if c >= '@' && c <= '~' {
			return false // CSI sequence terminated
		}
	}
	return true
}

func stripANSI(s string) string {
	return ansiEscapeRe.ReplaceAllString(s, "")
}
