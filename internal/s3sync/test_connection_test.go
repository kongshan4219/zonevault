package s3sync

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
)

// fakeHeadBucketServer 只实现 HeadBucket 需要的最小行为:按状态码分类
// UPSTREAM_AUTH_FAILED/UPSTREAM_BUCKET_NOT_FOUND(§4.4),不需要 SigV4 验签、
// 不需要真实的 S3 XML——classifyUpstreamErr 只看 HTTP 状态码。
func fakeHeadBucketServer(t *testing.T, status int) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(status)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestTestConnectionNewValidation(t *testing.T) {
	svc, _, _ := newCRUDTestEnv(t)
	cases := []struct {
		name                                                 string
		endpoint, remoteBucket, accessKeyID, secretAccessKey string
	}{
		{"bad endpoint", "ftp://x", "b", "a", "s"},
		{"empty bucket", "https://x", "", "a", "s"},
		{"empty accessKeyId", "https://x", "b", "", "s"},
		{"empty secret", "https://x", "b", "a", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ferr := svc.TestConnectionNew(context.Background(), tc.endpoint, tc.remoteBucket, tc.accessKeyID, tc.secretAccessKey, "")
			if ferr == nil || ferr.Code != CodeInvalidRequest {
				t.Fatalf("TestConnectionNew(%s) error = %v, want %s", tc.name, ferr, CodeInvalidRequest)
			}
		})
	}
}

func TestTestConnectionNewClassifiesUpstreamErrors(t *testing.T) {
	svc, _, _ := newCRUDTestEnv(t)

	okSrv := fakeHeadBucketServer(t, http.StatusOK)
	if ferr := svc.TestConnectionNew(context.Background(), okSrv.URL, "b", "AKID", "secret", ""); ferr != nil {
		t.Fatalf("TestConnectionNew(ok) error = %v, want nil", ferr)
	}

	notFoundSrv := fakeHeadBucketServer(t, http.StatusNotFound)
	if ferr := svc.TestConnectionNew(context.Background(), notFoundSrv.URL, "b", "AKID", "secret", ""); ferr == nil || ferr.Code != CodeUpstreamBucketNotFound {
		t.Fatalf("TestConnectionNew(404) error = %v, want %s", ferr, CodeUpstreamBucketNotFound)
	}

	forbiddenSrv := fakeHeadBucketServer(t, http.StatusForbidden)
	if ferr := svc.TestConnectionNew(context.Background(), forbiddenSrv.URL, "b", "AKID", "secret", ""); ferr == nil || ferr.Code != CodeUpstreamAuthFailed {
		t.Fatalf("TestConnectionNew(403) error = %v, want %s", ferr, CodeUpstreamAuthFailed)
	}

	// 连一个本机上肯定没有监听的端口,模拟"连不上"。
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	deadAddr := listener.Addr().String()
	listener.Close()
	if ferr := svc.TestConnectionNew(context.Background(), "http://"+deadAddr, "b", "AKID", "secret", ""); ferr == nil || ferr.Code != CodeUpstreamUnreachable {
		t.Fatalf("TestConnectionNew(unreachable) error = %v, want %s", ferr, CodeUpstreamUnreachable)
	}
}

func TestTestConnectionExistingFallsBackToStoredSecret(t *testing.T) {
	svc, ownerID, bucketID := newCRUDTestEnv(t)
	created, ferr := svc.Create(context.Background(), ownerID, validCreateInput(bucketID))
	if ferr != nil {
		t.Fatalf("Create: %v", ferr)
	}

	okSrv := fakeHeadBucketServer(t, http.StatusOK)
	// secretAccessKey 留空,应该用已存库的 "secret1234" 代入,不需要调用方
	// 重新传一遍。
	if ferr := svc.TestConnectionExisting(context.Background(), ownerID, created.ID, okSrv.URL, "b", "AKIDNEW", "", ""); ferr != nil {
		t.Fatalf("TestConnectionExisting(blank secret) error = %v, want nil", ferr)
	}

	if ferr := svc.TestConnectionExisting(context.Background(), ownerID, uuid.New(), okSrv.URL, "b", "AKIDNEW", "", ""); ferr == nil || ferr.Code != CodeTargetNotFound {
		t.Fatalf("TestConnectionExisting(missing target) error = %v, want %s", ferr, CodeTargetNotFound)
	}
}
