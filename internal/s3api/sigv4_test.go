package s3api

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

// ---- 规范格式的黄金用例:直接取自 AWS 官方文档"Create a canonical
// request"一节里给出的 CanonicalHeaders 例子(host:s3.amazonaws.com /
// x-amz-content-sha256:e3b0c... / x-amz-date:20130708T220855Z),不是从
// 记忆里编造的数值,验证 canonicalHeaders() 的输出逐字节吻合文档。----

func TestCanonicalHeadersMatchesAWSDocExample(t *testing.T) {
	r := httptest.NewRequest("GET", "http://s3.amazonaws.com/", nil)
	r.Host = "s3.amazonaws.com"
	r.Header.Set(amzContentSHA256Header, "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855")
	r.Header.Set(amzDateHeader, "20130708T220855Z")

	block, signedHeadersLine, err := canonicalHeaders(r, []string{"host", "x-amz-content-sha256", "x-amz-date"})
	if err != nil {
		t.Fatalf("canonicalHeaders: %v", err)
	}
	wantBlock := "host:s3.amazonaws.com\n" +
		"x-amz-content-sha256:e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855\n" +
		"x-amz-date:20130708T220855Z\n"
	if block != wantBlock {
		t.Errorf("block = %q, want %q", block, wantBlock)
	}
	if signedHeadersLine != "host;x-amz-content-sha256;x-amz-date" {
		t.Errorf("signedHeadersLine = %q, want host;x-amz-content-sha256;x-amz-date", signedHeadersLine)
	}
}

// TestCanonicalQueryStringSortsByKey 复现 AWS 文档 CanonicalQueryString 一节
// 给出的例子:?prefix=somePrefix&marker=someMarker&max-keys=2 排序后是
// marker/max-keys/prefix(按 key 字母序)。
func TestCanonicalQueryStringSortsByKey(t *testing.T) {
	got := canonicalQueryString("prefix=somePrefix&marker=someMarker&max-keys=2")
	want := "marker=someMarker&max-keys=2&prefix=somePrefix"
	if got != want {
		t.Errorf("canonicalQueryString = %q, want %q", got, want)
	}
}

// TestCanonicalQueryStringSubresourceWithNoValue 复现文档 "?acl" 例子:
// UriEncode("acl") + "=" + ""。
func TestCanonicalQueryStringSubresourceWithNoValue(t *testing.T) {
	if got := canonicalQueryString("acl"); got != "acl=" {
		t.Errorf("canonicalQueryString(acl) = %q, want acl=", got)
	}
}

func TestCanonicalQueryStringEmpty(t *testing.T) {
	if got := canonicalQueryString(""); got != "" {
		t.Errorf("canonicalQueryString(\"\") = %q, want empty", got)
	}
}

// TestCanonicalURIPreservesSlashesAndSafeCharacters 复现文档给出的
// "/amzn-s3-demo-bucket/myphoto.jpg" 例子:安全字符和 "/" 都不编码。
func TestCanonicalURIPreservesSlashesAndSafeCharacters(t *testing.T) {
	if got := canonicalURI(&url.URL{Path: "/amzn-s3-demo-bucket/myphoto.jpg"}); got != "/amzn-s3-demo-bucket/myphoto.jpg" {
		t.Errorf("canonicalURI = %q, want unchanged", got)
	}
}

func TestCanonicalURIEmptyPathIsRoot(t *testing.T) {
	if got := canonicalURI(&url.URL{Path: ""}); got != "/" {
		t.Errorf("canonicalURI(\"\") = %q, want /", got)
	}
}

func TestCanonicalURIEncodesSpecialCharacters(t *testing.T) {
	if got := canonicalURI(&url.URL{Path: "/a b/c#d"}); got != "/a%20b/c%23d" {
		t.Errorf("canonicalURI = %q, want /a%%20b/c%%23d", got)
	}
}

// ---- 派生密钥的基本健全性:同样的输入必须得到同样的密钥,不同的
// secret/date/region 必须得到不同的密钥(不是黄金值比对,只验证函数没有
// 意外的非确定性或明显的参数无关行为)。----

func TestDeriveSigningKeyIsDeterministic(t *testing.T) {
	k1 := deriveSigningKey("secret", "20260904", "us-east-1")
	k2 := deriveSigningKey("secret", "20260904", "us-east-1")
	if !hmac.Equal(k1, k2) {
		t.Fatal("deriveSigningKey is not deterministic for identical inputs")
	}
	if hmac.Equal(k1, deriveSigningKey("other-secret", "20260904", "us-east-1")) {
		t.Error("different secret produced the same signing key")
	}
	if hmac.Equal(k1, deriveSigningKey("secret", "20260905", "us-east-1")) {
		t.Error("different date produced the same signing key")
	}
	if hmac.Equal(k1, deriveSigningKey("secret", "20260904", "us-west-2")) {
		t.Error("different region produced the same signing key")
	}
}

// ---- 端到端验签往返测试。testSigner 是测试文件里独立写的一份签名实现
// (不复用 sigv4.go 的任何私有函数),按 AWS 文档描述的算法从头计算,用来
// 构造"一个真实客户端会发出的请求",再喂给生产代码的 Authenticate()
// 验证——两份独立实现在同一个请求上算出一致的结果,是比"自己调自己"更
// 有说服力的交叉验证。----

type testSigner struct {
	accessKeyID string
	secret      string
	region      string
	now         time.Time
}

func testHashHex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func testHMAC(key, data []byte) []byte {
	m := hmac.New(sha256.New, key)
	m.Write(data)
	return m.Sum(nil)
}

func (s testSigner) dateStamp() string { return s.now.UTC().Format("20060102") }
func (s testSigner) amzDate() string   { return s.now.UTC().Format("20060102T150405Z") }
func (s testSigner) scope() string     { return s.dateStamp() + "/" + s.region + "/s3/aws4_request" }

func (s testSigner) signingKey() []byte {
	kDate := testHMAC([]byte("AWS4"+s.secret), []byte(s.dateStamp()))
	kRegion := testHMAC(kDate, []byte(s.region))
	kService := testHMAC(kRegion, []byte("s3"))
	return testHMAC(kService, []byte("aws4_request"))
}

// sign 给 r 加上 X-Amz-Date/Authorization 头(调用前 r 上其它要签的头必须
// 已经设置好)。hashedPayload 是 X-Amz-Content-Sha256 的值,调用方负责一并
// 设置到 r.Header 上(因为它本身也要参与签名头集合)。
func (s testSigner) sign(r *http.Request, signedHeaders []string, hashedPayload string) {
	names := append([]string(nil), signedHeaders...)
	sort.Strings(names)

	var headerBlock strings.Builder
	for _, h := range names {
		var v string
		if h == "host" {
			v = r.Host
		} else {
			v = strings.Join(r.Header.Values(http.CanonicalHeaderKey(h)), ",")
		}
		fmt.Fprintf(&headerBlock, "%s:%s\n", h, strings.Join(strings.Fields(v), " "))
	}
	signedHeadersLine := strings.Join(names, ";")

	uri := r.URL.Path
	if uri == "" {
		uri = "/"
	}
	// 查询串的排序/编码规则本身已经由 TestCanonicalQueryStringSortsByKey 等
	// 黄金用例独立验证过,这里直接复用生产实现,不重新发明一遍——测试签名器
	// 要独立验证的重点是头规范化和整体拼装顺序,不是这一处机械的排序逻辑。
	canonicalRequest := strings.Join([]string{
		r.Method, uri, canonicalQueryString(r.URL.RawQuery), headerBlock.String(), signedHeadersLine, hashedPayload,
	}, "\n")
	stringToSign := strings.Join([]string{
		"AWS4-HMAC-SHA256", s.amzDate(), s.scope(), testHashHex([]byte(canonicalRequest)),
	}, "\n")
	sig := hex.EncodeToString(testHMAC(s.signingKey(), []byte(stringToSign)))
	r.Header.Set("Authorization", fmt.Sprintf(
		"AWS4-HMAC-SHA256 Credential=%s/%s,SignedHeaders=%s,Signature=%s",
		s.accessKeyID, s.scope(), signedHeadersLine, sig))
}

func newSignedRequest(t *testing.T, signer testSigner, method, target string, hashedPayload string, extraHeaders map[string]string) *http.Request {
	t.Helper()
	r := httptest.NewRequest(method, target, nil)
	r.Header.Set(amzDateHeader, signer.amzDate())
	r.Header.Set(amzContentSHA256Header, hashedPayload)
	for k, v := range extraHeaders {
		r.Header.Set(k, v)
	}
	signedHeaders := []string{"host", amzDateHeaderLower, amzContentSHA256HeaderLower}
	for k := range extraHeaders {
		signedHeaders = append(signedHeaders, strings.ToLower(k))
	}
	signer.sign(r, signedHeaders, hashedPayload)
	return r
}

const amzDateHeaderLower = "x-amz-date"
const amzContentSHA256HeaderLower = "x-amz-content-sha256"

func lookupFor(accessKeyID, secret string, credentialID, userID uuid.UUID) func(context.Context, string) (uuid.UUID, uuid.UUID, string, bool, error) {
	return func(_ context.Context, id string) (uuid.UUID, uuid.UUID, string, bool, error) {
		if id != accessKeyID {
			return uuid.UUID{}, uuid.UUID{}, "", false, nil
		}
		return credentialID, userID, secret, true, nil
	}
}

func TestAuthenticateAcceptsUnsignedPayload(t *testing.T) {
	signer := testSigner{accessKeyID: "AKZVTEST0001", secret: "s3cr3t", region: "us-east-1", now: time.Date(2026, 9, 4, 12, 0, 0, 0, time.UTC)}
	r := newSignedRequest(t, signer, "GET", "http://s3.example.internal/", unsignedPayload, nil)
	credentialID, userID := uuid.New(), uuid.New()
	v := &Verifier{Now: func() time.Time { return signer.now }, LookupCredential: lookupFor(signer.accessKeyID, signer.secret, credentialID, userID)}

	result, authErr := v.Authenticate(r)
	if authErr != nil {
		t.Fatalf("Authenticate: %v", authErr)
	}
	if result.UserID != userID || result.CredentialID != credentialID {
		t.Errorf("result = %+v, want UserID=%v CredentialID=%v", result, userID, credentialID)
	}
}

func TestAuthenticateAcceptsDirectlyHashedPayload(t *testing.T) {
	signer := testSigner{accessKeyID: "AKZVTEST0002", secret: "s3cr3t", region: "us-east-1", now: time.Date(2026, 9, 4, 12, 0, 0, 0, time.UTC)}
	body := []byte(`{"hello":"world"}`)
	hash := testHashHex(body)
	r := newSignedRequest(t, signer, "PUT", "http://s3.example.internal/mybucket", hash, nil)
	r.Body = httpNopCloser{strings.NewReader(string(body))}
	v := &Verifier{Now: func() time.Time { return signer.now }, LookupCredential: lookupFor(signer.accessKeyID, signer.secret, uuid.New(), uuid.New())}

	result, authErr := v.Authenticate(r)
	if authErr != nil {
		t.Fatalf("Authenticate: %v", authErr)
	}
	if string(result.Body) != string(body) {
		t.Errorf("Body = %q, want %q", result.Body, body)
	}
}

func TestAuthenticateRejectsTamperedDirectHashBody(t *testing.T) {
	signer := testSigner{accessKeyID: "AKZVTEST0003", secret: "s3cr3t", region: "us-east-1", now: time.Date(2026, 9, 4, 12, 0, 0, 0, time.UTC)}
	body := []byte(`{"hello":"world"}`)
	hash := testHashHex(body)
	r := newSignedRequest(t, signer, "PUT", "http://s3.example.internal/mybucket", hash, nil)
	// body 在签名之后被换成别的内容,声明的哈希值没变。
	r.Body = httpNopCloser{strings.NewReader(`{"hello":"tampered"}`)}
	v := &Verifier{Now: func() time.Time { return signer.now }, LookupCredential: lookupFor(signer.accessKeyID, signer.secret, uuid.New(), uuid.New())}

	if _, authErr := v.Authenticate(r); authErr == nil || authErr.Code != CodeSignatureDoesNotMatch {
		t.Fatalf("authErr = %v, want CodeSignatureDoesNotMatch", authErr)
	}
}

func TestAuthenticateRejectsWrongSecret(t *testing.T) {
	signer := testSigner{accessKeyID: "AKZVTEST0004", secret: "s3cr3t", region: "us-east-1", now: time.Date(2026, 9, 4, 12, 0, 0, 0, time.UTC)}
	r := newSignedRequest(t, signer, "GET", "http://s3.example.internal/", unsignedPayload, nil)
	v := &Verifier{Now: func() time.Time { return signer.now }, LookupCredential: lookupFor(signer.accessKeyID, "wrong-secret", uuid.New(), uuid.New())}

	if _, authErr := v.Authenticate(r); authErr == nil || authErr.Code != CodeSignatureDoesNotMatch {
		t.Fatalf("authErr = %v, want CodeSignatureDoesNotMatch", authErr)
	}
}

func TestAuthenticateRejectsUnknownAccessKey(t *testing.T) {
	signer := testSigner{accessKeyID: "AKZVTEST0005", secret: "s3cr3t", region: "us-east-1", now: time.Date(2026, 9, 4, 12, 0, 0, 0, time.UTC)}
	r := newSignedRequest(t, signer, "GET", "http://s3.example.internal/", unsignedPayload, nil)
	v := &Verifier{Now: func() time.Time { return signer.now }, LookupCredential: lookupFor("AKZVSOMEONEELSE", signer.secret, uuid.New(), uuid.New())}

	if _, authErr := v.Authenticate(r); authErr == nil || authErr.Code != CodeSignatureDoesNotMatch {
		t.Fatalf("authErr = %v, want CodeSignatureDoesNotMatch", authErr)
	}
}

func TestAuthenticateRejectsTamperedSignedHeader(t *testing.T) {
	signer := testSigner{accessKeyID: "AKZVTEST0006", secret: "s3cr3t", region: "us-east-1", now: time.Date(2026, 9, 4, 12, 0, 0, 0, time.UTC)}
	r := newSignedRequest(t, signer, "GET", "http://s3.example.internal/", unsignedPayload, map[string]string{"X-Amz-Foo": "bar"})
	r.Header.Set("X-Amz-Foo", "tampered")
	v := &Verifier{Now: func() time.Time { return signer.now }, LookupCredential: lookupFor(signer.accessKeyID, signer.secret, uuid.New(), uuid.New())}

	if _, authErr := v.Authenticate(r); authErr == nil || authErr.Code != CodeSignatureDoesNotMatch {
		t.Fatalf("authErr = %v, want CodeSignatureDoesNotMatch", authErr)
	}
}

func TestAuthenticateRejectsMissingAuthorizationHeader(t *testing.T) {
	r := httptest.NewRequest("GET", "http://s3.example.internal/", nil)
	v := &Verifier{LookupCredential: lookupFor("x", "y", uuid.New(), uuid.New())}
	if _, authErr := v.Authenticate(r); authErr == nil || authErr.Code != CodeSignatureDoesNotMatch {
		t.Fatalf("authErr = %v, want CodeSignatureDoesNotMatch", authErr)
	}
}

func TestAuthenticateRejectsMissingAmzDate(t *testing.T) {
	signer := testSigner{accessKeyID: "AKZVTEST0007", secret: "s3cr3t", region: "us-east-1", now: time.Date(2026, 9, 4, 12, 0, 0, 0, time.UTC)}
	r := newSignedRequest(t, signer, "GET", "http://s3.example.internal/", unsignedPayload, nil)
	r.Header.Del(amzDateHeader)
	v := &Verifier{Now: func() time.Time { return signer.now }, LookupCredential: lookupFor(signer.accessKeyID, signer.secret, uuid.New(), uuid.New())}
	if _, authErr := v.Authenticate(r); authErr == nil || authErr.Code != CodeSignatureDoesNotMatch {
		t.Fatalf("authErr = %v, want CodeSignatureDoesNotMatch", authErr)
	}
}

// ---- aws-chunked(STREAMING-AWS4-HMAC-SHA256-PAYLOAD)往返测试。
// encodeChunkedForTest 是本测试文件独立实现的编码器,按 sigv4.go
// decodeChunkedBody 假定的同一套格式(每块 "<hex size>;chunk-signature=
// <hex>\r\n<data>\r\n",签名链依赖上一块/请求签名本身)生成分块请求体。----

func encodeChunkedForTest(chunks [][]byte, signingKey []byte, amzDate, scope, seedSignature string) ([]byte, string) {
	var out strings.Builder
	previous := seedSignature
	writeChunk := func(data []byte) {
		stringToSign := strings.Join([]string{
			chunkAlgorithmName, amzDate, scope, previous, emptyStringSHA256Hex, testHashHex(data),
		}, "\n")
		sig := hex.EncodeToString(testHMAC(signingKey, []byte(stringToSign)))
		fmt.Fprintf(&out, "%x;chunk-signature=%s\r\n", len(data), sig)
		out.Write(data)
		out.WriteString("\r\n")
		previous = sig
	}
	for _, c := range chunks {
		writeChunk(c)
	}
	writeChunk(nil) // 终止块,size=0
	return []byte(out.String()), previous
}

func TestAuthenticateDecodesValidChunkedBody(t *testing.T) {
	signer := testSigner{accessKeyID: "AKZVTEST0008", secret: "s3cr3t", region: "us-east-1", now: time.Date(2026, 9, 4, 12, 0, 0, 0, time.UTC)}
	r := httptest.NewRequest("PUT", "http://s3.example.internal/bucket/key", nil)
	r.Header.Set(amzDateHeader, signer.amzDate())
	r.Header.Set(amzContentSHA256Header, streamingPayload)
	signer.sign(r, []string{"host", amzDateHeaderLower, amzContentSHA256HeaderLower}, streamingPayload)

	seedSig := r.Header.Get("Authorization")
	seedSig = seedSig[strings.LastIndex(seedSig, "Signature=")+len("Signature="):]
	body, _ := encodeChunkedForTest([][]byte{[]byte("hello "), []byte("world")}, signer.signingKey(), signer.amzDate(), signer.scope(), seedSig)
	r.Body = httpNopCloser{strings.NewReader(string(body))}

	v := &Verifier{Now: func() time.Time { return signer.now }, LookupCredential: lookupFor(signer.accessKeyID, signer.secret, uuid.New(), uuid.New())}
	result, authErr := v.Authenticate(r)
	if authErr != nil {
		t.Fatalf("Authenticate: %v", authErr)
	}
	if string(result.Body) != "hello world" {
		t.Errorf("decoded body = %q, want %q", result.Body, "hello world")
	}
}

func TestAuthenticateRejectsTamperedChunkData(t *testing.T) {
	signer := testSigner{accessKeyID: "AKZVTEST0009", secret: "s3cr3t", region: "us-east-1", now: time.Date(2026, 9, 4, 12, 0, 0, 0, time.UTC)}
	r := httptest.NewRequest("PUT", "http://s3.example.internal/bucket/key", nil)
	r.Header.Set(amzDateHeader, signer.amzDate())
	r.Header.Set(amzContentSHA256Header, streamingPayload)
	signer.sign(r, []string{"host", amzDateHeaderLower, amzContentSHA256HeaderLower}, streamingPayload)

	seedSig := r.Header.Get("Authorization")
	seedSig = seedSig[strings.LastIndex(seedSig, "Signature=")+len("Signature="):]
	body, _ := encodeChunkedForTest([][]byte{[]byte("hello world")}, signer.signingKey(), signer.amzDate(), signer.scope(), seedSig)
	tampered := strings.Replace(string(body), "hello world", "TAMPERED!!!!", 1)
	r.Body = httpNopCloser{strings.NewReader(tampered)}

	v := &Verifier{Now: func() time.Time { return signer.now }, LookupCredential: lookupFor(signer.accessKeyID, signer.secret, uuid.New(), uuid.New())}
	if _, authErr := v.Authenticate(r); authErr == nil || authErr.Code != CodeSignatureDoesNotMatch {
		t.Fatalf("authErr = %v, want CodeSignatureDoesNotMatch", authErr)
	}
}

// httpNopCloser 和 io.NopCloser 是同一个东西,这里单独写一份是因为
// httptest.NewRequest 返回的 Request.Body 已经被包过一层,直接替换字段更
// 直观。
type httpNopCloser struct{ *strings.Reader }

func (httpNopCloser) Close() error { return nil }

// ---- docs/slices/26-s3-object-read-write.md §3.4:PendingAuth.Reader 是
// PutObject 专用的流式验证路径,三种 payload 形态各自的边读边验行为要单独
// 验证一遍——不能只信任 Authenticate/ReadBuffered 的黄金用例仍然通过就假定
// 流式版本行为一致,两者是完全独立的两段代码。----

func TestPendingAuthReaderPassesThroughUnsignedPayload(t *testing.T) {
	signer := testSigner{accessKeyID: "AKZVTEST0010", secret: "s3cr3t", region: "us-east-1", now: time.Date(2026, 9, 4, 12, 0, 0, 0, time.UTC)}
	r := newSignedRequest(t, signer, "PUT", "http://s3.example.internal/bucket/key", unsignedPayload, nil)
	r.Body = httpNopCloser{strings.NewReader("hello world")}

	v := &Verifier{Now: func() time.Time { return signer.now }, LookupCredential: lookupFor(signer.accessKeyID, signer.secret, uuid.New(), uuid.New())}
	pending, authErr := v.AuthenticateHeaders(r)
	if authErr != nil {
		t.Fatalf("AuthenticateHeaders: %v", authErr)
	}
	got, err := io.ReadAll(pending.Reader(r))
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if string(got) != "hello world" {
		t.Errorf("body = %q, want %q", got, "hello world")
	}
}

func TestPendingAuthReaderStreamsDirectlyHashedPayload(t *testing.T) {
	signer := testSigner{accessKeyID: "AKZVTEST0011", secret: "s3cr3t", region: "us-east-1", now: time.Date(2026, 9, 4, 12, 0, 0, 0, time.UTC)}
	body := []byte("some object bytes")
	hash := testHashHex(body)
	r := newSignedRequest(t, signer, "PUT", "http://s3.example.internal/bucket/key", hash, nil)
	r.Body = httpNopCloser{strings.NewReader(string(body))}

	v := &Verifier{Now: func() time.Time { return signer.now }, LookupCredential: lookupFor(signer.accessKeyID, signer.secret, uuid.New(), uuid.New())}
	pending, authErr := v.AuthenticateHeaders(r)
	if authErr != nil {
		t.Fatalf("AuthenticateHeaders: %v", authErr)
	}
	got, err := io.ReadAll(pending.Reader(r))
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if string(got) != string(body) {
		t.Errorf("body = %q, want %q", got, body)
	}
}

func TestPendingAuthReaderRejectsTamperedDirectHashBody(t *testing.T) {
	signer := testSigner{accessKeyID: "AKZVTEST0012", secret: "s3cr3t", region: "us-east-1", now: time.Date(2026, 9, 4, 12, 0, 0, 0, time.UTC)}
	body := []byte("some object bytes")
	hash := testHashHex(body)
	r := newSignedRequest(t, signer, "PUT", "http://s3.example.internal/bucket/key", hash, nil)
	r.Body = httpNopCloser{strings.NewReader("tampered after signing")}

	v := &Verifier{Now: func() time.Time { return signer.now }, LookupCredential: lookupFor(signer.accessKeyID, signer.secret, uuid.New(), uuid.New())}
	pending, authErr := v.AuthenticateHeaders(r)
	if authErr != nil {
		t.Fatalf("AuthenticateHeaders: %v", authErr)
	}
	if _, err := io.ReadAll(pending.Reader(r)); !errors.Is(err, ErrBodyVerificationFailed) {
		t.Fatalf("read error = %v, want ErrBodyVerificationFailed", err)
	}
}

func TestPendingAuthReaderStreamsChunkedPayload(t *testing.T) {
	signer := testSigner{accessKeyID: "AKZVTEST0013", secret: "s3cr3t", region: "us-east-1", now: time.Date(2026, 9, 4, 12, 0, 0, 0, time.UTC)}
	r := httptest.NewRequest("PUT", "http://s3.example.internal/bucket/key", nil)
	r.Header.Set(amzDateHeader, signer.amzDate())
	r.Header.Set(amzContentSHA256Header, streamingPayload)
	signer.sign(r, []string{"host", amzDateHeaderLower, amzContentSHA256HeaderLower}, streamingPayload)

	seedSig := r.Header.Get("Authorization")
	seedSig = seedSig[strings.LastIndex(seedSig, "Signature=")+len("Signature="):]
	body, _ := encodeChunkedForTest([][]byte{[]byte("hello "), []byte("streamed "), []byte("world")}, signer.signingKey(), signer.amzDate(), signer.scope(), seedSig)
	r.Body = httpNopCloser{strings.NewReader(string(body))}

	v := &Verifier{Now: func() time.Time { return signer.now }, LookupCredential: lookupFor(signer.accessKeyID, signer.secret, uuid.New(), uuid.New())}
	pending, authErr := v.AuthenticateHeaders(r)
	if authErr != nil {
		t.Fatalf("AuthenticateHeaders: %v", authErr)
	}
	got, err := io.ReadAll(pending.Reader(r))
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if string(got) != "hello streamed world" {
		t.Errorf("decoded body = %q, want %q", got, "hello streamed world")
	}
}

func TestPendingAuthReaderRejectsTamperedChunkedPayload(t *testing.T) {
	signer := testSigner{accessKeyID: "AKZVTEST0014", secret: "s3cr3t", region: "us-east-1", now: time.Date(2026, 9, 4, 12, 0, 0, 0, time.UTC)}
	r := httptest.NewRequest("PUT", "http://s3.example.internal/bucket/key", nil)
	r.Header.Set(amzDateHeader, signer.amzDate())
	r.Header.Set(amzContentSHA256Header, streamingPayload)
	signer.sign(r, []string{"host", amzDateHeaderLower, amzContentSHA256HeaderLower}, streamingPayload)

	seedSig := r.Header.Get("Authorization")
	seedSig = seedSig[strings.LastIndex(seedSig, "Signature=")+len("Signature="):]
	body, _ := encodeChunkedForTest([][]byte{[]byte("hello world")}, signer.signingKey(), signer.amzDate(), signer.scope(), seedSig)
	tampered := strings.Replace(string(body), "hello world", "TAMPERED!!!!", 1)
	r.Body = httpNopCloser{strings.NewReader(tampered)}

	v := &Verifier{Now: func() time.Time { return signer.now }, LookupCredential: lookupFor(signer.accessKeyID, signer.secret, uuid.New(), uuid.New())}
	pending, authErr := v.AuthenticateHeaders(r)
	if authErr != nil {
		t.Fatalf("AuthenticateHeaders: %v", authErr)
	}
	if _, err := io.ReadAll(pending.Reader(r)); !errors.Is(err, ErrBodyVerificationFailed) {
		t.Fatalf("read error = %v, want ErrBodyVerificationFailed", err)
	}
}
