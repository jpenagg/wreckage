package safety

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/jpenagg/wreckage/internal/model"
)

// ErrReadOnlyBlocked is returned whenever execution is attempted while in Read-Only mode.
var ErrReadOnlyBlocked = errors.New("blocked: wreckage is in READ-ONLY mode (elevate with Ctrl+E or --allow-actions)")

// ExecResult records the outcome of running an approved remediation command.
type ExecResult struct {
	Command    string
	ExitCode   int
	Output     string
	Duration   time.Duration
	ExecutedAt time.Time
}

// AuditEntry is written as JSONL to the local audit log on every elevated execution.
type AuditEntry struct {
	Timestamp  time.Time `json:"timestamp"`
	IncidentID string    `json:"incidentId"`
	Command    string    `json:"command"`
	Risk       string    `json:"risk"`
	ExitCode   int       `json:"exitCode"`
	DurationMs int64     `json:"durationMs"`
	Error      string    `json:"error,omitempty"`
}

const maxExecOutputBytes = 256 * 1024

// Guard enforces Read-Only vs. Elevated mode, classifies command risk, and audit-logs executions.
type Guard struct {
	mu           sync.RWMutex
	auditMu      sync.Mutex
	mode         model.PrivilegeMode
	auditLogPath string
	demoDryRun   bool
}

// NewGuard creates a privilege guard (Read-Only by default unless allowActions is true).
func NewGuard(allowActions bool, auditLogPath string) *Guard {
	mode := model.ModeReadOnly
	if allowActions {
		mode = model.ModeElevated
	}
	return &Guard{
		mode:         mode,
		auditLogPath: auditLogPath,
	}
}

// SetDemoDryRun prevents elevated executions from running real shell commands during --demo sessions.
func (g *Guard) SetDemoDryRun(enabled bool) {
	g.mu.Lock()
	g.demoDryRun = enabled
	g.mu.Unlock()
}

func (g *Guard) IsDemoDryRun() bool {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.demoDryRun
}

func (g *Guard) Mode() model.PrivilegeMode {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.mode
}

func (g *Guard) IsElevated() bool {
	return g.Mode() == model.ModeElevated
}

func (g *Guard) Elevate() {
	g.mu.Lock()
	g.mode = model.ModeElevated
	g.mu.Unlock()
}

func (g *Guard) DropPrivileges() {
	g.mu.Lock()
	g.mode = model.ModeReadOnly
	g.mu.Unlock()
}

// ClassifyRisk inspects a shell command and returns "low", "medium", or "high".
func ClassifyRisk(cmd string) string {
	lower := strings.ToLower(strings.TrimSpace(cmd))
	highPatterns := []string{
		"delete namespace",
		"delete ns",
		"delete node",
		"drain ",
		"rm -rf",
		"drop table",
		"kubectl delete ",
		"helm uninstall",
		"scale --replicas=0",
		"| bash",
		"| sh",
		"|sh",
		"|bash",
		"sudo ",
		"eval ",
		"mkfs",
		"chmod 777",
	}
	for _, pat := range highPatterns {
		if strings.Contains(lower, pat) {
			return "high"
		}
	}

	mediumPatterns := []string{
		"rollout undo",
		"rollout restart",
		"patch ",
		"apply ",
		"scale ",
		"set image",
		"set resources",
		"cordon ",
		"taint ",
		"&&",
		";",
	}
	for _, pat := range mediumPatterns {
		if strings.Contains(lower, pat) {
			return "medium"
		}
	}

	return "low"
}

// Execute runs an explicitly approved command via bash -c ONLY when in Elevated mode,
// and appends an audit record to the audit log.
func (g *Guard) Execute(ctx context.Context, incidentID string, action model.ProposedAction) (ExecResult, error) {
	if !g.IsElevated() {
		return ExecResult{Command: action.Command}, ErrReadOnlyBlocked
	}
	command := strings.TrimSpace(action.Command)
	if command == "" {
		return ExecResult{}, errors.New("empty command")
	}

	start := time.Now()
	risk := maxRisk(ClassifyRisk(command), action.Risk)

	if g.IsDemoDryRun() {
		res := ExecResult{
			Command:    command,
			ExitCode:   0,
			Output:     fmt.Sprintf("[DEMO DRY-RUN] Simulated execution (no real cluster changes made):\n$ %s", command),
			Duration:   time.Since(start),
			ExecutedAt: start,
		}
		_ = g.writeAudit(AuditEntry{
			Timestamp:  start.UTC(),
			IncidentID: incidentID,
			Command:    "[demo-dry-run] " + command,
			Risk:       risk,
			ExitCode:   0,
			DurationMs: res.Duration.Milliseconds(),
		})
		return res, nil
	}

	runCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	cmd := exec.CommandContext(runCtx, "bash", "-c", command)
	buf := &limitedBuffer{limit: maxExecOutputBytes}
	cmd.Stdout = buf
	cmd.Stderr = buf

	err := cmd.Run()
	dur := time.Since(start)
	exitCode := 0
	errStr := ""
	if err != nil {
		errStr = err.Error()
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			exitCode = exitErr.ExitCode()
		} else {
			exitCode = 1
		}
	}

	_ = g.writeAudit(AuditEntry{
		Timestamp:  start.UTC(),
		IncidentID: incidentID,
		Command:    command,
		Risk:       risk,
		ExitCode:   exitCode,
		DurationMs: dur.Milliseconds(),
		Error:      errStr,
	})

	res := ExecResult{
		Command:    command,
		ExitCode:   exitCode,
		Output:     strings.TrimRight(buf.String(), "\r\n"),
		Duration:   dur,
		ExecutedAt: start,
	}
	if err != nil {
		return res, fmt.Errorf("command exited %d: %w", exitCode, err)
	}
	return res, nil
}

func (g *Guard) writeAudit(entry AuditEntry) error {
	if g.auditLogPath == "" {
		return nil
	}
	g.auditMu.Lock()
	defer g.auditMu.Unlock()
	if err := os.MkdirAll(filepath.Dir(g.auditLogPath), 0o700); err != nil {
		return err
	}
	line, err := json.Marshal(entry)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(g.auditLogPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.Write(append(line, '\n'))
	return err
}

func riskRank(risk string) int {
	switch strings.ToLower(strings.TrimSpace(risk)) {
	case "high":
		return 3
	case "medium":
		return 2
	case "low":
		return 1
	default:
		return 0
	}
}

func maxRisk(a, b string) string {
	if riskRank(b) > riskRank(a) {
		return strings.ToLower(strings.TrimSpace(b))
	}
	if riskRank(a) > 0 {
		return strings.ToLower(strings.TrimSpace(a))
	}
	return "low"
}

type limitedBuffer struct {
	mu        sync.Mutex
	buf       bytes.Buffer
	limit     int
	truncated bool
}

func (l *limitedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	origLen := len(p)
	if l.limit <= 0 {
		_, err := l.buf.Write(p)
		return origLen, err
	}
	rem := l.limit - l.buf.Len()
	if rem > 0 {
		if len(p) > rem {
			p = p[:rem]
			l.truncated = true
		}
		_, _ = l.buf.Write(p)
	} else {
		l.truncated = true
	}
	return origLen, nil
}

func (l *limitedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.truncated {
		return l.buf.String() + "\n... (output truncated)"
	}
	return l.buf.String()
}
