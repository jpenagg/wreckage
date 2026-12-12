package k8s

import (
	"context"
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"

	"github.com/jpenagg/wreckage/internal/analyze"
	"github.com/jpenagg/wreckage/internal/model"
)

// DemoProvider supplies realistic Kubernetes failure scenarios built through the exact same
// analyze.DiffPodSpecs / analyze.DiagnosePod / analyze.BuildTimeline pipeline as live clusters.
type DemoProvider struct {
	namespace string
}

// NewDemoProvider creates an offline provider for exploring and developing wreckage without a cluster.
func NewDemoProvider(namespace string) *DemoProvider {
	return &DemoProvider{namespace: namespace}
}

func (d *DemoProvider) ContextInfo() model.ClusterInfo {
	return model.ClusterInfo{
		Context:   "prod-us-east-1 (demo)",
		Cluster:   "eks-prod-core",
		Namespace: d.namespace,
		Demo:      true,
	}
}

func (d *DemoProvider) ListNamespaces(_ context.Context) ([]string, error) {
	return []string{"checkout", "data", "payments", "platform"}, nil
}

func (d *DemoProvider) ListIncidents(_ context.Context, namespace string) ([]model.Incident, error) {
	now := time.Now()
	all := []model.Incident{
		demoOOMIncident(now),
		demoProbeKillIncident(now),
		demoCrashLoopIncident(now),
		demoImagePullIncident(now),
		demoPendingIncident(now),
	}

	if namespace == "" {
		sortIncidents(all)
		return all, nil
	}

	var filtered []model.Incident
	for _, inc := range all {
		if inc.Namespace == namespace {
			filtered = append(filtered, inc)
		}
	}
	sortIncidents(filtered)
	return filtered, nil
}

func (d *DemoProvider) FetchLogs(_ context.Context, namespace, pod, container string, previous bool, _ int64) (model.LogBundle, error) {
	source := "current"
	if previous {
		source = "previous"
	}

	raw := demoLogsForPod(pod, previous)
	if raw == "" {
		return model.LogBundle{
			Source:    source,
			Container: container,
			Error:     fmt.Sprintf("no %s logs available for %s/%s (%s)", source, namespace, pod, container),
		}, nil
	}

	return model.LogBundle{
		Source:    source,
		Container: container,
		Lines:     analyze.ParseLogs(raw),
	}, nil
}

func demoOOMIncident(now time.Time) model.Incident {
	prevSpec := corev1.PodSpec{
		Containers: []corev1.Container{
			{
				Name:  "api",
				Image: "ghcr.io/acme/checkout-api:v2.14.0",
				Resources: corev1.ResourceRequirements{
					Requests: corev1.ResourceList{
						corev1.ResourceCPU:    resource.MustParse("250m"),
						corev1.ResourceMemory: resource.MustParse("256Mi"),
					},
					Limits: corev1.ResourceList{
						corev1.ResourceCPU:    resource.MustParse("1"),
						corev1.ResourceMemory: resource.MustParse("512Mi"),
					},
				},
				Env: []corev1.EnvVar{
					{Name: "CACHE_TTL", Value: "60s"},
					{Name: "MAX_CART_ITEMS", Value: "100"},
					{Name: "STRIPE_API_KEY", Value: "sk_live_old_value"},
				},
			},
		},
	}

	currSpec := corev1.PodSpec{
		NodeName: "ip-10-0-4-12.ec2.internal",
		Containers: []corev1.Container{
			{
				Name:  "api",
				Image: "ghcr.io/acme/checkout-api:v2.14.1",
				Resources: corev1.ResourceRequirements{
					Requests: corev1.ResourceList{
						corev1.ResourceCPU:    resource.MustParse("250m"),
						corev1.ResourceMemory: resource.MustParse("192Mi"),
					},
					Limits: corev1.ResourceList{
						corev1.ResourceCPU:    resource.MustParse("1"),
						corev1.ResourceMemory: resource.MustParse("256Mi"),
					},
				},
				Env: []corev1.EnvVar{
					{Name: "CACHE_TTL", Value: "600s"},
					{Name: "MAX_CART_ITEMS", Value: "100"},
					{Name: "STRIPE_API_KEY", Value: "sk_live_rotated_value"},
				},
			},
		},
	}

	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:              "checkout-api-7f9b8c-x2k9p",
			Namespace:         "checkout",
			CreationTimestamp: metav1.NewTime(now.Add(-14 * time.Minute)),
		},
		Spec: currSpec,
		Status: corev1.PodStatus{
			Phase: corev1.PodRunning,
			ContainerStatuses: []corev1.ContainerStatus{
				{
					Name:         "api",
					Image:        currSpec.Containers[0].Image,
					Ready:        false,
					RestartCount: 5,
					State: corev1.ContainerState{
						Waiting: &corev1.ContainerStateWaiting{
							Reason:  "CrashLoopBackOff",
							Message: "back-off 2m40s restarting failed container=api",
						},
					},
					LastTerminationState: corev1.ContainerState{
						Terminated: &corev1.ContainerStateTerminated{
							ExitCode:   137,
							Reason:     "OOMKilled",
							FinishedAt: metav1.NewTime(now.Add(-2 * time.Minute)),
						},
					},
				},
			},
		},
	}

	events := []corev1.Event{
		{
			Reason:        "Scheduled",
			Message:       "Successfully assigned checkout/checkout-api-7f9b8c-x2k9p to ip-10-0-4-12.ec2.internal",
			Type:          corev1.EventTypeNormal,
			LastTimestamp: metav1.NewTime(now.Add(-14 * time.Minute)),
			Count:         1,
		},
		{
			Reason:        "Pulled",
			Message:       "Container image \"ghcr.io/acme/checkout-api:v2.14.1\" already present on machine",
			Type:          corev1.EventTypeNormal,
			LastTimestamp: metav1.NewTime(now.Add(-13 * time.Minute)),
			Count:         5,
		},
		{
			Reason:        "OOMKilling",
			Message:       "Memory cgroup out of memory: Killed process 4812 (checkout-api) total-vm:512840kB, anon-rss:259120kB",
			Type:          corev1.EventTypeWarning,
			LastTimestamp: metav1.NewTime(now.Add(-2 * time.Minute)),
			Count:         5,
		},
		{
			Reason:        "BackOff",
			Message:       "Back-off restarting failed container api in pod checkout-api-7f9b8c-x2k9p_checkout",
			Type:          corev1.EventTypeWarning,
			LastTimestamp: metav1.NewTime(now.Add(-90 * time.Second)),
			Count:         18,
		},
	}

	node := &model.NodeInfo{
		Name:           "ip-10-0-4-12.ec2.internal",
		Ready:          true,
		KubeletVersion: "v1.32.4-eks",
		InstanceType:   "m6i.2xlarge",
		Zone:           "us-east-1a",
		AllocatableCPU: "7910m",
		AllocatableMem: "30Gi",
		Conditions: []model.NodeCondition{
			{Type: "Ready", Status: "True", Reason: "KubeletReady"},
			{Type: "MemoryPressure", Status: "False", Reason: "KubeletHasSufficientMemory"},
			{Type: "DiskPressure", Status: "False", Reason: "KubeletHasNoDiskPressure"},
			{Type: "PIDPressure", Status: "False", Reason: "KubeletHasSufficientPID"},
		},
	}

	diff := analyze.DiffPodSpecs(
		"Deployment", "checkout-api", "api",
		prevSpec, currSpec,
		"rev 13 (healthy)", "rev 14 (failing)",
		"checkout-api-6a1d2f", "checkout-api-7f9b8c",
	)
	target, _ := analyze.SelectTargetContainer(pod)
	sev, badge, diag := analyze.DiagnosePod(pod, target, events, node, diff)

	return model.Incident{
		ID:            pod.Namespace + "/" + pod.Name,
		Namespace:     pod.Namespace,
		PodName:       pod.Name,
		ContainerName: "api",
		WorkloadKind:  "Deployment",
		WorkloadName:  "checkout-api",
		Severity:      sev,
		Badge:         badge,
		Phase:         string(pod.Status.Phase),
		Restarts:      5,
		LastRestartAt: now.Add(-2 * time.Minute),
		PodCreatedAt:  pod.CreationTimestamp.Time,
		NodeName:      node.Name,
		NodeInfo:      node,
		Containers:    summarizeContainers(pod),
		Diagnosis:     diag,
		RevisionDiff:  diff,
		Timeline:      analyze.BuildTimeline(pod, events, node),
		Logs: model.LogBundle{
			Source:    "previous",
			Container: "api",
			Lines:     analyze.ParseLogs(demoLogsForPod(pod.Name, true)),
		},
	}
}

func demoProbeKillIncident(now time.Time) model.Incident {
	prevSpec := corev1.PodSpec{
		Containers: []corev1.Container{
			{
				Name:  "gateway",
				Image: "ghcr.io/acme/auth-gateway:v1.11.0",
				LivenessProbe: &corev1.Probe{
					ProbeHandler: corev1.ProbeHandler{
						HTTPGet: &corev1.HTTPGetAction{Path: "/healthz", Port: intstr.FromInt(8080)},
					},
					TimeoutSeconds:   5,
					PeriodSeconds:    10,
					FailureThreshold: 3,
				},
			},
		},
	}

	currSpec := corev1.PodSpec{
		NodeName: "ip-10-0-7-44.ec2.internal",
		Containers: []corev1.Container{
			{
				Name:  "gateway",
				Image: "ghcr.io/acme/auth-gateway:v1.11.0",
				LivenessProbe: &corev1.Probe{
					ProbeHandler: corev1.ProbeHandler{
						HTTPGet: &corev1.HTTPGetAction{Path: "/healthz", Port: intstr.FromInt(8080)},
					},
					TimeoutSeconds:   1,
					PeriodSeconds:    5,
					FailureThreshold: 2,
				},
			},
		},
	}

	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:              "auth-gateway-6b8d7-p4r1z",
			Namespace:         "platform",
			CreationTimestamp: metav1.NewTime(now.Add(-22 * time.Minute)),
		},
		Spec: currSpec,
		Status: corev1.PodStatus{
			Phase: corev1.PodRunning,
			ContainerStatuses: []corev1.ContainerStatus{
				{
					Name:         "gateway",
					Image:        currSpec.Containers[0].Image,
					Ready:        false,
					RestartCount: 4,
					State: corev1.ContainerState{
						Running: &corev1.ContainerStateRunning{StartedAt: metav1.NewTime(now.Add(-3 * time.Minute))},
					},
					LastTerminationState: corev1.ContainerState{
						Terminated: &corev1.ContainerStateTerminated{
							ExitCode:   137,
							Reason:     "Error",
							FinishedAt: metav1.NewTime(now.Add(-3*time.Minute - 12*time.Second)),
						},
					},
				},
			},
		},
	}

	events := []corev1.Event{
		{
			Reason:        "Unhealthy",
			Message:       "Liveness probe failed: Get \"http://10.0.7.91:8080/healthz\": context deadline exceeded (Client.Timeout exceeded while awaiting headers)",
			Type:          corev1.EventTypeWarning,
			LastTimestamp: metav1.NewTime(now.Add(-4 * time.Minute)),
			Count:         8,
		},
		{
			Reason:        "Killing",
			Message:       "Container gateway failed liveness probe, will be restarted",
			Type:          corev1.EventTypeNormal,
			LastTimestamp: metav1.NewTime(now.Add(-3*time.Minute - 42*time.Second)),
			Count:         4,
		},
	}

	node := &model.NodeInfo{
		Name:           "ip-10-0-7-44.ec2.internal",
		Ready:          true,
		KubeletVersion: "v1.32.4-eks",
		InstanceType:   "c6i.xlarge",
		Zone:           "us-east-1b",
		AllocatableCPU: "3920m",
		AllocatableMem: "7Gi",
		Conditions: []model.NodeCondition{
			{Type: "Ready", Status: "True", Reason: "KubeletReady"},
			{Type: "MemoryPressure", Status: "False", Reason: "KubeletHasSufficientMemory"},
			{Type: "DiskPressure", Status: "False", Reason: "KubeletHasNoDiskPressure"},
		},
	}

	diff := analyze.DiffPodSpecs(
		"Deployment", "auth-gateway", "gateway",
		prevSpec, currSpec,
		"rev 8 (healthy)", "rev 9 (failing)",
		"auth-gateway-5c7a1", "auth-gateway-6b8d7",
	)
	target, _ := analyze.SelectTargetContainer(pod)
	sev, badge, diag := analyze.DiagnosePod(pod, target, events, node, diff)

	return model.Incident{
		ID:            pod.Namespace + "/" + pod.Name,
		Namespace:     pod.Namespace,
		PodName:       pod.Name,
		ContainerName: "gateway",
		WorkloadKind:  "Deployment",
		WorkloadName:  "auth-gateway",
		Severity:      sev,
		Badge:         badge,
		Phase:         string(pod.Status.Phase),
		Restarts:      4,
		LastRestartAt: now.Add(-3*time.Minute - 12*time.Second),
		PodCreatedAt:  pod.CreationTimestamp.Time,
		NodeName:      node.Name,
		NodeInfo:      node,
		Containers:    summarizeContainers(pod),
		Diagnosis:     diag,
		RevisionDiff:  diff,
		Timeline:      analyze.BuildTimeline(pod, events, node),
		Logs: model.LogBundle{
			Source:    "previous",
			Container: "gateway",
			Lines:     analyze.ParseLogs(demoLogsForPod(pod.Name, true)),
		},
	}
}

func demoCrashLoopIncident(now time.Time) model.Incident {
	prevSpec := corev1.PodSpec{
		Containers: []corev1.Container{
			{
				Name:  "worker",
				Image: "ghcr.io/acme/ledger-worker:v4.8.1",
				Env: []corev1.EnvVar{
					{Name: "LEDGER_DB_URL", ValueFrom: &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: "ledger-db"}, Key: "url"}}},
					{Name: "WORKER_CONCURRENCY", Value: "8"},
				},
			},
		},
	}

	currSpec := corev1.PodSpec{
		NodeName: "ip-10-0-4-19.ec2.internal",
		Containers: []corev1.Container{
			{
				Name:  "worker",
				Image: "ghcr.io/acme/ledger-worker:v4.8.2",
				Env: []corev1.EnvVar{
					{Name: "LEDGER_DATABASE_DSN", ValueFrom: &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: "ledger-db"}, Key: "url"}}},
					{Name: "WORKER_CONCURRENCY", Value: "16"},
				},
			},
		},
	}

	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:              "ledger-worker-5d4c9-m8q2v",
			Namespace:         "payments",
			CreationTimestamp: metav1.NewTime(now.Add(-9 * time.Minute)),
		},
		Spec: currSpec,
		Status: corev1.PodStatus{
			Phase: corev1.PodRunning,
			ContainerStatuses: []corev1.ContainerStatus{
				{
					Name:         "worker",
					Image:        currSpec.Containers[0].Image,
					Ready:        false,
					RestartCount: 6,
					State: corev1.ContainerState{
						Waiting: &corev1.ContainerStateWaiting{
							Reason:  "CrashLoopBackOff",
							Message: "back-off 5m0s restarting failed container=worker",
						},
					},
					LastTerminationState: corev1.ContainerState{
						Terminated: &corev1.ContainerStateTerminated{
							ExitCode:   2,
							Reason:     "Error",
							FinishedAt: metav1.NewTime(now.Add(-4 * time.Minute)),
						},
					},
				},
			},
		},
	}

	events := []corev1.Event{
		{
			Reason:        "Started",
			Message:       "Started container worker",
			Type:          corev1.EventTypeNormal,
			LastTimestamp: metav1.NewTime(now.Add(-4*time.Minute - 5*time.Second)),
			Count:         6,
		},
		{
			Reason:        "BackOff",
			Message:       "Back-off restarting failed container worker in pod ledger-worker-5d4c9-m8q2v_payments",
			Type:          corev1.EventTypeWarning,
			LastTimestamp: metav1.NewTime(now.Add(-45 * time.Second)),
			Count:         24,
		},
	}

	node := &model.NodeInfo{
		Name:           "ip-10-0-4-19.ec2.internal",
		Ready:          true,
		KubeletVersion: "v1.32.4-eks",
		InstanceType:   "m6i.2xlarge",
		Zone:           "us-east-1c",
		AllocatableCPU: "7910m",
		AllocatableMem: "30Gi",
		Conditions: []model.NodeCondition{
			{Type: "Ready", Status: "True", Reason: "KubeletReady"},
		},
	}

	diff := analyze.DiffPodSpecs(
		"Deployment", "ledger-worker", "worker",
		prevSpec, currSpec,
		"rev 26 (healthy)", "rev 27 (failing)",
		"ledger-worker-4a2b1", "ledger-worker-5d4c9",
	)
	target, _ := analyze.SelectTargetContainer(pod)
	sev, badge, diag := analyze.DiagnosePod(pod, target, events, node, diff)

	return model.Incident{
		ID:            pod.Namespace + "/" + pod.Name,
		Namespace:     pod.Namespace,
		PodName:       pod.Name,
		ContainerName: "worker",
		WorkloadKind:  "Deployment",
		WorkloadName:  "ledger-worker",
		Severity:      sev,
		Badge:         badge,
		Phase:         string(pod.Status.Phase),
		Restarts:      6,
		LastRestartAt: now.Add(-4 * time.Minute),
		PodCreatedAt:  pod.CreationTimestamp.Time,
		NodeName:      node.Name,
		NodeInfo:      node,
		Containers:    summarizeContainers(pod),
		Diagnosis:     diag,
		RevisionDiff:  diff,
		Timeline:      analyze.BuildTimeline(pod, events, node),
		Logs: model.LogBundle{
			Source:    "previous",
			Container: "worker",
			Lines:     analyze.ParseLogs(demoLogsForPod(pod.Name, true)),
		},
	}
}

func demoImagePullIncident(now time.Time) model.Incident {
	prevSpec := corev1.PodSpec{
		Containers: []corev1.Container{
			{Name: "renderer", Image: "ghcr.io/acme/receipt-renderer:v1.9.3"},
		},
	}
	currSpec := corev1.PodSpec{
		NodeName: "ip-10-0-4-12.ec2.internal",
		Containers: []corev1.Container{
			{Name: "renderer", Image: "ghcr.io/acme/receipt-renderer:v1.9.4-rc1"},
		},
	}

	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:              "receipt-renderer-9f1e2-q7n3b",
			Namespace:         "checkout",
			CreationTimestamp: metav1.NewTime(now.Add(-7 * time.Minute)),
		},
		Spec: currSpec,
		Status: corev1.PodStatus{
			Phase: corev1.PodPending,
			ContainerStatuses: []corev1.ContainerStatus{
				{
					Name:  "renderer",
					Image: currSpec.Containers[0].Image,
					State: corev1.ContainerState{
						Waiting: &corev1.ContainerStateWaiting{
							Reason:  "ImagePullBackOff",
							Message: "rpc error: code = NotFound desc = failed to pull and unpack image \"ghcr.io/acme/receipt-renderer:v1.9.4-rc1\": manifest unknown",
						},
					},
				},
			},
		},
	}

	events := []corev1.Event{
		{
			Reason:        "Failed",
			Message:       "Failed to pull image \"ghcr.io/acme/receipt-renderer:v1.9.4-rc1\": manifest unknown",
			Type:          corev1.EventTypeWarning,
			LastTimestamp: metav1.NewTime(now.Add(-5 * time.Minute)),
			Count:         4,
		},
		{
			Reason:        "BackOff",
			Message:       "Back-off pulling image \"ghcr.io/acme/receipt-renderer:v1.9.4-rc1\"",
			Type:          corev1.EventTypeWarning,
			LastTimestamp: metav1.NewTime(now.Add(-2 * time.Minute)),
			Count:         9,
		},
	}

	diff := analyze.DiffPodSpecs(
		"Deployment", "receipt-renderer", "renderer",
		prevSpec, currSpec,
		"rev 5 (healthy)", "rev 6 (failing)",
		"receipt-renderer-8a4c1", "receipt-renderer-9f1e2",
	)
	target, _ := analyze.SelectTargetContainer(pod)
	sev, badge, diag := analyze.DiagnosePod(pod, target, events, nil, diff)

	return model.Incident{
		ID:            pod.Namespace + "/" + pod.Name,
		Namespace:     pod.Namespace,
		PodName:       pod.Name,
		ContainerName: "renderer",
		WorkloadKind:  "Deployment",
		WorkloadName:  "receipt-renderer",
		Severity:      sev,
		Badge:         badge,
		Phase:         string(pod.Status.Phase),
		PodCreatedAt:  pod.CreationTimestamp.Time,
		NodeName:      "ip-10-0-4-12.ec2.internal",
		Containers:    summarizeContainers(pod),
		Diagnosis:     diag,
		RevisionDiff:  diff,
		Timeline:      analyze.BuildTimeline(pod, events, nil),
		Logs: model.LogBundle{
			Source:    "current",
			Container: "renderer",
			Error:     "container has never started (waiting to pull image)",
		},
	}
}

func demoPendingIncident(now time.Time) model.Incident {
	prevSpec := corev1.PodSpec{
		Containers: []corev1.Container{
			{
				Name:  "ingestor",
				Image: "ghcr.io/acme/feature-ingestor:v3.2.0",
				Resources: corev1.ResourceRequirements{
					Requests: corev1.ResourceList{
						corev1.ResourceCPU:    resource.MustParse("2"),
						corev1.ResourceMemory: resource.MustParse("4Gi"),
					},
				},
			},
		},
	}
	currSpec := corev1.PodSpec{
		Containers: []corev1.Container{
			{
				Name:  "ingestor",
				Image: "ghcr.io/acme/feature-ingestor:v3.2.0",
				Resources: corev1.ResourceRequirements{
					Requests: corev1.ResourceList{
						corev1.ResourceCPU:    resource.MustParse("4"),
						corev1.ResourceMemory: resource.MustParse("24Gi"),
					},
				},
			},
		},
	}

	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:              "feature-ingestor-8c2a1-t9w4k",
			Namespace:         "data",
			CreationTimestamp: metav1.NewTime(now.Add(-18 * time.Minute)),
		},
		Spec: currSpec,
		Status: corev1.PodStatus{
			Phase: corev1.PodPending,
			Conditions: []corev1.PodCondition{
				{
					Type:    corev1.PodScheduled,
					Status:  corev1.ConditionFalse,
					Reason:  corev1.PodReasonUnschedulable,
					Message: "0/6 nodes are available: 3 Insufficient memory, 2 node(s) had untolerated taint {workload: gpu}, 1 node(s) had condition DiskPressure.",
				},
			},
		},
	}

	events := []corev1.Event{
		{
			Reason:        "FailedScheduling",
			Message:       pod.Status.Conditions[0].Message,
			Type:          corev1.EventTypeWarning,
			LastTimestamp: metav1.NewTime(now.Add(-1 * time.Minute)),
			Count:         11,
		},
	}

	diff := analyze.DiffPodSpecs(
		"StatefulSet", "feature-ingestor", "ingestor",
		prevSpec, currSpec,
		"rev 4 (healthy)", "rev 5 (failing)",
		"feature-ingestor-rev4", "feature-ingestor-rev5",
	)
	sev, badge, diag := analyze.DiagnosePod(pod, nil, events, nil, diff)

	return model.Incident{
		ID:            pod.Namespace + "/" + pod.Name,
		Namespace:     pod.Namespace,
		PodName:       pod.Name,
		ContainerName: "ingestor",
		WorkloadKind:  "StatefulSet",
		WorkloadName:  "feature-ingestor",
		Severity:      sev,
		Badge:         badge,
		Phase:         string(pod.Status.Phase),
		PodCreatedAt:  pod.CreationTimestamp.Time,
		Containers: []model.ContainerSummary{
			{
				Name:          "ingestor",
				Image:         currSpec.Containers[0].Image,
				State:         "Pending (Unschedulable)",
				CPURequest:    "4",
				CPULimit:      "-",
				MemoryRequest: "24Gi",
				MemoryLimit:   "-",
			},
		},
		Diagnosis:    diag,
		RevisionDiff: diff,
		Timeline:     analyze.BuildTimeline(pod, events, nil),
		Logs: model.LogBundle{
			Source:    "current",
			Container: "ingestor",
			Error:     "pod is not scheduled onto a node yet",
		},
	}
}

func demoLogsForPod(podName string, previous bool) string {
	switch podName {
	case "checkout-api-7f9b8c-x2k9p":
		if previous {
			return `2026-12-11T14:01:02.114Z level=info msg="checkout-api v2.14.1 listening on :8080" cache_ttl=600s
2026-12-11T14:01:18.402Z level=info msg="warming promo rules cache" entries=14200
2026-12-11T14:01:44.918Z level=warn msg="high memory watermark reached" heap_alloc_mb=188 limit_mb=256
2026-12-11T14:02:09.331Z level=warn msg="in-memory cart snapshot cache growing rapidly" items=48210 ttl=600s
2026-12-11T14:02:21.774Z level=warn msg="gc pause spike" pause_ms=142 heap_alloc_mb=239
2026-12-11T14:02:24.009Z level=error msg="allocating batch checkout export buffer" bytes=29360128`
		}
		return `2026-12-11T14:04:12.041Z level=info msg="checkout-api v2.14.1 starting up..." cache_ttl=600s
2026-12-11T14:04:13.889Z level=info msg="connected to postgres primary"`

	case "auth-gateway-6b8d7-p4r1z":
		if previous {
			return `2026-12-11T13:58:10.004Z level=info msg="auth-gateway v1.11.0 ready" port=8080
2026-12-11T14:00:12.512Z level=warn msg="jwks refresh took 1420ms (holding read lock)"
2026-12-11T14:00:14.101Z level=warn msg="GET /healthz slow response" duration_ms=1380
2026-12-11T14:00:19.002Z level=error msg="GET /healthz timeout: client closed connection"
2026-12-11T14:00:24.055Z level=warn msg="received SIGTERM, draining 184 active connections..."
2026-12-11T14:00:54.011Z level=error msg="graceful drain still in progress at 30s deadline (kubelet SIGKILL imminent)"`
		}
		return `2026-12-11T14:01:12.120Z level=info msg="auth-gateway v1.11.0 ready" port=8080
2026-12-11T14:03:01.402Z level=warn msg="GET /healthz slow response" duration_ms=910`

	case "ledger-worker-5d4c9-m8q2v":
		if previous {
			return `2026-12-11T13:59:41.001Z level=info msg="starting ledger-worker v4.8.2" concurrency=16
2026-12-11T13:59:41.004Z level=warn msg="LEDGER_DB_URL is empty; falling back to default empty pool"
2026-12-11T13:59:41.007Z level=error msg="failed to open database connection: missing DSN"
2026-12-11T13:59:41.008Z panic: runtime error: invalid memory address or nil pointer dereference
2026-12-11T13:59:41.008Z [signal SIGSEGV: segmentation violation code=0x1 addr=0x28 pc=0x9c41f2]
2026-12-11T13:59:41.008Z goroutine 1 [running]:
2026-12-11T13:59:41.008Z github.com/acme/ledger/internal/store.(*Pool).Ping(...)
2026-12-11T13:59:41.008Z     /src/internal/store/pool.go:42
2026-12-11T13:59:41.008Z main.main()
2026-12-11T13:59:41.008Z     /src/cmd/worker/main.go:67 +0x218`
		}
		return `2026-12-11T14:04:01.002Z level=info msg="starting ledger-worker v4.8.2" concurrency=16
2026-12-11T14:04:01.005Z level=error msg="failed to open database connection: missing DSN"`
	}
	return ""
}
