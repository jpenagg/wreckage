package tui

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/cursor"
	"github.com/charmbracelet/bubbles/spinner"
	"github.com/charmbracelet/bubbles/textinput"
	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/jpenagg/wreckage/internal/agent"
	"github.com/jpenagg/wreckage/internal/config"
	"github.com/jpenagg/wreckage/internal/export"
	"github.com/jpenagg/wreckage/internal/model"
	"github.com/jpenagg/wreckage/internal/safety"
	"github.com/jpenagg/wreckage/internal/source"
)

type detailTab int

const (
	tabDiff detailTab = iota
	tabLogs
	tabTraces
	tabAlerts
	tabTimeline
	tabNodePod
)

const tabCount = 6

type focusPane int

const (
	focusInbox focusPane = iota
	focusDetail
	focusAgent
)

type rightLayout int

const (
	layoutSplit rightLayout = iota
	layoutEvidenceFull
	layoutAgentFull
)

type snapshotLoadedMsg struct {
	seq      int
	snapshot source.Snapshot
	err      error
}

type namespacesLoadedMsg struct {
	namespaces []string
	err        error
}

type logsLoadedMsg struct {
	seq        int
	incidentID string
	bundle     model.LogBundle
	err        error
}

type agentStreamEvent struct {
	chunk string
	resp  *agent.Response
	err   error
}

type agentStreamMsg struct {
	reqID      int
	incidentID string
	ev         agentStreamEvent
	ch         <-chan agentStreamEvent
}

type agentReplyMsg struct {
	reqID      int
	incidentID string
	resp       agent.Response
	err        error
}

type actionExecutedMsg struct {
	result safety.ExecResult
	err    error
}

type clearToastMsg struct {
	seq int
}

type watchTickMsg struct {
	seq int
}

type exportDoneMsg struct {
	path   string
	copied bool
	err    error
}

type clipboardDoneMsg struct {
	command string
	copied  bool
}

// Model is the root Bubble Tea state for the wreckage v2 triage workbench.
type Model struct {
	registry     *source.Registry
	agentBackend agent.Backend
	agentCfg     config.AgentConfig
	guard        *safety.Guard

	cluster   model.ClusterInfo
	namespace string

	incidents []model.Incident
	statuses  []model.SourceStatus
	filtered  []int // indices into incidents
	selected  int

	activeTab  detailTab
	focus      focusPane
	errorsOnly bool
	wrapLogs   bool

	loading       bool
	logsLoading   bool
	loadErr       string
	lastRefresh   time.Time
	snapshotSeq   int
	logsSeq       int
	toastSeq      int
	watchInterval time.Duration
	watchPaused   bool
	watchSeq      int

	width  int
	height int

	viewport viewport.Model
	spinner  spinner.Model

	// Filter state (inbox + in-log search)
	filtering      bool
	filterInput    textinput.Model
	logFiltering   bool
	logFilterInput textinput.Model

	// Embedded per-signal AI Agent drawer (hidden by default; opened on demand with 'a')
	rightLayout       rightLayout
	preAIFocus        focusPane
	agentPendingID    string
	agentReqID        int
	agentCancel       context.CancelFunc
	agentStartedAt    time.Time
	agentStreamChunks []string
	agentStreamLen    int
	agentViewport     viewport.Model
	promptInput       textinput.Model
	chats             map[string][]model.AgentMessage
	chatCacheID       string
	chatCacheCount    int
	chatCacheWidth    int
	chatCacheBody     string

	// Overlays / Modals
	showHelp     bool
	showNSPicker bool
	namespaces   []string
	nsCursor     int

	showAgentPicker bool
	agentOptions    []agent.BackendOption
	agentCursor     int
	agentPickerErr  string

	showPalette  bool
	paletteInput textinput.Model
	paletteItems []paletteCommand
	paletteFilt  []int
	paletteCur   int

	showElevateModal bool

	showActionModal  bool
	actionCursor     int
	actionConfirming bool
	actionRunning    bool
	actionLastOutput string
	actionLastErr    string

	toast    string
	toastErr bool
}

// New constructs the interactive TUI model wired to a Source Registry, Agent Backend, and Safety Guard.
func New(reg *source.Registry, backend agent.Backend, agentCfg config.AgentConfig, guard *safety.Guard, namespace string) Model {
	sp := spinner.New()
	sp.Spinner = spinner.Dot
	sp.Style = lipgloss.NewStyle().Foreground(colorPrimary)

	fi := textinput.New()
	fi.Placeholder = "filter service, pod, ns, badge..."
	fi.CharLimit = 64
	fi.Width = 28

	lfi := textinput.New()
	lfi.Placeholder = "search logs... (Enter apply, Esc clear)"
	lfi.CharLimit = 80
	lfi.Width = 40
	lfi.Prompt = ""

	pi := textinput.New()
	pi.Placeholder = "Ask about this signal... (Enter send, Esc close)"
	pi.CharLimit = 512
	pi.Width = 56
	pi.Prompt = "› "
	pi.PromptStyle = lipgloss.NewStyle().Foreground(colorAccent).Background(colorBgPrompt).Bold(true)
	pi.TextStyle = lipgloss.NewStyle().Foreground(colorBright).Background(colorBgPrompt)
	pi.PlaceholderStyle = lipgloss.NewStyle().Foreground(colorMuted).Background(colorBgPrompt)
	pi.Cursor.SetMode(cursor.CursorBlink)
	// bubbles/cursor calls Reverse(true) internally, so Foreground becomes the block fill color.
	pi.Cursor.Style = lipgloss.NewStyle().Foreground(colorBright).Background(colorBgPanel)
	pi.Cursor.TextStyle = lipgloss.NewStyle().Foreground(colorBright).Background(colorBgPrompt)

	pal := textinput.New()
	pal.Placeholder = "Type a command (e.g. connect ai, zoom, rollback, elevate)..."
	pal.CharLimit = 64
	pal.Width = 52
	pal.Prompt = ": "
	pal.PromptStyle = lipgloss.NewStyle().Foreground(colorPrimary).Background(colorBgPrompt).Bold(true)
	pal.TextStyle = lipgloss.NewStyle().Foreground(colorBright).Background(colorBgPrompt)
	pal.PlaceholderStyle = lipgloss.NewStyle().Foreground(colorMuted).Background(colorBgPrompt)
	pal.Cursor.SetMode(cursor.CursorBlink)
	pal.Cursor.Style = lipgloss.NewStyle().Foreground(colorBright).Background(colorBgPanel)
	pal.Cursor.TextStyle = lipgloss.NewStyle().Foreground(colorBright).Background(colorBgPrompt)

	vp := viewport.New(60, 14)
	vp.Style = lipgloss.NewStyle().Background(colorBgPanel)
	avp := viewport.New(60, 6)
	avp.Style = lipgloss.NewStyle().Background(colorBgPanel)

	return Model{
		registry:       reg,
		agentBackend:   backend,
		agentCfg:       agentCfg,
		guard:          guard,
		cluster:        reg.ContextInfo(),
		namespace:      namespace,
		loading:        true,
		spinner:        sp,
		filterInput:    fi,
		logFilterInput: lfi,
		promptInput:    pi,
		paletteInput:   pal,
		viewport:       vp,
		agentViewport:  avp,
		rightLayout:    layoutEvidenceFull,
		chats:          make(map[string][]model.AgentMessage),
	}
}

// SetWatchInterval configures automatic background refresh in the TUI (0 disables auto-refresh).
func (m *Model) SetWatchInterval(d time.Duration) {
	m.watchInterval = d
	m.watchPaused = false
}

func watchTickCmd(seq int, d time.Duration) tea.Cmd {
	return tea.Tick(d, func(time.Time) tea.Msg {
		return watchTickMsg{seq: seq}
	})
}

func (m Model) Init() tea.Cmd {
	cmds := []tea.Cmd{
		m.spinner.Tick,
		m.fetchSnapshotCmd(m.snapshotSeq),
		m.fetchNamespacesCmd(),
	}
	if m.watchInterval > 0 {
		cmds = append(cmds, watchTickCmd(m.watchSeq, m.watchInterval))
	}
	return tea.Batch(cmds...)
}

func (m Model) fetchSnapshotCmd(seq int) tea.Cmd {
	ns := m.namespace
	reg := m.registry
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		snap, err := reg.Collect(ctx, ns)
		return snapshotLoadedMsg{seq: seq, snapshot: snap, err: err}
	}
}

func (m Model) fetchNamespacesCmd() tea.Cmd {
	reg := m.registry
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		ns, err := reg.ListNamespaces(ctx)
		return namespacesLoadedMsg{namespaces: ns, err: err}
	}
}

func (m Model) fetchLogsCmd(inc model.Incident, previous bool, seq int) tea.Cmd {
	reg := m.registry
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		bundle, err := reg.FetchLogs(ctx, inc.Namespace, inc.PodName, inc.ContainerName, previous, 200)
		return logsLoadedMsg{seq: seq, incidentID: inc.ID, bundle: bundle, err: err}
	}
}

func (m Model) startAgentStreamCmd(parentCtx context.Context, reqID int, inc model.Incident, history []model.AgentMessage, prompt string) tea.Cmd {
	backend := m.agentBackend
	cluster := m.cluster
	mode := m.guard.Mode()

	ch := make(chan agentStreamEvent, 64)
	go func() {
		defer close(ch)
		ctx, cancel := context.WithTimeout(parentCtx, 90*time.Second)
		defer cancel()

		req := agent.Request{
			Incident:      inc,
			Cluster:       cluster,
			History:       history,
			Prompt:        prompt,
			PrivilegeMode: mode,
		}

		send := func(ev agentStreamEvent) bool {
			select {
			case ch <- ev:
				return true
			case <-ctx.Done():
				return false
			}
		}

		var (
			resp agent.Response
			err  error
		)
		if sb, ok := backend.(agent.StreamingBackend); ok {
			resp, err = sb.AskStream(ctx, req, func(chunk string) {
				if chunk != "" {
					send(agentStreamEvent{chunk: chunk})
				}
			})
		} else {
			resp, err = backend.Ask(ctx, req)
		}
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			send(agentStreamEvent{err: err})
			return
		}
		send(agentStreamEvent{resp: &resp})
	}()

	return waitForAgentStreamCmd(reqID, inc.ID, ch)
}

func waitForAgentStreamCmd(reqID int, incidentID string, ch <-chan agentStreamEvent) tea.Cmd {
	return func() tea.Msg {
		ev, ok := <-ch
		if !ok {
			return agentReplyMsg{reqID: reqID, incidentID: incidentID}
		}
		return agentStreamMsg{reqID: reqID, incidentID: incidentID, ev: ev, ch: ch}
	}
}

func (m Model) executeActionCmd(incID string, action model.ProposedAction) tea.Cmd {
	guard := m.guard
	return func() tea.Msg {
		res, err := guard.Execute(context.Background(), incID, action)
		return actionExecutedMsg{result: res, err: err}
	}
}

func clearToastAfter(seq int, d time.Duration) tea.Cmd {
	return tea.Tick(d, func(time.Time) tea.Msg {
		return clearToastMsg{seq: seq}
	})
}

func (m *Model) setToast(msg string, isErr bool, d time.Duration) tea.Cmd {
	m.toastSeq++
	m.toast = msg
	m.toastErr = isErr
	return clearToastAfter(m.toastSeq, d)
}

func exportReportCmd(inc model.Incident, cluster model.ClusterInfo) tea.Cmd {
	return func() tea.Msg {
		path, copied, err := export.SaveAndCopy(inc, cluster)
		return exportDoneMsg{path: path, copied: copied, err: err}
	}
}

func copyCommandCmd(cmdStr string) tea.Cmd {
	return func() tea.Msg {
		return clipboardDoneMsg{command: cmdStr, copied: export.CopyToClipboard(cmdStr)}
	}
}

func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height
		// On shorter laptop windows, default split cleanly to full-height Evidence so nothing feels cramped.
		if m.height < 28 && m.rightLayout == layoutSplit {
			m.rightLayout = layoutEvidenceFull
		}
		m.resizeViewports()
		m.syncAllViewports()
		return m, nil

	case spinner.TickMsg:
		if m.loading || m.logsLoading || m.agentPendingID != "" || m.actionRunning {
			var cmd tea.Cmd
			m.spinner, cmd = m.spinner.Update(msg)
			if m.agentPendingID != "" {
				if cur, ok := m.currentIncident(); ok && cur.ID == m.agentPendingID {
					m.syncAgentViewport()
				}
			}
			return m, cmd
		}
		return m, nil

	case clearToastMsg:
		if msg.seq == 0 || msg.seq == m.toastSeq {
			m.toast = ""
			m.toastErr = false
		}
		return m, nil

	case watchTickMsg:
		if msg.seq != m.watchSeq || m.watchInterval <= 0 {
			return m, nil
		}
		nextTick := watchTickCmd(m.watchSeq, m.watchInterval)
		if m.watchPaused || m.loading || m.filtering || m.logFiltering || m.hasActiveModal() || (m.focus == focusAgent && m.promptInput.Focused()) {
			return m, nextTick
		}
		m.snapshotSeq++
		return m, tea.Batch(nextTick, m.fetchSnapshotCmd(m.snapshotSeq))

	case exportDoneMsg:
		if msg.err != nil {
			return m, m.setToast("Export failed: "+msg.err.Error(), true, 4*time.Second)
		}
		if msg.copied {
			return m, m.setToast(fmt.Sprintf("Copied Markdown & saved %s", msg.path), false, 4*time.Second)
		}
		return m, m.setToast(fmt.Sprintf("Saved Markdown report to %s", msg.path), false, 4*time.Second)

	case clipboardDoneMsg:
		if msg.copied {
			return m, m.setToast("Copied command to clipboard", false, 4*time.Second)
		}
		return m, m.setToast("Command: "+msg.command, false, 4*time.Second)

	case namespacesLoadedMsg:
		if msg.err == nil {
			m.namespaces = append([]string{""}, msg.namespaces...)
		}
		return m, nil

	case snapshotLoadedMsg:
		if msg.seq != 0 && msg.seq != m.snapshotSeq {
			return m, nil
		}
		if msg.seq == 0 && m.snapshotSeq != 0 {
			return m, nil
		}
		m.loading = false
		m.lastRefresh = time.Now()
		m.statuses = msg.snapshot.Statuses
		if msg.err != nil && len(msg.snapshot.Incidents) == 0 {
			m.loadErr = msg.err.Error()
			return m, nil
		}
		m.loadErr = ""
		prevID := ""
		if cur, ok := m.currentIncident(); ok {
			prevID = cur.ID
		}
		m.incidents = msg.snapshot.Incidents
		// Preserve agent-extracted proposed actions across refreshes.
		for i := range m.incidents {
			for _, chatMsg := range m.chats[m.incidents[i].ID] {
				if len(chatMsg.Actions) > 0 {
					appendUniqueActions(&m.incidents[i].ProposedActions, chatMsg.Actions)
				}
			}
		}
		m.applyFilter(prevID)
		m.resizeViewports()
		m.syncAllViewports()
		return m, nil

	case logsLoadedMsg:
		if msg.seq != 0 && msg.seq != m.logsSeq {
			return m, nil
		}
		if msg.seq == 0 && m.logsSeq != 0 {
			return m, nil
		}
		m.logsLoading = false
		for i := range m.incidents {
			if m.incidents[i].ID == msg.incidentID {
				m.incidents[i].Logs = msg.bundle
				break
			}
		}
		m.syncEvidenceViewport()
		return m, nil

	case agentStreamMsg:
		if msg.reqID != 0 && msg.reqID != m.agentReqID {
			return m, nil
		}
		if msg.ev.err != nil {
			if m.agentPendingID == msg.incidentID {
				m.agentPendingID = ""
				m.agentCancel = nil
				m.agentStreamChunks = nil
				m.agentStreamLen = 0
			}
			m.chats[msg.incidentID] = append(m.chats[msg.incidentID], model.AgentMessage{
				Role:      "system",
				Content:   msg.ev.err.Error(),
				Timestamp: time.Now(),
			})
			m.syncAgentViewport()
			m.agentViewport.GotoBottom()
			return m, nil
		}
		if msg.ev.resp != nil {
			if m.agentPendingID == msg.incidentID {
				m.agentPendingID = ""
				m.agentCancel = nil
				m.agentStreamChunks = nil
				m.agentStreamLen = 0
			}
			m.chats[msg.incidentID] = append(m.chats[msg.incidentID], model.AgentMessage{
				Role:      "assistant",
				Content:   msg.ev.resp.Text,
				Timestamp: time.Now(),
				Backend:   msg.ev.resp.Backend,
				Actions:   msg.ev.resp.Actions,
			})
			if len(msg.ev.resp.Actions) > 0 {
				for i := range m.incidents {
					if m.incidents[i].ID == msg.incidentID {
						appendUniqueActions(&m.incidents[i].ProposedActions, msg.ev.resp.Actions)
						break
					}
				}
			}
			m.syncAgentViewport()
			m.agentViewport.GotoBottom()
			return m, nil
		}
		// Incremental chunk arrived: append live and keep reading!
		if m.agentPendingID == msg.incidentID {
			m.agentStreamChunks = append(m.agentStreamChunks, msg.ev.chunk)
			m.agentStreamLen += len(msg.ev.chunk)
			m.syncAgentViewport()
			m.agentViewport.GotoBottom()
		}
		return m, waitForAgentStreamCmd(msg.reqID, msg.incidentID, msg.ch)

	case agentReplyMsg:
		if msg.reqID != 0 && msg.reqID != m.agentReqID {
			return m, nil
		}
		if m.agentPendingID == msg.incidentID {
			m.agentPendingID = ""
			m.agentCancel = nil
			m.agentStreamChunks = nil
			m.agentStreamLen = 0
		}
		if msg.err == nil && msg.resp.Text == "" && len(msg.resp.Actions) == 0 {
			m.syncAgentViewport()
			return m, nil
		}
		if msg.err != nil {
			m.chats[msg.incidentID] = append(m.chats[msg.incidentID], model.AgentMessage{
				Role:      "system",
				Content:   msg.err.Error(),
				Timestamp: time.Now(),
			})
		} else {
			m.chats[msg.incidentID] = append(m.chats[msg.incidentID], model.AgentMessage{
				Role:      "assistant",
				Content:   msg.resp.Text,
				Timestamp: time.Now(),
				Backend:   msg.resp.Backend,
				Actions:   msg.resp.Actions,
			})
			// Merge newly extracted agent actions into the incident (deduped by command).
			if len(msg.resp.Actions) > 0 {
				for i := range m.incidents {
					if m.incidents[i].ID == msg.incidentID {
						appendUniqueActions(&m.incidents[i].ProposedActions, msg.resp.Actions)
						break
					}
				}
			}
		}
		m.syncAgentViewport()
		m.agentViewport.GotoBottom()
		return m, nil

	case actionExecutedMsg:
		m.actionRunning = false
		m.actionConfirming = false
		if msg.err != nil {
			m.actionLastErr = msg.err.Error()
			m.actionLastOutput = msg.result.Output
		} else {
			m.actionLastErr = ""
			m.actionLastOutput = msg.result.Output
			if m.actionLastOutput == "" {
				m.actionLastOutput = "(completed with exit code 0)"
			}
		}
		return m, nil

	case tea.MouseMsg:
		return m.handleMouse(msg)

	case tea.KeyMsg:
		return m.handleKey(msg)

	default:
		// Forward cursor.BlinkMsg and other internal input ticks to the active focused textinput.
		if m.showPalette && m.paletteInput.Focused() {
			var cmd tea.Cmd
			m.paletteInput, cmd = m.paletteInput.Update(msg)
			return m, cmd
		}
		if m.focus == focusAgent && m.promptInput.Focused() {
			var cmd tea.Cmd
			m.promptInput, cmd = m.promptInput.Update(msg)
			return m, cmd
		}
		if m.filtering && m.filterInput.Focused() {
			var cmd tea.Cmd
			m.filterInput, cmd = m.filterInput.Update(msg)
			return m, cmd
		}
		if m.logFiltering && m.logFilterInput.Focused() {
			var cmd tea.Cmd
			m.logFilterInput, cmd = m.logFilterInput.Update(msg)
			m.syncEvidenceViewport()
			return m, cmd
		}
	}

	return m, nil
}

func (m Model) handleKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	key := msg.String()

	if key == "ctrl+c" {
		if m.agentCancel != nil {
			m.agentCancel()
		}
		return m, tea.Quit
	}

	if key == "ctrl+x" && m.agentPendingID != "" {
		return m.cancelAgentRequest()
	}

	// Global privilege elevation toggle
	if key == "ctrl+e" {
		if m.guard.IsElevated() {
			m.guard.DropPrivileges()
			return m, m.setToast("Dropped back to READ-ONLY (RO) mode", false, 4*time.Second)
		}
		m.showElevateModal = true
		return m, nil
	}

	// Global Connect AI picker hotkey (yields to active modals such as Command Palette navigation)
	if key == "ctrl+p" && !m.showPalette && !m.showElevateModal && !m.showActionModal {
		m.openAgentPicker()
		return m, nil
	}

	// 1. Elevation confirmation modal
	if m.showElevateModal {
		switch key {
		case "y", "Y":
			m.guard.Elevate()
			m.showElevateModal = false
			return m, m.setToast("ELEVATED mode active — every command still requires [y/N] confirmation", false, 5*time.Second)
		case "n", "N", "esc", "q":
			m.showElevateModal = false
		}
		return m, nil
	}

	// 2. Command Palette overlay
	if m.showPalette {
		return m.handlePaletteKey(msg)
	}

	// 3. Connect AI Backend picker modal
	if m.showAgentPicker {
		return m.handleAgentPickerKey(key)
	}

	// 4. Proposed Actions / Execution modal
	if m.showActionModal {
		return m.handleActionModalKey(key)
	}

	// 5. Help overlay
	if m.showHelp {
		if key == "?" || key == "esc" || key == "q" || key == "enter" {
			m.showHelp = false
		}
		return m, nil
	}

	// 6. Namespace picker overlay
	if m.showNSPicker {
		switch key {
		case "esc", "q", "n":
			m.showNSPicker = false
		case "up", "k":
			if m.nsCursor > 0 {
				m.nsCursor--
			}
		case "down", "j":
			if m.nsCursor < len(m.namespaces)-1 {
				m.nsCursor++
			}
		case "enter":
			if m.nsCursor >= 0 && m.nsCursor < len(m.namespaces) {
				m.namespace = m.namespaces[m.nsCursor]
				m.showNSPicker = false
				m.loading = true
				m.snapshotSeq++
				return m, tea.Batch(m.spinner.Tick, m.fetchSnapshotCmd(m.snapshotSeq))
			}
			m.showNSPicker = false
		}
		return m, nil
	}

	// 7. Embedded Agent Prompt input focus
	if m.focus == focusAgent && m.promptInput.Focused() {
		switch key {
		case "esc":
			// Dismiss AI drawer cleanly back to full-height Evidence.
			m.promptInput.Blur()
			m.rightLayout = layoutEvidenceFull
			if m.preAIFocus == focusDetail {
				m.focus = focusDetail
			} else {
				m.focus = focusInbox
			}
			m.resizeViewports()
			m.syncAllViewports()
			return m, nil
		case "tab":
			m.promptInput.Blur()
			m.focus = focusInbox
			return m, nil
		case "shift+tab":
			m.promptInput.Blur()
			if m.rightLayout == layoutAgentFull {
				m.focus = focusInbox
			} else {
				m.focus = focusDetail
			}
			return m, nil
		case "ctrl+a":
			m.cycleRightLayout()
			if m.rightLayout == layoutEvidenceFull {
				m.promptInput.Blur()
				m.focus = focusDetail
			}
			return m, nil
		case "up":
			m.agentViewport.ScrollUp(1)
			return m, nil
		case "down":
			m.agentViewport.ScrollDown(1)
			return m, nil
		case "pgup", "ctrl+u":
			m.agentViewport.HalfPageUp()
			return m, nil
		case "pgdown", "ctrl+d":
			m.agentViewport.HalfPageDown()
			return m, nil
		case "enter":
			prompt := strings.TrimSpace(m.promptInput.Value())
			if prompt == "" {
				return m, nil
			}
			if m.agentPendingID != "" {
				return m, m.setToast("Agent is still responding — press Ctrl+X to cancel", false, 3*time.Second)
			}
			m.promptInput.SetValue("")
			return m.submitAgentPrompt(prompt)
		default:
			var cmd tea.Cmd
			m.promptInput, cmd = m.promptInput.Update(msg)
			return m, cmd
		}
	}

	// 8. In-log search typing mode
	if m.logFiltering {
		switch key {
		case "esc":
			m.logFiltering = false
			m.logFilterInput.Blur()
			m.logFilterInput.SetValue("")
			m.viewport.GotoTop()
			m.syncEvidenceViewport()
			return m, nil
		case "enter":
			m.logFiltering = false
			m.logFilterInput.Blur()
			m.syncEvidenceViewport()
			return m, nil
		default:
			var cmd tea.Cmd
			m.logFilterInput, cmd = m.logFilterInput.Update(msg)
			m.viewport.GotoTop()
			m.syncEvidenceViewport()
			return m, cmd
		}
	}

	// 9. Inbox filter typing mode
	if m.filtering {
		switch key {
		case "esc":
			m.filtering = false
			m.filterInput.Blur()
			m.filterInput.SetValue("")
			m.applyFilter("")
			m.resizeViewports()
			m.syncAllViewports()
			m.resetViewportPositions()
			return m, nil
		case "enter":
			m.filtering = false
			m.filterInput.Blur()
			return m, nil
		default:
			var cmd tea.Cmd
			m.filterInput, cmd = m.filterInput.Update(msg)
			m.applyFilter("")
			m.resizeViewports()
			m.syncAllViewports()
			m.resetViewportPositions()
			return m, cmd
		}
	}

	// 10. Global navigation & triage shortcuts
	switch key {
	case "q":
		if m.agentCancel != nil {
			m.agentCancel()
		}
		return m, tea.Quit
	case " ", ":":
		m.openPalette()
		return m, textinput.Blink
	case "?":
		m.showHelp = true
		return m, nil
	case "/":
		if m.focus == focusDetail && m.activeTab == tabLogs {
			m.logFiltering = true
			m.logFilterInput.Focus()
			m.syncEvidenceViewport()
			return m, textinput.Blink
		}
		m.filtering = true
		m.focus = focusInbox
		m.filterInput.Focus()
		return m, textinput.Blink
	case "a":
		if _, ok := m.currentIncident(); ok {
			return m.openAIDrawer()
		}
		return m, nil
	case "A":
		m.openAgentPicker()
		return m, nil
	case "z":
		// Toggle split vs full-height for the active right-hand panel.
		if m.focus == focusAgent {
			if m.rightLayout == layoutAgentFull {
				m.rightLayout = layoutSplit
			} else {
				m.rightLayout = layoutAgentFull
			}
		} else {
			if m.rightLayout == layoutEvidenceFull {
				m.rightLayout = layoutSplit
			} else {
				m.rightLayout = layoutEvidenceFull
			}
		}
		m.resizeViewports()
		m.syncAllViewports()
		return m, nil
	case "Z":
		// Direct toggle for full-height AI box from anywhere.
		if m.rightLayout == layoutAgentFull {
			m.rightLayout = layoutEvidenceFull
		} else {
			m.rightLayout = layoutAgentFull
		}
		m.resizeViewports()
		m.syncAllViewports()
		return m, nil
	case "ctrl+a":
		m.cycleRightLayout()
		return m, nil
	case "x":
		if inc, ok := m.currentIncident(); ok {
			if len(inc.ProposedActions) == 0 {
				return m, m.setToast("No proposed actions yet — ask the Agent for a fix command with [a]", false, 4*time.Second)
			}
			m.actionCursor = 0
			m.actionConfirming = false
			m.actionLastOutput = ""
			m.actionLastErr = ""
			m.showActionModal = true
		}
		return m, nil
	case "r":
		m.loading = true
		m.snapshotSeq++
		return m, tea.Batch(m.spinner.Tick, m.fetchSnapshotCmd(m.snapshotSeq))
	case "R":
		return m.toggleWatch()
	case "n":
		m.openNamespacePicker()
		return m, nil
	case "1", "2", "3", "4", "5", "6":
		m.activeTab = detailTab(key[0] - '1')
		if m.rightLayout == layoutAgentFull {
			if m.height >= 32 {
				m.rightLayout = layoutSplit
			} else {
				m.rightLayout = layoutEvidenceFull
			}
			m.resizeViewports()
		}
		m.viewport.GotoTop()
		m.syncEvidenceViewport()
		return m, nil
	case "[":
		m.activeTab = (m.activeTab + tabCount - 1) % tabCount
		m.viewport.GotoTop()
		m.syncEvidenceViewport()
		return m, nil
	case "]":
		m.activeTab = (m.activeTab + 1) % tabCount
		m.viewport.GotoTop()
		m.syncEvidenceViewport()
		return m, nil
	case "tab":
		switch m.focus {
		case focusInbox:
			if m.rightLayout == layoutAgentFull {
				m.focus = focusAgent
				m.promptInput.Focus()
				return m, textinput.Blink
			}
			m.focus = focusDetail
		case focusDetail:
			// When AI drawer is hidden (2-pane default), Tab stays cleanly between Signals <-> Evidence.
			if m.rightLayout == layoutEvidenceFull {
				m.focus = focusInbox
				return m, nil
			}
			m.focus = focusAgent
			m.promptInput.Focus()
			return m, textinput.Blink
		default:
			m.focus = focusInbox
		}
		return m, nil
	case "shift+tab":
		switch m.focus {
		case focusInbox:
			// When AI drawer is hidden (2-pane default), Shift+Tab stays cleanly between Signals <-> Evidence.
			if m.rightLayout == layoutEvidenceFull {
				m.focus = focusDetail
				return m, nil
			}
			m.focus = focusAgent
			m.promptInput.Focus()
			return m, textinput.Blink
		case focusDetail:
			m.focus = focusInbox
		default:
			if m.rightLayout == layoutAgentFull {
				m.focus = focusInbox
			} else {
				m.focus = focusDetail
			}
		}
		return m, nil
	case "enter", "l", "right":
		if m.focus == focusInbox {
			m.focus = focusDetail
		} else {
			m.activeTab = (m.activeTab + 1) % tabCount
			m.viewport.GotoTop()
			m.syncEvidenceViewport()
		}
		return m, nil
	case "esc", "h", "left":
		if m.focus == focusDetail {
			if key == "esc" {
				if m.activeTab == tabLogs && m.logFilterInput.Value() != "" {
					m.logFilterInput.SetValue("")
					m.viewport.GotoTop()
					m.syncEvidenceViewport()
					return m, nil
				}
				if m.rightLayout != layoutEvidenceFull {
					m.rightLayout = layoutEvidenceFull
					m.resizeViewports()
					m.syncAllViewports()
					return m, nil
				}
				m.focus = focusInbox
			} else if m.activeTab > 0 {
				m.activeTab--
				m.viewport.GotoTop()
				m.syncEvidenceViewport()
			} else {
				m.focus = focusInbox
			}
		} else if key == "esc" && m.focus == focusInbox {
			if m.filterInput.Value() != "" {
				m.filterInput.SetValue("")
				m.applyFilter("")
				m.resizeViewports()
				m.syncAllViewports()
				m.resetViewportPositions()
			} else if m.rightLayout != layoutEvidenceFull {
				m.rightLayout = layoutEvidenceFull
				m.resizeViewports()
				m.syncAllViewports()
			}
		}
		return m, nil
	case "p":
		if inc, ok := m.currentIncident(); ok && inc.ContainerName != "" && inc.PodName != "" {
			wantPrev := inc.Logs.Source != "previous"
			m.activeTab = tabLogs
			m.logsLoading = true
			m.logsSeq++
			m.syncEvidenceViewport()
			return m, tea.Batch(m.spinner.Tick, m.fetchLogsCmd(inc, wantPrev, m.logsSeq))
		}
		return m, nil
	case "c":
		return m.cycleIncidentContainer()
	case "f":
		m.errorsOnly = !m.errorsOnly
		m.activeTab = tabLogs
		m.viewport.GotoTop()
		m.syncEvidenceViewport()
		return m, nil
	case "w":
		m.wrapLogs = !m.wrapLogs
		m.activeTab = tabLogs
		m.viewport.GotoTop()
		m.syncEvidenceViewport()
		return m, nil
	case "e":
		if inc, ok := m.currentIncident(); ok {
			return m, exportReportCmd(inc, m.cluster)
		}
		return m, nil
	case "down", "j":
		if m.focus == focusInbox {
			if m.selected < len(m.filtered)-1 {
				m.selectIncidentIndex(m.selected + 1)
			}
		} else {
			m.viewport.ScrollDown(1)
		}
		return m, nil
	case "up", "k":
		if m.focus == focusInbox {
			if m.selected > 0 {
				m.selectIncidentIndex(m.selected - 1)
			}
		} else {
			m.viewport.ScrollUp(1)
		}
		return m, nil
	case "J", "pgdown", "ctrl+d":
		m.viewport.HalfPageDown()
		return m, nil
	case "K", "pgup", "ctrl+u":
		m.viewport.HalfPageUp()
		return m, nil
	case "g":
		m.viewport.GotoTop()
		return m, nil
	case "G":
		m.viewport.GotoBottom()
		return m, nil
	}

	return m, nil
}

func (m *Model) hasActiveModal() bool {
	return m.showElevateModal || m.showPalette || m.showAgentPicker || m.showActionModal || m.showHelp || m.showNSPicker
}

func (m *Model) selectIncidentIndex(idx int) {
	if idx < 0 || idx >= len(m.filtered) {
		return
	}
	m.selected = idx
	m.logFiltering = false
	m.logFilterInput.Blur()
	m.logFilterInput.SetValue("")
	m.resizeViewports()
	m.syncAllViewports()
	m.resetViewportPositions()
}

func (m Model) openAIDrawer() (tea.Model, tea.Cmd) {
	if m.focus != focusAgent {
		m.preAIFocus = m.focus
	}
	m.focus = focusAgent
	if m.rightLayout == layoutEvidenceFull {
		if m.height >= 32 {
			m.rightLayout = layoutSplit
		} else {
			m.rightLayout = layoutAgentFull
		}
		m.resizeViewports()
		m.syncAllViewports()
	}
	m.promptInput.Focus()
	return m, textinput.Blink
}

func (m Model) cancelAgentRequest() (tea.Model, tea.Cmd) {
	if m.agentPendingID == "" {
		return m, nil
	}
	pendingID := m.agentPendingID
	if m.agentCancel != nil {
		m.agentCancel()
		m.agentCancel = nil
	}
	m.agentReqID++
	m.agentPendingID = ""
	m.agentStreamChunks = nil
	m.agentStreamLen = 0
	m.chats[pendingID] = append(m.chats[pendingID], model.AgentMessage{
		Role:      "system",
		Content:   "Request canceled.",
		Timestamp: time.Now(),
	})
	m.syncAgentViewport()
	m.agentViewport.GotoBottom()
	return m, m.setToast("Canceled in-flight AI request", false, 3*time.Second)
}

func (m Model) toggleWatch() (tea.Model, tea.Cmd) {
	if m.watchInterval <= 0 {
		m.watchInterval = 10 * time.Second
		m.watchPaused = false
		m.watchSeq++
		return m, tea.Batch(
			watchTickCmd(m.watchSeq, m.watchInterval),
			m.setToast(fmt.Sprintf("Auto-refresh enabled (%s)", m.watchInterval), false, 3*time.Second),
		)
	}
	m.watchPaused = !m.watchPaused
	if m.watchPaused {
		return m, m.setToast("Auto-refresh paused (press R to resume)", false, 3*time.Second)
	}
	return m, m.setToast(fmt.Sprintf("Auto-refresh resumed (%s)", m.watchInterval), false, 3*time.Second)
}

func (m Model) cycleIncidentContainer() (tea.Model, tea.Cmd) {
	inc, ok := m.currentIncident()
	if !ok || inc.PodName == "" {
		return m, nil
	}
	if len(inc.Containers) <= 1 {
		return m, m.setToast("Only one container in this pod", false, 2*time.Second)
	}
	curIdx := 0
	for i, c := range inc.Containers {
		if c.Name == inc.ContainerName {
			curIdx = i
			break
		}
	}
	nextIdx := (curIdx + 1) % len(inc.Containers)
	nextCtr := inc.Containers[nextIdx]

	origIdx := m.filtered[m.selected]
	m.incidents[origIdx].ContainerName = nextCtr.Name
	updatedInc := m.incidents[origIdx]

	m.activeTab = tabLogs
	m.logsLoading = true
	m.logsSeq++
	m.viewport.GotoTop()
	m.syncEvidenceViewport()
	wantPrev := nextCtr.Restarts > 0
	return m, tea.Batch(
		m.spinner.Tick,
		m.fetchLogsCmd(updatedInc, wantPrev, m.logsSeq),
		m.setToast(fmt.Sprintf("Switched logs to container %s (%d/%d)", nextCtr.Name, nextIdx+1, len(inc.Containers)), false, 3*time.Second),
	)
}

func (m Model) handleMouse(msg tea.MouseMsg) (tea.Model, tea.Cmd) {
	if m.width == 0 || m.height == 0 {
		return m, nil
	}

	// Wheel scrolling inside modals.
	if m.hasActiveModal() {
		switch msg.Button {
		case tea.MouseButtonWheelUp:
			switch {
			case m.showNSPicker && m.nsCursor > 0:
				m.nsCursor--
			case m.showActionModal && !m.actionConfirming && !m.actionRunning && m.actionCursor > 0:
				m.actionCursor--
			case m.showAgentPicker && m.agentCursor > 0:
				m.agentCursor--
			case m.showPalette && m.paletteCur > 0:
				m.paletteCur--
			}
		case tea.MouseButtonWheelDown:
			switch {
			case m.showNSPicker && m.nsCursor < len(m.namespaces)-1:
				m.nsCursor++
			case m.showActionModal && !m.actionConfirming && !m.actionRunning:
				if inc, ok := m.currentIncident(); ok && m.actionCursor < len(inc.ProposedActions)-1 {
					m.actionCursor++
				}
			case m.showAgentPicker && m.agentCursor < len(m.agentOptions)-1:
				m.agentCursor++
			case m.showPalette && m.paletteCur < len(m.paletteFilt)-1:
				m.paletteCur++
			}
		}
		return m, nil
	}

	leftW, _, gutterX := m.paneWidths()
	evidenceH, agentH, gutterY := m.rightHeights()
	topOffset := 1
	if m.isRoomy() {
		topOffset = 2 // header + gap
	}
	inRight := msg.X >= leftW+gutterX
	inAgent := inRight && agentH > 0 && (evidenceH == 0 || msg.Y >= topOffset+evidenceH+gutterY)

	switch msg.Button {
	case tea.MouseButtonWheelUp:
		if !inRight {
			if m.selected > 0 {
				m.selectIncidentIndex(m.selected - 1)
			}
		} else if inAgent {
			m.agentViewport.ScrollUp(3)
		} else {
			m.viewport.ScrollUp(3)
		}
		return m, nil
	case tea.MouseButtonWheelDown:
		if !inRight {
			if m.selected < len(m.filtered)-1 {
				m.selectIncidentIndex(m.selected + 1)
			}
		} else if inAgent {
			m.agentViewport.ScrollDown(3)
		} else {
			m.viewport.ScrollDown(3)
		}
		return m, nil
	case tea.MouseButtonLeft:
		if msg.Action != tea.MouseActionPress {
			return m, nil
		}
		if !inRight {
			m.promptInput.Blur()
			m.focus = focusInbox
			return m, nil
		}
		if inAgent {
			if _, ok := m.currentIncident(); ok {
				m.focus = focusAgent
				m.promptInput.Focus()
				return m, textinput.Blink
			}
			return m, nil
		}
		m.promptInput.Blur()
		m.focus = focusDetail
		return m, nil
	}
	return m, nil
}

func (m *Model) openNamespacePicker() {
	if len(m.namespaces) == 0 {
		m.namespaces = []string{""}
		if m.namespace != "" {
			m.namespaces = append(m.namespaces, m.namespace)
		}
	}
	m.nsCursor = 0
	for i, ns := range m.namespaces {
		if ns == m.namespace {
			m.nsCursor = i
			break
		}
	}
	m.showNSPicker = true
}

func (m *Model) openAgentPicker() {
	m.agentOptions = agent.DiscoverBackends(m.agentCfg)
	m.agentPickerErr = ""
	m.agentCursor = 0
	activeName := ""
	if m.agentBackend != nil {
		activeName = m.agentBackend.Name()
	}
	for i, opt := range m.agentOptions {
		if opt.Backend != nil && opt.Backend.Name() == activeName {
			m.agentCursor = i
			break
		}
	}
	m.showAgentPicker = true
}

func (m Model) handleAgentPickerKey(key string) (tea.Model, tea.Cmd) {
	switch key {
	case "esc", "q":
		m.showAgentPicker = false
	case "up", "k":
		if m.agentCursor > 0 {
			m.agentCursor--
			m.agentPickerErr = ""
		}
	case "down", "j":
		if m.agentCursor < len(m.agentOptions)-1 {
			m.agentCursor++
			m.agentPickerErr = ""
		}
	case "enter":
		if m.agentCursor >= 0 && m.agentCursor < len(m.agentOptions) {
			opt := m.agentOptions[m.agentCursor]
			if !opt.Available {
				m.agentPickerErr = fmt.Sprintf("%s is not ready: %s", opt.Label, opt.Detail)
				return m, nil
			}
			m.agentBackend = opt.Backend
			m.showAgentPicker = false
			return m, m.setToast(fmt.Sprintf("Connected AI backend: %s", opt.Backend.Name()), false, 4*time.Second)
		}
	}
	return m, nil
}

func (m *Model) cycleRightLayout() {
	switch m.rightLayout {
	case layoutSplit:
		m.rightLayout = layoutAgentFull
	case layoutAgentFull:
		m.rightLayout = layoutEvidenceFull
	default:
		m.rightLayout = layoutSplit
	}
	m.resizeViewports()
	m.syncAllViewports()
}

func (m Model) submitAgentPrompt(prompt string) (tea.Model, tea.Cmd) {
	if prompt == "" || m.agentPendingID != "" {
		return m, nil
	}
	inc, ok := m.currentIncident()
	if !ok {
		return m, nil
	}
	if m.rightLayout == layoutEvidenceFull {
		if m.height >= 32 {
			m.rightLayout = layoutSplit
		} else {
			m.rightLayout = layoutAgentFull
		}
		m.resizeViewports()
	}
	history := append([]model.AgentMessage{}, m.chats[inc.ID]...)
	m.chats[inc.ID] = append(m.chats[inc.ID], model.AgentMessage{
		Role:      "user",
		Content:   prompt,
		Timestamp: time.Now(),
	})
	m.agentPendingID = inc.ID
	m.agentReqID++
	reqCtx, cancel := context.WithCancel(context.Background())
	m.agentCancel = cancel
	m.agentStartedAt = time.Now()
	m.agentStreamChunks = nil
	m.agentStreamLen = 0
	m.syncAgentViewport()
	m.agentViewport.GotoBottom()
	return m, tea.Batch(m.spinner.Tick, m.startAgentStreamCmd(reqCtx, m.agentReqID, inc, history, prompt))
}

func (m Model) handleActionModalKey(key string) (tea.Model, tea.Cmd) {
	inc, ok := m.currentIncident()
	if !ok {
		m.showActionModal = false
		return m, nil
	}

	if m.actionRunning {
		return m, nil
	}

	if m.actionConfirming {
		switch key {
		case "y", "Y":
			if m.actionCursor >= 0 && m.actionCursor < len(inc.ProposedActions) {
				m.actionRunning = true
				return m, tea.Batch(m.spinner.Tick, m.executeActionCmd(inc.ID, inc.ProposedActions[m.actionCursor]))
			}
			m.actionConfirming = false
		case "n", "N", "esc":
			m.actionConfirming = false
		}
		return m, nil
	}

	switch key {
	case "esc", "q", "x":
		m.showActionModal = false
	case "up", "k":
		if m.actionCursor > 0 {
			m.actionCursor--
		}
	case "down", "j":
		if m.actionCursor < len(inc.ProposedActions)-1 {
			m.actionCursor++
		}
	case "c":
		if m.actionCursor >= 0 && m.actionCursor < len(inc.ProposedActions) {
			cmdStr := inc.ProposedActions[m.actionCursor].Command
			m.showActionModal = false
			return m, copyCommandCmd(cmdStr)
		}
	case "enter":
		if !m.guard.IsElevated() {
			m.actionLastErr = safety.ErrReadOnlyBlocked.Error()
			return m, nil
		}
		m.actionConfirming = true
		m.actionLastErr = ""
		m.actionLastOutput = ""
	}
	return m, nil
}

func (m *Model) applyFilter(preserveID string) {
	q := strings.ToLower(strings.TrimSpace(m.filterInput.Value()))
	m.filtered = m.filtered[:0]
	for i, inc := range m.incidents {
		if q == "" ||
			strings.Contains(strings.ToLower(inc.CanonicalService()), q) ||
			strings.Contains(strings.ToLower(inc.PodName), q) ||
			strings.Contains(strings.ToLower(inc.Namespace), q) ||
			strings.Contains(strings.ToLower(string(inc.Badge)), q) ||
			strings.Contains(strings.ToLower(strings.Join(inc.Sources, " ")), q) {
			m.filtered = append(m.filtered, i)
		}
	}
	if preserveID != "" {
		for idx, origIdx := range m.filtered {
			if m.incidents[origIdx].ID == preserveID {
				m.selected = idx
				return
			}
		}
	}
	if m.selected >= len(m.filtered) {
		m.selected = maxInt(0, len(m.filtered)-1)
	}
}

func (m Model) currentIncident() (model.Incident, bool) {
	if len(m.filtered) == 0 || m.selected < 0 || m.selected >= len(m.filtered) {
		return model.Incident{}, false
	}
	return m.incidents[m.filtered[m.selected]], true
}

func (m Model) isRoomy() bool {
	return m.width >= 100 && m.height >= 28
}

func (m Model) bodyHeight() int {
	if m.isRoomy() {
		return maxInt(10, m.height-4) // header(1) + gap(1) + body + gap(1) + footer(1)
	}
	return maxInt(10, m.height-2) // header(1) + body + footer(1)
}

func (m Model) panelChrome() (padX, padY int) {
	if m.isRoomy() {
		return 6, 4 // border(2) + pad(2+2), border(2) + pad(1+1)
	}
	return 4, 2 // border(2) + pad(1+1), border(2) + pad(0)
}

func (m Model) paneWidths() (leftW, rightW, gutterX int) {
	if m.width <= 0 {
		return 34, 64, 2
	}
	gutterX = 1
	if m.isRoomy() {
		gutterX = 2
	}
	leftW = m.width * 32 / 100
	if leftW < 22 {
		leftW = 22
	}
	if leftW > 46 {
		leftW = 46
	}
	if leftW > m.width/2-1 {
		leftW = maxInt(16, m.width/2-1)
	}
	rightW = m.width - leftW - gutterX
	if rightW < 20 {
		rightW = maxInt(16, m.width-leftW-gutterX)
	}
	return leftW, rightW, gutterX
}

func (m Model) rightHeights() (evidenceH, agentH, gutterY int) {
	bodyH := m.bodyHeight()

	switch m.rightLayout {
	case layoutEvidenceFull:
		return bodyH, 0, 0
	case layoutAgentFull:
		return 0, bodyH, 0
	default:
		if m.isRoomy() {
			gutterY = 1
		}
		usableH := maxInt(10, bodyH-gutterY)
		// If screen is too short to cleanly fit two full bordered boxes, favor Evidence with a compact 3-line AI bar.
		if usableH < 24 {
			agentH = 3
			evidenceH = maxInt(7, usableH-agentH)
			return evidenceH, agentH, gutterY
		}
		if m.isRoomy() {
			agentH = maxInt(14, minInt(18, usableH*42/100))
		} else {
			agentH = maxInt(11, minInt(14, usableH*40/100))
		}
		evidenceH = maxInt(10, usableH-agentH)
		// Ensure exact sum so neither panel ever overflows bodyH.
		if evidenceH+agentH > usableH {
			agentH = maxInt(3, usableH-evidenceH)
		}
		return evidenceH, agentH, gutterY
	}
}

func (m *Model) resizeViewports() {
	if m.width <= 0 || m.height <= 0 {
		return
	}
	_, rightW, _ := m.paneWidths()
	padX, padY := m.panelChrome()
	innerW := maxInt(24, rightW-padX)
	evidenceH, agentH, _ := m.rightHeights()
	roomy := m.isRoomy()

	if evidenceH > 0 {
		evInnerH := maxInt(3, evidenceH-padY)
		tight := evInnerH < 13
		diagH := 4
		if inc, ok := m.currentIncident(); ok {
			diagH = lipgloss.Height(renderDiagnosisBanner(inc, innerW, roomy, tight))
		}
		tabH := lipgloss.Height(m.renderTabBar(innerW, tight))
		m.viewport.Width = innerW
		m.viewport.Height = maxInt(1, evInnerH-diagH-tabH)
	}

	if agentH > 3 {
		agInnerH := maxInt(1, agentH-padY)
		// Fixed chrome inside expanded AI panel: header(1) + divider(1) + topSpacer(0|1) + botSpacer(1) + promptBox(3)
		fixedAI := 6
		if roomy {
			fixedAI = 7
		}
		m.agentViewport.Width = innerW
		m.agentViewport.Height = maxInt(1, agInnerH-fixedAI)
	}
	m.promptInput.Width = maxInt(14, innerW-7) // room for "┃  " + "› " + cursor
}

func (m *Model) syncAllViewports() {
	m.syncEvidenceViewport()
	m.syncAgentViewport()
}

func (m *Model) resetViewportPositions() {
	m.viewport.GotoTop()
	if inc, ok := m.currentIncident(); ok && len(m.chats[inc.ID]) > 0 {
		m.agentViewport.GotoBottom()
	} else {
		m.agentViewport.GotoTop()
	}
}

func (m *Model) syncEvidenceViewport() {
	inc, ok := m.currentIncident()
	if !ok {
		m.viewport.SetContent("")
		return
	}
	innerW := maxInt(24, m.viewport.Width)
	var content string
	switch m.activeTab {
	case tabDiff:
		content = renderWhatChangedTab(inc, innerW)
	case tabLogs:
		content = renderLogsAndErrorsTab(inc, m.errorsOnly, m.wrapLogs, m.logsLoading, m.logFilterInput.Value(), m.logFiltering, m.logFilterInput.View(), innerW)
	case tabTraces:
		content = renderTracesTab(inc, innerW)
	case tabAlerts:
		content = renderAlertsMetricsTab(inc, innerW)
	case tabTimeline:
		content = renderTimelineTab(inc, innerW)
	case tabNodePod:
		content = renderNodePodTab(inc, innerW)
	}
	m.viewport.SetContent(content)
}

func (m *Model) syncAgentViewport() {
	inc, ok := m.currentIncident()
	if !ok {
		m.agentViewport.SetContent("")
		return
	}
	innerW := maxInt(24, m.agentViewport.Width)
	backendName := ""
	if m.agentBackend != nil {
		backendName = m.agentBackend.Name()
	}
	msgs := m.chats[inc.ID]
	if m.chatCacheID != inc.ID || m.chatCacheCount != len(msgs) || m.chatCacheWidth != innerW {
		m.chatCacheID = inc.ID
		m.chatCacheCount = len(msgs)
		m.chatCacheWidth = innerW
		m.chatCacheBody = renderChatHistory(msgs, innerW)
	}
	thinking := m.agentPendingID == inc.ID
	buf := ""
	if thinking && len(m.agentStreamChunks) > 0 {
		var sb strings.Builder
		sb.Grow(m.agentStreamLen)
		for _, ch := range m.agentStreamChunks {
			sb.WriteString(ch)
		}
		buf = sb.String()
	}
	content := renderAgentConversation(m.chatCacheBody, len(msgs), inc, thinking, buf, backendName, m.agentStartedAt, m.spinner.View(), innerW)
	m.agentViewport.SetContent(content)
}

func (m Model) View() string {
	if m.width == 0 || m.height == 0 {
		return "Loading wreckage..."
	}

	placeModal := func(modal string) string {
		return lipgloss.Place(
			m.width, m.height,
			lipgloss.Center, lipgloss.Center,
			paintSolidBg(modal, ansiBgPanel),
			lipgloss.WithWhitespaceBackground(colorBgCanvas),
		)
	}

	// Short-circuit before rendering background panes whenever a full-screen modal overlay is active.
	switch {
	case m.showElevateModal:
		return placeModal(m.renderElevateModal())
	case m.showPalette:
		return lipgloss.Place(
			m.width, m.height,
			lipgloss.Center, lipgloss.Center,
			m.renderPaletteModal(),
			lipgloss.WithWhitespaceBackground(colorBgCanvas),
		)
	case m.showAgentPicker:
		return placeModal(m.renderAgentPickerModal())
	case m.showActionModal:
		return placeModal(m.renderActionModal())
	case m.showHelp:
		return placeModal(m.renderHelpModal())
	case m.showNSPicker:
		return placeModal(m.renderNamespaceModal())
	}

	header := m.renderHeader()
	bodyH := m.bodyHeight()
	leftW, rightW, gutterX := m.paneWidths()

	leftPane := m.renderInboxPane(leftW, bodyH)
	rightCol := m.renderRightColumn(rightW)
	gapCol := paintSolidBg(lipgloss.NewStyle().Background(colorBgCanvas).Width(gutterX).Height(bodyH).Render(""), ansiBgCanvas)
	mainRow := lipgloss.JoinHorizontal(lipgloss.Top, leftPane, gapCol, rightCol)
	footer := m.renderFooter()

	if m.isRoomy() {
		rowGap := paintSolidBg(lipgloss.NewStyle().Background(colorBgCanvas).Width(m.width).Render(""), ansiBgCanvas)
		return lipgloss.JoinVertical(lipgloss.Left, header, rowGap, mainRow, rowGap, footer)
	}
	return lipgloss.JoinVertical(lipgloss.Left, header, mainRow, footer)
}

func (m Model) renderHeader() string {
	padX := 0
	if m.isRoomy() {
		padX = 1
	}
	availW := maxInt(20, m.width-2*padX)

	prefix := styleBrand.Render(" WRECKAGE ")
	if m.cluster.Demo {
		prefix += " " + styleDemoTag.Render("DEMO")
	}
	if m.guard.IsElevated() {
		prefix += " " + styleElevatedBadge.Render("ELEVATED")
	} else {
		prefix += " " + styleROBadge.Render("RO")
	}

	var status string
	if m.loading {
		status = m.spinner.View() + " scanning..."
	} else if len(m.incidents) == 0 && m.loadErr == "" {
		status = styleSuccess.Render("✓ 0 signals")
	} else if m.loadErr != "" {
		status = styleCritical.Render("! error")
	} else {
		status = styleCritical.Render(fmt.Sprintf("%d signals", len(m.incidents)))
		if !m.lastRefresh.IsZero() && availW >= 100 {
			status += styleMuted.Render(" · " + m.lastRefresh.Local().Format("15:04:05"))
		}
	}
	if m.watchInterval > 0 && availW >= 92 {
		if m.watchPaused {
			status += styleMuted.Render(" · ↻paused")
		} else {
			status += styleMuted.Render(" · ↻" + m.watchInterval.String())
		}
	}

	ctxName := emptyOrDash(m.cluster.Context)
	nsLabel := m.namespace
	if nsLabel == "" {
		nsLabel = "all"
	}
	metaRaw := fmt.Sprintf("ctx:%s  ·  ns:%s", ctxName, nsLabel)
	if availW >= 106 && m.agentBackend != nil {
		metaRaw += "  ·  ai:" + m.agentBackend.Name()
	}

	availMeta := availW - lipgloss.Width(prefix) - lipgloss.Width(status) - 4
	left := prefix
	if availMeta > 8 {
		left += "  " + styleHeaderMeta.Render(truncate(metaRaw, availMeta))
	}

	gap := maxInt(1, availW-lipgloss.Width(left)-lipgloss.Width(status))
	row := lipgloss.NewStyle().
		Width(m.width).
		MaxWidth(m.width).
		Padding(0, padX).
		Background(colorBgCanvas).
		Render(left + strings.Repeat(" ", gap) + status)
	return paintSolidBg(row, ansiBgCanvas)
}

func (m Model) renderInboxPane(width, height int) string {
	roomy := m.isRoomy()
	panel := makePanelStyle(m.focus == focusInbox, false, roomy)
	padX, padY := m.panelChrome()
	innerW := maxInt(10, width-padX)
	innerH := maxInt(4, height-padY)

	var topLines []string
	title := styleBright.Render(truncate(fmt.Sprintf("Critical Signals (%d)", len(m.filtered)), innerW))
	topLines = append(topLines, title)

	if m.filtering || m.filterInput.Value() != "" {
		topLines = append(topLines, lipgloss.NewStyle().MaxWidth(innerW).Render("/ "+m.filterInput.View()))
	} else {
		topLines = append(topLines, styleMuted.Render(truncate("Press / to filter", innerW)))
	}
	topLines = append(topLines, lipgloss.NewStyle().Foreground(colorSubtle).Render(strings.Repeat("─", innerW)))
	if roomy {
		topLines = append(topLines, "")
	}

	// Reserve bottom lines for active sources footer
	sourcesFooter := m.renderSourcesFooter(innerW)
	sourcesH := len(sourcesFooter)
	listBudget := maxInt(2, innerH-len(topLines)-sourcesH)

	var itemLines []string
	if m.loading && len(m.incidents) == 0 {
		itemLines = append(itemLines, truncate(m.spinner.View()+" Polling...", innerW))
	} else if m.loadErr != "" {
		itemLines = append(itemLines, styleCritical.Render(truncate("Source error:", innerW)))
		wrappedErr := lipgloss.NewStyle().Foreground(colorText).Width(innerW).Render(truncate(m.loadErr, innerW*2))
		itemLines = append(itemLines, strings.Split(wrappedErr, "\n")...)
	} else if len(m.filtered) == 0 {
		if len(m.incidents) == 0 {
			itemLines = append(itemLines, styleSuccess.Render(truncate("All signals nominal!", innerW)), styleMuted.Render(truncate("Press [n] ns or [r] refresh", innerW)))
		} else {
			itemLines = append(itemLines, styleMuted.Render(truncate("No signals match filter.", innerW)))
		}
	} else {
		rowStride := 2
		if roomy && listBudget >= 14 {
			rowStride = 3 // 2 lines per signal + 1 breathing row between signals
		}
		availRows := maxInt(1, listBudget/rowStride)
		start := 0
		if m.selected >= availRows {
			start = m.selected - availRows + 1
		}
		end := start + availRows
		if end > len(m.filtered) {
			end = len(m.filtered)
		}

		for idx := start; idx < end; idx++ {
			inc := m.incidents[m.filtered[idx]]
			isSelected := idx == m.selected

			iconChar := "·"
			sevColor := colorMuted
			switch inc.Severity {
			case model.SeverityCritical:
				iconChar = "!"
				sevColor = colorCritical
			case model.SeverityWarning:
				iconChar = "~"
				sevColor = colorWarning
			}

			badgeTxt := string(inc.Badge)
			if inc.Restarts > 0 {
				badgeTxt = fmt.Sprintf("%s x%d", badgeTxt, inc.Restarts)
			}
			// Guard against narrow terminals so line1 never wraps onto 2 rows.
			maxBadge := maxInt(4, innerW/2-1)
			badgeTxt = truncate(badgeTxt, maxBadge)

			nameMax := maxInt(1, innerW-4-len([]rune(badgeTxt))-1)
			name := truncate(inc.CanonicalService(), nameMax)
			gap := maxInt(1, innerW-4-len([]rune(name))-len([]rune(badgeTxt)))

			ageTime := inc.LastRestartAt
			if ageTime.IsZero() && len(inc.Alerts) > 0 {
				ageTime = inc.Alerts[0].FiredAt
			}
			if ageTime.IsZero() {
				ageTime = inc.PodCreatedAt
			}
			ageTxt := formatAge(ageTime)
			if ageTxt != "-" && innerW >= 24 {
				ageTxt += " ago"
			}
			ageTxt = truncate(ageTxt, maxInt(3, innerW/3))

			srcTag := strings.Join(inc.Sources, "+")
			subRaw := fmt.Sprintf("%s · %s", emptyOrDash(inc.Namespace), srcTag)
			subLeftMax := maxInt(1, innerW-4-len([]rune(ageTxt))-1)
			subLeft := truncate(subRaw, subLeftMax)
			subGap := maxInt(1, innerW-4-len([]rune(subLeft))-len([]rune(ageTxt)))

			var line1, line2 string
			if isSelected {
				bg := lipgloss.NewStyle().Background(colorBgSelect)
				bar := bg.Foreground(colorPrimary).Bold(true).Render("▌ ")
				iconStyled := bg.Foreground(sevColor).Bold(true).Render(iconChar + " ")
				nameStyled := bg.Foreground(colorBright).Bold(true).Render(name)
				pad1 := bg.Render(strings.Repeat(" ", gap))
				badgeStyled := bg.Foreground(sevColor).Bold(true).Render(badgeTxt)
				line1 = bar + iconStyled + nameStyled + pad1 + badgeStyled

				subBar := bg.Foreground(colorPrimary).Render("▌   ")
				subText := bg.Foreground(colorText).Render(subLeft)
				pad2 := bg.Render(strings.Repeat(" ", subGap))
				ageStyled := bg.Foreground(colorMuted).Render(ageTxt)
				line2 = subBar + subText + pad2 + ageStyled
			} else {
				iconStyled := lipgloss.NewStyle().Foreground(sevColor).Bold(true).Render(iconChar)
				nameStyled := lipgloss.NewStyle().Foreground(colorText).Render(name)
				badgeStyled := lipgloss.NewStyle().Foreground(sevColor).Bold(true).Render(badgeTxt)
				line1 = fmt.Sprintf("  %s %s%s%s", iconStyled, nameStyled, strings.Repeat(" ", gap), badgeStyled)
				line2 = styleMuted.Render(fmt.Sprintf("    %s%s%s", subLeft, strings.Repeat(" ", subGap), ageTxt))
			}

			itemLines = append(itemLines, line1, line2)
			if rowStride == 3 && idx < end-1 {
				itemLines = append(itemLines, "")
			}
		}
	}

	// Pad empty space so the Sources footer sits cleanly at the bottom of the left pane.
	for len(itemLines) < listBudget {
		itemLines = append(itemLines, "")
	}
	if len(itemLines) > listBudget {
		itemLines = itemLines[:listBudget]
	}

	all := append(topLines, itemLines...)
	all = append(all, sourcesFooter...)
	rendered := panel.Width(width - 2).Height(height - 2).Render(fitInnerHeight(strings.Join(all, "\n"), innerH))
	return paintSolidBg(rendered, ansiBgPanel)
}

func (m Model) renderSourcesFooter(width int) []string {
	divider := lipgloss.NewStyle().Foreground(colorSubtle).Render(strings.Repeat("─", maxInt(1, width)))
	if len(m.statuses) == 0 {
		return []string{divider, styleMuted.Render("Sources: initializing...")}
	}

	var parts []string
	used := 0
	for _, st := range m.statuses {
		dot := styleMuted.Render("○")
		nameStyle := styleMuted
		if st.Enabled && st.Healthy {
			dot = styleSuccess.Render("●")
			nameStyle = lipgloss.NewStyle().Foreground(colorText)
		} else if st.Enabled && !st.Healthy {
			dot = styleCritical.Render("×")
			nameStyle = styleCritical
		}
		chunkLen := 2 + len([]rune(st.Name)) + 2
		if used+chunkLen > width && len(parts) > 0 {
			break
		}
		parts = append(parts, dot+" "+nameStyle.Render(st.Name))
		used += chunkLen
	}
	return []string{divider, lipgloss.NewStyle().MaxWidth(width).Render(strings.Join(parts, "  "))}
}

func (m Model) renderRightColumn(width int) string {
	evidenceH, agentH, gutterY := m.rightHeights()
	if agentH == 0 {
		return m.renderEvidencePane(width, evidenceH)
	}
	if evidenceH == 0 {
		return m.renderAgentPane(width, agentH)
	}
	evPanel := m.renderEvidencePane(width, evidenceH)
	agPanel := m.renderAgentPane(width, agentH)
	if gutterY > 0 {
		vGap := paintSolidBg(lipgloss.NewStyle().Background(colorBgCanvas).Width(width).Height(gutterY).Render(""), ansiBgCanvas)
		return lipgloss.JoinVertical(lipgloss.Left, evPanel, vGap, agPanel)
	}
	return lipgloss.JoinVertical(lipgloss.Left, evPanel, agPanel)
}

func (m Model) renderEvidencePane(width, height int) string {
	roomy := m.isRoomy()
	panel := makePanelStyle(m.focus == focusDetail, false, roomy)
	padX, padY := m.panelChrome()
	innerW := maxInt(12, width-padX)
	innerH := maxInt(3, height-padY)

	inc, ok := m.currentIncident()
	if !ok {
		msg := styleMuted.Width(innerW).Align(lipgloss.Center).Render("Select a critical signal to inspect correlated diffs, logs, traces, and alerts.")
		empty := lipgloss.Place(innerW, innerH, lipgloss.Center, lipgloss.Center,
			msg,
			lipgloss.WithWhitespaceBackground(colorBgPanel),
		)
		return paintSolidBg(panel.Width(width-2).Height(height-2).Render(fitInnerHeight(empty, innerH)), ansiBgPanel)
	}

	tight := innerH < 13
	banner := renderDiagnosisBanner(inc, innerW, roomy, tight)
	tabs := m.renderTabBar(innerW, tight)
	body := m.viewport.View()

	// Clamp inner content to EXACT innerH lines BEFORE applying rounded borders so the bottom border can NEVER be cut off.
	innerContent := fitInnerHeight(lipgloss.JoinVertical(lipgloss.Left, banner, tabs, body), innerH)
	rendered := panel.Width(width - 2).Height(height - 2).Render(innerContent)
	return paintSolidBg(rendered, ansiBgPanel)
}

func (m Model) renderTabBar(width int, tight bool) string {
	inc, hasInc := m.currentIncident()
	labels := []string{"[1] Diff", "[2] Logs", "[3] Traces", "[4] Alerts", "[5] Time", "[6] Node"}
	if width < 72 {
		labels = []string{"1:Diff", "2:Logs", "3:Tr", "4:Alrt", "5:Time", "6:Node"}
	} else if hasInc && width >= 80 {
		if len(inc.Traces) > 0 {
			labels[2] = fmt.Sprintf("[3] Traces(%d)", len(inc.Traces))
		}
		if len(inc.Alerts) > 0 {
			labels[3] = fmt.Sprintf("[4] Alerts(%d)", len(inc.Alerts))
		}
	}

	var rendered []string
	for i, lbl := range labels {
		tab := detailTab(i)
		if tab == m.activeTab {
			rendered = append(rendered, styleTabActive.Render(lbl))
			continue
		}
		dim := false
		if hasInc {
			if tab == tabTraces && len(inc.Traces) == 0 {
				dim = true
			}
			if tab == tabAlerts && len(inc.Alerts) == 0 && len(inc.Metrics) == 0 {
				dim = true
			}
		}
		if dim {
			rendered = append(rendered, styleTabDim.Render(lbl))
		} else {
			rendered = append(rendered, styleTabInactive.Render(lbl))
		}
	}

	bar := strings.Join(rendered, " ")
	var rightBits []string
	if m.viewport.TotalLineCount() > m.viewport.Height {
		rightBits = append(rightBits, styleMuted.Render(fmt.Sprintf("%3.0f%%", m.viewport.ScrollPercent()*100)))
	}
	if m.rightLayout == layoutEvidenceFull {
		if hasInc && len(m.chats[inc.ID]) > 0 {
			rightBits = append(rightBits, styleCyan.Render(fmt.Sprintf("[a] AI(%d)", len(m.chats[inc.ID]))))
		}
	} else if width >= 74 {
		rightBits = append(rightBits, styleMuted.Render("[z] full"))
	}
	rightStr := strings.Join(rightBits, " ")
	topRow := bar
	if rightStr != "" && lipgloss.Width(bar)+lipgloss.Width(rightStr)+1 <= width {
		gap := maxInt(1, width-lipgloss.Width(bar)-lipgloss.Width(rightStr))
		topRow = bar + strings.Repeat(" ", gap) + rightStr
	}
	divider := lipgloss.NewStyle().Foreground(colorSubtle).Render(strings.Repeat("─", maxInt(1, width)))
	out := lipgloss.NewStyle().MaxWidth(width).Render(topRow) + "\n" + divider
	if m.isRoomy() && !tight {
		out += "\n"
	}
	return out
}

func (m Model) renderAgentPane(width, height int) string {
	roomy := m.isRoomy()
	inc, hasInc := m.currentIncident()
	actionCount := 0
	if hasInc {
		actionCount = len(inc.ProposedActions)
	}

	// Compact 1-line bar mode (when split on a very short terminal)
	if height <= 3 {
		panel := makePanelStyle(m.focus == focusAgent, true, false)
		innerW := maxInt(12, width-4)
		tag := styleAgentBadge.Render("AI")
		if m.focus == focusAgent && m.promptInput.Focused() {
			bar := m.renderShadedPromptBar(innerW, true, inc, hasInc, false)
			return panel.Width(width - 2).Height(height - 2).Render(bar)
		}
		hint := "Press [a] to ask · [Z] full-height AI"
		if hasInc {
			hint = fmt.Sprintf("Press [a] to ask about %s · [Z] full AI", inc.CanonicalService())
		}
		rightHint := ""
		if actionCount > 0 {
			rightHint = styleWarning.Render(fmt.Sprintf("[x] %d", actionCount))
		}
		left := tag + " " + lipgloss.NewStyle().Foreground(colorMuted).Background(colorBgPrompt).Render(truncate(hint, maxInt(10, innerW-lipgloss.Width(tag)-lipgloss.Width(rightHint)-2)))
		gap := maxInt(1, innerW-lipgloss.Width(left)-lipgloss.Width(rightHint))
		barContent := lipgloss.NewStyle().Width(innerW).MaxWidth(innerW).Background(colorBgPrompt).Render(left + strings.Repeat(" ", gap) + rightHint)
		barContent = paintSolidBg(barContent, ansiBgPrompt)
		return panel.Width(width - 2).Height(height - 2).Render(barContent)
	}

	// Expanded / Full-height AI conversation box
	panel := makePanelStyle(m.focus == focusAgent, true, roomy)
	padX, padY := m.panelChrome()
	innerW := maxInt(12, width-padX)
	innerH := maxInt(5, height-padY)

	agentName := "demo"
	if m.agentBackend != nil {
		agentName = m.agentBackend.Name()
	}
	leftHdr := styleAgentBadge.Render("AI") + " " + styleBright.Render(truncate(agentName, 22))
	if hasInc {
		if m.rightLayout == layoutAgentFull {
			leftHdr += " " + styleMuted.Render("· "+inc.CanonicalService()+" ("+string(inc.Badge)+")")
		} else if msgCount := len(m.chats[inc.ID]); msgCount > 0 {
			leftHdr += " " + styleCyan.Render(fmt.Sprintf("(%d msgs)", msgCount))
		} else if len(inc.Sources) > 0 {
			leftHdr += " " + styleMuted.Render("attached:"+strings.Join(inc.Sources, "+"))
		}
	}
	zoomHint := "[Z] full"
	if m.rightLayout == layoutAgentFull {
		zoomHint = "[Z] split"
	}
	isTypingAI := m.focus == focusAgent && m.promptInput.Focused()
	rightParts := []string{}
	if isTypingAI {
		if m.rightLayout == layoutAgentFull {
			rightParts = append(rightParts, styleMuted.Render("[Ctrl+A] evidence"))
		} else {
			rightParts = append(rightParts, styleMuted.Render("[Ctrl+A] full"))
		}
		rightParts = append(rightParts, styleMuted.Render("[Ctrl+P] AI"), styleMuted.Render("[Esc] exit"))
	} else {
		if actionCount > 0 {
			rightParts = append(rightParts, styleWarning.Render(fmt.Sprintf("[x] %d", actionCount)))
		}
		rightParts = append(rightParts, styleMuted.Render("[A] AI"), styleMuted.Render(zoomHint))
	}
	rightHdr := strings.Join(rightParts, " ")

	hdrGap := maxInt(1, innerW-lipgloss.Width(leftHdr)-lipgloss.Width(rightHdr))
	headerLine := lipgloss.NewStyle().MaxWidth(innerW).Render(leftHdr + strings.Repeat(" ", hdrGap) + rightHdr)
	divider := lipgloss.NewStyle().Foreground(colorSubtle).Render(strings.Repeat("─", maxInt(1, innerW)))
	spacer := lipgloss.NewStyle().Width(innerW).Background(colorBgPanel).Render("")

	convo := m.agentViewport.View()
	promptBox := m.renderShadedPromptBar(innerW, isTypingAI, inc, hasInc, true)

	// Consistent rhythm matching Inbox & Evidence: header -> divider -> (blank row) -> chat -> blank row -> shaded prompt box.
	var topParts []string
	topParts = append(topParts, headerLine, divider)
	if roomy {
		topParts = append(topParts, spacer)
	}
	topParts = append(topParts, convo, spacer)

	topBlock := paintSolidBg(lipgloss.JoinVertical(lipgloss.Left, topParts...), ansiBgPanel)
	inner := fitInnerHeight(lipgloss.JoinVertical(lipgloss.Left, topBlock, promptBox), innerH)
	return panel.Width(width - 2).Height(height - 2).Render(inner)
}

// fitInnerHeight guarantees inner panel content never exceeds targetH lines so Lip Gloss
// never clips a panel's bottom rounded border on short laptop screens.
func fitInnerHeight(content string, targetH int) string {
	if targetH <= 0 {
		return ""
	}
	lines := strings.Split(content, "\n")
	if len(lines) > targetH {
		lines = lines[:targetH]
	}
	return strings.Join(lines, "\n")
}

// renderShadedPromptBar renders an OpenCode-style lightly shaded input box with a continuous left accent stripe.
// When tall is true, it renders 3 lines (top padding, input line, bottom padding) for comfortable typing.
func (m Model) renderShadedPromptBar(width int, active bool, inc model.Incident, hasInc bool, tall bool) string {
	barColor := colorSubtle
	if active {
		barColor = colorAccent
	}
	stripe := lipgloss.NewStyle().Foreground(barColor).Background(colorBgPrompt).Bold(true).Render("┃  ")

	var inner string
	if active {
		inner = m.promptInput.View()
	} else {
		placeholder := "Press [a] to ask about this signal..."
		if hasInc {
			placeholder = fmt.Sprintf("Press [a] to ask about %s...", inc.CanonicalService())
		}
		inner = lipgloss.NewStyle().Foreground(colorMuted).Background(colorBgPrompt).Render("› " + truncate(placeholder, maxInt(10, width-6)))
	}

	rowStyle := lipgloss.NewStyle().Width(width).MaxWidth(width).Background(colorBgPrompt)
	midLine := paintSolidBg(rowStyle.Render(stripe+inner), ansiBgPrompt)
	if !tall {
		return midLine
	}
	padLine := paintSolidBg(rowStyle.Render(stripe), ansiBgPrompt)
	return lipgloss.JoinVertical(lipgloss.Left, padLine, midLine, padLine)
}

func (m Model) renderFooter() string {
	padX := 0
	if m.isRoomy() {
		padX = 1
	}
	availW := maxInt(20, m.width-2*padX)

	var raw string
	switch {
	case m.toast != "":
		if m.toastErr {
			raw = styleToastErr.Render(" " + truncate(m.toast, availW-2) + " ")
		} else {
			raw = styleToast.Render(" " + truncate(m.toast, availW-2) + " ")
		}
	case m.logFiltering:
		label := "LOG SEARCH: "
		raw = styleAccent.Render(label) + styleFooter.Render(truncate("Type to filter log lines · Enter keep · Esc clear", maxInt(10, availW-len(label))))
	case m.filtering:
		label := "FILTER: "
		raw = styleAccent.Render(label) + styleFooter.Render(truncate("Type to match · Enter apply · Esc clear", maxInt(10, availW-len(label))))
	case m.focus == focusAgent && m.promptInput.Focused():
		label := "AI DRAWER: "
		hints := "Enter send · ↑/↓ scroll · Tab panes · Ctrl+P switch AI · Esc close"
		if m.agentPendingID != "" {
			hints = "Ctrl+X cancel · ↑/↓ scroll · Tab panes · Esc hide"
		}
		raw = styleAccent.Render(label) + styleFooter.Render(truncate(hints, maxInt(10, availW-len(label))))
	case m.focus == focusDetail:
		label := "EVIDENCE: "
		hints := "j/k scroll · g/G top/end · h/l or 1-6 tabs · a ask AI · x actions · Space commands · Esc signals"
		if m.activeTab == tabLogs {
			if inc, ok := m.currentIncident(); ok && inc.PodName != "" && inc.ContainerName != "" {
				if len(inc.Containers) > 1 {
					hints = "j/k scroll · p prev/curr · c ctr · / search · f errors · w wrap · a ask AI · Esc back"
				} else {
					hints = "j/k scroll · p prev/curr · / search · f errors · w wrap · a ask AI · Esc back"
				}
			} else {
				hints = "j/k scroll · / search · f errors · w wrap · 1-6 tabs · a ask AI · Esc back"
			}
		}
		raw = styleAccent.Render(label) + styleFooter.Render(truncate(hints, maxInt(10, availW-len(label))))
	default:
		label := "SIGNALS: "
		hints := "j/k select · Enter inspect · / filter · 1-6 tabs · a ask AI · x actions · Space commands · ? help · q quit"
		if m.filterInput.Value() != "" {
			hints = "j/k select · Esc clear filter · Enter inspect · 1-6 tabs · a ask AI · Space commands · q quit"
		}
		raw = styleAccent.Render(label) + styleFooter.Render(truncate(hints, maxInt(10, availW-len(label))))
	}
	row := lipgloss.NewStyle().
		Width(m.width).
		MaxWidth(m.width).
		Padding(0, padX).
		Background(colorBgCanvas).
		Render(raw)
	return paintSolidBg(row, ansiBgCanvas)
}
