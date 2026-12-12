package export

import (
	"context"
	"strings"
	"testing"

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
