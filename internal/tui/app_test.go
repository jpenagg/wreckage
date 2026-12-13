package tui

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/jpenagg/wreckage/internal/agent"
	"github.com/jpenagg/wreckage/internal/config"
	"github.com/jpenagg/wreckage/internal/safety"
	"github.com/jpenagg/wreckage/internal/source"
)

func assertFitsTerminal(t *testing.T, view string, width, height int, label string) {
	t.Helper()
	lines := strings.Split(view, "\n")
	if len(lines) > height {
		t.Errorf("[%s] vertical overflow: rendered %d lines, terminal height %d", label, len(lines), height)
	}
	for i, line := range lines {
		if w := lipgloss.Width(line); w > width {
			t.Errorf("[%s] horizontal overflow on line %d: width %d > terminal width %d", label, i+1, w, width)
			break
		}
	}
}

func TestTUIv2MultiSourceAgentAndSafetyWorkflow(t *testing.T) {
	reg := source.NewDemoRegistry("")
	backend := agent.NewDemoBackend()
	guard := safety.NewGuard(false, filepath.Join(t.TempDir(), "audit.log"))

	m := New(reg, backend, config.AgentConfig{}, guard, "")

	updated, _ := m.Update(tea.WindowSizeMsg{Width: 120, Height: 36})
	m = updated.(Model)

	snap, err := reg.Collect(context.Background(), "")
	if err != nil {
		t.Fatalf("demo Collect failed: %v", err)
	}
	updated, _ = m.Update(snapshotLoadedMsg{snapshot: snap})
	m = updated.(Model)

	view := m.View()
	assertFitsTerminal(t, view, 120, 36, "120x36 initial")
	if !strings.Contains(view, "WRECKAGE") || !strings.Contains(view, "DEMO") || !strings.Contains(view, "RO") {
		t.Fatalf("expected WRECKAGE, DEMO, and RO badges in header")
	}
	if !strings.Contains(view, "checkout-api") || !strings.Contains(view, "OOMKilled x5") {
		t.Fatalf("expected checkout-api and full OOMKilled x5 badge in inbox")
	}

	// Verify context-aware footer changes accurately across SIGNALS, EVIDENCE, FILTER, and AI PROMPT focus states.
	if !strings.Contains(view, "SIGNALS:") || !strings.Contains(view, "j/k select") {
		t.Fatalf("expected SIGNALS footer when inbox focused")
	}
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = updated.(Model)
	if !strings.Contains(m.View(), "EVIDENCE:") || !strings.Contains(m.View(), "j/k scroll") {
		t.Fatalf("expected EVIDENCE footer with j/k scroll when evidence focused")
	}
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	m = updated.(Model)
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("/")})
	m = updated.(Model)
	if !strings.Contains(m.View(), "FILTER:") {
		t.Fatalf("expected FILTER footer when filtering")
	}
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	m = updated.(Model)

	// Switch through all 6 evidence tabs and check fit.
	for _, key := range []string{"1", "2", "3", "4", "5", "6"} {
		updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(key)})
		m = updated.(Model)
		assertFitsTerminal(t, m.View(), 120, 36, "120x36 tab "+key)
	}

	// Focus embedded Agent prompt with 'a', type a question, and send.
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("a")})
	m = updated.(Model)
	if m.focus != focusAgent || !m.promptInput.Focused() {
		t.Fatalf("expected focus on embedded agent prompt")
	}
	m.promptInput.SetValue("how do I rollback?")
	updated, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = updated.(Model)
	if m.agentPendingID == "" || cmd == nil {
		t.Fatalf("expected agent pending state after Enter")
	}

	// Simulate live streaming chunk followed by completion.
	inc, _ := m.currentIncident()
	ch := make(chan agentStreamEvent, 2)
	updated, _ = m.Update(agentStreamMsg{incidentID: inc.ID, ev: agentStreamEvent{chunk: "Streaming root cause..."}, ch: ch})
	m = updated.(Model)
	if !strings.Contains(m.View(), "Streaming root cause") {
		t.Fatalf("expected streamed chunk to appear live in AI box")
	}

	resp, err := backend.Ask(context.Background(), agent.Request{
		Incident:      inc,
		Prompt:        "how do I rollback?",
		PrivilegeMode: guard.Mode(),
	})
	if err != nil {
		t.Fatalf("demo Ask failed: %v", err)
	}
	updated, _ = m.Update(agentStreamMsg{incidentID: inc.ID, ev: agentStreamEvent{resp: &resp}, ch: ch})
	m = updated.(Model)
	if m.agentPendingID != "" {
		t.Fatal("expected agentPendingID cleared after stream completion")
	}
	postView := m.View()
	if strings.Contains(postView, "You:") {
		t.Fatalf("expected OpenCode-style shaded user prompt without 'You:' label")
	}
	assertFitsTerminal(t, postView, 120, 36, "120x36 after agent reply")

	// Exit agent prompt with Esc and verify Read-Only blocks execution in Actions modal.
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	m = updated.(Model)
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("x")})
	m = updated.(Model)
	if !m.showActionModal {
		t.Fatal("expected action modal to open on x")
	}
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = updated.(Model)
	if !strings.Contains(m.actionLastErr, "READ-ONLY") {
		t.Fatalf("expected READ-ONLY error when executing in RO mode, got %q", m.actionLastErr)
	}
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	m = updated.(Model)

	// Elevate via Ctrl+E -> y, then drop back via Ctrl+E.
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyCtrlE})
	m = updated.(Model)
	if !m.showElevateModal {
		t.Fatal("expected elevation modal on Ctrl+E")
	}
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("y")})
	m = updated.(Model)
	if !guard.IsElevated() {
		t.Fatal("expected guard to be elevated after confirming y")
	}
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyCtrlE})
	m = updated.(Model)
	if guard.IsElevated() {
		t.Fatal("expected Ctrl+E to drop privileges back to RO")
	}

	// Test zoom toggle (z) and Connect AI picker modal (A), asserting zero overflow.
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("z")})
	m = updated.(Model)
	if m.agentLayout != agentZoomed {
		t.Fatalf("expected agentZoomed on z, got %v", m.agentLayout)
	}
	assertFitsTerminal(t, m.View(), 120, 36, "120x36 zoomed AI")

	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("A")})
	m = updated.(Model)
	if !m.showAgentPicker || !strings.Contains(m.View(), "Connect AI Backend") {
		t.Fatal("expected Connect AI picker modal on A")
	}
	assertFitsTerminal(t, m.View(), 120, 36, "120x36 agent picker")
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	m = updated.(Model)

	// Test Space Command Palette opens, filters, and fits terminal cleanly.
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeySpace, Runes: []rune(" ")})
	m = updated.(Model)
	if !m.showPalette || !strings.Contains(m.View(), "Command Palette") {
		t.Fatal("expected Space to open Command Palette")
	}
	assertFitsTerminal(t, m.View(), 120, 36, "120x36 command palette")
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	m = updated.(Model)

	// Test Tab exiting AI prompt back to signals inbox.
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("a")})
	m = updated.(Model)
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyTab})
	m = updated.(Model)
	if m.focus != focusInbox || m.promptInput.Focused() {
		t.Fatal("expected Tab from AI prompt to return focus to signals inbox")
	}

	// Compact 80x24 terminal fit check (auto-collapses agent drawer cleanly).
	m.agentLayout = agentSplit
	updated, _ = m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	m = updated.(Model)
	assertFitsTerminal(t, m.View(), 80, 24, "80x24 compact")
}
