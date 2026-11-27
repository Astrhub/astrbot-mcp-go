package hostd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/Astrhub/astrbot-mcp-go/internal/auth"
	"github.com/Astrhub/astrbot-mcp-go/internal/supervisor"
)

// TestHelperProcess serves as a mock AstrBot subprocess for hostd tests.
func TestHelperProcess(t *testing.T) {
	if os.Getenv("ASTRBOT_MCP_TEST_HELPER") != "1" {
		return
	}
	secret := os.Getenv("ASTRBOT_DESKTOP_SESSION_SECRET")
	if os.Getenv("ASTRBOT_DESKTOP_MANAGED") != "1" || len(secret) < 32 {
		fmt.Fprintln(os.Stderr, "missing desktop managed env")
		os.Exit(3)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/stats/start-time", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": "ok",
			"data":   map[string]any{"start_time": time.Now().Unix()},
		})
	})
	mux.HandleFunc("/api/v1/auth/desktop-session", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(auth.DesktopSessionHeader) != secret {
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "error", "message": "invalid secret"})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": "ok",
			"data":   map[string]any{"token": "hostd-test-token", "username": "host-admin"},
		})
	})

	host := os.Getenv("DASHBOARD_HOST")
	port := os.Getenv("DASHBOARD_PORT")
	fmt.Fprintf(os.Stdout, "mock astrbot listening on %s:%s\n", host, port)
	if err := http.ListenAndServe(host+":"+port, mux); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(0)
}

func TestServerClientRegistryRestartAndShutdown(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	regDir := t.TempDir()
	dataDir := t.TempDir()
	srv, err := Start(context.Background(), RunOptions{
		ID:          "test-host",
		Name:        "Test host",
		RegistryDir: regDir,
		LockDir:     t.TempDir(),
		BufferLines: 200,
		StartOpts:   supervisorStartOptionsForTest(exe, dataDir),
	})
	if err != nil {
		t.Fatalf("Start hostd: %v", err)
	}
	defer func() { _ = srv.Shutdown(context.Background()) }()
	runDone := make(chan error, 1)
	go func() { runDone <- srv.Run(context.Background()) }()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	registry := NewRegistry(regDir)
	rec, info, err := registry.Find(ctx, "test-host")
	if err != nil {
		t.Fatalf("Find registered host: %v", err)
	}
	if !info.Running || rec.ControlToken == "" {
		t.Fatalf("unexpected host record: %+v", info)
	}
	if runtime.GOOS != "windows" {
		st, err := os.Stat(rec.RegistryPath)
		if err != nil {
			t.Fatalf("stat registry record: %v", err)
		}
		if st.Mode().Perm() != 0o600 {
			t.Fatalf("registry mode = %o, want 600", st.Mode().Perm())
		}
	}
	publicJSON, _ := json.Marshal(info)
	if strings.Contains(string(publicJSON), rec.ControlToken) {
		t.Fatal("public host info leaked the control token")
	}

	if _, err := NewClient(rec.ControlURL, "wrong-token").Status(ctx); err == nil || !strings.Contains(err.Error(), "401") {
		t.Fatalf("expected control API 401, got %v", err)
	}
	client := NewClient(rec.ControlURL, rec.ControlToken)
	status, err := client.Status(ctx)
	if err != nil || !status.Process.Running {
		t.Fatalf("Status = %+v, %v", status, err)
	}
	token, err := client.MintJWT(ctx)
	if err != nil || token.Token != "hostd-test-token" || token.Username != "host-admin" {
		t.Fatalf("MintJWT = %+v, %v", token, err)
	}
	out, err := client.Output(ctx, 100, "all")
	if err != nil || !strings.Contains(fmt.Sprint(out.Lines), "mock astrbot listening") {
		t.Fatalf("Output = %+v, %v", out, err)
	}

	oldPID := status.Process.PID
	status, err = client.Restart(ctx)
	if err != nil || !status.Process.Running || status.Process.PID == oldPID {
		t.Fatalf("Restart = %+v, %v", status, err)
	}
	if err := client.Stop(ctx, false); err != nil {
		t.Fatalf("Stop without host shutdown: %v", err)
	}
	status, err = client.Status(ctx)
	if err != nil || status.Process.Running {
		t.Fatalf("host should remain reachable after AstrBot stops: %+v, %v", status, err)
	}
	out, err = client.Output(ctx, 100, "all")
	if err != nil || len(out.Lines) == 0 {
		t.Fatalf("output should survive AstrBot stop: %+v, %v", out, err)
	}
	if _, err := client.Restart(ctx); err != nil {
		t.Fatalf("restart after stop: %v", err)
	}

	if err := client.Stop(ctx, true); err != nil {
		t.Fatalf("Stop with host shutdown: %v", err)
	}
	select {
	case err := <-runDone:
		if err != nil {
			t.Fatalf("Run returned error: %v", err)
		}
	case <-ctx.Done():
		t.Fatal("host daemon did not shut down")
	}
	if _, _, err := registry.Find(context.Background(), "test-host"); !errors.Is(err, ErrNoHosts) {
		t.Fatalf("registry should remove stopped host, got %v", err)
	}
}

func supervisorStartOptionsForTest(exe, dataDir string) supervisor.StartOptions {
	return supervisor.StartOptions{
		Dir:            dataDir,
		Cmd:            fmt.Sprintf("%q -test.run=TestHelperProcess", exe),
		Host:           "127.0.0.1",
		Port:           0,
		StartupTimeout: 10 * time.Second,
		ExtraEnv: map[string]string{
			"ASTRBOT_MCP_TEST_HELPER": "1",
		},
	}
}
