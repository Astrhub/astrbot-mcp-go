package tools

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"strconv"
	"strings"

	"github.com/Astrhub/astrbot-mcp-go/internal/capability"
	"github.com/Astrhub/astrbot-mcp-go/internal/client"
	"github.com/Astrhub/astrbot-mcp-go/internal/engine"
	"github.com/Astrhub/astrbot-mcp-go/internal/redact"
)

const knowledgeBasesPath = "/api/v1/knowledge-bases"

func knowledgeBasePath(args map[string]any) string {
	return knowledgeBasesPath + "/" + escapeSegment(engine.ArgString(args, "kb_id", ""))
}

func knowledgePage(args map[string]any, defaultSize int) map[string]string {
	return map[string]string{
		"page":      strconv.Itoa(max(1, engine.ArgInt(args, "page", 1))),
		"page_size": strconv.Itoa(min(max(1, engine.ArgInt(args, "page_size", defaultSize)), 100)),
	}
}

func registerKnowledgeBases(cat *engine.Catalog, d *Deps) {
	kbID := map[string]any{"type": "string", "description": "Knowledge base ID from list_knowledge_bases."}
	docID := map[string]any{"type": "string", "description": "Document ID from list_knowledge_base_documents."}
	page := map[string]any{
		"page":      map[string]any{"type": "integer", "minimum": 1, "description": "One-based page number."},
		"page_size": map[string]any{"type": "integer", "minimum": 1, "maximum": 100, "description": "Items per page, capped at 100."},
	}
	cat.Register(engine.ToolDef{
		Name:            "list_knowledge_bases",
		Category:        "ops",
		Summary:         "List knowledge bases with their IDs and names (列出知识库).",
		MinMode:         capability.ModeAudit,
		Risk:            engine.RiskRead,
		RequiresBackend: true,
		InputSchema:     engine.ObjectSchema(page, nil),
		Handler: func(ctx context.Context, args map[string]any) (any, error) {
			data, err := d.Client.DoJSON(ctx, http.MethodGet, knowledgeBasesPath, knowledgePage(args, 20), nil, client.RequestOptions{})
			if err != nil {
				return nil, err
			}
			return redact.Data(data), nil
		},
	})

	documents := maps.Clone(page)
	documents["kb_id"] = kbID
	documents["search"] = map[string]any{"type": "string", "description": "Document search keyword."}
	cat.Register(engine.ToolDef{
		Name:            "list_knowledge_base_documents",
		Category:        "ops",
		Summary:         "List or search documents in a knowledge base (列出或搜索知识库文档).",
		MinMode:         capability.ModeAudit,
		Risk:            engine.RiskRead,
		RequiresBackend: true,
		InputSchema:     engine.ObjectSchema(documents, []string{"kb_id"}),
		Handler: func(ctx context.Context, args map[string]any) (any, error) {
			query := knowledgePage(args, 100)
			if search := engine.ArgString(args, "search", ""); search != "" {
				query["search"] = search
			}
			data, err := d.Client.DoJSON(ctx, http.MethodGet, knowledgeBasePath(args)+"/documents", query, nil, client.RequestOptions{})
			if err != nil {
				return nil, err
			}
			return redact.Data(data), nil
		},
	})

	chunks := maps.Clone(page)
	chunks["kb_id"] = kbID
	chunks["doc_id"] = docID
	cat.Register(engine.ToolDef{
		Name:            "list_knowledge_base_chunks",
		Category:        "ops",
		Summary:         "List chunks of one knowledge base document (查看知识库文档分块).",
		MinMode:         capability.ModeAudit,
		Risk:            engine.RiskRead,
		RequiresBackend: true,
		InputSchema:     engine.ObjectSchema(chunks, []string{"kb_id", "doc_id"}),
		Handler: func(ctx context.Context, args map[string]any) (any, error) {
			query := knowledgePage(args, 100)
			query["doc_id"] = engine.ArgString(args, "doc_id", "")
			data, err := d.Client.DoJSON(ctx, http.MethodGet, knowledgeBasePath(args)+"/chunks", query, nil, client.RequestOptions{})
			if err != nil {
				return nil, err
			}
			return redact.Data(data), nil
		},
	})

	retrieveSchema := engine.ObjectSchema(map[string]any{
		"kb_id":    kbID,
		"kb_names": map[string]any{"type": "array", "minItems": 1, "items": map[string]any{"type": "string", "minLength": 1}, "description": "Names of the knowledge bases to search, not their IDs."},
		"query":    map[string]any{"type": "string", "minLength": 1, "description": "Retrieval query."},
		"top_k":    map[string]any{"type": "integer", "minimum": 1, "description": "Maximum results (default 5)."},
	}, []string{"kb_id", "kb_names", "query"})
	cat.Register(engine.ToolDef{
		Name:            "retrieve_knowledge_base",
		Category:        "ops",
		Summary:         "Test retrieval against the named knowledge bases (测试知识库检索).",
		MinMode:         capability.ModeDev,
		Risk:            engine.RiskSafeWrite,
		RequiresBackend: true,
		InputSchema:     retrieveSchema,
		Handler: func(ctx context.Context, args map[string]any) (any, error) {
			return d.retrieveKnowledgeBase(ctx, args, retrieveSchema)
		},
	})

	cat.Register(engine.ToolDef{
		Name:            "delete_knowledge_base_document",
		Category:        "ops",
		Summary:         "Permanently delete a knowledge base document and its chunks (删除知识库文档及其分块).",
		MinMode:         capability.ModeFull,
		Risk:            engine.RiskDestructive,
		RequiresBackend: true,
		InputSchema:     engine.ObjectSchema(map[string]any{"kb_id": kbID, "doc_id": docID}, []string{"kb_id", "doc_id"}),
		Handler: func(ctx context.Context, args map[string]any) (any, error) {
			path := knowledgeBasePath(args) + "/documents/" + escapeSegment(engine.ArgString(args, "doc_id", ""))
			return d.Client.DoJSON(ctx, http.MethodDelete, path, nil, nil, client.RequestOptions{})
		},
	})

	cat.Register(engine.ToolDef{
		Name:            "delete_knowledge_base",
		Category:        "ops",
		Summary:         "Permanently delete a knowledge base and all its documents (删除整个知识库).",
		MinMode:         capability.ModeFull,
		Risk:            engine.RiskDestructive,
		RequiresBackend: true,
		InputSchema:     engine.ObjectSchema(map[string]any{"kb_id": kbID}, []string{"kb_id"}),
		Handler: func(ctx context.Context, args map[string]any) (any, error) {
			return d.Client.DoJSON(ctx, http.MethodDelete, knowledgeBasePath(args), nil, nil, client.RequestOptions{})
		},
	})
}

func (d *Deps) retrieveKnowledgeBase(ctx context.Context, args map[string]any, schema map[string]any) (any, error) {
	validation := func(message string) (any, error) {
		return nil, &engine.ValidationError{Tool: "retrieve_knowledge_base", Message: message, InputSchema: schema}
	}
	if strings.TrimSpace(engine.ArgString(args, "query", "")) == "" {
		return validation("query cannot be blank")
	}
	names, _ := args["kb_names"].([]string)
	if items, ok := args["kb_names"].([]any); ok {
		for _, item := range items {
			name, ok := item.(string)
			if !ok {
				return validation("kb_names must contain only strings")
			}
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		return validation("kb_names must contain at least one knowledge base name")
	}
	for i, name := range names {
		name = strings.TrimSpace(name)
		if name == "" {
			return validation(fmt.Sprintf("kb_names[%d] cannot be blank", i))
		}
		names[i] = name
	}
	topK := engine.ArgInt(args, "top_k", 5)
	if topK < 1 {
		return validation("top_k must be positive")
	}
	body := map[string]any{"kb_names": names, "query": strings.TrimSpace(args["query"].(string)), "top_k": topK}
	data, err := d.Client.DoJSON(ctx, http.MethodPost, knowledgeBasePath(args)+"/retrieve", nil, body, client.RequestOptions{})
	if err != nil {
		return nil, err
	}
	return redact.Data(data), nil
}
