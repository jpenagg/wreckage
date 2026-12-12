package source

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/jpenagg/wreckage/internal/config"
	"github.com/jpenagg/wreckage/internal/model"
)

// PluginRequest is passed as JSON on stdin to external `type: exec` plugins.
type PluginRequest struct {
	Action    string            `json:"action"` // "list" or "enrich"
	Namespace string            `json:"namespace,omitempty"`
	Service   string            `json:"service,omitempty"`
	Pod       string            `json:"pod,omitempty"`
	Options   map[string]string `json:"options,omitempty"`
}

// PluginResponse is read as JSON from stdout of external `type: exec` plugins.
type PluginResponse struct {
	Incidents       []model.Incident       `json:"incidents,omitempty"`
	Alerts          []model.Alert          `json:"alerts,omitempty"`
	Traces          []model.Trace          `json:"traces,omitempty"`
	ErrorClusters   []model.ErrorCluster   `json:"errorClusters,omitempty"`
	Metrics         []model.MetricSnapshot `json:"metrics,omitempty"`
	Timeline        []model.TimelineEvent  `json:"timeline,omitempty"`
	ProposedActions []model.ProposedAction `json:"proposedActions,omitempty"`
}

// ExecPluginSource turns any external script or binary into a first-class wreckage signal source.
type ExecPluginSource struct {
	cfg config.SourceConfig
}

func NewExecPluginSource(cfg config.SourceConfig) *ExecPluginSource {
	return &ExecPluginSource{cfg: cfg}
}

func (e *ExecPluginSource) Name() string { return firstNonEmpty(e.cfg.Name, "plugin") }
func (e *ExecPluginSource) Type() string { return "exec" }
func (e *ExecPluginSource) Capabilities() []string {
	return []string{"incidents", "alerts", "traces", "errors", "metrics"}
}

func (e *ExecPluginSource) Fetch(ctx context.Context, namespace string) (FetchResult, error) {
	resp, err := e.invoke(ctx, PluginRequest{
		Action:    "list",
		Namespace: namespace,
		Options:   e.cfg.Options,
	})
	if err != nil {
		return FetchResult{}, err
	}

	// Ensure source name is stamped on plugin outputs.
	for i := range resp.Incidents {
		addUniqueSource(&resp.Incidents[i].Sources, e.Name())
	}
	for i := range resp.Alerts {
		if resp.Alerts[i].Source == "" {
			resp.Alerts[i].Source = e.Name()
		}
	}
	for i := range resp.Traces {
		if resp.Traces[i].Source == "" {
			resp.Traces[i].Source = e.Name()
		}
	}

	return FetchResult{
		Incidents:     resp.Incidents,
		Alerts:        resp.Alerts,
		Traces:        resp.Traces,
		ErrorClusters: resp.ErrorClusters,
	}, nil
}

func (e *ExecPluginSource) Enrich(ctx context.Context, inc *model.Incident) error {
	if e.cfg.Options["enrich"] != "true" {
		return nil
	}
	resp, err := e.invoke(ctx, PluginRequest{
		Action:    "enrich",
		Namespace: inc.Namespace,
		Service:   inc.CanonicalService(),
		Pod:       inc.PodName,
		Options:   e.cfg.Options,
	})
	if err != nil {
		return err
	}
	attached := false
	if len(resp.Alerts) > 0 {
		inc.Alerts = append(inc.Alerts, resp.Alerts...)
		attached = true
	}
	if len(resp.Traces) > 0 {
		inc.Traces = append(inc.Traces, resp.Traces...)
		attached = true
	}
	if len(resp.ErrorClusters) > 0 {
		inc.ErrorClusters = append(inc.ErrorClusters, resp.ErrorClusters...)
		attached = true
	}
	if len(resp.Metrics) > 0 {
		inc.Metrics = append(inc.Metrics, resp.Metrics...)
		attached = true
	}
	if len(resp.Timeline) > 0 {
		inc.Timeline = append(inc.Timeline, resp.Timeline...)
		attached = true
	}
	if len(resp.ProposedActions) > 0 {
		inc.ProposedActions = append(inc.ProposedActions, resp.ProposedActions...)
		attached = true
	}
	if attached {
		addUniqueSource(&inc.Sources, e.Name())
	}
	return nil
}

func (e *ExecPluginSource) invoke(ctx context.Context, payload PluginRequest) (PluginResponse, error) {
	if strings.TrimSpace(e.cfg.Command) == "" {
		return PluginResponse{}, fmt.Errorf("exec plugin %q has empty command", e.Name())
	}

	runCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	cmd := exec.CommandContext(runCtx, e.cfg.Command, e.cfg.Args...)
	cmd.Env = os.Environ()
	for k, v := range e.cfg.Env {
		cmd.Env = append(cmd.Env, fmt.Sprintf("%s=%s", k, v))
	}

	reqBytes, err := json.Marshal(payload)
	if err != nil {
		return PluginResponse{}, err
	}
	cmd.Stdin = bytes.NewReader(reqBytes)

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg != "" {
			return PluginResponse{}, fmt.Errorf("plugin %q failed: %s", e.Name(), msg)
		}
		return PluginResponse{}, fmt.Errorf("plugin %q failed: %w", e.Name(), err)
	}

	raw := bytes.TrimSpace(stdout.Bytes())
	if len(raw) == 0 {
		return PluginResponse{}, nil
	}
	var resp PluginResponse
	if err := json.Unmarshal(raw, &resp); err != nil {
		return PluginResponse{}, fmt.Errorf("plugin %q returned invalid JSON: %w", e.Name(), err)
	}
	return resp, nil
}
