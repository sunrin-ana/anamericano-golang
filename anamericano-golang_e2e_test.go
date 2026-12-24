//go:build e2e

package anamericano_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/joho/godotenv"
	"github.com/sunrin-ana/anamericano-golang"
)

const userInfoURL = "https://accounts.ana.st/userinfo"

func TestPermissionLifecycle(t *testing.T) {
	if err := godotenv.Load(".env"); err != nil {
		log.Fatal("Error loading .env file")
	}
	token := os.Getenv("ANAMERICANO_E2E_TOKEN")
	clientID := os.Getenv("ANAMERICANO_E2E_CLIENT_ID")
	clientSecret := os.Getenv("ANAMERICANO_E2E_CLIENT_SECRET")
	scopes := strings.Fields(os.Getenv("ANAMERICANO_E2E_SCOPES"))
	namespace := "assignment"
	relation := "owner"

	if token == "" || clientID == "" || clientSecret == "" ||
		len(scopes) == 0 ||
		namespace == "" || relation == "" {
		t.Fatal("E2E environment variables are required")
	}

	serviceClient := anamericano.NewClient(
		&anamericano.OAuth2ClientCredentialsAuth{
			ClientID:     clientID,
			ClientSecret: clientSecret,
			TokenURL:     anamericano.OAuth2TokenURL,
			Scopes:       scopes,
		},
		nil,
	)

	client := anamericano.NewClient(
		&anamericano.OAuthTokenAuth{
			AccessToken: token,
		},
		nil,
	)

	ctx, cancel := context.WithTimeout(
		context.Background(),
		60*time.Second,
	)
	defer cancel()

	// 사용자 정보 서버에서 토큰 소유자의 subject ID 조회
	subjectID, err := fetchUserInfoSubject(ctx, token, userInfoURL)
	if err != nil {
		t.Fatalf("failed to fetch user info: %v", err)
	}

	objectID := fmt.Sprintf(
		"e2e-%d",
		time.Now().UnixNano(),
	)

	// 1. 최초 Owner 등록 (서비스 Access Token 사용)
	bootstrapReq := &anamericano.OwnerRequest{
		ObjectNamespace: namespace,
		ObjectID:        objectID,
		SubjectType:     "user",
		SubjectID:       subjectID,
	}

	if err := serviceClient.BootstrapOwner(ctx, bootstrapReq); err != nil {
		t.Fatalf("BootstrapOwner failed: %v", err)
	}

	// 테스트 실패 시에도 권한 정리
	defer func() {
		err := serviceClient.DeleteOwner(
			ctx,
			&anamericano.OwnerRequest{
				ObjectNamespace: namespace,
				ObjectID:        objectID,
				SubjectType:     "user",
				SubjectID:       subjectID,
			},
		)

		if err != nil {
			t.Errorf("cleanup failed: %v", err)
		}
	}()

	// 2. 권한 확인
	checkReq := &anamericano.PermissionCheckRequest{
		SubjectType:     "user",
		SubjectID:       subjectID,
		Relation:        relation,
		ObjectNamespace: namespace,
		ObjectID:        objectID,
	}

	resp, err := client.CheckPermission(ctx, checkReq)
	if err != nil {
		t.Fatalf("CheckPermission failed: %v", err)
	}

	if !resp.Allowed {
		t.Fatalf("expected permission to be allowed: %s", resp.Message)
	}

	// 3. 권한 조회
	perms, err := client.ReadPermissions(
		ctx,
		&anamericano.PermissionReadRequest{
			ObjectNamespace: namespace,
			ObjectID:        objectID,
		},
	)
	if err != nil {
		t.Fatalf("ReadPermissions failed: %v", err)
	}

	if len(perms) == 0 {
		t.Fatal("expected at least one permission")
	}

	// 4. 권한 확장
	subjects, err := client.ExpandPermissions(
		ctx,
		&anamericano.PermissionExpendRequest{
			ObjectNamespace: namespace,
			ObjectID:        objectID,
			Relation:        relation,
		},
	)
	if err != nil {
		t.Fatalf("ExpandPermissions failed: %v", err)
	}

	expectedSubject := "user:" + subjectID

	found := false
	for _, subject := range subjects {
		if subject == expectedSubject {
			found = true
			break
		}
	}

	if !found {
		t.Fatalf("expected %s in expanded subjects", expectedSubject)
	}
}

func fetchUserInfoSubject(ctx context.Context, token, userInfoURL string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, userInfoURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", err
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("userinfo request failed with status %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	var info struct {
		Sub string `json:"sub"`
	}
	if err := json.Unmarshal(body, &info); err != nil {
		return "", fmt.Errorf("failed to unmarshal userinfo response: %w", err)
	}
	if info.Sub == "" {
		return "", fmt.Errorf("userinfo response has no subject")
	}
	return info.Sub, nil
}
