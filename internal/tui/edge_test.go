package tui

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/jpenagg/wreckage/internal/agent"
	"github.com/jpenagg/wreckage/internal/config"
	"github.com/jpenagg/wreckage/internal/model"
	"github.com/jpenagg/wreckage/internal/safety"
	"github.com/jpenagg/wreckage/internal/source"
)

func TestTUIAdversarialEmptyClusterAndZeroFilterMatches(t *testing.T) {
	reg := source.NewDemoRegistry("nonexistent-ns")
	guard := safety.NewGuard(false, filepath.Join(t.TempDir(), "audit.log"))
	m := New(reg, agent.NewDemoBackend(), config.AgentConfig{}, guard, "nonexistent-ns")

	updated, _ := m.Update(tea.WindowSizeMsg{Width: 120, Height: 36})
	m = updated.(Model)
	updated, _ = m.Update(snapshotLoadedMsg{snapshot: source.Snapshot{}})
	m = updated.(Model)

	// Spam every interactive key when 0 incidents exist — must never panic or overflow.
	keys := []tea.KeyMsg{
		{Type: tea.KeyRunes, Runes: []rune("j")},
		{Type: tea.KeyRunes, Runes: []rune("k")},
		{Type: tea.KeyRunes, Runes: []rune("a")},
		{Type: tea.KeyRunes, Runes: []rune("x")},
		{Type: tea.KeyRunes, Runes: []rune("e")},
		{Type: tea.KeyRunes, Runes: []rune("p")},
		{Type: tea.KeyRunes, Runes: []rune("f")},
		{Type: tea.KeyRunes, Runes: []rune("w")},
		{Type: tea.KeyRunes, Runes: []rune("1")},
		{Type: tea.KeyRunes, Runes: []rune("3")},
		{Type: tea.KeyRunes, Runes: []rune("z")},
		{Type: tea.KeyRunes, Runes: []rune("Z")},
		{Type: tea.KeyEnter},
		{Type: tea.KeyEsc},
		{Type: tea.KeyTab},
	}
	for _, k := range keys {
		updated, _ = m.Update(k)
		m = updated.(Model)
		assertFitsTerminal(t, m.View(), 120, 36, "empty-cluster "+k.String())
	}
}

func TestTUIFilterClearWithEscAndScrollResetBetweenSignals(t *testing.T) {
	reg := source.NewDemoRegistry("")
	snap, err := reg.Collect(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	guard := safety.NewGuard(false, filepath.Join(t.TempDir(), "audit.log"))
	m := New(reg, agent.NewDemoBackend(), config.AgentConfig{}, guard, "")
	updated, _ := m.Update(tea.WindowSizeMsg{Width: 120, Height: 36})
	m = updated.(Model)
	updated, _ = m.Update(snapshotLoadedMsg{snapshot: snap})
	m = updated.(Model)

	// Open AI drawer to populate a long 25-line AI conversation on incident 0 and scroll down.
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("z")})
	m = updated.(Model)
	firstInc, _ := m.currentIncident()
	m.chats[firstInc.ID] = []model.AgentMessage{
		{Role: "user", Content: "deep dive", Timestamp: time.Now()},
		{Role: "assistant", Content: strings.Repeat("line of detailed analysis\n", 25), Timestamp: time.Now()},
	}
	m.syncAgentViewport()
	m.agentViewport.GotoBottom()
	if m.agentViewport.YOffset == 0 {
		t.Fatalf("expected non-zero YOffset on long AI conversation")
	}

	// Switch to incident 1 (0 chat messages) — AI box must reset to top and show empty hint (not scrolled past EOF!).
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("j")})
	m = updated.(Model)
	if m.agentViewport.YOffset != 0 {
		t.Fatalf("expected YOffset reset to 0 on empty chat signal, got %d", m.agentViewport.YOffset)
	}
	if !strings.Contains(m.View(), "Ask anything about") {
		t.Fatalf("expected empty AI hint visible after switching from long chat")
	}

	// Apply a filter that matches 0 signals, press Enter, then clear with Esc from Signals inbox.
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("/")})
	m = updated.(Model)
	m.filterInput.SetValue("zzzz-no-match")
	m.applyFilter("")
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = updated.(Model)
	if len(m.filtered) != 0 || !strings.Contains(m.View(), "Esc clear filter") {
		t.Fatalf("expected 0 filtered matches and 'Esc clear filter' footer hint")
	}
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	m = updated.(Model)
	if len(m.filtered) != len(snap.Incidents) || m.filterInput.Value() != "" {
		t.Fatalf("expected Esc to clear applied filter and restore all %d signals, got %d", len(snap.Incidents), len(m.filtered))
	}

	// Toggle log line wrapping with 'w'.
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("w")})
	m = updated.(Model)
	if !m.wrapLogs || m.activeTab != tabLogs {
		t.Fatalf("expected w to toggle wrapLogs on Logs tab")
	}
	assertFitsTerminal(t, m.View(), 120, 36, "wrapped logs")
}

func TestTUITinyTerminalNeverPanicsOrOverflows(t *testing.T) {
	reg := source.NewDemoRegistry("")
	snap, err := reg.Collect(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	guard := safety.NewGuard(false, filepath.Join(t.TempDir(), "audit.log"))
	m := New(reg, agent.NewDemoBackend(), config.AgentConfig{}, guard, "")
	updated, _ := m.Update(snapshotLoadedMsg{snapshot: snap})
	m = updated.(Model)

	for _, dim := range [][2]int{{60, 18}, {70, 20}, {200, 50}} {
		for _, lay := range []rightLayout{layoutSplit, layoutEvidenceFull, layoutAgentFull} {
			m.rightLayout = lay
			updated, _ = m.Update(tea.WindowSizeMsg{Width: dim[0], Height: dim[1]})
			m = updated.(Model)
			assertFitsTerminal(t, m.View(), dim[0], dim[1], "extreme-size")
		}
	}
}

func TestTUIRegressionNegativeSpanPaletteCtrlPStaleSeqAndManyNamespaces(t *testing.T) {
	reg := source.NewDemoRegistry("")
	snap, err := reg.Collect(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	// Inject a trace span with negative StartMs — must never panic in renderTracesTab.
	snap.Incidents[0].Traces = append(snap.Incidents[0].Traces, model.Trace{
		TraceID:    "neg-span-trace",
		Source:     "tempo",
		Operation:  "GET /skew",
		DurationMs: 100,
		Status:     "error",
		Spans: []model.Span{
			{SpanID: "s1", Service: "api", Operation: "clock-skew", StartMs: -25, DurationMs: 40, Error: true},
		},
	})

	guard := safety.NewGuard(false, filepath.Join(t.TempDir(), "audit.log"))
	m := New(reg, agent.NewDemoBackend(), config.AgentConfig{}, guard, "")
	updated, _ := m.Update(tea.WindowSizeMsg{Width: 100, Height: 26})
	m = updated.(Model)
	updated, _ = m.Update(snapshotLoadedMsg{snapshot: snap})
	m = updated.(Model)

	// Render traces tab with negative StartMs.
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("3")})
	m = updated.(Model)
	assertFitsTerminal(t, m.View(), 100, 26, "negative StartMs trace")

	// Ctrl+P inside Command Palette must move cursor up, NOT open Connect AI Picker.
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeySpace, Runes: []rune(" ")})
	m = updated.(Model)
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyDown})
	m = updated.(Model)
	if m.paletteCur != 1 {
		t.Fatalf("expected paletteCur=1 after Down, got %d", m.paletteCur)
	}
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyCtrlP})
	m = updated.(Model)
	if m.showAgentPicker || !m.showPalette || m.paletteCur != 0 {
		t.Fatalf("Ctrl+P in palette should move up without opening agent picker: showAgent=%v showPalette=%v cur=%d", m.showAgentPicker, m.showPalette, m.paletteCur)
	}
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	m = updated.(Model)

	// Stale snapshot with older seq must be ignored.
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("r")})
	m = updated.(Model)
	staleSeq := m.snapshotSeq - 1
	updated, _ = m.Update(snapshotLoadedMsg{seq: staleSeq, snapshot: source.Snapshot{}})
	m = updated.(Model)
	if len(m.incidents) == 0 {
		t.Fatalf("stale snapshot overwrote current incidents")
	}

	// Typing Enter while agent is busy must preserve prompt text.
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("a")})
	m = updated.(Model)
	m.agentPendingID = snap.Incidents[0].ID
	m.promptInput.SetValue("follow up question")
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = updated.(Model)
	if m.promptInput.Value() != "follow up question" {
		t.Fatalf("prompt input was wiped while agent was busy: got %q", m.promptInput.Value())
	}
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	m = updated.(Model)

	// Namespace modal with 50 namespaces must fit inside terminal height via windowing.
	var manyNS []string
	for i := 0; i < 50; i++ {
		manyNS = append(manyNS, fmt.Sprintf("ns-%02d", i))
	}
	updated, _ = m.Update(namespacesLoadedMsg{namespaces: manyNS})
	m = updated.(Model)
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("n")})
	m = updated.(Model)
	assertFitsTerminal(t, m.View(), 100, 26, "50-namespace modal")

	// truncate must respect maxLen <= 3.
	if got := truncate("checkout-api", 3); len([]rune(got)) > 3 {
		t.Fatalf("truncate failed for maxLen=3: got %q", got)
	}
	if got := truncate("checkout-api", 1); len([]rune(got)) > 1 {
		t.Fatalf("truncate failed for maxLen=1: got %q", got)
	}
}

func TestTUI2PaneDefaultLogSearchContainerSwitchCancelAIAndWatch(t *testing.T) {
	reg := source.NewDemoRegistry("")
	snap, err := reg.Collect(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	// Give incident 0 two containers so 'c' container switching can be exercised.
	snap.Incidents[0].Containers = []model.ContainerSummary{
		{Name: "api", Image: "app:v2", Restarts: 5},
		{Name: "envoy-proxy", Image: "envoy:v1", Restarts: 0},
	}

	guard := safety.NewGuard(false, filepath.Join(t.TempDir(), "audit.log"))
	m := New(reg, agent.NewDemoBackend(), config.AgentConfig{}, guard, "")
	updated, _ := m.Update(tea.WindowSizeMsg{Width: 120, Height: 36})
	m = updated.(Model)
	updated, _ = m.Update(snapshotLoadedMsg{snapshot: snap})
	m = updated.(Model)

	// In 2-pane default (AI hidden), Tab cycles Signals <-> Evidence without opening AI.
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyTab})
	m = updated.(Model)
	if m.focus != focusDetail {
		t.Fatalf("expected focusDetail on first Tab, got %v", m.focus)
	}
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyTab})
	m = updated.(Model)
	if m.focus != focusInbox || m.rightLayout != layoutEvidenceFull {
		t.Fatalf("expected Tab in 2-pane default to return to Inbox without opening AI, got focus=%v layout=%v", m.focus, m.rightLayout)
	}

	// Switch to Evidence -> Logs tab and test in-log search with '/' and Esc clear.
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyTab})
	m = updated.(Model)
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("2")})
	m = updated.(Model)
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("/")})
	m = updated.(Model)
	if !m.logFiltering {
		t.Fatalf("expected '/' on Evidence Logs tab to enter logFiltering mode")
	}
	m.logFilterInput.SetValue("oom-no-match-xyz")
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = updated.(Model)
	if m.logFiltering || m.logFilterInput.Value() != "oom-no-match-xyz" {
		t.Fatalf("expected Enter to keep applied log filter")
	}
	if !strings.Contains(m.View(), "No log lines matched") {
		t.Fatalf("expected filtered empty log message in view")
	}
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	m = updated.(Model)
	if m.logFilterInput.Value() != "" {
		t.Fatalf("expected Esc on Logs tab to clear applied log filter")
	}

	// Cycle container with 'c'.
	updated, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("c")})
	m = updated.(Model)
	inc, _ := m.currentIncident()
	if inc.ContainerName != "envoy-proxy" || cmd == nil {
		t.Fatalf("expected 'c' to switch to envoy-proxy container and fetch logs, got %q", inc.ContainerName)
	}

	// Cancel in-flight AI request with Ctrl+X.
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("a")})
	m = updated.(Model)
	canceled := false
	m.agentPendingID = inc.ID
	m.agentCancel = func() { canceled = true }
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyCtrlX})
	m = updated.(Model)
	if !canceled || m.agentPendingID != "" {
		t.Fatalf("expected Ctrl+X to cancel in-flight AI request: canceled=%v pending=%q", canceled, m.agentPendingID)
	}

	// Esc closes the AI drawer back to 2-pane Evidence, then R toggles auto-refresh.
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	m = updated.(Model)
	if m.rightLayout != layoutEvidenceFull || m.promptInput.Focused() {
		t.Fatalf("expected Esc to close AI drawer and blur prompt, got layout=%v focused=%v", m.rightLayout, m.promptInput.Focused())
	}

	// Toggle auto-refresh with 'R'.
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("R")})
	m = updated.(Model)
	if m.watchInterval <= 0 || m.watchPaused {
		t.Fatalf("expected R to enable auto-refresh watch")
	}
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("R")})
	m = updated.(Model)
	if !m.watchPaused {
		t.Fatalf("expected second R to pause auto-refresh watch")
	}
}
