package client

import "github.com/Astrhub/astrbot-mcp-go/internal/auth"

// Target binds one instance's credentials, routing and catalog checks to the same connection.
type Target struct {
	BaseURL            string
	Auth               *auth.Manager
	Quart              bool
	Version            string
	ToolChecks         map[string]string
	UnavailableActions map[string]map[string]string
	CatalogWarning     string
}

// Target returns the immutable connection snapshot used for one request and its retry.
func (c *Client) Target() Target {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.target
}

// Snapshot pins multi-request reads to the same instance, including its authentication state.
func (c *Client) Snapshot() *Client {
	return &Client{target: c.Target(), timeout: c.timeout, httpClient: c.httpClient, streamHTTP: c.streamHTTP}
}

// SetTarget publishes a connection after its handshake, without changing in-flight requests.
func (c *Client) SetTarget(target Target) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.target = target
}

var quartReads = map[string]string{
	"/api/v1/stats/versions":   "/api/stat/version",
	"/api/v1/stats/start-time": "/api/stat/start-time",
	"/api/v1/stats":            "/api/stat/get",
	"/api/v1/conversations":    "/api/conversation/list",
}
