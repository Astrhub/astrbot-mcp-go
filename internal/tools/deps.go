// Package tools registers AstrBot observability, plugin, chat, ops, and OpenAPI domain tools.
package tools

import (
	"context"
	"net/url"

	"github.com/Astrhub/astrbot-mcp-go/internal/capability"
	"github.com/Astrhub/astrbot-mcp-go/internal/client"
	"github.com/Astrhub/astrbot-mcp-go/internal/config"
	"github.com/Astrhub/astrbot-mcp-go/internal/engine"
	"github.com/Astrhub/astrbot-mcp-go/internal/hostd"
	"github.com/Astrhub/astrbot-mcp-go/internal/logs"
	"github.com/Astrhub/astrbot-mcp-go/internal/openapi"
)

// ProcessOutput reads output from the process associated with a tool catalog.
type ProcessOutput func(ctx context.Context, lines int, stream string) (hostd.OutputResponse, error)

// Deps bundles shared runtime dependencies for all domain tools.
type Deps struct {
	Config       *config.Config
	Gate         *capability.Gate
	Client       *client.Client
	Output       ProcessOutput
	OutputSource string
	FileLogs     func(context.Context, logs.FileQuery) (logs.FileResult, error)
	OpenAPI      *openapi.Store
}

// RegisterAll registers all domain tools into the searchable catalog.
func RegisterAll(cat *engine.Catalog, d *Deps) {
	registerObservability(cat, d)
	registerPlugins(cat, d)
	registerChat(cat, d)
	registerOps(cat, d)
	registerOpenAPI(cat, d)
}

func escapeSegment(s string) string {
	return url.PathEscape(s)
}
