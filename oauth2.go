package anamericano

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/valyala/fasthttp"
)

const (
	defaultTokenExpirySkew = 30 * time.Second
	// OAuth2TokenURL AnAccount OAuth2 Token Endpoint URL
	OAuth2TokenURL = baseURL + "/oauth2/token"
)

// OAuth2ClientCredentialsAuth OAuth2 Client Credentials Grant 기반 서비스 인증입니다.
// Access Token을 캐싱하고 만료 전까지 재사용하며, 만료 시 자동으로 재발급합니다.
//
// 주의: 내부에 동기화를 위한 뮤텍스를 포함하므로 값 복사가 아닌 포인터로 사용해야 합니다.
//
// 예시:
//
//	auth := &anamericano.OAuth2ClientCredentialsAuth{
//	    ClientID:     clientID,
//	    ClientSecret: clientSecret,
//	    TokenURL:     tokenURL,
//	    Scopes:       []string{"permission:bootstrap:assignment"},
//	}
//	client := anamericano.NewClient(auth, nil)
type OAuth2ClientCredentialsAuth struct {
	// ClientID OAuth2 Client ID
	ClientID string
	// ClientSecret OAuth2 Client Secret (로그에 출력하지 않아야 합니다)
	ClientSecret string
	// TokenURL OAuth2 Token Endpoint URL
	TokenURL string
	// Scopes 요청할 Scope 목록
	Scopes []string
	// Timeout 토큰 요청 타임아웃 (기본값: 30초)
	Timeout time.Duration

	mu          sync.Mutex
	accessToken string
	expiresAt   time.Time
}

// tokenResponse OAuth2 Token Endpoint 응답을 나타냅니다.
type tokenResponse struct {
	AccessToken string `json:"access_token"`
	TokenType   string `json:"token_type"`
	ExpiresIn   int64  `json:"expires_in"`
	Scope       string `json:"scope"`
}

// OAuth2TokenError OAuth2 토큰 발급 실패 오류를 나타냅니다.
type OAuth2TokenError struct {
	StatusCode       int
	ErrorCode        string
	ErrorDescription string
}

// Error 오류 메시지를 반환합니다.
func (e *OAuth2TokenError) Error() string {
	if e.ErrorCode != "" && e.ErrorDescription != "" {
		return fmt.Sprintf("oauth2 token error %d: %s - %s", e.StatusCode, e.ErrorCode, e.ErrorDescription)
	}
	if e.ErrorCode != "" {
		return fmt.Sprintf("oauth2 token error %d: %s", e.StatusCode, e.ErrorCode)
	}
	return fmt.Sprintf("oauth2 token request failed with status %d", e.StatusCode)
}

// AuthenticateFastHTTP 유효한 서비스 Access Token을 발급/재사용하여 Authorization 헤더를 설정합니다.
func (a *OAuth2ClientCredentialsAuth) AuthenticateFastHTTP(ctx context.Context, req *fasthttp.Request) error {
	token, err := a.getToken(ctx)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	return nil
}

// InvalidateToken 캐시된 Access Token을 무효화합니다.
// 이후 요청 시 토큰을 재발급합니다.
func (a *OAuth2ClientCredentialsAuth) InvalidateToken() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.accessToken = ""
	a.expiresAt = time.Time{}
}

// getToken 캐시된 토큰이 유효하면 재사용하고, 그렇지 않으면 새로 발급합니다.
// 뮤텍스로 동시 요청에서 중복 발급을 방지합니다.
func (a *OAuth2ClientCredentialsAuth) getToken(ctx context.Context) (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()

	if a.accessToken != "" && (a.expiresAt.IsZero() || time.Now().Before(a.expiresAt)) {
		return a.accessToken, nil
	}

	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return "", err
		}
	}

	token, expiresAt, err := a.fetchToken()
	if err != nil {
		return "", err
	}

	a.accessToken = token
	a.expiresAt = expiresAt
	return token, nil
}

// fetchToken OAuth2 Token Endpoint에 Client Credentials Grant 요청을 보냅니다.
func (a *OAuth2ClientCredentialsAuth) fetchToken() (string, time.Time, error) {
	if a.ClientID == "" {
		return "", time.Time{}, fmt.Errorf("oauth2 client id is empty")
	}
	if a.ClientSecret == "" {
		return "", time.Time{}, fmt.Errorf("oauth2 client secret is empty")
	}
	if a.TokenURL == "" {
		return "", time.Time{}, fmt.Errorf("oauth2 token url is empty")
	}

	timeout := a.Timeout
	if timeout <= 0 {
		timeout = defaultTimeout
	}

	form := url.Values{}
	form.Set("grant_type", "client_credentials")
	if len(a.Scopes) > 0 {
		form.Set("scope", strings.Join(a.Scopes, " "))
	}

	req := fasthttp.AcquireRequest()
	resp := fasthttp.AcquireResponse()
	defer fasthttp.ReleaseRequest(req)
	defer fasthttp.ReleaseResponse(resp)

	req.SetRequestURI(a.TokenURL)
	req.Header.SetMethod("POST")
	req.Header.SetContentType("application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	credentials := base64.StdEncoding.EncodeToString([]byte(a.ClientID + ":" + a.ClientSecret))
	req.Header.Set("Authorization", "Basic "+credentials)
	req.SetBodyString(form.Encode())

	if err := fasthttp.DoTimeout(req, resp, timeout); err != nil {
		return "", time.Time{}, fmt.Errorf("failed to request oauth2 access token: %w", err)
	}

	statusCode := resp.StatusCode()
	bodyBytes := resp.Body()

	if statusCode < 200 || statusCode >= 300 {
		var tokenErr struct {
			Error       string `json:"error"`
			Description string `json:"error_description"`
		}
		_ = json.Unmarshal(bodyBytes, &tokenErr)
		return "", time.Time{}, &OAuth2TokenError{
			StatusCode:       statusCode,
			ErrorCode:        tokenErr.Error,
			ErrorDescription: tokenErr.Description,
		}
	}

	var parsed tokenResponse
	if err := json.Unmarshal(bodyBytes, &parsed); err != nil {
		return "", time.Time{}, fmt.Errorf("failed to unmarshal oauth2 token response: %w", err)
	}
	if parsed.AccessToken == "" {
		return "", time.Time{}, fmt.Errorf("oauth2 access token is empty in token response")
	}

	var expiresAt time.Time
	if parsed.ExpiresIn > 0 {
		lifetime := time.Duration(parsed.ExpiresIn) * time.Second
		skew := defaultTokenExpirySkew
		if lifetime/10 < skew {
			skew = lifetime / 10
		}
		expiresAt = time.Now().Add(lifetime - skew)
	}

	return parsed.AccessToken, expiresAt, nil
}
