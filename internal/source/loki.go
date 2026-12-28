package source

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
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

func (l *LokiSource) Enrich(ctx context.Context, inc *model.Incident) error {
	baseURL := strings.TrimRight(l.cfg.URL, "/")
	if baseURL == "" || inc == nil {
		return nil
	}
	svc := inc.CanonicalService()
	if svc == "" && inc.PodName == "" {
		return nil
	}

	var matchers []string
	if inc.Namespace != "" {
		matchers = append(matchers, fmt.Sprintf(`namespace=%q`, inc.Namespace))
	}
	if inc.PodName != "" {
		matchers = append(matchers, fmt.Sprintf(`pod=%q`, inc.PodName))
	} else {
		matchers = append(matchers, fmt.Sprintf(`app=%q`, svc))
	}
	logQL := "{" + strings.Join(matchers, ",") + `} |~ "(?i)(error|fatal|panic|exception|timeout|500|502|503)"`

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
	q.Set("limit", "50")

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/loki/api/v1/query_range?"+q.Encode(), nil)
	if err != nil {
		return nil
	}
	for k, v := range l.cfg.Headers {
		req.Header.Set(k, v)
	}
	resp, err := l.client.Do(req)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return nil
	}

	var parsed lokiRangeResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxSourceResponseBytes)).Decode(&parsed); err != nil {
		return nil
	}

	type sigAgg struct {
		msg   string
		count int
	}
	bySig := make(map[string]*sigAgg)
	for _, stream := range parsed.Data.Result {
		for _, pair := range stream.Values {
			if len(pair) < 2 {
				continue
			}
			line := strings.TrimSpace(pair[1])
			if line == "" {
				continue
			}
			sig := line
			if len(sig) > 80 {
				sig = sig[:80]
			}
			agg, ok := bySig[sig]
			if !ok {
				agg = &sigAgg{msg: line}
				bySig[sig] = agg
			}
			agg.count++
		}
	}
	if len(bySig) == 0 {
		return nil
	}

	clusters := make([]*sigAgg, 0, len(bySig))
	for _, agg := range bySig {
		clusters = append(clusters, agg)
	}
	sort.Slice(clusters, func(i, j int) bool {
		if clusters[i].count != clusters[j].count {
			return clusters[i].count > clusters[j].count
		}
		return clusters[i].msg < clusters[j].msg
	})
	if len(clusters) > 3 {
		clusters = clusters[:3]
	}

	existing := make(map[string]struct{}, len(inc.ErrorClusters))
	for _, ec := range inc.ErrorClusters {
		existing[ec.Message] = struct{}{}
	}
	attached := false
	for _, c := range clusters {
		if _, dup := existing[c.msg]; dup {
			continue
		}
		inc.ErrorClusters = append(inc.ErrorClusters, model.ErrorCluster{
			Source:   l.Name(),
			Message:  c.msg,
			Count:    c.count,
			LastSeen: now,
		})
		attached = true
	}
	if attached {
		addUniqueSource(&inc.Sources, l.Name())
	}
	return nil
}
