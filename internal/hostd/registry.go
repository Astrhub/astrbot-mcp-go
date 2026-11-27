// Package hostd implements a persistent local CLI host daemon that supervises
// AstrBot independently of MCP stdio sessions and exposes a loopback control API.
package hostd

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/Astrhub/astrbot-mcp-go/internal/supervisor"
)

// ErrNoHosts reports that no live hosted AstrBot instance matched the request.
var ErrNoHosts = errors.New("no live hosted AstrBot instances found")

// Record is the private on-disk registry entry (0600) written by a running host daemon.
type Record struct {
	ID           string    `json:"id"`
	Name         string    `json:"name"`
	HostPID      int       `json:"host_pid"`
	ControlURL   string    `json:"control_url"`
	ControlToken string    `json:"control_token"`
	AstrBotURL   string    `json:"astrbot_url"`
	AstrBotPID   int       `json:"astrbot_pid"`
	Dir          string    `json:"dir,omitempty"`
	AstrBotRoot  string    `json:"astrbot_root,omitempty"`
	LogFile      string    `json:"log_file,omitempty"`
	StartedAt    time.Time `json:"started_at"`
	RegistryPath string    `json:"-"`
}

// PublicInfo is the non-sensitive summary of a live hosted AstrBot instance.
type PublicInfo struct {
	ID          string     `json:"id"`
	Name        string     `json:"name"`
	HostPID     int        `json:"host_pid"`
	ControlURL  string     `json:"control_url"`
	AstrBotURL  string     `json:"astrbot_url"`
	AstrBotPID  int        `json:"astrbot_pid,omitempty"`
	Running     bool       `json:"running"`
	Dir         string     `json:"dir,omitempty"`
	AstrBotRoot string     `json:"astrbot_root,omitempty"`
	LogFile     string     `json:"log_file,omitempty"`
	StartedAt   time.Time  `json:"started_at"`
	ExitedAt    *time.Time `json:"exited_at,omitempty"`
	ExitError   string     `json:"exit_error,omitempty"`
	RegistryDir string     `json:"registry_dir,omitempty"`
}

// HostStatus is returned by the host daemon GET /status endpoint.
type HostStatus struct {
	ID          string            `json:"id"`
	Name        string            `json:"name"`
	HostPID     int               `json:"host_pid"`
	ControlURL  string            `json:"control_url"`
	AstrBotURL  string            `json:"astrbot_url"`
	Dir         string            `json:"dir,omitempty"`
	AstrBotRoot string            `json:"astrbot_root,omitempty"`
	LogFile     string            `json:"log_file,omitempty"`
	StartedAt   time.Time         `json:"started_at"`
	Process     supervisor.Status `json:"process"`
}

// Registry discovers and resolves live host daemon records across configured host directories.
type Registry struct {
	dirs []string
}

// NewRegistry constructs a Registry scanning the given host directories in order.
func NewRegistry(dirs ...string) *Registry {
	seen := make(map[string]struct{}, len(dirs))
	clean := make([]string, 0, len(dirs))
	for _, d := range dirs {
		d = strings.TrimSpace(d)
		if d == "" {
			continue
		}
		if abs, err := filepath.Abs(d); err == nil {
			d = abs
		}
		if _, ok := seen[d]; ok {
			continue
		}
		seen[d] = struct{}{}
		clean = append(clean, d)
	}
	if len(clean) == 0 {
		clean = append(clean, filepath.Join(os.TempDir(), "astrbot-mcp", "hosts"))
	}
	return &Registry{dirs: clean}
}

// PrimaryDir returns the first registry directory used for writing new host entries.
func (r *Registry) PrimaryDir() string {
	if len(r.dirs) > 0 {
		return r.dirs[0]
	}
	return filepath.Join(os.TempDir(), "astrbot-mcp", "hosts")
}

// WriteRecord persists a host record with 0600 permissions inside dir.
func WriteRecord(dir string, rec Record) (string, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("create host registry dir %s: %w", dir, err)
	}
	path := filepath.Join(dir, rec.ID+".json")
	b, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return "", err
	}
	b = append(b, '\n')
	tmpPath := path + ".tmp"
	if err := os.WriteFile(tmpPath, b, 0o600); err != nil {
		return "", fmt.Errorf("write host registry %s: %w", path, err)
	}
	if runtime.GOOS == "windows" {
		_ = os.Remove(path)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		_ = os.Remove(tmpPath)
		return "", fmt.Errorf("commit host registry %s: %w", path, err)
	}
	return path, nil
}

// Discover scans all configured registry directories, probes live hosts, and prunes dead entries.
func (r *Registry) Discover(ctx context.Context, query, dirFilter string) ([]PublicInfo, error) {
	records, infos := r.scanLive(ctx)
	_ = records

	qLower := strings.ToLower(strings.TrimSpace(query))
	dNorm := normalizePathForCompare(dirFilter)

	out := make([]PublicInfo, 0, len(infos))
	for _, info := range infos {
		if dNorm != "" {
			if normalizePathForCompare(info.Dir) != dNorm && normalizePathForCompare(info.AstrBotRoot) != dNorm {
				continue
			}
		}
		if qLower != "" {
			haystack := strings.ToLower(strings.Join([]string{
				info.ID, info.Name, info.Dir, info.AstrBotRoot, info.AstrBotURL,
			}, " "))
			if !strings.Contains(haystack, qLower) {
				continue
			}
		}
		out = append(out, info)
	}
	return out, nil
}

// Find resolves a live host record by exact ID, unique ID prefix, or exact Name.
// When selector is empty and exactly one live host exists, it returns that host.
func (r *Registry) Find(ctx context.Context, selector string) (Record, PublicInfo, error) {
	records, infos := r.scanLive(ctx)
	if len(records) == 0 {
		return Record{}, PublicInfo{}, fmt.Errorf("%w; start one via 'astrbot-mcp host start' or start_astrbot(persist=true)", ErrNoHosts)
	}

	sel := strings.TrimSpace(selector)
	if sel == "" {
		if len(records) == 1 {
			return records[0], infos[0], nil
		}
		return Record{}, PublicInfo{}, fmt.Errorf("multiple hosted AstrBot instances are running (%s); specify host_id or host_name", formatChoices(infos))
	}

	var matched []int
	for i, rec := range records {
		if rec.ID == sel || strings.EqualFold(rec.Name, sel) {
			matched = append(matched, i)
		}
	}
	if len(matched) == 0 {
		for i, rec := range records {
			if strings.HasPrefix(rec.ID, sel) {
				matched = append(matched, i)
			}
		}
	}
	if len(matched) == 0 {
		return Record{}, PublicInfo{}, fmt.Errorf("hosted AstrBot %q not found; active hosts: %s", sel, formatChoices(infos))
	}
	if len(matched) > 1 {
		var subset []PublicInfo
		for _, idx := range matched {
			subset = append(subset, infos[idx])
		}
		return Record{}, PublicInfo{}, fmt.Errorf("selector %q matched multiple hosts (%s); use full host_id", sel, formatChoices(subset))
	}
	idx := matched[0]
	return records[idx], infos[idx], nil
}

// FindByDir returns a uniquely matching live host for the given AstrBot directory or root.
func (r *Registry) FindByDir(ctx context.Context, dir string) (Record, PublicInfo, error) {
	want := normalizePathForCompare(dir)
	if want == "" {
		return Record{}, PublicInfo{}, fmt.Errorf("AstrBot directory is required")
	}
	records, infos := r.scanLive(ctx)
	var matches []int
	for i, info := range infos {
		if normalizePathForCompare(info.Dir) == want || normalizePathForCompare(info.AstrBotRoot) == want {
			matches = append(matches, i)
		}
	}
	if len(matches) == 0 {
		return Record{}, PublicInfo{}, fmt.Errorf("%w for directory %q", ErrNoHosts, dir)
	}
	if len(matches) > 1 {
		var subset []PublicInfo
		for _, idx := range matches {
			subset = append(subset, infos[idx])
		}
		return Record{}, PublicInfo{}, fmt.Errorf("multiple hosted AstrBot instances match directory %q (%s); specify host_id or host_name", dir, formatChoices(subset))
	}
	idx := matches[0]
	return records[idx], infos[idx], nil
}

func (r *Registry) scanLive(ctx context.Context) ([]Record, []PublicInfo) {
	var (
		records []Record
		infos   []PublicInfo
		seenIDs = make(map[string]struct{})
	)

	for _, dir := range r.dirs {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, ent := range entries {
			if ent.IsDir() || !strings.HasSuffix(ent.Name(), ".json") {
				continue
			}
			fullPath := filepath.Join(dir, ent.Name())
			raw, err := os.ReadFile(fullPath)
			if err != nil {
				continue
			}
			var rec Record
			if err := json.Unmarshal(raw, &rec); err != nil || rec.ID == "" || rec.ControlURL == "" {
				continue
			}
			rec.RegistryPath = fullPath
			if _, dup := seenIDs[rec.ID]; dup {
				continue
			}

			if !isProcessAlive(rec.HostPID) {
				_ = os.Remove(fullPath)
				continue
			}

			probeCtx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
			cli := NewClient(rec.ControlURL, rec.ControlToken)
			st, err := cli.Status(probeCtx)
			cancel()
			if err != nil {
				if !isProcessAlive(rec.HostPID) {
					_ = os.Remove(fullPath)
				}
				continue
			}

			seenIDs[rec.ID] = struct{}{}
			if st.AstrBotURL != "" {
				rec.AstrBotURL = st.AstrBotURL
			}
			if st.Process.PID > 0 {
				rec.AstrBotPID = st.Process.PID
			}
			info := PublicInfo{
				ID:          rec.ID,
				Name:        rec.Name,
				HostPID:     rec.HostPID,
				ControlURL:  rec.ControlURL,
				AstrBotURL:  rec.AstrBotURL,
				AstrBotPID:  st.Process.PID,
				Running:     st.Process.Running,
				Dir:         rec.Dir,
				AstrBotRoot: rec.AstrBotRoot,
				LogFile:     rec.LogFile,
				StartedAt:   rec.StartedAt,
				ExitedAt:    st.Process.ExitedAt,
				ExitError:   st.Process.ExitError,
				RegistryDir: dir,
			}
			records = append(records, rec)
			infos = append(infos, info)
		}
	}

	// Keep stable ordering by start time descending (newest first).
	order := make([]int, len(records))
	for i := range order {
		order[i] = i
	}
	sort.SliceStable(order, func(i, j int) bool {
		return records[order[i]].StartedAt.After(records[order[j]].StartedAt)
	})
	sortedRecs := make([]Record, len(records))
	sortedInfos := make([]PublicInfo, len(infos))
	for i, idx := range order {
		sortedRecs[i] = records[idx]
		sortedInfos[i] = infos[idx]
	}
	return sortedRecs, sortedInfos
}

// NewID generates a short random lowercase hexadecimal host identifier.
func NewID() (string, error) {
	b := make([]byte, 6)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func randomSecret(numBytes int) (string, error) {
	b := make([]byte, numBytes)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func normalizePathForCompare(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	if abs, err := filepath.Abs(p); err == nil {
		p = abs
	}
	if real, err := filepath.EvalSymlinks(p); err == nil {
		p = real
	}
	return filepath.Clean(p)
}

func formatChoices(infos []PublicInfo) string {
	parts := make([]string, 0, len(infos))
	for _, info := range infos {
		parts = append(parts, fmt.Sprintf("%s (%s, %s)", info.ID, info.Name, info.AstrBotURL))
	}
	return strings.Join(parts, ", ")
}
