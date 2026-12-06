package mcpserver

import (
	"context"
	"fmt"

	"github.com/Astrhub/astrbot-mcp-go/internal/client"
	"github.com/Astrhub/astrbot-mcp-go/internal/engine"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// setTargetLocked updates the HTTP connection and publishes changed flat tools under the runtime lock.
func (r *Runtime) setTargetLocked(target client.Target) {
	previous := r.Client.Target().ToolChecks
	r.Client.SetTarget(target)
	if r.flatServer == nil {
		return
	}
	var removed []string
	for _, def := range r.Catalog.All() {
		wasVisible := previous[def.Name] == ""
		visible := target.ToolChecks[def.Name] == ""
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
	r.flatServer.AddTool(&mcp.Tool{
		Name:        def.Name,
		Description: fmt.Sprintf("[%s | min:%s] %s", def.Category, def.MinMode, def.Summary),
		InputSchema: def.InputSchema,
		Annotations: toolAnnotations(def.Risk),
	}, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		args, err := decodeArgs(req)
		if err != nil {
			return errorResult(err), nil
		}
		out, err := r.Catalog.Call(ctx, r.Gate, r.ensureBackend, def.Name, args)
		return resultOrError(out, err), nil
	})
}
