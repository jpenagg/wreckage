package source

import (
	"context"

	"github.com/jpenagg/wreckage/internal/k8s"
	"github.com/jpenagg/wreckage/internal/model"
)

// KubernetesSource adapts internal/k8s.LiveProvider into the plug-and-play Source interface.
type KubernetesSource struct {
	name     string
	provider *k8s.LiveProvider
}

func NewKubernetesSource(name string, opts k8s.ClientOptions) (*KubernetesSource, error) {
	if name == "" {
		name = "kubernetes"
	}
	prov, err := k8s.NewLiveProvider(opts)
	if err != nil {
		return nil, err
	}
	return &KubernetesSource{name: name, provider: prov}, nil
}

func (k *KubernetesSource) Name() string { return k.name }
func (k *KubernetesSource) Type() string { return "kubernetes" }
func (k *KubernetesSource) Capabilities() []string {
	return []string{"incidents", "diff", "logs", "timeline", "node"}
}

func (k *KubernetesSource) ContextInfo() model.ClusterInfo {
	return k.provider.ContextInfo()
}

func (k *KubernetesSource) Fetch(ctx context.Context, namespace string) (FetchResult, error) {
	incidents, err := k.provider.ListIncidents(ctx, namespace)
	if err != nil {
		return FetchResult{}, err
	}
	return FetchResult{Incidents: incidents}, nil
}

func (k *KubernetesSource) Enrich(_ context.Context, _ *model.Incident) error {
	return nil
}

func (k *KubernetesSource) ListNamespaces(ctx context.Context) ([]string, error) {
	return k.provider.ListNamespaces(ctx)
}

func (k *KubernetesSource) FetchLogs(ctx context.Context, namespace, pod, container string, previous bool, tailLines int64) (model.LogBundle, error) {
	return k.provider.FetchLogs(ctx, namespace, pod, container, previous, tailLines)
}
