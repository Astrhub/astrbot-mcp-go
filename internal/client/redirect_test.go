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
