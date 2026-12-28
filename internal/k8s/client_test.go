package k8s

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/jpenagg/wreckage/internal/model"
)

func TestLiveProviderCorrelatesDeploymentRevisionDiff(t *testing.T) {
	now := time.Now()
	isCtrl := true

	oldRS := &appsv1.ReplicaSet{
		ObjectMeta: metav1.ObjectMeta{
			Name:        "billing-api-rev1",
			Namespace:   "prod",
			Annotations: map[string]string{"deployment.kubernetes.io/revision": "1"},
			OwnerReferences: []metav1.OwnerReference{
				{Kind: "Deployment", Name: "billing-api", Controller: &isCtrl},
			},
		},
		Spec: appsv1.ReplicaSetSpec{
			Template: corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name:  "billing",
							Image: "ghcr.io/acme/billing:v1.0.0",
							Resources: corev1.ResourceRequirements{
								Limits: corev1.ResourceList{
									corev1.ResourceMemory: resource.MustParse("512Mi"),
								},
							},
						},
					},
				},
			},
		},
	}

	newRS := &appsv1.ReplicaSet{
		ObjectMeta: metav1.ObjectMeta{
			Name:        "billing-api-rev2",
			Namespace:   "prod",
			Annotations: map[string]string{"deployment.kubernetes.io/revision": "2"},
			OwnerReferences: []metav1.OwnerReference{
				{Kind: "Deployment", Name: "billing-api", Controller: &isCtrl},
			},
		},
		Spec: appsv1.ReplicaSetSpec{
			Template: corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name:  "billing",
							Image: "ghcr.io/acme/billing:v1.0.1",
							Resources: corev1.ResourceRequirements{
								Limits: corev1.ResourceList{
									corev1.ResourceMemory: resource.MustParse("256Mi"),
								},
							},
						},
					},
				},
			},
		},
	}

	crashingPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:              "billing-api-rev2-abcde",
			Namespace:         "prod",
			CreationTimestamp: metav1.NewTime(now.Add(-5 * time.Minute)),
			OwnerReferences: []metav1.OwnerReference{
				{Kind: "ReplicaSet", Name: "billing-api-rev2", Controller: &isCtrl},
			},
		},
		Spec: corev1.PodSpec{
			NodeName:   "node-1",
			Containers: newRS.Spec.Template.Spec.Containers,
		},
		Status: corev1.PodStatus{
			Phase: corev1.PodRunning,
			ContainerStatuses: []corev1.ContainerStatus{
				{
					Name:         "billing",
					Image:        "ghcr.io/acme/billing:v1.0.1",
					RestartCount: 3,
					State: corev1.ContainerState{
						Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"},
					},
					LastTerminationState: corev1.ContainerState{
						Terminated: &corev1.ContainerStateTerminated{
							ExitCode:   137,
							Reason:     "OOMKilled",
							FinishedAt: metav1.NewTime(now.Add(-1 * time.Minute)),
						},
					},
				},
			},
		},
	}

	healthyPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:              "frontend-ok-1",
			Namespace:         "prod",
			CreationTimestamp: metav1.NewTime(now.Add(-1 * time.Hour)),
		},
		Status: corev1.PodStatus{
			Phase: corev1.PodRunning,
			ContainerStatuses: []corev1.ContainerStatus{
				{Name: "web", Ready: true, RestartCount: 0},
			},
		},
	}

	node := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{
			Name:   "node-1",
			Labels: map[string]string{"topology.kubernetes.io/zone": "us-east-1a"},
		},
		Status: corev1.NodeStatus{
			Conditions: []corev1.NodeCondition{
				{Type: corev1.NodeReady, Status: corev1.ConditionTrue},
			},
		},
	}

	ev := &corev1.Event{
		ObjectMeta: metav1.ObjectMeta{Name: "ev-1", Namespace: "prod"},
		InvolvedObject: corev1.ObjectReference{
			Kind:      "Pod",
			Name:      crashingPod.Name,
			Namespace: "prod",
		},
		Reason:        "OOMKilling",
		Message:       "Memory cgroup out of memory",
		Type:          corev1.EventTypeWarning,
		LastTimestamp: metav1.NewTime(now.Add(-1 * time.Minute)),
	}

	cs := fake.NewSimpleClientset(oldRS, newRS, crashingPod, healthyPod, node, ev)
	prov := &LiveProvider{
		clientset: cs,
		info:      model.ClusterInfo{Context: "test-ctx", Namespace: "prod"},
	}

	incidents, err := prov.ListIncidents(context.Background(), "prod")
	if err != nil {
		t.Fatalf("ListIncidents failed: %v", err)
	}
	if len(incidents) != 1 {
		t.Fatalf("expected exactly 1 unhealthy incident (ignoring healthy pod), got %d", len(incidents))
	}

	inc := incidents[0]
	if inc.WorkloadKind != "Deployment" || inc.WorkloadName != "billing-api" {
		t.Errorf("expected Deployment/billing-api, got %s/%s", inc.WorkloadKind, inc.WorkloadName)
	}
	if inc.Badge != model.BadgeOOMKilled {
		t.Errorf("expected OOMKilled badge, got %s", inc.Badge)
	}
	if inc.RevisionDiff == nil || len(inc.RevisionDiff.Changes) != 2 {
		t.Fatalf("expected 2 revision diff changes (image + memory limit), got %+v", inc.RevisionDiff)
	}
	if inc.NodeInfo == nil || !inc.NodeInfo.Ready || inc.NodeInfo.Zone != "us-east-1a" {
		t.Errorf("unexpected node info: %+v", inc.NodeInfo)
	}
	if len(inc.ProposedActions) == 0 || !strings.Contains(inc.ProposedActions[0].Command, "--context test-ctx") {
		t.Errorf("expected proposed kubectl command pinned to --context test-ctx, got %+v", inc.ProposedActions)
	}
}

func TestLiveProviderCollapsesMultiReplicaCrashAndSkipsUnusedLists(t *testing.T) {
	now := time.Now()
	isCtrl := true
	var objs []runtime.Object

	// 20 crashing replicas of one Deployment + 100 healthy pods.
	for i := 0; i < 20; i++ {
		objs = append(objs, &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name:              fmt.Sprintf("api-rev2-%02d", i),
				Namespace:         "prod",
				CreationTimestamp: metav1.NewTime(now.Add(-5 * time.Minute)),
				OwnerReferences:   []metav1.OwnerReference{{Kind: "ReplicaSet", Name: "api-rev2", Controller: &isCtrl}},
			},
			Spec: corev1.PodSpec{
				NodeName:   "node-1",
				Containers: []corev1.Container{{Name: "api", Image: "ghcr.io/acme/api:v2"}},
			},
			Status: corev1.PodStatus{
				Phase: corev1.PodRunning,
				ContainerStatuses: []corev1.ContainerStatus{{
					Name:         "api",
					RestartCount: 2,
					State:        corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}},
					LastTerminationState: corev1.ContainerState{
						Terminated: &corev1.ContainerStateTerminated{ExitCode: 137, Reason: "OOMKilled", FinishedAt: metav1.NewTime(now.Add(-1 * time.Minute))},
					},
				}},
			},
		})
	}
	for i := 0; i < 100; i++ {
		objs = append(objs, &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name:              fmt.Sprintf("healthy-%03d", i),
				Namespace:         "prod",
				CreationTimestamp: metav1.NewTime(now.Add(-1 * time.Hour)),
			},
			Status: corev1.PodStatus{
				Phase:             corev1.PodRunning,
				ContainerStatuses: []corev1.ContainerStatus{{Name: "web", Ready: true}},
			},
		})
	}

	cs := fake.NewSimpleClientset(objs...)
	prov := &LiveProvider{clientset: cs, info: model.ClusterInfo{Context: "bench"}}

	incidents, err := prov.ListIncidents(context.Background(), "prod")
	if err != nil {
		t.Fatalf("ListIncidents failed: %v", err)
	}
	if len(incidents) != 1 {
		t.Fatalf("expected 20 crashing replicas collapsed into 1 incident, got %d", len(incidents))
	}
	if incidents[0].AffectedPods != 20 || incidents[0].Restarts != 40 {
		t.Fatalf("expected AffectedPods=20 Restarts=40, got AffectedPods=%d Restarts=%d", incidents[0].AffectedPods, incidents[0].Restarts)
	}

	// Verify ControllerRevisions was never listed since no StatefulSet/DaemonSet pod failed.
	for _, act := range cs.Actions() {
		if act.GetResource().Resource == "controllerrevisions" {
			t.Fatalf("unexpected ControllerRevisions list when no StatefulSet/DaemonSet was unhealthy")
		}
	}
}

func TestLiveProviderTracksInitContainerRestarts(t *testing.T) {
	now := time.Now()
	initCrashPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:              "db-migrate-1",
			Namespace:         "prod",
			CreationTimestamp: metav1.NewTime(now.Add(-5 * time.Minute)),
		},
		Spec: corev1.PodSpec{
			InitContainers: []corev1.Container{{Name: "migrate", Image: "ghcr.io/acme/migrate:v1"}},
			Containers:     []corev1.Container{{Name: "app", Image: "ghcr.io/acme/app:v1"}},
		},
		Status: corev1.PodStatus{
			Phase: corev1.PodPending,
			InitContainerStatuses: []corev1.ContainerStatus{{
				Name:         "migrate",
				RestartCount: 4,
				State:        corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}},
				LastTerminationState: corev1.ContainerState{
					Terminated: &corev1.ContainerStateTerminated{ExitCode: 1, Reason: "Error", FinishedAt: metav1.NewTime(now.Add(-30 * time.Second))},
				},
			}},
		},
	}

	cs := fake.NewSimpleClientset(initCrashPod)
	prov := &LiveProvider{clientset: cs}
	incidents, err := prov.ListIncidents(context.Background(), "prod")
	if err != nil {
		t.Fatalf("ListIncidents failed: %v", err)
	}
	if len(incidents) != 1 {
		t.Fatalf("expected 1 init-container crash incident, got %d", len(incidents))
	}
	if incidents[0].ContainerName != "migrate" || incidents[0].Restarts != 4 || incidents[0].LastRestartAt.IsZero() {
		t.Fatalf("expected migrate init container with 4 restarts and non-zero LastRestartAt, got %+v", incidents[0])
	}
}

func TestControllerOwnerRefPrefersControllerTrue(t *testing.T) {
	isFalse := false
	isTrue := true
	refs := []metav1.OwnerReference{
		{Kind: "CustomParent", Name: "non-controller", Controller: &isFalse},
		{Kind: "ReplicaSet", Name: "api-rev2", Controller: &isTrue},
	}
	got := controllerOwnerRef(refs)
	if got == nil || got.Kind != "ReplicaSet" || got.Name != "api-rev2" {
		t.Fatalf("expected controller ReplicaSet owner, got %+v", got)
	}
}

func BenchmarkListIncidentsLargeCluster(b *testing.B) {
	now := time.Now()
	isCtrl := true
	var objs []runtime.Object
	for i := 0; i < 470; i++ {
		objs = append(objs, &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name:              fmt.Sprintf("ok-%03d", i),
				Namespace:         fmt.Sprintf("ns-%d", i%10),
				CreationTimestamp: metav1.NewTime(now.Add(-2 * time.Hour)),
			},
			Status: corev1.PodStatus{
				Phase:             corev1.PodRunning,
				ContainerStatuses: []corev1.ContainerStatus{{Name: "app", Ready: true}},
			},
		})
	}
	for i := 0; i < 30; i++ {
		objs = append(objs, &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name:              fmt.Sprintf("crash-%02d", i),
				Namespace:         "prod",
				CreationTimestamp: metav1.NewTime(now.Add(-5 * time.Minute)),
				OwnerReferences:   []metav1.OwnerReference{{Kind: "ReplicaSet", Name: "checkout-rev2", Controller: &isCtrl}},
			},
			Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "api"}}},
			Status: corev1.PodStatus{
				Phase: corev1.PodRunning,
				ContainerStatuses: []corev1.ContainerStatus{{
					Name:         "api",
					RestartCount: 3,
					State:        corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}},
				}},
			},
		})
	}
	cs := fake.NewSimpleClientset(objs...)
	prov := &LiveProvider{clientset: cs}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := prov.ListIncidents(context.Background(), ""); err != nil {
			b.Fatal(err)
		}
	}
}
