package anamericano

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/valyala/fasthttp"
)

func TestOAuth2ClientCredentialsAuth_TokenCachingAndRefresh(t *testing.T) {
	var tokenRequests atomic.Int32

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("expected POST, got %s", r.Method)
		}
		if got := r.Header.Get("Content-Type"); got != "application/x-www-form-urlencoded" {
			t.Errorf("unexpected content type: %q", got)
		}
		expectedBasic := "Basic " + base64.StdEncoding.EncodeToString([]byte("client-id:client-secret"))
		if got := r.Header.Get("Authorization"); got != expectedBasic {
			t.Errorf("unexpected authorization header: %q", got)
		}
		if err := r.ParseForm(); err != nil {
			t.Fatalf("failed to parse form: %v", err)
		}
		if got := r.Form.Get("grant_type"); got != "client_credentials" {
			t.Errorf("unexpected grant_type: %q", got)
		}
		if got := r.Form.Get("scope"); got != "permission:bootstrap:assignment permission:bootstrap:member" {
			t.Errorf("unexpected scope: %q", got)
		}

		n := tokenRequests.Add(1)
		resp := map[string]any{
			"access_token": fmt.Sprintf("token-%d", n),
			"token_type":   "Bearer",
			"expires_in":   3600,
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
	}))
	defer server.Close()

	auth := &OAuth2ClientCredentialsAuth{
		ClientID:     "client-id",
		ClientSecret: "client-secret",
		TokenURL:     server.URL + "/oauth2/token",
		Scopes:       []string{"permission:bootstrap:assignment", "permission:bootstrap:member"},
	}

	for i := 0; i < 2; i++ {
		req := fasthttp.AcquireRequest()
		if err := auth.AuthenticateFastHTTP(context.Background(), req); err != nil {
			t.Fatalf("AuthenticateFastHTTP() error = %v", err)
		}
		if got := string(req.Header.Peek("Authorization")); got != "Bearer token-1" {
			t.Errorf("expected cached token, got %q", got)
		}
		fasthttp.ReleaseRequest(req)
	}
	if got := tokenRequests.Load(); got != 1 {
		t.Fatalf("expected 1 token request, got %d", got)
	}

	// 만료된 것으로 표시하면 재발급해야 함
	auth.mu.Lock()
	auth.expiresAt = time.Now().Add(-time.Second)
	auth.mu.Unlock()

	req := fasthttp.AcquireRequest()
	defer fasthttp.ReleaseRequest(req)
	if err := auth.AuthenticateFastHTTP(context.Background(), req); err != nil {
		t.Fatalf("AuthenticateFastHTTP() error = %v", err)
	}
	if got := string(req.Header.Peek("Authorization")); got != "Bearer token-2" {
		t.Errorf("expected refreshed token, got %q", got)
	}
	if got := tokenRequests.Load(); got != 2 {
		t.Fatalf("expected 2 token requests, got %d", got)
	}

	// InvalidateToken 이후에도 재발급해야 함
	auth.InvalidateToken()
	if err := auth.AuthenticateFastHTTP(context.Background(), req); err != nil {
		t.Fatalf("AuthenticateFastHTTP() error = %v", err)
	}
	if got := string(req.Header.Peek("Authorization")); got != "Bearer token-3" {
		t.Errorf("expected reissued token, got %q", got)
	}
	if got := tokenRequests.Load(); got != 3 {
		t.Fatalf("expected 3 token requests, got %d", got)
	}
}

func TestOAuth2ClientCredentialsAuth_ConcurrentSingleFetch(t *testing.T) {
	var tokenRequests atomic.Int32

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tokenRequests.Add(1)
		time.Sleep(30 * time.Millisecond)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"shared-token","token_type":"Bearer","expires_in":3600}`))
	}))
	defer server.Close()

	auth := &OAuth2ClientCredentialsAuth{
		ClientID:     "client-id",
		ClientSecret: "client-secret",
		TokenURL:     server.URL,
		Scopes:       []string{"permission:bootstrap:assignment"},
	}

	const goroutines = 16
	var wg sync.WaitGroup
	errs := make(chan error, goroutines)

	for i := 0; i < goroutines; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			req := fasthttp.AcquireRequest()
			defer fasthttp.ReleaseRequest(req)
			if err := auth.AuthenticateFastHTTP(context.Background(), req); err != nil {
				errs <- err
				return
			}
			if got := string(req.Header.Peek("Authorization")); got != "Bearer shared-token" {
				t.Errorf("unexpected authorization header: %q", got)
			}
		}()
	}

	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("AuthenticateFastHTTP() error = %v", err)
	}

	if got := tokenRequests.Load(); got != 1 {
		t.Fatalf("expected a single token request, got %d", got)
	}
}

func TestOAuth2ClientCredentialsAuth_TokenError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":"invalid_client","error_description":"bad credentials"}`))
	}))
	defer server.Close()

	auth := &OAuth2ClientCredentialsAuth{
		ClientID:     "client-id",
		ClientSecret: "client-secret",
		TokenURL:     server.URL,
	}

	req := fasthttp.AcquireRequest()
	defer fasthttp.ReleaseRequest(req)

	err := auth.AuthenticateFastHTTP(context.Background(), req)
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	var tokenErr *OAuth2TokenError
	if !errors.As(err, &tokenErr) {
		t.Fatalf("expected OAuth2TokenError, got %T", err)
	}
	if tokenErr.StatusCode != http.StatusUnauthorized {
		t.Errorf("expected status 401, got %d", tokenErr.StatusCode)
	}
	if tokenErr.ErrorCode != "invalid_client" {
		t.Errorf("expected error code invalid_client, got %q", tokenErr.ErrorCode)
	}
	if got := string(req.Header.Peek("Authorization")); got != "" {
		t.Errorf("expected no authorization header, got %q", got)
	}
}

func TestOAuth2ClientCredentialsAuth_InvalidConfig(t *testing.T) {
	tests := []struct {
		name string
		auth *OAuth2ClientCredentialsAuth
	}{
		{
			name: "missing client id",
			auth: &OAuth2ClientCredentialsAuth{ClientSecret: "secret", TokenURL: "http://example.com"},
		},
		{
			name: "missing client secret",
			auth: &OAuth2ClientCredentialsAuth{ClientID: "id", TokenURL: "http://example.com"},
		},
		{
			name: "missing token url",
			auth: &OAuth2ClientCredentialsAuth{ClientID: "id", ClientSecret: "secret"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := fasthttp.AcquireRequest()
			defer fasthttp.ReleaseRequest(req)
			if err := tt.auth.AuthenticateFastHTTP(context.Background(), req); err == nil {
				t.Fatal("expected error, got nil")
			}
		})
	}
}
