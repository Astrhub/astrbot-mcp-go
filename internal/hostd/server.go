package hostd

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Astrhub/astrbot-mcp-go/internal/auth"
	"github.com/Astrhub/astrbot-mcp-go/internal/logs"
	"github.com/Astrhub/astrbot-mcp-go/internal/supervisor"
)

// RunOptions configures a persistent CLI host daemon supervising one AstrBot instance.
type RunOptions struct {
	ID          string
	Name        string
	RegistryDir string
	LockDir     string
	LogFile     string
	BufferLines int
	StartOpts   supervisor.StartOptions
}

// Server supervises one AstrBot subprocess and exposes a loopback control API for MCP clients.
type Server struct {
	id           string
	name         string
	registryDir  string
	logFile      string
	controlToken string
	startedAt    time.Time
	sup          *supervisor.Supervisor
	httpClient   *http.Client

	mu            sync.RWMutex
	controlURL    string
	astrbotURL    string
	sessionSecret string
	registryPath  string

	listener net.Listener
	httpSrv  *http.Server
	cancel   context.CancelFunc
	done     chan struct{}
	stopOnce sync.Once
}

// Start launches the supervised AstrBot instance, binds the loopback control API,
// and writes the 0600 registry record.
func Start(ctx context.Context, opts RunOptions) (*Server, error) {
	id := strings.TrimSpace(opts.ID)
	if id == "" {
		var err error
		id, err = NewID()
		if err != nil {
			return nil, fmt.Errorf("generate host id: %w", err)
		}
	}

	name := strings.TrimSpace(opts.Name)
	if name == "" {
		if opts.StartOpts.Dir != "" {
			name = filepath.Base(filepath.Clean(opts.StartOpts.Dir))
		} else {
			name = "astrbot-" + id[:6]
		}
	}

	regDir := strings.TrimSpace(opts.RegistryDir)
	if regDir == "" {
		regDir = filepath.Join(os.TempDir(), "astrbot-mcp", "hosts")
	}
	lockDir := strings.TrimSpace(opts.LockDir)
	if lockDir == "" {
		lockDir = filepath.Dir(regDir)
	}

	controlToken, err := randomSecret(32)
	if err != nil {
		return nil, fmt.Errorf("generate control token: %w", err)
	}

	sup := supervisor.New(lockDir, opts.BufferLines)
	started, err := sup.Start(ctx, opts.StartOpts)
	if err != nil {
		return nil, err
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		_ = sup.Stop(context.Background())
		return nil, fmt.Errorf("listen loopback control API: %w", err)
	}

	controlURL := "http://" + ln.Addr().String()
	srvCtx, cancel := context.WithCancel(context.Background())

	s := &Server{
		id:            id,
		name:          name,
		registryDir:   regDir,
		logFile:       opts.LogFile,
		controlToken:  controlToken,
		startedAt:     time.Now().UTC(),
		sup:           sup,
		httpClient:    &http.Client{Timeout: 15 * time.Second},
		controlURL:    controlURL,
		astrbotURL:    started.BaseURL,
		sessionSecret: started.SessionSecret,
		listener:      ln,
		cancel:        cancel,
		done:          make(chan struct{}),
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/status", s.requireAuth(s.handleStatus))
	mux.HandleFunc("/token", s.requireAuth(s.handleToken))
	mux.HandleFunc("/output", s.requireAuth(s.handleOutput))
	mux.HandleFunc(fileLogsPath, s.requireAuth(s.handleFileLogs))
	mux.HandleFunc("/restart", s.requireAuth(s.handleRestart))
	mux.HandleFunc("/stop", s.requireAuth(s.handleStop))

	s.httpSrv = &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}

	if err := s.writeRegistry(started.PID); err != nil {
		_ = ln.Close()
		_ = sup.Stop(context.Background())
		cancel()
		return nil, err
	}

	go func() {
		_ = s.httpSrv.Serve(ln)
	}()

	go func() {
		select {
		case <-ctx.Done():
			_ = s.Shutdown(context.Background())
		case <-srvCtx.Done():
		}
	}()

	return s, nil
}

// Wait blocks until the host daemon shuts down or ctx requests shutdown.
func (s *Server) Wait(ctx context.Context) {
	select {
	case <-s.done:
	case <-ctx.Done():
		_ = s.Shutdown(context.Background())
		<-s.done
	}
}

// Run blocks until either ctx is canceled or a /stop?shutdown_host=true request arrives.
func (s *Server) Run(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return s.Shutdown(context.Background())
	case <-s.done:
		return nil
	}
}

// Info returns the public metadata of this running host server.
func (s *Server) Info() PublicInfo {
	st := s.statusSnapshot()
	return PublicInfo{
		ID:          st.ID,
		Name:        st.Name,
		HostPID:     st.HostPID,
		ControlURL:  st.ControlURL,
		AstrBotURL:  st.AstrBotURL,
		AstrBotPID:  st.Process.PID,
		Running:     st.Process.Running,
		Dir:         st.Dir,
		AstrBotRoot: st.AstrBotRoot,
		LogFile:     st.LogFile,
		StartedAt:   st.StartedAt,
		ExitedAt:    st.Process.ExitedAt,
		ExitError:   st.Process.ExitError,
		RegistryDir: s.registryDir,
	}
}

// Shutdown stops the control HTTP server, removes the registry record, and terminates AstrBot.
func (s *Server) Shutdown(ctx context.Context) error {
	var stopErr error
	s.stopOnce.Do(func() {
		shutCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()

		_ = s.httpSrv.Shutdown(shutCtx)
		stopErr = s.sup.Stop(shutCtx)

		s.mu.RLock()
		regPath := s.registryPath
		s.mu.RUnlock()
		if regPath != "" {
			_ = os.Remove(regPath)
		}

		s.mu.RLock()
		c := s.cancel
		s.mu.RUnlock()
		if c != nil {
			c()
		}
		close(s.done)
	})
	return stopErr
}

func (s *Server) writeRegistry(astrbotPID int) error {
	st := s.sup.Status()
	rec := Record{
		ID:           s.id,
		Name:         s.name,
		HostPID:      os.Getpid(),
		ControlURL:   s.controlURL,
		ControlToken: s.controlToken,
		AstrBotURL:   s.astrbotURL,
		AstrBotPID:   astrbotPID,
		Dir:          st.Dir,
		AstrBotRoot:  st.AstrBotRoot,
		LogFile:      s.logFile,
		StartedAt:    s.startedAt,
	}
	path, err := WriteRecord(s.registryDir, rec)
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.registryPath = path
	s.mu.Unlock()
	return nil
}

func (s *Server) requireAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		got := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if subtle.ConstantTimeCompare([]byte(got), []byte(s.controlToken)) != 1 {
			writeJSONError(w, http.StatusUnauthorized, "invalid host control token")
			return
		}
		next(w, r)
	}
}

func (s *Server) statusSnapshot() HostStatus {
	s.mu.RLock()
	baseURL := s.astrbotURL
	ctrlURL := s.controlURL
	s.mu.RUnlock()
	procSt := s.sup.Status()
	return HostStatus{
		ID:          s.id,
		Name:        s.name,
		HostPID:     os.Getpid(),
		ControlURL:  ctrlURL,
		AstrBotURL:  baseURL,
		Dir:         procSt.Dir,
		AstrBotRoot: procSt.AstrBotRoot,
		LogFile:     s.logFile,
		StartedAt:   s.startedAt,
		Process:     procSt,
	}
}

func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	writeJSONOK(w, s.statusSnapshot())
}

// handleToken exchanges the host's in-memory desktop-session secret for a Dashboard JWT.
func (s *Server) handleToken(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	s.mu.RLock()
	baseURL := s.astrbotURL
	secret := s.sessionSecret
	s.mu.RUnlock()

	if baseURL == "" || secret == "" {
		writeJSONError(w, http.StatusServiceUnavailable, "managed AstrBot session secret unavailable")
		return
	}

	req, err := http.NewRequestWithContext(r.Context(), http.MethodPost, baseURL+"/api/v1/auth/desktop-session", nil)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	req.Header.Set(auth.DesktopSessionHeader, secret)

	resp, err := s.httpClient.Do(req)
	if err != nil {
		writeJSONError(w, http.StatusBadGateway, fmt.Sprintf("exchange desktop-session with AstrBot: %v", err))
		return
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		writeJSONError(w, http.StatusBadGateway, err.Error())
		return
	}
	var env struct {
		Status  string         `json:"status"`
		Message string         `json:"message"`
		Data    map[string]any `json:"data"`
	}
	if err := json.Unmarshal(body, &env); err != nil {
		writeJSONError(w, http.StatusBadGateway, fmt.Sprintf("invalid desktop-session response (HTTP %d)", resp.StatusCode))
		return
	}
	if resp.StatusCode >= 400 || env.Status == "error" {
		writeJSONError(w, http.StatusBadGateway, fmt.Sprintf("desktop-session rejected: %s", env.Message))
		return
	}
	tok, _ := env.Data["token"].(string)
	user, _ := env.Data["username"].(string)
	if tok == "" {
		writeJSONError(w, http.StatusBadGateway, "desktop-session response missing token")
		return
	}

	writeJSONOK(w, map[string]any{
		"token":    tok,
		"username": user,
		"base_url": baseURL,
	})
}

func (s *Server) handleFileLogs(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	var query logs.FileQuery
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&query); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid file log query")
		return
	}
	read := s.sup.FileLogReader()
	result, err := read(r.Context(), query)
	if err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, supervisor.ErrFileScanBusy) {
			status = http.StatusTooManyRequests
		}
		writeJSONError(w, status, err.Error())
		return
	}
	writeJSONOK(w, result)
}

func (s *Server) handleOutput(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	lines := 100
	if raw := r.URL.Query().Get("lines"); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			lines = n
		}
	}
	stream := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("stream")))
	all := s.sup.TailOutput(max(lines*2, 200))
	filtered := make([]supervisor.OutputLine, 0, len(all))
	for _, l := range all {
		if stream != "" && stream != "all" && l.Stream != stream {
			continue
		}
		filtered = append(filtered, l)
	}
	if len(filtered) > lines {
		filtered = filtered[len(filtered)-lines:]
	}
	writeJSONOK(w, map[string]any{
		"status": s.sup.Status(),
		"lines":  filtered,
	})
}

func (s *Server) handleRestart(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	restarted, err := s.sup.Restart(r.Context())
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}

	s.mu.Lock()
	s.astrbotURL = restarted.BaseURL
	s.sessionSecret = restarted.SessionSecret
	s.mu.Unlock()
	if err := s.writeRegistry(restarted.PID); err != nil {
		writeJSONError(w, http.StatusInternalServerError, fmt.Sprintf("AstrBot restarted but registry update failed: %v", err))
		return
	}

	writeJSONOK(w, s.statusSnapshot())
}

func (s *Server) handleStop(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	shutdownHost := r.URL.Query().Get("shutdown_host") != "false"
	if !shutdownHost {
		if err := s.sup.Stop(r.Context()); err != nil {
			writeJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSONOK(w, map[string]any{
			"stopped_astrbot": true,
			"shutdown_host":   false,
		})
		return
	}

	if err := s.sup.Stop(r.Context()); err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}

	writeJSONOK(w, map[string]any{
		"stopped_astrbot": true,
		"shutdown_host":   true,
	})
	if flusher, ok := w.(http.Flusher); ok {
		flusher.Flush()
	}
	go func() {
		time.Sleep(50 * time.Millisecond)
		_ = s.Shutdown(context.Background())
	}()
}

func writeJSONOK(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func writeJSONError(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"error": msg,
	})
}

// StartDetached spawns a background `astrbot-mcp host run` daemon and waits until
// it registers and reports AstrBot ready.
func StartDetached(ctx context.Context, exePath string, opts RunOptions) (Record, PublicInfo, error) {
	if exePath == "" {
		var err error
		exePath, err = os.Executable()
		if err != nil {
			return Record{}, PublicInfo{}, fmt.Errorf("locate executable: %w", err)
		}
	}
	id := strings.TrimSpace(opts.ID)
	if id == "" {
		var err error
		id, err = NewID()
		if err != nil {
			return Record{}, PublicInfo{}, err
		}
	}
	regDir := strings.TrimSpace(opts.RegistryDir)
	if regDir == "" {
		regDir = filepath.Join(os.TempDir(), "astrbot-mcp", "hosts")
	}
	if err := os.MkdirAll(regDir, 0o700); err != nil {
		return Record{}, PublicInfo{}, fmt.Errorf("create host registry dir: %w", err)
	}

	logPath := opts.LogFile
	if logPath == "" {
		logPath = filepath.Join(regDir, id+".log")
	}

	args := []string{
		"host", "run",
		"--id", id,
		"--registry-dir", regDir,
		"--log-file", logPath,
	}
	if opts.LockDir != "" {
		args = append(args, "--lock-dir", opts.LockDir)
	}
	if opts.BufferLines > 0 {
		args = append(args, "--buffer-lines", strconv.Itoa(opts.BufferLines))
	}
	if opts.Name != "" {
		args = append(args, "--name", opts.Name)
	}
	if opts.StartOpts.Dir != "" {
		args = append(args, "--dir", opts.StartOpts.Dir)
	}
	if opts.StartOpts.Cmd != "" {
		args = append(args, "--cmd", opts.StartOpts.Cmd)
	}
	if opts.StartOpts.Python != "" {
		args = append(args, "--python", opts.StartOpts.Python)
	}
	if opts.StartOpts.Host != "" {
		args = append(args, "--host", opts.StartOpts.Host)
	}
	args = append(args, "--port", strconv.Itoa(opts.StartOpts.Port))
	if opts.StartOpts.AstrBotRoot != "" {
		args = append(args, "--astrbot-root", opts.StartOpts.AstrBotRoot)
	}
	if opts.StartOpts.WebUIDir != "" {
		args = append(args, "--webui-dir", opts.StartOpts.WebUIDir)
	}
	if opts.StartOpts.StartupTimeout > 0 {
		args = append(args, "--startup-timeout", strconv.Itoa(int(opts.StartOpts.StartupTimeout.Seconds())))
	}

	hostPID, err := spawnDetached(exePath, args, logPath)
	if err != nil {
		return Record{}, PublicInfo{}, fmt.Errorf("spawn detached host daemon: %w", err)
	}

	timeout := opts.StartOpts.StartupTimeout
	if timeout <= 0 {
		timeout = 90 * time.Second
	}
	// Give the host daemon slightly more margin than its internal AstrBot startup timeout.
	waitCtx, cancel := context.WithTimeout(ctx, timeout+10*time.Second)
	defer cancel()

	reg := NewRegistry(regDir)
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()

	for {
		select {
		case <-waitCtx.Done():
			logTail := readTail(logPath, 40)
			if logTail != "" {
				return Record{}, PublicInfo{}, fmt.Errorf("timed out waiting for detached host %s: %w\n--- host log ---\n%s", id, waitCtx.Err(), logTail)
			}
			return Record{}, PublicInfo{}, fmt.Errorf("timed out waiting for detached host %s: %w", id, waitCtx.Err())
		case <-ticker.C:
			if rec, info, err := reg.Find(waitCtx, id); err == nil {
				return rec, info, nil
			}
			if !isProcessAlive(hostPID) {
				logTail := readTail(logPath, 60)
				if logTail != "" {
					return Record{}, PublicInfo{}, fmt.Errorf("detached host exited before becoming ready:\n%s", logTail)
				}
				return Record{}, PublicInfo{}, fmt.Errorf("detached host (pid=%d) exited before becoming ready", hostPID)
			}
		}
	}
}

func readTail(path string, maxLines int) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	lines := strings.Split(strings.TrimRight(string(b), "\r\n"), "\n")
	if len(lines) > maxLines {
		lines = lines[len(lines)-maxLines:]
	}
	return strings.TrimSpace(strings.Join(lines, "\n"))
}

// ValidateStartError ensures callers surface useful context when startup fails.
func ValidateStartError(err error) error {
	if errors.Is(err, context.Canceled) {
		return fmt.Errorf("host startup canceled")
	}
	return err
}
