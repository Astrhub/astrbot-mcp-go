package client

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestRedirectOriginPorts(t *testing.T) {
	for _, tc := range []struct {
		from, to string
		allow    bool
	}{
		{"https://example.com", "https://example.com:443", true},
		{"http://example.com:80", "http://EXAMPLE.com", true},
		{"https://[::1]:443", "https://[::1]", true},
		{"https://example.com:8443", "https://example.com", false},
		{"http://example.com:443", "https://example.com", false},
		{"https://example.com", "https://other.example.com:443", false},
	} {
		from, err := http.NewRequest(http.MethodPost, tc.from, http.NoBody)
		if err != nil {
			t.Fatal(err)
		}
		to, err := http.NewRequest(http.MethodPost, tc.to, http.NoBody)
		if err != nil {
			t.Fatal(err)
		}
		if err := checkRedirect(to, []*http.Request{from}); (err == nil) != tc.allow {
			t.Errorf("%s to %s: allow=%t, err=%v", tc.from, tc.to, tc.allow, err)
		}
	}
}

func TestMessageRedirects(t *testing.T) {
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("message reached a different origin")
	}))
	defer other.Close()

	for _, status := range []int{307, 308} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/same" {
					http.Redirect(w, r, "/destination", status)
					return
				}
				if r.URL.Path == "/destination" {
					body, err := io.ReadAll(r.Body)
					if err != nil || string(body) != `{"message":"test"}` || r.Method != http.MethodPost {
						t.Errorf("incorrect replay: %s %s, %v", r.Method, body, err)
					}
					fmt.Fprint(w, `{"status":"ok","data":"sent"}`)
					return
				}
				http.Redirect(w, r, other.URL, status)
			}))
			defer srv.Close()
			api := New(srv.URL, time.Second, nil)
			msg := map[string]any{"message": "test"}
			result, err := api.DoJSON(t.Context(), http.MethodPost, "/same", nil, msg, RequestOptions{})
			if err != nil || result != "sent" {
				t.Fatalf("same-origin redirect failed: %v, %v", result, err)
			}
			_, jsonErr := api.DoJSON(t.Context(), http.MethodPost, "/im", nil, msg, RequestOptions{Timeout: 2 * time.Second})
			streamErr := api.StreamSSE(t.Context(), http.MethodPost, "/chat", nil, msg, nil, func(SSEEvent) bool {
				t.Error("unexpected SSE event")
				return false
			})
			for _, err := range []error{jsonErr, streamErr} {
				var apiErr *APIError
				if !errors.As(err, &apiErr) || apiErr.StatusCode != status {
					t.Errorf("expected redirect error, got %v", err)
				}
			}
		})
	}
}
