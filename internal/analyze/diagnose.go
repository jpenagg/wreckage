package analyze

import (
	"fmt"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/jpenagg/wreckage/internal/model"
)

// DefaultRecentRestartWindow flags recently restarted pods even if they are currently running.
const DefaultRecentRestartWindow = 2 * time.Hour

// IsUnhealthy returns true if a pod warrants SRE triage attention.
func IsUnhealthy(pod *corev1.Pod, now time.Time) bool {
	if pod == nil {
		return false
	}
	if pod.Status.Phase == corev1.PodFailed || pod.Status.Phase == corev1.PodUnknown {
		return true
	}
	if pod.Status.Reason == "Evicted" {
		return true
	}
	if pod.Status.Phase == corev1.PodPending {
		// Ignore brand-new pods still pulling/scheduling for < 20s unless already failing.
		if hasContainerError(pod) || hasUnschedulableCondition(pod) {
			return true
		}
		if !pod.CreationTimestamp.IsZero() && now.Sub(pod.CreationTimestamp.Time) > 20*time.Second {
			return true
		}
	}

	if hasContainerError(pod) {
		return true
	}

	// Flag running pods that restarted recently or are still NotReady after 45s.
	for _, cs := range pod.Status.ContainerStatuses {
		if cs.RestartCount > 0 {
			if term := cs.LastTerminationState.Terminated; term != nil && !term.FinishedAt.IsZero() {
				if now.Sub(term.FinishedAt.Time) <= DefaultRecentRestartWindow {
					return true
				}
			}
			// If restart count is elevated even without recent timestamp, surface it.
			if cs.RestartCount >= 3 {
				return true
			}
		}
		if pod.Status.Phase == corev1.PodRunning && !cs.Ready && !pod.CreationTimestamp.IsZero() && now.Sub(pod.CreationTimestamp.Time) > 45*time.Second {
			return true
		}
	}

	return false
}

// SelectTargetContainer chooses the most interesting/broken container in a pod.
func SelectTargetContainer(pod *corev1.Pod) (*corev1.ContainerStatus, bool) {
	// Init containers block everything else if broken.
	for i := range pod.Status.InitContainerStatuses {
		cs := &pod.Status.InitContainerStatuses[i]
		if !cs.Ready && (cs.State.Waiting != nil || (cs.State.Terminated != nil && cs.State.Terminated.ExitCode != 0)) {
			return cs, true
		}
	}

	var best *corev1.ContainerStatus
	bestScore := -1
	for i := range pod.Status.ContainerStatuses {
		cs := &pod.Status.ContainerStatuses[i]
		score := containerBrokenScore(cs)
		if score > bestScore {
			bestScore = score
			best = cs
		}
	}
	return best, false
}

func containerBrokenScore(cs *corev1.ContainerStatus) int {
	score := int(cs.RestartCount)
	if cs.State.Waiting != nil {
		switch cs.State.Waiting.Reason {
		case "CrashLoopBackOff":
			score += 100
		case "ImagePullBackOff", "ErrImagePull", "CreateContainerConfigError", "CreateContainerError":
			score += 90
		default:
			score += 30
		}
	}
	if cs.State.Terminated != nil && cs.State.Terminated.ExitCode != 0 {
		score += 80
		if cs.State.Terminated.Reason == "OOMKilled" {
			score += 30
		}
	}
	if cs.LastTerminationState.Terminated != nil {
		if cs.LastTerminationState.Terminated.Reason == "OOMKilled" {
			score += 50
		} else if cs.LastTerminationState.Terminated.ExitCode != 0 {
			score += 20
		}
	}
	if !cs.Ready {
		score += 15
	}
	return score
}

// DiagnosePod produces a structured, plain-English diagnosis for a pod by correlating
// container states, exit codes, Kubernetes events, node pressure, and revision diffs.
func DiagnosePod(
	pod *corev1.Pod,
	target *corev1.ContainerStatus,
	events []corev1.Event,
	node *model.NodeInfo,
	diff *model.RevisionDiff,
) (model.Severity, model.StatusBadge, model.Diagnosis) {
	// 1. Pod Eviction
	if pod.Status.Reason == "Evicted" {
		diag := model.Diagnosis{
			Headline: "Pod evicted by kubelet",
			Reason:   "Evicted",
			Summary:  emptyOr(pod.Status.Message, "Kubelet evicted this pod due to node resource pressure."),
			NextSteps: []string{
				"Inspect node disk/memory pressure in the [6] Node tab",
				"Check ephemeral-storage limits or unbounded local temp/log files",
			},
		}
		if node != nil && len(node.Pressures) > 0 {
			diag.LikelyCulprit = fmt.Sprintf("Node %s reporting %s", node.Name, strings.Join(node.Pressures, ", "))
		}
		return model.SeverityCritical, model.BadgeEvicted, diag
	}

	// 2. Pending / Unschedulable
	if pod.Status.Phase == corev1.PodPending && (target == nil || !isWaitingImageOrConfig(target)) {
		schedMsg := findSchedulingMessage(pod, events)
		diag := model.Diagnosis{
			Headline: "Pod cannot be scheduled onto any node",
			Reason:   "Unschedulable",
			Summary:  emptyOr(schedMsg, "Pod has remained in Pending state waiting for cluster capacity or volume binding."),
			NextSteps: []string{
				"Review scheduler constraints (CPU/memory requests, nodeSelector, taints/tolerations)",
				"Check if any referenced PersistentVolumeClaims are still Pending",
			},
		}
		lowerSched := strings.ToLower(schedMsg)
		if culprit := AnnotateSuspectChanges(diff, model.BadgePending); culprit != "" {
			diag.LikelyCulprit = culprit
		} else if strings.Contains(lowerSched, "persistentvolumeclaim") || strings.Contains(lowerSched, "unbound") {
			diag.LikelyCulprit = "Referenced PersistentVolumeClaim is missing or still unbound"
		} else if strings.Contains(schedMsg, "Insufficient") {
			diag.LikelyCulprit = "Cluster lacks allocatable capacity matching pod resource requests"
		} else if strings.Contains(lowerSched, "taint") {
			diag.LikelyCulprit = "Missing toleration for node taint"
		} else if strings.Contains(lowerSched, "affinity") || strings.Contains(lowerSched, "nodeselector") {
			diag.LikelyCulprit = "No nodes match pod nodeSelector or affinity rules"
		}
		return model.SeverityWarning, model.BadgePending, diag
	}

	// Determine primary container state & exit info.
	var (
		waitReason  string
		waitMsg     string
		termReason  string
		termMsg     string
		exitCodePtr *int32
	)
	if target != nil {
		if target.State.Waiting != nil {
			waitReason = target.State.Waiting.Reason
			waitMsg = target.State.Waiting.Message
		}
		if target.State.Terminated != nil {
			termReason = target.State.Terminated.Reason
			termMsg = target.State.Terminated.Message
			code := target.State.Terminated.ExitCode
			exitCodePtr = &code
		} else if target.LastTerminationState.Terminated != nil {
			termReason = target.LastTerminationState.Terminated.Reason
			termMsg = target.LastTerminationState.Terminated.Message
			code := target.LastTerminationState.Terminated.ExitCode
			exitCodePtr = &code
		}
	}

	memLimit := containerMemoryLimit(pod, target)
	livenessKilled := hasLivenessKillEvent(events, target)

	// 3. ImagePullBackOff / ErrImagePull
	if waitReason == "ImagePullBackOff" || waitReason == "ErrImagePull" {
		img := ""
		if target != nil {
			img = target.Image
		}
		diag := model.Diagnosis{
			Headline: fmt.Sprintf("Failed to pull image %s", shortImage(img)),
			Reason:   waitReason,
			Summary:  emptyOr(waitMsg, "Container runtime could not pull the image—verify tag existence and imagePullSecrets."),
			NextSteps: []string{
				"Verify the image tag/digest exists in the registry",
				"Check imagePullSecrets and node registry credentials",
			},
		}
		if culprit := AnnotateSuspectChanges(diff, model.BadgeImagePull); culprit != "" {
			diag.LikelyCulprit = culprit
		}
		return model.SeverityCritical, model.BadgeImagePull, diag
	}

	// 4. CreateContainerConfigError / CreateContainerError
	if waitReason == "CreateContainerConfigError" || waitReason == "CreateContainerError" || waitReason == "InvalidImageName" {
		diag := model.Diagnosis{
			Headline: "Container failed to start due to missing or invalid configuration",
			Reason:   waitReason,
			Summary:  emptyOr(waitMsg, "A referenced ConfigMap, Secret, or key is missing in this namespace."),
			NextSteps: []string{
				"Verify all referenced ConfigMaps and Secrets exist in the pod's namespace",
				"Compare [1] Diff to see newly added env/volume references",
			},
		}
		if culprit := AnnotateSuspectChanges(diff, model.BadgeConfigErr); culprit != "" {
			diag.LikelyCulprit = culprit
		}
		return model.SeverityCritical, model.BadgeConfigErr, diag
	}

	// 5. Sneaky classic: Exit 137 from Liveness Probe Kill (NOT OOMKilled!)
	if exitCodePtr != nil && *exitCodePtr == 137 && termReason != "OOMKilled" && livenessKilled {
		diag := model.Diagnosis{
			Headline: "Killed by kubelet after liveness probe failed (SIGKILL, NOT OOM)",
			ExitCode: exitCodePtr,
			Signal:   "SIGKILL",
			Reason:   "LivenessProbeFailed",
			Summary:  "Exit code 137 is often mistaken for OOMKilled, but kubelet explicitly killed this container after repeated liveness probe failures and SIGTERM grace timeout.",
			NextSteps: []string{
				"Check [1] Diff for tightened livenessProbe timeout/period settings",
				"Inspect [2] Logs and [3] Traces for event-loop blocking or hung health endpoints",
			},
		}
		if culprit := AnnotateSuspectChanges(diff, model.BadgeProbeKill); culprit != "" {
			diag.LikelyCulprit = culprit
		} else {
			diag.LikelyCulprit = "Liveness probe failed consecutively and container did not exit gracefully on SIGTERM"
		}
		return model.SeverityCritical, model.BadgeProbeKill, diag
	}

	// 6. Genuine OOMKilled
	if termReason == "OOMKilled" || (exitCodePtr != nil && *exitCodePtr == 137 && !livenessKilled) {
		limitHeadline := "container memory limit"
		limitPhrase := "its cgroup memory limit"
		if memLimit != "" {
			limitHeadline = fmt.Sprintf("%s memory limit", memLimit)
			limitPhrase = fmt.Sprintf("its %s cgroup memory limit", memLimit)
		}
		diag := model.Diagnosis{
			Headline: fmt.Sprintf("Killed by Linux OOM killer (%s)", limitHeadline),
			ExitCode: exitCodePtr,
			Signal:   "SIGKILL",
			Reason:   "OOMKilled",
			Summary:  fmt.Sprintf("The kernel sent SIGKILL because container memory usage exceeded %s. App shutdown hooks and in-process heap dumpers do not run on SIGKILL.", limitPhrase),
			NextSteps: []string{
				"Check [1] Diff for lowered memory limits or caching/concurrency env changes",
				"Inspect [2] Logs (previous) for large allocations, batch spikes, or leak warnings",
			},
		}
		if culprit := AnnotateSuspectChanges(diff, model.BadgeOOMKilled); culprit != "" {
			diag.LikelyCulprit = culprit
		} else if node != nil && containsString(node.Pressures, "MemoryPressure") {
			diag.LikelyCulprit = fmt.Sprintf("Host node %s is under MemoryPressure", node.Name)
		}
		return model.SeverityCritical, model.BadgeOOMKilled, diag
	}

	// 7. CrashLoopBackOff or non-zero exit crash (including failed Jobs)
	if waitReason == "CrashLoopBackOff" || (exitCodePtr != nil && *exitCodePtr != 0) || pod.Status.Phase == corev1.PodFailed {
		badge := model.BadgeCrashLoop
		if waitReason != "CrashLoopBackOff" {
			badge = model.BadgeTerminated
		}
		signal, explanation := explainExitCode(exitCodePtr)
		isJob := hasOwnerKind(pod, "Job")
		headline := fmt.Sprintf("Container crashing repeatedly (%s)", explanation)
		if isJob && badge == model.BadgeTerminated {
			headline = fmt.Sprintf("Job pod failed (%s)", explanation)
		} else if badge == model.BadgeTerminated {
			headline = fmt.Sprintf("Container exited abnormally (%s)", explanation)
		}
		summary := emptyOr(termMsg, emptyOr(pod.Status.Message, fmt.Sprintf("Container exited with %s.", explanation)))
		if waitReason == "CrashLoopBackOff" {
			summary = fmt.Sprintf("Kubelet is backing off restarts after container exited with %s.", explanation)
		}
		nextSteps := []string{
			"Inspect [2] Logs (previous) for the panic, exception, or fatal startup error",
			"Check [1] Diff for new image tags, renamed env vars, or entrypoint changes",
		}
		if isJob {
			nextSteps = []string{
				"Inspect [2] Logs for the failing Job task error or exit trace",
				"Check Job backoffLimit / activeDeadlineSeconds and upstream input data",
			}
		}
		diag := model.Diagnosis{
			Headline:  headline,
			ExitCode:  exitCodePtr,
			Signal:    signal,
			Reason:    emptyOr(waitReason, emptyOr(termReason, emptyOr(pod.Status.Reason, "Error"))),
			Summary:   summary,
			NextSteps: nextSteps,
		}
		if culprit := AnnotateSuspectChanges(diff, badge); culprit != "" {
			diag.LikelyCulprit = culprit
		}
		return model.SeverityCritical, badge, diag
	}

	// 8. Probe failures / NotReady while running
	if hasUnhealthyProbeEvent(events) || (target != nil && !target.Ready) {
		diag := model.Diagnosis{
			Headline: "Container running but failing health probes (NotReady)",
			Reason:   "Unhealthy",
			Summary:  "Pod is running, but readiness/liveness checks are failing so Service endpoints will not route traffic to it.",
			NextSteps: []string{
				"Inspect [5] Time for exact HTTP/TCP probe failure responses",
				"Verify upstream dependencies and probe path/port configuration",
			},
		}
		if culprit := AnnotateSuspectChanges(diff, model.BadgeNotReady); culprit != "" {
			diag.LikelyCulprit = culprit
		}
		return model.SeverityWarning, model.BadgeNotReady, diag
	}

	// 9. Recently restarted (currently recovered)
	diag := model.Diagnosis{
		Headline: "Pod recently restarted and is currently running",
		ExitCode: exitCodePtr,
		Reason:   emptyOr(termReason, "Restarted"),
		Summary:  "Container experienced recent restarts; inspect previous logs and timeline to confirm the issue is resolved.",
		NextSteps: []string{
			"Review [2] Logs (previous) to verify why the prior container instance died",
		},
	}
	return model.SeverityWarning, model.BadgeRestarted, diag
}

// ExplainExitCode converts a Linux/Kubernetes exit status into signal name + human explanation.
func explainExitCode(code *int32) (signal string, explanation string) {
	if code == nil {
		return "", "unknown exit code"
	}
	c := *code
	switch c {
	case 0:
		return "", "exit 0 (clean exit)"
	case 1:
		return "", "exit 1 (application error)"
	case 2:
		return "", "exit 2 (fatal runtime error or invalid CLI flags)"
	case 126:
		return "", "exit 126 (command invoked cannot execute / permission denied)"
	case 127:
		return "", "exit 127 (command not found / bad entrypoint)"
	case 130:
		return "SIGINT", "exit 130 / SIGINT"
	case 134:
		return "SIGABRT", "exit 134 / SIGABRT (abort / assertion failure)"
	case 137:
		return "SIGKILL", "exit 137 / SIGKILL"
	case 139:
		return "SIGSEGV", "exit 139 / SIGSEGV (segmentation fault)"
	case 143:
		return "SIGTERM", "exit 143 / SIGTERM (graceful termination signal)"
	default:
		if c > 128 && c < 165 {
			return fmt.Sprintf("SIG%d", c-128), fmt.Sprintf("exit %d (killed by signal %d)", c, c-128)
		}
		return "", fmt.Sprintf("exit %d", c)
	}
}

func hasContainerError(pod *corev1.Pod) bool {
	all := append(append([]corev1.ContainerStatus{}, pod.Status.InitContainerStatuses...), pod.Status.ContainerStatuses...)
	for _, cs := range all {
		if cs.State.Waiting != nil {
			switch cs.State.Waiting.Reason {
			case "CrashLoopBackOff", "ImagePullBackOff", "ErrImagePull",
				"CreateContainerConfigError", "CreateContainerError",
				"RunContainerError", "InvalidImageName":
				return true
			}
		}
		if cs.State.Terminated != nil && cs.State.Terminated.ExitCode != 0 {
			return true
		}
	}
	return false
}

func hasUnschedulableCondition(pod *corev1.Pod) bool {
	for _, c := range pod.Status.Conditions {
		if c.Type == corev1.PodScheduled && c.Status == corev1.ConditionFalse && c.Reason == corev1.PodReasonUnschedulable {
			return true
		}
	}
	return false
}

func isWaitingImageOrConfig(cs *corev1.ContainerStatus) bool {
	if cs == nil || cs.State.Waiting == nil {
		return false
	}
	switch cs.State.Waiting.Reason {
	case "ImagePullBackOff", "ErrImagePull", "CreateContainerConfigError", "CreateContainerError", "InvalidImageName":
		return true
	}
	return false
}

func findSchedulingMessage(pod *corev1.Pod, events []corev1.Event) string {
	for _, c := range pod.Status.Conditions {
		if c.Type == corev1.PodScheduled && c.Status == corev1.ConditionFalse && c.Message != "" {
			return c.Message
		}
	}
	for i := len(events) - 1; i >= 0; i-- {
		if events[i].Reason == "FailedScheduling" && events[i].Message != "" {
			return events[i].Message
		}
	}
	return ""
}

func hasLivenessKillEvent(events []corev1.Event, target *corev1.ContainerStatus) bool {
	for _, ev := range events {
		msg := strings.ToLower(ev.Message)
		if (ev.Reason == "Killing" && strings.Contains(msg, "liveness")) ||
			(ev.Reason == "Unhealthy" && strings.Contains(msg, "liveness probe failed")) {
			if target == nil || strings.Contains(msg, strings.ToLower(target.Name)) || ev.Reason == "Unhealthy" {
				return true
			}
		}
	}
	return false
}

func hasUnhealthyProbeEvent(events []corev1.Event) bool {
	for _, ev := range events {
		if ev.Reason == "Unhealthy" {
			return true
		}
	}
	return false
}

func containerMemoryLimit(pod *corev1.Pod, target *corev1.ContainerStatus) string {
	if target == nil {
		return ""
	}
	c := findContainerSpec(pod.Spec, target.Name)
	if c == nil {
		return ""
	}
	if lim := c.Resources.Limits.Memory(); lim != nil && !lim.IsZero() {
		return lim.String()
	}
	return ""
}

func containsString(slice []string, item string) bool {
	for _, s := range slice {
		if s == item {
			return true
		}
	}
	return false
}

func hasOwnerKind(pod *corev1.Pod, kind string) bool {
	for _, ref := range pod.OwnerReferences {
		if ref.Kind == kind {
			return true
		}
	}
	return false
}
