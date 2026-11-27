package auth

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestGenerateTOTPRFC6238Vector(t *testing.T) {
	// RFC 6238 SHA1 test secret "12345678901234567890" -> Base32 GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ.
	secret := "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ"
	code, err := GenerateTOTP(secret, time.Unix(59, 0).UTC())
	if err != nil {
		t.Fatalf("GenerateTOTP failed: %v", err)
	}
	if code != "287082" {
		t.Fatalf("got TOTP %q, want 287082", code)
	}
}

func TestPasswordLoginCacheAndSingleFlightRefresh(t *testing.T) {
	var loginCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/auth/login" {
			http.NotFound(w, r)
			return
		}
		n := loginCalls.Add(1)
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["username"] != "admin" || body["password"] != "secret-pass" {
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "error", "message": "bad creds"})
			return
		}
		if code, _ := body["code"].(string); len(code) != 6 {
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status":  "error",
				"message": "totp required",
				"data":    map[string]any{"totp_required": true},
			})
			return
		}
		tok := makeTestJWT("admin", time.Now().Add(time.Hour), n)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": "ok",
			"data": map[string]any{
				"token":    tok,
				"username": "admin",
			},
		})
	}))
	defer srv.Close()

	mgr := NewManager(srv.Client())
	err := mgr.ConfigureAttach(AttachOptions{
		BaseURL:    srv.URL,
		Username:   "admin",
		Password:   "secret-pass",
		TOTPSecret: "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ",
	})
	if err != nil {
		t.Fatalf("ConfigureAttach failed: %v", err)
	}

	req1, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/v1/stats", nil)
	hdr1, err := mgr.ApplyToRequest(context.Background(), req1)
	if err != nil {
		t.Fatalf("first ApplyToRequest failed: %v", err)
	}
	req2, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/v1/stats", nil)
	hdr2, err := mgr.ApplyToRequest(context.Background(), req2)
	if err != nil {
		t.Fatalf("second ApplyToRequest failed: %v", err)
	}
	if hdr1 != hdr2 || loginCalls.Load() != 1 {
		t.Fatalf("expected cached token with 1 login call, got calls=%d", loginCalls.Load())
	}

	// Simulate 10 concurrent 401 refreshes sharing the same failed header.
	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := mgr.Refresh(context.Background(), hdr1); err != nil {
				t.Errorf("Refresh failed: %v", err)
			}
		}()
	}
	wg.Wait()

	if loginCalls.Load() != 2 {
		t.Fatalf("expected single-flight refresh to trigger exactly 1 additional login, got total=%d", loginCalls.Load())
	}
}

func TestDesktopSessionExchangeAndAPIKeyFallback(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/auth/desktop-session" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get(DesktopSessionHeader) != "super-secret-desktop-key-0123456789" {
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "error", "message": "invalid"})
			return
		}
		tok := makeTestJWT("desktop-admin", time.Now().Add(24*time.Hour), 1)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": "ok",
			"data":   map[string]any{"token": tok, "username": "desktop-admin"},
		})
	}))
	defer srv.Close()

	mgr := NewManager(srv.Client())
	mgr.ConfigureDesktopSession(srv.URL, "super-secret-desktop-key-0123456789")
	if err := mgr.EnsureAuthenticated(context.Background()); err != nil {
		t.Fatalf("desktop-session exchange failed: %v", err)
	}
	st := mgr.Status()
	if st.Mode != ModeDesktopSession || !st.FullPrivilege || st.Username != "desktop-admin" {
		t.Fatalf("unexpected desktop auth status: %+v", st)
	}

	if err := mgr.ConfigureAttach(AttachOptions{BaseURL: srv.URL, APIKey: "abk_test_key"}); err != nil {
		t.Fatalf("ConfigureAttach APIKey failed: %v", err)
	}
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/v1/plugins", nil)
	used, err := mgr.ApplyToRequest(context.Background(), req)
	if err != nil {
		t.Fatalf("ApplyToRequest APIKey failed: %v", err)
	}
	if used != "ApiKey abk_test_key" || mgr.Status().FullPrivilege {
		t.Fatalf("unexpected APIKey header %q or status %+v", used, mgr.Status())
	}
}

func TestHostedTokenProviderCacheAndSingleFlightRefresh(t *testing.T) {
	var calls atomic.Int32
	mgr := NewManager(nil)
	err := mgr.ConfigureHosted("http://127.0.0.1:6185", func(context.Context) (string, string, error) {
		n := calls.Add(1)
		return makeTestJWT("host-admin", time.Now().Add(time.Hour), n), "host-admin", nil
	})
	if err != nil {
		t.Fatalf("ConfigureHosted failed: %v", err)
	}

	req1, _ := http.NewRequest(http.MethodGet, "http://127.0.0.1:6185/api/v1/stats", nil)
	if _, err := mgr.ApplyToRequest(context.Background(), req1); err != nil {
		t.Fatalf("first hosted ApplyToRequest failed: %v", err)
	}
	req2, _ := http.NewRequest(http.MethodGet, "http://127.0.0.1:6185/api/v1/stats", nil)
	if _, err := mgr.ApplyToRequest(context.Background(), req2); err != nil {
		t.Fatalf("cached hosted ApplyToRequest failed: %v", err)
	}
	if calls.Load() != 1 || req1.Header.Get("Authorization") != req2.Header.Get("Authorization") {
		t.Fatalf("expected one cached hosted token, calls=%d", calls.Load())
	}

	failedHeader := req1.Header.Get("Authorization")
	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := mgr.Refresh(context.Background(), failedHeader); err != nil {
				t.Errorf("hosted Refresh failed: %v", err)
			}
		}()
	}
	wg.Wait()
	if calls.Load() != 2 {
		t.Fatalf("expected one additional hosted token request, calls=%d", calls.Load())
	}
	st := mgr.Status()
	if st.Mode != ModeHosted || !st.FullPrivilege || st.Username != "host-admin" {
		t.Fatalf("unexpected hosted auth status: %+v", st)
	}
}

func makeTestJWT(username string, exp time.Time, seq int32) string {
	hdr := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"HS256","typ":"JWT"}`))
	payloadBytes, _ := json.Marshal(map[string]any{
		"username": username,
		"exp":      exp.Unix(),
		"seq":      seq,
	})
	payload := base64.RawURLEncoding.EncodeToString(payloadBytes)
	return hdr + "." + payload + ".sig"
}
