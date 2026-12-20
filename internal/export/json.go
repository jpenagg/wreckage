package export

import (
	"encoding/json"
	"time"

	"github.com/jpenagg/wreckage/internal/model"
	"github.com/jpenagg/wreckage/internal/redact"
)

// JSONReport is the structured, secret-redacted output emitted by `wrkg --json`.
type JSONReport struct {
	Cluster   model.ClusterInfo    `json:"cluster"`
	FetchedAt time.Time            `json:"fetchedAt"`
	Sources   []model.SourceStatus `json:"sources,omitempty"`
	Incidents []model.Incident     `json:"incidents"`
}

// ScrubIncident returns a copy of inc with logs, error clusters, alerts, traces,
// timeline messages, and diagnosis text passed through redact.Scrub.
func ScrubIncident(inc model.Incident) model.Incident {
	inc.Diagnosis.Headline = redact.Scrub(inc.Diagnosis.Headline)
	inc.Diagnosis.Summary = redact.Scrub(inc.Diagnosis.Summary)
	inc.Diagnosis.LikelyCulprit = redact.Scrub(inc.Diagnosis.LikelyCulprit)
	if len(inc.Diagnosis.NextSteps) > 0 {
		steps := make([]string, len(inc.Diagnosis.NextSteps))
		for i, step := range inc.Diagnosis.NextSteps {
			steps[i] = redact.Scrub(step)
		}
		inc.Diagnosis.NextSteps = steps
	}

	if len(inc.Logs.Lines) > 0 {
		lines := make([]model.LogLine, len(inc.Logs.Lines))
		copy(lines, inc.Logs.Lines)
		for i := range lines {
			lines[i].Text = redact.Scrub(lines[i].Text)
		}
		inc.Logs.Lines = lines
	}
	inc.Logs.Error = redact.Scrub(inc.Logs.Error)

	if len(inc.ErrorClusters) > 0 {
		clusters := make([]model.ErrorCluster, len(inc.ErrorClusters))
		copy(clusters, inc.ErrorClusters)
		for i := range clusters {
			clusters[i].Message = redact.Scrub(clusters[i].Message)
		}
		inc.ErrorClusters = clusters
	}

	if len(inc.Timeline) > 0 {
		tl := make([]model.TimelineEvent, len(inc.Timeline))
		copy(tl, inc.Timeline)
		for i := range tl {
			tl[i].Message = redact.Scrub(tl[i].Message)
		}
		inc.Timeline = tl
	}

	if len(inc.Alerts) > 0 {
		alerts := make([]model.Alert, len(inc.Alerts))
		copy(alerts, inc.Alerts)
		for i := range alerts {
			alerts[i].Summary = redact.Scrub(alerts[i].Summary)
			if len(alerts[i].Labels) > 0 {
				lbls := make(map[string]string, len(alerts[i].Labels))
				for k, v := range alerts[i].Labels {
					lbls[k] = redact.Scrub(v)
				}
				alerts[i].Labels = lbls
			}
		}
		inc.Alerts = alerts
	}

	if len(inc.Traces) > 0 {
		traces := make([]model.Trace, len(inc.Traces))
		copy(traces, inc.Traces)
		for i := range traces {
			traces[i].Error = redact.Scrub(traces[i].Error)
			if len(traces[i].Spans) > 0 {
				spans := make([]model.Span, len(traces[i].Spans))
				copy(spans, traces[i].Spans)
				for j := range spans {
					spans[j].ErrorMsg = redact.Scrub(spans[j].ErrorMsg)
				}
				traces[i].Spans = spans
			}
		}
		inc.Traces = traces
	}

	if inc.RevisionDiff != nil && len(inc.RevisionDiff.Changes) > 0 {
		diffCopy := *inc.RevisionDiff
		changes := make([]model.DiffChange, len(diffCopy.Changes))
		copy(changes, diffCopy.Changes)
		for i := range changes {
			changes[i].Before = redact.Scrub(changes[i].Before)
			changes[i].After = redact.Scrub(changes[i].After)
		}
		diffCopy.Changes = changes
		inc.RevisionDiff = &diffCopy
	}

	if len(inc.ProposedActions) > 0 {
		actions := make([]model.ProposedAction, len(inc.ProposedActions))
		copy(actions, inc.ProposedActions)
		for i := range actions {
			actions[i].Title = redact.Scrub(actions[i].Title)
			actions[i].Command = redact.Scrub(actions[i].Command)
			actions[i].Reason = redact.Scrub(actions[i].Reason)
		}
		inc.ProposedActions = actions
	}

	if len(inc.Containers) > 0 {
		containers := make([]model.ContainerSummary, len(inc.Containers))
		copy(containers, inc.Containers)
		for i := range containers {
			containers[i].State = redact.Scrub(containers[i].State)
			containers[i].LastReason = redact.Scrub(containers[i].LastReason)
		}
		inc.Containers = containers
	}

	if inc.NodeInfo != nil && len(inc.NodeInfo.Conditions) > 0 {
		nodeCopy := *inc.NodeInfo
		conds := make([]model.NodeCondition, len(nodeCopy.Conditions))
		copy(conds, nodeCopy.Conditions)
		for i := range conds {
			conds[i].Message = redact.Scrub(conds[i].Message)
		}
		nodeCopy.Conditions = conds
		inc.NodeInfo = &nodeCopy
	}

	return inc
}

// RenderJSON formats incidents and source statuses as indented, secret-redacted JSON.
func RenderJSON(cluster model.ClusterInfo, fetchedAt time.Time, statuses []model.SourceStatus, incidents []model.Incident) (string, error) {
	scrubbed := make([]model.Incident, len(incidents))
	for i, inc := range incidents {
		scrubbed[i] = ScrubIncident(inc)
	}
	var scrubbedStatuses []model.SourceStatus
	if len(statuses) > 0 {
		scrubbedStatuses = make([]model.SourceStatus, len(statuses))
		copy(scrubbedStatuses, statuses)
		for i := range scrubbedStatuses {
			scrubbedStatuses[i].Message = redact.Scrub(scrubbedStatuses[i].Message)
		}
	}
	payload := JSONReport{
		Cluster:   cluster,
		FetchedAt: fetchedAt,
		Sources:   scrubbedStatuses,
		Incidents: scrubbed,
	}
	raw, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return "", err
	}
	return string(raw) + "\n", nil
}
