// Package config loads layered astrbot-mcp settings from .astrbot-mcp directories,
// environment variables, and CLI flags.
package config

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/Astrhub/astrbot-mcp-go/internal/capability"
)

const (
	DotDirName          = ".astrbot-mcp"
	DefaultURL          = "http://127.0.0.1:6185"
	DefaultHost         = "127.0.0.1"
	DefaultPort         = 6185
	DefaultOpenAPIURL   = "https://docs.astrbot.app/openapi.json"
	DefaultTimeoutSec   = 30
	DefaultStartupSec   = 90
	DefaultBufferLines  = 2000
	DefaultOpenAPICache = 3600
)

// Config holds the resolved startup defaults and directory metadata for astrbot-mcp.
type Config struct {
	// Capability and exposure defaults.
	Mode         capability.Mode `json:"capability_mode"`
	MaxMode      capability.Mode `json:"max_capability_mode,omitempty"`
	ToolExposure string          `json:"tool_exposure"`

	// Lifecycle policies.
	AutoStart   string `json:"auto_start"`
	AutoConnect string `json:"auto_connect"`

	// HTTP, logging, and OpenAPI defaults.
	TimeoutSec      int    `json:"timeout_sec"`
	LogView         string `json:"log_view"`
	LogNoiseFilter  bool   `json:"log_noise_filter"`
	OpenAPIDocURL   string `json:"openapi_doc_url"`
	OpenAPICacheTTL int    `json:"openapi_cache_ttl_sec"`
	GitHubRepo      string `json:"github_repo"`

	// Attach mode defaults.
	URL        string `json:"url"`
	Username   string `json:"username,omitempty"`
	Password   string `json:"-"`
	TOTPSecret string `json:"-"`
	JWT        string `json:"-"`
	APIKey     string `json:"-"`

	// Managed mode defaults.
	AstrBotDir        string `json:"astrbot_dir,omitempty"`
	AstrBotCmd        string `json:"astrbot_cmd,omitempty"`
	AstrBotPython     string `json:"astrbot_python,omitempty"`
	Host              string `json:"host"`
	Port              int    `json:"port"`
	AstrBotRoot       string `json:"astrbot_root,omitempty"`
	WebUIDir          string `json:"webui_dir,omitempty"`
	StartupTimeoutSec int    `json:"startup_timeout_sec"`
	OutputBufferLines int    `json:"output_buffer_lines"`

	// Hosted daemon discovery.
	HostRegistryDirs []string `json:"host_registry_dirs"`

	// Resolved directories and audit trail.
	HomeDir       string   `json:"home_dir"`
	ProjectDir    string   `json:"project_dir,omitempty"`
	PortableDir   string   `json:"portable_dir,omitempty"`
	CacheDir      string   `json:"cache_dir"`
	LoadedSources []string `json:"loaded_sources"`
}

// FileConfig represents a partial JSON config layer inside .astrbot-mcp/config.json or local.json.
type FileConfig struct {
	CapabilityMode    *string `json:"capability_mode,omitempty"`
	MaxCapabilityMode *string `json:"max_capability_mode,omitempty"`
	ToolExposure      *string `json:"tool_exposure,omitempty"`
	AutoStart         *string `json:"auto_start,omitempty"`
	AutoConnect       *string `json:"auto_connect,omitempty"`
	TimeoutSec        *int    `json:"timeout_sec,omitempty"`
	LogView           *string `json:"log_view,omitempty"`
	LogNoiseFilter    *bool   `json:"log_noise_filter,omitempty"`
	OpenAPIDocURL     *string `json:"openapi_doc_url,omitempty"`
	OpenAPICacheTTL   *int    `json:"openapi_cache_ttl_sec,omitempty"`
	GitHubRepo        *string `json:"github_repo,omitempty"`

	URL        *string `json:"url,omitempty"`
	Username   *string `json:"username,omitempty"`
	Password   *string `json:"password,omitempty"`
	TOTPSecret *string `json:"totp_secret,omitempty"`
	JWT        *string `json:"jwt,omitempty"`
	APIKey     *string `json:"api_key,omitempty"`

	AstrBotDir        *string `json:"astrbot_dir,omitempty"`
	AstrBotCmd        *string `json:"astrbot_cmd,omitempty"`
	AstrBotPython     *string `json:"astrbot_python,omitempty"`
	Host              *string `json:"host,omitempty"`
	Port              *int    `json:"port,omitempty"`
	AstrBotRoot       *string `json:"astrbot_root,omitempty"`
	WebUIDir          *string `json:"webui_dir,omitempty"`
	StartupTimeoutSec *int    `json:"startup_timeout_sec,omitempty"`
	OutputBufferLines *int    `json:"output_buffer_lines,omitempty"`
}

// LoadOptions customizes how configuration layers are discovered (primarily for tests and CLI).
type LoadOptions struct {
	Args       []string
	Cwd        string
	Executable string
	EnvLookup  func(string) (string, bool)
}

// Default returns the built-in safe defaults.
func Default() Config {
	return Config{
		Mode:              capability.ModeAudit,
		MaxMode:           "",
		ToolExposure:      "search",
		AutoStart:         "manual",
		AutoConnect:       "lazy",
		TimeoutSec:        DefaultTimeoutSec,
		LogView:           "compact",
		LogNoiseFilter:    true,
		OpenAPIDocURL:     DefaultOpenAPIURL,
		OpenAPICacheTTL:   DefaultOpenAPICache,
		GitHubRepo:        "Astrhub/astrbot-mcp-go",
		URL:               DefaultURL,
		Host:              DefaultHost,
		Port:              DefaultPort,
		StartupTimeoutSec: DefaultStartupSec,
		OutputBufferLines: DefaultBufferLines,
	}
}

// HasAttachCredentials reports whether any Attach credential is configured.
func (c Config) HasAttachCredentials() bool {
	return c.JWT != "" || c.APIKey != "" || (c.Username != "" && c.Password != "")
}

// HasManagedTarget reports whether a Managed launch command or directory is configured.
func (c Config) HasManagedTarget() bool {
	return c.AstrBotDir != "" || c.AstrBotCmd != ""
}

// Load resolves configuration with precedence:
// CLI flags > Env vars > Project .astrbot-mcp/{local,config}.json >
// Portable (executable-adjacent) .astrbot-mcp/{local,config}.json >
// Global ~/.astrbot-mcp/{local,config}.json > Built-in defaults.
func Load(opts LoadOptions) (Config, error) {
	lookup := opts.EnvLookup
	if lookup == nil {
		lookup = os.LookupEnv
	}
	cwd := opts.Cwd
	if cwd == "" {
		if wd, err := os.Getwd(); err == nil {
			cwd = wd
		}
	}
	exe := opts.Executable
	if exe == "" {
		if ex, err := os.Executable(); err == nil {
			exe = ex
		}
	}

	cliVals, explicitConfigDir, err := parseFlags(opts.Args)
	if err != nil {
		return Config{}, err
	}

	cfg := Default()

	// 1. Global home directory (~/.astrbot-mcp or ASTRBOT_MCP_HOME).
	homeDir := resolveHomeDir(lookup)
	cfg.HomeDir = homeDir

	// 2. Portable directory adjacent to executable.
	portableDir := detectPortableDotDir(exe)
	cfg.PortableDir = portableDir

	// 3. Project or explicit config directory.
	projectDir := ""
	if explicitConfigDir != "" {
		projectDir = normalizeDotDir(explicitConfigDir)
	} else if envDir, ok := envStr(lookup, "ASTRBOT_MCP_CONFIG_DIR"); ok {
		projectDir = normalizeDotDir(envDir)
	} else if cwd != "" {
		projectDir = findUpwardDotDir(cwd)
	}
	cfg.ProjectDir = projectDir

	// Deduplicate ordered config directories (lowest to highest precedence).
	orderedDirs := dedupDirs([]string{homeDir, portableDir, projectDir})
	for i := len(orderedDirs) - 1; i >= 0; i-- {
		cfg.HostRegistryDirs = append(cfg.HostRegistryDirs, filepath.Join(orderedDirs[i], "hosts"))
	}
	cfg.HostRegistryDirs = append(cfg.HostRegistryDirs, filepath.Join(os.TempDir(), "astrbot-mcp", "hosts"))
	cfg.HostRegistryDirs = dedupDirs(cfg.HostRegistryDirs)
	for _, dir := range orderedDirs {
		if err := applyDirLayer(&cfg, dir); err != nil {
			return Config{}, err
		}
	}

	// Cache directory prefers portable/project if binary runs inside one, otherwise global home.
	switch {
	case portableDir != "" && dirExists(portableDir):
		cfg.CacheDir = filepath.Join(portableDir, "cache")
	case homeDir != "":
		cfg.CacheDir = filepath.Join(homeDir, "cache")
	default:
		cfg.CacheDir = filepath.Join(os.TempDir(), "astrbot-mcp-cache")
	}

	// 4. Environment variables.
	if err := applyEnv(&cfg, lookup); err != nil {
		return Config{}, err
	}

	// 5. CLI flags (highest precedence).
	if err := applyFileConfig(&cfg, cliVals, "cli"); err != nil {
		return Config{}, err
	}

	if err := validate(&cfg); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

func resolveHomeDir(lookup func(string) (string, bool)) string {
	if custom, ok := envStr(lookup, "ASTRBOT_MCP_HOME"); ok {
		return expandPath(custom)
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return filepath.Join(home, DotDirName)
	}
	return ""
}

// detectPortableDotDir detects whether the binary lives inside a .astrbot-mcp folder
// (directly or inside .astrbot-mcp/bin/) or next to a sibling .astrbot-mcp folder.
func detectPortableDotDir(exe string) string {
	if exe == "" {
		return ""
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	dir := filepath.Dir(filepath.Clean(exe))
	base := filepath.Base(dir)
	if base == DotDirName {
		return dir
	}
	parent := filepath.Dir(dir)
	if base == "bin" && filepath.Base(parent) == DotDirName {
		return parent
	}
	sibling := filepath.Join(dir, DotDirName)
	if dirExists(sibling) {
		return sibling
	}
	return ""
}

func normalizeDotDir(p string) string {
	p = expandPath(p)
	if filepath.Base(p) == DotDirName {
		return p
	}
	candidate := filepath.Join(p, DotDirName)
	if dirExists(candidate) {
		return candidate
	}
	return p
}

func findUpwardDotDir(start string) string {
	dir, err := filepath.Abs(start)
	if err != nil {
		return ""
	}
	for {
		candidate := filepath.Join(dir, DotDirName)
		if dirExists(candidate) {
			return candidate
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		dir = parent
	}
}

func dedupDirs(dirs []string) []string {
	seen := make(map[string]struct{}, len(dirs))
	out := make([]string, 0, len(dirs))
	for _, d := range dirs {
		if d == "" {
			continue
		}
		clean := filepath.Clean(d)
		if abs, err := filepath.Abs(clean); err == nil {
			clean = abs
		}
		if real, err := filepath.EvalSymlinks(clean); err == nil {
			clean = real
		}
		if _, exists := seen[clean]; exists {
			continue
		}
		seen[clean] = struct{}{}
		out = append(out, clean)
	}
	return out
}

func applyDirLayer(cfg *Config, dir string) error {
	for _, name := range []string{"config.json", "local.json"} {
		path := filepath.Join(dir, name)
		data, err := os.ReadFile(path)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return fmt.Errorf("read config %s: %w", path, err)
		}
		if len(strings.TrimSpace(string(data))) == 0 {
			continue
		}
		var fc FileConfig
		if err := json.Unmarshal(data, &fc); err != nil {
			return fmt.Errorf("parse config %s: %w", path, err)
		}
		if err := applyFileConfig(cfg, fc, path); err != nil {
			return err
		}
	}
	return nil
}

func applyFileConfig(cfg *Config, fc FileConfig, source string) error {
	applied := false
	if fc.CapabilityMode != nil && strings.TrimSpace(*fc.CapabilityMode) != "" {
		m, err := capability.ParseMode(*fc.CapabilityMode)
		if err != nil {
			return fmt.Errorf("%s: %w", source, err)
		}
		cfg.Mode = m
		applied = true
	}
	if fc.MaxCapabilityMode != nil && strings.TrimSpace(*fc.MaxCapabilityMode) != "" {
		m, err := capability.ParseMode(*fc.MaxCapabilityMode)
		if err != nil {
			return fmt.Errorf("%s: %w", source, err)
		}
		cfg.MaxMode = m
		applied = true
	}
	if fc.ToolExposure != nil && strings.TrimSpace(*fc.ToolExposure) != "" {
		cfg.ToolExposure = strings.ToLower(strings.TrimSpace(*fc.ToolExposure))
		applied = true
	}
	if fc.AutoStart != nil && strings.TrimSpace(*fc.AutoStart) != "" {
		cfg.AutoStart = strings.ToLower(strings.TrimSpace(*fc.AutoStart))
		applied = true
	}
	if fc.AutoConnect != nil && strings.TrimSpace(*fc.AutoConnect) != "" {
		cfg.AutoConnect = strings.ToLower(strings.TrimSpace(*fc.AutoConnect))
		applied = true
	}
	if fc.TimeoutSec != nil {
		cfg.TimeoutSec = *fc.TimeoutSec
		applied = true
	}
	if fc.LogView != nil && strings.TrimSpace(*fc.LogView) != "" {
		cfg.LogView = strings.ToLower(strings.TrimSpace(*fc.LogView))
		applied = true
	}
	if fc.LogNoiseFilter != nil {
		cfg.LogNoiseFilter = *fc.LogNoiseFilter
		applied = true
	}
	if fc.OpenAPIDocURL != nil && strings.TrimSpace(*fc.OpenAPIDocURL) != "" {
		cfg.OpenAPIDocURL = strings.TrimSpace(*fc.OpenAPIDocURL)
		applied = true
	}
	if fc.OpenAPICacheTTL != nil {
		cfg.OpenAPICacheTTL = *fc.OpenAPICacheTTL
		applied = true
	}
	if fc.GitHubRepo != nil && strings.TrimSpace(*fc.GitHubRepo) != "" {
		cfg.GitHubRepo = strings.TrimSpace(*fc.GitHubRepo)
		applied = true
	}
	if fc.URL != nil && strings.TrimSpace(*fc.URL) != "" {
		cfg.URL = strings.TrimRight(strings.TrimSpace(*fc.URL), "/")
		applied = true
	}
	if fc.Username != nil && strings.TrimSpace(*fc.Username) != "" {
		cfg.Username = strings.TrimSpace(*fc.Username)
		applied = true
	}
	if fc.Password != nil && *fc.Password != "" {
		cfg.Password = *fc.Password
		applied = true
	}
	if fc.TOTPSecret != nil && strings.TrimSpace(*fc.TOTPSecret) != "" {
		cfg.TOTPSecret = strings.TrimSpace(*fc.TOTPSecret)
		applied = true
	}
	if fc.JWT != nil && strings.TrimSpace(*fc.JWT) != "" {
		cfg.JWT = strings.TrimSpace(*fc.JWT)
		applied = true
	}
	if fc.APIKey != nil && strings.TrimSpace(*fc.APIKey) != "" {
		cfg.APIKey = strings.TrimSpace(*fc.APIKey)
		applied = true
	}
	if fc.AstrBotDir != nil && strings.TrimSpace(*fc.AstrBotDir) != "" {
		cfg.AstrBotDir = expandPath(strings.TrimSpace(*fc.AstrBotDir))
		applied = true
	}
	if fc.AstrBotCmd != nil && strings.TrimSpace(*fc.AstrBotCmd) != "" {
		cfg.AstrBotCmd = strings.TrimSpace(*fc.AstrBotCmd)
		applied = true
	}
	if fc.AstrBotPython != nil && strings.TrimSpace(*fc.AstrBotPython) != "" {
		cfg.AstrBotPython = expandPath(strings.TrimSpace(*fc.AstrBotPython))
		applied = true
	}
	if fc.Host != nil && strings.TrimSpace(*fc.Host) != "" {
		cfg.Host = strings.TrimSpace(*fc.Host)
		applied = true
	}
	if fc.Port != nil {
		cfg.Port = *fc.Port
		applied = true
	}
	if fc.AstrBotRoot != nil && strings.TrimSpace(*fc.AstrBotRoot) != "" {
		cfg.AstrBotRoot = expandPath(strings.TrimSpace(*fc.AstrBotRoot))
		applied = true
	}
	if fc.WebUIDir != nil && strings.TrimSpace(*fc.WebUIDir) != "" {
		cfg.WebUIDir = expandPath(strings.TrimSpace(*fc.WebUIDir))
		applied = true
	}
	if fc.StartupTimeoutSec != nil {
		cfg.StartupTimeoutSec = *fc.StartupTimeoutSec
		applied = true
	}
	if fc.OutputBufferLines != nil {
		cfg.OutputBufferLines = *fc.OutputBufferLines
		applied = true
	}
	if applied && source != "" {
		cfg.LoadedSources = append(cfg.LoadedSources, source)
	}
	return nil
}

func applyEnv(cfg *Config, lookup func(string) (string, bool)) error {
	var fc FileConfig
	if v, ok := envStr(lookup, "ASTRBOT_CAPABILITY_MODE"); ok {
		fc.CapabilityMode = &v
	}
	if v, ok := envStr(lookup, "ASTRBOT_MAX_CAPABILITY_MODE"); ok {
		fc.MaxCapabilityMode = &v
	}
	if v, ok := envStr(lookup, "ASTRBOT_TOOL_EXPOSURE"); ok {
		fc.ToolExposure = &v
	}
	if v, ok := envStr(lookup, "ASTRBOT_AUTO_START"); ok {
		fc.AutoStart = &v
	}
	if v, ok := envStr(lookup, "ASTRBOT_AUTO_CONNECT"); ok {
		fc.AutoConnect = &v
	}
	if v, ok, err := envInt(lookup, "ASTRBOT_TIMEOUT_SEC"); err != nil {
		return err
	} else if ok {
		fc.TimeoutSec = &v
	}
	if v, ok := envStr(lookup, "ASTRBOT_LOG_VIEW"); ok {
		fc.LogView = &v
	}
	if v, ok := envBool(lookup, "ASTRBOT_ENABLE_LOG_NOISE_FILTERING"); ok {
		fc.LogNoiseFilter = &v
	}
	if v, ok := envStr(lookup, "ASTRBOT_OPENAPI_DOC_URL"); ok {
		fc.OpenAPIDocURL = &v
	}
	if v, ok, err := envInt(lookup, "ASTRBOT_OPENAPI_CACHE_TTL_SEC"); err != nil {
		return err
	} else if ok {
		fc.OpenAPICacheTTL = &v
	}
	if v, ok := envStr(lookup, "ASTRBOT_MCP_GITHUB_REPO"); ok {
		fc.GitHubRepo = &v
	}

	if v, ok := envStr(lookup, "ASTRBOT_URL"); ok {
		fc.URL = &v
	}
	if v, ok := envStr(lookup, "ASTRBOT_USERNAME"); ok {
		fc.Username = &v
	}
	if v, ok := lookup("ASTRBOT_PASSWORD"); ok && v != "" {
		fc.Password = &v
	}
	if v, ok := envStr(lookup, "ASTRBOT_TOTP_SECRET"); ok {
		fc.TOTPSecret = &v
	}
	if v, ok := envStr(lookup, "ASTRBOT_JWT"); ok {
		fc.JWT = &v
	}
	if v, ok := envStr(lookup, "ASTRBOT_API_KEY"); ok {
		fc.APIKey = &v
	}

	if v, ok := envStr(lookup, "ASTRBOT_DIR"); ok {
		fc.AstrBotDir = &v
	}
	if v, ok := envStr(lookup, "ASTRBOT_CMD"); ok {
		fc.AstrBotCmd = &v
	}
	if v, ok := envStr(lookup, "ASTRBOT_PYTHON"); ok {
		fc.AstrBotPython = &v
	}
	if v, ok := envStr(lookup, "ASTRBOT_HOST"); ok {
		fc.Host = &v
	}
	if v, ok, err := envInt(lookup, "ASTRBOT_PORT"); err != nil {
		return err
	} else if ok {
		fc.Port = &v
	}
	if v, ok := envStr(lookup, "ASTRBOT_ROOT"); ok {
		fc.AstrBotRoot = &v
	}
	if v, ok := envStr(lookup, "ASTRBOT_WEBUI_DIR"); ok {
		fc.WebUIDir = &v
	}
	if v, ok, err := envInt(lookup, "ASTRBOT_STARTUP_TIMEOUT_SEC"); err != nil {
		return err
	} else if ok {
		fc.StartupTimeoutSec = &v
	}
	if v, ok, err := envInt(lookup, "ASTRBOT_OUTPUT_BUFFER_LINES"); err != nil {
		return err
	} else if ok {
		fc.OutputBufferLines = &v
	}
	return applyFileConfig(cfg, fc, "env")
}

func parseFlags(args []string) (FileConfig, string, error) {
	var fc FileConfig
	var configDir string
	if len(args) == 0 {
		return fc, "", nil
	}

	fs := flag.NewFlagSet("astrbot-mcp", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)

	var (
		mode        string
		maxMode     string
		exposure    string
		autoStart   string
		autoConnect string
		timeoutSec  int
		logView     string
		openapiURL  string
		url         string
		username    string
		dir         string
		cmd         string
		python      string
		host        string
		port        int
		root        string
		webuiDir    string
		startupSec  int
	)

	fs.StringVar(&configDir, "config-dir", "", "Path to .astrbot-mcp config directory")
	fs.StringVar(&mode, "mode", "", "Initial capability mode (audit|dev|full)")
	fs.StringVar(&maxMode, "max-mode", "", "Optional hard capability ceiling (audit|dev|full)")
	fs.StringVar(&exposure, "tool-exposure", "", "Tool exposure mode (search|all)")
	fs.StringVar(&autoStart, "auto-start", "", "Managed auto-start policy (manual|lazy|eager)")
	fs.StringVar(&autoConnect, "auto-connect", "", "Attach auto-connect policy (manual|lazy|eager)")
	fs.IntVar(&timeoutSec, "timeout", 0, "HTTP request timeout in seconds")
	fs.StringVar(&logView, "log-view", "", "Default log view (compact|raw)")
	fs.StringVar(&openapiURL, "openapi-url", "", "OpenAPI document URL or local file path")
	fs.StringVar(&url, "url", "", "Target AstrBot base URL")
	fs.StringVar(&username, "username", "", "Dashboard username for Attach mode")
	fs.StringVar(&dir, "dir", "", "Local AstrBot directory for Managed mode")
	fs.StringVar(&cmd, "cmd", "", "Custom launch command for Managed mode")
	fs.StringVar(&python, "python", "", "Python executable for Managed mode")
	fs.StringVar(&host, "host", "", "Bind host for Managed mode")
	fs.IntVar(&port, "port", -1, "Bind port for Managed mode (0 for auto)")
	fs.StringVar(&root, "astrbot-root", "", "ASTRBOT_ROOT override for Managed mode")
	fs.StringVar(&webuiDir, "webui-dir", "", "ASTRBOT_WEBUI_DIR override for Managed mode")
	fs.IntVar(&startupSec, "startup-timeout", 0, "Managed startup readiness timeout in seconds")

	if err := fs.Parse(args); err != nil {
		return fc, "", err
	}

	setFlags := make(map[string]bool)
	fs.Visit(func(f *flag.Flag) {
		setFlags[f.Name] = true
	})

	if setFlags["mode"] {
		fc.CapabilityMode = &mode
	}
	if setFlags["max-mode"] {
		fc.MaxCapabilityMode = &maxMode
	}
	if setFlags["tool-exposure"] {
		fc.ToolExposure = &exposure
	}
	if setFlags["auto-start"] {
		fc.AutoStart = &autoStart
	}
	if setFlags["auto-connect"] {
		fc.AutoConnect = &autoConnect
	}
	if setFlags["timeout"] {
		fc.TimeoutSec = &timeoutSec
	}
	if setFlags["log-view"] {
		fc.LogView = &logView
	}
	if setFlags["openapi-url"] {
		fc.OpenAPIDocURL = &openapiURL
	}
	if setFlags["url"] {
		fc.URL = &url
	}
	if setFlags["username"] {
		fc.Username = &username
	}
	if setFlags["dir"] {
		fc.AstrBotDir = &dir
	}
	if setFlags["cmd"] {
		fc.AstrBotCmd = &cmd
	}
	if setFlags["python"] {
		fc.AstrBotPython = &python
	}
	if setFlags["host"] {
		fc.Host = &host
	}
	if setFlags["port"] {
		fc.Port = &port
	}
	if setFlags["astrbot-root"] {
		fc.AstrBotRoot = &root
	}
	if setFlags["webui-dir"] {
		fc.WebUIDir = &webuiDir
	}
	if setFlags["startup-timeout"] {
		fc.StartupTimeoutSec = &startupSec
	}

	return fc, configDir, nil
}

func validate(cfg *Config) error {
	switch cfg.ToolExposure {
	case "search", "all":
	default:
		return fmt.Errorf("tool_exposure must be search or all, got %q", cfg.ToolExposure)
	}
	switch cfg.AutoStart {
	case "manual", "lazy", "eager":
	default:
		return fmt.Errorf("auto_start must be manual, lazy, or eager, got %q", cfg.AutoStart)
	}
	switch cfg.AutoConnect {
	case "manual", "lazy", "eager":
	default:
		return fmt.Errorf("auto_connect must be manual, lazy, or eager, got %q", cfg.AutoConnect)
	}
	switch cfg.LogView {
	case "compact", "raw":
	default:
		return fmt.Errorf("log_view must be compact or raw, got %q", cfg.LogView)
	}
	if cfg.TimeoutSec <= 0 {
		return fmt.Errorf("timeout_sec must be positive, got %d", cfg.TimeoutSec)
	}
	if cfg.StartupTimeoutSec <= 0 {
		return fmt.Errorf("startup_timeout_sec must be positive, got %d", cfg.StartupTimeoutSec)
	}
	if cfg.Port < 0 || cfg.Port > 65535 {
		return fmt.Errorf("port must be in 0..65535, got %d", cfg.Port)
	}
	if cfg.OutputBufferLines <= 0 {
		cfg.OutputBufferLines = DefaultBufferLines
	}
	return nil
}

func envStr(lookup func(string) (string, bool), key string) (string, bool) {
	v, ok := lookup(key)
	if !ok {
		return "", false
	}
	v = strings.TrimSpace(v)
	if v == "" {
		return "", false
	}
	return v, true
}

func envInt(lookup func(string) (string, bool), key string) (int, bool, error) {
	v, ok := envStr(lookup, key)
	if !ok {
		return 0, false, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return 0, false, fmt.Errorf("%s must be an integer, got %q", key, v)
	}
	return n, true, nil
}

func envBool(lookup func(string) (string, bool), key string) (bool, bool) {
	v, ok := envStr(lookup, key)
	if !ok {
		return false, false
	}
	switch strings.ToLower(v) {
	case "0", "false", "no", "off":
		return false, true
	default:
		return true, true
	}
}

func expandPath(p string) string {
	if p == "" {
		return ""
	}
	if p == "~" || strings.HasPrefix(p, "~/") || strings.HasPrefix(p, "~\\") {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			return filepath.Join(home, p[1:])
		}
	}
	return p
}

func dirExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}
