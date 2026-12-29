package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Astrhub/astrbot-mcp-go/internal/capability"
)

func TestLayeredPrecedenceAndDotDir(t *testing.T) {
	tmp := t.TempDir()
	homeDot := filepath.Join(tmp, "home-dot")
	portableParent := filepath.Join(tmp, "portable")
	portableDot := filepath.Join(portableParent, DotDirName)
	projectRoot := filepath.Join(tmp, "project")
	projectSub := filepath.Join(projectRoot, "plugins", "demo")
	projectDot := filepath.Join(projectRoot, DotDirName)

	for _, d := range []string{homeDot, portableDot, projectDot, projectSub} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}

	writeJSON(t, filepath.Join(homeDot, "config.json"), `{
		"url": "http://home:6185",
		"port": 6186,
		"capability_mode": "audit",
		"auto_start": "manual"
	}`)
	writeJSON(t, filepath.Join(portableDot, "config.json"), `{
		"url": "http://portable:6185",
		"port": 6187,
		"astrbot_dir": "/opt/astrbot-portable"
	}`)
	writeJSON(t, filepath.Join(projectDot, "config.json"), `{
		"url": "http://project:6185",
		"auto_start": "lazy"
	}`)
	writeJSON(t, filepath.Join(projectDot, "local.json"), `{
		"username": "proj-user",
		"password": "proj-password"
	}`)

	fakeExe := filepath.Join(portableDot, "astrbot-mcp")
	if err := os.WriteFile(fakeExe, []byte("bin"), 0o755); err != nil {
		t.Fatal(err)
	}

	env := map[string]string{
		"ASTRBOT_MCP_HOME": homeDot,
		"ASTRBOT_URL":      "http://env:6185/",
		"ASTRBOT_PORT":     "6190",
	}

	cfg, err := Load(LoadOptions{
		Args:       []string{"--port", "6200", "--mode", "dev"},
		Cwd:        projectSub,
		Executable: fakeExe,
		EnvLookup: func(k string) (string, bool) {
			v, ok := env[k]
			return v, ok
		},
	})
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}

	if cfg.URL != "http://env:6185" {
		t.Errorf("URL = %q, want http://env:6185 (env over project)", cfg.URL)
	}
	if cfg.Port != 6200 {
		t.Errorf("Port = %d, want 6200 (CLI over env)", cfg.Port)
	}
	if cfg.Mode != capability.ModeDev {
		t.Errorf("Mode = %q, want dev (CLI)", cfg.Mode)
	}
	if cfg.AutoStart != "lazy" {
		t.Errorf("AutoStart = %q, want lazy (project config)", cfg.AutoStart)
	}
	if cfg.AstrBotDir != "/opt/astrbot-portable" {
		t.Errorf("AstrBotDir = %q, want /opt/astrbot-portable (portable config)", cfg.AstrBotDir)
	}
	if cfg.Username != "proj-user" || cfg.Password != "proj-password" {
		t.Errorf("expected local.json credentials, got user=%q", cfg.Username)
	}
	if cfg.MaxMode != "" {
		t.Errorf("expected empty MaxMode by default, got %q", cfg.MaxMode)
	}
	wantRegistryDirs := []string{
		filepath.Join(projectDot, "hosts"),
		filepath.Join(portableDot, "hosts"),
		filepath.Join(homeDot, "hosts"),
	}
	if len(cfg.HostRegistryDirs) < len(wantRegistryDirs) {
		t.Fatalf("HostRegistryDirs = %v, want at least %v", cfg.HostRegistryDirs, wantRegistryDirs)
	}
	for i, want := range wantRegistryDirs {
		if cfg.HostRegistryDirs[i] != want {
			t.Errorf("HostRegistryDirs[%d] = %q, want %q", i, cfg.HostRegistryDirs[i], want)
		}
	}
}

func TestInitDotDirCreatesSafeGitIgnore(t *testing.T) {
	tmp := t.TempDir()
	res, err := InitDotDir(InitOptions{
		TargetRoot: tmp,
		AstrBotDir: "/srv/AstrBot",
	})
	if err != nil {
		t.Fatalf("InitDotDir failed: %v", err)
	}
	gi, err := os.ReadFile(res.GitIgnorePath)
	if err != nil {
		t.Fatalf("read .gitignore: %v", err)
	}
	for _, want := range []string{"local.json", "bin/", "cache/", "hosts/", "*.lock"} {
		if !strings.Contains(string(gi), want) {
			t.Errorf(".gitignore missing %q", want)
		}
	}
	if _, err := os.Stat(res.ConfigPath); err != nil {
		t.Errorf("config.json missing: %v", err)
	}
	if _, err := os.Stat(res.LocalPath); err != nil {
		t.Errorf("local.json missing: %v", err)
	}
}

func TestInitDotDirAutoConnect(t *testing.T) {
	for _, tc := range []struct {
		name          string
		globalConfig  string
		autoConnect   string
		wantWritten   bool
		wantFileValue string
		wantResolved  string
	}{
		{name: "default inherit built-in lazy", wantResolved: "lazy"},
		{name: "default inherit global eager", globalConfig: `{"auto_connect":"eager"}`, wantResolved: "eager"},
		{name: "blank inherit global manual", globalConfig: `{"auto_connect":"manual"}`, autoConnect: "  ", wantResolved: "manual"},
		{name: "explicit eager normalized override global manual", globalConfig: `{"auto_connect":"manual"}`, autoConnect: " Eager ", wantWritten: true, wantFileValue: "eager", wantResolved: "eager"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			projectRoot := t.TempDir()
			emptyHome := t.TempDir()
			if tc.globalConfig != "" {
				writeJSON(t, filepath.Join(emptyHome, "config.json"), tc.globalConfig)
			}
			res, err := InitDotDir(InitOptions{
				TargetRoot:  projectRoot,
				AutoConnect: tc.autoConnect,
			})
			if err != nil {
				t.Fatalf("InitDotDir failed: %v", err)
			}

			raw, err := os.ReadFile(res.ConfigPath)
			if err != nil {
				t.Fatalf("read config.json: %v", err)
			}
			var fc FileConfig
			if err := json.Unmarshal(raw, &fc); err != nil {
				t.Fatalf("parse config.json: %v", err)
			}
			if !tc.wantWritten {
				if fc.AutoConnect != nil {
					t.Errorf("expected auto_connect omitted in config.json, got %q", *fc.AutoConnect)
				}
			} else if fc.AutoConnect == nil || *fc.AutoConnect != tc.wantFileValue {
				t.Errorf("config.json auto_connect = %v, want %q", fc.AutoConnect, tc.wantFileValue)
			}

			cfg, err := Load(LoadOptions{
				Cwd:        projectRoot,
				Executable: filepath.Join(projectRoot, "nonexistent-bin", "astrbot-mcp"),
				EnvLookup: func(k string) (string, bool) {
					if k == "ASTRBOT_MCP_HOME" {
						return emptyHome, true
					}
					return "", false
				},
			})
			if err != nil {
				t.Fatalf("Load failed: %v", err)
			}
			if cfg.AutoConnect != tc.wantResolved {
				t.Errorf("AutoConnect = %q, want %q", cfg.AutoConnect, tc.wantResolved)
			}
		})
	}
}

func TestInitDotDirRejectsInvalidPoliciesBeforeWriting(t *testing.T) {
	for _, tc := range []struct {
		name string
		opts InitOptions
	}{
		{name: "invalid auto_connect", opts: InitOptions{AutoConnect: "eagre"}},
		{name: "invalid auto_start", opts: InitOptions{AutoStart: "sometimes"}},
		{name: "invalid mode", opts: InitOptions{Mode: "admin"}},
	} {
		t.Run(tc.name+" fresh", func(t *testing.T) {
			projectRoot := t.TempDir()
			opts := tc.opts
			opts.TargetRoot = projectRoot
			if _, err := InitDotDir(opts); err == nil {
				t.Fatal("expected error for invalid policy, got nil")
			}
			dotDir := filepath.Join(projectRoot, DotDirName)
			if _, err := os.Stat(filepath.Join(dotDir, "config.json")); !os.IsNotExist(err) {
				t.Errorf("config.json should not be created on invalid input, stat err = %v", err)
			}
			if _, err := os.Stat(dotDir); !os.IsNotExist(err) {
				t.Errorf("dot dir should not be created on invalid input, stat err = %v", err)
			}
		})

		t.Run(tc.name+" force keeps existing", func(t *testing.T) {
			projectRoot := t.TempDir()
			existingDot := filepath.Join(projectRoot, DotDirName)
			if err := os.MkdirAll(existingDot, 0o755); err != nil {
				t.Fatal(err)
			}
			existingCfg := filepath.Join(existingDot, "config.json")
			const original = `{"url":"http://keep-me:6185","auto_connect":"eager"}` + "\n"
			writeJSON(t, existingCfg, original)

			opts := tc.opts
			opts.TargetRoot = projectRoot
			opts.Force = true
			if _, err := InitDotDir(opts); err == nil {
				t.Fatal("expected error for invalid policy with Force=true, got nil")
			}
			got, err := os.ReadFile(existingCfg)
			if err != nil {
				t.Fatalf("read existing config.json: %v", err)
			}
			if string(got) != original {
				t.Errorf("existing config.json modified on invalid input:\n got: %s\nwant: %s", got, original)
			}
		})
	}
}

func writeJSON(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}
