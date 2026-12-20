package agent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

const (
	maxAPIResponseBytes = 4 * 1024 * 1024
	maxAPIErrorBytes    = 64 * 1024
)

// --- Anthropic Messages API (with SSE streaming) ---

type AnthropicBackend struct {
	apiKey      string
	model       string
	baseURL     string
	systemExtra string
	client      *http.Client
}

func NewAnthropicBackend(apiKey, modelName, baseURL, systemExtra string) *AnthropicBackend {
	return &AnthropicBackend{
		apiKey:      apiKey,
		model:       firstNonEmpty(modelName, "claude-sonnet-4-20250514"),
		baseURL:     strings.TrimRight(firstNonEmpty(baseURL, "https://api.anthropic.com"), "/"),
		systemExtra: systemExtra,
		client:      &http.Client{Timeout: 90 * time.Second},
	}
}

func (a *AnthropicBackend) Name() string { return "anthropic:" + a.model }

func (a *AnthropicBackend) Ask(ctx context.Context, req Request) (Response, error) {
	return a.AskStream(ctx, req, nil)
}

func (a *AnthropicBackend) AskStream(ctx context.Context, req Request, onChunk func(string)) (Response, error) {
	if a.apiKey == "" {
		return Response{}, fmt.Errorf("ANTHROPIC_API_KEY is not set")
	}

	type msgItem struct {
		Role    string `json:"role"`
		Content string `json:"content"`
	}
	var msgs []msgItem
	for _, h := range req.History {
		if h.Role == "user" || h.Role == "assistant" {
			msgs = append(msgs, msgItem{Role: h.Role, Content: h.Content})
		}
	}
	msgs = append(msgs, msgItem{Role: "user", Content: req.Prompt})

	streaming := onChunk != nil
	payload := map[string]any{
		"model":      a.model,
		"max_tokens": 1024,
		"system":     BuildSystemPrompt(req, a.systemExtra),
		"messages":   msgs,
		"stream":     streaming,
	}
	body, _ := json.Marshal(payload)

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, a.baseURL+"/v1/messages", bytes.NewReader(body))
	if err != nil {
		return Response{}, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("x-api-key", a.apiKey)
	httpReq.Header.Set("anthropic-version", "2023-06-01")

	resp, err := a.client.Do(httpReq)
	if err != nil {
		return Response{}, err
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 300 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, maxAPIErrorBytes))
		return Response{}, fmt.Errorf("anthropic HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}

	if streaming && strings.Contains(resp.Header.Get("Content-Type"), "text/event-stream") {
		var out strings.Builder
		sc := bufio.NewScanner(resp.Body)
		sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
		for sc.Scan() {
			line := sc.Text()
			if !strings.HasPrefix(line, "data:") {
				continue
			}
			data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
			var ev struct {
				Type  string `json:"type"`
				Delta *struct {
					Type string `json:"type"`
					Text string `json:"text"`
				} `json:"delta"`
			}
			if json.Unmarshal([]byte(data), &ev) == nil && ev.Type == "content_block_delta" && ev.Delta != nil && ev.Delta.Text != "" {
				out.WriteString(ev.Delta.Text)
				onChunk(ev.Delta.Text)
			}
		}
		if err := sc.Err(); err != nil {
			return Response{}, fmt.Errorf("anthropic stream interrupted: %w", err)
		}
		text := strings.TrimSpace(out.String())
		return Response{Text: text, Backend: a.Name(), Actions: ExtractProposedActions(text, a.Name())}, nil
	}

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxAPIResponseBytes))
	if err != nil {
		return Response{}, fmt.Errorf("reading anthropic response: %w", err)
	}
	var parsed struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return Response{}, err
	}

	var out strings.Builder
	for _, c := range parsed.Content {
		if c.Type == "text" {
			out.WriteString(c.Text)
		}
	}
	text := strings.TrimSpace(out.String())
	if onChunk != nil && text != "" {
		onChunk(text)
	}
	return Response{
		Text:    text,
		Backend: a.Name(),
		Actions: ExtractProposedActions(text, a.Name()),
	}, nil
}

// --- Google Gemini GenerateContent API (with SSE streaming) ---

type GeminiBackend struct {
	apiKey      string
	model       string
	baseURL     string
	systemExtra string
	client      *http.Client
}

func NewGeminiBackend(apiKey, modelName, baseURL, systemExtra string) *GeminiBackend {
	return &GeminiBackend{
		apiKey:      apiKey,
		model:       firstNonEmpty(modelName, "gemini-2.5-flash"),
		baseURL:     strings.TrimRight(firstNonEmpty(baseURL, "https://generativelanguage.googleapis.com"), "/"),
		systemExtra: systemExtra,
		client:      &http.Client{Timeout: 90 * time.Second},
	}
}

func (g *GeminiBackend) Name() string { return "gemini:" + g.model }

func (g *GeminiBackend) Ask(ctx context.Context, req Request) (Response, error) {
	return g.AskStream(ctx, req, nil)
}

func (g *GeminiBackend) AskStream(ctx context.Context, req Request, onChunk func(string)) (Response, error) {
	if g.apiKey == "" {
		return Response{}, fmt.Errorf("GEMINI_API_KEY is not set")
	}

	type part struct {
		Text string `json:"text"`
	}
	type content struct {
		Role  string `json:"role"`
		Parts []part `json:"parts"`
	}

	var contents []content
	for _, h := range req.History {
		role := "user"
		if h.Role == "assistant" {
			role = "model"
		}
		contents = append(contents, content{Role: role, Parts: []part{{Text: h.Content}}})
	}
	contents = append(contents, content{Role: "user", Parts: []part{{Text: req.Prompt}}})

	payload := map[string]any{
		"systemInstruction": map[string]any{
			"parts": []part{{Text: BuildSystemPrompt(req, g.systemExtra)}},
		},
		"contents": contents,
	}
	body, _ := json.Marshal(payload)

	endpoint := fmt.Sprintf("%s/v1beta/models/%s:generateContent", g.baseURL, g.model)
	if onChunk != nil {
		endpoint = fmt.Sprintf("%s/v1beta/models/%s:streamGenerateContent?alt=sse", g.baseURL, g.model)
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return Response{}, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("x-goog-api-key", g.apiKey)

	resp, err := g.client.Do(httpReq)
	if err != nil {
		return Response{}, err
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 300 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, maxAPIErrorBytes))
		return Response{}, fmt.Errorf("gemini HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}

	if onChunk != nil && strings.Contains(resp.Header.Get("Content-Type"), "text/event-stream") {
		var out strings.Builder
		sc := bufio.NewScanner(resp.Body)
		sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
		for sc.Scan() {
			line := sc.Text()
			if !strings.HasPrefix(line, "data:") {
				continue
			}
			data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
			var chunk struct {
				Candidates []struct {
					Content struct {
						Parts []part `json:"parts"`
					} `json:"content"`
				} `json:"candidates"`
			}
			if json.Unmarshal([]byte(data), &chunk) == nil && len(chunk.Candidates) > 0 {
				for _, p := range chunk.Candidates[0].Content.Parts {
					if p.Text != "" {
						out.WriteString(p.Text)
						onChunk(p.Text)
					}
				}
			}
		}
		if err := sc.Err(); err != nil {
			return Response{}, fmt.Errorf("gemini stream interrupted: %w", err)
		}
		text := strings.TrimSpace(out.String())
		return Response{Text: text, Backend: g.Name(), Actions: ExtractProposedActions(text, g.Name())}, nil
	}

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxAPIResponseBytes))
	if err != nil {
		return Response{}, fmt.Errorf("reading gemini response: %w", err)
	}
	var parsed struct {
		Candidates []struct {
			Content struct {
				Parts []part `json:"parts"`
			} `json:"content"`
		} `json:"candidates"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return Response{}, err
	}

	var out strings.Builder
	if len(parsed.Candidates) > 0 {
		for _, p := range parsed.Candidates[0].Content.Parts {
			out.WriteString(p.Text)
		}
	}
	text := strings.TrimSpace(out.String())
	if onChunk != nil && text != "" {
		onChunk(text)
	}
	return Response{
		Text:    text,
		Backend: g.Name(),
		Actions: ExtractProposedActions(text, g.Name()),
	}, nil
}

// --- OpenAI-compatible (OpenAI, Ollama, LiteLLM, vLLM) with SSE streaming ---

type OpenAIBackend struct {
	label       string
	apiKey      string
	model       string
	baseURL     string
	systemExtra string
	client      *http.Client
}

func NewOpenAIBackend(label, apiKey, modelName, baseURL, systemExtra string) *OpenAIBackend {
	return &OpenAIBackend{
		label:       firstNonEmpty(label, "openai"),
		apiKey:      apiKey,
		model:       firstNonEmpty(modelName, "gpt-4o-mini"),
		baseURL:     strings.TrimRight(firstNonEmpty(baseURL, "https://api.openai.com/v1"), "/"),
		systemExtra: systemExtra,
		client:      &http.Client{Timeout: 90 * time.Second},
	}
}

func (o *OpenAIBackend) Name() string { return o.label + ":" + o.model }

func (o *OpenAIBackend) Ask(ctx context.Context, req Request) (Response, error) {
	return o.AskStream(ctx, req, nil)
}

func (o *OpenAIBackend) AskStream(ctx context.Context, req Request, onChunk func(string)) (Response, error) {
	if o.apiKey == "" {
		return Response{}, fmt.Errorf("OPENAI_API_KEY is not set")
	}

	type msgItem struct {
		Role    string `json:"role"`
		Content string `json:"content"`
	}
	msgs := []msgItem{{Role: "system", Content: BuildSystemPrompt(req, o.systemExtra)}}
	for _, h := range req.History {
		if h.Role == "user" || h.Role == "assistant" {
			msgs = append(msgs, msgItem{Role: h.Role, Content: h.Content})
		}
	}
	msgs = append(msgs, msgItem{Role: "user", Content: req.Prompt})

	streaming := onChunk != nil
	payload := map[string]any{
		"model":    o.model,
		"messages": msgs,
		"stream":   streaming,
	}
	body, _ := json.Marshal(payload)

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, o.baseURL+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return Response{}, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Authorization", "Bearer "+o.apiKey)

	resp, err := o.client.Do(httpReq)
	if err != nil {
		return Response{}, err
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 300 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, maxAPIErrorBytes))
		return Response{}, fmt.Errorf("%s HTTP %d: %s", o.label, resp.StatusCode, strings.TrimSpace(string(raw)))
	}

	if streaming && strings.Contains(resp.Header.Get("Content-Type"), "text/event-stream") {
		var out strings.Builder
		sc := bufio.NewScanner(resp.Body)
		sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
		for sc.Scan() {
			line := sc.Text()
			if !strings.HasPrefix(line, "data:") {
				continue
			}
			data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
			if data == "[DONE]" {
				break
			}
			var chunk struct {
				Choices []struct {
					Delta struct {
						Content string `json:"content"`
					} `json:"delta"`
				} `json:"choices"`
			}
			if json.Unmarshal([]byte(data), &chunk) == nil && len(chunk.Choices) > 0 {
				delta := chunk.Choices[0].Delta.Content
				if delta != "" {
					out.WriteString(delta)
					onChunk(delta)
				}
			}
		}
		if err := sc.Err(); err != nil {
			return Response{}, fmt.Errorf("%s stream interrupted: %w", o.label, err)
		}
		text := strings.TrimSpace(out.String())
		return Response{Text: text, Backend: o.Name(), Actions: ExtractProposedActions(text, o.Name())}, nil
	}

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxAPIResponseBytes))
	if err != nil {
		return Response{}, fmt.Errorf("reading %s response: %w", o.label, err)
	}
	var parsed struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return Response{}, err
	}

	text := ""
	if len(parsed.Choices) > 0 {
		text = strings.TrimSpace(parsed.Choices[0].Message.Content)
	}
	if onChunk != nil && text != "" {
		onChunk(text)
	}
	return Response{
		Text:    text,
		Backend: o.Name(),
		Actions: ExtractProposedActions(text, o.Name()),
	}, nil
}
