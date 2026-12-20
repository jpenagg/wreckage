package source

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jpenagg/wreckage/internal/config"
	"github.com/jpenagg/wreckage/internal/model"
)

// TempoSource queries Grafana Tempo's HTTP API for errored/slow distributed traces and span waterfalls.
type TempoSource struct {
	cfg    config.SourceConfig
	client *http.Client
}

func NewTempoSource(cfg config.SourceConfig) *TempoSource {
	return &TempoSource{
		cfg:    cfg,
		client: &http.Client{Timeout: 8 * time.Second},
	}
}

func (t *TempoSource) Name() string           { return firstNonEmpty(t.cfg.Name, "tempo") }
func (t *TempoSource) Type() string           { return "tempo" }
func (t *TempoSource) Capabilities() []string { return []string{"traces"} }

type tempoSearchResponse struct {
	Traces []struct {
		TraceID           string `json:"traceID"`
		RootServiceName   string `json:"rootServiceName"`
		RootTraceName     string `json:"rootTraceName"`
		StartTimeUnixNano string `json:"startTimeUnixNano"`
		DurationMs        int64  `json:"durationMs"`
	} `json:"traces"`
}

// OTLP JSON trace shape returned by Tempo GET /api/traces/{traceID}.
type tempoTraceDetail struct {
	Batches []struct {
		Resource struct {
			Attributes []struct {
				Key   string `json:"key"`
				Value struct {
					StringValue string `json:"stringValue"`
				} `json:"value"`
			} `json:"attributes"`
		} `json:"resource"`
		ScopeSpans []struct {
			Spans []struct {
				SpanID            string `json:"spanId"`
				ParentSpanID      string `json:"parentSpanId"`
				Name              string `json:"name"`
				StartTimeUnixNano string `json:"startTimeUnixNano"`
				EndTimeUnixNano   string `json:"endTimeUnixNano"`
				Status            struct {
					Code    any    `json:"code"`
					Message string `json:"message"`
				} `json:"status"`
			} `json:"spans"`
		} `json:"scopeSpans"`
	} `json:"batches"`
}

func (t *TempoSource) Fetch(ctx context.Context, _ string) (FetchResult, error) {
	baseURL := strings.TrimRight(t.cfg.URL, "/")
	if baseURL == "" {
		return FetchResult{}, fmt.Errorf("tempo source %q missing url", t.Name())
	}

	q := url.Values{}
	q.Set("q", firstNonEmpty(t.cfg.Options["query"], `{ status = error }`))
	q.Set("limit", "15")
	if minDur := t.cfg.Options["min_duration"]; minDur != "" {
		q.Set("minDuration", minDur)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/api/search?"+q.Encode(), nil)
	if err != nil {
		return FetchResult{}, err
	}
	for k, v := range t.cfg.Headers {
		req.Header.Set(k, v)
	}

	resp, err := t.client.Do(req)
	if err != nil {
		return FetchResult{}, fmt.Errorf("tempo request failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return FetchResult{}, fmt.Errorf("tempo returned HTTP %d", resp.StatusCode)
	}

	var parsed tempoSearchResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxSourceResponseBytes)).Decode(&parsed); err != nil {
		return FetchResult{}, fmt.Errorf("decoding tempo response: %w", err)
	}

	traces := make([]model.Trace, len(parsed.Traces))
	for i, tr := range parsed.Traces {
		ts := time.Now()
		if ns, err := strconv.ParseInt(tr.StartTimeUnixNano, 10, 64); err == nil && ns > 0 {
			ts = time.Unix(0, ns)
		}
		traces[i] = model.Trace{
			TraceID:     tr.TraceID,
			Source:      t.Name(),
			RootService: tr.RootServiceName,
			Operation:   tr.RootTraceName,
			DurationMs:  float64(tr.DurationMs),
			Status:      "error",
			Timestamp:   ts,
		}
	}

	// Hydrate span waterfalls for top 3 traces concurrently (3x faster than sequential).
	limit := 3
	if len(traces) < limit {
		limit = len(traces)
	}
	var wg sync.WaitGroup
	for i := 0; i < limit; i++ {
		if traces[i].TraceID == "" {
			continue
		}
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			if spans, errMsg := t.fetchTraceSpans(ctx, baseURL, traces[idx].TraceID); len(spans) > 0 {
				traces[idx].Spans = spans
				if traces[idx].Error == "" && errMsg != "" {
					traces[idx].Error = errMsg
				}
			}
		}(i)
	}
	wg.Wait()

	return FetchResult{Traces: traces}, nil
}

func (t *TempoSource) fetchTraceSpans(ctx context.Context, baseURL, traceID string) ([]model.Span, string) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/api/traces/"+url.PathEscape(traceID), nil)
	if err != nil {
		return nil, ""
	}
	for k, v := range t.cfg.Headers {
		req.Header.Set(k, v)
	}
	resp, err := t.client.Do(req)
	if err != nil || resp.StatusCode >= 300 {
		if resp != nil {
			resp.Body.Close()
		}
		return nil, ""
	}
	defer resp.Body.Close()

	var detail tempoTraceDetail
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxSourceResponseBytes)).Decode(&detail); err != nil {
		return nil, ""
	}

	type rawSpan struct {
		span    model.Span
		startNs int64
	}
	var raw []rawSpan
	var minStart int64
	firstErr := ""

	for _, batch := range detail.Batches {
		svc := "unknown"
		for _, attr := range batch.Resource.Attributes {
			if attr.Key == "service.name" && attr.Value.StringValue != "" {
				svc = attr.Value.StringValue
				break
			}
		}
		for _, ss := range batch.ScopeSpans {
			for _, sp := range ss.Spans {
				startNs, _ := strconv.ParseInt(sp.StartTimeUnixNano, 10, 64)
				endNs, _ := strconv.ParseInt(sp.EndTimeUnixNano, 10, 64)
				if startNs > 0 && (minStart == 0 || startNs < minStart) {
					minStart = startNs
				}
				durMs := float64(endNs-startNs) / 1e6
				if durMs < 0 {
					durMs = 0
				}
				isErr := isOTLPStatusError(sp.Status.Code) || sp.Status.Message != ""
				if isErr && firstErr == "" && sp.Status.Message != "" {
					firstErr = sp.Status.Message
				}
				raw = append(raw, rawSpan{
					startNs: startNs,
					span: model.Span{
						SpanID:     sp.SpanID,
						ParentID:   sp.ParentSpanID,
						Service:    svc,
						Operation:  sp.Name,
						DurationMs: durMs,
						Error:      isErr,
						ErrorMsg:   sp.Status.Message,
					},
				})
			}
		}
	}

	sort.Slice(raw, func(i, j int) bool {
		return raw[i].startNs < raw[j].startNs
	})

	spans := make([]model.Span, 0, len(raw))
	for _, r := range raw {
		if minStart > 0 && r.startNs >= minStart {
			r.span.StartMs = float64(r.startNs-minStart) / 1e6
		}
		spans = append(spans, r.span)
	}
	return spans, firstErr
}

func isOTLPStatusError(code any) bool {
	switch v := code.(type) {
	case string:
		return strings.Contains(strings.ToUpper(v), "ERROR")
	case float64:
		return int(v) == 2
	}
	return false
}

func (t *TempoSource) Enrich(_ context.Context, _ *model.Incident) error {
	return nil
}
