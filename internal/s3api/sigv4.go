// s3api 包实现 docs/slices/25-s3-endpoint-and-buckets.md §4.2 的原生 S3
// 协议端点:独立监听器、SigV4 鉴权、S3 XML 信封。不引入 aws-sdk,SigV4 和
// XML 都用标准库手写(§1.6 已确认决策)。
//
// sigv4.go 只负责"验签"这一件事:把一个 *http.Request 的 Authorization 头
// (以及必要时 aws-chunked 编码的请求体)按 AWS Signature Version 4 规范重新
// 计算一遍签名,和客户端声称的签名比较。不做业务判断,业务层(handlers.go)
// 只关心 Authenticate 返回的 user_id。
package s3api

import (
	"bufio"
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
)

const (
	algorithmName = "AWS4-HMAC-SHA256"
	// unsignedPayload/streamingPayload 是 X-Amz-Content-Sha256 头两种固定
	// 取值(§1.6 三种 payload 形态里的前两种字面量),第三种是直接给出内容的
	// sha256 十六进制哈希本身,不是固定字符串。
	unsignedPayload  = "UNSIGNED-PAYLOAD"
	streamingPayload = "STREAMING-AWS4-HMAC-SHA256-PAYLOAD"
	// chunkAlgorithmName 是 aws-chunked 每个分块自己签名时用的算法名,和整个
	// 请求头部签名的 algorithmName 不是同一个字符串(规范如此)。
	chunkAlgorithmName = "AWS4-HMAC-SHA256-PAYLOAD"
	// emptyStringSHA256Hex 是 sha256("") 的十六进制形式,是 aws-chunked
	// 分块签名字符串里一个固定不变的占位行(规范如此,和分块内容无关)。
	emptyStringSHA256Hex = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"

	amzDateHeader          = "X-Amz-Date"
	amzContentSHA256Header = "X-Amz-Content-Sha256"
	amzDateLayout          = "20060102T150405Z"
	dateStampLayout        = "20060102"

	serviceName    = "s3"
	terminationTag = "aws4_request"
)

func hashHex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func hmacSHA256(key, data []byte) []byte {
	mac := hmac.New(sha256.New, key)
	mac.Write(data)
	return mac.Sum(nil)
}

// deriveSigningKey 按规范逐级派生当次请求用的签名密钥。
func deriveSigningKey(secret, dateStamp, region string) []byte {
	kDate := hmacSHA256([]byte("AWS4"+secret), []byte(dateStamp))
	kRegion := hmacSHA256(kDate, []byte(region))
	kService := hmacSHA256(kRegion, []byte(serviceName))
	return hmacSHA256(kService, []byte(terminationTag))
}

// credentialScope 是 Authorization 头 Credential= 字段里 access key 之后的
// 部分:<date>/<region>/s3/aws4_request。
type credentialScope struct {
	accessKeyID string
	dateStamp   string
	region      string
}

func (c credentialScope) scope() string {
	return c.dateStamp + "/" + c.region + "/" + serviceName + "/" + terminationTag
}

type authorizationHeader struct {
	credential    credentialScope
	signedHeaders []string
	signature     string
}

// parseAuthorizationHeader 解析形如
// "AWS4-HMAC-SHA256 Credential=AKID/20260904/us-east-1/s3/aws4_request,
// SignedHeaders=host;x-amz-content-sha256;x-amz-date, Signature=..." 的头。
func parseAuthorizationHeader(value string) (authorizationHeader, error) {
	var out authorizationHeader
	value = strings.TrimSpace(value)
	algo, rest, ok := strings.Cut(value, " ")
	if !ok || algo != algorithmName {
		return out, errors.New("s3api: unsupported or missing signing algorithm")
	}

	fields := map[string]string{}
	for _, part := range strings.Split(rest, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		k, v, ok := strings.Cut(part, "=")
		if !ok {
			return out, fmt.Errorf("s3api: malformed authorization field %q", part)
		}
		fields[k] = v
	}

	cred, ok := fields["Credential"]
	if !ok {
		return out, errors.New("s3api: missing Credential")
	}
	credParts := strings.Split(cred, "/")
	if len(credParts) != 5 || credParts[3] != serviceName || credParts[4] != terminationTag {
		return out, fmt.Errorf("s3api: malformed credential scope %q", cred)
	}
	out.credential = credentialScope{accessKeyID: credParts[0], dateStamp: credParts[1], region: credParts[2]}

	signedHeaders, ok := fields["SignedHeaders"]
	if !ok || signedHeaders == "" {
		return out, errors.New("s3api: missing SignedHeaders")
	}
	out.signedHeaders = strings.Split(signedHeaders, ";")

	signature, ok := fields["Signature"]
	if !ok || signature == "" {
		return out, errors.New("s3api: missing Signature")
	}
	out.signature = signature
	return out, nil
}

// uriUnreserved 是 RFC 3986 未保留字符,SigV4 的 URI 编码规则(§2.1 之外的
// 附录)在此基础上额外保留 "/"(路径段分隔符不编码)。
func uriEncode(s string, encodeSlash bool) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z', c >= '0' && c <= '9',
			c == '-', c == '.', c == '_', c == '~':
			b.WriteByte(c)
		case c == '/' && !encodeSlash:
			b.WriteByte(c)
		default:
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

// canonicalURI 使用请求实际发送的转义路径。EscapedPath 会校验 RawPath 与
// Path 一致，否则从 Path 重新编码；不能再次解码百分号或合并编码的斜杠，
// 否则签名会混淆 ServeMux 具有不同路由语义的路径。
func canonicalURI(u *url.URL) string {
	path := u.EscapedPath()
	if path == "" {
		return "/"
	}
	return path
}

// canonicalQueryString 按 key 而后按 value 排序,key/value 各自 URI 编码后
// 用 "&" 连接;没有值的参数按空字符串处理("key=")。
func canonicalQueryString(raw string) string {
	if raw == "" {
		return ""
	}
	pairs := strings.Split(raw, "&")
	type kv struct{ k, v string }
	items := make([]kv, 0, len(pairs))
	for _, p := range pairs {
		if p == "" {
			continue
		}
		k, v, hasEq := strings.Cut(p, "=")
		dk, _ := url.QueryUnescape(k)
		var dv string
		if hasEq {
			dv, _ = url.QueryUnescape(v)
		}
		items = append(items, kv{k: uriEncode(dk, true), v: uriEncode(dv, true)})
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].k != items[j].k {
			return items[i].k < items[j].k
		}
		return items[i].v < items[j].v
	})
	parts := make([]string, len(items))
	for i, it := range items {
		parts[i] = it.k + "=" + it.v
	}
	return strings.Join(parts, "&")
}

// trimHeaderValue 折叠内部连续空白为单个空格并去掉首尾空白,规范要求。
func trimHeaderValue(v string) string {
	fields := strings.Fields(v)
	return strings.Join(fields, " ")
}

// canonicalHeaders 按 signedHeaders 里给出的头名(不区分大小写)取值,统一
// 转小写排序后拼出规范头块,返回块本身和排序后的 "signedHeaders" 行——两者
// 必须用同一份排序结果,否则签名对不上。
func canonicalHeaders(r *http.Request, signedHeaders []string) (block string, signedHeadersLine string, err error) {
	names := make([]string, len(signedHeaders))
	for i, h := range signedHeaders {
		names[i] = strings.ToLower(strings.TrimSpace(h))
	}
	sort.Strings(names)

	var b strings.Builder
	for _, name := range names {
		var value string
		if name == "host" {
			value = r.Host
		} else {
			values := r.Header.Values(http.CanonicalHeaderKey(name))
			if len(values) == 0 {
				return "", "", fmt.Errorf("s3api: signed header %q not present in request", name)
			}
			trimmed := make([]string, len(values))
			for i, v := range values {
				trimmed[i] = trimHeaderValue(v)
			}
			value = strings.Join(trimmed, ",")
		}
		fmt.Fprintf(&b, "%s:%s\n", name, value)
	}
	return b.String(), strings.Join(names, ";"), nil
}

// buildCanonicalRequest 拼出规范请求:方法、URI、查询串、规范头块、
// signedHeaders 行、payload 哈希占位(三种 payload 形态之一,原样使用
// X-Amz-Content-Sha256 头的值,不是重新计算)。
func buildCanonicalRequest(r *http.Request, signedHeaders []string, hashedPayload string) (string, error) {
	headersBlock, signedHeadersLine, err := canonicalHeaders(r, signedHeaders)
	if err != nil {
		return "", err
	}
	parts := []string{
		r.Method,
		canonicalURI(r.URL),
		canonicalQueryString(r.URL.RawQuery),
		headersBlock,
		signedHeadersLine,
		hashedPayload,
	}
	return strings.Join(parts, "\n"), nil
}

// AuthError 是 Authenticate 失败时返回的错误,Code 是 handlers.go 翻译成
// S3 XML 错误信封时用的标准错误码。docs/slices/25-s3-endpoint-and-buckets.md
// §4.2:"签名失败统一返回 S3 标准的 403 SignatureDoesNotMatch"——本包不区分
// "头缺失"/"密钥不存在"/"签名对不上" 这些具体原因,统一归一成一个错误码,
// 避免给攻击者提供哪一步验证失败的旁路信息。
type AuthError struct {
	Code    string
	Message string
}

func (e *AuthError) Error() string { return fmt.Sprintf("s3api: %s: %s", e.Code, e.Message) }

const CodeSignatureDoesNotMatch = "SignatureDoesNotMatch"

func sigError(msg string) *AuthError {
	return &AuthError{Code: CodeSignatureDoesNotMatch, Message: msg}
}

// AuthResult 是验签成功后的产出:发起请求的用户,以及(如果请求体是
// aws-chunked 编码)解码并逐块验签过的原始字节。
type AuthResult struct {
	UserID       uuid.UUID
	CredentialID uuid.UUID
	Body         []byte
}

// PendingAuth 是签名头校验通过之后、请求体尚未消费的中间状态(docs/slices/
// 26-s3-object-read-write.md §3.4)。桶操作等 body 很小的端点用 ReadBuffered
// 立即读完校验(和切片 25 的 Authenticate 完全一样的行为);PutObject 用
// Reader 换取一个流式、边读边验的 io.Reader,不把整个对象体先攒进内存。
type PendingAuth struct {
	UserID       uuid.UUID
	CredentialID uuid.UUID

	hashedPayloadHeader string
	signingKey          []byte
	amzDate             string
	scope               string
	// signature 是服务端自己重新算出来的签名(十六进制,小写)，不是客户端
	// Authorization 头里的原始字符串——到这一步两者已确认相等，用服务端的
	// 版本是为了保证大小写等格式确定，作为 aws-chunked 分块签名链的种子。
	signature string
}

// Verifier 校验请求的 SigV4 签名。Now 默认 time.Now,测试用固定时钟。
type Verifier struct {
	LookupCredential func(ctx context.Context, accessKeyID string) (id, userID uuid.UUID, secret string, found bool, err error)
	Now              func() time.Time
}

func (v *Verifier) now() time.Time {
	if v.Now != nil {
		return v.Now()
	}
	return time.Now()
}

// maxSigV4BodyBytes 只是一个健全性上限(切片 25 涉及的请求都没有真正的对象
// 内容,不会有大 body),防止一个恶意/异常客户端用超大 body 拖垮内存。
const maxSigV4BodyBytes = 16 << 20

// Authenticate 校验 r 的 SigV4 签名,返回发起请求的 user_id 以及(必要时)
// 解码后的请求体字节。r.Body 会被完整读取一次(调用方之后不能再读)。是
// AuthenticateHeaders+ReadBuffered 的组合,保留给切片 25 已有的调用方/测试,
// 行为和拆分之前完全一样。
func (v *Verifier) Authenticate(r *http.Request) (*AuthResult, *AuthError) {
	pending, authErr := v.AuthenticateHeaders(r)
	if authErr != nil {
		return nil, authErr
	}
	body, bodyErr := pending.ReadBuffered(r)
	if bodyErr != nil {
		return nil, bodyErr
	}
	return &AuthResult{UserID: pending.UserID, CredentialID: pending.CredentialID, Body: body}, nil
}

// AuthenticateHeaders 只校验 Authorization/X-Amz-Date 等签名头(docs/slices/
// 26-s3-object-read-write.md §3.4),不读 r.Body——请求体是否合法、怎么消费
// 交给调用方按端点选择 PendingAuth.ReadBuffered 或 PendingAuth.Reader。
func (v *Verifier) AuthenticateHeaders(r *http.Request) (*PendingAuth, *AuthError) {
	authz := r.Header.Get("Authorization")
	if authz == "" {
		return nil, sigError("missing Authorization header")
	}
	parsed, err := parseAuthorizationHeader(authz)
	if err != nil {
		return nil, sigError(err.Error())
	}

	amzDate := r.Header.Get(amzDateHeader)
	if amzDate == "" {
		return nil, sigError("missing " + amzDateHeader + " header")
	}
	requestTime, err := time.Parse(amzDateLayout, amzDate)
	if err != nil {
		return nil, sigError("malformed " + amzDateHeader + " header")
	}
	if requestTime.Format(dateStampLayout) != parsed.credential.dateStamp {
		return nil, sigError("credential date does not match " + amzDateHeader)
	}

	// AWS S3 头签名允许请求时间与接收时间相差至多 15 分钟（含边界）。
	// 只在接收请求头时检查，流式上传不会因传输超过窗口而中途失效。
	now := v.now()
	if requestTime.Before(now.Add(-15*time.Minute)) || requestTime.After(now.Add(15*time.Minute)) {
		return nil, sigError("request timestamp outside allowed window")
	}

	hashedPayloadHeader := r.Header.Get(amzContentSHA256Header)
	if hashedPayloadHeader == "" {
		return nil, sigError("missing " + amzContentSHA256Header + " header")
	}

	if v.LookupCredential == nil {
		return nil, sigError("credential lookup not configured")
	}
	credentialID, userID, secret, found, lookupErr := v.LookupCredential(r.Context(), parsed.credential.accessKeyID)
	if lookupErr != nil || !found {
		return nil, sigError("unknown access key")
	}

	canonicalRequest, err := buildCanonicalRequest(r, parsed.signedHeaders, hashedPayloadHeader)
	if err != nil {
		return nil, sigError(err.Error())
	}
	stringToSign := strings.Join([]string{
		algorithmName,
		amzDate,
		parsed.credential.scope(),
		hashHex([]byte(canonicalRequest)),
	}, "\n")

	signingKey := deriveSigningKey(secret, parsed.credential.dateStamp, parsed.credential.region)
	expectedSig := hex.EncodeToString(hmacSHA256(signingKey, []byte(stringToSign)))

	if subtle.ConstantTimeCompare([]byte(expectedSig), []byte(strings.ToLower(parsed.signature))) != 1 {
		return nil, sigError("signature mismatch")
	}

	return &PendingAuth{
		UserID: userID, CredentialID: credentialID,
		hashedPayloadHeader: hashedPayloadHeader, signingKey: signingKey,
		amzDate: amzDate, scope: parsed.credential.scope(), signature: expectedSig,
	}, nil
}

// ReadBuffered 整包读完并校验请求体(现有 readVerifiedBody 逻辑不变),给
// body 为空或很小的端点用(桶操作/对象读取类请求)。
func (p *PendingAuth) ReadBuffered(r *http.Request) ([]byte, *AuthError) {
	body, err := readVerifiedBody(r, p.hashedPayloadHeader, p.signingKey, p.amzDate, p.scope, p.signature)
	if err != nil {
		return nil, sigError(err.Error())
	}
	return body, nil
}

// Reader 返回请求体的流式、边读边验视图,专供 PutObject 使用(docs/slices/
// 26-s3-object-read-write.md §3.4):UNSIGNED-PAYLOAD 原样透传(客户端明确
// 选择不签名 body,规范如此,不做任何校验);直接哈希形态用
// newHashCheckedReader 边读边算 sha256,读完在 EOF 处一次性比对;
// aws-chunked 用 newChunkedReader 边解块边验签。三种形态一旦校验失败,
// 后续 Read 调用都会返回非 nil error,调用方(uploadcache.StageFile)据此
// 中止并清理已经暂存的临时文件。
func (p *PendingAuth) Reader(r *http.Request) io.Reader {
	switch p.hashedPayloadHeader {
	case unsignedPayload:
		return r.Body
	case streamingPayload:
		return newChunkedReader(r.Body, p.signingKey, p.amzDate, p.scope, p.signature)
	default:
		return newHashCheckedReader(r.Body, p.hashedPayloadHeader)
	}
}

// readVerifiedBody 按 X-Amz-Content-Sha256 声明的三种形态之一读取并(在
// 直签/分块两种形态下)校验请求体。
func readVerifiedBody(r *http.Request, hashedPayloadHeader string, signingKey []byte, amzDate, scope, seedSignature string) ([]byte, error) {
	limited := io.LimitReader(r.Body, maxSigV4BodyBytes+1)
	switch hashedPayloadHeader {
	case unsignedPayload:
		b, err := io.ReadAll(limited)
		if err != nil {
			return nil, fmt.Errorf("read body: %w", err)
		}
		if len(b) > maxSigV4BodyBytes {
			return nil, errors.New("request body too large")
		}
		return b, nil
	case streamingPayload:
		return decodeChunkedBody(limited, signingKey, amzDate, scope, seedSignature)
	default:
		// 直接哈希 payload:X-Amz-Content-Sha256 本身就是内容的 sha256,
		// 读完之后必须和它对得上,否则说明内容在签名之后被篡改或客户端
		// 声称了错误的哈希——按同一个错误码统一处理(见 AuthError 注释)。
		b, err := io.ReadAll(limited)
		if err != nil {
			return nil, fmt.Errorf("read body: %w", err)
		}
		if len(b) > maxSigV4BodyBytes {
			return nil, errors.New("request body too large")
		}
		if !strings.EqualFold(hashHex(b), hashedPayloadHeader) {
			return nil, errors.New("content hash mismatch")
		}
		return b, nil
	}
}

// decodeChunkedBody 解码 aws-chunked(STREAMING-AWS4-HMAC-SHA256-PAYLOAD)
// 编码的请求体,逐块验证签名链:每一块的签名都依赖上一块(或请求头本身,
// 对第一块而言)的签名,形成一条链。规范细节见
// https://docs.aws.amazon.com/AmazonS3/latest/API/sig-v4-streaming.html。
func decodeChunkedBody(r io.Reader, signingKey []byte, amzDate, scope, seedSignature string) ([]byte, error) {
	br := bufio.NewReader(r)
	previousSignature := seedSignature
	var out bytes.Buffer

	for {
		line, err := br.ReadString('\n')
		if err != nil && line == "" {
			return nil, fmt.Errorf("read chunk header: %w", err)
		}
		line = strings.TrimRight(line, "\r\n")
		sizeHex, sigPart, ok := strings.Cut(line, ";")
		if !ok {
			return nil, fmt.Errorf("malformed chunk header %q", line)
		}
		size, err := strconv.ParseInt(strings.TrimSpace(sizeHex), 16, 64)
		if err != nil {
			return nil, fmt.Errorf("malformed chunk size %q: %w", sizeHex, err)
		}
		const sigPrefix = "chunk-signature="
		sigPart = strings.TrimSpace(sigPart)
		if !strings.HasPrefix(sigPart, sigPrefix) {
			return nil, fmt.Errorf("malformed chunk signature field %q", sigPart)
		}
		chunkSignature := strings.TrimPrefix(sigPart, sigPrefix)

		if out.Len()+int(size) > maxSigV4BodyBytes {
			return nil, errors.New("request body too large")
		}
		data := make([]byte, size)
		if size > 0 {
			if _, err := io.ReadFull(br, data); err != nil {
				return nil, fmt.Errorf("read chunk data: %w", err)
			}
		}
		// 每个分块数据后面跟一个 "\r\n"。
		if _, err := io.ReadFull(br, make([]byte, 2)); err != nil {
			return nil, fmt.Errorf("read chunk trailer: %w", err)
		}

		chunkStringToSign := strings.Join([]string{
			chunkAlgorithmName,
			amzDate,
			scope,
			previousSignature,
			emptyStringSHA256Hex,
			hashHex(data),
		}, "\n")
		expected := hex.EncodeToString(hmacSHA256(signingKey, []byte(chunkStringToSign)))
		if subtle.ConstantTimeCompare([]byte(expected), []byte(strings.ToLower(chunkSignature))) != 1 {
			return nil, fmt.Errorf("chunk signature mismatch")
		}
		previousSignature = chunkSignature

		if size == 0 {
			break
		}
		out.Write(data)
	}
	return out.Bytes(), nil
}
