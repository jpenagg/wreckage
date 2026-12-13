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

	return inc
}

// RenderJSON formats incidents and source statuses as indented, secret-redacted JSON.
func RenderJSON(cluster model.ClusterInfo, fetchedAt time.Time, statuses []model.SourceStatus, incidents []model.Incident) (string, error) {
	scrubbed := make([]model.Incident, len(incidents))
	for i, inc := range incidents {
		scrubbed[i] = ScrubIncident(inc)
	}
	payload := JSONReport{
		Cluster:   cluster,
		FetchedAt: fetchedAt,
		Sources:   statuses,
		Incidents: scrubbed,
	}
	raw, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return "", err
	}
	return string(raw) + "\n", nil
}
