//go:build e2e

package anamericano

import (
	"context"
	"fmt"
	"log"
	"os"
	"testing"
	"time"

	"github.com/joho/godotenv"
	"github.com/sunrin-ana/anamericano-golang"
)

func TestPermissionLifecycle(t *testing.T) {
	if err := godotenv.Load(".env"); err != nil {
		log.Fatal("Error loading .env file")
	}
	code := os.Getenv("ANAMERICANO_E2E_MASTERCODE")
	namespace := "ana"
	relation := "isdt"
	subjectID := "hanul"

	if code == "" || namespace == "" ||
		relation == "" || subjectID == "" {
		t.Fatal("E2E environment variables are required")
	}

	client := anamericano.NewClient(
		&anamericano.MasterCodeTokenAuth{
			Code: code,
		},
		nil,
	)

	ctx, cancel := context.WithTimeout(
		context.Background(),
		60*time.Second,
	)
	defer cancel()

	objectID := fmt.Sprintf(
		"e2e-%d",
		time.Now().UnixNano(),
	)

	writeReq := &anamericano.PermissionWriteRequest{
		ObjectNamespace: namespace,
		ObjectID:        objectID,
		Relation:        relation,
		SubjectType:     "user",
		SubjectID:       subjectID,
	}

	// 1. 권한 생성
	_, err := client.WritePermission(ctx, writeReq)
	if err != nil {
		t.Fatalf("WritePermission failed: %v", err)
	}

	// 테스트 실패 시에도 권한 정리
	defer func() {
		err := client.DeletePermission(
			ctx,
			&anamericano.PermissionDeleteRequest{
				ObjectNamespace: namespace,
				ObjectID:        objectID,
				Relation:        relation,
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
		t.Fatal("expected permission to be allowed")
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
