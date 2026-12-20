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

// RemoteSource connects the local wreckage TUI/CLI to an optional in-cluster `wreckage serve` instance.
type RemoteSource struct {
	cfg    config.SourceConfig
	client *http.Client
}

func NewRemoteSource(cfg config.SourceConfig) *RemoteSource {
	return &RemoteSource{
		cfg:    cfg,
		client: &http.Client{Timeout: 12 * time.Second},
	}
}

func (r *RemoteSource) Name() string { return firstNonEmpty(r.cfg.Name, "wreckage-server") }
func (r *RemoteSource) Type() string { return "remote" }
func (r *RemoteSource) Capabilities() []string {
	return []string{"incidents", "diff", "logs", "traces", "alerts", "metrics", "history"}
}

// ContextInfo fetches cluster metadata from the remote server's /api/v1/info endpoint.
func (r *RemoteSource) ContextInfo(ctx context.Context) model.ClusterInfo {
	baseURL := strings.TrimRight(r.cfg.URL, "/")
	fallback := model.ClusterInfo{
		Context: r.Name(),
		Cluster: baseURL,
	}
	if baseURL == "" {
		return fallback
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/api/v1/info", nil)
	if err != nil {
		return fallback
	}
	r.applyHeaders(req)

	resp, err := r.client.Do(req)
	if err != nil || resp.StatusCode >= 300 {
		if resp != nil {
			resp.Body.Close()
		}
		return fallback
	}
	defer resp.Body.Close()

	var info struct {
		Cluster model.ClusterInfo `json:"cluster"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxSourceResponseBytes)).Decode(&info); err != nil {
		return fallback
	}
	if info.Cluster.Context == "" {
		info.Cluster.Context = r.Name()
	}
	return info.Cluster
}

func (r *RemoteSource) Fetch(ctx context.Context, namespace string) (FetchResult, error) {
	baseURL := strings.TrimRight(r.cfg.URL, "/")
	if baseURL == "" {
		return FetchResult{}, fmt.Errorf("remote source %q missing url", r.Name())
	}

	q := url.Values{}
	if namespace != "" {
		q.Set("namespace", namespace)
	}
	endpoint := baseURL + "/api/v1/snapshot"
	if enc := q.Encode(); enc != "" {
		endpoint += "?" + enc
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return FetchResult{}, err
	}
	r.applyHeaders(req)

	resp, err := r.client.Do(req)
	if err != nil {
		return FetchResult{}, fmt.Errorf("wreckage server request failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return FetchResult{}, fmt.Errorf("wreckage server returned HTTP %d", resp.StatusCode)
	}

	var snap Snapshot
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxRemoteSnapshotBytes)).Decode(&snap); err != nil {
		return FetchResult{}, fmt.Errorf("decoding server snapshot: %w", err)
	}
	return FetchResult{Incidents: snap.Incidents}, nil
}

func (r *RemoteSource) Enrich(_ context.Context, _ *model.Incident) error { return nil }

func (r *RemoteSource) ListNamespaces(ctx context.Context) ([]string, error) {
	baseURL := strings.TrimRight(r.cfg.URL, "/")
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/api/v1/namespaces", nil)
	if err != nil {
		return nil, err
	}
	r.applyHeaders(req)

	resp, err := r.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return nil, fmt.Errorf("server namespaces HTTP %d", resp.StatusCode)
	}
	var payload struct {
		Namespaces []string `json:"namespaces"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxSourceResponseBytes)).Decode(&payload); err != nil {
		return nil, err
	}
	return payload.Namespaces, nil
}

func (r *RemoteSource) FetchLogs(ctx context.Context, namespace, pod, container string, previous bool, tailLines int64) (model.LogBundle, error) {
	baseURL := strings.TrimRight(r.cfg.URL, "/")
	q := url.Values{}
	q.Set("namespace", namespace)
	q.Set("pod", pod)
	q.Set("container", container)
	if previous {
		q.Set("previous", "true")
	}
	if tailLines > 0 {
		q.Set("tail", fmt.Sprintf("%d", tailLines))
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/api/v1/logs?"+q.Encode(), nil)
	if err != nil {
		return model.LogBundle{}, err
	}
	r.applyHeaders(req)

	resp, err := r.client.Do(req)
	if err != nil {
		return model.LogBundle{Error: err.Error()}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return model.LogBundle{Error: fmt.Sprintf("HTTP %d", resp.StatusCode)}, fmt.Errorf("server logs HTTP %d", resp.StatusCode)
	}

	var bundle model.LogBundle
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxSourceResponseBytes)).Decode(&bundle); err != nil {
		return model.LogBundle{Error: err.Error()}, err
	}
	return bundle, nil
}

func (r *RemoteSource) applyHeaders(req *http.Request) {
	for k, v := range r.cfg.Headers {
		req.Header.Set(k, v)
	}
}
