package s3api

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	"github.com/aws/aws-sdk-go-v2/credentials"
	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"
	"github.com/google/uuid"
)

// TestListPartsUnsupportedTCP 通过独立 AWS 签名器和真实 TCP 调用生产入口，
// 防止对象正文恰好为 ListParts XML 时被完整 SDK 误认成成功的分段列表。
func TestListPartsUnsupportedTCP(t *testing.T) {
	ctx := handlerTestCtx(t)
	env := newObjectTestEnv(t, time.Now().UTC())
	key, secret := mustCreateCredential(t, env.testHandlerEnv, testOwnerID)
	otherKey, otherSecret := mustCreateCredential(t, env.testHandlerEnv, uuid.New())
	root := mustHandlerFolder(t, env.files, testOwnerID, nil, "listparts-fixture")
	bucket, bucketErr := env.s3.CreateBucket(ctx, testOwnerID, "listparts-fixture", root.ID)
	if bucketErr != nil {
		t.Fatal(bucketErr)
	}
	server := httptest.NewServer(NewHandler(env.s3, env.uploadCache, env.zoneWrite, 0))
	defer server.Close()
	client := awss3.NewFromConfig(aws.Config{
		Region: "us-east-1", Credentials: credentials.NewStaticCredentialsProvider(key, secret, ""),
		HTTPClient: server.Client(), RetryMaxAttempts: 1,
		RequestChecksumCalculation: aws.RequestChecksumCalculationWhenRequired,
		ResponseChecksumValidation: aws.ResponseChecksumValidationWhenRequired,
	}, func(o *awss3.Options) { o.BaseEndpoint = aws.String(server.URL); o.UsePathStyle = true })
	// 所有内容与设备均为 fixture；对象正文故意能被 ListParts 反序列化。
	const content = `<ListPartsResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/"><Bucket>listparts-fixture</Bucket><Key>existing.xml</Key><UploadId>object-body</UploadId><IsTruncated>false</IsTruncated><Part><PartNumber>9</PartNumber><ETag>fabricated-etag</ETag><Size>999</Size></Part></ListPartsResult>`
	data := map[string]string{"existing.xml": content, "plain.txt": "SYNTHETIC-OBJECT-BYTES"}
	for object, body := range data {
		if _, err := client.PutObject(ctx, &awss3.PutObjectInput{Bucket: aws.String(bucket.Name), Key: aws.String(object), Body: strings.NewReader(body)}); err != nil {
			t.Fatal(err)
		}
	}
	env.drainQueue(t)
	uploads := make(map[string]*awss3.CreateMultipartUploadOutput)
	for _, object := range []string{"existing.xml", "plain.txt", "missing.xml"} {
		u, err := client.CreateMultipartUpload(ctx, &awss3.CreateMultipartUploadInput{Bucket: aws.String(bucket.Name), Key: aws.String(object)})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := client.UploadPart(ctx, &awss3.UploadPartInput{Bucket: aws.String(bucket.Name), Key: aws.String(object), UploadId: u.UploadId, PartNumber: aws.Int32(1), Body: strings.NewReader("synthetic-part-one")}); err != nil {
			t.Fatal(err)
		}
		uploads[object] = u
	}
	upload := uploads["existing.xml"]

	request := func(t *testing.T, method, path, access, signingSecret, rangeHeader string) (int, http.Header, []byte) {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, method, server.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		if rangeHeader != "" {
			req.Header.Set("Range", rangeHeader)
		}
		if access != "" {
			sum := sha256.Sum256(nil)
			payload := hex.EncodeToString(sum[:])
			req.Header.Set("X-Amz-Content-Sha256", payload)
			rawQuery := req.URL.RawQuery
			signer := v4.NewSigner(func(o *v4.SignerOptions) { o.DisableURIPathEscaping = true })
			if err := signer.SignHTTP(ctx, aws.Credentials{AccessKeyID: access, SecretAccessKey: signingSecret}, req, payload, "s3", "us-east-1", time.Now()); err != nil {
				t.Fatal(err)
			}
			// SDK 会规范化查询串；签名后还原等价原串，实际在线上传递裸/编码参数。
			req.URL.RawQuery = rawQuery
		}
		resp, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, resp.Header, body
	}
	assertError := func(t *testing.T, path, access, signingSecret string, status int, code string) {
		t.Helper()
		got, headers, body := request(t, "GET", path, access, signingSecret, "")
		var e xmlError
		if err := xml.Unmarshal(body, &e); err != nil {
			t.Fatalf("status=%d body=%s: %v", got, body, err)
		}
		if got != status || e.Code != code {
			t.Fatalf("status=%d code=%q body=%s; want %d/%s", got, e.Code, body, status, code)
		}
		if !strings.Contains(headers.Get("Content-Type"), "xml") {
			t.Fatalf("Content-Type=%q", headers.Get("Content-Type"))
		}
	}
	queries := map[string]string{"valid": "?uploadId=" + aws.ToString(upload.UploadId), "unknown": "?uploadId=" + uuid.NewString(), "empty": "?uploadId=", "bare": "?uploadId", "encoded": "?%75ploadId=unknown", "duplicate": "?uploadId=&uploadId=unknown"}
	for label, query := range queries {
		for _, object := range []string{"existing.xml", "plain.txt", "missing.xml"} {
			if label == "valid" {
				query = "?uploadId=" + aws.ToString(uploads[object].UploadId)
			}
			t.Run(label+"/"+object, func(t *testing.T) {
				assertError(t, "/"+bucket.Name+"/"+object+query, key, secret, 501, "NotImplemented")
			})
		}
	}
	t.Run("error_priority", func(t *testing.T) {
		path := "/" + bucket.Name + "/existing.xml?uploadId="
		assertError(t, path, key, secret+"wrong", 403, "SignatureDoesNotMatch")
		assertError(t, path, otherKey, otherSecret, 404, "NoSuchBucket")
		assertError(t, "/absent-bucket/existing.xml?uploadId", key, secret, 404, "NoSuchBucket")
		assertError(t, path, "", "", 403, "AccessDenied")
		if err := env.s3.SetPublicRead(ctx, testOwnerID, bucket.ID, true); err != nil {
			t.Fatal(err)
		}
		assertError(t, path, "", "", 501, "NotImplemented")
		if err := env.s3.SetPublicRead(ctx, testOwnerID, bucket.ID, false); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("sdk_listparts_rejects_object_xml", func(t *testing.T) {
		for _, object := range []string{"existing.xml", "plain.txt", "missing.xml"} {
			for _, id := range []string{aws.ToString(uploads[object].UploadId), "synthetic-unknown", ""} {
				out, err := client.ListParts(ctx, &awss3.ListPartsInput{Bucket: aws.String(bucket.Name), Key: aws.String(object), UploadId: aws.String(id)})
				var apiErr smithy.APIError
				if !errors.As(err, &apiErr) || apiErr.ErrorCode() != "NotImplemented" || out != nil {
					t.Errorf("key=%s output=%+v error=%v; want NotImplemented", object, out, err)
				}
			}
		}
	})
	t.Run("get_head_range_controls", func(t *testing.T) {
		for _, method := range []string{"GET", "HEAD"} {
			status, headers, body := request(t, method, "/"+bucket.Name+"/existing.xml", key, secret, "")
			if status != 200 || headers.Get("ETag") == "" {
				t.Fatalf("%s status=%d headers=%v", method, status, headers)
			}
			if method == "GET" && string(body) != content {
				t.Fatal("ordinary GET bytes changed")
			}
			if method == "HEAD" && len(body) != 0 {
				t.Fatal("HEAD returned body")
			}
		}
		status, _, body := request(t, "GET", "/"+bucket.Name+"/existing.xml", key, secret, "bytes=0-8")
		if status != 206 || !bytes.Equal(body, []byte(content[:9])) {
			t.Fatalf("range: %d %q", status, body)
		}
		assertError(t, "/"+bucket.Name+"/missing.xml", key, secret, 404, "NoSuchKey")
	})
	t.Run("head_query_controls", func(t *testing.T) {
		for _, query := range queries {
			for _, object := range []string{"existing.xml", "missing.xml"} {
				want := 200
				if object == "missing.xml" {
					want = 404
				}
				status, _, body := request(t, "HEAD", "/"+bucket.Name+"/"+object+query, key, secret, "")
				if status != want || len(body) != 0 {
					t.Fatalf("HEAD %s: %d %q; want %d", object+query, status, body, want)
				}
				status, _, body = request(t, "HEAD", "/"+bucket.Name+"/"+object+query, otherKey, otherSecret, "")
				if status != 404 || len(body) != 0 {
					t.Fatalf("other owner HEAD: %d %q", status, body)
				}
			}
		}
	})
	t.Run("signed_query_and_key_tampering", func(t *testing.T) {
		for _, mutation := range []string{"add", "change", "remove", "key"} {
			path := "/" + bucket.Name + "/existing.xml"
			if mutation != "add" {
				path += "?uploadId=synthetic-unknown"
			}
			req, err := http.NewRequestWithContext(ctx, "GET", server.URL+path, nil)
			if err != nil {
				t.Fatal(err)
			}
			sum := sha256.Sum256(nil)
			payload := hex.EncodeToString(sum[:])
			req.Header.Set("X-Amz-Content-Sha256", payload)
			signer := v4.NewSigner(func(o *v4.SignerOptions) { o.DisableURIPathEscaping = true })
			if err := signer.SignHTTP(ctx, aws.Credentials{AccessKeyID: key, SecretAccessKey: secret}, req, payload, "s3", "us-east-1", time.Now()); err != nil {
				t.Fatal(err)
			}
			switch mutation {
			case "add", "change":
				req.URL.RawQuery = "uploadId=different"
			case "remove":
				req.URL.RawQuery = ""
			case "key":
				req.URL.Path = "/" + bucket.Name + "/plain.txt"
			}
			resp, err := server.Client().Do(req)
			if err != nil {
				t.Fatal(err)
			}
			body, err := io.ReadAll(resp.Body)
			resp.Body.Close()
			if err != nil {
				t.Fatal(err)
			}
			var e xmlError
			if err := xml.Unmarshal(body, &e); err != nil {
				t.Fatal(err)
			}
			if resp.StatusCode != 403 || e.Code != "SignatureDoesNotMatch" {
				t.Fatalf("%s: %d %s", mutation, resp.StatusCode, body)
			}
		}
	})

	t.Run("multipart_controls", func(t *testing.T) {
		// ListParts 拒绝不能破坏已创建的真实会话，四个核心操作仍通过同一 TCP 入口。
		part, err := client.UploadPart(ctx, &awss3.UploadPartInput{Bucket: aws.String(bucket.Name), Key: aws.String("existing.xml"), UploadId: upload.UploadId, PartNumber: aws.Int32(1), Body: strings.NewReader("completed fixture")})
		if err != nil {
			t.Fatal(err)
		}
		_, err = client.CompleteMultipartUpload(ctx, &awss3.CompleteMultipartUploadInput{Bucket: aws.String(bucket.Name), Key: aws.String("existing.xml"), UploadId: upload.UploadId, MultipartUpload: &types.CompletedMultipartUpload{Parts: []types.CompletedPart{{PartNumber: aws.Int32(1), ETag: part.ETag}}}})
		if err != nil {
			t.Fatal(err)
		}
		env.drainQueue(t)
		status, _, body := request(t, "GET", "/"+bucket.Name+"/existing.xml", key, secret, "")
		if status != 200 || string(body) != "completed fixture" {
			t.Fatalf("completed GET: %d %q", status, body)
		}
		abort, err := client.CreateMultipartUpload(ctx, &awss3.CreateMultipartUploadInput{Bucket: aws.String(bucket.Name), Key: aws.String("abort.txt")})
		if err != nil {
			t.Fatal(err)
		}
		if _, err = client.AbortMultipartUpload(ctx, &awss3.AbortMultipartUploadInput{Bucket: aws.String(bucket.Name), Key: aws.String("abort.txt"), UploadId: abort.UploadId}); err != nil {
			t.Fatal(err)
		}
		for _, object := range []string{"plain.txt", "missing.xml"} {
			if _, err := client.AbortMultipartUpload(ctx, &awss3.AbortMultipartUploadInput{Bucket: aws.String(bucket.Name), Key: aws.String(object), UploadId: uploads[object].UploadId}); err != nil {
				t.Fatal(err)
			}
		}

	})
}
