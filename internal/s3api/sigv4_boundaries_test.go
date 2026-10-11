package s3api

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	"github.com/google/uuid"
)

// sdkSignedRequest 使用已有 AWS SDK 的 S3 单次路径编码模式，完全不调用被测规范化函数。
func sdkSignedRequest(t *testing.T, method, target, payload, accessKey, secret string, now time.Time) *http.Request {
	t.Helper()
	r := httptest.NewRequest(method, target, nil)
	r.Header.Set("X-Amz-Content-Sha256", payload)
	signer := v4.NewSigner(func(o *v4.SignerOptions) { o.DisableURIPathEscaping = true })
	if err := signer.SignHTTP(context.Background(), aws.Credentials{AccessKeyID: accessKey, SecretAccessKey: secret}, r, payload, "s3", "us-east-1", now); err != nil {
		t.Fatal(err)
	}
	return r
}

func TestSDKSignatureTimeBoundaries(t *testing.T) {
	now := time.Date(2026, 10, 10, 0, 0, 0, 0, time.UTC)
	v := &Verifier{LookupCredential: lookupFor("SYNTHETIC", "synthetic-secret", uuid.New(), uuid.New()), Now: func() time.Time { return now }}
	for _, payload := range []string{unsignedPayload, emptyStringSHA256Hex, streamingPayload} {
		for _, delta := range []time.Duration{-24 * time.Hour, -15*time.Minute - time.Second, -15 * time.Minute, -15*time.Minute + time.Second, 0, 15*time.Minute - time.Second, 15 * time.Minute, 15*time.Minute + time.Second, 24 * time.Hour} {
			t.Run(payload+"/"+delta.String(), func(t *testing.T) {
				r := sdkSignedRequest(t, "PUT", "http://s3.test/bucket/key", payload, "SYNTHETIC", "synthetic-secret", now.Add(delta))
				_, e := v.AuthenticateHeaders(r)
				valid := delta >= -15*time.Minute && delta <= 15*time.Minute
				if (e == nil) != valid {
					t.Fatalf("delta=%s accepted=%v want=%v (%v)", delta, e == nil, valid, e)
				}
			})
		}
	}
}

func TestSDKSignaturePathIdentity(t *testing.T) {
	now := time.Date(2026, 10, 10, 0, 0, 0, 0, time.UTC)
	v := &Verifier{LookupCredential: lookupFor("SYNTHETIC", "synthetic-secret", uuid.New(), uuid.New()), Now: func() time.Time { return now }}
	for _, key := range []string{"plain.txt", "中文.txt", "a b.txt", "%.txt", "%61.txt", "%2F.txt", "%25.txt", "dir/a.txt", "a+b.txt"} {
		t.Run(key, func(t *testing.T) {
			u := url.URL{Scheme: "http", Host: "s3.test", Path: "/bucket/" + key}
			r := sdkSignedRequest(t, "GET", u.String(), unsignedPayload, "SYNTHETIC", "synthetic-secret", now)
			if _, e := v.AuthenticateHeaders(r); e != nil {
				t.Fatalf("Path=%q RawPath=%q EscapedPath=%q: %v", r.URL.Path, r.URL.RawPath, r.URL.EscapedPath(), e)
			}
			mux := http.NewServeMux()
			mux.HandleFunc("GET /{bucket}/{key...}", func(w http.ResponseWriter, r *http.Request) {
				if r.PathValue("key") != key {
					t.Errorf("handler key=%q want=%q", r.PathValue("key"), key)
				}
			})
			mux.ServeHTTP(httptest.NewRecorder(), r)
			r.URL.Path = "/bucket/changed.txt"
			r.URL.RawPath = ""
			if _, e := v.AuthenticateHeaders(r); e == nil {
				t.Error("changed key retained signature")
			}
		})
	}
	// 基线中 /a 与 /%2561 的规范路径相同，但路由 key 不同。
	r := sdkSignedRequest(t, "GET", "http://s3.test/bucket/a.txt", unsignedPayload, "SYNTHETIC", "synthetic-secret", now)
	r.URL.Path = "/bucket/%61.txt"
	r.URL.RawPath = ""
	if _, e := v.AuthenticateHeaders(r); e == nil {
		t.Error("signature for a.txt accepted for literal %61.txt")
	}
}

func TestSDKSignatureRawPathRouting(t *testing.T) {
	now := time.Date(2026, 10, 10, 0, 0, 0, 0, time.UTC)
	v := &Verifier{LookupCredential: lookupFor("SYNTHETIC", "synthetic-secret", uuid.New(), uuid.New()), Now: func() time.Time { return now }}
	for _, tc := range []struct{ wire, bucket, key string }{
		{"/bucket/%2561.txt", "bucket", "%61.txt"},
		{"/bucket/%61.txt", "bucket", "a.txt"},
		{"/bucket/dir%2Ffile", "bucket", "dir/file"},
		{"/bucket/dir%2ffile", "bucket", "dir/file"},
		{"/bucket%2Fother/file", "bucket/other", "file"},
		{"/bucket/%252F.txt", "bucket", "%2F.txt"},
	} {
		t.Run(tc.wire, func(t *testing.T) {
			r := sdkSignedRequest(t, "GET", "http://s3.test"+tc.wire, unsignedPayload, "SYNTHETIC", "synthetic-secret", now)
			if _, e := v.AuthenticateHeaders(r); e != nil {
				t.Fatal(e)
			}
			called := false
			mux := http.NewServeMux()
			mux.HandleFunc("GET /{bucket}/{key...}", func(w http.ResponseWriter, r *http.Request) {
				called = true
				if r.PathValue("bucket") != tc.bucket || r.PathValue("key") != tc.key {
					t.Fatalf("bucket=%q key=%q", r.PathValue("bucket"), r.PathValue("key"))
				}
			})
			mux.ServeHTTP(httptest.NewRecorder(), r)
			if !called {
				t.Fatal("route not reached")
			}
			if r.URL.RawPath != "" {
				// Path 不变而 RawPath 改变会影响段边界，不能继续使用原签名。
				r.URL.RawPath = ""
				if _, e := v.AuthenticateHeaders(r); e == nil {
					t.Fatal("different escaped route retained original signature")
				}
			}
		})
	}
	// Go 忽略与 Path 不一致的 RawPath；验签必须与 ServeMux 使用同样的有效路径。
	r := sdkSignedRequest(t, "GET", "http://s3.test/bucket/a.txt", unsignedPayload, "SYNTHETIC", "synthetic-secret", now)
	r.URL.RawPath = "/other/wrong.txt"
	if _, e := v.AuthenticateHeaders(r); e != nil {
		t.Fatal(e)
	}
}

func TestSDKSignatureRejectsDateScopeMismatch(t *testing.T) {
	now := time.Date(2026, 10, 10, 0, 0, 0, 0, time.UTC)
	v := &Verifier{LookupCredential: lookupFor("SYNTHETIC", "synthetic-secret", uuid.New(), uuid.New()), Now: func() time.Time { return now }}
	for _, date := range []string{"20261009", "2026", "202610100", ""} {
		r := sdkSignedRequest(t, "GET", "http://s3.test/bucket/key", unsignedPayload, "SYNTHETIC", "synthetic-secret", now)
		r.Header.Set("Authorization", strings.Replace(r.Header.Get("Authorization"), "/20261010/", "/"+date+"/", 1))
		if _, e := v.AuthenticateHeaders(r); e == nil || e.Message != "credential date does not match X-Amz-Date" {
			t.Fatalf("scope=%q: %v", date, e)
		}
	}
}

func TestSDKObjectKeyRoundTrip(t *testing.T) {
	env := newObjectTestEnv(t, handlerTestEpoch)
	access, secret := mustCreateCredential(t, env.testHandlerEnv, testOwnerID)
	root := mustHandlerFolder(t, env.files, testOwnerID, nil, "synthetic-sdk-objects")
	if _, e := env.s3.CreateBucket(context.Background(), testOwnerID, "sdk-bucket", root.ID); e != nil {
		t.Fatal(e)
	}
	for _, key := range []string{"plain.txt", "中文.txt", "a b.txt", "%.txt", "%61.txt", "%2F.txt", "%25.txt", "a+b.txt"} {
		t.Run(key, func(t *testing.T) {
			u := url.URL{Scheme: "http", Host: "s3.test", Path: "/sdk-bucket/" + key}
			payload := []byte("synthetic content " + key)
			request := func(method string, body []byte) *http.Request {
				r := sdkSignedRequest(t, method, u.String(), testHashHex(body), access, secret, handlerTestEpoch)
				r.Body = io.NopCloser(bytes.NewReader(body))
				r.ContentLength = int64(len(body))
				return r
			}
			put := httptest.NewRecorder()
			env.handler.ServeHTTP(put, request("PUT", payload))
			if put.Code != http.StatusOK {
				t.Fatalf("PUT %d: %s", put.Code, put.Body.String())
			}
			env.drainQueue(t)
			if _, ok := env.files.FindChild(context.Background(), testOwnerID, &root.ID, key); !ok {
				t.Fatal("handler saved a different key")
			}
			get := httptest.NewRecorder()
			env.handler.ServeHTTP(get, request("GET", nil))
			if get.Code != http.StatusOK || !bytes.Equal(get.Body.Bytes(), payload) {
				t.Fatalf("GET %d: %s", get.Code, get.Body.String())
			}
			head := httptest.NewRecorder()
			env.handler.ServeHTTP(head, request("HEAD", nil))
			if head.Code != http.StatusOK || head.Header().Get("Content-Length") != strconv.Itoa(len(payload)) {
				t.Fatalf("HEAD: %d", head.Code)
			}
			del := httptest.NewRecorder()
			env.handler.ServeHTTP(del, request("DELETE", nil))
			if del.Code != http.StatusNoContent {
				t.Fatalf("DELETE: %d", del.Code)
			}
			missing := httptest.NewRecorder()
			env.handler.ServeHTTP(missing, request("GET", nil))
			if missing.Code != http.StatusNotFound {
				t.Fatalf("deleted key GET: %d", missing.Code)
			}
		})
	}
	for _, wire := range []string{"/sdk-bucket/a//b", "/sdk-bucket/a/../b", "/sdk-bucket/a/%2e%2e/b", "/sdk-bucket/a%2F%2Fb"} {
		r := sdkSignedRequest(t, "GET", "http://s3.test"+wire, unsignedPayload, access, secret, handlerTestEpoch)
		rec := httptest.NewRecorder()
		env.handler.ServeHTTP(rec, r)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "InvalidArgument") {
			t.Fatalf("noncanonical %s: %d %s", wire, rec.Code, rec.Body.String())
		}
	}
	for _, delta := range []time.Duration{-15*time.Minute - time.Second, 15*time.Minute + time.Second} {
		r := sdkSignedRequest(t, "GET", "http://s3.test/sdk-bucket/plain.txt", unsignedPayload, access, secret, handlerTestEpoch.Add(delta))
		rec := httptest.NewRecorder()
		env.handler.ServeHTTP(rec, r)
		if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "SignatureDoesNotMatch") {
			t.Fatalf("expired handler: %d %s", rec.Code, rec.Body.String())
		}
	}
}
