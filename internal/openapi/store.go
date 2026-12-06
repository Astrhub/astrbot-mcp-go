// Package openapi loads, caches, searches, and expands AstrBot OpenAPI v1 documents.
package openapi

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/Astrhub/astrbot-mcp-go/internal/client"
)

// Endpoint summarizes one OpenAPI operation.
type Endpoint struct {
	Method          string         `json:"method"`
	Path            string         `json:"path"`
	OperationID     string         `json:"operation_id,omitempty"`
	Summary         string         `json:"summary,omitempty"`
	Description     string         `json:"description,omitempty"`
	Tags            []string       `json:"tags,omitempty"`
	Scope           string         `json:"scope,omitempty"`
	SensitiveScopes []string       `json:"sensitive_scopes,omitempty"`
	Deprecated      bool           `json:"deprecated,omitempty"`
	RawOperation    map[string]any `json:"-"`
}

// EndpointHit is a scored OpenAPI search result.
type EndpointHit struct {
	Method          string   `json:"method"`
	Path            string   `json:"path"`
	OperationID     string   `json:"operation_id,omitempty"`
	Summary         string   `json:"summary,omitempty"`
	Tags            []string `json:"tags,omitempty"`
	Scope           string   `json:"scope,omitempty"`
	SensitiveScopes []string `json:"sensitive_scopes,omitempty"`
	Deprecated      bool     `json:"deprecated,omitempty"`
	Score           int      `json:"score"`
}

// SearchQuery filters OpenAPI endpoints.
type SearchQuery struct {
	Source     string // auto | live | official
	Query      string
	Tag        string
	Method     string
	Scope      string
	PathPrefix string
	TopK       int
	Refresh    bool
}

// SearchResult is returned by Store.Search.
type SearchResult struct {
	Source         string        `json:"source"`
	SpecTitle      string        `json:"spec_title,omitempty"`
	SpecVersion    string        `json:"spec_version,omitempty"`
	OpenAPIVersion string        `json:"openapi_version,omitempty"`
	TotalEndpoints int           `json:"total_endpoints"`
	MatchedCount   int           `json:"matched_count"`
	Tags           []string      `json:"available_tags,omitempty"`
	Results        []EndpointHit `json:"results"`
}

// EndpointDetail holds full expanded OpenAPI documentation for one method + path.
type EndpointDetail struct {
	Source          string   `json:"source"`
	Method          string   `json:"method"`
	Path            string   `json:"path"`
	OperationID     string   `json:"operation_id,omitempty"`
	Summary         string   `json:"summary,omitempty"`
	Description     string   `json:"description,omitempty"`
	Tags            []string `json:"tags,omitempty"`
	Scope           string   `json:"scope,omitempty"`
	SensitiveScopes []string `json:"sensitive_scopes,omitempty"`
	Deprecated      bool     `json:"deprecated,omitempty"`
	Parameters      any      `json:"parameters,omitempty"`
	RequestBody     any      `json:"request_body,omitempty"`
	Responses       any      `json:"responses,omitempty"`
}

type cachedSpec struct {
	sourceLabel string
	fetchedAt   time.Time
	raw         map[string]any
	title       string
	version     string
	openapiVer  string
	endpoints   []Endpoint
	tags        []string
}

// Store loads, caches, searches, and expands AstrBot OpenAPI documents from live instances or official docs.
type Store struct {
	apiClient  *client.Client
	httpClient *http.Client
	docURL     string
	cacheDir   string
	ttl        time.Duration

	mu    sync.RWMutex
	cache map[string]*cachedSpec
}

// NewStore creates an OpenAPI store backed by an optional live client and official doc URL/path.
func NewStore(apiClient *client.Client, docURL, cacheDir string, ttl time.Duration) *Store {
	if ttl <= 0 {
		ttl = time.Hour
	}
	return &Store{
		apiClient:  apiClient,
		httpClient: &http.Client{Timeout: 30 * time.Second},
		docURL:     strings.TrimSpace(docURL),
		cacheDir:   cacheDir,
		ttl:        ttl,
		cache:      make(map[string]*cachedSpec),
	}
}

// Search queries OpenAPI endpoints across live or official documentation.
func (s *Store) Search(ctx context.Context, q SearchQuery) (SearchResult, error) {
	spec, err := s.loadSpec(ctx, q.Source, q.Refresh)
	if err != nil {
		return SearchResult{}, err
	}

	topK := q.TopK
	if topK <= 0 {
		topK = 20
	}
	if topK > 100 {
		topK = 100
	}

	methodFilter := strings.ToUpper(strings.TrimSpace(q.Method))
	tagFilter := strings.ToLower(strings.TrimSpace(q.Tag))
	scopeFilter := strings.ToLower(strings.TrimSpace(q.Scope))
	prefixFilter := strings.TrimSpace(q.PathPrefix)
	queryText := strings.TrimSpace(q.Query)
	tokens := tokenize(queryText)

	var hits []EndpointHit
	for _, ep := range spec.endpoints {
		if methodFilter != "" && ep.Method != methodFilter {
			continue
		}
		if prefixFilter != "" && !strings.HasPrefix(ep.Path, prefixFilter) {
			continue
		}
		if scopeFilter != "" && strings.ToLower(ep.Scope) != scopeFilter {
			continue
		}
		if tagFilter != "" && !containsTag(ep.Tags, tagFilter) {
			continue
		}

		score := 1
		if queryText != "" {
			score = scoreEndpoint(ep, queryText, tokens)
			if score <= 0 {
				continue
			}
		}
		hits = append(hits, EndpointHit{
			Method:          ep.Method,
			Path:            ep.Path,
			OperationID:     ep.OperationID,
			Summary:         ep.Summary,
			Tags:            ep.Tags,
			Scope:           ep.Scope,
			SensitiveScopes: ep.SensitiveScopes,
			Deprecated:      ep.Deprecated,
			Score:           score,
		})
	}

	sort.SliceStable(hits, func(i, j int) bool {
		if hits[i].Score != hits[j].Score {
			return hits[i].Score > hits[j].Score
		}
		if hits[i].Path != hits[j].Path {
			return hits[i].Path < hits[j].Path
		}
		return hits[i].Method < hits[j].Method
	})

	totalMatched := len(hits)
	if len(hits) > topK {
		hits = hits[:topK]
	}

	return SearchResult{
		Source:         spec.sourceLabel,
		SpecTitle:      spec.title,
		SpecVersion:    spec.version,
		OpenAPIVersion: spec.openapiVer,
		TotalEndpoints: len(spec.endpoints),
		MatchedCount:   totalMatched,
		Tags:           spec.tags,
		Results:        hits,
	}, nil
}

// GetEndpoint returns full documentation and expanded schemas for a single OpenAPI endpoint.
func (s *Store) GetEndpoint(ctx context.Context, source, method, path string, refresh, resolveRefs bool) (EndpointDetail, error) {
	spec, err := s.loadSpec(ctx, source, refresh)
	if err != nil {
		return EndpointDetail{}, err
	}

	wantMethod := strings.ToUpper(strings.TrimSpace(method))
	wantPath := normalizeAPIPath(path)

	var matched *Endpoint
	var closePaths []string
	for i := range spec.endpoints {
		ep := &spec.endpoints[i]
		epPath := normalizeAPIPath(ep.Path)
		if epPath == wantPath {
			if wantMethod == "" || ep.Method == wantMethod {
				matched = ep
				break
			}
			closePaths = append(closePaths, ep.Method+" "+ep.Path)
		} else if wantPath != "" && strings.Contains(strings.ToLower(epPath), strings.ToLower(wantPath)) {
			if len(closePaths) < 8 {
				closePaths = append(closePaths, ep.Method+" "+ep.Path)
			}
		}
	}

	if matched == nil {
		if len(closePaths) > 0 {
			return EndpointDetail{}, fmt.Errorf("endpoint %s %s not found in %s; similar endpoints: %s", wantMethod, path, spec.sourceLabel, strings.Join(closePaths, ", "))
		}
		return EndpointDetail{}, fmt.Errorf("endpoint %s %s not found in %s", wantMethod, path, spec.sourceLabel)
	}

	params := matched.RawOperation["parameters"]
	reqBody := matched.RawOperation["requestBody"]
	responses := matched.RawOperation["responses"]
	if resolveRefs {
		params = resolveRefValue(spec.raw, params, 0, map[string]bool{})
		reqBody = resolveRefValue(spec.raw, reqBody, 0, map[string]bool{})
		responses = resolveRefValue(spec.raw, responses, 0, map[string]bool{})
	}

	return EndpointDetail{
		Source:          spec.sourceLabel,
		Method:          matched.Method,
		Path:            matched.Path,
		OperationID:     matched.OperationID,
		Summary:         matched.Summary,
		Description:     matched.Description,
		Tags:            matched.Tags,
		Scope:           matched.Scope,
		SensitiveScopes: matched.SensitiveScopes,
		Deprecated:      matched.Deprecated,
		Parameters:      params,
		RequestBody:     reqBody,
		Responses:       responses,
	}, nil
}

func (s *Store) loadSpec(ctx context.Context, source string, refresh bool) (*cachedSpec, error) {
	mode := strings.ToLower(strings.TrimSpace(source))
	if mode == "" {
		mode = "auto"
	}

	switch mode {
	case "live":
		return s.loadLive(ctx, refresh)
	case "official":
		return s.loadOfficial(ctx, refresh)
	case "auto":
		if s.apiClient != nil && s.apiClient.BaseURL() != "" {
			return s.loadLive(ctx, refresh)
		}
		return s.loadOfficial(ctx, refresh)
	default:
		return nil, fmt.Errorf("invalid OpenAPI source %q: must be auto, live, or official", source)
	}
}

func (s *Store) loadLive(ctx context.Context, refresh bool) (*cachedSpec, error) {
	return s.loadInstance(ctx, s.apiClient, refresh)
}

func (s *Store) loadInstance(ctx context.Context, api *client.Client, refresh bool) (*cachedSpec, error) {
	if api == nil || api.BaseURL() == "" {
		return nil, fmt.Errorf("no connected AstrBot instance for live OpenAPI spec")
	}
	api = api.Snapshot()
	target := api.Target()
	if target.Quart {
		return nil, fmt.Errorf("the Quart dashboard has no live OpenAPI document; source=official is a reference for newer versions")
	}
	baseURL := target.BaseURL
	cacheKey := "live:" + baseURL + ":" + target.Version
	if !refresh {
		if spec := s.getCached(cacheKey); spec != nil {
			return spec, nil
		}
	}

	status, _, rawBytes, err := api.DoRaw(ctx, http.MethodGet, "/api/v1/openapi.json", nil, nil, "", client.RequestOptions{
		SkipAuth: true,
		Timeout:  15 * time.Second,
	})
	if err != nil {
		return nil, fmt.Errorf("fetch live OpenAPI spec: %w", err)
	}
	if status >= 400 {
		return nil, fmt.Errorf("live OpenAPI endpoint returned HTTP %d", status)
	}
	spec, err := parseSpec(rawBytes, "live ("+baseURL+"/api/v1/openapi.json)")
	if err != nil {
		return nil, err
	}
	s.putCached(cacheKey, spec)
	return spec, nil
}

// LiveOperations reads fresh method, path and required query contracts from the actual instance.
func (s *Store) LiveOperations(ctx context.Context, api *client.Client) (map[string][]string, error) {
	spec, err := s.loadInstance(ctx, api, true)
	if err != nil {
		return nil, err
	}
	if spec.openapiVer == "" || len(spec.endpoints) == 0 {
		return nil, fmt.Errorf("instance did not return an OpenAPI document with operations")
	}
	paths, _ := spec.raw["paths"].(map[string]any)
	ops := make(map[string][]string, len(spec.endpoints))
	for _, ep := range spec.endpoints {
		item, _ := paths[ep.Path].(map[string]any)
		required := map[string]bool{}
		for _, params := range []any{item["parameters"], ep.RawOperation["parameters"]} {
			entries, _ := params.([]any)
			for _, entry := range entries {
				param, _ := entry.(map[string]any)
				if ref, ok := param["$ref"].(string); ok {
					resolved, _ := lookupJSONPointer(spec.raw, ref)
					param, _ = resolved.(map[string]any)
				}
				if param["in"] == "query" {
					required[asString(param["name"])] = asBool(param["required"])
				}
			}
		}
		var names []string
		for name, needed := range required {
			if needed {
				names = append(names, name)
			}
		}
		sort.Strings(names)
		ops[ep.Method+" "+ep.Path] = names
	}
	return ops, nil
}

func (s *Store) loadOfficial(ctx context.Context, refresh bool) (*cachedSpec, error) {
	if s.docURL == "" {
		return nil, fmt.Errorf("official OpenAPI document URL is empty")
	}
	cacheKey := "official:" + s.docURL
	if !refresh {
		if spec := s.getCached(cacheKey); spec != nil {
			return spec, nil
		}
	}

	// Local filesystem path override.
	if !strings.HasPrefix(s.docURL, "http://") && !strings.HasPrefix(s.docURL, "https://") {
		rawBytes, err := os.ReadFile(s.docURL)
		if err != nil {
			return nil, fmt.Errorf("read local OpenAPI spec %s: %w", s.docURL, err)
		}
		spec, err := parseSpec(rawBytes, "local ("+s.docURL+")")
		if err != nil {
			return nil, err
		}
		s.putCached(cacheKey, spec)
		return spec, nil
	}

	diskCachePath := ""
	if s.cacheDir != "" {
		diskCachePath = filepath.Join(s.cacheDir, "openapi-official.json")
	}

	// Use fresh disk cache if within TTL and not forcing refresh.
	if !refresh && diskCachePath != "" {
		if st, err := os.Stat(diskCachePath); err == nil && time.Since(st.ModTime()) < s.ttl {
			if rawBytes, err := os.ReadFile(diskCachePath); err == nil {
				if spec, err := parseSpec(rawBytes, "official-cache ("+s.docURL+")"); err == nil {
					s.putCached(cacheKey, spec)
					return spec, nil
				}
			}
		}
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.docURL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := s.httpClient.Do(req)
	if err != nil {
		// Fall back to stale disk cache when offline.
		if diskCachePath != "" {
			if rawBytes, readErr := os.ReadFile(diskCachePath); readErr == nil {
				if spec, parseErr := parseSpec(rawBytes, "official-stale-cache ("+s.docURL+")"); parseErr == nil {
					s.putCached(cacheKey, spec)
					return spec, nil
				}
			}
		}
		return nil, fmt.Errorf("fetch official OpenAPI spec %s: %w", s.docURL, err)
	}
	defer resp.Body.Close()

	rawBytes, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return nil, fmt.Errorf("read official OpenAPI spec: %w", err)
	}
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("official OpenAPI spec %s returned HTTP %d", s.docURL, resp.StatusCode)
	}

	spec, err := parseSpec(rawBytes, "official ("+s.docURL+")")
	if err != nil {
		return nil, err
	}
	if diskCachePath != "" {
		if err := os.MkdirAll(s.cacheDir, 0o755); err == nil {
			_ = os.WriteFile(diskCachePath, rawBytes, 0o644)
		}
	}
	s.putCached(cacheKey, spec)
	return spec, nil
}

func (s *Store) getCached(key string) *cachedSpec {
	s.mu.RLock()
	defer s.mu.RUnlock()
	spec := s.cache[key]
	if spec == nil || time.Since(spec.fetchedAt) > s.ttl {
		return nil
	}
	return spec
}

func (s *Store) putCached(key string, spec *cachedSpec) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cache[key] = spec
}

func parseSpec(rawBytes []byte, sourceLabel string) (*cachedSpec, error) {
	var doc map[string]any
	if err := json.Unmarshal(rawBytes, &doc); err != nil {
		return nil, fmt.Errorf("parse OpenAPI JSON from %s: %w", sourceLabel, err)
	}

	spec := &cachedSpec{
		sourceLabel: sourceLabel,
		fetchedAt:   time.Now(),
		raw:         doc,
		openapiVer:  asString(doc["openapi"]),
	}
	if info, ok := doc["info"].(map[string]any); ok {
		spec.title = asString(info["title"])
		spec.version = asString(info["version"])
	}

	tagSet := make(map[string]struct{})
	paths, _ := doc["paths"].(map[string]any)
	pathKeys := make([]string, 0, len(paths))
	for p := range paths {
		pathKeys = append(pathKeys, p)
	}
	sort.Strings(pathKeys)

	httpMethods := []string{"get", "post", "put", "patch", "delete", "head", "options"}
	for _, path := range pathKeys {
		item, ok := paths[path].(map[string]any)
		if !ok {
			continue
		}
		pathParams := item["parameters"]
		for _, m := range httpMethods {
			op, ok := item[m].(map[string]any)
			if !ok {
				continue
			}
			// Merge path-level parameters into operation copy if needed.
			opCopy := op
			if pathParams != nil && op["parameters"] == nil {
				opCopy = make(map[string]any, len(op)+1)
				for k, v := range op {
					opCopy[k] = v
				}
				opCopy["parameters"] = pathParams
			}
			tags := asStringSlice(op["tags"])
			for _, t := range tags {
				tagSet[t] = struct{}{}
			}
			ep := Endpoint{
				Method:          strings.ToUpper(m),
				Path:            path,
				OperationID:     asString(op["operationId"]),
				Summary:         asString(op["summary"]),
				Description:     asString(op["description"]),
				Tags:            tags,
				Scope:           asString(op["x-astrbot-scope"]),
				SensitiveScopes: asStringSlice(op["x-astrbot-sensitive-scopes"]),
				Deprecated:      asBool(op["deprecated"]),
				RawOperation:    opCopy,
			}
			spec.endpoints = append(spec.endpoints, ep)
		}
	}

	for t := range tagSet {
		spec.tags = append(spec.tags, t)
	}
	sort.Strings(spec.tags)
	return spec, nil
}

func resolveRefValue(doc map[string]any, node any, depth int, seen map[string]bool) any {
	if node == nil {
		return nil
	}
	switch v := node.(type) {
	case map[string]any:
		if ref, ok := v["$ref"].(string); ok && strings.HasPrefix(ref, "#/") {
			if seen[ref] {
				return map[string]any{"$ref": ref, "_circular": true}
			}
			if depth > 16 {
				return v
			}
			target, found := lookupJSONPointer(doc, ref)
			if !found {
				return v
			}
			nextSeen := make(map[string]bool, len(seen)+1)
			for k, val := range seen {
				nextSeen[k] = val
			}
			nextSeen[ref] = true
			return resolveRefValue(doc, target, depth+1, nextSeen)
		}
		if depth > 16 {
			return v
		}
		out := make(map[string]any, len(v))
		for k, val := range v {
			out[k] = resolveRefValue(doc, val, depth+1, seen)
		}
		return out
	case []any:
		if depth > 16 {
			return v
		}
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = resolveRefValue(doc, item, depth+1, seen)
		}
		return out
	default:
		return node
	}
}

func lookupJSONPointer(doc map[string]any, ref string) (any, bool) {
	trimmed := strings.TrimPrefix(ref, "#/")
	parts := strings.Split(trimmed, "/")
	var cur any = doc
	for _, part := range parts {
		part = strings.ReplaceAll(strings.ReplaceAll(part, "~1", "/"), "~0", "~")
		m, ok := cur.(map[string]any)
		if !ok {
			return nil, false
		}
		next, exists := m[part]
		if !exists {
			return nil, false
		}
		cur = next
	}
	return cur, true
}

func scoreEndpoint(ep Endpoint, rawQuery string, tokens []string) int {
	qLower := strings.ToLower(rawQuery)
	pathLower := strings.ToLower(ep.Path)
	opLower := strings.ToLower(ep.OperationID)
	sumLower := strings.ToLower(ep.Summary)
	descLower := strings.ToLower(ep.Description)
	tagsLower := strings.ToLower(strings.Join(ep.Tags, " "))
	scopeLower := strings.ToLower(ep.Scope)

	score := 0
	if pathLower == qLower || strings.ToLower(ep.Method+" "+ep.Path) == qLower || opLower == qLower {
		score += 120
	} else if strings.Contains(pathLower, qLower) {
		score += 65
	}
	if strings.Contains(opLower, qLower) {
		score += 55
	}
	if strings.Contains(sumLower, qLower) {
		score += 45
	}
	if strings.Contains(tagsLower, qLower) {
		score += 35
	}
	if strings.Contains(descLower, qLower) {
		score += 20
	}

	matchedTokens := 0
	for _, tok := range tokens {
		tokScore := 0
		if strings.Contains(pathLower, tok) {
			tokScore += 25
		}
		if strings.Contains(opLower, tok) {
			tokScore += 20
		}
		if strings.Contains(tagsLower, tok) || strings.Contains(scopeLower, tok) {
			tokScore += 18
		}
		if strings.Contains(sumLower, tok) {
			tokScore += 15
		}
		if strings.Contains(descLower, tok) {
			tokScore += 8
		}
		if tokScore > 0 {
			matchedTokens++
			score += tokScore
		}
	}
	if len(tokens) > 1 && matchedTokens == len(tokens) {
		score += 25
	}
	return score
}

func tokenize(s string) []string {
	var tokens []string
	seen := map[string]bool{}
	add := func(t string) {
		t = strings.ToLower(strings.TrimSpace(t))
		if len(t) == 0 || seen[t] {
			return
		}
		seen[t] = true
		tokens = append(tokens, t)
	}

	var cur strings.Builder
	flush := func() {
		if cur.Len() > 0 {
			add(cur.String())
			cur.Reset()
		}
	}
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			cur.WriteRune(unicode.ToLower(r))
		} else {
			flush()
		}
	}
	flush()
	return tokens
}

func normalizeAPIPath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	if len(p) > 1 {
		p = strings.TrimRight(p, "/")
	}
	return p
}

func containsTag(tags []string, wanted string) bool {
	for _, t := range tags {
		if strings.ToLower(t) == wanted || strings.Contains(strings.ToLower(t), wanted) {
			return true
		}
	}
	return false
}

func asString(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

func asBool(v any) bool {
	b, _ := v.(bool)
	return b
}

func asStringSlice(v any) []string {
	arr, ok := v.([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(arr))
	for _, item := range arr {
		if s, ok := item.(string); ok && s != "" {
			out = append(out, s)
		}
	}
	return out
}
