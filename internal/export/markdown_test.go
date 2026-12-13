package export

import (
	"context"
	"strings"
	"testing"

	"github.com/jpenagg/wreckage/internal/model"
	"github.com/jpenagg/wreckage/internal/source"
)

func TestRenderMarkdownDemoIncident(t *testing.T) {
	reg := source.NewDemoRegistry("")
	snap, err := reg.Collect(context.Background(), "")
	if err != nil {
		t.Fatalf("Collect failed: %v", err)
	}
	if len(snap.Incidents) == 0 {
		t.Fatal("expected demo incidents")
	}

	md := RenderMarkdown(snap.Incidents[0], reg.ContextInfo())
	for _, want := range []string{
		"# Incident Triage:",
		"## Diagnosis",
		"## Alerts & Metrics",
		"## What Changed",
		"## Traces",
		"## Critical Error Clusters",
		"## Timeline",
		"## Logs",
	} {
		if !strings.Contains(md, want) {
			t.Errorf("expected markdown to contain %q\nGot:\n%s", want, md)
		}
	}
	if strings.Contains(md, "sk_live_") {
		t.Fatalf("secret value leaked into exported markdown")
	}
}

func TestRenderJSONRedactsSecrets(t *testing.T) {
	reg := source.NewDemoRegistry("")
	snap, err := reg.Collect(context.Background(), "")
	if err != nil {
		t.Fatalf("Collect failed: %v", err)
	}
	// Inject a secret into logs to verify ScrubIncident strips it before JSON output.
	snap.Incidents[0].Logs.Lines = append(snap.Incidents[0].Logs.Lines, model.LogLine{
		Number: 99,
		Text:   "Authorization: Bearer eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.secret123456",
		Level:  "error",
	})

	out, err := RenderJSON(reg.ContextInfo(), snap.FetchedAt, snap.Statuses, snap.Incidents)
	if err != nil {
		t.Fatalf("RenderJSON failed: %v", err)
	}
	if strings.Contains(out, "eyJhbGciOiJIUzI1NiJ9") || strings.Contains(out, "sk_live_") {
		t.Fatalf("secret leaked into JSON export")
	}
	if !strings.Contains(out, `"incidents"`) || !strings.Contains(out, `"checkout-api"`) {
		t.Fatalf("expected structured incidents JSON, got:\n%s", out)
	}
}
