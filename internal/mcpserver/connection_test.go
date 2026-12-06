package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Astrhub/astrbot-mcp-go/internal/hostd"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func profileInstance(t *testing.T, label string, before func(*http.Request)) string {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if before != nil {
			before(r)
		}
		switch r.URL.Path {
		case "/api/v1/stats/versions":
			fmt.Fprint(w, `{"astrbot_version":"4.30.3"}`)
		case "/api/v1/stats/start-time":
			fmt.Fprint(w, `{"start_time":1234}`)
		case "/api/v1/openapi.json":
			fmt.Fprint(w, `{"openapi":"3.1.0","paths":{"/api/v1/config-profiles":{"get":{}},"/api/v1/config-routes":{"get":{}}}}`)
		case "/api/v1/config-profiles", "/api/v1/config-routes":
			fmt.Fprintf(w, `{"instance":%q}`, label)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(s.Close)
	return s.URL
}

func TestProfileReadKeepsOneInstanceAcrossReconnect(t *testing.T) {
	for _, flat := range []bool{false, true} {
		t.Run(fmt.Sprintf("flat=%t", flat), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
			defer cancel()
			reading, resume := make(chan struct{}), make(chan struct{})
			a := profileInstance(t, "A", func(r *http.Request) {
				if r.URL.Path == "/api/v1/config-profiles" {
					close(reading)
					select {
					case <-resume:
					case <-r.Context().Done():
					}
				}
			})
			b := profileInstance(t, "B", nil)
			rt := testRuntime(t)
			rt.Config.ToolExposure = "all"
			if _, err := rt.ConnectAttach(ctx, map[string]any{"url": a}); err != nil {
				t.Fatal(err)
			}
			st, ct := mcp.NewInMemoryTransports()
			ss, err := rt.BuildServer().Connect(ctx, st, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer ss.Close()
			cs, err := mcp.NewClient(&mcp.Implementation{Name: "reader", Version: "1"}, nil).Connect(ctx, ct, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer cs.Close()
			done := make(chan error, 1)
			go func() {
				name, args := "call_tool", map[string]any{"name": "list_config_profiles"}
				if flat {
					name, args = "list_config_profiles", nil
				}
				r, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
				if err == nil {
					var data map[string]map[string]string
					err = json.Unmarshal([]byte(firstText(r)), &data)
					if err == nil && (data["profiles"]["instance"] != "A" || data["routes"]["instance"] != "A") {
						err = fmt.Errorf("profiles and routes must both come from A: %v", data)
					}
				}
				done <- err
			}()
			select {
			case <-reading:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			_, err = rt.ConnectAttach(ctx, map[string]any{"url": b})
			close(resume)
			if err != nil {
				t.Fatal(err)
			}
			if err := <-done; err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestSlowConnectCannotUndoStopOrNewerConnect(t *testing.T) {
	for _, stop := range []bool{false, true} {
		t.Run(fmt.Sprintf("stop=%t", stop), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
			defer cancel()
			started, release := make(chan struct{}), make(chan struct{})
			slow := profileInstance(t, "slow", func(r *http.Request) {
				if r.URL.Path == "/api/v1/openapi.json" {
					close(started)
					select {
					case <-release:
					case <-r.Context().Done():
					}
				}
			})
			rt := testRuntime(t)
			finished := make(chan error, 1)
			go func() {
				_, err := rt.ConnectAttach(ctx, map[string]any{"url": slow, "capability_mode": "dev"})
				finished <- err
			}()
			select {
			case <-started:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			want := ""
			var err error
			if stop {
				_, err = rt.Stop(ctx, nil)
			} else {
				want = profileInstance(t, "new", nil)
				_, err = rt.ConnectAttach(ctx, map[string]any{"url": want})
			}
			close(release)
			if err != nil {
				t.Fatal(err)
			}
			if rt.Gate.Current() != "audit" {
				t.Fatal("superseded connection changed capability mode")
			}
			if err := <-finished; err == nil || rt.current().api.BaseURL() != want {
				t.Fatalf("obsolete handshake: error=%v, current=%s, want=%s", err, rt.current().api.BaseURL(), want)
			}
		})
	}
}

func TestLazyToolsShareOneHandshake(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	var handshakes atomic.Int32
	url := profileInstance(t, "A", func(r *http.Request) {
		if r.URL.Path == "/api/v1/stats/versions" {
			handshakes.Add(1)
		}
	})
	rt := testRuntime(t)
	rt.Config.URL, rt.Config.AutoConnect, rt.Config.JWT = url, "lazy", "test-session"
	rt.HostRegistry = hostd.NewRegistry(t.TempDir())
	const callers = 8
	start, done := make(chan struct{}), make(chan error, callers)
	for range callers {
		go func() {
			<-start
			_, err := rt.callTool(ctx, "list_config_profiles", nil)
			done <- err
		}()
	}
	close(start)
	for range callers {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	if got := handshakes.Load(); got != 1 {
		t.Fatalf("got %d handshakes for %d concurrent calls", got, callers)
	}
}
