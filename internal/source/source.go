package source

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/jpenagg/wreckage/internal/config"
	"github.com/jpenagg/wreckage/internal/k8s"
	"github.com/jpenagg/wreckage/internal/model"
)

const (
	maxSourceResponseBytes = 8 * 1024 * 1024
	maxRemoteSnapshotBytes = 16 * 1024 * 1024
)

// FetchResult holds signals returned by a Source during a poll cycle.
type FetchResult struct {
	Incidents     []model.Incident
	Alerts        []model.Alert
	ErrorClusters []model.ErrorCluster
	Traces        []model.Trace
	Metrics       map[string][]model.MetricSnapshot // keyed by service name
}

// Source is the core plug-and-play observability/incident adapter interface.
type Source interface {
	Name() string
	Type() string
	Capabilities() []string
	Fetch(ctx context.Context, namespace string) (FetchResult, error)
	Enrich(ctx context.Context, inc *model.Incident) error
}

// LogFetcher is optionally implemented by sources capable of live container/service log retrieval.
type LogFetcher interface {
	FetchLogs(ctx context.Context, namespace, pod, container string, previous bool, tailLines int64) (model.LogBundle, error)
}

// NamespaceLister is optionally implemented by sources that know cluster namespaces.
type NamespaceLister interface {
	ListNamespaces(ctx context.Context) ([]string, error)
}

// Snapshot is the correlated result of polling all registered sources.
type Snapshot struct {
	Incidents []model.Incident
	Statuses  []model.SourceStatus
	FetchedAt time.Time
}

// Registry orchestrates plug-and-play sources and correlates signals by service/workload.
type Registry struct {
	sources  []Source
	statuses []model.SourceStatus // disabled or failed-at-init sources retained for UI visibility
	info     model.ClusterInfo
}

// NewRegistry creates a Registry from explicit sources.
func NewRegistry(info model.ClusterInfo, sources ...Source) *Registry {
	return &Registry{
		sources: sources,
		info:    info,
	}
}

// BuildFromConfig instantiates all configured sources (kubernetes, prometheus, loki, tempo, exec plugins).
func BuildFromConfig(cfg config.Config, k8sOpts k8s.ClientOptions) (*Registry, error) {
	reg := &Registry{
		info: model.ClusterInfo{
			Namespace: k8sOpts.Namespace,
		},
	}

	var k8sErr error
	for _, sc := range cfg.Sources {
		if !sc.IsEnabled() {
			reg.statuses = append(reg.statuses, model.SourceStatus{
				Name:    sc.Name,
				Type:    sc.Type,
				Enabled: false,
				Healthy: false,
				Message: "disabled in config",
			})
			continue
		}

		switch strings.ToLower(sc.Type) {
		case "kubernetes", "k8s":
			opts := k8sOpts
			if opts.Kubeconfig == "" && sc.Options["kubeconfig"] != "" {
				opts.Kubeconfig = sc.Options["kubeconfig"]
			}
			if opts.Context == "" && sc.Options["context"] != "" {
				opts.Context = sc.Options["context"]
			}
			ks, err := NewKubernetesSource(sc.Name, opts)
			if err != nil {
				k8sErr = err
				reg.statuses = append(reg.statuses, model.SourceStatus{
					Name:    sc.Name,
					Type:    "kubernetes",
					Enabled: true,
					Healthy: false,
					Message: err.Error(),
				})
				continue
			}
			reg.info = ks.ContextInfo()
			reg.sources = append(reg.sources, ks)

		case "prometheus", "alertmanager":
			reg.sources = append(reg.sources, NewPrometheusSource(sc))

		case "loki":
			reg.sources = append(reg.sources, NewLokiSource(sc))

		case "tempo", "jaeger":
			reg.sources = append(reg.sources, NewTempoSource(sc))

		case "exec", "plugin":
			reg.sources = append(reg.sources, NewExecPluginSource(sc))

		case "remote", "server":
			rs := NewRemoteSource(sc)
			if reg.info.Context == "" {
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				reg.info = rs.ContextInfo(ctx)
				cancel()
			}
			reg.sources = append(reg.sources, rs)

		default:
			reg.statuses = append(reg.statuses, model.SourceStatus{
				Name:    sc.Name,
				Type:    sc.Type,
				Enabled: true,
				Healthy: false,
				Message: fmt.Sprintf("unknown source type %q", sc.Type),
			})
		}
	}

	if len(reg.sources) == 0 {
		if k8sErr != nil {
			return reg, k8sErr
		}
		return reg, fmt.Errorf("no enabled sources available")
	}
	return reg, nil
}

func (r *Registry) ContextInfo() model.ClusterInfo {
	return r.info
}

func (r *Registry) ListNamespaces(ctx context.Context) ([]string, error) {
	seen := make(map[string]struct{})
	for _, s := range r.sources {
		if nl, ok := s.(NamespaceLister); ok {
			if list, err := nl.ListNamespaces(ctx); err == nil {
				for _, ns := range list {
					if ns != "" {
						seen[ns] = struct{}{}
					}
				}
			}
		}
	}
	out := make([]string, 0, len(seen))
	for ns := range seen {
		out = append(out, ns)
	}
	sort.Strings(out)
	return out, nil
}

func (r *Registry) FetchLogs(ctx context.Context, namespace, pod, container string, previous bool, tailLines int64) (model.LogBundle, error) {
	for _, s := range r.sources {
		if lf, ok := s.(LogFetcher); ok {
			bundle, err := lf.FetchLogs(ctx, namespace, pod, container, previous, tailLines)
			if err == nil || len(bundle.Lines) > 0 {
				return bundle, err
			}
		}
	}
	src := "current"
	if previous {
		src = "previous"
	}
	return model.LogBundle{
		Source:    src,
		Container: container,
		Error:     "no active log fetcher available for this incident",
	}, nil
}

// Collect polls every enabled source in parallel, correlates signals by service/namespace,
// enriches each incident across all sources, and returns a unified Snapshot.
func (r *Registry) Collect(ctx context.Context, namespace string) (Snapshot, error) {
	type fetchOutcome struct {
		src    Source
		result FetchResult
		err    error
	}

	outcomes := make([]fetchOutcome, len(r.sources))
	var wg sync.WaitGroup
	for i, s := range r.sources {
		wg.Add(1)
		go func(idx int, src Source) {
			defer wg.Done()
			res, err := src.Fetch(ctx, namespace)
			outcomes[idx] = fetchOutcome{src: src, result: res, err: err}
		}(i, s)
	}
	wg.Wait()

	statuses := append([]model.SourceStatus{}, r.statuses...)
	byKey := make(map[string]*model.Incident)
	var order []string

	ensureIncident := func(ns, service string, base model.Incident) *model.Incident {
		key := correlationKey(ns, service)
		if existing, ok := byKey[key]; ok {
			return existing
		}
		cp := base
		if cp.Service == "" {
			cp.Service = service
		}
		if cp.WorkloadName == "" {
			cp.WorkloadName = cp.Service
		}
		if cp.ID == "" {
			cp.ID = key
		}
		byKey[key] = &cp
		order = append(order, key)
		return byKey[key]
	}

	var healthyCount int
	var firstErr error
	for _, out := range outcomes {
		st := model.SourceStatus{
			Name:         out.src.Name(),
			Type:         out.src.Type(),
			Enabled:      true,
			Healthy:      out.err == nil,
			Capabilities: out.src.Capabilities(),
		}
		if out.err != nil {
			st.Message = out.err.Error()
			if firstErr == nil {
				firstErr = out.err
			}
			statuses = append(statuses, st)
			continue
		}
		healthyCount++
		st.ItemCount = len(out.result.Incidents) + len(out.result.Alerts) + len(out.result.Traces) + len(out.result.ErrorClusters)
		statuses = append(statuses, st)

		srcName := out.src.Name()

		// 1. Merge primary incidents.
		for _, inc := range out.result.Incidents {
			svc := inc.CanonicalService()
			key := correlationKey(inc.Namespace, svc)
			if existing, ok := byKey[key]; ok {
				mergeIncident(existing, inc, srcName)
			} else {
				inc.Service = svc
				if inc.PodName != "" && inc.AffectedPods == 0 {
					inc.AffectedPods = 1
				}
				addUniqueSource(&inc.Sources, srcName)
				cp := inc
				byKey[key] = &cp
				order = append(order, key)
			}
		}

		// 2. Attach alerts (creating an incident if service isn't already tracked).
		for _, al := range out.result.Alerts {
			svc := firstNonEmpty(al.Labels["service"], al.Labels["app"], al.Labels["deployment"], al.Labels["job"], al.Name)
			ns := firstNonEmpty(al.Labels["namespace"], namespace, "default")
			if namespace != "" && ns != namespace {
				continue
			}
			target := ensureIncident(ns, svc, model.Incident{
				ID:           ns + "/" + svc,
				Service:      svc,
				Namespace:    ns,
				WorkloadKind: "Service",
				WorkloadName: svc,
				Severity:     al.Severity,
				Badge:        model.BadgeAlert,
				PodCreatedAt: al.FiredAt,
				Diagnosis: model.Diagnosis{
					Headline: fmt.Sprintf("Alert firing: %s", al.Name),
					Reason:   al.Name,
					Summary:  al.Summary,
					NextSteps: []string{
						"Inspect [4] Alerts and [3] Traces to pinpoint the upstream trigger",
						"Use the embedded AI Agent prompt [a] to correlate alerts with recent changes",
					},
				},
			})
			appendUniqueAlert(&target.Alerts, al)
			addUniqueSource(&target.Sources, srcName)
			if al.Severity > target.Severity {
				target.Severity = al.Severity
			}
			if !al.FiredAt.IsZero() {
				appendUniqueTimeline(&target.Timeline, model.TimelineEvent{
					Timestamp: al.FiredAt,
					Kind:      "alert",
					Severity:  al.Severity,
					Reason:    al.Name,
					Message:   al.Summary,
					Source:    srcName,
					Count:     1,
				})
			}
		}

		// 3. Attach critical error clusters deterministically.
		for _, ec := range out.result.ErrorClusters {
			svc := firstNonEmpty(ec.Source, "unknown")
			if existing, ok := findByService(byKey, order, namespace, svc); ok {
				existing.ErrorClusters = append(existing.ErrorClusters, ec)
				addUniqueSource(&existing.Sources, srcName)
			}
		}

		// 4. Attach traces deterministically (or surface standalone errored traces as incidents!).
		for _, tr := range out.result.Traces {
			if existing, ok := findByService(byKey, order, namespace, tr.RootService); ok {
				existing.Traces = append(existing.Traces, tr)
				addUniqueSource(&existing.Sources, srcName)
			} else if tr.Status == "error" && tr.RootService != "" {
				ns := firstNonEmpty(namespace, "default")
				target := ensureIncident(ns, tr.RootService, model.Incident{
					ID:           ns + "/" + tr.RootService,
					Service:      tr.RootService,
					Namespace:    ns,
					WorkloadKind: "Service",
					WorkloadName: tr.RootService,
					Severity:     model.SeverityWarning,
					Badge:        model.BadgeLatency,
					PodCreatedAt: tr.Timestamp,
					Diagnosis: model.Diagnosis{
						Headline: fmt.Sprintf("Errored trace on %s (%.0fms)", tr.Operation, tr.DurationMs),
						Reason:   "TraceError",
						Summary:  firstNonEmpty(tr.Error, fmt.Sprintf("Trace %s reported error status on %s", tr.TraceID, tr.Operation)),
					},
				})
				target.Traces = append(target.Traces, tr)
				addUniqueSource(&target.Sources, srcName)
			}
		}

		// 5. Attach golden-signal metrics deterministically.
		for svc, metrics := range out.result.Metrics {
			if existing, ok := findByService(byKey, order, namespace, svc); ok {
				existing.Metrics = append(existing.Metrics, metrics...)
				addUniqueSource(&existing.Sources, srcName)
			}
		}
	}

	if healthyCount == 0 && firstErr != nil {
		return Snapshot{Statuses: statuses, FetchedAt: time.Now()}, firstErr
	}

	// Run source Enrich() hooks concurrently (bounded pool) and track enriched item counts.
	var mu sync.Mutex
	enrichedCounts := make(map[string]int)
	incidents := make([]model.Incident, len(order))
	sem := make(chan struct{}, 6)
	var enrichWG sync.WaitGroup

	for i, key := range order {
		enrichWG.Add(1)
		go func(idx int, inc *model.Incident) {
			defer enrichWG.Done()
			sem <- struct{}{}
			defer func() { <-sem }()

			for _, s := range r.sources {
				before := len(inc.Alerts) + len(inc.Traces) + len(inc.ErrorClusters) + len(inc.Metrics)
				if err := s.Enrich(ctx, inc); err == nil {
					after := len(inc.Alerts) + len(inc.Traces) + len(inc.ErrorClusters) + len(inc.Metrics)
					if after > before {
						mu.Lock()
						enrichedCounts[s.Name()] += after - before
						mu.Unlock()
					}
				}
			}
			sort.SliceStable(inc.Timeline, func(a, b int) bool {
				return inc.Timeline[a].Timestamp.Before(inc.Timeline[b].Timestamp)
			})
			incidents[idx] = *inc
		}(i, byKey[key])
	}
	enrichWG.Wait()

	for i := range statuses {
		statuses[i].ItemCount += enrichedCounts[statuses[i].Name]
	}

	sort.SliceStable(incidents, func(i, j int) bool {
		if incidents[i].Severity != incidents[j].Severity {
			return incidents[i].Severity > incidents[j].Severity
		}
		if len(incidents[i].Sources) != len(incidents[j].Sources) {
			return len(incidents[i].Sources) > len(incidents[j].Sources)
		}
		ti := activityTime(incidents[i])
		tj := activityTime(incidents[j])
		if !ti.Equal(tj) {
			return ti.After(tj)
		}
		return incidents[i].ID < incidents[j].ID
	})

	return Snapshot{
		Incidents: incidents,
		Statuses:  statuses,
		FetchedAt: time.Now(),
	}, nil
}

func correlationKey(ns, service string) string {
	ns = strings.ToLower(strings.TrimSpace(ns))
	service = strings.ToLower(strings.TrimSpace(service))
	if ns == "" {
		return service
	}
	return ns + "/" + service
}

// findByService looks up an existing incident deterministically, preferring an exact namespace match.
func findByService(byKey map[string]*model.Incident, order []string, namespace, service string) (*model.Incident, bool) {
	want := strings.ToLower(strings.TrimSpace(service))
	if want == "" {
		return nil, false
	}
	if namespace != "" {
		if exact, ok := byKey[correlationKey(namespace, want)]; ok {
			return exact, true
		}
	}
	for _, key := range order {
		inc := byKey[key]
		if strings.ToLower(inc.CanonicalService()) == want || strings.ToLower(inc.WorkloadName) == want {
			return inc, true
		}
	}
	return nil, false
}

func mergeIncident(dst *model.Incident, src model.Incident, sourceName string) {
	addUniqueSource(&dst.Sources, sourceName)
	for _, s := range src.Sources {
		addUniqueSource(&dst.Sources, s)
	}
	if src.Severity > dst.Severity {
		dst.Severity = src.Severity
	}
	if src.PodName != "" && src.PodName != dst.PodName {
		if dst.AffectedPods == 0 {
			dst.AffectedPods = 1
		}
		dst.AffectedPods++
		dst.Restarts += src.Restarts
	}
	if dst.PodName == "" && src.PodName != "" {
		dst.PodName = src.PodName
		dst.ContainerName = src.ContainerName
		dst.Phase = src.Phase
		dst.Restarts = src.Restarts
		dst.AffectedPods = maxInt(1, src.AffectedPods)
		dst.NodeName = src.NodeName
		dst.NodeInfo = src.NodeInfo
		dst.Containers = src.Containers
	}
	if dst.RevisionDiff == nil && src.RevisionDiff != nil {
		dst.RevisionDiff = src.RevisionDiff
	}
	if len(dst.Logs.Lines) == 0 && len(src.Logs.Lines) > 0 {
		dst.Logs = src.Logs
	}
	for _, al := range src.Alerts {
		appendUniqueAlert(&dst.Alerts, al)
	}
	dst.Metrics = append(dst.Metrics, src.Metrics...)
	dst.Traces = append(dst.Traces, src.Traces...)
	dst.ErrorClusters = append(dst.ErrorClusters, src.ErrorClusters...)
	for _, ev := range src.Timeline {
		appendUniqueTimeline(&dst.Timeline, ev)
	}
	for _, act := range src.ProposedActions {
		appendUniqueAction(&dst.ProposedActions, act)
	}
	if dst.Diagnosis.LikelyCulprit == "" && src.Diagnosis.LikelyCulprit != "" {
		dst.Diagnosis.LikelyCulprit = src.Diagnosis.LikelyCulprit
	}
}

func appendUniqueAlert(dst *[]model.Alert, al model.Alert) {
	for _, existing := range *dst {
		if existing.Name == al.Name && existing.Source == al.Source {
			return
		}
	}
	*dst = append(*dst, al)
}

func appendUniqueTimeline(dst *[]model.TimelineEvent, ev model.TimelineEvent) {
	for _, existing := range *dst {
		if existing.Reason == ev.Reason && existing.Message == ev.Message && existing.Timestamp.Equal(ev.Timestamp) {
			return
		}
	}
	*dst = append(*dst, ev)
}

func appendUniqueAction(dst *[]model.ProposedAction, act model.ProposedAction) {
	for _, existing := range *dst {
		if existing.Command == act.Command {
			return
		}
	}
	*dst = append(*dst, act)
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func addUniqueSource(slice *[]string, name string) {
	if name == "" {
		return
	}
	for _, s := range *slice {
		if s == name {
			return
		}
	}
	*slice = append(*slice, name)
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func activityTime(inc model.Incident) time.Time {
	if !inc.LastRestartAt.IsZero() {
		return inc.LastRestartAt
	}
	if len(inc.Alerts) > 0 && !inc.Alerts[0].FiredAt.IsZero() {
		return inc.Alerts[0].FiredAt
	}
	return inc.PodCreatedAt
}
