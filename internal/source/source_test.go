package source

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/jpenagg/wreckage/internal/config"
	"github.com/jpenagg/wreckage/internal/model"
)

func TestDemoRegistryCorrelatesMultipleSourcesAndGracefullyDegrades(t *testing.T) {
	reg := NewDemoRegistry("")
	snap, err := reg.Collect(context.Background(), "")
	if err != nil {
		t.Fatalf("Collect failed: %v", err)
	}
	if len(snap.Statuses) != 5 {
		t.Fatalf("expected 5 source statuses, got %d", len(snap.Statuses))
	}

	byService := make(map[string]model.Incident)
	for _, inc := range snap.Incidents {
		byService[inc.CanonicalService()] = inc
	}

	// checkout-api should be correlated across k8s + prom + loki + tempo.
	checkout, ok := byService["checkout-api"]
	if !ok {
		t.Fatalf("missing checkout-api incident")
	}
	if len(checkout.Alerts) == 0 || len(checkout.Traces) == 0 || len(checkout.Metrics) == 0 || len(checkout.ErrorClusters) == 0 {
		t.Errorf("expected checkout-api to be enriched across alerts/traces/metrics/errors: %+v", checkout.Sources)
	}

	// search-api has NO K8s pod crash — surfaced purely via Prometheus + Tempo + Loki + Sentry plugin.
	search, ok := byService["search-api"]
	if !ok {
		t.Fatalf("expected non-crashing search-api incident from Prometheus/Tempo/Sentry")
	}
	if search.Badge != model.BadgeAlert || len(search.Traces) == 0 || len(search.ErrorClusters) == 0 {
		t.Errorf("unexpected search-api incident: badge=%s traces=%d errors=%d", search.Badge, len(search.Traces), len(search.ErrorClusters))
	}

	// ledger-worker is intentionally uninstrumented for traces (graceful degradation).
	worker, ok := byService["ledger-worker"]
	if !ok {
		t.Fatalf("missing ledger-worker incident")
	}
	if len(worker.Traces) != 0 {
		t.Errorf("expected ledger-worker to have 0 traces (uninstrumented), got %d", len(worker.Traces))
	}
}

func TestPrometheusAndTempoHTTPSources(t *testing.T) {
	promSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/alerts" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{
			"status": "success",
			"data": {
				"alerts": [{
					"labels": {"alertname": "HighErrors", "service": "orders", "namespace": "prod", "severity": "critical"},
					"annotations": {"summary": "orders 5xx > 5%"},
					"state": "firing",
					"activeAt": "2026-12-11T10:00:00Z"
				}]
			}
		}`))
	}))
	defer promSrv.Close()

	tempoSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/search":
			_, _ = w.Write([]byte(`{
				"traces": [{
					"traceID": "abc123",
					"rootServiceName": "orders",
					"rootTraceName": "POST /orders",
					"durationMs": 1240
				}]
			}`))
		case "/api/traces/abc123":
			_, _ = w.Write([]byte(`{
				"batches": [{
					"resource": {"attributes": [{"key": "service.name", "value": {"stringValue": "orders"}}]},
					"scopeSpans": [{
						"spans": [
							{"spanId": "s1", "name": "POST /orders", "startTimeUnixNano": "1000000000", "endTimeUnixNano": "2240000000", "status": {"code": "STATUS_CODE_ERROR", "message": "db timeout"}}
						]
					}]
				}]
			}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer tempoSrv.Close()

	reg := NewRegistry(
		model.ClusterInfo{Context: "test"},
		NewPrometheusSource(config.SourceConfig{Name: "prom", Type: "prometheus", URL: promSrv.URL}),
		NewTempoSource(config.SourceConfig{Name: "tempo", Type: "tempo", URL: tempoSrv.URL}),
	)

	snap, err := reg.Collect(context.Background(), "prod")
	if err != nil {
		t.Fatalf("Collect failed: %v", err)
	}
	if len(snap.Incidents) != 1 {
		t.Fatalf("expected 1 correlated incident, got %d", len(snap.Incidents))
	}
	inc := snap.Incidents[0]
	if inc.CanonicalService() != "orders" || len(inc.Alerts) != 1 || len(inc.Traces) != 1 {
		t.Fatalf("unexpected correlated incident: %+v", inc)
	}
	if len(inc.Traces[0].Spans) != 1 || !inc.Traces[0].Spans[0].Error || inc.Traces[0].Spans[0].ErrorMsg != "db timeout" {
		t.Fatalf("expected hydrated Tempo OTLP span waterfall, got %+v", inc.Traces[0].Spans)
	}
}

func TestExecPluginSource(t *testing.T) {
	dir := t.TempDir()
	scriptPath := filepath.Join(dir, "plugin.sh")
	script := `#!/usr/bin/env bash
cat <<'EOF'
{
  "alerts": [{
    "name": "SentrySpike",
    "severity": 2,
    "state": "firing",
    "summary": "Unhandled TypeError in checkout-web",
    "labels": {"service": "checkout-web", "namespace": "web"}
  }]
}
EOF
`
	if err := os.WriteFile(scriptPath, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	reg := NewRegistry(
		model.ClusterInfo{Context: "test"},
		NewExecPluginSource(config.SourceConfig{
			Name:    "sentry-exec",
			Type:    "exec",
			Command: scriptPath,
		}),
	)

	snap, err := reg.Collect(context.Background(), "")
	if err != nil {
		t.Fatalf("Collect failed: %v", err)
	}
	if len(snap.Incidents) != 1 || snap.Incidents[0].CanonicalService() != "checkout-web" {
		t.Fatalf("expected plugin incident for checkout-web, got %+v", snap.Incidents)
	}
}

func TestPrometheusAndLokiEnrichAttachMetricsAndErrorClusters(t *testing.T) {
	promSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/query_range" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{
			"status": "success",
			"data": {
				"result": [{
					"values": [[1700000000, "100"], [1700000060, "150"], [1700000120, "240"]]
				}]
			}
		}`))
	}))
	defer promSrv.Close()

	lokiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/loki/api/v1/query_range" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{
			"status": "success",
			"data": {
				"result": [{
					"stream": {"namespace": "prod", "app": "checkout-api"},
					"values": [
						["1700000000000000000", "ERROR connection refused to redis:6379"],
						["1700000001000000000", "ERROR connection refused to redis:6379"]
					]
				}]
			}
		}`))
	}))
	defer lokiSrv.Close()

	inc := model.Incident{
		ID:        "prod/checkout-api-1",
		Namespace: "prod",
		Service:   "checkout-api",
		PodName:   "checkout-api-1",
	}

	prom := NewPrometheusSource(config.SourceConfig{Name: "prom", Type: "prometheus", URL: promSrv.URL})
	if err := prom.Enrich(context.Background(), &inc); err != nil {
		t.Fatalf("Prometheus Enrich failed: %v", err)
	}
	if len(inc.Metrics) == 0 || len(inc.Metrics[0].Sparkline) != 3 {
		t.Fatalf("expected Prometheus sparkline metrics attached, got %+v", inc.Metrics)
	}

	loki := NewLokiSource(config.SourceConfig{Name: "loki", Type: "loki", URL: lokiSrv.URL})
	if err := loki.Enrich(context.Background(), &inc); err != nil {
		t.Fatalf("Loki Enrich failed: %v", err)
	}
	if len(inc.ErrorClusters) != 1 || inc.ErrorClusters[0].Count != 2 {
		t.Fatalf("expected 1 grouped Loki error cluster with count=2, got %+v", inc.ErrorClusters)
	}
}
