package source

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/jpenagg/wreckage/internal/config"
	"github.com/jpenagg/wreckage/internal/model"
)

// PrometheusSource pulls firing alerts (and optional golden-signal metrics) from a Prometheus HTTP API.
type PrometheusSource struct {
	cfg    config.SourceConfig
	client *http.Client
}

func NewPrometheusSource(cfg config.SourceConfig) *PrometheusSource {
	return &PrometheusSource{
		cfg:    cfg,
		client: &http.Client{Timeout: 8 * time.Second},
	}
}

func (p *PrometheusSource) Name() string           { return firstNonEmpty(p.cfg.Name, "prometheus") }
func (p *PrometheusSource) Type() string           { return "prometheus" }
func (p *PrometheusSource) Capabilities() []string { return []string{"alerts", "metrics"} }

type promAlertsResponse struct {
	Status string `json:"status"`
	Data   struct {
		Alerts []struct {
			Labels      map[string]string `json:"labels"`
			Annotations map[string]string `json:"annotations"`
			State       string            `json:"state"`
			ActiveAt    time.Time         `json:"activeAt"`
		} `json:"alerts"`
	} `json:"data"`
}

func (p *PrometheusSource) Fetch(ctx context.Context, namespace string) (FetchResult, error) {
	baseURL := strings.TrimRight(p.cfg.URL, "/")
	if baseURL == "" {
		return FetchResult{}, fmt.Errorf("prometheus source %q missing url", p.Name())
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/api/v1/alerts", nil)
	if err != nil {
		return FetchResult{}, err
	}
	for k, v := range p.cfg.Headers {
		req.Header.Set(k, v)
	}

	resp, err := p.client.Do(req)
	if err != nil {
		return FetchResult{}, fmt.Errorf("prometheus request failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 300 {
		return FetchResult{}, fmt.Errorf("prometheus returned HTTP %d", resp.StatusCode)
	}

	var parsed promAlertsResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxSourceResponseBytes)).Decode(&parsed); err != nil {
		return FetchResult{}, fmt.Errorf("decoding prometheus alerts: %w", err)
	}

	var alerts []model.Alert
	for _, a := range parsed.Data.Alerts {
		if strings.ToLower(a.State) != "firing" && strings.ToLower(a.State) != "pending" {
			continue
		}
		if namespace != "" && a.Labels["namespace"] != "" && a.Labels["namespace"] != namespace {
			continue
		}
		sev := model.SeverityWarning
		switch strings.ToLower(a.Labels["severity"]) {
		case "critical", "page", "p1":
			sev = model.SeverityCritical
		case "info":
			sev = model.SeverityInfo
		}
		summary := firstNonEmpty(a.Annotations["summary"], a.Annotations["description"], a.Annotations["message"], "Alert firing in Prometheus")
		alerts = append(alerts, model.Alert{
			Name:       firstNonEmpty(a.Labels["alertname"], "PrometheusAlert"),
			Source:     p.Name(),
			Severity:   sev,
			State:      strings.ToLower(a.State),
			Summary:    summary,
			Labels:     a.Labels,
			FiredAt:    a.ActiveAt,
			RunbookURL: a.Annotations["runbook_url"],
		})
	}

	return FetchResult{Alerts: alerts}, nil
}

type promRangeResponse struct {
	Status string `json:"status"`
	Data   struct {
		Result []struct {
			Values [][]any `json:"values"`
		} `json:"result"`
	} `json:"data"`
}

func (p *PrometheusSource) Enrich(ctx context.Context, inc *model.Incident) error {
	baseURL := strings.TrimRight(p.cfg.URL, "/")
	if baseURL == "" || inc == nil {
		return nil
	}
	svc := inc.CanonicalService()
	if svc == "" {
		return nil
	}

	nsFilter := ""
	if inc.Namespace != "" {
		nsFilter = fmt.Sprintf(`namespace="%s",`, escapePromLabel(inc.Namespace))
	}
	podMatcher := fmt.Sprintf(`pod=~"%s.*"`, escapePromRegex(svc))
	if inc.PodName != "" {
		podMatcher = fmt.Sprintf(`pod="%s"`, escapePromLabel(inc.PodName))
	}

	type metricSpec struct {
		name  string
		query string
		unit  string
	}
	memQuery := fmt.Sprintf(`sum(container_memory_working_set_bytes{%s%s,container!=""}) / 1048576`, nsFilter, podMatcher)
	if custom := p.cfg.Options["memory_query"]; custom != "" {
		memQuery = strings.NewReplacer("$namespace", inc.Namespace, "$service", svc, "$pod", inc.PodName).Replace(custom)
	}
	cpuQuery := fmt.Sprintf(`sum(rate(container_cpu_usage_seconds_total{%s%s,container!=""}[2m])) * 1000`, nsFilter, podMatcher)
	if custom := p.cfg.Options["cpu_query"]; custom != "" {
		cpuQuery = strings.NewReplacer("$namespace", inc.Namespace, "$service", svc, "$pod", inc.PodName).Replace(custom)
	}

	specs := []metricSpec{
		{name: "Memory Working Set", query: memQuery, unit: "MiB"},
		{name: "CPU Usage", query: cpuQuery, unit: "m"},
	}

	attached := false
	for _, spec := range specs {
		vals, ok := p.querySparkline(ctx, baseURL, spec.query)
		if !ok || len(vals) == 0 {
			continue
		}
		latest := vals[len(vals)-1]
		base := vals[0]
		status := "ok"
		if base > 0 && latest >= base*1.8 {
			status = "critical"
		} else if base > 0 && latest >= base*1.3 {
			status = "warn"
		}
		inc.Metrics = append(inc.Metrics, model.MetricSnapshot{
			Name:      spec.name,
			Source:    p.Name(),
			Value:     formatMetricValue(latest, spec.unit),
			Baseline:  formatMetricValue(base, spec.unit),
			Status:    status,
			Sparkline: vals,
		})
		attached = true
	}
	if attached {
		addUniqueSource(&inc.Sources, p.Name())
	}
	return nil
}

func (p *PrometheusSource) querySparkline(ctx context.Context, baseURL, query string) ([]float64, bool) {
	now := time.Now()
	q := url.Values{}
	q.Set("query", query)
	q.Set("start", fmt.Sprintf("%d", now.Add(-15*time.Minute).Unix()))
	q.Set("end", fmt.Sprintf("%d", now.Unix()))
	q.Set("step", "60")

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/api/v1/query_range?"+q.Encode(), nil)
	if err != nil {
		return nil, false
	}
	for k, v := range p.cfg.Headers {
		req.Header.Set(k, v)
	}
	resp, err := p.client.Do(req)
	if err != nil {
		return nil, false
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return nil, false
	}

	var parsed promRangeResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxSourceResponseBytes)).Decode(&parsed); err != nil {
		return nil, false
	}
	if parsed.Status != "success" || len(parsed.Data.Result) == 0 {
		return nil, false
	}

	var vals []float64
	for _, pt := range parsed.Data.Result[0].Values {
		if len(pt) < 2 {
			continue
		}
		raw, ok := pt[1].(string)
		if !ok {
			continue
		}
		if f, err := strconv.ParseFloat(raw, 64); err == nil {
			vals = append(vals, f)
		}
	}
	return vals, len(vals) > 0
}

func formatMetricValue(v float64, unit string) string {
	if v >= 100 {
		return fmt.Sprintf("%.0f%s", v, unit)
	}
	return fmt.Sprintf("%.1f%s", v, unit)
}

func escapePromLabel(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`)
	return r.Replace(s)
}

func escapePromRegex(s string) string {
	const meta = `\.+*?()|[]{}^$`
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if strings.IndexByte(meta, s[i]) >= 0 {
			b.WriteByte('\\')
		}
		b.WriteByte(s[i])
	}
	return escapePromLabel(b.String())
}
