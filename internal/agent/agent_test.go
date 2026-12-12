package agent

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jpenagg/wreckage/internal/config"
	"github.com/jpenagg/wreckage/internal/model"
)

func TestExtractProposedActions(t *testing.T) {
	reply := "Roll back immediately:\n```bash\n# revert bad deploy\nkubectl rollout undo deployment/checkout-api -n checkout\nkubectl get pods -n checkout\n```\n"
	actions := ExtractProposedActions(reply, "test-ai")
	if len(actions) != 2 {
		t.Fatalf("expected 2 actions, got %d: %+v", len(actions), actions)
	}
	if actions[0].Risk != "medium" || !strings.Contains(actions[0].Command, "rollout undo") {
		t.Errorf("unexpected action 0: %+v", actions[0])
	}
	if actions[1].Risk != "low" {
		t.Errorf("expected low risk for kubectl get pods, got %s", actions[1].Risk)
	}
}

func TestOpenAIBackendHTTP(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-key" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{
			"choices": [{
				"message": {
					"content": "Lowered memory limit caused OOMKill.\n\n` + "```bash\\nkubectl rollout undo deployment/checkout-api -n checkout\\n```" + `"
				}
			}]
		}`))
	}))
	defer srv.Close()

	b := NewOpenAIBackend("openai", "test-key", "gpt-4o-mini", srv.URL, "")
	resp, err := b.Ask(context.Background(), Request{
		Incident: model.Incident{
			Namespace: "checkout",
			Service:   "checkout-api",
			PodName:   "checkout-api-1",
			Badge:     model.BadgeOOMKilled,
			Diagnosis: model.Diagnosis{Headline: "OOMKilled"},
		},
		Prompt:        "why did it crash?",
		PrivilegeMode: model.ModeReadOnly,
	})
	if err != nil {
		t.Fatalf("Ask failed: %v", err)
	}
	if !strings.Contains(resp.Text, "Lowered memory limit") {
		t.Errorf("unexpected response text: %q", resp.Text)
	}
	if len(resp.Actions) != 1 {
		t.Fatalf("expected 1 extracted action, got %d", len(resp.Actions))
	}
}

func TestDemoBackendContextualAnswers(t *testing.T) {
	b := NewDemoBackend()
	inc := model.Incident{
		Namespace:    "checkout",
		Service:      "checkout-api",
		WorkloadKind: "Deployment",
		WorkloadName: "checkout-api",
		Sources:      []string{"k8s", "prom", "tempo"},
		Diagnosis: model.Diagnosis{
			Headline:      "OOMKilled",
			LikelyCulprit: "Memory limit lowered",
		},
		RevisionDiff: &model.RevisionDiff{
			CurrentRevision:  "rev 14",
			PreviousRevision: "rev 13",
			Changes: []model.DiffChange{
				{Field: "resources.limits.memory", Before: "512Mi", After: "256Mi", Suspect: true},
			},
		},
	}

	resp, err := b.Ask(context.Background(), Request{
		Incident:      inc,
		Prompt:        "how do I rollback?",
		PrivilegeMode: model.ModeReadOnly,
	})
	if err != nil {
		t.Fatalf("demo Ask failed: %v", err)
	}
	if len(resp.Actions) == 0 || !strings.Contains(resp.Actions[0].Command, "rollout undo") {
		t.Fatalf("expected rollback action, got %+v", resp.Actions)
	}
}

func TestDiscoverBackendsIncludesDemoAndDetectsEnvKey(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-test")
	opts := DiscoverBackends(config.AgentConfig{})
	if len(opts) < 5 {
		t.Fatalf("expected multiple discovered backend options, got %d", len(opts))
	}
	var foundAnth, foundDemo bool
	for _, o := range opts {
		if o.ID == "anthropic" && o.Available {
			foundAnth = true
		}
		if o.ID == "demo" && o.Available {
			foundDemo = true
		}
	}
	if !foundAnth || !foundDemo {
		t.Fatalf("expected anthropic (available) and demo (available), got foundAnth=%v foundDemo=%v", foundAnth, foundDemo)
	}
}

func TestStreamParsersClaudeAndOpenCode(t *testing.T) {
	claudeNDJSON := strings.Join([]string{
		`{"type":"system","subtype":"init"}`,
		`{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"Memory limit "}}}`,
		`{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"dropped to 256Mi."}}}`,
	}, "\n")
	var claudeChunks []string
	gotClaude := consumeClaudeStreamJSON(strings.NewReader(claudeNDJSON), func(c string) { claudeChunks = append(claudeChunks, c) })
	if gotClaude != "Memory limit dropped to 256Mi." || len(claudeChunks) != 2 {
		t.Fatalf("unexpected claude stream parse: text=%q chunks=%v", gotClaude, claudeChunks)
	}

	ocNDJSON := strings.Join([]string{
		`{"type":"step_start"}`,
		`{"type":"text","part":{"type":"text","text":"Roll back rev 14."}}`,
		`{"type":"step_finish"}`,
	}, "\n")
	var ocChunks []string
	gotOC := consumeOpenCodeJSON(strings.NewReader(ocNDJSON), func(c string) { ocChunks = append(ocChunks, c) })
	if gotOC != "Roll back rev 14." || len(ocChunks) != 1 {
		t.Fatalf("unexpected opencode json parse: text=%q chunks=%v", gotOC, ocChunks)
	}
}

func TestOpenAIBackendSSEStreaming(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"Hello \"}}]}\n\n"))
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"SRE!\"}}]}\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer srv.Close()

	b := NewOpenAIBackend("openai", "test-key", "gpt-4o-mini", srv.URL, "")
	var chunks []string
	resp, err := b.AskStream(context.Background(), Request{
		Incident: model.Incident{Service: "api", Diagnosis: model.Diagnosis{Headline: "OOM"}},
		Prompt:   "hi",
	}, func(c string) { chunks = append(chunks, c) })
	if err != nil {
		t.Fatalf("AskStream failed: %v", err)
	}
	if resp.Text != "Hello SRE!" || len(chunks) != 2 {
		t.Fatalf("unexpected SSE stream result: text=%q chunks=%v", resp.Text, chunks)
	}
}
