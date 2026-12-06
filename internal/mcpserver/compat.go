package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"time"

	"github.com/Astrhub/astrbot-mcp-go/internal/auth"
	"github.com/Astrhub/astrbot-mcp-go/internal/client"
	"github.com/Astrhub/astrbot-mcp-go/internal/hostd"
	"github.com/Astrhub/astrbot-mcp-go/internal/tools"
)

var releaseVersion = regexp.MustCompile(`^v?([0-9]+)\.([0-9]+)\.[0-9]+([-+][0-9A-Za-z.+-]+)?$`)

func serverVersion(data any) (string, bool) {
	obj, _ := data.(map[string]any)
	v, _ := obj["astrbot_version"].(string)
	if v == "" {
		v, _ = obj["version"].(string)
	}
	parts := releaseVersion.FindStringSubmatch(v)
	if parts == nil {
		return "", false
	}
	minor, err := strconv.Atoi(parts[2])
	major, majorErr := strconv.Atoi(parts[1])
	if err != nil || majorErr != nil || major < 4 {
		return "", false
	}
	return v, major == 4 && minor < 26
}

func (r *Runtime) newConnection(url string) *client.Client {
	timeout := time.Duration(r.Config.TimeoutSec) * time.Second
	return client.New(url, timeout, auth.NewManager(&http.Client{Timeout: timeout}))
}

// attachHandshake verifies the version before publishing a new URL or its credentials.
func attachHandshake(ctx context.Context, api *client.Client, opts auth.AttachOptions) (map[string]any, error) {
	target := api.Target()
	public := client.RequestOptions{SkipAuth: true}
	versions, versionErr := api.DoJSON(ctx, http.MethodGet, "/api/v1/stats/versions", nil, nil, public)
	version, old := serverVersion(versions)
	if versionErr != nil {
		var failure *client.APIError
		if !errors.As(versionErr, &failure) || (failure.StatusCode != http.StatusUnauthorized && failure.StatusCode != http.StatusNotFound) {
			return nil, fmt.Errorf("probe AstrBot version: %w", versionErr)
		}
	}
	if version != "" && old {
		return nil, fmt.Errorf("unexpected legacy version %s from the FastAPI version endpoint", version)
	}
	if version == "" {
		// A status code alone does not identify Quart; require its readiness payload and authenticated version.
		start, err := api.DoJSON(ctx, http.MethodGet, "/api/stat/start-time", nil, nil, public)
		obj, _ := start.(map[string]any)
		if _, ok := obj["start_time"].(float64); err != nil || !ok {
			if versionErr != nil {
				return nil, fmt.Errorf("probe AstrBot version: %w", versionErr)
			}
			return nil, fmt.Errorf("could not identify the AstrBot dashboard at %s", target.BaseURL)
		}
		if opts.JWT == "" && (opts.Username == "" || opts.Password == "") {
			return nil, fmt.Errorf("legacy dashboard verification requires a Dashboard JWT or username/password")
		}
		opts.Quart = true
		target.Quart = true
		api.SetTarget(target)
	}
	if err := target.Auth.ConfigureAttach(opts); err != nil {
		return nil, err
	}
	if err := target.Auth.EnsureAuthenticated(ctx); err != nil {
		return nil, err
	}
	if target.Quart {
		var err error
		versions, err = api.DoJSON(ctx, http.MethodGet, "/api/v1/stats/versions", nil, nil, client.RequestOptions{})
		if err != nil {
			return nil, fmt.Errorf("verify legacy AstrBot version: %w", err)
		}
		if version, old = serverVersion(versions); !old {
			return nil, fmt.Errorf("legacy dashboard did not confirm an AstrBot 4.0–4.25 version")
		}
	}
	startTime, err := api.DoJSON(ctx, http.MethodGet, "/api/v1/stats/start-time", nil, nil, public)
	if err != nil {
		return nil, fmt.Errorf("read AstrBot start time: %w", err)
	}
	target.Version = version
	api.SetTarget(target)
	return map[string]any{"versions": versions, "start_time": startTime}, nil
}

func (r *Runtime) publishConnection(ctx context.Context, api *client.Client, mode ConnectionMode, host *hostd.Client, running bool, result map[string]any) (any, error) {
	c := r.bindConnection(api, mode, host)
	target := api.Target()
	if target.Version == "" {
		target.Version, _ = serverVersion(result["versions"])
		api.SetTarget(target)
	}
	switch {
	case !running:
		target.CatalogWarning = "instance is stopped; endpoint availability has not been checked"
	case target.Quart:
		target.ToolChecks = tools.QuartChecks(c.catalog)
	default:
		ops, err := c.docs.LiveOperations(ctx, api)
		if err != nil {
			target.CatalogWarning = err.Error()
		} else {
			target.ToolChecks, target.UnavailableActions = tools.FastAPIChecks(ops, c.output != nil)
			c.catalog.UnavailableActions = target.UnavailableActions
		}
	}
	api.SetTarget(target)
	r.mu.Lock()
	defer r.mu.Unlock()
	if cause := context.Cause(ctx); cause != nil {
		return nil, cause
	}
	op := r.changing
	if op.mode != "" && op.modeEpoch == r.modeEpoch {
		if _, err := r.Gate.SetMode(op.mode, op.reason); err != nil {
			return nil, err
		}
	}
	r.setConnectionLocked(c)
	result["base_url"] = target.BaseURL
	result["connection_mode"] = mode
	result["capability_mode"] = r.Gate.Current()
	result["auth"] = target.Auth.Status()
	instanceFields(result, target)
	return result, nil
}

func instanceFields(out map[string]any, target client.Target) {
	if target.BaseURL == "" {
		return
	}
	if target.Quart {
		out["api_era"], out["path_family"] = "quart", "/api"
	} else {
		out["api_era"], out["path_family"] = "fastapi", "/api/v1"
	}
	out["server_version"] = target.Version
	if target.CatalogWarning != "" {
		out["catalog_warning"] = target.CatalogWarning
	}
}
