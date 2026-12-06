// Package supervisor manages the lifecycle, locking, and output capture of a local AstrBot process.
package supervisor

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Astrhub/astrbot-mcp-go/internal/logs"
	"github.com/Astrhub/astrbot-mcp-go/internal/redact"
)

// StartOptions describes how to spawn a Managed AstrBot instance.
type StartOptions struct {
	Dir            string
	Cmd            string
	Python         string
	Host           string
	Port           int
	AstrBotRoot    string
	WebUIDir       string
	StartupTimeout time.Duration
	ExtraEnv       map[string]string
}

// StartResult contains the runtime endpoints and ephemeral session secret of a launched instance.
type StartResult struct {
	PID           int       `json:"pid"`
	BaseURL       string    `json:"base_url"`
	Host          string    `json:"host"`
	Port          int       `json:"port"`
	Dir           string    `json:"dir,omitempty"`
	AstrBotRoot   string    `json:"astrbot_root,omitempty"`
	Command       []string  `json:"command"`
	StartedAt     time.Time `json:"started_at"`
	SessionSecret string    `json:"-"`
}

// Status reports current managed process state.
type Status struct {
	Running     bool       `json:"running"`
	PID         int        `json:"pid,omitempty"`
	BaseURL     string     `json:"base_url,omitempty"`
	Host        string     `json:"host,omitempty"`
	Port        int        `json:"port,omitempty"`
	Dir         string     `json:"dir,omitempty"`
	AstrBotRoot string     `json:"astrbot_root,omitempty"`
	Command     []string   `json:"command,omitempty"`
	StartedAt   *time.Time `json:"started_at,omitempty"`
	ExitedAt    *time.Time `json:"exited_at,omitempty"`
	ExitError   string     `json:"exit_error,omitempty"`
}

// OutputLine represents one captured stdout/stderr line from the managed process.
type OutputLine struct {
	Time   time.Time `json:"time"`
	Stream string    `json:"stream"`
	Text   string    `json:"text"`
}

type ringBuffer struct {
	mu    sync.Mutex
	cap   int
	lines []OutputLine
}

func newRingBuffer(capacity int) *ringBuffer {
	if capacity <= 0 {
		capacity = 2000
	}
	return &ringBuffer{
		cap:   capacity,
		lines: make([]OutputLine, 0, min(capacity, 256)),
	}
}

func (r *ringBuffer) add(stream, text string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	line := OutputLine{
		Time:   time.Now().UTC(),
		Stream: stream,
		Text:   redact.MaskInline(text),
	}
	if len(r.lines) >= r.cap {
		copy(r.lines, r.lines[1:])
		r.lines[len(r.lines)-1] = line
		return
	}
	r.lines = append(r.lines, line)
}

func (r *ringBuffer) reset() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.lines = r.lines[:0]
}

func (r *ringBuffer) tail(n int) []OutputLine {
	r.mu.Lock()
	defer r.mu.Unlock()
	if n <= 0 || n >= len(r.lines) {
		cp := make([]OutputLine, len(r.lines))
		copy(cp, r.lines)
		return cp
	}
	cp := make([]OutputLine, n)
	copy(cp, r.lines[len(r.lines)-n:])
	return cp
}

type lockRecord struct {
	PID         int       `json:"pid"`
	OwnerPID    int       `json:"owner_pid"`
	Host        string    `json:"host"`
	Port        int       `json:"port"`
	Dir         string    `json:"dir,omitempty"`
	AstrBotRoot string    `json:"astrbot_root,omitempty"`
	StartedAt   time.Time `json:"started_at"`
}

// Supervisor manages a single child AstrBot process lifecycle for this MCP session.
type Supervisor struct {
	lockDir string
	buf     *ringBuffer
	probe   *http.Client

	mu       sync.Mutex
	logFiles logs.FileSource
	fileScan sync.Mutex
	cmd      *exec.Cmd
	handle   *procHandle
	doneCh   chan struct{}
	lockPath string
	lastOpts StartOptions
	status   Status
	hasOpts  bool
	stopping bool
}

// New creates a Supervisor storing lockfiles in lockDir and buffering up to bufferLines output lines.
func New(lockDir string, bufferLines int) *Supervisor {
	if lockDir == "" {
		lockDir = filepath.Join(os.TempDir(), "astrbot-mcp")
	}
	return &Supervisor{
		lockDir: lockDir,
		buf:     newRingBuffer(bufferLines),
		probe:   &http.Client{Timeout: 2 * time.Second},
	}
}

// Start launches AstrBot in desktop-managed mode and waits until /api/v1/stats/start-time responds.
func (s *Supervisor) Start(ctx context.Context, opts StartOptions) (StartResult, error) {
	s.mu.Lock()
	if s.status.Running {
		pid := s.status.PID
		url := s.status.BaseURL
		s.mu.Unlock()
		return StartResult{}, fmt.Errorf("a managed AstrBot instance is already running (pid=%d, url=%s); stop or restart it first", pid, url)
	}
	s.mu.Unlock()

	if opts.Host == "" {
		opts.Host = "127.0.0.1"
	}
	if opts.StartupTimeout <= 0 {
		opts.StartupTimeout = 90 * time.Second
	}

	argv, workDir, err := resolveCommand(opts)
	if err != nil {
		return StartResult{}, err
	}

	port := opts.Port
	if port == 0 {
		port, err = pickFreePort(opts.Host)
		if err != nil {
			return StartResult{}, fmt.Errorf("allocate free port on %s: %w", opts.Host, err)
		}
	}

	lockKeyDir := opts.AstrBotRoot
	if lockKeyDir == "" {
		lockKeyDir = workDir
	}
	lockPath, err := s.acquireLock(lockKeyDir)
	if err != nil {
		return StartResult{}, err
	}

	secret, err := randomHex(32)
	if err != nil {
		os.Remove(lockPath)
		return StartResult{}, fmt.Errorf("generate desktop session secret: %w", err)
	}

	cmd := exec.Command(argv[0], argv[1:]...)
	if workDir != "" {
		cmd.Dir = workDir
	}
	configureCommand(cmd)

	envMap := mergeEnv(os.Environ(), map[string]string{
		"ASTRBOT_DESKTOP_MANAGED":        "1",
		"ASTRBOT_DESKTOP_SESSION_SECRET": secret,
		"DASHBOARD_HOST":                 opts.Host,
		"ASTRBOT_DASHBOARD_HOST":         opts.Host,
		"DASHBOARD_PORT":                 strconv.Itoa(port),
		"ASTRBOT_DASHBOARD_PORT":         strconv.Itoa(port),
		"PYTHONUNBUFFERED":               "1",
		"PYTHONIOENCODING":               "utf-8",
	})
	if opts.AstrBotRoot != "" {
		envMap["ASTRBOT_ROOT"] = opts.AstrBotRoot
	}
	if opts.WebUIDir != "" {
		envMap["ASTRBOT_WEBUI_DIR"] = opts.WebUIDir
	}
	for k, v := range opts.ExtraEnv {
		envMap[k] = v
	}
	logFiles, err := processLogSource(workDir, envMap)
	if err != nil {
		os.Remove(lockPath)
		return StartResult{}, fmt.Errorf("resolve AstrBot data directory: %w", err)
	}
	cmd.Env = flattenEnv(envMap)

	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		os.Remove(lockPath)
		return StartResult{}, fmt.Errorf("create stdout pipe: %w", err)
	}
	stderrPipe, err := cmd.StderrPipe()
	if err != nil {
		os.Remove(lockPath)
		return StartResult{}, fmt.Errorf("create stderr pipe: %w", err)
	}

	s.buf.reset()
	if err := cmd.Start(); err != nil {
		os.Remove(lockPath)
		return StartResult{}, fmt.Errorf("start AstrBot (%s): %w", strings.Join(argv, " "), err)
	}

	handle, err := attachProcess(cmd)
	if err != nil {
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
		os.Remove(lockPath)
		return StartResult{}, err
	}

	startedAt := time.Now().UTC()
	baseURL := fmt.Sprintf("http://%s:%d", formatHostForURL(opts.Host), port)
	doneCh := make(chan struct{})

	rec := lockRecord{
		PID:         cmd.Process.Pid,
		OwnerPID:    os.Getpid(),
		Host:        opts.Host,
		Port:        port,
		Dir:         workDir,
		AstrBotRoot: opts.AstrBotRoot,
		StartedAt:   startedAt,
	}
	_ = writeLockRecord(lockPath, rec)

	s.mu.Lock()
	s.cmd = cmd
	s.handle = handle
	s.doneCh = doneCh
	s.lockPath = lockPath
	s.lastOpts = opts
	s.logFiles = logFiles
	s.lastOpts.Port = port
	s.hasOpts = true
	s.stopping = false
	s.status = Status{
		Running:     true,
		PID:         cmd.Process.Pid,
		BaseURL:     baseURL,
		Host:        opts.Host,
		Port:        port,
		Dir:         workDir,
		AstrBotRoot: opts.AstrBotRoot,
		Command:     argv,
		StartedAt:   &startedAt,
	}
	s.mu.Unlock()

	var pipeWG sync.WaitGroup
	pipeWG.Add(2)
	go s.captureStream("stdout", stdoutPipe, &pipeWG)
	go s.captureStream("stderr", stderrPipe, &pipeWG)

	go func() {
		waitErr := cmd.Wait()
		pipeWG.Wait()
		exitedAt := time.Now().UTC()

		s.mu.Lock()
		s.status.Running = false
		s.status.ExitedAt = &exitedAt
		if waitErr != nil && !s.stopping {
			s.status.ExitError = waitErr.Error()
		}
		if s.handle != nil {
			s.handle.close()
			s.handle = nil
		}
		lp := s.lockPath
		s.lockPath = ""
		s.cmd = nil
		s.mu.Unlock()

		if lp != "" {
			_ = os.Remove(lp)
		}
		close(doneCh)
	}()

	if err := s.waitReady(ctx, baseURL, opts.StartupTimeout, doneCh); err != nil {
		_ = s.Stop(context.Background())
		tail := s.FormatTail(50)
		if tail != "" {
			return StartResult{}, fmt.Errorf("%w\n--- recent AstrBot output ---\n%s", err, tail)
		}
		return StartResult{}, err
	}

	return StartResult{
		PID:           cmd.Process.Pid,
		BaseURL:       baseURL,
		Host:          opts.Host,
		Port:          port,
		Dir:           workDir,
		AstrBotRoot:   opts.AstrBotRoot,
		Command:       argv,
		StartedAt:     startedAt,
		SessionSecret: secret,
	}, nil
}

// Stop terminates the managed child process gracefully and waits for exit.
func (s *Supervisor) Stop(ctx context.Context) error {
	s.mu.Lock()
	if !s.status.Running || s.cmd == nil {
		s.mu.Unlock()
		return nil
	}
	s.stopping = true
	handle := s.handle
	doneCh := s.doneCh
	s.mu.Unlock()

	if handle != nil {
		_ = handle.terminate()
	}

	timer := time.NewTimer(8 * time.Second)
	defer timer.Stop()

	select {
	case <-doneCh:
		return nil
	case <-timer.C:
		if handle != nil {
			_ = handle.kill()
		}
		select {
		case <-doneCh:
			return nil
		case <-time.After(3 * time.Second):
			return fmt.Errorf("timed out waiting for AstrBot process to exit after kill")
		}
	case <-ctx.Done():
		if handle != nil {
			_ = handle.kill()
		}
		return ctx.Err()
	}
}

// Restart stops the active managed instance and launches it again with the same options.
func (s *Supervisor) Restart(ctx context.Context) (StartResult, error) {
	s.mu.Lock()
	if !s.hasOpts {
		s.mu.Unlock()
		return StartResult{}, fmt.Errorf("no managed AstrBot instance has been started in this session")
	}
	opts := s.lastOpts
	s.mu.Unlock()

	if err := s.Stop(ctx); err != nil {
		return StartResult{}, fmt.Errorf("stop before restart: %w", err)
	}
	return s.Start(ctx, opts)
}

// Status returns a snapshot of the managed instance state.
func (s *Supervisor) Status() Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.status
}

// ErrFileScanBusy means the same supervisor already owns a running file search.
var ErrFileScanBusy = errors.New("a file log scan is already running for this instance; retry after it finishes")

// FileLogReader pins the current child's files and shares one scan slot across connections and restarts.
func (s *Supervisor) FileLogReader() logs.FileSearch {
	s.mu.Lock()
	files := s.logFiles
	s.mu.Unlock()
	return func(ctx context.Context, query logs.FileQuery) (logs.FileResult, error) {
		if !s.fileScan.TryLock() {
			return logs.FileResult{}, ErrFileScanBusy
		}
		defer s.fileScan.Unlock()
		return files.Search(ctx, query)
	}
}

func processLogSource(workDir string, env map[string]string) (logs.FileSource, error) {
	root := env["ASTRBOT_ROOT"]
	if root == "" && env["ASTRBOT_DESKTOP_CLIENT"] == "1" {
		home := env["HOME"]
		if runtime.GOOS == "windows" {
			home = env["USERPROFILE"]
		}
		if home == "" {
			var err error
			home, err = os.UserHomeDir()
			if err != nil {
				return logs.FileSource{}, err
			}
		}
		root = filepath.Join(home, ".astrbot")
	}
	if !filepath.IsAbs(root) {
		root = filepath.Join(workDir, root)
	}
	dataDir, err := filepath.Abs(filepath.Join(root, "data"))
	return logs.FileSource{DataDir: dataDir, Zone: env["TZ"]}, err
}

// ReadOutput reads status and logs together, rejecting output from a replacement managed process.
func (s *Supervisor) ReadOutput(started *time.Time, n int) (Status, []OutputLine, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if started != nil && started != s.status.StartedAt {
		return Status{}, nil, fmt.Errorf("managed AstrBot changed before reading its output")
	}
	return s.status, s.buf.tail(n), nil
}

// TailOutput returns the latest n lines from the child stdout/stderr ring buffer.
func (s *Supervisor) TailOutput(n int) []OutputLine {
	return s.buf.tail(n)
}

// FormatTail renders the latest n output lines as plain text.
func (s *Supervisor) FormatTail(n int) string {
	lines := s.buf.tail(n)
	if len(lines) == 0 {
		return ""
	}
	var b strings.Builder
	for _, l := range lines {
		fmt.Fprintf(&b, "[%s] %s\n", l.Stream, l.Text)
	}
	return strings.TrimRight(b.String(), "\n")
}

func (s *Supervisor) captureStream(name string, r io.Reader, wg *sync.WaitGroup) {
	defer wg.Done()
	reader := bufio.NewReaderSize(r, 32*1024)
	for {
		line, err := reader.ReadString('\n')
		trimmed := strings.TrimRight(line, "\r\n")
		if trimmed != "" {
			s.buf.add(name, trimmed)
		}
		if err != nil {
			return
		}
	}
}

func (s *Supervisor) waitReady(ctx context.Context, baseURL string, timeout time.Duration, doneCh <-chan struct{}) error {
	deadlineCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	probeURL := baseURL + "/api/v1/stats/start-time"
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()

	for {
		select {
		case <-doneCh:
			st := s.Status()
			if st.ExitError != "" {
				return fmt.Errorf("AstrBot exited before becoming ready: %s", st.ExitError)
			}
			return fmt.Errorf("AstrBot exited cleanly before becoming ready")
		case <-deadlineCtx.Done():
			if errors.Is(deadlineCtx.Err(), context.DeadlineExceeded) {
				return fmt.Errorf("timed out after %s waiting for %s", timeout, probeURL)
			}
			return deadlineCtx.Err()
		case <-ticker.C:
			req, err := http.NewRequestWithContext(deadlineCtx, http.MethodGet, probeURL, nil)
			if err != nil {
				continue
			}
			resp, err := s.probe.Do(req)
			if err != nil {
				continue
			}
			io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return nil
			}
		}
	}
}

func (s *Supervisor) acquireLock(keyDir string) (string, error) {
	if err := os.MkdirAll(s.lockDir, 0o755); err != nil {
		return "", fmt.Errorf("create lock directory %s: %w", s.lockDir, err)
	}
	canonical := keyDir
	if abs, err := filepath.Abs(keyDir); err == nil {
		canonical = abs
	}
	sum := sha256.Sum256([]byte(canonical))
	lockPath := filepath.Join(s.lockDir, "managed-"+hex.EncodeToString(sum[:6])+".lock")

	if data, err := os.ReadFile(lockPath); err == nil {
		var rec lockRecord
		if json.Unmarshal(data, &rec) == nil && rec.PID > 0 && isProcessAlive(rec.PID) {
			return "", fmt.Errorf(
				"another managed AstrBot instance (pid=%d, url=http://%s:%d) already owns data dir %q; connect to it via connect_astrbot or stop it first",
				rec.PID, rec.Host, rec.Port, canonical,
			)
		}
		_ = os.Remove(lockPath)
	}
	return lockPath, nil
}

func writeLockRecord(path string, rec lockRecord) error {
	b, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, b, 0o600)
}

func resolveCommand(opts StartOptions) ([]string, string, error) {
	workDir := strings.TrimSpace(opts.Dir)
	if workDir != "" {
		abs, err := filepath.Abs(workDir)
		if err != nil {
			return nil, "", fmt.Errorf("resolve astrbot dir: %w", err)
		}
		workDir = abs
		info, err := os.Stat(workDir)
		if err != nil || !info.IsDir() {
			return nil, "", fmt.Errorf("astrbot_dir %q does not exist or is not a directory", workDir)
		}
	}

	if strings.TrimSpace(opts.Cmd) != "" {
		argv, err := splitCommand(opts.Cmd)
		if err != nil {
			return nil, "", err
		}
		if len(argv) == 0 {
			return nil, "", fmt.Errorf("cmd is empty")
		}
		return argv, workDir, nil
	}

	if workDir == "" {
		return nil, "", fmt.Errorf("either dir (ASTRBOT_DIR) or cmd (ASTRBOT_CMD) is required to start AstrBot")
	}

	entry := "main.py"
	if _, err := os.Stat(filepath.Join(workDir, entry)); err != nil {
		return nil, "", fmt.Errorf("cannot find %s in %s; provide explicit cmd if using a custom entrypoint", entry, workDir)
	}

	if strings.TrimSpace(opts.Python) != "" {
		return []string{opts.Python, entry}, workDir, nil
	}

	venvCandidates := []string{
		filepath.Join(workDir, ".venv", "bin", "python"),
		filepath.Join(workDir, ".venv", "bin", "python3"),
		filepath.Join(workDir, ".venv", "Scripts", "python.exe"),
	}
	for _, cand := range venvCandidates {
		if st, err := os.Stat(cand); err == nil && !st.IsDir() {
			return []string{cand, entry}, workDir, nil
		}
	}

	if _, err := os.Stat(filepath.Join(workDir, "pyproject.toml")); err == nil {
		if uvPath, err := exec.LookPath("uv"); err == nil {
			return []string{uvPath, "run", entry}, workDir, nil
		}
	}

	if runtime.GOOS == "windows" {
		if py, err := exec.LookPath("python"); err == nil {
			return []string{py, entry}, workDir, nil
		}
	}
	if py3, err := exec.LookPath("python3"); err == nil {
		return []string{py3, entry}, workDir, nil
	}
	if py, err := exec.LookPath("python"); err == nil {
		return []string{py, entry}, workDir, nil
	}
	return nil, "", fmt.Errorf("could not locate Python or uv executable; pass python or cmd explicitly")
}

// splitCommand splits a command string supporting single/double quotes without invoking a shell.
func splitCommand(raw string) ([]string, error) {
	var (
		args    []string
		current strings.Builder
		inQuote rune
		escaped bool
	)
	flush := func() {
		if current.Len() > 0 {
			args = append(args, current.String())
			current.Reset()
		}
	}
	for _, r := range raw {
		if escaped {
			current.WriteRune(r)
			escaped = false
			continue
		}
		if r == '\\' && inQuote != '\'' {
			escaped = true
			continue
		}
		if inQuote != 0 {
			if r == inQuote {
				inQuote = 0
			} else {
				current.WriteRune(r)
			}
			continue
		}
		switch r {
		case '\'', '"':
			inQuote = r
		case ' ', '\t', '\n', '\r':
			flush()
		default:
			current.WriteRune(r)
		}
	}
	if inQuote != 0 {
		return nil, fmt.Errorf("unterminated quote in command %q", raw)
	}
	if escaped {
		current.WriteRune('\\')
	}
	flush()
	return args, nil
}

func pickFreePort(host string) (int, error) {
	ln, err := net.Listen("tcp", net.JoinHostPort(host, "0"))
	if err != nil {
		return 0, err
	}
	defer ln.Close()
	addr, ok := ln.Addr().(*net.TCPAddr)
	if !ok {
		return 0, fmt.Errorf("unexpected listener address %T", ln.Addr())
	}
	return addr.Port, nil
}

func formatHostForURL(host string) string {
	if strings.Contains(host, ":") && !strings.HasPrefix(host, "[") {
		return "[" + host + "]"
	}
	return host
}

func randomHex(numBytes int) (string, error) {
	b := make([]byte, numBytes)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func mergeEnv(base []string, overrides map[string]string) map[string]string {
	m := make(map[string]string, len(base)+len(overrides))
	for _, item := range base {
		k, v, ok := strings.Cut(item, "=")
		if ok {
			m[k] = v
		}
	}
	for k, v := range overrides {
		m[k] = v
	}
	return m
}

func flattenEnv(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k, v := range m {
		out = append(out, k+"="+v)
	}
	return out
}
