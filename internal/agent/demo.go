package agent

import (
	"context"
	"fmt"
	"strings"

	"github.com/jpenagg/wreckage/internal/model"
)

// DemoBackend provides an instant, context-aware offline triage assistant that inspects
// the selected incident's actual diffs, traces, alerts, and logs so the embedded prompt
// works cleanly out of the box even without API keys or a live LLM CLI.
type DemoBackend struct{}

func NewDemoBackend() *DemoBackend { return &DemoBackend{} }

func (d *DemoBackend) Name() string { return "wreckage-demo-ai" }

func (d *DemoBackend) Ask(_ context.Context, req Request) (Response, error) {
	inc := req.Incident
	q := strings.ToLower(strings.TrimSpace(req.Prompt))
	svc := inc.CanonicalService()

	var b strings.Builder

	switch {
	case strings.Contains(q, "slack") || strings.Contains(q, "update") || strings.Contains(q, "postmortem") || strings.Contains(q, "summary"):
		fmt.Fprintf(&b, "**Slack Incident Update — `%s/%s`**\n", inc.Namespace, svc)
		fmt.Fprintf(&b, "• **Impact:** %s (%s)\n", inc.Diagnosis.Headline, inc.Badge)
		if inc.Diagnosis.LikelyCulprit != "" {
			fmt.Fprintf(&b, "• **Root cause:** %s\n", inc.Diagnosis.LikelyCulprit)
		}
		if len(inc.Alerts) > 0 {
			fmt.Fprintf(&b, "• **Active alert:** %s — %s\n", inc.Alerts[0].Name, inc.Alerts[0].Summary)
		}
		if len(inc.ProposedActions) > 0 {
			fmt.Fprintf(&b, "• **Mitigation:** `%s`\n", inc.ProposedActions[0].Command)
		}

	case strings.Contains(q, "trace") || strings.Contains(q, "latency") || strings.Contains(q, "slow") || strings.Contains(q, "span"):
		if len(inc.Traces) == 0 {
			fmt.Fprintf(&b, "No distributed traces are attached to `%s` (this service doesn't appear to be instrumented or matched in Tempo/Jaeger).\n", svc)
			b.WriteString("Falling back to K8s/log signals: " + inc.Diagnosis.Headline + ".")
		} else {
			tr := inc.Traces[0]
			fmt.Fprintf(&b, "Trace `%s` (`%s`, %.0fms) shows the bottleneck:\n", tr.TraceID, tr.Operation, tr.DurationMs)
			hasChild := make(map[string]bool, len(tr.Spans))
			for _, sp := range tr.Spans {
				if sp.ParentID != "" {
					hasChild[sp.ParentID] = true
				}
			}
			var hotspot model.Span
			for _, sp := range tr.Spans {
				if !hasChild[sp.SpanID] && sp.DurationMs >= hotspot.DurationMs {
					hotspot = sp
				}
			}
			if hotspot.Operation == "" && len(tr.Spans) > 0 {
				hotspot = tr.Spans[0]
			}
			for _, sp := range tr.Spans {
				flag := "ok"
				if sp.Error {
					flag = "ERR: " + sp.ErrorMsg
				}
				fmt.Fprintf(&b, "• `%s` → `%s` (%.0fms) [%s]\n", sp.Service, sp.Operation, sp.DurationMs, flag)
			}
			if hotspot.Operation != "" {
				fmt.Fprintf(&b, "\nHotspot: `%s/%s` accounts for %.0fms of %.0fms total.", hotspot.Service, hotspot.Operation, hotspot.DurationMs, tr.DurationMs)
			}
		}

	case strings.Contains(q, "diff") || strings.Contains(q, "change"):
		if inc.RevisionDiff == nil || len(inc.RevisionDiff.Changes) == 0 {
			fmt.Fprintf(&b, "No PodSpec revision diff exists for `%s` — this failure isn't tied to a recent Kubernetes manifest change.\n", svc)
			if len(inc.Alerts) > 0 {
				fmt.Fprintf(&b, "Look at firing alert `%s`: %s", inc.Alerts[0].Name, inc.Alerts[0].Summary)
			}
		} else {
			fmt.Fprintf(&b, "**Revision Diff Breakdown (`%s` ← `%s`)**:\n", inc.RevisionDiff.CurrentRevision, inc.RevisionDiff.PreviousRevision)
			for _, ch := range inc.RevisionDiff.Changes {
				tag := ""
				if ch.Suspect {
					tag = " **[SUSPECT]**"
				}
				fmt.Fprintf(&b, "• `%s`: `%s` → `%s`%s\n", ch.Field, ch.Before, ch.After, tag)
			}
			if inc.Diagnosis.LikelyCulprit != "" {
				fmt.Fprintf(&b, "\nMost likely trigger: %s.", inc.Diagnosis.LikelyCulprit)
			}
		}

	case strings.Contains(q, "rollback") || strings.Contains(q, "fix") || strings.Contains(q, "mitigat") || strings.Contains(q, "command"):
		kubectl := req.Cluster.KubectlPrefix()
		if inc.WorkloadKind == "Deployment" && inc.RevisionDiff != nil && len(inc.RevisionDiff.Changes) > 0 {
			fmt.Fprintf(&b, "Fastest safe mitigation for `%s` is rolling back `%s` to `%s`:\n\n",
				svc, inc.RevisionDiff.CurrentRevision, inc.RevisionDiff.PreviousRevision)
			fmt.Fprintf(&b, "```bash\n%s rollout undo deployment/%s -n %s\n```\n\n", kubectl, inc.WorkloadName, inc.Namespace)
			fmt.Fprintf(&b, "Verify recovery:\n```bash\n%s rollout status deployment/%s -n %s\n```", kubectl, inc.WorkloadName, inc.Namespace)
		} else if len(inc.ProposedActions) > 0 {
			fmt.Fprintf(&b, "Recommended action for `%s` (%s):\n\n```bash\n%s\n```", svc, inc.ProposedActions[0].Reason, inc.ProposedActions[0].Command)
		} else {
			fmt.Fprintf(&b, "Inspect live workload state for `%s`:\n\n```bash\n%s describe pod %s -n %s\n```", svc, kubectl, inc.PodName, inc.Namespace)
		}

	default:
		// General root-cause synthesis correlating all attached signals.
		fmt.Fprintf(&b, "**Root Cause Analysis for `%s/%s`** *(sources: %s)*\n", inc.Namespace, svc, strings.Join(inc.Sources, ", "))
		fmt.Fprintf(&b, "• **Signal:** %s\n", inc.Diagnosis.Headline)
		if inc.Diagnosis.LikelyCulprit != "" {
			fmt.Fprintf(&b, "• **Culprit:** %s\n", inc.Diagnosis.LikelyCulprit)
		}
		if inc.RevisionDiff != nil && len(inc.RevisionDiff.Changes) > 0 {
			var suspects []string
			for _, ch := range inc.RevisionDiff.Changes {
				if ch.Suspect {
					suspects = append(suspects, fmt.Sprintf("`%s` (%s → %s)", ch.Field, ch.Before, ch.After))
				}
			}
			if len(suspects) > 0 {
				fmt.Fprintf(&b, "• **Correlated change:** %s\n", strings.Join(suspects, ", "))
			}
		}
		if len(inc.Traces) > 0 {
			fmt.Fprintf(&b, "• **Trace evidence:** `%s` took %.0fms (%s)\n", inc.Traces[0].Operation, inc.Traces[0].DurationMs, inc.Traces[0].Error)
		}
		if len(inc.ErrorClusters) > 0 {
			fmt.Fprintf(&b, "• **Top error (%dx):** %s\n", inc.ErrorClusters[0].Count, inc.ErrorClusters[0].Message)
		}
		if len(inc.ProposedActions) > 0 {
			fmt.Fprintf(&b, "\nSuggested command (press `x` to inspect/run when elevated):\n```bash\n%s\n```", inc.ProposedActions[0].Command)
		}
	}

	text := b.String()
	return Response{
		Text:    text,
		Backend: d.Name(),
		Actions: ExtractProposedActions(text, d.Name()),
	}, nil
}
