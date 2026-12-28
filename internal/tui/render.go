package tui

import (
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"

	"github.com/jpenagg/wreckage/internal/model"
)

func renderDiagnosisBanner(inc model.Incident, width int, roomy bool, tight bool) string {
	badgeStyle := styleBadgeInfo
	switch inc.Severity {
	case model.SeverityCritical:
		badgeStyle = styleBadgeCritical
	case model.SeverityWarning:
		badgeStyle = styleBadgeWarning
	}

	badge := badgeStyle.Render(string(inc.Badge))
	topLine := badge + "  " + styleBright.Render(truncate(inc.Diagnosis.Headline, maxInt(16, width-lipgloss.Width(badge)-2)))

	metaParts := []string{
		fmt.Sprintf("%s/%s", emptyOrDash(inc.WorkloadKind), inc.CanonicalService()),
		fmt.Sprintf("ns:%s", emptyOrDash(inc.Namespace)),
	}
	if inc.ContainerName != "" {
		metaParts = append(metaParts, "ctr:"+inc.ContainerName)
	}
	if inc.Diagnosis.ExitCode != nil {
		exitStr := fmt.Sprintf("exit:%d", *inc.Diagnosis.ExitCode)
		if inc.Diagnosis.Signal != "" {
			exitStr += "/" + inc.Diagnosis.Signal
		}
		metaParts = append(metaParts, exitStr)
	}
	if inc.AffectedPods > 1 {
		metaParts = append(metaParts, fmt.Sprintf("pods:%d", inc.AffectedPods))
	}
	if inc.Restarts > 0 {
		metaParts = append(metaParts, fmt.Sprintf("restarts:%d", inc.Restarts))
	}
	if len(inc.Sources) > 0 {
		metaParts = append(metaParts, "via:"+strings.Join(inc.Sources, "+"))
	}
	metaLine := styleMuted.Render(truncate(strings.Join(metaParts, " · "), width))

	lines := []string{topLine, metaLine}
	if inc.Diagnosis.LikelyCulprit != "" {
		if roomy && !tight {
			lines = append(lines, "")
		}
		culpritPrefix := styleWarning.Render("Likely culprit: ")
		culpritText := truncate(inc.Diagnosis.LikelyCulprit, maxInt(16, width-lipgloss.Width(culpritPrefix)))
		lines = append(lines, culpritPrefix+lipgloss.NewStyle().Foreground(colorBright).Render(culpritText))
	}
	if inc.Diagnosis.Summary != "" && width >= 64 && !tight {
		lines = append(lines, lipgloss.NewStyle().Foreground(colorText).Width(maxInt(20, width)).Render(inc.Diagnosis.Summary))
	}

	box := styleDiagnosisBoxCompact
	if roomy && !tight {
		box = styleDiagnosisBox
	}
	return box.Width(maxInt(20, width)).Render(strings.Join(lines, "\n"))
}

func renderWhatChangedTab(inc model.Incident, width int) string {
	var b strings.Builder

	diff := inc.RevisionDiff
	if diff == nil {
		b.WriteString(styleMuted.Render("No Kubernetes revision diff for this incident (workload may be healthy or surfaced from external metrics/alerts).\n\n"))
	} else if diff.NoPreviousReason != "" {
		b.WriteString(styleMuted.Render(diff.NoPreviousReason) + "\n\n")
	} else {
		header := fmt.Sprintf("Comparing %s/%s  %s  <-  %s",
			diff.WorkloadKind,
			diff.WorkloadName,
			styleCritical.Render(diff.CurrentRevision),
			styleSuccess.Render(diff.PreviousRevision),
		)
		b.WriteString(header + "\n")
		if diff.CurrentOwner != "" && diff.PreviousOwner != "" {
			b.WriteString(styleMuted.Render(fmt.Sprintf("  %s  <-  %s", diff.CurrentOwner, diff.PreviousOwner)) + "\n")
		}
		b.WriteString("\n")

		if len(diff.Changes) == 0 {
			b.WriteString(styleMuted.Render("No PodSpec changes detected between revisions (likely external dependency, traffic spike, or data/config change).\n\n"))
		} else {
			for _, ch := range diff.Changes {
				tag := styleMuted.Render(fmt.Sprintf("[%s]", strings.ToUpper(ch.Category)))
				field := styleBright.Render(ch.Field)
				suspectTag := ""
				if ch.Suspect {
					suspectTag = "  " + styleWarning.Render("<< SUSPECT")
				}
				noteTag := ""
				if ch.Note != "" {
					noteTag = "  " + styleMuted.Render("("+ch.Note+")")
				}
				b.WriteString(fmt.Sprintf("%s %s%s%s\n", tag, field, suspectTag, noteTag))
				b.WriteString(fmt.Sprintf("  %s %s\n", styleCritical.Render("-"), styleMuted.Render(truncate(ch.Before, width-6))))
				b.WriteString(fmt.Sprintf("  %s %s\n\n", styleSuccess.Render("+"), lipgloss.NewStyle().Foreground(colorBright).Render(truncate(ch.After, width-6))))
			}
		}
	}

	if len(inc.Diagnosis.NextSteps) > 0 {
		b.WriteString(styleAccent.Render("Suggested Next Steps") + "\n")
		for _, step := range inc.Diagnosis.NextSteps {
			b.WriteString("  " + styleMuted.Render("•") + " " + lipgloss.NewStyle().Foreground(colorText).Width(maxInt(20, width-4)).Render(step) + "\n")
		}
	}

	return b.String()
}

func renderLogsAndErrorsTab(inc model.Incident, errorsOnly, wrapLines, loading bool, logFilter string, logFiltering bool, logFilterView string, width int) string {
	var b strings.Builder

	if len(inc.ErrorClusters) > 0 {
		b.WriteString(styleCritical.Render(fmt.Sprintf("Critical Error Clusters (%d)", len(inc.ErrorClusters))) + "\n")
		for _, ec := range inc.ErrorClusters {
			countBadge := styleCritical.Render(fmt.Sprintf("%dx", ec.Count))
			srcBadge := styleSourcePill.Render(ec.Source)
			traceInfo := ""
			if ec.SampleTraceID != "" {
				traceInfo = "  " + styleCyan.Render("trace:"+ec.SampleTraceID)
			}
			b.WriteString(fmt.Sprintf("  %s %s%s\n", countBadge, srcBadge, traceInfo))
			b.WriteString("    " + lipgloss.NewStyle().Foreground(colorBright).Width(maxInt(20, width-6)).Render(ec.Message) + "\n")
		}
		b.WriteString("\n" + styleMuted.Render(strings.Repeat("─", maxInt(10, width))) + "\n")
	}

	sourceLabel := emptyOrDash(inc.Logs.Source)
	filterTag := styleMuted.Render("all lines")
	if errorsOnly {
		filterTag = styleCritical.Render("errors & warnings only")
	}
	wrapTag := styleMuted.Render("truncate")
	if wrapLines {
		wrapTag = styleCyan.Render("wrap")
	}
	ctrLabel := emptyOrDash(inc.Logs.Container)
	if len(inc.Containers) > 1 {
		idx := 1
		for i, c := range inc.Containers {
			if c.Name == inc.ContainerName || c.Name == inc.Logs.Container {
				idx = i + 1
				break
			}
		}
		ctrLabel = fmt.Sprintf("%s (%d/%d)", ctrLabel, idx, len(inc.Containers))
	}
	b.WriteString(fmt.Sprintf("Logs: %s  ·  Source: %s  ·  Filter: %s  ·  Lines: %s\n",
		styleBright.Render(ctrLabel),
		styleAccent.Render(strings.ToUpper(sourceLabel)),
		filterTag,
		wrapTag,
	))
	var tipParts []string
	if inc.PodName != "" && inc.ContainerName != "" {
		tipParts = append(tipParts, "[p] prev/curr")
	}
	if len(inc.Containers) > 1 {
		tipParts = append(tipParts, "[c] container")
	}
	tipParts = append(tipParts, "[/] search", "[f] errors-only", "[w] wrap")
	b.WriteString(styleMuted.Render("Press "+strings.Join(tipParts, " · ")) + "\n")

	if logFiltering {
		b.WriteString(styleAccent.Render("/ ") + logFilterView + "\n\n")
	} else if strings.TrimSpace(logFilter) != "" {
		b.WriteString(styleCyan.Render("Search: ") + styleBright.Render(logFilter) + styleMuted.Render("  (Esc to clear)") + "\n\n")
	} else {
		b.WriteString("\n")
	}

	if loading {
		b.WriteString(styleMuted.Render("Fetching logs..."))
		return b.String()
	}

	if len(inc.Logs.Lines) == 0 {
		if inc.Logs.Error != "" {
			b.WriteString(styleWarning.Render("Logs unavailable: ") + styleMuted.Render(inc.Logs.Error) + "\n")
			b.WriteString(styleMuted.Render("Tip: press [p] to switch between previous and current container logs."))
			return b.String()
		}
		b.WriteString(styleMuted.Render("No raw log lines captured for this incident."))
		return b.String()
	}

	query := strings.ToLower(strings.TrimSpace(logFilter))
	shown := 0
	maxTextWidth := maxInt(20, width-16)
	for _, l := range inc.Logs.Lines {
		if errorsOnly && l.Level == "info" {
			continue
		}
		if query != "" && !strings.Contains(strings.ToLower(l.Text), query) && !strings.Contains(strings.ToLower(l.Timestamp), query) {
			continue
		}
		shown++
		num := styleMuted.Render(fmt.Sprintf("%3d ", l.Number))
		ts := ""
		if l.Timestamp != "" {
			ts = styleMuted.Render(l.Timestamp + " ")
		}

		lineStyle := lipgloss.NewStyle().Foreground(colorText)
		switch l.Level {
		case "error":
			lineStyle = styleCritical
		case "warn":
			lineStyle = styleWarning
		}

		if wrapLines {
			wrapped := lipgloss.NewStyle().Width(maxTextWidth).Render(l.Text)
			parts := strings.Split(wrapped, "\n")
			for i, part := range parts {
				if i == 0 {
					b.WriteString(num + ts + lineStyle.Render(part) + "\n")
				} else {
					indent := strings.Repeat(" ", 4+len(l.Timestamp))
					if l.Timestamp != "" {
						indent += " "
					}
					b.WriteString(indent + lineStyle.Render(part) + "\n")
				}
			}
		} else {
			b.WriteString(num + ts + lineStyle.Render(truncate(l.Text, maxTextWidth)) + "\n")
		}
	}

	if shown == 0 {
		if query != "" {
			b.WriteString(styleMuted.Render(fmt.Sprintf("No log lines matched %q. Press [Esc] to clear search.", strings.TrimSpace(logFilter))))
		} else if errorsOnly {
			b.WriteString(styleMuted.Render("No error or warning lines matched. Press [f] to view all log lines."))
		}
	}

	return b.String()
}

func renderTracesTab(inc model.Incident, width int) string {
	if len(inc.Traces) == 0 {
		return strings.Join([]string{
			styleMuted.Render(fmt.Sprintf("No distributed traces attached for %s.", inc.CanonicalService())),
			"",
			styleMuted.Render("Graceful degradation: this service may not be OTel-instrumented yet,"),
			styleMuted.Render("or no trace source (Tempo / Jaeger / exec plugin) matched errors for it."),
			"",
			styleAccent.Render("Tip:") + " " + styleMuted.Render("Configure a Tempo/Jaeger or custom exec source in ~/.config/wreckage/config.yaml."),
		}, "\n")
	}

	var b strings.Builder
	barW := maxInt(12, minInt(28, width/3))

	for i, tr := range inc.Traces {
		if i > 0 {
			b.WriteString("\n" + styleMuted.Render(strings.Repeat("─", maxInt(10, width))) + "\n\n")
		}
		stStyle := styleCritical
		if tr.Status == "slow" {
			stStyle = styleWarning
		} else if tr.Status == "ok" {
			stStyle = styleSuccess
		}

		b.WriteString(fmt.Sprintf("%s  %s  %s  %s\n",
			stStyle.Render("["+strings.ToUpper(tr.Status)+"]"),
			styleBright.Render(tr.Operation),
			styleCyan.Render(fmt.Sprintf("%.0fms", tr.DurationMs)),
			styleMuted.Render("trace:"+tr.TraceID+" via "+tr.Source),
		))
		if tr.Error != "" {
			b.WriteString("  " + styleCritical.Render("Error: ") + lipgloss.NewStyle().Foreground(colorText).Width(maxInt(20, width-10)).Render(tr.Error) + "\n")
		}
		b.WriteString("\n")

		total := tr.DurationMs
		if total <= 0 {
			total = 1
		}
		labelW := maxInt(18, width-barW-14)
		for _, sp := range tr.Spans {
			indent := ""
			if sp.ParentID != "" {
				indent = "└─ "
			}
			label := truncate(indent+sp.Service+": "+sp.Operation, labelW)
			padLabel := label + strings.Repeat(" ", maxInt(0, labelW-len([]rune(label))))

			startCol := int(math.Round((sp.StartMs / total) * float64(barW)))
			spanCols := int(math.Round((sp.DurationMs / total) * float64(barW)))
			if startCol < 0 {
				startCol = 0
			}
			if spanCols < 1 {
				spanCols = 1
			}
			if startCol >= barW {
				startCol = barW - 1
			}
			if startCol+spanCols > barW {
				spanCols = barW - startCol
			}

			barChars := strings.Repeat("·", startCol) + strings.Repeat("█", spanCols) + strings.Repeat("·", maxInt(0, barW-startCol-spanCols))
			barStyle := lipgloss.NewStyle().Foreground(colorPrimary)
			if sp.Error {
				barStyle = lipgloss.NewStyle().Foreground(colorCritical)
			}

			b.WriteString(fmt.Sprintf("%s %s %6.0fms\n",
				lipgloss.NewStyle().Foreground(colorText).Render(padLabel),
				barStyle.Render(barChars),
				sp.DurationMs,
			))
			if sp.Error && sp.ErrorMsg != "" {
				b.WriteString("    " + styleCritical.Render("↳ "+truncate(sp.ErrorMsg, maxInt(20, width-8))) + "\n")
			}
		}
	}

	return b.String()
}

func renderAlertsMetricsTab(inc model.Incident, width int) string {
	if len(inc.Alerts) == 0 && len(inc.Metrics) == 0 {
		return strings.Join([]string{
			styleMuted.Render(fmt.Sprintf("No firing alerts or golden-signal metrics attached for %s.", inc.CanonicalService())),
			"",
			styleMuted.Render("Enable a Prometheus / Alertmanager or custom exec plugin source in"),
			styleMuted.Render("~/.config/wreckage/config.yaml to enrich incidents with alerts and sparklines."),
		}, "\n")
	}

	var b strings.Builder

	if len(inc.Alerts) > 0 {
		b.WriteString(styleCritical.Render(fmt.Sprintf("Firing Alerts (%d)", len(inc.Alerts))) + "\n\n")
		for _, al := range inc.Alerts {
			sevBadge := styleBadgeWarning.Render(al.Severity.String())
			if al.Severity == model.SeverityCritical {
				sevBadge = styleBadgeCritical.Render(al.Severity.String())
			}
			age := ""
			if !al.FiredAt.IsZero() {
				age = styleMuted.Render(" · firing " + formatAge(al.FiredAt))
			}
			b.WriteString(fmt.Sprintf("%s %s %s%s\n", sevBadge, styleBright.Render(al.Name), styleSourcePill.Render(al.Source), age))
			b.WriteString("  " + lipgloss.NewStyle().Foreground(colorText).Width(maxInt(20, width-4)).Render(al.Summary) + "\n")
			if al.RunbookURL != "" {
				b.WriteString("  " + styleMuted.Render("runbook: "+al.RunbookURL) + "\n")
			}
			b.WriteString("\n")
		}
	}

	if len(inc.Metrics) > 0 {
		b.WriteString(styleAccent.Render("Golden Signal Metrics") + "\n\n")
		for _, m := range inc.Metrics {
			valStyle := styleBright
			switch m.Status {
			case "critical":
				valStyle = styleCritical
			case "warn":
				valStyle = styleWarning
			case "ok":
				valStyle = styleSuccess
			}
			spark := renderSparkline(m.Sparkline)
			sparkStyled := valStyle.Render(spark)
			baseline := ""
			if m.Baseline != "" {
				baseline = styleMuted.Render(" (base: " + m.Baseline + ")")
			}
			b.WriteString(fmt.Sprintf("  %-20s  %s  %s%s\n",
				truncate(m.Name, 20),
				sparkStyled,
				valStyle.Render(m.Value),
				baseline,
			))
		}
	}

	return b.String()
}

var sparkBlocks = []rune("▁▂▃▄▅▆▇█")

func renderSparkline(vals []float64) string {
	if len(vals) == 0 {
		return "────────"
	}
	minV, maxV := vals[0], vals[0]
	for _, v := range vals[1:] {
		if v < minV {
			minV = v
		}
		if v > maxV {
			maxV = v
		}
	}
	span := maxV - minV
	var out strings.Builder
	for _, v := range vals {
		idx := 0
		if span > 0 {
			idx = int(math.Round(((v - minV) / span) * float64(len(sparkBlocks)-1)))
		}
		if idx < 0 {
			idx = 0
		}
		if idx >= len(sparkBlocks) {
			idx = len(sparkBlocks) - 1
		}
		out.WriteRune(sparkBlocks[idx])
	}
	return out.String()
}

func renderTimelineTab(inc model.Incident, width int) string {
	if len(inc.Timeline) == 0 {
		return styleMuted.Render("No timeline events recorded for this incident.")
	}

	var b strings.Builder
	b.WriteString(styleMuted.Render("Chronological view across rollouts, alerts, probes, crashes, and K8s events:") + "\n\n")

	for _, ev := range inc.Timeline {
		ts := styleMuted.Render(ev.Timestamp.Local().Format("15:04:05"))
		kindLabel := formatTimelineKind(ev.Kind)
		reasonStyle := lipgloss.NewStyle().Foreground(colorBright).Bold(true)
		if ev.Severity == model.SeverityCritical {
			reasonStyle = styleCritical
		} else if ev.Severity == model.SeverityWarning {
			reasonStyle = styleWarning
		}
		countStr := ""
		if ev.Count > 1 {
			countStr = styleMuted.Render(fmt.Sprintf(" (x%d)", ev.Count))
		}
		b.WriteString(fmt.Sprintf("%s  %s  %s%s\n", ts, kindLabel, reasonStyle.Render(ev.Reason), countStr))
		msg := lipgloss.NewStyle().Foreground(colorText).Width(maxInt(20, width-12)).Render(ev.Message)
		for _, line := range strings.Split(msg, "\n") {
			b.WriteString("          " + line + "\n")
		}
		b.WriteString("\n")
	}

	return b.String()
}

func formatTimelineKind(kind string) string {
	label := strings.ToUpper(kind)
	if len(label) < 7 {
		label = label + strings.Repeat(" ", 7-len(label))
	}
	switch kind {
	case "crash", "node", "alert":
		return styleCritical.Render("[" + label + "]")
	case "probe":
		return styleWarning.Render("[" + label + "]")
	case "rollout":
		return styleAccent.Render("[" + label + "]")
	default:
		return styleMuted.Render("[" + label + "]")
	}
}

func renderNodePodTab(inc model.Incident, _ int) string {
	var b strings.Builder

	b.WriteString(styleAccent.Render("Workload & Pod Overview") + "\n")
	b.WriteString(fmt.Sprintf("  Service:    %s\n", styleBright.Render(inc.CanonicalService())))
	if inc.PodName != "" {
		b.WriteString(fmt.Sprintf("  Pod:        %s\n", inc.PodName))
	}
	b.WriteString(fmt.Sprintf("  Namespace:  %s\n", emptyOrDash(inc.Namespace)))
	b.WriteString(fmt.Sprintf("  Workload:   %s/%s\n", emptyOrDash(inc.WorkloadKind), emptyOrDash(inc.WorkloadName)))
	if inc.Phase != "" {
		b.WriteString(fmt.Sprintf("  Phase:      %s\n", inc.Phase))
	}
	if !inc.PodCreatedAt.IsZero() {
		b.WriteString(fmt.Sprintf("  Age:        %s (%s)\n", formatAge(inc.PodCreatedAt), inc.PodCreatedAt.Local().Format("15:04:05")))
	}
	if !inc.LastRestartAt.IsZero() {
		b.WriteString(fmt.Sprintf("  Last crash: %s ago\n", formatAge(inc.LastRestartAt)))
	}
	b.WriteString("\n")

	if len(inc.Containers) > 0 {
		b.WriteString(styleAccent.Render("Containers") + "\n")
		for _, c := range inc.Containers {
			role := ""
			if c.Init {
				role = styleMuted.Render(" [init]")
			}
			readyDot := styleSuccess.Render("●")
			if !c.Ready {
				readyDot = styleCritical.Render("●")
			}
			b.WriteString(fmt.Sprintf("  %s %s%s  %s\n", readyDot, styleBright.Render(c.Name), role, styleMuted.Render(c.State)))
			b.WriteString(fmt.Sprintf("      image: %s\n", c.Image))
			b.WriteString(fmt.Sprintf("      cpu req/lim: %s / %s   mem req/lim: %s / %s   restarts: %d\n",
				c.CPURequest, c.CPULimit, c.MemoryRequest, c.MemoryLimit, c.Restarts))
			if c.LastExitCode != nil {
				b.WriteString(fmt.Sprintf("      last termination: %s (exit %d)\n", c.LastReason, *c.LastExitCode))
			}
		}
		b.WriteString("\n")
	}

	b.WriteString(styleAccent.Render("Node Health") + "\n")
	if inc.NodeInfo == nil {
		if inc.NodeName == "" {
			b.WriteString(styleMuted.Render("  No host node attached (unscheduled or non-K8s alert-only incident).\n"))
		} else {
			b.WriteString(fmt.Sprintf("  Node: %s %s\n", inc.NodeName, styleMuted.Render("(node details unavailable / insufficient RBAC)")))
		}
		return b.String()
	}

	n := inc.NodeInfo
	readyText := styleSuccess.Render("Ready")
	if !n.Ready {
		readyText = styleCritical.Render("NotReady")
	}
	if n.Unschedulable {
		readyText += " " + styleWarning.Render("(Cordoned)")
	}
	b.WriteString(fmt.Sprintf("  Node:        %s  [%s]\n", styleBright.Render(n.Name), readyText))
	if n.InstanceType != "" || n.Zone != "" {
		b.WriteString(fmt.Sprintf("  Location:    %s · %s\n", emptyOrDash(n.InstanceType), emptyOrDash(n.Zone)))
	}
	b.WriteString(fmt.Sprintf("  Kubelet:     %s\n", emptyOrDash(n.KubeletVersion)))
	b.WriteString(fmt.Sprintf("  Allocatable: CPU %s · Memory %s\n", emptyOrDash(n.AllocatableCPU), emptyOrDash(n.AllocatableMem)))

	if len(n.Pressures) > 0 {
		b.WriteString("  Pressures:   " + styleCritical.Render(strings.Join(n.Pressures, ", ")) + "\n")
	} else {
		b.WriteString("  Pressures:   " + styleSuccess.Render("None") + "\n")
	}

	if len(n.Conditions) > 0 {
		b.WriteString("\n  Conditions:\n")
		for _, cond := range n.Conditions {
			stStyle := styleMuted
			if cond.Type == "Ready" && cond.Status == "True" {
				stStyle = styleSuccess
			} else if cond.Type == "Ready" && cond.Status != "True" {
				stStyle = styleCritical
			} else if cond.Type != "Ready" && cond.Status == "True" {
				stStyle = styleCritical
			}
			b.WriteString(fmt.Sprintf("    %-18s %-6s %s\n", cond.Type, stStyle.Render(cond.Status), styleMuted.Render(cond.Reason)))
		}
	}

	return b.String()
}

func renderChatHistory(msgs []model.AgentMessage, width int) string {
	if len(msgs) == 0 {
		return ""
	}
	var b strings.Builder
	wrapW := maxInt(20, width-2)
	for _, msg := range msgs {
		switch msg.Role {
		case "user":
			b.WriteString(renderUserPromptBlock(msg.Content, wrapW) + "\n\n")
		case "assistant":
			b.WriteString(renderChatMarkdown(msg.Content, wrapW) + "\n")
			if len(msg.Actions) > 0 {
				b.WriteString("\n" + styleWarning.Render(fmt.Sprintf("  ↳ Extracted %d proposed action(s) — press [x] to inspect/run", len(msg.Actions))) + "\n")
			}
			b.WriteString("\n")
		default:
			b.WriteString(styleCritical.Render("Error: ") + lipgloss.NewStyle().Foreground(colorCritical).Width(wrapW-7).Render(msg.Content) + "\n\n")
		}
	}
	return b.String()
}

func renderAgentConversation(
	cachedHistory string,
	msgCount int,
	inc model.Incident,
	thinking bool,
	streamBuf string,
	backendName string,
	startedAt time.Time,
	spinView string,
	width int,
) string {
	var b strings.Builder
	wrapW := maxInt(20, width-2)

	if msgCount == 0 && !thinking {
		sources := strings.Join(inc.Sources, ", ")
		if sources == "" {
			sources = "incident context"
		}
		b.WriteString(styleMuted.Render(fmt.Sprintf("Ask anything about %s — redacted context attached (%s).", inc.CanonicalService(), sources)))
		return b.String()
	}

	b.WriteString(cachedHistory)

	if thinking {
		if strings.TrimSpace(streamBuf) != "" {
			b.WriteString(renderChatMarkdown(streamBuf, wrapW) + "\n\n")
		}
		elapsed := ""
		if !startedAt.IsZero() {
			if sec := int(time.Since(startedAt).Seconds()); sec >= 1 {
				elapsed = fmt.Sprintf(" · %ds", sec)
			}
		}
		label := emptyOrDash(backendName)
		if strings.TrimSpace(streamBuf) != "" {
			b.WriteString(spinView + " " + styleMuted.Render(label+" streaming"+elapsed+" · [Ctrl+X] cancel"))
		} else {
			b.WriteString(spinView + " " + styleMuted.Render(label+" thinking"+elapsed+" · [Ctrl+X] cancel"))
		}
	}

	return strings.TrimRight(b.String(), "\n")
}

// renderUserPromptBlock styles a user prompt like OpenCode: lightly shaded surface with a left accent stripe, no "You:" label.
func renderUserPromptBlock(content string, width int) string {
	textW := maxInt(16, width-4)
	wrapped := lipgloss.NewStyle().Width(textW).Render(strings.TrimSpace(content))
	stripe := lipgloss.NewStyle().Foreground(colorPrimary).Background(colorBgPrompt).Bold(true).Render("┃ ")
	rowStyle := lipgloss.NewStyle().Foreground(colorBright).Background(colorBgPrompt).Width(maxInt(16, width-2))

	rawLines := strings.Split(wrapped, "\n")
	out := make([]string, 0, len(rawLines))
	for _, l := range rawLines {
		out = append(out, paintSolidBg(stripe+rowStyle.Render(l), ansiBgPrompt))
	}
	return strings.Join(out, "\n")
}

// renderChatMarkdown cleanly formats **bold**, `inline code`, and fenced ```bash blocks
// so AI replies look crisp in the terminal without raw markdown syntax clutter.
func renderChatMarkdown(raw string, width int) string {
	lines := strings.Split(strings.TrimSpace(raw), "\n")
	var out []string
	inCode := false
	codeStripe := lipgloss.NewStyle().Foreground(colorCyan).Background(colorBgPrompt).Render("  │ ")
	codeRow := lipgloss.NewStyle().Foreground(colorCyan).Background(colorBgPrompt).Width(maxInt(16, width-4))

	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") {
			inCode = !inCode
			continue
		}
		if inCode {
			out = append(out, paintSolidBg(codeStripe+codeRow.Render(truncate(line, maxInt(16, width-6))), ansiBgPrompt))
			continue
		}
		formatted := styleInlineMarkdown(line)
		out = append(out, lipgloss.NewStyle().Foreground(colorText).Width(width).Render(formatted))
	}
	return strings.Join(out, "\n")
}

func styleInlineMarkdown(line string) string {
	// Render **bold** spans cleanly.
	var b strings.Builder
	rest := line
	for {
		start := strings.Index(rest, "**")
		if start < 0 {
			b.WriteString(styleInlineCode(rest))
			break
		}
		end := strings.Index(rest[start+2:], "**")
		if end < 0 {
			b.WriteString(styleInlineCode(rest))
			break
		}
		b.WriteString(styleInlineCode(rest[:start]))
		b.WriteString(styleBright.Render(rest[start+2 : start+2+end]))
		rest = rest[start+2+end+2:]
	}
	return b.String()
}

func styleInlineCode(s string) string {
	var b strings.Builder
	rest := s
	for {
		start := strings.IndexByte(rest, '`')
		if start < 0 {
			b.WriteString(rest)
			break
		}
		end := strings.IndexByte(rest[start+1:], '`')
		if end < 0 {
			b.WriteString(rest)
			break
		}
		b.WriteString(rest[:start])
		b.WriteString(styleCyan.Render(rest[start+1 : start+1+end]))
		rest = rest[start+1+end+1:]
	}
	return b.String()
}

func formatAge(t time.Time) string {
	if t.IsZero() {
		return "-"
	}
	d := time.Since(t)
	if d < 0 {
		d = 0
	}
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh%dm", int(d.Hours()), int(d.Minutes())%60)
	default:
		return fmt.Sprintf("%dd", int(d.Hours())/24)
	}
}

func truncate(s string, maxLen int) string {
	if maxLen <= 0 {
		return ""
	}
	runes := []rune(s)
	if len(runes) <= maxLen {
		return s
	}
	if maxLen == 1 {
		return "…"
	}
	return string(runes[:maxLen-1]) + "…"
}

func emptyOrDash(s string) string {
	if strings.TrimSpace(s) == "" {
		return "-"
	}
	return s
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
