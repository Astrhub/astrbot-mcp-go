package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/Astrhub/astrbot-mcp-go/internal/capability"
)

const dotDirGitIgnore = `# Ignore local credentials, binaries, caches, and runtime locks.
local.json
bin/
astrbot-mcp
astrbot-mcp.exe
astrbot-mcp-*
cache/
*.lock
hosts/
`

// InitOptions configures .astrbot-mcp directory initialization.
type InitOptions struct {
	TargetRoot  string
	AstrBotDir  string
	URL         string
	Mode        string
	AutoStart   string
	AutoConnect string
	Force       bool
}

// InitResult reports created paths and an MCP client snippet.
type InitResult struct {
	DotDir        string         `json:"dot_dir"`
	ConfigPath    string         `json:"config_path"`
	LocalPath     string         `json:"local_path"`
	GitIgnorePath string         `json:"gitignore_path"`
	BinDir        string         `json:"bin_dir"`
	ClientSnippet map[string]any `json:"mcp_client_snippet"`
}

func validatePolicy(name, value string) error {
	switch value {
	case "manual", "lazy", "eager":
		return nil
	default:
		return fmt.Errorf("invalid %s %q: must be manual, lazy, or eager", name, value)
	}
}

// InitDotDir initializes a .astrbot-mcp directory with safe defaults and a self-contained .gitignore.
func InitDotDir(opts InitOptions) (InitResult, error) {
	mode := "audit"
	if strings.TrimSpace(opts.Mode) != "" {
		m, err := capability.ParseMode(opts.Mode)
		if err != nil {
			return InitResult{}, err
		}
		mode = string(m)
	}
	autoStart := strings.ToLower(strings.TrimSpace(opts.AutoStart))
	if autoStart == "" {
		autoStart = "manual"
	}
	if err := validatePolicy("auto_start", autoStart); err != nil {
		return InitResult{}, err
	}
	autoConnect := strings.ToLower(strings.TrimSpace(opts.AutoConnect))
	if autoConnect != "" {
		if err := validatePolicy("auto_connect", autoConnect); err != nil {
			return InitResult{}, err
		}
	}

	root := opts.TargetRoot
	if root == "" {
		wd, err := os.Getwd()
		if err != nil {
			return InitResult{}, err
		}
		root = wd
	}
	root = expandPath(root)
	dotDir := root
	if filepath.Base(root) != DotDirName {
		dotDir = filepath.Join(root, DotDirName)
	}

	binDir := filepath.Join(dotDir, "bin")
	cacheDir := filepath.Join(dotDir, "cache")
	for _, d := range []string{dotDir, binDir, cacheDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return InitResult{}, fmt.Errorf("create %s: %w", d, err)
		}
	}

	gitignorePath := filepath.Join(dotDir, ".gitignore")
	if err := writeIfNeeded(gitignorePath, []byte(dotDirGitIgnore), 0o644, opts.Force); err != nil {
		return InitResult{}, err
	}

	url := opts.URL
	if url == "" {
		url = DefaultURL
	}

	starter := map[string]any{
		"capability_mode": mode,
		"auto_start":      autoStart,
		"url":             url,
		"host":            DefaultHost,
		"port":            DefaultPort,
	}
	if autoConnect != "" {
		starter["auto_connect"] = autoConnect
	}
	if opts.AstrBotDir != "" {
		starter["astrbot_dir"] = opts.AstrBotDir
	}
	cfgBytes, err := json.MarshalIndent(starter, "", "  ")
	if err != nil {
		return InitResult{}, err
	}
	cfgBytes = append(cfgBytes, '\n')

	configPath := filepath.Join(dotDir, "config.json")
	if err := writeIfNeeded(configPath, cfgBytes, 0o644, opts.Force); err != nil {
		return InitResult{}, err
	}

	localPath := filepath.Join(dotDir, "local.json")
	if err := writeIfNeeded(localPath, []byte("{}\n"), 0o600, false); err != nil {
		return InitResult{}, err
	}

	binName := "astrbot-mcp"
	if runtime.GOOS == "windows" {
		binName = "astrbot-mcp.exe"
	}
	binPath := filepath.Join(binDir, binName)
	if exe, err := os.Executable(); err == nil && exe != "" {
		if _, statErr := os.Stat(binPath); statErr != nil {
			binPath = exe
		}
	}

	snippet := map[string]any{
		"mcpServers": map[string]any{
			"astrbot": map[string]any{
				"command": binPath,
				"args":    []string{"--config-dir", dotDir},
			},
		},
	}

	return InitResult{
		DotDir:        dotDir,
		ConfigPath:    configPath,
		LocalPath:     localPath,
		GitIgnorePath: gitignorePath,
		BinDir:        binDir,
		ClientSnippet: snippet,
	}, nil
}

func writeIfNeeded(path string, content []byte, perm os.FileMode, force bool) error {
	if !force {
		if _, err := os.Stat(path); err == nil {
			return nil
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return os.WriteFile(path, content, perm)
}
