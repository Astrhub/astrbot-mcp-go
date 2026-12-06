package hostd

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/Astrhub/astrbot-mcp-go/internal/logs"
	"github.com/Astrhub/astrbot-mcp-go/internal/supervisor"
)

// Client communicates with a running hostd loopback control API.
type Client struct {
	baseURL    string
	token      string
	httpClient *http.Client
}

// TokenResponse holds a freshly minted Dashboard JWT returned by POST /token.
type TokenResponse struct {
	Token    string `json:"token"`
	Username string `json:"username"`
	BaseURL  string `json:"base_url"`
}

// OutputResponse holds supervisor status and buffered stdout/stderr lines from GET /output.
type OutputResponse struct {
	Status supervisor.Status       `json:"status"`
	Lines  []supervisor.OutputLine `json:"lines"`
}

// NewClient constructs a loopback control API client for a discovered host record.
func NewClient(controlURL, controlToken string) *Client {
	return &Client{
		baseURL: strings.TrimRight(strings.TrimSpace(controlURL), "/"),
		token:   strings.TrimSpace(controlToken),
		httpClient: &http.Client{
			Timeout: 30 * time.Second,
		},
	}
}

// Status queries GET /status on the host daemon.
func (c *Client) Status(ctx context.Context) (HostStatus, error) {
	var out HostStatus
	if err := c.doJSON(ctx, http.MethodGet, "/status", nil, &out); err != nil {
		return HostStatus{}, err
	}
	return out, nil
}

// MintJWT requests a fresh full-privilege Dashboard JWT via POST /token.
func (c *Client) MintJWT(ctx context.Context) (TokenResponse, error) {
	var out TokenResponse
	if err := c.doJSON(ctx, http.MethodPost, "/token", nil, &out); err != nil {
		return TokenResponse{}, err
	}
	return out, nil
}

// Output retrieves recent stdout/stderr lines buffered by the host daemon.
func (c *Client) Output(ctx context.Context, lines int, stream string) (OutputResponse, error) {
	q := url.Values{}
	if lines > 0 {
		q.Set("lines", strconv.Itoa(lines))
	}
	if stream != "" && stream != "all" {
		q.Set("stream", stream)
	}
	var out OutputResponse
	if err := c.doJSON(ctx, http.MethodGet, "/output", q, &out); err != nil {
		return OutputResponse{}, err
	}
	return out, nil
}

// The versioned route prevents a client from starting an unbounded scan on an older host.
const fileLogsPath = "/file-logs/v2"

// FileLogs searches retained files on the supervising host rather than on the MCP client's filesystem.
func (c *Client) FileLogs(ctx context.Context, query logs.FileQuery) (logs.FileResult, error) {
	var out logs.FileResult
	body, err := json.Marshal(query)
	if err != nil {
		return out, err
	}
	err = c.request(ctx, c.httpClient, http.MethodPost, fileLogsPath, nil, bytes.NewReader(body), &out)
	return out, err
}

// Restart restarts the supervised AstrBot instance inside the host daemon.
func (c *Client) Restart(ctx context.Context) (HostStatus, error) {
	hc := &http.Client{Timeout: 120 * time.Second}
	var out HostStatus
	if err := c.request(ctx, hc, http.MethodPost, "/restart", nil, nil, &out); err != nil {
		return HostStatus{}, err
	}
	return out, nil
}

// Stop stops the supervised AstrBot instance and optionally shuts down the host daemon.
func (c *Client) Stop(ctx context.Context, shutdownHost bool) error {
	q := url.Values{}
	q.Set("shutdown_host", strconv.FormatBool(shutdownHost))
	var out map[string]any
	return c.doJSON(ctx, http.MethodPost, "/stop", q, &out)
}

func (c *Client) doJSON(ctx context.Context, method, path string, query url.Values, dst any) error {
	return c.request(ctx, c.httpClient, method, path, query, nil, dst)
}

func (c *Client) request(ctx context.Context, hc *http.Client, method, path string, query url.Values, body io.Reader, dst any) error {
	target := c.baseURL + path
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)

	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := hc.Do(req)
	if err != nil {
		return fmt.Errorf("host control %s %s: %w", method, path, err)
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode >= 400 {
		var errBody struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(raw, &errBody) == nil && errBody.Error != "" {
			return fmt.Errorf("host control %s %s (HTTP %d): %s", method, path, resp.StatusCode, errBody.Error)
		}
		return fmt.Errorf("host control %s %s returned HTTP %d: %s", method, path, resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	if dst != nil && len(raw) > 0 {
		if err := json.Unmarshal(raw, dst); err != nil {
			return fmt.Errorf("decode host control response: %w", err)
		}
	}
	return nil
}
