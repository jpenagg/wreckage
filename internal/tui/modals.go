package tui

import (
	"fmt"
	"strings"

	"github.com/jpenagg/wreckage/internal/model"
)

func (m Model) renderElevateModal() string {
	demoNote := ""
	if m.guard.IsDemoDryRun() {
		demoNote = styleWarning.Render("  • Demo mode active: elevated commands run as safe [DEMO DRY-RUN] simulations")
	}
	lines := []string{
		styleCritical.Render("ELEVATE PRIVILEGES? (RO → ELEVATED)"),
		"",
		"wreckage runs strictly READ-ONLY by default.",
		"Enabling Elevated Mode allows running user-approved commands from [x] Actions.",
		"",
		styleWarning.Render("Safety guardrails remain active:"),
		"  • Every command still requires explicit [y/N] confirmation",
		"  • Every execution is logged to your local audit log",
		"  • Press Ctrl+E anytime to drop immediately back to RO",
	}
	if demoNote != "" {
		lines = append(lines, demoNote)
	}
	lines = append(lines, "", styleBright.Render("Press [y] to elevate, or [n] / Esc to stay Read-Only"))
	return styleDangerModal.Render(strings.Join(lines, "\n"))
}

func (m Model) renderActionModal() string {
	inc, ok := m.currentIncident()
	if !ok {
		return ""
	}
	modeBadge := styleROBadge.Render("RO")
	if m.guard.IsElevated() {
		modeBadge = styleElevatedBadge.Render("ELEVATED")
	}

	var lines []string
	header := styleBright.Render("Proposed Actions for "+inc.CanonicalService()) + "  " + modeBadge
	if m.guard.IsDemoDryRun() {
		header += " " + styleDemoTag.Render("DRY-RUN")
	}
	lines = append(lines, header, "")

	maxShow := 4
	if m.height >= 34 {
		maxShow = 6
	}
	start, end := visibleWindow(len(inc.ProposedActions), m.actionCursor, maxShow)
	if len(inc.ProposedActions) > maxShow {
		lines = append(lines, styleMuted.Render(fmt.Sprintf("Showing %d-%d of %d actions (j/k to scroll)", start+1, end, len(inc.ProposedActions))))
	}

	for i := start; i < end; i++ {
		act := inc.ProposedActions[i]
		prefix := "  "
		if i == m.actionCursor {
			prefix = styleAccent.Render("▌ ")
		}
		riskStyle := styleSuccess
		switch act.Risk {
		case "high":
			riskStyle = styleCritical
		case "medium":
			riskStyle = styleWarning
		}
		riskTag := riskStyle.Render("[" + strings.ToUpper(emptyOrDash(act.Risk)) + "]")
		lines = append(lines, fmt.Sprintf("%s%s %s", prefix, riskTag, styleBright.Render(truncate(act.Title, 58))))
		lines = append(lines, "      "+styleCyan.Render(truncate(act.Command, 64)))
		if act.Reason != "" {
			lines = append(lines, "      "+styleMuted.Render(truncate(act.Reason, 64)))
		}
	}

	if m.actionConfirming && m.actionCursor >= 0 && m.actionCursor < len(inc.ProposedActions) {
		lines = append(lines, "",
			styleCritical.Render("CONFIRM EXECUTION: "+truncate(inc.ProposedActions[m.actionCursor].Command, 60)),
			styleBright.Render("Press [y] to run now, or [n] to cancel"),
		)
	} else if m.actionRunning {
		lines = append(lines, "", m.spinner.View()+" Executing approved command...")
	} else {
		if m.actionLastErr != "" {
			lines = append(lines, "", styleCritical.Render("Error: "+truncate(m.actionLastErr, 70)))
		}
		if m.actionLastOutput != "" {
			lines = append(lines, "", styleSuccess.Render("Output:"))
			for _, outLine := range clampLines(m.actionLastOutput, 6, 72) {
				lines = append(lines, "  "+styleMuted.Render(outLine))
			}
		}
		execHint := "Enter execute (blocked in RO — Ctrl+E to elevate)"
		if m.guard.IsElevated() {
			execHint = "Enter confirm & execute"
		}
		lines = append(lines, "", styleMuted.Render("j/k select · c copy · "+execHint+" · Esc close"))
	}

	return styleModal.Render(strings.Join(lines, "\n"))
}

func (m Model) renderAgentPickerModal() string {
	activeName := ""
	if m.agentBackend != nil {
		activeName = m.agentBackend.Name()
	}

	lines := []string{
		styleBright.Render("Connect AI Backend") + "  " + styleAgentBadge.Render(truncate(activeName, 24)),
		styleMuted.Render("Switch AI provider live without restarting wreckage:"),
		"",
	}

	for i, opt := range m.agentOptions {
		prefix := "  "
		if i == m.agentCursor {
			prefix = styleAccent.Render("▌ ")
		}

		dot := styleMuted.Render("○")
		labelStyle := styleMuted
		if opt.Available {
			dot = styleSuccess.Render("●")
			labelStyle = styleBright
		}

		activeTag := ""
		if opt.Backend != nil && opt.Backend.Name() == activeName {
			activeTag = " " + styleCyan.Render("★ active")
		}

		lines = append(lines, fmt.Sprintf("%s%s %-22s %s%s",
			prefix,
			dot,
			labelStyle.Render(truncate(opt.Label, 22)),
			styleMuted.Render(truncate(opt.Detail, 34)),
			activeTag,
		))
	}

	if m.agentPickerErr != "" {
		lines = append(lines, "", styleWarning.Render(truncate(m.agentPickerErr, 72)))
	}
	lines = append(lines, "", styleMuted.Render("j/k select · Enter connect · Esc cancel"))
	return styleModal.Render(strings.Join(lines, "\n"))
}

func (m Model) renderHelpModal() string {
	help := strings.Join([]string{
		styleBright.Render("WRECKAGE — Keyboard Shortcuts"),
		"",
		styleAccent.Render("Navigation"),
		"  Space / :         Open Command Palette (search any action)",
		"  j / k, ↑ / ↓      Select signal (inbox) or scroll (evidence)",
		"  J / K, PgUp/PgDn  Scroll evidence pane without leaving inbox",
		"  Tab / Shift+Tab   Cycle focus forward / backward (Signals ↔ Evidence ↔ AI)",
		"  1 - 6             Diff / Logs / Traces / Alerts / Timeline / Node",
		"  [ / ]             Cycle tabs left / right",
		"",
		styleAccent.Render("AI Agent, Layout & Safety"),
		"  a                 Focus per-signal AI prompt (Esc/Tab returns)",
		"  z / Z             Full-height Evidence box · Full-height AI box",
		"  Ctrl+A            Cycle layout: Split → Full AI → Full Evidence",
		"  A / Ctrl+P        Connect or switch AI backend live",
		"  x                 Inspect, copy, or run proposed actions",
		"  Ctrl+E            Elevate privileges (RO ↔ ELEVATED)",
		"",
		styleAccent.Render("Triage Utilities"),
		"  /                 Filter inbox (Esc clears active filter)",
		"  p / f / w         Prev/curr logs · errors-only · wrap log lines",
		"  e                 Export redacted Markdown report (clipboard + file)",
		"  n / r             Switch namespace · refresh all sources",
		"  q / Ctrl+C        Quit",
		"",
		styleMuted.Render("Press Esc or ? to close"),
	}, "\n")
	return styleModal.Render(help)
}

func (m Model) renderNamespaceModal() string {
	var lines []string
	maxShow := 14
	if m.height > 0 {
		maxShow = maxInt(5, minInt(16, m.height-10))
	}
	start, end := visibleWindow(len(m.namespaces), m.nsCursor, maxShow)

	title := styleBright.Render("Select Namespace")
	if len(m.namespaces) > maxShow {
		title += "  " + styleMuted.Render(fmt.Sprintf("(%d-%d of %d)", start+1, end, len(m.namespaces)))
	}
	lines = append(lines, title, "")
	for i := start; i < end; i++ {
		ns := m.namespaces[i]
		label := ns
		if label == "" {
			label = "<all namespaces>"
		}
		prefix := "  "
		if i == m.nsCursor {
			prefix = styleAccent.Render("> ")
			label = styleBright.Render(label)
		}
		lines = append(lines, prefix+label)
	}
	lines = append(lines, "", styleMuted.Render("j/k select · Enter apply · Esc cancel"))
	return styleModal.Render(strings.Join(lines, "\n"))
}

func visibleWindow(total, cursor, maxShow int) (start, end int) {
	if total <= 0 || maxShow <= 0 {
		return 0, 0
	}
	if total <= maxShow {
		return 0, total
	}
	if cursor >= maxShow {
		start = cursor - maxShow + 1
	}
	if start+maxShow > total {
		start = total - maxShow
	}
	if start < 0 {
		start = 0
	}
	end = start + maxShow
	if end > total {
		end = total
	}
	return start, end
}

func clampLines(raw string, maxLines, maxCols int) []string {
	rawLines := strings.Split(strings.TrimRight(raw, "\r\n"), "\n")
	if len(rawLines) > maxLines {
		rawLines = append(rawLines[:maxLines-1], fmt.Sprintf("... (%d more lines)", len(rawLines)-(maxLines-1)))
	}
	out := make([]string, 0, len(rawLines))
	for _, l := range rawLines {
		out = append(out, truncate(strings.TrimRight(l, "\r"), maxCols))
	}
	return out
}

func appendUniqueActions(dst *[]model.ProposedAction, incoming []model.ProposedAction) {
	seen := make(map[string]struct{}, len(*dst))
	for _, a := range *dst {
		seen[a.Command] = struct{}{}
	}
	for _, a := range incoming {
		if _, ok := seen[a.Command]; ok {
			continue
		}
		seen[a.Command] = struct{}{}
		*dst = append(*dst, a)
	}
}
