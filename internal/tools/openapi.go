package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/Astrhub/astrbot-mcp-go/internal/capability"
	"github.com/Astrhub/astrbot-mcp-go/internal/client"
	"github.com/Astrhub/astrbot-mcp-go/internal/engine"
	"github.com/Astrhub/astrbot-mcp-go/internal/openapi"
	"github.com/Astrhub/astrbot-mcp-go/internal/redact"
)

func registerOpenAPI(cat *engine.Catalog, d *Deps) {
	cat.Register(engine.ToolDef{
		Name:            "search_openapi",
		Category:        "openapi",
		Summary:         "Search AstrBot official or live OpenAPI v1 documentation endpoints by keyword, tag, HTTP method, or required scope (检索官方或实时 OpenAPI 接口文档).",
		MinMode:         capability.ModeAudit,
		Risk:            engine.RiskRead,
		Aliases:         []string{"openapi-search", "docs", "api-docs", "list-endpoints"},
		Keywords:        []string{"openapi", "swagger", "endpoint", "api", "doc", "scope", "route"},
		RequiresBackend: false,
		InputSchema: engine.ObjectSchema(map[string]any{
			"query":       map[string]any{"type": "string", "description": "Keyword to match against path, operationId, summary, description, or tags."},
			"tag":         map[string]any{"type": "string", "description": "Filter by OpenAPI tag (e.g. Plugins, Chat, Logs)."},
			"method":      map[string]any{"type": "string", "enum": []string{"GET", "POST", "PUT", "PATCH", "DELETE"}, "description": "Filter by HTTP method."},
			"scope":       map[string]any{"type": "string", "description": "Filter by x-astrbot-scope (e.g. plugin, config, chat, bot, provider)."},
			"path_prefix": map[string]any{"type": "string", "description": "Filter by path prefix (e.g. /api/v1/plugins)."},
			"source":      map[string]any{"type": "string", "enum": []string{"auto", "live", "official"}, "description": "auto uses the connected instance, or official documentation when disconnected."},
			"top_k":       map[string]any{"type": "integer", "description": "Maximum endpoints to return (default 20, max 100)."},
			"refresh":     map[string]any{"type": "boolean", "description": "Force refresh cached OpenAPI spec."},
		}, nil),
		Handler: func(ctx context.Context, args map[string]any) (any, error) {
			return d.OpenAPI.Search(ctx, openapi.SearchQuery{
				Source:     engine.ArgString(args, "source", "auto"),
				Query:      engine.ArgString(args, "query", ""),
				Tag:        engine.ArgString(args, "tag", ""),
				Method:     engine.ArgString(args, "method", ""),
				Scope:      engine.ArgString(args, "scope", ""),
				PathPrefix: engine.ArgString(args, "path_prefix", ""),
				TopK:       engine.ArgInt(args, "top_k", 20),
				Refresh:    engine.ArgBool(args, "refresh", false),
			})
		},
	})

	cat.Register(engine.ToolDef{
		Name:            "get_openapi_endpoint",
		Category:        "openapi",
		Summary:         "Get full OpenAPI documentation for one method + path, including resolved $ref parameter/request/response schemas and required scopes (查看单个 OpenAPI 接口详细文档与 Schema).",
		MinMode:         capability.ModeAudit,
		Risk:            engine.RiskRead,
		Aliases:         []string{"openapi-endpoint", "endpoint-doc", "api-schema"},
		Keywords:        []string{"openapi", "schema", "ref", "parameters", "requestBody", "response"},
		RequiresBackend: false,
		InputSchema: engine.ObjectSchema(map[string]any{
			"path":         map[string]any{"type": "string", "description": "OpenAPI path, e.g. /api/v1/plugins/{plugin_id}/config."},
			"method":       map[string]any{"type": "string", "enum": []string{"GET", "POST", "PUT", "PATCH", "DELETE"}, "description": "HTTP method (optional if path only has one method)."},
			"source":       map[string]any{"type": "string", "enum": []string{"auto", "live", "official"}, "description": "Spec source (default auto)."},
			"resolve_refs": map[string]any{"type": "boolean", "description": "Inline $ref component schemas (default true)."},
			"refresh":      map[string]any{"type": "boolean", "description": "Force refresh cached OpenAPI spec."},
		}, []string{"path"}),
		Handler: func(ctx context.Context, args map[string]any) (any, error) {
			return d.OpenAPI.GetEndpoint(
				ctx,
				engine.ArgString(args, "source", "auto"),
				engine.ArgString(args, "method", ""),
				engine.ArgString(args, "path", ""),
				engine.ArgBool(args, "refresh", false),
				engine.ArgBool(args, "resolve_refs", true),
			)
		},
	})

	callSchema := engine.ObjectSchema(map[string]any{
		"method":          map[string]any{"type": "string", "enum": []string{"GET", "POST", "PUT", "PATCH", "DELETE", "HEAD"}, "description": "HTTP method."},
		"path":            map[string]any{"type": "string", "description": "Must start with /api/v1/ (e.g. /api/v1/knowledge-bases)."},
		"query":           map[string]any{"type": "object", "description": "Optional query string key/value map."},
		"body":            map[string]any{"type": "object", "description": "Optional JSON request body. Mutually exclusive with file_path."},
		"file_path":       map[string]any{"type": "string", "description": "Local file on the MCP host for a multipart POST, PUT, or PATCH (full mode)."},
		"file_field":      map[string]any{"type": "string", "description": "Multipart file field name (default file). Requires file_path."},
		"form_fields":     map[string]any{"type": "object", "additionalProperties": map[string]any{"type": "string"}, "description": "Extra multipart text fields. Requires file_path."},
		"include_secrets": map[string]any{"type": "boolean", "description": "Return unredacted response (requires full mode; default false)."},
	}, []string{"method", "path"})
	cat.Register(engine.ToolDef{
		Name:            "call_openapi",
		Category:        "openapi",
		Summary:         "Invoke an AstrBot /api/v1/* endpoint with JSON or multipart data. GET/HEAD allow audit mode. Writes require full mode (直调 /api/v1 接口或上传文件).",
		MinMode:         capability.ModeAudit,
		Risk:            engine.RiskSafeWrite,
		Aliases:         []string{"raw-api", "http-call", "api-request"},
		Keywords:        []string{"openapi", "http", "rest", "api", "v1", "call", "multipart", "upload"},
		RequiresBackend: true,
		InputSchema:     callSchema,
		Handler: func(ctx context.Context, args map[string]any) (any, error) {
			method := strings.ToUpper(engine.ArgString(args, "method", "GET"))
			path := strings.TrimSpace(engine.ArgString(args, "path", ""))
			if !strings.HasPrefix(path, "/api/v1/") {
				return nil, fmt.Errorf("call_openapi only allows /api/v1/* paths, got %q", path)
			}
			if method != http.MethodGet && method != http.MethodHead {
				if err := d.Gate.Require(capability.ModeFull, fmt.Sprintf("call_openapi(%s %s)", method, path)); err != nil {
					return nil, err
				}
			}
			includeSecrets := engine.ArgBool(args, "include_secrets", false)
			if includeSecrets {
				if err := d.Gate.Require(capability.ModeFull, "call_openapi(include_secrets=true)"); err != nil {
					return nil, err
				}
			}

			query := map[string]string{}
			for k, v := range engine.ArgMap(args, "query") {
				if number, ok := v.(json.Number); ok {
					if i, integral := engine.JSONInteger(number); integral {
						v = i
					}
				}
				if v != nil {
					query[k] = fmt.Sprint(v)
				}
			}
			var res any
			var err error
			if engine.ArgHas(args, "file_path") || engine.ArgHas(args, "file_field") || engine.ArgHas(args, "form_fields") {
				upload, validationErr := openAPIUpload(method, args)
				if validationErr != nil {
					return nil, &engine.ValidationError{Tool: "call_openapi", Message: validationErr.Error(), InputSchema: callSchema}
				}
				res, err = d.Client.UploadFile(ctx, method, path, query, upload)
			} else {
				res, err = d.Client.DoJSON(ctx, method, path, query, args["body"], client.RequestOptions{})
			}
			if err != nil {
				return nil, err
			}
			if !includeSecrets {
				res = redact.Data(res)
			}
			return res, nil
		},
	})
}

func openAPIUpload(method string, args map[string]any) (client.FileUpload, error) {
	if method != http.MethodPost && method != http.MethodPut && method != http.MethodPatch {
		return client.FileUpload{}, fmt.Errorf("multipart uploads require POST, PUT, or PATCH")
	}
	if engine.ArgHas(args, "body") {
		return client.FileUpload{}, fmt.Errorf("body cannot be combined with multipart arguments")
	}
	upload := client.FileUpload{
		Path:      engine.ArgString(args, "file_path", ""),
		FieldName: engine.ArgString(args, "file_field", "file"),
		Fields:    map[string]string{},
	}
	if upload.Path == "" {
		return client.FileUpload{}, fmt.Errorf("multipart uploads require a non-empty file_path")
	}
	for key, value := range engine.ArgMap(args, "form_fields") {
		text, ok := value.(string)
		if !ok {
			return client.FileUpload{}, fmt.Errorf("form_fields[%q] must be a string", key)
		}
		upload.Fields[key] = text
	}
	return upload, nil
}
