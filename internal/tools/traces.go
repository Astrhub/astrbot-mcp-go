package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strconv"

	"github.com/Astrhub/astrbot-mcp-go/internal/client"
	"github.com/Astrhub/astrbot-mcp-go/internal/engine"
)

const modelPageLimit = 10

var traceIDPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)

type traceModel struct {
	Provider string `json:"provider_id,omitempty"`
	Model    string `json:"model,omitempty"`
}

func listTraces(ctx context.Context, api *client.Client, args map[string]any) (any, error) {
	model := engine.ArgString(args, "model", "")
	provider := engine.ArgString(args, "provider_id", "")
	filtered := model != "" || provider != ""
	enrich := filtered || engine.ArgBool(args, "include_model", true)
	limit := min(max(engine.ArgInt(args, "limit", 30), 1), 100)
	if enrich {
		limit = min(limit, modelPageLimit)
	}
	page := max(engine.ArgInt(args, "page", 1), 1)
	query := map[string]string{
		"page":  strconv.Itoa(page),
		"limit": strconv.Itoa(limit),
	}
	for _, key := range []string{"query", "cursor"} {
		if value := engine.ArgString(args, key, ""); value != "" {
			query[key] = value
		}
	}
	if page != 1 && query["cursor"] != "" {
		return nil, fmt.Errorf("a trace cursor requires page 1")
	}
	for _, flag := range []string{"models", "plugins", "errors"} {
		if engine.ArgBool(args, flag, false) {
			query[flag] = "true"
		}
	}
	if filtered {
		query["models"] = "true"
	}
	raw, err := api.DoJSON(ctx, http.MethodGet, "/api/v1/trace/history", query, nil, client.RequestOptions{})
	if err != nil {
		return nil, err
	}
	history, _ := raw.(map[string]any)
	rows, ok := history["traces"].([]any)
	if !ok || len(rows) > limit {
		return nil, fmt.Errorf("invalid trace history page")
	}
	if enrich {
		matches := make([]any, 0, len(rows))
		unattributed := 0
		for _, item := range rows {
			row, ok := item.(map[string]any)
			if !ok {
				return nil, fmt.Errorf("invalid trace summary")
			}
			models, err := traceAttributions(ctx, api, row)
			if err != nil {
				if ctx.Err() != nil || filtered {
					return nil, err
				}
				row["model_lookup_error"] = err.Error()
			}
			if len(models) > 0 {
				row["models_used"] = models
			} else if row["has_models"] == true {
				unattributed++
			}
			if len(models) == 1 {
				row["provider_id"], row["model"] = models[0].Provider, models[0].Model
			}
			if !filtered || slices.ContainsFunc(models, func(m traceModel) bool {
				return (model == "" || m.Model == model) && (provider == "" || m.Provider == provider)
			}) {
				matches = append(matches, row)
			}
		}
		history["traces"], history["unattributed_count"] = matches, unattributed
		if filtered {
			history["candidate_total"] = history["total"]
			delete(history, "total")
		}
		history["scanned_count"], history["returned_count"] = len(rows), len(matches)
	}
	history["page_size"] = limit
	settings, err := api.DoJSON(ctx, http.MethodGet, "/api/v1/trace/settings", nil, nil, client.RequestOptions{})
	result := map[string]any{"history": history, "settings": settings}
	if err != nil {
		result["settings_error"] = err.Error()
	}
	return result, nil
}

func traceAttributions(ctx context.Context, api *client.Client, row map[string]any) ([]traceModel, error) {
	if m := modelFields(row); m != (traceModel{}) {
		return []traceModel{m}, nil
	}
	if m := attributedModel(row); m != (traceModel{}) {
		return []traceModel{m}, nil
	}
	if row["has_models"] != true {
		return nil, nil
	}
	id, _ := row["trace_id"].(string)
	if !traceIDPattern.MatchString(id) {
		return nil, fmt.Errorf("invalid trace ID in history page")
	}
	raw, err := api.DoJSON(ctx, http.MethodGet, "/api/v1/trace/"+id, nil, nil, client.RequestOptions{})
	if err != nil {
		return nil, fmt.Errorf("read model attribution for trace %s: %w", id, err)
	}
	detail, _ := raw.(map[string]any)
	spans, ok := detail["spans"].([]any)
	if !ok {
		return nil, fmt.Errorf("invalid trace detail for %s", id)
	}
	var models []traceModel
	collect := func(node map[string]any) {
		if m := attributedModel(node); m != (traceModel{}) && !slices.Contains(models, m) {
			models = append(models, m)
		}
	}
	for _, item := range spans {
		span, _ := item.(map[string]any)
		collect(span)
		events, _ := span["events"].([]any)
		for _, item := range events {
			event, _ := item.(map[string]any)
			collect(event)
		}
	}
	return models, nil
}

func attributedModel(node map[string]any) traceModel {
	attrs, _ := node["attributes"].(map[string]any)
	value := attrs["astrbot.chat_provider"]
	if value == nil {
		nested, _ := attrs["astrbot"].(map[string]any)
		value = nested["chat_provider"]
	}
	provider, _ := value.(map[string]any)
	if encoded, ok := value.(string); ok {
		if json.Unmarshal([]byte(encoded), &provider) != nil {
			return traceModel{}
		}
	}
	m := modelFields(provider)
	if m.Provider == "" {
		m.Provider, _ = provider["id"].(string)
	}
	return m
}

func modelFields(obj map[string]any) traceModel {
	provider, _ := obj["provider_id"].(string)
	model, _ := obj["model"].(string)
	return traceModel{Provider: provider, Model: model}
}
