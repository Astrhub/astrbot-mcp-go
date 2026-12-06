// Package auth manages AstrBot Dashboard JWT authentication, TOTP generation,
// desktop-session token exchange, and API key fallback.
package auth

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

// DesktopSessionHeader is the HTTP header carrying the managed desktop session secret.
const DesktopSessionHeader = "X-AstrBot-Desktop-Session"

// Mode identifies how the MCP server authenticates against AstrBot.
type Mode string

const (
	ModeNone           Mode = "none"
	ModeDesktopSession Mode = "desktop_session"
	ModeHosted         Mode = "hosted"
	ModePassword       Mode = "password"
	ModeJWT            Mode = "jwt"
	ModeAPIKey         Mode = "api_key"
)

// AttachOptions configures Attach-mode authentication credentials.
type AttachOptions struct {
	BaseURL    string
	Username   string
	Password   string
	TOTPSecret string
	TOTPCode   string
	JWT        string
	APIKey     string
	Quart      bool
}

// TokenProvider obtains a fresh Dashboard JWT and its username from a hosted AstrBot daemon.
type TokenProvider func(ctx context.Context) (token, username string, err error)

// Status is a non-sensitive snapshot of current authentication state.
type Status struct {
	Mode          Mode       `json:"mode"`
	BaseURL       string     `json:"base_url,omitempty"`
	Username      string     `json:"username,omitempty"`
	HasToken      bool       `json:"has_token"`
	TokenExpires  *time.Time `json:"token_expires_at,omitempty"`
	FullPrivilege bool       `json:"full_privilege"`
	Note          string     `json:"note,omitempty"`
}

// Manager handles Dashboard JWT acquisition, caching, single-flight refresh, and API Key fallback.
type Manager struct {
	httpClient *http.Client

	mu             sync.RWMutex
	refreshMu      sync.Mutex
	mode           Mode
	baseURL        string
	quart          bool
	username       string
	password       string
	totpSecret     string
	oneTimeCode    string
	desktopKey     string
	hostedProvider TokenProvider
	apiKey         string
	jwtToken       string
	jwtExpiresAt   time.Time
	jwtUsername    string
}

// NewManager creates an unconfigured authentication manager.
func NewManager(httpClient *http.Client) *Manager {
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 30 * time.Second}
	}
	return &Manager{
		httpClient: httpClient,
		mode:       ModeNone,
	}
}

// ConfigureDesktopSession switches authentication to Managed desktop-session exchange.
func (m *Manager) ConfigureDesktopSession(baseURL, secret string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.mode = ModeDesktopSession
	m.baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	m.desktopKey = strings.TrimSpace(secret)
	m.hostedProvider = nil
	m.username = ""
	m.password = ""
	m.totpSecret = ""
	m.oneTimeCode = ""
	m.apiKey = ""
	m.jwtToken = ""
	m.jwtExpiresAt = time.Time{}
	m.jwtUsername = ""
}

// ConfigureHosted switches authentication to a hosted daemon that can mint fresh Dashboard JWTs.
func (m *Manager) ConfigureHosted(baseURL string, provider TokenProvider) error {
	baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if baseURL == "" {
		return fmt.Errorf("base URL is required")
	}
	if provider == nil {
		return fmt.Errorf("hosted token provider is required")
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	m.mode = ModeHosted
	m.baseURL = baseURL
	m.hostedProvider = provider
	m.desktopKey = ""
	m.username = ""
	m.password = ""
	m.totpSecret = ""
	m.oneTimeCode = ""
	m.apiKey = ""
	m.jwtToken = ""
	m.jwtExpiresAt = time.Time{}
	m.jwtUsername = ""
	return nil
}

// ConfigureAttach switches authentication to Attach mode (JWT, username/password, or API Key).
func (m *Manager) ConfigureAttach(opts AttachOptions) error {
	baseURL := strings.TrimRight(strings.TrimSpace(opts.BaseURL), "/")
	if baseURL == "" {
		return fmt.Errorf("base URL is required")
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	m.baseURL = baseURL
	m.quart = opts.Quart
	m.desktopKey = ""
	m.hostedProvider = nil
	m.username = strings.TrimSpace(opts.Username)
	m.password = opts.Password
	m.totpSecret = strings.TrimSpace(opts.TOTPSecret)
	m.oneTimeCode = strings.TrimSpace(opts.TOTPCode)
	m.apiKey = strings.TrimSpace(opts.APIKey)
	m.jwtToken = ""
	m.jwtExpiresAt = time.Time{}
	m.jwtUsername = ""

	switch {
	case strings.TrimSpace(opts.JWT) != "":
		tok := strings.TrimSpace(opts.JWT)
		m.mode = ModeJWT
		m.jwtToken = tok
		m.jwtUsername, m.jwtExpiresAt = parseJWTClaims(tok)
	case m.username != "" && m.password != "":
		m.mode = ModePassword
	case m.apiKey != "":
		m.mode = ModeAPIKey
	default:
		m.mode = ModeNone
	}
	return nil
}

// Reset clears active credentials and tokens.
func (m *Manager) Reset() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.mode = ModeNone
	m.baseURL = ""
	m.username = ""
	m.password = ""
	m.totpSecret = ""
	m.oneTimeCode = ""
	m.desktopKey = ""
	m.hostedProvider = nil
	m.apiKey = ""
	m.jwtToken = ""
	m.jwtExpiresAt = time.Time{}
	m.jwtUsername = ""
}

// Status returns current non-sensitive authentication metadata.
func (m *Manager) Status() Status {
	m.mu.RLock()
	defer m.mu.RUnlock()

	st := Status{
		Mode:          m.mode,
		BaseURL:       m.baseURL,
		Username:      m.jwtUsername,
		FullPrivilege: m.mode == ModeDesktopSession || m.mode == ModeHosted || m.mode == ModePassword || m.mode == ModeJWT,
	}
	if st.Username == "" {
		st.Username = m.username
	}
	switch m.mode {
	case ModeAPIKey:
		st.HasToken = m.apiKey != ""
		st.FullPrivilege = false
		st.Note = "API Key mode cannot access JWT-only scopes (system/logs/trace/stats/tool/kb); use username/password or Managed mode for full auditing."
	case ModeDesktopSession, ModeHosted, ModePassword, ModeJWT:
		st.HasToken = m.jwtToken != ""
		if !m.jwtExpiresAt.IsZero() {
			exp := m.jwtExpiresAt
			st.TokenExpires = &exp
		}
	}
	return st
}

// EnsureAuthenticated proactively obtains a JWT if using desktop-session or password login.
func (m *Manager) EnsureAuthenticated(ctx context.Context) error {
	_, _, err := m.header(ctx, false, "")
	return err
}

// ApplyToRequest sets the appropriate Authorization header and returns the token used.
func (m *Manager) ApplyToRequest(ctx context.Context, req *http.Request) (string, error) {
	name, val, err := m.header(ctx, false, "")
	if err != nil {
		return "", err
	}
	if name != "" && val != "" {
		req.Header.Set(name, val)
	}
	return val, nil
}

// Refresh forces a single-flight token re-acquisition when failedHeader was rejected with 401.
func (m *Manager) Refresh(ctx context.Context, failedHeader string) error {
	_, _, err := m.header(ctx, true, failedHeader)
	return err
}

func (m *Manager) header(ctx context.Context, forceRefresh bool, failedHeader string) (string, string, error) {
	m.mu.RLock()
	mode := m.mode
	token := m.jwtToken
	expires := m.jwtExpiresAt
	apiKey := m.apiKey
	m.mu.RUnlock()

	switch mode {
	case ModeNone:
		return "", "", nil
	case ModeAPIKey:
		if apiKey == "" {
			return "", "", fmt.Errorf("api key is empty")
		}
		if forceRefresh {
			return "", "", fmt.Errorf("api key rejected (401); check key validity or switch to Dashboard JWT")
		}
		return "Authorization", "ApiKey " + apiKey, nil
	case ModeJWT:
		if token == "" {
			return "", "", fmt.Errorf("jwt token is empty")
		}
		if forceRefresh {
			return "", "", fmt.Errorf("pre-configured JWT rejected (401); reconnect with fresh JWT or username/password")
		}
		return "Authorization", "Bearer " + token, nil
	case ModeDesktopSession, ModeHosted, ModePassword:
		if !forceRefresh && token != "" && (expires.IsZero() || time.Until(expires) > 5*time.Minute) {
			return "Authorization", "Bearer " + token, nil
		}
		return m.refreshSingleFlight(ctx, forceRefresh, failedHeader)
	default:
		return "", "", fmt.Errorf("unsupported auth mode %q", mode)
	}
}

func (m *Manager) refreshSingleFlight(ctx context.Context, forceRefresh bool, failedHeader string) (string, string, error) {
	m.refreshMu.Lock()
	defer m.refreshMu.Unlock()

	m.mu.RLock()
	mode := m.mode
	baseURL := m.baseURL
	quart := m.quart
	curToken := m.jwtToken
	expires := m.jwtExpiresAt
	desktopKey := m.desktopKey
	hostedProvider := m.hostedProvider
	username := m.username
	password := m.password
	totpSecret := m.totpSecret
	oneTimeCode := m.oneTimeCode
	m.mu.RUnlock()

	// Another goroutine may have already refreshed the token while we waited on refreshMu.
	if curToken != "" {
		curHeader := "Bearer " + curToken
		notExpired := expires.IsZero() || time.Until(expires) > 5*time.Minute
		if notExpired && (!forceRefresh || (failedHeader != "" && failedHeader != curHeader)) {
			return "Authorization", curHeader, nil
		}
	}

	var (
		newToken string
		user     string
		err      error
	)
	switch mode {
	case ModeDesktopSession:
		newToken, user, err = m.exchangeDesktopSession(ctx, baseURL, desktopKey)
	case ModeHosted:
		if hostedProvider == nil {
			return "", "", fmt.Errorf("hosted token provider is not configured")
		}
		newToken, user, err = hostedProvider(ctx)
	case ModePassword:
		code := oneTimeCode
		if code == "" && totpSecret != "" {
			code, err = GenerateTOTP(totpSecret, time.Now())
			if err != nil {
				return "", "", fmt.Errorf("generate TOTP code: %w", err)
			}
		}
		path := "/api/v1/auth/login"
		if quart {
			path = "/api/auth/login"
		}
		newToken, user, err = m.loginWithPassword(ctx, baseURL+path, username, password, code)
	default:
		return "", "", fmt.Errorf("cannot refresh auth mode %q", mode)
	}
	if err != nil {
		return "", "", err
	}

	claimUser, exp := parseJWTClaims(newToken)
	if claimUser != "" {
		user = claimUser
	}

	m.mu.Lock()
	m.jwtToken = newToken
	m.jwtExpiresAt = exp
	if user != "" {
		m.jwtUsername = user
	}
	// Consume one-time manual TOTP code after successful login.
	m.oneTimeCode = ""
	m.mu.Unlock()

	return "Authorization", "Bearer " + newToken, nil
}

type authEnvelope struct {
	Status  string         `json:"status"`
	Message string         `json:"message"`
	Data    map[string]any `json:"data"`
}

func (m *Manager) exchangeDesktopSession(ctx context.Context, baseURL, secret string) (string, string, error) {
	if baseURL == "" || secret == "" {
		return "", "", fmt.Errorf("desktop session base URL and secret are required")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+"/api/v1/auth/desktop-session", nil)
	if err != nil {
		return "", "", err
	}
	req.Header.Set(DesktopSessionHeader, secret)

	resp, err := m.httpClient.Do(req)
	if err != nil {
		return "", "", fmt.Errorf("desktop-session request failed: %w", err)
	}
	defer resp.Body.Close()

	return decodeAuthTokenResponse("desktop-session", resp)
}

func (m *Manager) loginWithPassword(ctx context.Context, loginURL, username, password, totpCode string) (string, string, error) {
	if loginURL == "" || username == "" || password == "" {
		return "", "", fmt.Errorf("base URL, username, and password are required for login")
	}
	payload := map[string]any{
		"username": username,
		"password": password,
	}
	if totpCode != "" {
		payload["code"] = totpCode
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return "", "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, loginURL, bytes.NewReader(raw))
	if err != nil {
		return "", "", err
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := m.httpClient.Do(req)
	if err != nil {
		return "", "", fmt.Errorf("dashboard login request failed: %w", err)
	}
	defer resp.Body.Close()

	return decodeAuthTokenResponse("login", resp)
}

func decodeAuthTokenResponse(op string, resp *http.Response) (string, string, error) {
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", "", fmt.Errorf("read %s response: %w", op, err)
	}

	var env authEnvelope
	if err := json.Unmarshal(body, &env); err != nil {
		return "", "", fmt.Errorf("%s failed (HTTP %d): %s", op, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	if resp.StatusCode >= 400 || env.Status == "error" {
		if env.Data != nil {
			if reqTotp, ok := env.Data["totp_required"].(bool); ok && reqTotp {
				return "", "", fmt.Errorf("%s requires TOTP 2FA code: pass totp_code or configure ASTRBOT_TOTP_SECRET", op)
			}
		}
		msg := strings.TrimSpace(env.Message)
		if msg == "" {
			msg = http.StatusText(resp.StatusCode)
		}
		return "", "", fmt.Errorf("%s failed (HTTP %d): %s", op, resp.StatusCode, msg)
	}

	token, _ := env.Data["token"].(string)
	token = strings.TrimSpace(token)
	if token == "" {
		return "", "", fmt.Errorf("%s response did not contain a JWT token", op)
	}
	username, _ := env.Data["username"].(string)
	return token, strings.TrimSpace(username), nil
}

func parseJWTClaims(token string) (string, time.Time) {
	parts := strings.Split(token, ".")
	if len(parts) < 2 {
		return "", time.Time{}
	}
	payloadBytes, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return "", time.Time{}
	}
	var claims struct {
		Username string  `json:"username"`
		Exp      float64 `json:"exp"`
	}
	if err := json.Unmarshal(payloadBytes, &claims); err != nil {
		return "", time.Time{}
	}
	var exp time.Time
	if claims.Exp > 0 {
		exp = time.Unix(int64(claims.Exp), 0).UTC()
	}
	return claims.Username, exp
}
