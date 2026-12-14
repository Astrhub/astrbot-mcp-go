// Package client implements an authenticated HTTP and SSE client for AstrBot /api/v1.
package client

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/Astrhub/astrbot-mcp-go/internal/auth"
)

// APIError captures an HTTP or AstrBot envelope error.
type APIError struct {
	StatusCode int    `json:"status_code"`
	Message    string `json:"message"`
	Data       any    `json:"data,omitempty"`
	Path       string `json:"path,omitempty"`
}

// Error implements the error interface.
func (e *APIError) Error() string {
	if e.Path != "" {
		return fmt.Sprintf("AstrBot API %s failed (HTTP %d): %s", e.Path, e.StatusCode, e.Message)
	}
	return fmt.Sprintf("AstrBot API failed (HTTP %d): %s", e.StatusCode, e.Message)
}

// RequestOptions controls optional per-request behavior.
type RequestOptions struct {
	Headers     map[string]string
	Timeout     time.Duration
	SkipAuth    bool
	RawEnvelope bool // when true, return full response object without unwrapping data
}

// Client talks to AstrBot's native FastAPI /api/v1 endpoints with automatic JWT refresh.
type Client struct {
	mu         sync.RWMutex
	target     Target
	timeout    time.Duration
	httpClient *http.Client
	streamHTTP *http.Client
}

// New creates a Client sharing an auth.Manager.
func New(baseURL string, timeout time.Duration, authMgr *auth.Manager) *Client {
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	return &Client{
		target:  Target{BaseURL: strings.TrimRight(strings.TrimSpace(baseURL), "/"), Auth: authMgr},
		timeout: timeout,
		httpClient: &http.Client{
			Timeout:       timeout,
			CheckRedirect: checkRedirect,
		},
		streamHTTP: &http.Client{CheckRedirect: checkRedirect},
	}
}

// Requests carrying messages or files may only be replayed on the original instance.
func checkRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return fmt.Errorf("stopped after 10 redirects")
	}
	first := via[0]
	if first.Body == nil {
		return nil
	}
	if req.Method != first.Method || req.URL.Scheme != first.URL.Scheme ||
		!strings.EqualFold(req.URL.Hostname(), first.URL.Hostname()) || effectivePort(req.URL) != effectivePort(first.URL) {
		return http.ErrUseLastResponse
	}
	return nil
}

func effectivePort(u *url.URL) string {
	if port := u.Port(); port != "" {
		return port
	}
	switch u.Scheme {
	case "https":
		return "443"
	case "http":
		return "80"
	}
	return ""
}

func rejectUnfollowedRedirect(req *http.Request, resp *http.Response, path string) error {
	if req.Body == nil || resp.StatusCode < 300 || resp.StatusCode >= 400 {
		return nil
	}
	resp.Body.Close()
	return &APIError{StatusCode: resp.StatusCode, Path: path, Message: "request redirect was not followed"}
}

// BaseURL returns the configured AstrBot base URL.
func (c *Client) BaseURL() string {
	return c.Target().BaseURL
}

// HTTPClient returns the underlying HTTP client.
func (c *Client) HTTPClient() *http.Client {
	return c.httpClient
}

// DoJSON sends a JSON request and decodes/unwraps the response.
func (c *Client) DoJSON(ctx context.Context, method, path string, query map[string]string, body any, opts RequestOptions) (any, error) {
	var bodyBytes []byte
	contentType := ""
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, fmt.Errorf("marshal request body: %w", err)
		}
		bodyBytes = b
		contentType = "application/json"
	}

	status, _, raw, err := c.DoRaw(ctx, method, path, query, bodyBytes, contentType, opts)
	if err != nil {
		return nil, err
	}

	return decodeResponse(status, raw, path, opts.RawEnvelope)
}

func decodeResponse(status int, raw []byte, path string, rawEnvelope bool) (any, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		if status >= 400 {
			return nil, &APIError{StatusCode: status, Message: http.StatusText(status), Path: path}
		}
		return map[string]any{"ok": true}, nil
	}

	var decoded any
	if err := json.Unmarshal(trimmed, &decoded); err != nil {
		if status >= 400 {
			return nil, &APIError{StatusCode: status, Message: string(trimmed), Path: path}
		}
		return string(trimmed), nil
	}

	if obj, ok := decoded.(map[string]any); ok {
		if st, hasStatus := obj["status"].(string); hasStatus {
			if st == "error" || status >= 400 {
				msg, _ := obj["message"].(string)
				if strings.TrimSpace(msg) == "" {
					msg = http.StatusText(status)
				}
				return nil, &APIError{
					StatusCode: status,
					Message:    msg,
					Data:       obj["data"],
					Path:       path,
				}
			}
			if !rawEnvelope {
				if data, hasData := obj["data"]; hasData && data != nil {
					if st == "warning" {
						return map[string]any{
							"status":  st,
							"message": obj["message"],
							"data":    data,
						}, nil
					}
					return data, nil
				}
				if msg, _ := obj["message"].(string); msg != "" {
					return map[string]any{
						"status":  st,
						"message": msg,
						"data":    obj["data"],
					}, nil
				}
			}
		} else if status >= 400 {
			msg := ""
			if m, ok := obj["detail"].(string); ok {
				msg = m
			} else if m, ok := obj["message"].(string); ok {
				msg = m
			}
			if msg == "" {
				msg = http.StatusText(status)
			}
			return nil, &APIError{
				StatusCode: status,
				Message:    msg,
				Data:       obj,
				Path:       path,
			}
		}
	} else if status >= 400 {
		return nil, &APIError{
			StatusCode: status,
			Message:    http.StatusText(status),
			Data:       decoded,
			Path:       path,
		}
	}

	return decoded, nil
}

// DoRaw sends an HTTP request with automatic single-retry on 401 token refresh.
func (c *Client) DoRaw(ctx context.Context, method, path string, query map[string]string, body []byte, contentType string, opts RequestOptions) (int, http.Header, []byte, error) {
	payload := requestBody{contentType: contentType, length: int64(len(body))}
	if body != nil {
		payload.newReader = func() io.Reader { return bytes.NewReader(body) }
	}
	return c.doRaw(ctx, method, path, query, payload, opts)
}

// Each authentication attempt reads the payload from the start.
type requestBody struct {
	contentType string
	length      int64
	newReader   func() io.Reader
}

func (c *Client) doRaw(ctx context.Context, method, path string, query map[string]string, body requestBody, opts RequestOptions) (int, http.Header, []byte, error) {
	target := c.Target()
	if target.Quart {
		legacy, ok := quartReads[path]
		if !ok || method != http.MethodGet {
			return 0, nil, nil, fmt.Errorf("%s %s is unavailable on the Quart dashboard", method, path)
		}
		if path == "/api/v1/stats/versions" {
			opts.SkipAuth = false
		}
		path = legacy
	}
	fullURL, err := buildURL(target.BaseURL, path, query)
	if err != nil {
		return 0, nil, nil, err
	}

	hc := c.httpClient
	if opts.Timeout > 0 && opts.Timeout != c.timeout {
		custom := *hc
		custom.Timeout = opts.Timeout
		hc = &custom
	}
	for attempt := 0; attempt < 2; attempt++ {
		var reader io.Reader
		if body.newReader != nil {
			reader = body.newReader()
		}
		req, err := http.NewRequestWithContext(ctx, method, fullURL, reader)
		if err != nil {
			return 0, nil, nil, err
		}
		req.ContentLength = body.length
		if body.newReader != nil {
			req.GetBody = func() (io.ReadCloser, error) {
				return io.NopCloser(body.newReader()), nil
			}
		}
		if body.contentType != "" {
			req.Header.Set("Content-Type", body.contentType)
		}
		for k, v := range opts.Headers {
			req.Header.Set(k, v)
		}

		usedHeader := ""
		if !opts.SkipAuth && target.Auth != nil {
			usedHeader, err = target.Auth.ApplyToRequest(ctx, req)
			if err != nil {
				return 0, nil, nil, err
			}
		}

		resp, err := hc.Do(req)
		if err != nil {
			return 0, nil, nil, fmt.Errorf("request %s %s failed: %w", method, path, err)
		}
		if err := rejectUnfollowedRedirect(req, resp, path); err != nil {
			return 0, nil, nil, err
		}
		respBytes, readErr := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
		resp.Body.Close()
		if readErr != nil {
			return 0, nil, nil, fmt.Errorf("read response %s %s: %w", method, path, readErr)
		}

		if resp.StatusCode == http.StatusUnauthorized && attempt == 0 && !opts.SkipAuth && target.Auth != nil {
			if refreshErr := target.Auth.Refresh(ctx, usedHeader); refreshErr == nil {
				continue
			}
		}
		return resp.StatusCode, resp.Header, respBytes, nil
	}

	return 0, nil, nil, fmt.Errorf("request %s %s exhausted retries", method, path)
}

// Download fetches binary content (for example diagnostic ZIP exports).
func (c *Client) Download(ctx context.Context, path string, query map[string]string) (string, string, []byte, error) {
	status, hdr, raw, err := c.DoRaw(ctx, http.MethodGet, path, query, nil, "", RequestOptions{
		Timeout: 120 * time.Second,
	})
	if err != nil {
		return "", "", nil, err
	}
	if status >= 400 {
		msg := strings.TrimSpace(string(raw))
		var env struct {
			Message string `json:"message"`
		}
		if json.Unmarshal(raw, &env) == nil && env.Message != "" {
			msg = env.Message
		}
		if msg == "" {
			msg = http.StatusText(status)
		}
		return "", "", nil, &APIError{StatusCode: status, Message: msg, Path: path}
	}

	filename := ""
	if cd := hdr.Get("Content-Disposition"); cd != "" {
		if _, params, err := mime.ParseMediaType(cd); err == nil {
			filename = params["filename"]
		}
	}
	return filename, hdr.Get("Content-Type"), raw, nil
}

// StreamSSE opens an SSE endpoint and invokes onEvent for each decoded event.
func (c *Client) StreamSSE(ctx context.Context, method, path string, query map[string]string, body any, headers map[string]string, onEvent func(SSEEvent) bool) error {
	target := c.Target()
	if target.Quart {
		return fmt.Errorf("SSE tools are unavailable on the Quart dashboard")
	}
	fullURL, err := buildURL(target.BaseURL, path, query)
	if err != nil {
		return err
	}
	var bodyBytes []byte
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("marshal SSE body: %w", err)
		}
		bodyBytes = b
	}

	for attempt := 0; attempt < 2; attempt++ {
		var reader io.Reader
		if bodyBytes != nil {
			reader = bytes.NewReader(bodyBytes)
		}
		req, err := http.NewRequestWithContext(ctx, method, fullURL, reader)
		if err != nil {
			return err
		}
		req.Header.Set("Accept", "text/event-stream")
		if bodyBytes != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		for k, v := range headers {
			req.Header.Set(k, v)
		}

		usedHeader := ""
		if target.Auth != nil {
			usedHeader, err = target.Auth.ApplyToRequest(ctx, req)
			if err != nil {
				return err
			}
		}

		resp, err := c.streamHTTP.Do(req)
		if err != nil {
			return fmt.Errorf("SSE %s %s failed: %w", method, path, err)
		}
		if err := rejectUnfollowedRedirect(req, resp, path); err != nil {
			return err
		}

		if resp.StatusCode == http.StatusUnauthorized && attempt == 0 && target.Auth != nil {
			io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			if refreshErr := target.Auth.Refresh(ctx, usedHeader); refreshErr == nil {
				continue
			}
		}

		if resp.StatusCode >= 400 {
			raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
			resp.Body.Close()
			msg := strings.TrimSpace(string(raw))
			var env struct {
				Message string `json:"message"`
			}
			if json.Unmarshal(raw, &env) == nil && env.Message != "" {
				msg = env.Message
			}
			if msg == "" {
				msg = http.StatusText(resp.StatusCode)
			}
			return &APIError{StatusCode: resp.StatusCode, Message: msg, Path: path}
		}

		// AstrBot sometimes returns HTTP 200 JSON error on /api/v1/chat validation failures.
		ct := strings.ToLower(resp.Header.Get("Content-Type"))
		if strings.Contains(ct, "application/json") {
			raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
			resp.Body.Close()
			var env struct {
				Status  string `json:"status"`
				Message string `json:"message"`
				Data    any    `json:"data"`
			}
			if json.Unmarshal(raw, &env) == nil && env.Status == "error" {
				return &APIError{StatusCode: resp.StatusCode, Message: env.Message, Data: env.Data, Path: path}
			}
			onEvent(SSEEvent{Event: "json", Data: string(raw)})
			return nil
		}

		readErr := ReadSSE(ctx, resp.Body, onEvent)
		resp.Body.Close()
		return readErr
	}

	return fmt.Errorf("SSE %s %s exhausted retries", method, path)
}

func buildURL(base, path string, query map[string]string) (string, error) {
	if base == "" {
		return "", fmt.Errorf("no AstrBot instance connected; call start_astrbot or connect_astrbot first")
	}
	if !strings.HasPrefix(path, "http://") && !strings.HasPrefix(path, "https://") {
		if !strings.HasPrefix(path, "/") {
			path = "/" + path
		}
		path = base + path
	}
	u, err := url.Parse(path)
	if err != nil {
		return "", fmt.Errorf("invalid URL %q: %w", path, err)
	}
	if len(query) > 0 {
		q := u.Query()
		for k, v := range query {
			q.Set(k, v)
		}
		u.RawQuery = q.Encode()
	}
	return u.String(), nil
}
