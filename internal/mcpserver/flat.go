package mcpserver

import (
	"context"
	"fmt"

	"github.com/Astrhub/astrbot-mcp-go/internal/engine"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// setConnectionLocked publishes the bound handlers and synchronizes the flat MCP registry.
func (r *Runtime) setConnectionLocked(c *connection) {
	previous := r.active.api.Target().ToolChecks
	checks := c.api.Target().ToolChecks
	r.active = c
	if r.flatServer == nil {
		return
	}
	var removed []string
	for _, def := range c.catalog.All() {
		wasVisible := previous[def.Name] == ""
		visible := checks[def.Name] == ""
		if wasVisible == visible {
			continue
		}
		if visible {
			r.addFlatTool(def)
		} else {
			removed = append(removed, def.Name)
		}
	}
	if len(removed) != 0 {
		r.flatServer.RemoveTools(removed...)
	}
}

func (r *Runtime) addFlatTool(def engine.ToolDef) {
	name := def.Name
	r.flatServer.AddTool(&mcp.Tool{
		Name:        name,
		Description: fmt.Sprintf("[%s | min:%s] %s", def.Category, def.MinMode, def.Summary),
		InputSchema: def.InputSchema,
		Annotations: toolAnnotations(def.Risk),
	}, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		args, err := decodeArgs(req)
		if err != nil {
			return errorResult(err), nil
		}
		out, err := r.callTool(ctx, name, args)
		return resultOrError(out, err), nil
	})
}
