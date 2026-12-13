package tui

import (
	"context"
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

	// Populate a long 25-line AI conversation on incident 0 and scroll down.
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
