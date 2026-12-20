package export

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/jpenagg/wreckage/internal/model"
	"github.com/jpenagg/wreckage/internal/redact"
)

// RenderMarkdown produces a clean, secret-redacted incident triage report for Slack, postmortems,
// or attaching as structured context into an AI agent prompt.
func RenderMarkdown(inc model.Incident, cluster model.ClusterInfo) string {
	var b strings.Builder

	titleTarget := inc.CanonicalService()
	if inc.Namespace != "" {
		titleTarget = inc.Namespace + "/" + titleTarget
	}
	fmt.Fprintf(&b, "# Incident Triage: `%s`\n\n", titleTarget)
	fmt.Fprintf(&b, "- **Status:** `%s` (%s)\n", inc.Badge, inc.Severity)
	if inc.PodName != "" {
		fmt.Fprintf(&b, "- **Workload / Pod:** `%s/%s` · pod `%s` (container `%s`)\n", inc.WorkloadKind, inc.WorkloadName, inc.PodName, inc.ContainerName)
	} else if inc.WorkloadName != "" {
		fmt.Fprintf(&b, "- **Workload:** `%s/%s`\n", inc.WorkloadKind, inc.WorkloadName)
	}
	if len(inc.Sources) > 0 {
		fmt.Fprintf(&b, "- **Sources:** `%s`\n", strings.Join(inc.Sources, "`, `"))
	}
	if cluster.Context != "" {
		fmt.Fprintf(&b, "- **Cluster / Context:** `%s`\n", cluster.Context)
	}
	if inc.NodeName != "" {
		fmt.Fprintf(&b, "- **Node:** `%s`\n", inc.NodeName)
	}
	if inc.Restarts > 0 {
		fmt.Fprintf(&b, "- **Restarts:** %d\n", inc.Restarts)
	}
	fmt.Fprintf(&b, "- **Captured At:** %s\n\n", time.Now().UTC().Format(time.RFC3339))

	b.WriteString("## Diagnosis\n\n")
	fmt.Fprintf(&b, "**%s**\n\n", inc.Diagnosis.Headline)
	if inc.Diagnosis.ExitCode != nil {
		sig := ""
		if inc.Diagnosis.Signal != "" {
			sig = " (" + inc.Diagnosis.Signal + ")"
		}
		fmt.Fprintf(&b, "- **Exit Code:** `%d`%s\n", *inc.Diagnosis.ExitCode, sig)
	}
	if inc.Diagnosis.LikelyCulprit != "" {
		fmt.Fprintf(&b, "- **Likely Culprit:** %s\n", inc.Diagnosis.LikelyCulprit)
	}
	if inc.Diagnosis.Summary != "" {
		fmt.Fprintf(&b, "\n%s\n", inc.Diagnosis.Summary)
	}
	if len(inc.Diagnosis.NextSteps) > 0 {
		b.WriteString("\n### Suggested Next Steps\n")
		for _, step := range inc.Diagnosis.NextSteps {
			fmt.Fprintf(&b, "- %s\n", step)
		}
	}
	b.WriteString("\n")

	if len(inc.Alerts) > 0 || len(inc.Metrics) > 0 {
		b.WriteString("## Alerts & Metrics\n\n")
		for _, al := range inc.Alerts {
			fmt.Fprintf(&b, "- **[%s · %s]** `%s` (%s) — %s\n", strings.ToUpper(al.State), al.Severity, al.Name, al.Source, al.Summary)
		}
		if len(inc.Metrics) > 0 {
			b.WriteString("\n| Metric | Value | Baseline | Source |\n| --- | --- | --- | --- |\n")
			for _, m := range inc.Metrics {
				fmt.Fprintf(&b, "| %s | `%s` | `%s` | %s |\n", escapePipe(m.Name), escapePipe(m.Value), escapePipe(m.Baseline), escapePipe(m.Source))
			}
		}
		b.WriteString("\n")
	}

	b.WriteString("## What Changed\n\n")
	if inc.RevisionDiff == nil {
		b.WriteString("_No revision diff available._\n\n")
	} else if inc.RevisionDiff.NoPreviousReason != "" {
		fmt.Fprintf(&b, "_%s_\n\n", inc.RevisionDiff.NoPreviousReason)
	} else if len(inc.RevisionDiff.Changes) == 0 {
		fmt.Fprintf(&b, "_No PodSpec differences detected between %s and %s._\n\n", inc.RevisionDiff.PreviousRevision, inc.RevisionDiff.CurrentRevision)
	} else {
		fmt.Fprintf(&b, "Comparing `%s/%s` **%s** vs **%s**:\n\n",
			inc.RevisionDiff.WorkloadKind,
			inc.RevisionDiff.WorkloadName,
			inc.RevisionDiff.CurrentRevision,
			inc.RevisionDiff.PreviousRevision,
		)
		b.WriteString("| Field | Before | After | Note |\n")
		b.WriteString("| --- | --- | --- | --- |\n")
		for _, ch := range inc.RevisionDiff.Changes {
			note := ch.Note
			if ch.Suspect && note == "" {
				note = "suspect"
			}
			fmt.Fprintf(&b, "| `%s` | `%s` | `%s` | %s |\n",
				escapePipe(ch.Field),
				escapePipe(ch.Before),
				escapePipe(ch.After),
				escapePipe(note),
			)
		}
		b.WriteString("\n")
	}

	if len(inc.Traces) > 0 {
		b.WriteString("## Traces\n\n")
		for _, tr := range inc.Traces {
			fmt.Fprintf(&b, "- Trace `%s` (`%s`, %.0fms, status=`%s`): %s\n", tr.TraceID, tr.Operation, tr.DurationMs, tr.Status, tr.Error)
			for _, sp := range tr.Spans {
				errNote := ""
				if sp.Error {
					errNote = " [ERR: " + sp.ErrorMsg + "]"
				}
				fmt.Fprintf(&b, "  - `%s` → `%s` (start=%.0fms dur=%.0fms)%s\n", sp.Service, sp.Operation, sp.StartMs, sp.DurationMs, errNote)
			}
		}
		b.WriteString("\n")
	}

	if len(inc.ErrorClusters) > 0 {
		b.WriteString("## Critical Error Clusters\n\n")
		for _, ec := range inc.ErrorClusters {
			traceSuffix := ""
			if ec.SampleTraceID != "" {
				traceSuffix = fmt.Sprintf(" (trace `%s`)", ec.SampleTraceID)
			}
			fmt.Fprintf(&b, "- **%dx** `[%s]` %s%s\n", ec.Count, ec.Source, ec.Message, traceSuffix)
		}
		b.WriteString("\n")
	}

	b.WriteString("## Timeline\n\n")
	if len(inc.Timeline) == 0 {
		b.WriteString("_No timeline events recorded._\n\n")
	} else {
		for _, ev := range inc.Timeline {
			ts := ev.Timestamp.UTC().Format("15:04:05")
			count := ""
			if ev.Count > 1 {
				count = fmt.Sprintf(" (x%d)", ev.Count)
			}
			fmt.Fprintf(&b, "- `%s` **[%s]** `%s`%s — %s\n", ts, strings.ToUpper(ev.Kind), ev.Reason, count, ev.Message)
		}
		b.WriteString("\n")
	}

	b.WriteString("## Logs\n\n")
	if len(inc.Logs.Lines) == 0 {
		if inc.Logs.Error != "" {
			fmt.Fprintf(&b, "_Unavailable: %s_\n\n", inc.Logs.Error)
		} else {
			b.WriteString("_No log lines captured._\n\n")
		}
	} else {
		start := 0
		if len(inc.Logs.Lines) > 40 {
			start = len(inc.Logs.Lines) - 40
		}
		shownCount := len(inc.Logs.Lines) - start
		fmt.Fprintf(&b, "Source: `%s` logs for `%s` (last %d lines)\n\n```text\n", inc.Logs.Source, inc.Logs.Container, shownCount)
		for _, l := range inc.Logs.Lines[start:] {
			if l.Timestamp != "" {
				fmt.Fprintf(&b, "%s %s\n", l.Timestamp, l.Text)
			} else {
				fmt.Fprintf(&b, "%s\n", l.Text)
			}
		}
		b.WriteString("```\n\n")
	}

	return redact.Scrub(b.String())
}

// SaveAndCopy writes the Markdown report to a local file and attempts to copy it to the system clipboard.
func SaveAndCopy(inc model.Incident, cluster model.ClusterInfo) (filePath string, copied bool, err error) {
	md := RenderMarkdown(inc, cluster)
	safeName := sanitizeFilename(inc.CanonicalService())
	if inc.PodName != "" {
		safeName = sanitizeFilename(inc.PodName)
	}
	filePath = filepath.Join(".", fmt.Sprintf("wreckage-report-%s.md", safeName))
	if writeErr := os.WriteFile(filePath, []byte(md), 0o644); writeErr != nil {
		return "", false, writeErr
	}
	copied = CopyToClipboard(md)
	return filePath, copied, nil
}

// CopyToClipboard copies text using wl-copy, xclip, xsel, or pbcopy when available.
func CopyToClipboard(text string) bool {
	var candidates [][]string
	if runtime.GOOS == "darwin" {
		candidates = [][]string{{"pbcopy"}}
	} else {
		if os.Getenv("WAYLAND_DISPLAY") != "" {
			candidates = [][]string{
				{"wl-copy"},
				{"xclip", "-selection", "clipboard"},
				{"xsel", "--clipboard", "--input"},
			}
		} else {
			candidates = [][]string{
				{"xclip", "-selection", "clipboard"},
				{"xsel", "--clipboard", "--input"},
				{"wl-copy"},
			}
		}
	}

	for _, args := range candidates {
		if _, err := exec.LookPath(args[0]); err != nil {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		cmd := exec.CommandContext(ctx, args[0], args[1:]...)
		cmd.Stdin = strings.NewReader(text)
		err := cmd.Run()
		cancel()
		if err == nil {
			return true
		}
	}
	return false
}

func sanitizeFilename(s string) string {
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteRune('-')
		}
	}
	return b.String()
}

func escapePipe(s string) string {
	s = strings.ReplaceAll(s, "\r\n", " ; ")
	s = strings.ReplaceAll(s, "\n", " ; ")
	s = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(s), ";"))
	return strings.ReplaceAll(s, "|", "\\|")
}
