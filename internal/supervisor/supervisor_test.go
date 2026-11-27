package supervisor

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"
)

// TestHelperProcess serves as a mock AstrBot subprocess for supervisor tests.
func TestHelperProcess(t *testing.T) {
	if os.Getenv("ASTRBOT_MCP_TEST_HELPER") != "1" {
		return
	}
	mode := os.Getenv("ASTRBOT_MCP_TEST_MODE")
	if mode == "crash" {
		fmt.Fprintln(os.Stderr, "Traceback (most recent call last): ImportError: mock crash")
		os.Exit(2)
	}

	if os.Getenv("ASTRBOT_DESKTOP_MANAGED") != "1" || len(os.Getenv("ASTRBOT_DESKTOP_SESSION_SECRET")) < 32 {
		fmt.Fprintln(os.Stderr, "missing desktop managed env")
		os.Exit(3)
	}

	host := os.Getenv("DASHBOARD_HOST")
	port := os.Getenv("DASHBOARD_PORT")
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/stats/start-time", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": "ok",
			"data":   map[string]any{"start_time": time.Now().Unix()},
		})
	})
	fmt.Fprintf(os.Stdout, "mock astrbot listening on %s:%s\n", host, port)
	if err := http.ListenAndServe(host+":"+port, mux); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(0)
}

func TestSupervisorStartLockRestartStopAndCrashCapture(t *testing.T) {
	lockDir := t.TempDir()
	dataDir := t.TempDir()
	sup := New(lockDir, 200)

	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	cmdStr := fmt.Sprintf("%q -test.run=TestHelperProcess", exe)

	// 1. Crash capture test.
	_, err = sup.Start(context.Background(), StartOptions{
		Dir:            dataDir,
		Cmd:            cmdStr,
		Host:           "127.0.0.1",
		Port:           0,
		StartupTimeout: 5 * time.Second,
		ExtraEnv: map[string]string{
			"ASTRBOT_MCP_TEST_HELPER": "1",
			"ASTRBOT_MCP_TEST_MODE":   "crash",
		},
	})
	if err == nil || !strings.Contains(err.Error(), "ImportError: mock crash") {
		t.Fatalf("expected crash stderr capture, got: %v", err)
	}

	// 2. Normal start with auto port.
	res, err := sup.Start(context.Background(), StartOptions{
		Dir:            dataDir,
		Cmd:            cmdStr,
		Host:           "127.0.0.1",
		Port:           0,
		StartupTimeout: 10 * time.Second,
		ExtraEnv: map[string]string{
			"ASTRBOT_MCP_TEST_HELPER": "1",
			"ASTRBOT_MCP_TEST_MODE":   "serve",
		},
	})
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	defer func() { _ = sup.Stop(context.Background()) }()

	if res.Port == 0 || len(res.SessionSecret) != 64 {
		t.Fatalf("unexpected start result: port=%d secretLen=%d", res.Port, len(res.SessionSecret))
	}

	// 3. Second supervisor targeting the same dataDir must be rejected by lockfile.
	sup2 := New(lockDir, 200)
	if _, err := sup2.Start(context.Background(), StartOptions{
		Dir:            dataDir,
		Cmd:            cmdStr,
		Host:           "127.0.0.1",
		Port:           0,
		StartupTimeout: 5 * time.Second,
		ExtraEnv: map[string]string{
			"ASTRBOT_MCP_TEST_HELPER": "1",
			"ASTRBOT_MCP_TEST_MODE":   "serve",
		},
	}); err == nil || !strings.Contains(err.Error(), "already owns data dir") {
		t.Fatalf("expected lock conflict error, got: %v", err)
	}

	// 4. Restart produces a new PID and secret.
	restarted, err := sup.Restart(context.Background())
	if err != nil {
		t.Fatalf("Restart failed: %v", err)
	}
	if restarted.PID == res.PID || restarted.SessionSecret == res.SessionSecret {
		t.Fatalf("expected new PID and session secret after restart")
	}

	// 5. Stop releases lockfile and updates status.
	if err := sup.Stop(context.Background()); err != nil {
		t.Fatalf("Stop failed: %v", err)
	}
	if sup.Status().Running {
		t.Fatalf("expected running=false after Stop")
	}
}
