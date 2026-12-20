package server

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jpenagg/wreckage/internal/export"
	"github.com/jpenagg/wreckage/internal/model"
	"github.com/jpenagg/wreckage/internal/redact"
	"github.com/jpenagg/wreckage/internal/source"
)

const maxLogTailLines int64 = 5000

// Options configures the optional in-cluster wreckage server.
type Options struct {
	ListenAddr   string
	Namespace    string
	PollInterval time.Duration
	Retention    time.Duration
	MaxHistory   int
	Token        string
	Version      string
}

// InfoResponse is returned by GET /api/v1/info.
type InfoResponse struct {
	Version   string            `json:"version"`
	Cluster   model.ClusterInfo `json:"cluster"`
	StartedAt time.Time         `json:"startedAt"`
	Retained  int               `json:"retainedIncidents"`
	PollEvery string            `json:"pollInterval"`
	ReadOnly  bool              `json:"readOnly"`
}

type retainedEntry struct {
	incident model.Incident
	lastSeen time.Time
}

// Server runs a background source.Registry poller, retains ephemeral crash snapshots
// before Kubernetes garbage-collects pods or expires events, and exposes a read-only HTTP API.
type Server struct {
	reg       *source.Registry
	opts      Options
	startedAt time.Time

	mu      sync.RWMutex
	latest  source.Snapshot
	history map[string]retainedEntry // keyed by Incident.ID
	lastErr string
}

// New constructs a wreckage server backed by any source.Registry (live cluster or demo).
func New(reg *source.Registry, opts Options) *Server {
	if opts.ListenAddr == "" {
		opts.ListenAddr = ":8080"
	}
	if opts.PollInterval <= 0 {
		opts.PollInterval = 15 * time.Second
	}
	if opts.Retention <= 0 {
		opts.Retention = 24 * time.Hour
	}
	if opts.MaxHistory <= 0 {
		opts.MaxHistory = 200
	}
	return &Server{
		reg:       reg,
		opts:      opts,
		startedAt: time.Now().UTC(),
		history:   make(map[string]retainedEntry),
	}
}

// PollOnce runs a single collection cycle, scrubs logs, and updates the retained crash store.
func (s *Server) PollOnce(ctx context.Context) error {
	snap, err := s.reg.Collect(ctx, s.opts.Namespace)
	now := time.Now().UTC()

	s.mu.Lock()
	defer s.mu.Unlock()

	if err != nil && len(snap.Incidents) == 0 {
		s.lastErr = redact.Scrub(err.Error())
		if len(snap.Statuses) > 0 {
			for i := range snap.Statuses {
				snap.Statuses[i].Message = redact.Scrub(snap.Statuses[i].Message)
			}
			s.latest.Statuses = snap.Statuses
		}
		return err
	}
	s.lastErr = ""

	for i := range snap.Statuses {
		snap.Statuses[i].Message = redact.Scrub(snap.Statuses[i].Message)
	}

	// Scrub all incident fields once on ingest so served snapshots are safe for remote clients & AI.
	for i := range snap.Incidents {
		snap.Incidents[i] = export.ScrubIncident(snap.Incidents[i])
		s.history[snap.Incidents[i].ID] = retainedEntry{
			incident: snap.Incidents[i],
			lastSeen: now,
		}
	}

	// Evict entries older than Retention or beyond MaxHistory.
	cutoff := now.Add(-s.opts.Retention)
	for id, entry := range s.history {
		if entry.lastSeen.Before(cutoff) {
			delete(s.history, id)
		}
	}
	for len(s.history) > s.opts.MaxHistory {
		var oldestID string
		var oldestTime time.Time
		for id, entry := range s.history {
			if oldestID == "" || entry.lastSeen.Before(oldestTime) {
				oldestID = id
				oldestTime = entry.lastSeen
			}
		}
		delete(s.history, oldestID)
	}

	s.latest = snap
	return nil
}

// StartPolling runs an initial PollOnce asynchronously (so HTTP /healthz binds immediately)
// and then polls on every PollInterval until ctx is canceled.
func (s *Server) StartPolling(ctx context.Context) {
	runPoll := func() {
		pollCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		_ = s.PollOnce(pollCtx)
		cancel()
	}

	go func() {
		runPoll()
		ticker := time.NewTicker(s.opts.PollInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				runPoll()
			}
		}
	}()
}

// Handler returns the HTTP handler for the read-only wreckage API.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", s.handleHealthz)
	mux.HandleFunc("/api/v1/info", s.auth(s.handleInfo))
	mux.HandleFunc("/api/v1/snapshot", s.auth(s.handleSnapshot))
	mux.HandleFunc("/api/v1/namespaces", s.auth(s.handleNamespaces))
	mux.HandleFunc("/api/v1/logs", s.auth(s.handleLogs))
	return mux
}

// Run starts background polling and blocks serving HTTP until ctx is canceled.
func (s *Server) Run(ctx context.Context) error {
	pollCtx, cancelPoll := context.WithCancel(ctx)
	defer cancelPoll()
	s.StartPolling(pollCtx)

	httpSrv := &http.Server{
		Addr:              s.opts.ListenAddr,
		Handler:           s.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		if err := httpSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			errCh <- err
		}
		close(errCh)
	}()

	select {
	case <-ctx.Done():
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return httpSrv.Shutdown(shutCtx)
	case err := <-errCh:
		return err
	}
}

func (s *Server) auth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.opts.Token != "" {
			raw := r.Header.Get("Authorization")
			scheme, got, ok := strings.Cut(raw, " ")
			if !ok || !strings.EqualFold(scheme, "Bearer") || subtle.ConstantTimeCompare([]byte(got), []byte(s.opts.Token)) != 1 {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
		}
		next(w, r)
	}
}

func (s *Server) handleHealthz(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(`{"status":"ok"}`))
}

func (s *Server) handleInfo(w http.ResponseWriter, _ *http.Request) {
	s.mu.RLock()
	retained := len(s.history)
	s.mu.RUnlock()

	writeJSON(w, InfoResponse{
		Version:   s.opts.Version,
		Cluster:   s.reg.ContextInfo(),
		StartedAt: s.startedAt,
		Retained:  retained,
		PollEvery: s.opts.PollInterval.String(),
		ReadOnly:  true,
	})
}

func (s *Server) handleSnapshot(w http.ResponseWriter, r *http.Request) {
	ns := strings.TrimSpace(r.URL.Query().Get("namespace"))
	includeHistory := r.URL.Query().Get("history") != "false"

	s.mu.RLock()
	latest := s.latest
	liveSet := make(map[string]struct{}, len(latest.Incidents))
	var incidents []model.Incident
	for _, inc := range latest.Incidents {
		if ns != "" && inc.Namespace != ns {
			continue
		}
		liveSet[inc.ID] = struct{}{}
		incidents = append(incidents, inc)
	}

	if includeHistory {
		var retained []retainedEntry
		for id, entry := range s.history {
			if _, isLive := liveSet[id]; isLive {
				continue
			}
			if ns != "" && entry.incident.Namespace != ns {
				continue
			}
			retained = append(retained, entry)
		}
		sort.SliceStable(retained, func(i, j int) bool {
			if retained[i].incident.Severity != retained[j].incident.Severity {
				return retained[i].incident.Severity > retained[j].incident.Severity
			}
			if !retained[i].lastSeen.Equal(retained[j].lastSeen) {
				return retained[i].lastSeen.After(retained[j].lastSeen)
			}
			return retained[i].incident.ID < retained[j].incident.ID
		})
		for _, entry := range retained {
			// Mark retained historical crashes clearly so SREs know it was captured before pod GC.
			cp := entry.incident
			if !strings.HasPrefix(cp.Diagnosis.Headline, "[Retained]") {
				cp.Diagnosis.Headline = "[Retained] " + cp.Diagnosis.Headline
			}
			incidents = append(incidents, cp)
		}
	}
	statuses := append([]model.SourceStatus{}, latest.Statuses...)
	fetchedAt := latest.FetchedAt
	s.mu.RUnlock()

	writeJSON(w, source.Snapshot{
		Incidents: incidents,
		Statuses:  statuses,
		FetchedAt: fetchedAt,
	})
}

func (s *Server) handleNamespaces(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	ns, err := s.reg.ListNamespaces(ctx)
	if err != nil {
		http.Error(w, fmt.Sprintf("listing namespaces: %v", err), http.StatusInternalServerError)
		return
	}
	writeJSON(w, map[string][]string{"namespaces": ns})
}

func (s *Server) handleLogs(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	ns := strings.TrimSpace(q.Get("namespace"))
	pod := strings.TrimSpace(q.Get("pod"))
	if ns == "" || pod == "" {
		http.Error(w, "namespace and pod query parameters are required", http.StatusBadRequest)
		return
	}
	container := q.Get("container")
	previous := q.Get("previous") == "true"
	tail, _ := strconv.ParseInt(q.Get("tail"), 10, 64)
	if tail <= 0 {
		tail = 200
	} else if tail > maxLogTailLines {
		tail = maxLogTailLines
	}

	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	bundle, err := s.reg.FetchLogs(ctx, ns, pod, container, previous, tail)
	if err != nil && bundle.Error == "" {
		bundle.Error = err.Error()
	}
	bundle.Error = redact.Scrub(bundle.Error)
	for i := range bundle.Lines {
		bundle.Lines[i].Text = redact.Scrub(bundle.Lines[i].Text)
	}
	writeJSON(w, bundle)
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}
