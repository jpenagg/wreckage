package source

import (
	"context"
	"fmt"
	"time"

	"github.com/jpenagg/wreckage/internal/k8s"
	"github.com/jpenagg/wreckage/internal/model"
)

// NewDemoRegistry builds a multi-source offline registry showcasing:
// - Kubernetes (zero-instrumentation crashes, OOMKills, ProbeKills, revision diffs)
// - Prometheus (firing alerts + golden signal sparklines)
// - Loki (clustered critical error logs)
// - Tempo (errored/slow distributed trace waterfalls — absent on uninstrumented services!)
// - Sentry exec-style plugin (application error tracking + non-crashing 5xx incident)
func NewDemoRegistry(namespace string) *Registry {
	info := model.ClusterInfo{
		Context:   "prod-us-east-1 (demo)",
		Cluster:   "eks-prod-core",
		Namespace: namespace,
		Demo:      true,
	}
	return NewRegistry(
		info,
		&demoK8sSource{prov: k8s.NewDemoProvider(namespace)},
		&demoPrometheusSource{},
		&demoLokiSource{},
		&demoTempoSource{},
		&demoSentryPluginSource{},
	)
}

type demoK8sSource struct {
	prov *k8s.DemoProvider
}

func (d *demoK8sSource) Name() string { return "k8s" }
func (d *demoK8sSource) Type() string { return "kubernetes" }
func (d *demoK8sSource) Capabilities() []string {
	return []string{"incidents", "diff", "logs", "timeline", "node"}
}
func (d *demoK8sSource) Fetch(ctx context.Context, namespace string) (FetchResult, error) {
	incs, err := d.prov.ListIncidents(ctx, namespace)
	if err != nil {
		return FetchResult{}, err
	}
	for i := range incs {
		incs[i].Service = incs[i].CanonicalService()
		incs[i].Sources = []string{"k8s"}
		if incs[i].WorkloadKind == "Deployment" && incs[i].RevisionDiff != nil && len(incs[i].RevisionDiff.Changes) > 0 {
			incs[i].ProposedActions = append(incs[i].ProposedActions, model.ProposedAction{
				Title:   fmt.Sprintf("Rollback Deployment/%s to %s", incs[i].WorkloadName, incs[i].RevisionDiff.PreviousRevision),
				Command: fmt.Sprintf("kubectl rollout undo deployment/%s -n %s", incs[i].WorkloadName, incs[i].Namespace),
				Risk:    "medium",
				Reason:  "Reverts suspect changes introduced in " + incs[i].RevisionDiff.CurrentRevision,
				Source:  "diagnosis",
			})
		}
	}
	return FetchResult{Incidents: incs}, nil
}
func (d *demoK8sSource) Enrich(_ context.Context, _ *model.Incident) error { return nil }
func (d *demoK8sSource) ListNamespaces(ctx context.Context) ([]string, error) {
	ns, err := d.prov.ListNamespaces(ctx)
	if err != nil {
		return nil, err
	}
	return append(ns, "search"), nil
}
func (d *demoK8sSource) FetchLogs(ctx context.Context, namespace, pod, container string, previous bool, tailLines int64) (model.LogBundle, error) {
	return d.prov.FetchLogs(ctx, namespace, pod, container, previous, tailLines)
}

type demoPrometheusSource struct{}

func (d *demoPrometheusSource) Name() string           { return "prom" }
func (d *demoPrometheusSource) Type() string           { return "prometheus" }
func (d *demoPrometheusSource) Capabilities() []string { return []string{"alerts", "metrics"} }

func (d *demoPrometheusSource) Fetch(_ context.Context, namespace string) (FetchResult, error) {
	now := time.Now()
	allAlerts := []model.Alert{
		{
			Name:       "CheckoutHigh5xxRate",
			Source:     "prom",
			Severity:   model.SeverityCritical,
			State:      "firing",
			Summary:    "checkout-api HTTP 5xx error rate is 18.4% (threshold > 2%) over the last 5m",
			Labels:     map[string]string{"namespace": "checkout", "service": "checkout-api", "severity": "critical"},
			FiredAt:    now.Add(-4 * time.Minute),
			RunbookURL: "https://runbooks.internal/checkout/5xx-rate",
		},
		{
			Name:       "AuthGatewayLivenessRestarts",
			Source:     "prom",
			Severity:   model.SeverityWarning,
			State:      "firing",
			Summary:    "auth-gateway restarted 4 times in 15m due to /healthz liveness timeouts",
			Labels:     map[string]string{"namespace": "platform", "service": "auth-gateway", "severity": "warning"},
			FiredAt:    now.Add(-5 * time.Minute),
			RunbookURL: "https://runbooks.internal/platform/auth-liveness",
		},
		{
			Name:       "SearchQueryLatencyP99Breach",
			Source:     "prom",
			Severity:   model.SeverityCritical,
			State:      "firing",
			Summary:    "search-api P99 latency hit 4,820ms (SLO < 400ms) and 504 rate jumped to 14.2% — pods are running (no crashes)",
			Labels:     map[string]string{"namespace": "search", "service": "search-api", "severity": "critical"},
			FiredAt:    now.Add(-3 * time.Minute),
			RunbookURL: "https://runbooks.internal/search/opensearch-timeouts",
		},
	}

	var alerts []model.Alert
	for _, a := range allAlerts {
		if namespace == "" || a.Labels["namespace"] == namespace {
			alerts = append(alerts, a)
		}
	}

	metrics := map[string][]model.MetricSnapshot{
		"checkout-api": {
			{Name: "5xx Error Rate", Source: "prom", Value: "18.4%", Baseline: "< 0.5%", Status: "critical", Sparkline: []float64{0.2, 0.3, 0.4, 1.2, 5.8, 12.1, 16.4, 18.4}},
			{Name: "Working Set Memory", Source: "prom", Value: "254 MiB / 256 MiB", Baseline: "190 MiB", Status: "critical", Sparkline: []float64{142, 168, 194, 219, 238, 251, 255, 254}},
			{Name: "P99 Latency", Source: "prom", Value: "840ms", Baseline: "120ms", Status: "warn", Sparkline: []float64{110, 118, 130, 210, 410, 620, 790, 840}},
		},
		"auth-gateway": {
			{Name: "/healthz P99", Source: "prom", Value: "1,420ms", Baseline: "45ms", Status: "critical", Sparkline: []float64{38, 42, 55, 190, 890, 1210, 1380, 1420}},
			{Name: "4xx/5xx Rate", Source: "prom", Value: "3.1%", Baseline: "< 0.2%", Status: "warn", Sparkline: []float64{0.1, 0.1, 0.2, 0.8, 1.9, 2.4, 3.0, 3.1}},
		},
		"search-api": {
			{Name: "504 Gateway Timeout", Source: "prom", Value: "14.2%", Baseline: "< 0.1%", Status: "critical", Sparkline: []float64{0.0, 0.1, 0.2, 2.5, 6.8, 10.4, 12.9, 14.2}},
			{Name: "P99 Query Latency", Source: "prom", Value: "4,820ms", Baseline: "240ms", Status: "critical", Sparkline: []float64{210, 235, 290, 1120, 2650, 3900, 4510, 4820}},
			{Name: "OpenSearch Pool Queue", Source: "prom", Value: "100% saturated", Baseline: "12%", Status: "critical", Sparkline: []float64{10, 14, 22, 48, 76, 94, 100, 100}},
		},
	}

	return FetchResult{Alerts: alerts, Metrics: metrics}, nil
}

func (d *demoPrometheusSource) Enrich(_ context.Context, _ *model.Incident) error { return nil }

type demoLokiSource struct{}

func (d *demoLokiSource) Name() string           { return "loki" }
func (d *demoLokiSource) Type() string           { return "loki" }
func (d *demoLokiSource) Capabilities() []string { return []string{"logs", "errors"} }
func (d *demoLokiSource) Fetch(_ context.Context, _ string) (FetchResult, error) {
	return FetchResult{}, nil
}
func (d *demoLokiSource) Enrich(_ context.Context, inc *model.Incident) error {
	now := time.Now()
	switch inc.CanonicalService() {
	case "checkout-api":
		inc.ErrorClusters = append(inc.ErrorClusters,
			model.ErrorCluster{
				Source:        "loki",
				Message:       "POST /api/v2/checkout -> 503 upstream reset (pod OOMKilled mid-request)",
				Count:         312,
				FirstSeen:     now.Add(-12 * time.Minute),
				LastSeen:      now.Add(-1 * time.Minute),
				SampleTraceID: "8f3a1c92e4b07d11",
			},
			model.ErrorCluster{
				Source:    "loki",
				Message:   "allocating batch checkout export buffer bytes=29360128",
				Count:     19,
				FirstSeen: now.Add(-11 * time.Minute),
				LastSeen:  now.Add(-2 * time.Minute),
			},
		)
		addUniqueSource(&inc.Sources, "loki")
	case "ledger-worker":
		inc.ErrorClusters = append(inc.ErrorClusters,
			model.ErrorCluster{
				Source:    "loki",
				Message:   "panic: runtime error: invalid memory address or nil pointer dereference (store/pool.go:42)",
				Count:     6,
				FirstSeen: now.Add(-9 * time.Minute),
				LastSeen:  now.Add(-4 * time.Minute),
			},
		)
		addUniqueSource(&inc.Sources, "loki")
	case "search-api":
		inc.ErrorClusters = append(inc.ErrorClusters,
			model.ErrorCluster{
				Source:        "loki",
				Message:       "opensearch query deadline exceeded after 4500ms: index=products_v9 shard=4",
				Count:         847,
				FirstSeen:     now.Add(-6 * time.Minute),
				LastSeen:      now.Add(-10 * time.Second),
				SampleTraceID: "4c91b20a77e3d802",
			},
		)
		if len(inc.Logs.Lines) == 0 {
			inc.Logs = model.LogBundle{
				Source:    "loki",
				Container: "search-api",
				Lines: []model.LogLine{
					{Number: 1, Timestamp: "14:02:11.012", Level: "info", Source: "loki", Text: `level=info service=search-api msg="executing wildcard catalog query" index=products_v9`},
					{Number: 2, Timestamp: "14:02:13.840", Level: "warn", Source: "loki", Text: `level=warn service=search-api msg="opensearch circuit breaker at 92% memory" shard=4`},
					{Number: 3, Timestamp: "14:02:15.514", Level: "error", Source: "loki", Text: `level=error service=search-api trace_id=4c91b20a77e3d802 msg="opensearch query deadline exceeded after 4500ms"`},
					{Number: 4, Timestamp: "14:02:15.515", Level: "error", Source: "loki", Text: `level=error service=search-api trace_id=4c91b20a77e3d802 status=504 path="/v1/search?q=*" duration_ms=4502`},
				},
			}
		}
		addUniqueSource(&inc.Sources, "loki")
	}
	return nil
}

type demoTempoSource struct{}

func (d *demoTempoSource) Name() string           { return "tempo" }
func (d *demoTempoSource) Type() string           { return "tempo" }
func (d *demoTempoSource) Capabilities() []string { return []string{"traces"} }
func (d *demoTempoSource) Fetch(_ context.Context, _ string) (FetchResult, error) {
	return FetchResult{}, nil
}
func (d *demoTempoSource) Enrich(_ context.Context, inc *model.Incident) error {
	now := time.Now()
	switch inc.CanonicalService() {
	case "checkout-api":
		inc.Traces = append(inc.Traces, model.Trace{
			TraceID:     "8f3a1c92e4b07d11",
			Source:      "tempo",
			RootService: "checkout-api",
			Operation:   "POST /api/v2/checkout",
			DurationMs:  842,
			Status:      "error",
			Error:       "503 Service Unavailable (upstream container terminated mid-flight)",
			Timestamp:   now.Add(-2 * time.Minute),
			Spans: []model.Span{
				{SpanID: "s1", Service: "ingress-nginx", Operation: "POST /api/v2/checkout", StartMs: 0, DurationMs: 842, Error: true, ErrorMsg: "upstream prematurely closed connection"},
				{SpanID: "s2", ParentID: "s1", Service: "checkout-api", Operation: "CheckoutHandler.Submit", StartMs: 6, DurationMs: 830, Error: true, ErrorMsg: "EOF (SIGKILL)"},
				{SpanID: "s3", ParentID: "s2", Service: "checkout-api", Operation: "PromoCache.HydrateBatch", StartMs: 18, DurationMs: 690, Error: false},
				{SpanID: "s4", ParentID: "s2", Service: "postgres-primary", Operation: "SELECT cart_snapshots", StartMs: 710, DurationMs: 95, Error: false},
			},
		})
		addUniqueSource(&inc.Sources, "tempo")

	case "auth-gateway":
		inc.Traces = append(inc.Traces, model.Trace{
			TraceID:     "7e20f19c33a1b544",
			Source:      "tempo",
			RootService: "auth-gateway",
			Operation:   "GET /healthz",
			DurationMs:  1420,
			Status:      "slow",
			Error:       "Exceeded livenessProbe timeoutSeconds=1s",
			Timestamp:   now.Add(-4 * time.Minute),
			Spans: []model.Span{
				{SpanID: "a1", Service: "auth-gateway", Operation: "GET /healthz", StartMs: 0, DurationMs: 1420, Error: true, ErrorMsg: "client timeout (1000ms)"},
				{SpanID: "a2", ParentID: "a1", Service: "auth-gateway", Operation: "JWKSStore.RLockWait", StartMs: 4, DurationMs: 1395, Error: true, ErrorMsg: "blocked by JWKS background refresh write lock"},
			},
		})
		addUniqueSource(&inc.Sources, "tempo")

	case "search-api":
		inc.Traces = append(inc.Traces, model.Trace{
			TraceID:     "4c91b20a77e3d802",
			Source:      "tempo",
			RootService: "search-api",
			Operation:   "GET /v1/search",
			DurationMs:  4502,
			Status:      "error",
			Error:       "HTTP 504 Gateway Timeout (OpenSearch shard 4 saturated)",
			Timestamp:   now.Add(-45 * time.Second),
			Spans: []model.Span{
				{SpanID: "q1", Service: "api-gateway", Operation: "GET /v1/search", StartMs: 0, DurationMs: 4502, Error: true, ErrorMsg: "504 Gateway Timeout"},
				{SpanID: "q2", ParentID: "q1", Service: "search-api", Operation: "CatalogSearch.Execute", StartMs: 8, DurationMs: 4490, Error: true, ErrorMsg: "context deadline exceeded"},
				{SpanID: "q3", ParentID: "q2", Service: "opensearch", Operation: "POST /products_v9/_search", StartMs: 22, DurationMs: 4470, Error: true, ErrorMsg: "shard 4 queue full / heavy wildcard scan"},
			},
		})
		inc.Diagnosis.LikelyCulprit = "OpenSearch shard 4 saturated by uncached wildcard queries (pods healthy, zero restarts)"
		inc.ProposedActions = append(inc.ProposedActions,
			model.ProposedAction{
				Title:   "Inspect OpenSearch hot threads & shard allocation",
				Command: "kubectl exec -n search deploy/search-api -- curl -s http://opensearch:9200/_cat/shards?v",
				Risk:    "low",
				Reason:  "Read-only check to confirm shard 4 hotspots",
				Source:  "diagnosis",
			},
		)
		addUniqueSource(&inc.Sources, "tempo")
	}
	// Note: ledger-worker, receipt-renderer, feature-ingestor intentionally have NO traces
	// to demonstrate graceful degradation for uninstrumented workloads.
	return nil
}

type demoSentryPluginSource struct{}

func (d *demoSentryPluginSource) Name() string           { return "sentry" }
func (d *demoSentryPluginSource) Type() string           { return "exec" }
func (d *demoSentryPluginSource) Capabilities() []string { return []string{"errors"} }
func (d *demoSentryPluginSource) Fetch(_ context.Context, _ string) (FetchResult, error) {
	return FetchResult{}, nil
}
func (d *demoSentryPluginSource) Enrich(_ context.Context, inc *model.Incident) error {
	now := time.Now()
	if inc.CanonicalService() == "search-api" {
		inc.ErrorClusters = append(inc.ErrorClusters, model.ErrorCluster{
			Source:    "sentry",
			Message:   "SearchTimeoutError: WildcardQuery exceeded 4500ms budget (release search@3.18.0)",
			Count:     412,
			FirstSeen: now.Add(-6 * time.Minute),
			LastSeen:  now.Add(-15 * time.Second),
		})
		addUniqueSource(&inc.Sources, "sentry")
	}
	return nil
}
