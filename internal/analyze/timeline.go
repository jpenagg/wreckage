package analyze

import (
	"fmt"
	"sort"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/jpenagg/wreckage/internal/model"
)

// BuildTimeline merges Kubernetes Events, container termination timestamps,
// and pod creation time into a single chronological list.
func BuildTimeline(pod *corev1.Pod, events []corev1.Event, node *model.NodeInfo) []model.TimelineEvent {
	var out []model.TimelineEvent

	if !pod.CreationTimestamp.IsZero() {
		out = append(out, model.TimelineEvent{
			Timestamp: pod.CreationTimestamp.Time,
			Kind:      "rollout",
			Severity:  model.SeverityInfo,
			Reason:    "PodCreated",
			Message:   fmt.Sprintf("Pod %s created in namespace %s", pod.Name, pod.Namespace),
			Count:     1,
		})
	}

	for _, cs := range append(append([]corev1.ContainerStatus{}, pod.Status.InitContainerStatuses...), pod.Status.ContainerStatuses...) {
		if term := cs.LastTerminationState.Terminated; term != nil && !term.FinishedAt.IsZero() {
			sev := model.SeverityWarning
			if term.ExitCode != 0 {
				sev = model.SeverityCritical
			}
			out = append(out, model.TimelineEvent{
				Timestamp: term.FinishedAt.Time,
				Kind:      "crash",
				Severity:  sev,
				Reason:    emptyOr(term.Reason, fmt.Sprintf("Exit %d", term.ExitCode)),
				Message:   fmt.Sprintf("Container %s terminated (exit %d)%s", cs.Name, term.ExitCode, optionalSuffix(term.Message)),
				Count:     1,
			})
		}
		if term := cs.State.Terminated; term != nil && !term.FinishedAt.IsZero() && term.ExitCode != 0 {
			out = append(out, model.TimelineEvent{
				Timestamp: term.FinishedAt.Time,
				Kind:      "crash",
				Severity:  model.SeverityCritical,
				Reason:    emptyOr(term.Reason, fmt.Sprintf("Exit %d", term.ExitCode)),
				Message:   fmt.Sprintf("Container %s terminated (exit %d)%s", cs.Name, term.ExitCode, optionalSuffix(term.Message)),
				Count:     1,
			})
		}
	}

	for _, ev := range events {
		ts := eventTimestamp(ev)
		kind := "event"
		sev := model.SeverityInfo
		if ev.Type == corev1.EventTypeWarning {
			sev = model.SeverityWarning
		}
		switch ev.Reason {
		case "Unhealthy":
			kind = "probe"
			sev = model.SeverityWarning
		case "Killing":
			if strings.Contains(strings.ToLower(ev.Message), "liveness") {
				kind = "probe"
			} else {
				kind = "crash"
			}
			sev = model.SeverityCritical
		case "BackOff", "OOMKilling", "Evicted", "Failed", "FailedScheduling":
			kind = "crash"
			if ev.Reason == "FailedScheduling" {
				kind = "event"
			}
			sev = model.SeverityCritical
		case "ScalingReplicaSet", "SuccessfulCreate":
			kind = "rollout"
		}

		count := ev.Count
		if count <= 0 {
			count = 1
		}
		out = append(out, model.TimelineEvent{
			Timestamp: ts,
			Kind:      kind,
			Severity:  sev,
			Reason:    ev.Reason,
			Message:   strings.TrimSpace(ev.Message),
			Count:     count,
		})
	}

	if node != nil && len(node.Pressures) > 0 {
		out = append(out, model.TimelineEvent{
			Timestamp: time.Now(),
			Kind:      "node",
			Severity:  model.SeverityCritical,
			Reason:    "NodePressure",
			Message:   fmt.Sprintf("Node %s reporting active pressure: %s", node.Name, strings.Join(node.Pressures, ", ")),
			Count:     1,
		})
	}

	sort.SliceStable(out, func(i, j int) bool {
		return out[i].Timestamp.Before(out[j].Timestamp)
	})
	return out
}

func eventTimestamp(ev corev1.Event) time.Time {
	if !ev.LastTimestamp.IsZero() {
		return ev.LastTimestamp.Time
	}
	if !ev.EventTime.IsZero() {
		return ev.EventTime.Time
	}
	if !ev.FirstTimestamp.IsZero() {
		return ev.FirstTimestamp.Time
	}
	return ev.CreationTimestamp.Time
}

func optionalSuffix(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	return ": " + s
}
