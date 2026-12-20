package source

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/jpenagg/wreckage/internal/config"
	"github.com/jpenagg/wreckage/internal/model"
)

// LokiSource queries Grafana Loki for recent critical error log spikes and enriches incidents.
type LokiSource struct {
	cfg    config.SourceConfig
	client *http.Client
}

func NewLokiSource(cfg config.SourceConfig) *LokiSource {
	return &LokiSource{
		cfg:    cfg,
		client: &http.Client{Timeout: 8 * time.Second},
	}
}

func (l *LokiSource) Name() string           { return firstNonEmpty(l.cfg.Name, "loki") }
func (l *LokiSource) Type() string           { return "loki" }
func (l *LokiSource) Capabilities() []string { return []string{"logs", "errors"} }

type lokiRangeResponse struct {
	Status string `json:"status"`
	Data   struct {
		Result []struct {
			Stream map[string]string `json:"stream"`
			Values [][]string        `json:"values"`
		} `json:"result"`
	} `json:"data"`
}

func (l *LokiSource) Fetch(ctx context.Context, namespace string) (FetchResult, error) {
	baseURL := strings.TrimRight(l.cfg.URL, "/")
	if baseURL == "" {
		return FetchResult{}, fmt.Errorf("loki source %q missing url", l.Name())
	}

	selector := `{namespace=~".+"}`
	if namespace != "" {
		selector = fmt.Sprintf(`{namespace=%q}`, namespace)
	}
	logQL := firstNonEmpty(l.cfg.Options["query"], selector+` |~ "(?i)(error|fatal|panic|exception|500|502|503)"`)

	lookback := 15 * time.Minute
	if raw := l.cfg.Options["lookback"]; raw != "" {
		if d, err := time.ParseDuration(raw); err == nil && d > 0 {
			lookback = d
		}
	}

	now := time.Now()
	q := url.Values{}
	q.Set("query", logQL)
	q.Set("start", fmt.Sprintf("%d", now.Add(-lookback).UnixNano()))
	q.Set("end", fmt.Sprintf("%d", now.UnixNano()))
	q.Set("limit", "100")

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/loki/api/v1/query_range?"+q.Encode(), nil)
	if err != nil {
		return FetchResult{}, err
	}
	for k, v := range l.cfg.Headers {
		req.Header.Set(k, v)
	}

	resp, err := l.client.Do(req)
	if err != nil {
		return FetchResult{}, fmt.Errorf("loki request failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return FetchResult{}, fmt.Errorf("loki returned HTTP %d", resp.StatusCode)
	}

	var parsed lokiRangeResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxSourceResponseBytes)).Decode(&parsed); err != nil {
		return FetchResult{}, fmt.Errorf("decoding loki response: %w", err)
	}

	// Group critical log counts by (namespace, service)
	type svcAgg struct {
		ns     string
		svc    string
		count  int
		sample string
		lastTS time.Time
	}
	bySvc := make(map[string]*svcAgg)
	for _, stream := range parsed.Data.Result {
		ns := firstNonEmpty(stream.Stream["namespace"], namespace, "default")
		svc := firstNonEmpty(stream.Stream["app"], stream.Stream["service"], stream.Stream["container"], stream.Stream["job"], "unknown")
		key := ns + "/" + svc
		agg, ok := bySvc[key]
		if !ok {
			agg = &svcAgg{ns: ns, svc: svc}
			bySvc[key] = agg
		}
		agg.count += len(stream.Values)
		if len(stream.Values) > 0 && len(stream.Values[0]) >= 2 {
			agg.sample = stream.Values[0][1]
			agg.lastTS = now
		}
	}

	var incidents []model.Incident
	for _, agg := range bySvc {
		if agg.count < 5 {
			continue
		}
		sev := model.SeverityWarning
		if agg.count >= 25 {
			sev = model.SeverityCritical
		}
		incidents = append(incidents, model.Incident{
			ID:           agg.ns + "/" + agg.svc,
			Service:      agg.svc,
			Namespace:    agg.ns,
			WorkloadKind: "Service",
			WorkloadName: agg.svc,
			Severity:     sev,
			Badge:        model.BadgeErrorSpike,
			PodCreatedAt: agg.lastTS,
			Sources:      []string{l.Name()},
			Diagnosis: model.Diagnosis{
				Headline: fmt.Sprintf("Critical error log spike (%d errors in %s)", agg.count, lookback),
				Reason:   "ErrorSpike",
				Summary:  agg.sample,
			},
			ErrorClusters: []model.ErrorCluster{
				{
					Source:   l.Name(),
					Message:  agg.sample,
					Count:    agg.count,
					LastSeen: agg.lastTS,
				},
			},
		})
	}

	return FetchResult{Incidents: incidents}, nil
}

func (l *LokiSource) Enrich(_ context.Context, _ *model.Incident) error {
	return nil
}
