package server

import (
	"context"
	"net/http"
	"net/http/httptest"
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
}
