package tui

import (
	"strings"

	"github.com/charmbracelet/lipgloss"
)

var (
	colorPrimary  = lipgloss.Color("#7AA2F7")
	colorAccent   = lipgloss.Color("#7AA2F7") // unified blue interactive accent (semantic red/amber/green reserved for SRE status)
	colorCyan     = lipgloss.Color("#7DCFFF")
	colorCritical = lipgloss.Color("#F7768E")
	colorWarning  = lipgloss.Color("#E0AF68")
	colorSuccess  = lipgloss.Color("#9ECE6A")
	colorMuted    = lipgloss.Color("#787C99")
	colorSubtle   = lipgloss.Color("#3B4261")
	colorText     = lipgloss.Color("#C0CAF5")
	colorBright   = lipgloss.Color("#ECEFF4")

	// Solid surface hierarchy tuned so panel cells don't collide with Ghostty's exact transparent bg (#1a1b26).
	colorBgCanvas = lipgloss.Color("#13141C") // outer frame / header / footer / gutters
	colorBgPanel  = lipgloss.Color("#1B1D2B") // main panel surfaces (Inbox, Evidence, AI Box, Modals)
	colorBgPrompt = lipgloss.Color("#25293E") // lightly shaded OpenCode-style prompt & code surfaces
	colorBgSelect = lipgloss.Color("#2C314A") // selected inbox row & subtle pills

	// Truecolor SGR background sequences used to eliminate terminal translucency after ANSI resets.
	ansiBgCanvas = "\x1b[48;2;19;20;28m"
	ansiBgPanel  = "\x1b[48;2;27;29;43m"
	ansiBgPrompt = "\x1b[48;2;37;41;62m"

	bgReplacers = map[string]*strings.Replacer{
		ansiBgCanvas: strings.NewReplacer("\x1b[0m", "\x1b[0m"+ansiBgCanvas, "\x1b[m", "\x1b[m"+ansiBgCanvas),
		ansiBgPanel:  strings.NewReplacer("\x1b[0m", "\x1b[0m"+ansiBgPanel, "\x1b[m", "\x1b[m"+ansiBgPanel),
		ansiBgPrompt: strings.NewReplacer("\x1b[0m", "\x1b[0m"+ansiBgPrompt, "\x1b[m", "\x1b[m"+ansiBgPrompt),
	}

	styleBrand = lipgloss.NewStyle().
			Bold(true).
			Foreground(lipgloss.Color("#13141C")).
			Background(colorCritical).
			Padding(0, 1)

	styleDemoTag = lipgloss.NewStyle().
			Bold(true).
			Foreground(lipgloss.Color("#13141C")).
			Background(colorWarning).
			Padding(0, 1)

	styleROBadge = lipgloss.NewStyle().
			Bold(true).
			Foreground(lipgloss.Color("#13141C")).
			Background(colorSuccess).
			Padding(0, 1)

	styleElevatedBadge = lipgloss.NewStyle().
				Bold(true).
				Foreground(lipgloss.Color("#13141C")).
				Background(colorCritical).
				Padding(0, 1)

	styleAgentBadge = lipgloss.NewStyle().
			Bold(true).
			Foreground(lipgloss.Color("#13141C")).
			Background(colorPrimary).
			Padding(0, 1)

	styleSourcePill = lipgloss.NewStyle().
			Foreground(colorCyan).
			Background(colorBgSelect).
			Padding(0, 1)

	styleHeaderMeta = lipgloss.NewStyle().
			Foreground(colorText)

	styleMuted = lipgloss.NewStyle().
			Foreground(colorMuted)

	styleBright = lipgloss.NewStyle().
			Bold(true).
			Foreground(colorBright)

	styleCritical = lipgloss.NewStyle().
			Bold(true).
			Foreground(colorCritical)

	styleWarning = lipgloss.NewStyle().
			Bold(true).
			Foreground(colorWarning)

	styleSuccess = lipgloss.NewStyle().
			Bold(true).
			Foreground(colorSuccess)

	styleAccent = lipgloss.NewStyle().
			Bold(true).
			Foreground(colorAccent)

	styleCyan = lipgloss.NewStyle().
			Bold(true).
			Foreground(colorCyan)

	styleBadgeCritical = lipgloss.NewStyle().
				Bold(true).
				Foreground(lipgloss.Color("#13141C")).
				Background(colorCritical).
				Padding(0, 1)

	styleBadgeWarning = lipgloss.NewStyle().
				Bold(true).
				Foreground(lipgloss.Color("#13141C")).
				Background(colorWarning).
				Padding(0, 1)

	styleBadgeInfo = lipgloss.NewStyle().
			Bold(true).
			Foreground(lipgloss.Color("#13141C")).
			Background(colorPrimary).
			Padding(0, 1)

	styleDiagnosisBox = lipgloss.NewStyle().
				Border(lipgloss.NormalBorder(), false, false, true, false).
				BorderForeground(colorSubtle).
				BorderBackground(colorBgPanel).
				Background(colorBgPanel).
				PaddingBottom(1).
				MarginBottom(1)

	styleDiagnosisBoxCompact = lipgloss.NewStyle().
					Border(lipgloss.NormalBorder(), false, false, true, false).
					BorderForeground(colorSubtle).
					BorderBackground(colorBgPanel).
					Background(colorBgPanel).
					PaddingBottom(0)

	styleTabActive = lipgloss.NewStyle().
			Bold(true).
			Foreground(lipgloss.Color("#13141C")).
			Background(colorPrimary).
			Padding(0, 1)

	styleTabInactive = lipgloss.NewStyle().
				Foreground(colorMuted).
				Padding(0, 1)

	styleTabDim = lipgloss.NewStyle().
			Foreground(colorSubtle).
			Padding(0, 1)

	styleFooter = lipgloss.NewStyle().
			Foreground(colorMuted).
			Background(colorBgCanvas)

	styleToast = lipgloss.NewStyle().
			Bold(true).
			Foreground(lipgloss.Color("#13141C")).
			Background(colorSuccess).
			Padding(0, 1)

	styleToastErr = lipgloss.NewStyle().
			Bold(true).
			Foreground(lipgloss.Color("#13141C")).
			Background(colorCritical).
			Padding(0, 1)

	styleModal = lipgloss.NewStyle().
			Border(lipgloss.DoubleBorder()).
			BorderForeground(colorPrimary).
			BorderBackground(colorBgPanel).
			Background(colorBgPanel).
			Padding(1, 2)

	styleDangerModal = lipgloss.NewStyle().
				Border(lipgloss.DoubleBorder()).
				BorderForeground(colorCritical).
				BorderBackground(colorBgPanel).
				Background(colorBgPanel).
				Padding(1, 2)
)

// makePanelStyle returns a consistent rounded panel style with adaptive padding:
// Padding(1, 2) on spacious terminals and Padding(0, 1) on compact 80x24 screens.
func makePanelStyle(focused, accent, roomy bool) lipgloss.Style {
	borderColor := colorSubtle
	if focused {
		if accent {
			borderColor = colorAccent
		} else {
			borderColor = colorPrimary
		}
	}
	st := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(borderColor).
		BorderBackground(colorBgPanel).
		Background(colorBgPanel)
	if roomy {
		return st.Padding(1, 2)
	}
	return st.Padding(0, 1)
}

// paintSolidBg ensures every line in a rendered block stays strictly opaque with the given
// ANSI truecolor background sequence, restoring it after inner ANSI resets (\x1b[0m).
func paintSolidBg(block, bgSeq string) string {
	if block == "" {
		return ""
	}
	repl, ok := bgReplacers[bgSeq]
	if !ok {
		repl = strings.NewReplacer("\x1b[0m", "\x1b[0m"+bgSeq, "\x1b[m", "\x1b[m"+bgSeq)
	}
	var b strings.Builder
	b.Grow(len(block) + len(bgSeq)*16)
	start := 0
	for i := 0; i <= len(block); i++ {
		if i == len(block) || block[i] == '\n' {
			if start > 0 {
				b.WriteByte('\n')
			}
			b.WriteString(bgSeq)
			_, _ = repl.WriteString(&b, block[start:i])
			b.WriteString("\x1b[0m")
			start = i + 1
		}
	}
	return b.String()
}
