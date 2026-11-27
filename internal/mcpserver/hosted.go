package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/Astrhub/astrbot-mcp-go/internal/auth"
	"github.com/Astrhub/astrbot-mcp-go/internal/capability"
	"github.com/Astrhub/astrbot-mcp-go/internal/client"
	"github.com/Astrhub/astrbot-mcp-go/internal/engine"
	"github.com/Astrhub/astrbot-mcp-go/internal/hostd"
	"github.com/Astrhub/astrbot-mcp-go/internal/supervisor"
)

// Connect prefers a matching hosted instance unless an explicit AstrBot URL requires Attach mode.
func (r *Runtime) Connect(ctx context.Context, args map[string]any) (any, error) {
	if engine.ArgString(args, "host_id", "") != "" || engine.ArgString(args, "host_name", "") != "" {
		return r.ConnectHosted(ctx, args)
	}
	if !engine.ArgHas(args, "url") {
		out, connected, err := r.tryConnectHosted(ctx, args)
		if connected || err != nil {
			return out, err
		}
	}
	return r.ConnectAttach(ctx, args)
}

// ConnectHosted attaches to a persistent host daemon without exposing its control token.
func (r *Runtime) ConnectHosted(ctx context.Context, args map[string]any) (any, error) {
	rec, info, err := r.resolveHosted(ctx, args)
	if err != nil {
		return nil, err
	}
	if modeStr := engine.ArgString(args, "capability_mode", ""); modeStr != "" {
		target, err := capability.ParseMode(modeStr)
		if err != nil {
			return nil, err
		}
		if _, err := r.Gate.SetMode(target, "connect_astrbot"); err != nil {
			return nil, err
		}
	}
	return r.connectHostedRecord(ctx, rec, info)
}

func (r *Runtime) tryConnectHosted(ctx context.Context, args map[string]any) (any, bool, error) {
	out, err := r.ConnectHosted(ctx, args)
	if errors.Is(err, hostd.ErrNoHosts) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return out, true, nil
}

func (r *Runtime) resolveHosted(ctx context.Context, args map[string]any) (hostd.Record, hostd.PublicInfo, error) {
	selector := engine.ArgString(args, "host_id", "")
	if selector == "" {
		selector = engine.ArgString(args, "host_name", "")
	}
	if selector != "" {
		return r.HostRegistry.Find(ctx, selector)
	}
	dir := engine.ArgString(args, "dir", "")
	if dir == "" {
		dir = r.Config.AstrBotRoot
	}
	if dir == "" {
		dir = r.Config.AstrBotDir
	}
	if dir != "" {
		return r.HostRegistry.FindByDir(ctx, dir)
	}
	return r.HostRegistry.Find(ctx, "")
}

func (r *Runtime) connectHostedRecord(ctx context.Context, rec hostd.Record, info hostd.PublicInfo) (any, error) {
	if strings.TrimSpace(info.AstrBotURL) == "" {
		return nil, fmt.Errorf("hosted AstrBot %s has no AstrBot URL", info.ID)
	}
	hostClient := hostd.NewClient(rec.ControlURL, rec.ControlToken)
	provider := hostedTokenProvider(hostClient)
	if err := r.Auth.ConfigureHosted(info.AstrBotURL, provider); err != nil {
		return nil, err
	}
	r.Client.SetBaseURL(info.AstrBotURL)

	result := map[string]any{
		"connection_mode": ConnHosted,
		"host":            info,
		"base_url":        info.AstrBotURL,
		"persistent":      true,
		"capability_mode": r.Gate.Current(),
	}
	if info.Running {
		if err := r.Auth.EnsureAuthenticated(ctx); err != nil {
			r.resetConnection()
			return nil, fmt.Errorf("connect hosted AstrBot %s: %w", info.ID, err)
		}
		startTime, err := r.Client.DoJSON(ctx, http.MethodGet, "/api/v1/stats/start-time", nil, nil, client.RequestOptions{SkipAuth: true})
		if err != nil {
			r.resetConnection()
			return nil, fmt.Errorf("hosted AstrBot %s is unreachable: %w", info.ID, err)
		}
		versions, _ := r.Client.DoJSON(ctx, http.MethodGet, "/api/v1/stats/versions", nil, nil, client.RequestOptions{SkipAuth: true})
		result["reachable"] = true
		result["start_time"] = startTime
		result["versions"] = versions
	} else {
		result["reachable"] = false
		result["warning"] = "The host daemon is alive but AstrBot is stopped; process output remains available and restart_astrbot can start it again."
	}

	r.mu.Lock()
	r.hostClient = hostClient
	r.connMode = ConnHosted
	r.mu.Unlock()
	result["auth"] = r.Auth.Status()
	return result, nil
}

func (r *Runtime) resetConnection() {
	r.Auth.Reset()
	r.Client.SetBaseURL("")
	r.mu.Lock()
	r.hostClient = nil
	r.connMode = ConnNone
	r.mu.Unlock()
}

func hostedTokenProvider(hostClient *hostd.Client) auth.TokenProvider {
	return func(ctx context.Context) (string, string, error) {
		token, err := hostClient.MintJWT(ctx)
		if err != nil {
			return "", "", err
		}
		if strings.TrimSpace(token.Token) == "" {
			return "", "", fmt.Errorf("hosted token response did not contain a JWT")
		}
		return token.Token, token.Username, nil
	}
}

func (r *Runtime) startHosted(ctx context.Context, args map[string]any, opts supervisor.StartOptions) (any, error) {
	targetDir := opts.AstrBotRoot
	if targetDir == "" {
		targetDir = opts.Dir
	}
	if targetDir != "" {
		rec, info, err := r.HostRegistry.FindByDir(ctx, targetDir)
		if err == nil {
			return r.connectHostedRecord(ctx, rec, info)
		}
		if !errors.Is(err, hostd.ErrNoHosts) {
			return nil, err
		}
	}

	rec, info, err := hostd.StartDetached(ctx, "", hostd.RunOptions{
		Name:        engine.ArgString(args, "host_name", ""),
		RegistryDir: r.HostRegistry.PrimaryDir(),
		LockDir:     r.Config.CacheDir,
		BufferLines: r.Config.OutputBufferLines,
		StartOpts:   opts,
	})
	if err != nil {
		return nil, err
	}
	out, err := r.connectHostedRecord(ctx, rec, info)
	if err != nil {
		return nil, fmt.Errorf("hosted AstrBot %s started at %s but connection failed (host log: %s): %w", info.ID, info.AstrBotURL, info.LogFile, err)
	}
	return out, nil
}

func (r *Runtime) restartHosted(ctx context.Context, hostClient *hostd.Client) (any, error) {
	status, err := hostClient.Restart(ctx)
	if err != nil {
		return nil, err
	}
	if err := r.Auth.ConfigureHosted(status.AstrBotURL, hostedTokenProvider(hostClient)); err != nil {
		return nil, err
	}
	r.Client.SetBaseURL(status.AstrBotURL)
	if err := r.Auth.EnsureAuthenticated(ctx); err != nil {
		return nil, fmt.Errorf("hosted AstrBot restarted but authentication failed: %w", err)
	}
	return map[string]any{
		"connection_mode": ConnHosted,
		"host":            status,
		"instance":        status.Process,
		"auth":            r.Auth.Status(),
	}, nil
}
