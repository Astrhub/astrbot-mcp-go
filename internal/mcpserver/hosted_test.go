package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Astrhub/astrbot-mcp-go/internal/capability"
	"github.com/Astrhub/astrbot-mcp-go/internal/config"
	"github.com/Astrhub/astrbot-mcp-go/internal/hostd"
	"github.com/Astrhub/astrbot-mcp-go/internal/supervisor"
)

type hostedTestFixture struct {
	backend      *httptest.Server
	control      *httptest.Server
	record       hostd.Record
	startedAt    time.Time
	running      atomic.Bool
	pid          atomic.Int64
	stopCalls    atomic.Int32
	lastShutdown atomic.Value
}

func TestHostedReconnectOutputStopAndRestart(t *testing.T) {
	ctx := context.Background()
	regDir := t.TempDir()
	dataDir := t.TempDir()
	fixture := newHostedTestFixture(t, regDir, dataDir)

	cfg := config.Default()
	cfg.CacheDir = t.TempDir()
	cfg.AstrBotDir = dataDir
	cfg.AutoConnect = "lazy"
	cfg.HostRegistryDirs = []string{regDir}

	rt, err := NewRuntime(cfg, "test")
	if err != nil {
		t.Fatal(err)
	}
	out, err := rt.Connect(ctx, map[string]any{})
	if err != nil {
		t.Fatalf("auto-connect hosted instance: %v", err)
	}
	if got := out.(map[string]any)["connection_mode"]; got != ConnHosted {
		t.Fatalf("connection_mode = %v, want %v", got, ConnHosted)
	}
	if err := rt.Close(ctx); err != nil {
		t.Fatalf("Close first runtime: %v", err)
	}
	if fixture.stopCalls.Load() != 0 {
		t.Fatal("MCP Close stopped the hosted AstrBot")
	}

	rt2, err := NewRuntime(cfg, "test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rt2.ConnectHosted(ctx, map[string]any{"host_id": "test-host"}); err != nil {
		t.Fatalf("reconnect hosted instance: %v", err)
	}
	output, err := rt2.Catalog.Call(ctx, rt2.Gate, rt2.ensureBackend, "get_process_output", map[string]any{"lines": 10})
	if err != nil || !strings.Contains(fmt.Sprint(output), "hosted test output") {
		t.Fatalf("get_process_output = %v, %v", output, err)
	}
	if _, err := rt2.Stop(ctx, map[string]any{"shutdown_host": false}); err != nil {
		t.Fatalf("stop hosted AstrBot: %v", err)
	}
	if fixture.stopCalls.Load() != 1 || fixture.lastShutdown.Load() != "false" {
		t.Fatalf("unexpected hosted stop: calls=%d shutdown=%v", fixture.stopCalls.Load(), fixture.lastShutdown.Load())
	}

	rt3, err := NewRuntime(cfg, "test")
	if err != nil {
		t.Fatal(err)
	}
	out, err = rt3.ConnectHosted(ctx, map[string]any{"host_id": "test-host"})
	if err != nil {
		t.Fatalf("connect stopped hosted AstrBot: %v", err)
	}
	if reachable, _ := out.(map[string]any)["reachable"].(bool); reachable {
		t.Fatal("stopped hosted AstrBot reported reachable=true")
	}
	if _, err := rt3.Gate.SetMode(capability.ModeDev, "test hosted restart"); err != nil {
		t.Fatal(err)
	}
	if _, err := rt3.Restart(ctx, map[string]any{}); err != nil {
		t.Fatalf("restart hosted AstrBot: %v", err)
	}
	if !fixture.running.Load() || fixture.pid.Load() != 5678 {
		t.Fatalf("hosted restart state: running=%v pid=%d", fixture.running.Load(), fixture.pid.Load())
	}
	if _, err := rt3.Stop(ctx, map[string]any{"shutdown_host": true}); err != nil {
		t.Fatalf("stop hosted daemon: %v", err)
	}
	if fixture.lastShutdown.Load() != "true" {
		t.Fatalf("shutdown_host = %v, want true", fixture.lastShutdown.Load())
	}
}

func newHostedTestFixture(t *testing.T, regDir, dataDir string) *hostedTestFixture {
	t.Helper()
	fixture := &hostedTestFixture{startedAt: time.Now().UTC()}
	fixture.running.Store(true)
	fixture.pid.Store(1234)
	fixture.backend = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/stats/start-time":
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "ok", "data": map[string]any{"start_time": 1700000000}})
		case "/api/v1/stats/versions":
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "ok", "data": map[string]any{"version": "test"}})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(fixture.backend.Close)

	mux := http.NewServeMux()
	mux.HandleFunc("/status", func(w http.ResponseWriter, r *http.Request) {
		if !fixture.authorize(w, r) {
			return
		}
		_ = json.NewEncoder(w).Encode(fixture.status())
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		if !fixture.authorize(w, r) {
			return
		}
		_ = json.NewEncoder(w).Encode(hostd.TokenResponse{
			Token:    "hosted.jwt.token",
			Username: "host-admin",
			BaseURL:  fixture.backend.URL,
		})
	})
	mux.HandleFunc("/output", func(w http.ResponseWriter, r *http.Request) {
		if !fixture.authorize(w, r) {
			return
		}
		_ = json.NewEncoder(w).Encode(hostd.OutputResponse{
			Status: fixture.status().Process,
			Lines: []supervisor.OutputLine{{
				Time:   fixture.startedAt,
				Stream: "stdout",
				Text:   "hosted test output",
			}},
		})
	})
	mux.HandleFunc("/restart", func(w http.ResponseWriter, r *http.Request) {
		if !fixture.authorize(w, r) {
			return
		}
		fixture.pid.Store(5678)
		fixture.running.Store(true)
		_ = json.NewEncoder(w).Encode(fixture.status())
	})
	mux.HandleFunc("/stop", func(w http.ResponseWriter, r *http.Request) {
		if !fixture.authorize(w, r) {
			return
		}
		fixture.stopCalls.Add(1)
		fixture.lastShutdown.Store(r.URL.Query().Get("shutdown_host"))
		fixture.running.Store(false)
		_ = json.NewEncoder(w).Encode(map[string]any{"stopped": true})
	})
	fixture.control = httptest.NewServer(mux)
	t.Cleanup(fixture.control.Close)
	fixture.record = hostd.Record{
		ID:           "test-host",
		Name:         "Test host",
		HostPID:      os.Getpid(),
		ControlURL:   fixture.control.URL,
		ControlToken: "control-secret",
		AstrBotURL:   fixture.backend.URL,
		AstrBotPID:   1234,
		Dir:          dataDir,
		StartedAt:    fixture.startedAt,
	}
	if _, err := hostd.WriteRecord(regDir, fixture.record); err != nil {
		t.Fatalf("WriteRecord: %v", err)
	}
	return fixture
}

func (f *hostedTestFixture) status() hostd.HostStatus {
	return hostd.HostStatus{
		ID:         f.record.ID,
		Name:       f.record.Name,
		HostPID:    f.record.HostPID,
		ControlURL: f.control.URL,
		AstrBotURL: f.backend.URL,
		Dir:        f.record.Dir,
		StartedAt:  f.startedAt,
		Process: supervisor.Status{
			Running:   f.running.Load(),
			PID:       int(f.pid.Load()),
			BaseURL:   f.backend.URL,
			Dir:       f.record.Dir,
			StartedAt: &f.startedAt,
		},
	}
}

func (f *hostedTestFixture) authorize(w http.ResponseWriter, r *http.Request) bool {
	if r.Header.Get("Authorization") == "Bearer control-secret" {
		return true
	}
	w.WriteHeader(http.StatusUnauthorized)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": "unauthorized"})
	return false
}
