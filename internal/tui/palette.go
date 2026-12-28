package tui

import (
	"fmt"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

type paletteCommand struct {
	ID       string
	Category string
	Title    string
	Hint     string
}

func (m *Model) openPalette() {
	elevateTitle := "Elevate privileges (RO -> ELEVATED)"
	if m.guard.IsElevated() {
		elevateTitle = "Drop privileges back to READ-ONLY (RO)"
	}

	items := []paletteCommand{
		{ID: "ai-focus", Category: "AI", Title: "Open / focus per-signal AI drawer", Hint: "a"},
		{ID: "ai-connect", Category: "AI", Title: "Connect or switch AI backend", Hint: "A"},
		{ID: "ai-cancel", Category: "AI", Title: "Cancel in-flight AI request", Hint: "Ctrl+X"},
		{ID: "zoom-evidence", Category: "Layout", Title: "Hide AI drawer (full-height Evidence)", Hint: "Esc"},
		{ID: "zoom-split", Category: "Layout", Title: "Split view (Evidence + AI)", Hint: "z"},
		{ID: "zoom-ai", Category: "Layout", Title: "Full-height AI box", Hint: "Z"},
		{ID: "actions", Category: "Actions", Title: "Inspect, copy, or run proposed fixes", Hint: "x"},
		{ID: "elevate", Category: "Safety", Title: elevateTitle, Hint: "Ctrl+E"},
		{ID: "ns", Category: "Cluster", Title: "Switch namespace", Hint: "n"},
		{ID: "refresh", Category: "Cluster", Title: "Refresh all signal sources now", Hint: "r"},
		{ID: "watch", Category: "Cluster", Title: "Toggle auto-refresh watch mode", Hint: "R"},
		{ID: "logs-prev", Category: "Logs", Title: "Toggle previous / current container logs", Hint: "p"},
		{ID: "logs-ctr", Category: "Logs", Title: "Switch container on Logs tab", Hint: "c"},
		{ID: "logs-err", Category: "Logs", Title: "Toggle errors & warnings log filter", Hint: "f"},
		{ID: "logs-wrap", Category: "Logs", Title: "Toggle log line wrap", Hint: "w"},
		{ID: "export", Category: "Export", Title: "Save & copy redacted Markdown report", Hint: "e"},
		{ID: "help", Category: "Help", Title: "Show keyboard shortcuts", Hint: "?"},
	}

	m.paletteItems = items
	m.paletteInput.SetValue("")
	m.paletteInput.Focus()
	m.paletteCur = 0
	m.filterPalette()
	m.showPalette = true
}

func (m *Model) filterPalette() {
	q := strings.ToLower(strings.TrimSpace(m.paletteInput.Value()))
	m.paletteFilt = m.paletteFilt[:0]
	for i, item := range m.paletteItems {
		hay := strings.ToLower(item.Category + " " + item.Title + " " + item.Hint)
		if q == "" || strings.Contains(hay, q) {
			m.paletteFilt = append(m.paletteFilt, i)
		}
	}
	if m.paletteCur >= len(m.paletteFilt) {
		m.paletteCur = maxInt(0, len(m.paletteFilt)-1)
	}
}

func (m Model) handlePaletteKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	key := msg.String()
	switch key {
	case "esc":
		m.showPalette = false
		m.paletteInput.Blur()
		return m, nil
	case "up", "ctrl+p", "ctrl+k":
		if m.paletteCur > 0 {
			m.paletteCur--
		}
		return m, nil
	case "down", "ctrl+n", "ctrl+j":
		if m.paletteCur < len(m.paletteFilt)-1 {
			m.paletteCur++
		}
		return m, nil
	case "enter":
		if len(m.paletteFilt) == 0 || m.paletteCur < 0 || m.paletteCur >= len(m.paletteFilt) {
			m.showPalette = false
			m.paletteInput.Blur()
			return m, nil
		}
		chosen := m.paletteItems[m.paletteFilt[m.paletteCur]]
		m.showPalette = false
		m.paletteInput.Blur()
		return m.runPaletteCommand(chosen)
	default:
		var cmd tea.Cmd
		m.paletteInput, cmd = m.paletteInput.Update(msg)
		m.filterPalette()
		return m, cmd
	}
}

func (m Model) runPaletteCommand(item paletteCommand) (tea.Model, tea.Cmd) {
	switch item.ID {
	case "ai-focus":
		if _, ok := m.currentIncident(); ok {
			return m.openAIDrawer()
		}
	case "ai-connect":
		m.openAgentPicker()
	case "ai-cancel":
		return m.cancelAgentRequest()
	case "zoom-evidence":
		m.promptInput.Blur()
		if m.focus == focusAgent {
			m.focus = focusDetail
		}
		m.rightLayout = layoutEvidenceFull
		m.resizeViewports()
		m.syncAllViewports()
	case "zoom-ai":
		m.rightLayout = layoutAgentFull
		m.resizeViewports()
		m.syncAllViewports()
	case "zoom-split":
		m.rightLayout = layoutSplit
		m.resizeViewports()
		m.syncAllViewports()
	case "actions":
		if inc, ok := m.currentIncident(); ok {
			if len(inc.ProposedActions) == 0 {
				return m, m.setToast("No proposed actions yet — ask the Agent for a fix with [a]", false, 4*time.Second)
			}
			m.actionCursor = 0
			m.actionConfirming = false
			m.actionLastOutput = ""
			m.actionLastErr = ""
			m.showActionModal = true
		}
	case "elevate":
		if m.guard.IsElevated() {
			m.guard.DropPrivileges()
			return m, m.setToast("Dropped back to READ-ONLY (RO) mode", false, 4*time.Second)
		}
		m.showElevateModal = true
	case "ns":
		m.openNamespacePicker()
	case "refresh":
		m.loading = true
		m.snapshotSeq++
		return m, tea.Batch(m.spinner.Tick, m.fetchSnapshotCmd(m.snapshotSeq))
	case "watch":
		return m.toggleWatch()
	case "logs-prev":
		if inc, ok := m.currentIncident(); ok && inc.ContainerName != "" && inc.PodName != "" {
			wantPrev := inc.Logs.Source != "previous"
			m.activeTab = tabLogs
			m.logsLoading = true
			m.logsSeq++
			m.syncEvidenceViewport()
			return m, tea.Batch(m.spinner.Tick, m.fetchLogsCmd(inc, wantPrev, m.logsSeq))
		}
	case "logs-ctr":
		return m.cycleIncidentContainer()
	case "logs-err":
		m.errorsOnly = !m.errorsOnly
		m.activeTab = tabLogs
		m.viewport.GotoTop()
		m.syncEvidenceViewport()
	case "logs-wrap":
		m.wrapLogs = !m.wrapLogs
		m.activeTab = tabLogs
		m.viewport.GotoTop()
		m.syncEvidenceViewport()
	case "export":
		if inc, ok := m.currentIncident(); ok {
			return m, exportReportCmd(inc, m.cluster)
		}
	case "help":
		m.showHelp = true
	}
	return m, nil
}

func (m Model) renderPaletteModal() string {
	const modalW = 64
	stripe := lipgloss.NewStyle().Foreground(colorPrimary).Background(colorBgPrompt).Bold(true).Render("┃ ")
	inputBar := paintSolidBg(
		lipgloss.NewStyle().Width(modalW).MaxWidth(modalW).Background(colorBgPrompt).Render(stripe+m.paletteInput.View()),
		ansiBgPrompt,
	)
	lines := []string{
		styleBright.Render("Command Palette") + "  " + styleMuted.Render("(Space / :)"),
		inputBar,
		lipgloss.NewStyle().Foreground(colorSubtle).Render(strings.Repeat("─", modalW)),
	}

	if len(m.paletteFilt) == 0 {
		lines = append(lines, styleMuted.Render("  No matching commands"))
	} else {
		maxShow := 10
		start := 0
		if m.paletteCur >= maxShow {
			start = m.paletteCur - maxShow + 1
		}
		end := start + maxShow
		if end > len(m.paletteFilt) {
			end = len(m.paletteFilt)
		}

		for i := start; i < end; i++ {
			item := m.paletteItems[m.paletteFilt[i]]
			prefix := "  "
			titleStyle := lipgloss.NewStyle().Foreground(colorText)
			if i == m.paletteCur {
				prefix = styleAccent.Render("▌ ")
				titleStyle = styleBright
			}
			cat := styleSourcePill.Render(fmt.Sprintf("%-7s", item.Category))
			hint := styleMuted.Render(item.Hint)
			titleMax := maxInt(16, modalW-14-len([]rune(item.Hint)))
			title := truncate(item.Title, titleMax)
			gap := maxInt(1, modalW-13-len([]rune(title))-len([]rune(item.Hint)))
			lines = append(lines, fmt.Sprintf("%s%s %s%s%s", prefix, cat, titleStyle.Render(title), strings.Repeat(" ", gap), hint))
		}
	}

	lines = append(lines, "", styleMuted.Render("↑/↓ select · Enter run · Esc close"))
	// Keep inputBar (#24283B) untouched while painting the rest of the modal solid (#1A1B26).
	for i := range lines {
		if i == 1 {
			continue
		}
		lines[i] = paintSolidBg(lipgloss.NewStyle().Width(modalW).Background(colorBgPanel).Render(lines[i]), ansiBgPanel)
	}
	return styleModal.Render(strings.Join(lines, "\n"))
}
