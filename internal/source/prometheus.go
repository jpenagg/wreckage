package source

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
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

func (p *PrometheusSource) Enrich(_ context.Context, _ *model.Incident) error {
	return nil
}
