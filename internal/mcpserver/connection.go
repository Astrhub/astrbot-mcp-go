package mcpserver

import (
	"context"
	"fmt"
	"time"

	"github.com/Astrhub/astrbot-mcp-go/internal/client"
	"github.com/Astrhub/astrbot-mcp-go/internal/engine"
	"github.com/Astrhub/astrbot-mcp-go/internal/hostd"
	"github.com/Astrhub/astrbot-mcp-go/internal/logs"
	"github.com/Astrhub/astrbot-mcp-go/internal/openapi"
	"github.com/Astrhub/astrbot-mcp-go/internal/tools"
)

// A connection owns its handlers, authentication, OpenAPI cache and process output source.
type connection struct {
	mode    ConnectionMode
	api     *client.Client
	host    *hostd.Client
	docs    *openapi.Store
	catalog *engine.Catalog
	output  tools.ProcessOutput
}

func (r *Runtime) bindConnection(api *client.Client, mode ConnectionMode, host *hostd.Client) *connection {
	cfg := &r.Config
	c := &connection{mode: mode, api: api, host: host, catalog: engine.NewCatalog()}
	c.docs = openapi.NewStore(api, cfg.OpenAPIDocURL, cfg.CacheDir, time.Duration(cfg.OpenAPICacheTTL)*time.Second)
	c.catalog.InstanceChecks = func() map[string]string { return api.Target().ToolChecks }
	source := ""
	var fileLogs func(context.Context, logs.FileQuery) (logs.FileResult, error)
	switch mode {
	case ConnHosted:
		source, c.output = "hosted_process_output", host.Output
		fileLogs = host.FileLogs
	case ConnManaged, ConnNone:
		source = "managed_process_output"
		var started *time.Time
		if mode == ConnManaged {
			started = r.Supervisor.Status().StartedAt
			fileLogs = r.Supervisor.LogFiles().Search
		}
		c.output = func(_ context.Context, n int, _ string) (hostd.OutputResponse, error) {
			status, lines, err := r.Supervisor.ReadOutput(started, n)
			return hostd.OutputResponse{Status: status, Lines: lines}, err
		}
	}
	tools.RegisterAll(c.catalog, &tools.Deps{
		Config: cfg, Gate: r.Gate, Client: api, OpenAPI: c.docs, Output: c.output, OutputSource: source,
		FileLogs: fileLogs,
	})
	return c
}

func (r *Runtime) current() *connection {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.active
}

func (r *Runtime) callTool(ctx context.Context, name string, args map[string]any) (any, error) {
	c := r.current()
	if c.api.BaseURL() != "" {
		return c.catalog.Call(ctx, r.Gate, nil, name, args)
	}
	return c.catalog.Call(ctx, r.Gate, r.loadCatalog, name, args)
}

func (r *Runtime) loadCatalog(ctx context.Context) (*engine.Catalog, error) {
	_, c, err := r.change(ctx, true, "", nil, func(ctx context.Context, _ map[string]any) (any, error) {
		return r.autoConnect(ctx, "lazy")
	})
	if err != nil {
		return nil, err
	}
	if c.api.BaseURL() == "" {
		return nil, fmt.Errorf("AstrBot was disconnected before the tool could run")
	}
	return c.catalog, nil
}
