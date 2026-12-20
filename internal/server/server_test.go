package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jpenagg/wreckage/internal/config"
	"github.com/jpenagg/wreckage/internal/source"
)

func TestServerSnapshotAuthAndRemoteClientRoundTrip(t *testing.T) {
	demoReg := source.NewDemoRegistry("")
	srv := New(demoReg, Options{
		Token:        "secret-tok",
		PollInterval: time.Minute,
		Version:      "test",
	})
	if err := srv.PollOnce(context.Background()); err != nil {
		t.Fatalf("PollOnce failed: %v", err)
	}

	httpSrv := httptest.NewServer(srv.Handler())
	defer httpSrv.Close()

	// Unauthenticated request should be rejected.
	resp, err := http.Get(httpSrv.URL + "/api/v1/snapshot")
	if err != nil {
		t.Fatalf("GET failed: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 without token, got %d", resp.StatusCode)
	}

	// RemoteSource with valid Bearer token should fetch incidents, namespaces, and logs seamlessly.
	remote := source.NewRemoteSource(config.SourceConfig{
		Name: "prod-server",
		Type: "remote",
		URL:  httpSrv.URL,
		Headers: map[string]string{
			"Authorization": "Bearer secret-tok",
		},
	})

	remoteReg := source.NewRegistry(remote.ContextInfo(context.Background()), remote)
	snap, err := remoteReg.Collect(context.Background(), "")
	if err != nil {
		t.Fatalf("remote Collect failed: %v", err)
	}
	if len(snap.Incidents) < 5 {
		t.Fatalf("expected at least 5 incidents via remote server, got %d", len(snap.Incidents))
	}

	ns, err := remoteReg.ListNamespaces(context.Background())
	if err != nil || len(ns) == 0 {
		t.Fatalf("remote ListNamespaces failed: ns=%v err=%v", ns, err)
	}

	logs, err := remoteReg.FetchLogs(context.Background(), "checkout", "checkout-api-7f9b8c-x2k9p", "api", true, 50)
	if err != nil || len(logs.Lines) == 0 {
		t.Fatalf("remote FetchLogs failed: lines=%d err=%v", len(logs.Lines), err)
	}

	// Raw token without "Bearer " scheme must be rejected.
	reqRaw, _ := http.NewRequest(http.MethodGet, httpSrv.URL+"/api/v1/snapshot", nil)
	reqRaw.Header.Set("Authorization", "secret-tok")
	respRaw, err := http.DefaultClient.Do(reqRaw)
	if err != nil {
		t.Fatalf("GET with raw token failed: %v", err)
	}
	respRaw.Body.Close()
	if respRaw.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 when Bearer scheme is omitted, got %d", respRaw.StatusCode)
	}

	// Missing namespace/pod on /api/v1/logs must return 400 Bad Request.
	reqBadLogs, _ := http.NewRequest(http.MethodGet, httpSrv.URL+"/api/v1/logs", nil)
	reqBadLogs.Header.Set("Authorization", "bearer secret-tok")
	respBadLogs, err := http.DefaultClient.Do(reqBadLogs)
	if err != nil {
		t.Fatalf("GET /api/v1/logs failed: %v", err)
	}
	respBadLogs.Body.Close()
	if respBadLogs.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for missing namespace/pod (with case-insensitive bearer auth), got %d", respBadLogs.StatusCode)
	}

	// Snapshot served by server must never leak secrets in any field.
	reqSnap, _ := http.NewRequest(http.MethodGet, httpSrv.URL+"/api/v1/snapshot", nil)
	reqSnap.Header.Set("Authorization", "Bearer secret-tok")
	respSnap, err := http.DefaultClient.Do(reqSnap)
	if err != nil {
		t.Fatalf("GET snapshot failed: %v", err)
	}
	defer respSnap.Body.Close()
	var parsed source.Snapshot
	if err := json.NewDecoder(respSnap.Body).Decode(&parsed); err != nil {
		t.Fatalf("decode snapshot failed: %v", err)
	}
	rawSnap, _ := json.Marshal(parsed)
	if strings.Contains(string(rawSnap), "sk_live_") {
		t.Fatalf("secret leaked in server snapshot response")
	}
}
