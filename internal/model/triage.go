package model

import (
	"strings"
	"time"
)

// Severity ranks how urgent an incident is for inbox sorting and styling.
type Severity int

const (
	SeverityInfo Severity = iota
	SeverityWarning
	SeverityCritical
)

func (s Severity) String() string {
	switch s {
	case SeverityCritical:
		return "CRITICAL"
	case SeverityWarning:
		return "WARNING"
	default:
		return "INFO"
	}
}

// StatusBadge is a compact, scannable failure classification shown in the inbox and banner.
type StatusBadge string

const (
	BadgeOOMKilled  StatusBadge = "OOMKilled"
	BadgeCrashLoop  StatusBadge = "CrashLoop"
	BadgeProbeKill  StatusBadge = "ProbeKill"
	BadgeImagePull  StatusBadge = "ImagePull"
	BadgeConfigErr  StatusBadge = "ConfigErr"
	BadgePending    StatusBadge = "Pending"
	BadgeEvicted    StatusBadge = "Evicted"
	BadgeTerminated StatusBadge = "Error"
	BadgeRestarted  StatusBadge = "Restarted"
	BadgeNotReady   StatusBadge = "NotReady"
	BadgeAlert      StatusBadge = "Alerting"
	BadgeErrorSpike StatusBadge = "ErrorSpike"
	BadgeLatency    StatusBadge = "HighLatency"
)

// PrivilegeMode controls whether wreckage is strictly read-only or allowed to run user-approved actions.
type PrivilegeMode string

const (
	ModeReadOnly PrivilegeMode = "RO"
	ModeElevated PrivilegeMode = "ELEVATED"
)

// ClusterInfo describes the active runtime target.
type ClusterInfo struct {
	Context    string `json:"context,omitempty"`
	Cluster    string `json:"cluster,omitempty"`
	Namespace  string `json:"namespace,omitempty"` // empty means all namespaces
	Demo       bool   `json:"demo,omitempty"`
	Kubeconfig string `json:"-"` // explicit local kubeconfig path when provided (never serialized over HTTP)
}

// KubectlPrefix returns "kubectl" pinned to the active kubeconfig and context when non-default
// so proposed actions never execute against the wrong cluster.
func (c ClusterInfo) KubectlPrefix() string {
	var b strings.Builder
	b.WriteString("kubectl")
	if c.Kubeconfig != "" {
		b.WriteString(" --kubeconfig ")
		b.WriteString(shellQuoteArg(c.Kubeconfig))
	}
	if !c.Demo && c.Context != "" && c.Context != "in-cluster" {
		b.WriteString(" --context ")
		b.WriteString(shellQuoteArg(c.Context))
	}
	return b.String()
}

func shellQuoteArg(s string) string {
	if s == "" {
		return "''"
	}
	safe := true
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if !((ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') ||
			ch == '-' || ch == '_' || ch == '.' || ch == '/' || ch == ':' || ch == '@' || ch == '+') {
			safe = false
			break
		}
	}
	if safe {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// SourceStatus reports the health and capabilities of a configured signal source.
type SourceStatus struct {
	Name         string   `json:"name"`
	Type         string   `json:"type"` // kubernetes, prometheus, loki, tempo, exec, demo
	Enabled      bool     `json:"enabled"`
	Healthy      bool     `json:"healthy"`
	Capabilities []string `json:"capabilities,omitempty"` // incidents, diff, logs, traces, alerts, metrics
	ItemCount    int      `json:"itemCount,omitempty"`
	Message      string   `json:"message,omitempty"`
}

// Incident is the unified service/workload triage view correlated across all configured sources.
type Incident struct {
	ID            string `json:"id"`
	Service       string `json:"service"`
	Namespace     string `json:"namespace"`
	PodName       string `json:"podName,omitempty"`
	ContainerName string `json:"containerName,omitempty"`

	WorkloadKind string `json:"workloadKind,omitempty"`
	WorkloadName string `json:"workloadName,omitempty"`

	Severity      Severity    `json:"severity"`
	Badge         StatusBadge `json:"badge"`
	Phase         string      `json:"phase,omitempty"`
	Restarts      int32       `json:"restarts,omitempty"`
	AffectedPods  int         `json:"affectedPods,omitempty"`
	LastRestartAt time.Time   `json:"lastRestartAt,omitempty"`
	PodCreatedAt  time.Time   `json:"podCreatedAt,omitempty"`

	Sources []string `json:"sources,omitempty"`

	NodeName   string             `json:"nodeName,omitempty"`
	NodeInfo   *NodeInfo          `json:"nodeInfo,omitempty"`
	Containers []ContainerSummary `json:"containers,omitempty"`

	Diagnosis       Diagnosis        `json:"diagnosis"`
	RevisionDiff    *RevisionDiff    `json:"revisionDiff,omitempty"`
	Timeline        []TimelineEvent  `json:"timeline,omitempty"`
	Logs            LogBundle        `json:"logs"`
	ErrorClusters   []ErrorCluster   `json:"errorClusters,omitempty"`
	Traces          []Trace          `json:"traces,omitempty"`
	Alerts          []Alert          `json:"alerts,omitempty"`
	Metrics         []MetricSnapshot `json:"metrics,omitempty"`
	ProposedActions []ProposedAction `json:"proposedActions,omitempty"`
}

// CanonicalService returns the primary service/workload identifier for display and correlation.
func (inc Incident) CanonicalService() string {
	if inc.Service != "" {
		return inc.Service
	}
	if inc.WorkloadName != "" {
		return inc.WorkloadName
	}
	return inc.PodName
}

// ContainerSummary captures per-container status for the Node & Pod tab.
type ContainerSummary struct {
	Name          string `json:"name"`
	Image         string `json:"image"`
	Ready         bool   `json:"ready"`
	Init          bool   `json:"init,omitempty"`
	Restarts      int32  `json:"restarts"`
	State         string `json:"state"`
	LastExitCode  *int32 `json:"lastExitCode,omitempty"`
	LastReason    string `json:"lastReason,omitempty"`
	CPURequest    string `json:"cpuRequest,omitempty"`
	CPULimit      string `json:"cpuLimit,omitempty"`
	MemoryRequest string `json:"memoryRequest,omitempty"`
	MemoryLimit   string `json:"memoryLimit,omitempty"`
}

// Diagnosis is the plain-English summary of why the workload is unhealthy.
type Diagnosis struct {
	Headline      string   `json:"headline"`
	ExitCode      *int32   `json:"exitCode,omitempty"`
	Signal        string   `json:"signal,omitempty"`
	Reason        string   `json:"reason,omitempty"`
	Summary       string   `json:"summary,omitempty"`
	LikelyCulprit string   `json:"likelyCulprit,omitempty"`
	NextSteps     []string `json:"nextSteps,omitempty"`
}

// RevisionDiff captures semantic differences between the failing pod template and the last healthy revision.
type RevisionDiff struct {
	WorkloadKind     string       `json:"workloadKind"`
	WorkloadName     string       `json:"workloadName"`
	CurrentRevision  string       `json:"currentRevision"`
	PreviousRevision string       `json:"previousRevision"`
	CurrentOwner     string       `json:"currentOwner,omitempty"`
	PreviousOwner    string       `json:"previousOwner,omitempty"`
	Changes          []DiffChange `json:"changes,omitempty"`
	NoPreviousReason string       `json:"noPreviousReason,omitempty"`
}

// DiffChange represents one meaningful field change between two revisions.
type DiffChange struct {
	Category string `json:"category"` // image, resources, env, probe, command, config
	Field    string `json:"field"`
	Before   string `json:"before"`
	After    string `json:"after"`
	Suspect  bool   `json:"suspect,omitempty"`
	Note     string `json:"note,omitempty"`
}

// TimelineEvent is an entry in the merged chronological incident timeline.
type TimelineEvent struct {
	Timestamp time.Time `json:"timestamp"`
	Kind      string    `json:"kind"` // rollout, event, crash, probe, node, alert, trace, error
	Severity  Severity  `json:"severity"`
	Reason    string    `json:"reason"`
	Message   string    `json:"message"`
	Count     int32     `json:"count,omitempty"`
	Source    string    `json:"source,omitempty"`
}

// LogBundle holds container or aggregated logs and metadata about their source.
type LogBundle struct {
	Source    string    `json:"source"` // "previous", "current", "loki", etc.
	Container string    `json:"container,omitempty"`
	Lines     []LogLine `json:"lines,omitempty"`
	Error     string    `json:"error,omitempty"`
}

// LogLine is a parsed log line with severity classification for highlighting.
type LogLine struct {
	Number    int    `json:"number"`
	Timestamp string `json:"timestamp,omitempty"`
	Text      string `json:"text"`
	Level     string `json:"level"` // "error", "warn", "info"
	Source    string `json:"source,omitempty"`
}

// ErrorCluster represents a grouped critical error signature from logs or error trackers (Loki, Sentry, etc.).
type ErrorCluster struct {
	Source        string    `json:"source"`
	Message       string    `json:"message"`
	Count         int       `json:"count"`
	FirstSeen     time.Time `json:"firstSeen,omitempty"`
	LastSeen      time.Time `json:"lastSeen,omitempty"`
	SampleTraceID string    `json:"sampleTraceId,omitempty"`
}

// Alert represents a firing or pending alert from Prometheus, Alertmanager, Datadog, etc.
type Alert struct {
	Name       string            `json:"name"`
	Source     string            `json:"source"`
	Severity   Severity          `json:"severity"`
	State      string            `json:"state"` // firing, pending
	Summary    string            `json:"summary"`
	Labels     map[string]string `json:"labels,omitempty"`
	FiredAt    time.Time         `json:"firedAt,omitempty"`
	RunbookURL string            `json:"runbookUrl,omitempty"`
}

// MetricSnapshot captures a key Golden Signal metric and optional sparkline series.
type MetricSnapshot struct {
	Name      string    `json:"name"`
	Source    string    `json:"source"`
	Value     string    `json:"value"`
	Baseline  string    `json:"baseline,omitempty"`
	Status    string    `json:"status,omitempty"` // ok, warn, critical
	Sparkline []float64 `json:"sparkline,omitempty"`
}

// Trace represents an errored or high-latency distributed trace.
type Trace struct {
	TraceID     string    `json:"traceId"`
	Source      string    `json:"source"`
	RootService string    `json:"rootService"`
	Operation   string    `json:"operation"`
	DurationMs  float64   `json:"durationMs"`
	Status      string    `json:"status"` // error, slow, ok
	Error       string    `json:"error,omitempty"`
	Timestamp   time.Time `json:"timestamp,omitempty"`
	Spans       []Span    `json:"spans,omitempty"`
}

// Span is an individual hop within a Trace waterfall.
type Span struct {
	SpanID     string            `json:"spanId"`
	ParentID   string            `json:"parentId,omitempty"`
	Service    string            `json:"service"`
	Operation  string            `json:"operation"`
	StartMs    float64           `json:"startMs"`
	DurationMs float64           `json:"durationMs"`
	Error      bool              `json:"error,omitempty"`
	ErrorMsg   string            `json:"errorMsg,omitempty"`
	Tags       map[string]string `json:"tags,omitempty"`
}

// ProposedAction is a suggested remediation command that can be inspected or executed under Elevated mode.
type ProposedAction struct {
	Title   string `json:"title"`
	Command string `json:"command"`
	Risk    string `json:"risk"` // low, medium, high
	Reason  string `json:"reason,omitempty"`
	Source  string `json:"source,omitempty"` // diagnosis, agent
}

// AgentMessage stores a turn in the embedded TUI agent conversation for an incident.
type AgentMessage struct {
	Role      string           `json:"role"` // user, assistant, system
	Content   string           `json:"content"`
	Timestamp time.Time        `json:"timestamp"`
	Backend   string           `json:"backend,omitempty"`
	Actions   []ProposedAction `json:"actions,omitempty"`
}

// NodeInfo summarizes the hosting node's health and conditions.
type NodeInfo struct {
	Name           string          `json:"name"`
	Ready          bool            `json:"ready"`
	Unschedulable  bool            `json:"unschedulable,omitempty"`
	KubeletVersion string          `json:"kubeletVersion,omitempty"`
	InstanceType   string          `json:"instanceType,omitempty"`
	Zone           string          `json:"zone,omitempty"`
	AllocatableCPU string          `json:"allocatableCpu,omitempty"`
	AllocatableMem string          `json:"allocatableMem,omitempty"`
	Conditions     []NodeCondition `json:"conditions,omitempty"`
	Pressures      []string        `json:"pressures,omitempty"`
}

// NodeCondition mirrors a Kubernetes NodeCondition for display.
type NodeCondition struct {
	Type    string `json:"type"`
	Status  string `json:"status"`
	Reason  string `json:"reason,omitempty"`
	Message string `json:"message,omitempty"`
}
