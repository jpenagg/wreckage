package analyze

import (
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"

	"github.com/jpenagg/wreckage/internal/model"
)

func TestDiffPodSpecsAndSecretMasking(t *testing.T) {
	prev := corev1.PodSpec{
		Containers: []corev1.Container{
			{
				Name:  "api",
				Image: "ghcr.io/acme/checkout:v2.14.0",
				Resources: corev1.ResourceRequirements{
					Limits: corev1.ResourceList{
						corev1.ResourceMemory: resource.MustParse("512Mi"),
					},
				},
				Env: []corev1.EnvVar{
					{Name: "CACHE_TTL", Value: "60s"},
					{Name: "STRIPE_API_KEY", Value: "sk_live_old_secret"},
				},
			},
		},
	}

	curr := corev1.PodSpec{
		Containers: []corev1.Container{
			{
				Name:  "api",
				Image: "ghcr.io/acme/checkout:v2.14.1",
				Resources: corev1.ResourceRequirements{
					Limits: corev1.ResourceList{
						corev1.ResourceMemory: resource.MustParse("256Mi"),
					},
				},
				Env: []corev1.EnvVar{
					{Name: "CACHE_TTL", Value: "600s"},
					{Name: "STRIPE_API_KEY", Value: "sk_live_new_secret"},
				},
			},
		},
	}

	diff := DiffPodSpecs("Deployment", "checkout-api", "api", prev, curr, "rev 13", "rev 14", "rs-13", "rs-14")
	if len(diff.Changes) != 4 {
		t.Fatalf("expected 4 diff changes, got %d: %+v", len(diff.Changes), diff.Changes)
	}

	var foundMem, foundMasked bool
	for _, ch := range diff.Changes {
		if ch.Field == "resources.limits.memory" {
			foundMem = true
			if ch.Before != "512Mi" || ch.After != "256Mi" || ch.Note != "decreased" {
				t.Errorf("unexpected memory diff: %+v", ch)
			}
		}
		if ch.Field == "env.STRIPE_API_KEY" {
			foundMasked = true
			if strings.Contains(ch.Before, "sk_live") || strings.Contains(ch.After, "sk_live") {
				t.Errorf("secret env value leaked in diff: %+v", ch)
			}
			if ch.Note != "secret value masked" {
				t.Errorf("expected secret masked note, got %q", ch.Note)
			}
		}
	}
	if !foundMem || !foundMasked {
		t.Fatalf("missing expected changes: foundMem=%v foundMasked=%v", foundMem, foundMasked)
	}

	culprit := AnnotateSuspectChanges(diff, model.BadgeOOMKilled)
	if !strings.Contains(culprit, "Memory limit lowered") {
		t.Errorf("expected memory limit culprit, got %q", culprit)
	}
}

func TestDiagnoseLivenessProbeKillVsOOMKill(t *testing.T) {
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "auth-gateway-1", Namespace: "platform"},
		Spec: corev1.PodSpec{
			Containers: []corev1.Container{
				{
					Name:  "gateway",
					Image: "ghcr.io/acme/auth:v1.2.0",
					LivenessProbe: &corev1.Probe{
						ProbeHandler: corev1.ProbeHandler{
							HTTPGet: &corev1.HTTPGetAction{Path: "/healthz", Port: intstr.FromInt(8080)},
						},
						TimeoutSeconds: 1,
					},
				},
			},
		},
		Status: corev1.PodStatus{
			Phase: corev1.PodRunning,
			ContainerStatuses: []corev1.ContainerStatus{
				{
					Name:         "gateway",
					RestartCount: 4,
					LastTerminationState: corev1.ContainerState{
						Terminated: &corev1.ContainerStateTerminated{
							ExitCode: 137,
							Reason:   "Error",
						},
					},
				},
			},
		},
	}

	events := []corev1.Event{
		{
			Reason:  "Unhealthy",
			Message: "Liveness probe failed: Get \"http://10.0.1.9:8080/healthz\": context deadline exceeded",
			Type:    corev1.EventTypeWarning,
		},
		{
			Reason:  "Killing",
			Message: "Container gateway failed liveness probe, will be restarted",
			Type:    corev1.EventTypeNormal,
		},
	}

	target, _ := SelectTargetContainer(pod)
	sev, badge, diag := DiagnosePod(pod, target, events, nil, nil)
	if sev != model.SeverityCritical {
		t.Fatalf("expected critical severity, got %v", sev)
	}
	if badge != model.BadgeProbeKill {
		t.Fatalf("expected ProbeKill badge for liveness 137, got %v", badge)
	}
	if !strings.Contains(diag.Headline, "NOT OOM") {
		t.Errorf("expected headline to distinguish from OOM, got %q", diag.Headline)
	}
}

func TestDiagnoseOOMKill(t *testing.T) {
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "checkout-api-1", Namespace: "checkout"},
		Spec: corev1.PodSpec{
			Containers: []corev1.Container{
				{
					Name: "api",
					Resources: corev1.ResourceRequirements{
						Limits: corev1.ResourceList{
							corev1.ResourceMemory: resource.MustParse("256Mi"),
						},
					},
				},
			},
		},
		Status: corev1.PodStatus{
			Phase: corev1.PodRunning,
			ContainerStatuses: []corev1.ContainerStatus{
				{
					Name:         "api",
					RestartCount: 5,
					State: corev1.ContainerState{
						Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"},
					},
					LastTerminationState: corev1.ContainerState{
						Terminated: &corev1.ContainerStateTerminated{
							ExitCode: 137,
							Reason:   "OOMKilled",
						},
					},
				},
			},
		},
	}

	target, _ := SelectTargetContainer(pod)
	_, badge, diag := DiagnosePod(pod, target, nil, nil, nil)
	if badge != model.BadgeOOMKilled {
		t.Fatalf("expected OOMKilled badge, got %v", badge)
	}
	if !strings.Contains(diag.Headline, "256Mi") {
		t.Errorf("expected memory limit in headline, got %q", diag.Headline)
	}
}

func TestIsUnhealthyIgnoresHealthyPods(t *testing.T) {
	now := time.Now()
	healthy := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:              "web-ok",
			CreationTimestamp: metav1.NewTime(now.Add(-1 * time.Hour)),
		},
		Status: corev1.PodStatus{
			Phase: corev1.PodRunning,
			ContainerStatuses: []corev1.ContainerStatus{
				{Name: "web", Ready: true, RestartCount: 0},
			},
		},
	}
	if IsUnhealthy(healthy, now) {
		t.Fatalf("expected healthy pod not to be flagged")
	}

	recentlyRestarted := healthy.DeepCopy()
	recentlyRestarted.Status.ContainerStatuses[0].RestartCount = 1
	recentlyRestarted.Status.ContainerStatuses[0].LastTerminationState.Terminated = &corev1.ContainerStateTerminated{
		ExitCode:   137,
		FinishedAt: metav1.NewTime(now.Add(-10 * time.Minute)),
	}
	if !IsUnhealthy(recentlyRestarted, now) {
		t.Fatalf("expected recently restarted pod to be flagged")
	}
}

func TestParseLogsClassification(t *testing.T) {
	raw := "2026-12-11T10:15:01.123Z INFO starting server\n2026-12-11T10:15:02.456Z WARN slow query took 900ms\n2026-12-11T10:15:03.789Z panic: runtime error: invalid memory address\n"
	lines := ParseLogs(raw)
	if len(lines) != 3 {
		t.Fatalf("expected 3 log lines, got %d", len(lines))
	}
	if lines[0].Level != "info" || lines[0].Timestamp != "10:15:01.123" {
		t.Errorf("unexpected line 0: %+v", lines[0])
	}
	if lines[1].Level != "warn" {
		t.Errorf("expected warn level on line 1, got %q", lines[1].Level)
	}
	if lines[2].Level != "error" {
		t.Errorf("expected error level on line 2, got %q", lines[2].Level)
	}
}

func TestDiffPodSpecsNewContainerAndEquivalentQuantities(t *testing.T) {
	prev := corev1.PodSpec{
		Containers: []corev1.Container{
			{
				Name:  "app",
				Image: "ghcr.io/acme/app:v1",
				Resources: corev1.ResourceRequirements{
					Limits: corev1.ResourceList{
						corev1.ResourceMemory: resource.MustParse("1024Mi"),
						corev1.ResourceCPU:    resource.MustParse("500m"),
					},
				},
			},
		},
	}
	curr := corev1.PodSpec{
		Containers: []corev1.Container{
			{
				Name:  "app",
				Image: "ghcr.io/acme/app:v1",
				Resources: corev1.ResourceRequirements{
					Limits: corev1.ResourceList{
						corev1.ResourceMemory: resource.MustParse("1Gi"),
						corev1.ResourceCPU:    resource.MustParse("0.5"),
					},
				},
			},
			{
				Name:  "sidecar",
				Image: "ghcr.io/acme/proxy:v2",
			},
		},
	}

	// Equal numeric quantities (1024Mi == 1Gi, 500m == 0.5) must produce 0 changes.
	eqDiff := DiffPodSpecs("Deployment", "app", "app", prev, curr, "rev 1", "rev 2", "rs-1", "rs-2")
	if len(eqDiff.Changes) != 0 {
		t.Fatalf("expected 0 changes for equivalent resource quantities, got %+v", eqDiff.Changes)
	}

	// Newly added container must not be diffed against Containers[0] ("app").
	newDiff := DiffPodSpecs("Deployment", "app", "sidecar", prev, curr, "rev 1", "rev 2", "rs-1", "rs-2")
	if len(newDiff.Changes) != 1 || newDiff.Changes[0].Field != "container.sidecar" || newDiff.Changes[0].Before != "<not present>" {
		t.Fatalf("expected single container-added change for sidecar, got %+v", newDiff.Changes)
	}

	// Rollout restart & config checksum annotations should be surfaced in diff.
	DiffTemplateAnnotations(eqDiff,
		map[string]string{"checksum/config": "aaa111"},
		map[string]string{"checksum/config": "bbb222", "kubectl.kubernetes.io/restartedAt": "2026-12-20T15:00:00Z"},
	)
	if len(eqDiff.Changes) != 2 {
		t.Fatalf("expected 2 template annotation changes, got %+v", eqDiff.Changes)
	}
}

func TestDiagnoseUnboundPVCAndFailedJob(t *testing.T) {
	pvcPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "db-0", Namespace: "data"},
		Status: corev1.PodStatus{
			Phase: corev1.PodPending,
			Conditions: []corev1.PodCondition{{
				Type:    corev1.PodScheduled,
				Status:  corev1.ConditionFalse,
				Reason:  corev1.PodReasonUnschedulable,
				Message: `0/3 nodes are available: pod has unbound immediate PersistentVolumeClaims.`,
			}},
		},
	}
	_, badge, diag := DiagnosePod(pvcPod, nil, nil, nil, nil)
	if badge != model.BadgePending || !strings.Contains(diag.LikelyCulprit, "PersistentVolumeClaim") {
		t.Fatalf("expected Pending PVC diagnosis, got badge=%s culprit=%q", badge, diag.LikelyCulprit)
	}

	jobPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:            "nightly-etl-xyz",
			Namespace:       "batch",
			OwnerReferences: []metav1.OwnerReference{{Kind: "Job", Name: "nightly-etl"}},
		},
		Status: corev1.PodStatus{
			Phase: corev1.PodFailed,
			ContainerStatuses: []corev1.ContainerStatus{{
				Name: "etl",
				State: corev1.ContainerState{
					Terminated: &corev1.ContainerStateTerminated{ExitCode: 1, Reason: "Error"},
				},
			}},
		},
	}
	target, _ := SelectTargetContainer(jobPod)
	_, jobBadge, jobDiag := DiagnosePod(jobPod, target, nil, nil, nil)
	if jobBadge != model.BadgeTerminated || !strings.Contains(jobDiag.Headline, "Job pod failed") {
		t.Fatalf("expected Job failure headline, got badge=%s headline=%q", jobBadge, jobDiag.Headline)
	}
}
