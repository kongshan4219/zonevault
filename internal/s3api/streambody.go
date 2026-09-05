// streambody.go 实现 PendingAuth.Reader(docs/slices/26-s3-object-read-write.md
// §3.4)用到的两种流式、边读边验的 io.Reader:直接哈希形态的
// hashCheckedReader,和 aws-chunked 形态的 chunkedReader(把 sigv4.go 里
// decodeChunkedBody 的"一次性解码进 bytes.Buffer"逻辑改写成"按需解码一个
// chunk、通过 Read 逐步交还字节",这样 PutObject 才能把验签和暂存到磁盘
// 合并成同一次流式拷贝,不用先把整个对象攒进内存)。
package s3api

import (
	"bufio"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"strconv"
	"strings"
)

// ErrBodyVerificationFailed 包装两种流式 Reader 在校验失败时返回的错误,
// 调用方(s3api 的 PutObject handler)用 errors.Is 判断"这是签名/哈希问题"
// 而不是普通的读写 I/O 错误,从而映射成 403 SignatureDoesNotMatch 而不是
// 500 InternalError。
var ErrBodyVerificationFailed = errors.New("s3api: request body failed signature/hash verification")

// hashCheckedReader 包装直接哈希形态(X-Amz-Content-Sha256 是内容本身的
// sha256)的请求体:边读边算 sha256,读到源 EOF 时和声明的哈希比对一次,
// 不一致时把这次 Read 的错误替换成 ErrBodyVerificationFailed(而不是把
// 已经读到的字节静默当作合法数据放行)。
type hashCheckedReader struct {
	src      io.Reader
	hasher   hash.Hash
	wantHex  string
	verified bool
}

func newHashCheckedReader(src io.Reader, wantHex string) io.Reader {
	return &hashCheckedReader{src: src, hasher: sha256.New(), wantHex: wantHex}
}

func (r *hashCheckedReader) Read(p []byte) (int, error) {
	n, err := r.src.Read(p)
	if n > 0 {
		r.hasher.Write(p[:n])
	}
	if err == io.EOF && !r.verified {
		r.verified = true
		got := hex.EncodeToString(r.hasher.Sum(nil))
		if subtle.ConstantTimeCompare([]byte(got), []byte(strings.ToLower(r.wantHex))) != 1 {
			return n, fmt.Errorf("%w: content hash mismatch", ErrBodyVerificationFailed)
		}
	}
	return n, err
}

// chunkedReader 流式解码 aws-chunked(STREAMING-AWS4-HMAC-SHA256-PAYLOAD)
// 编码的请求体:每次 Read 按需解出下一个 chunk、验证它的签名(和
// sigv4.go 里 decodeChunkedBody 的签名链算法完全一致,只是从"一次性解码
// 全部"改成"惰性解码一块"),再把解码出的数据交还给调用方,不在内存里
// 攒完整的 body。
type chunkedReader struct {
	br                *bufio.Reader
	signingKey        []byte
	amzDate, scope    string
	previousSignature string

	pending []byte // 当前 chunk 里还没交还给调用方的数据
	done    bool
	err     error
}

func newChunkedReader(src io.Reader, signingKey []byte, amzDate, scope, seedSignature string) io.Reader {
	return &chunkedReader{
		br: bufio.NewReader(src), signingKey: signingKey,
		amzDate: amzDate, scope: scope, previousSignature: seedSignature,
	}
}

func (c *chunkedReader) Read(p []byte) (int, error) {
	if c.err != nil {
		return 0, c.err
	}
	for len(c.pending) == 0 && !c.done {
		if err := c.readNextChunk(); err != nil {
			c.err = err
			return 0, err
		}
	}
	if len(c.pending) == 0 {
		return 0, io.EOF
	}
	n := copy(p, c.pending)
	c.pending = c.pending[n:]
	return n, nil
}

// readNextChunk 解析一个 chunk 头("<十六进制长度>;chunk-signature=<签名>")、
// 读取对应长度的数据 + 结尾的 "\r\n"、验证签名,和 sigv4.go 里
// decodeChunkedBody 循环体逐条对应,只是每次调用只推进一个 chunk。
func (c *chunkedReader) readNextChunk() error {
	line, err := c.br.ReadString('\n')
	if err != nil && line == "" {
		return fmt.Errorf("read chunk header: %w", err)
	}
	line = strings.TrimRight(line, "\r\n")
	sizeHex, sigPart, ok := strings.Cut(line, ";")
	if !ok {
		return fmt.Errorf("%w: malformed chunk header %q", ErrBodyVerificationFailed, line)
	}
	size, err := strconv.ParseInt(strings.TrimSpace(sizeHex), 16, 64)
	if err != nil {
		return fmt.Errorf("%w: malformed chunk size %q: %v", ErrBodyVerificationFailed, sizeHex, err)
	}
	const sigPrefix = "chunk-signature="
	sigPart = strings.TrimSpace(sigPart)
	if !strings.HasPrefix(sigPart, sigPrefix) {
		return fmt.Errorf("%w: malformed chunk signature field %q", ErrBodyVerificationFailed, sigPart)
	}
	chunkSignature := strings.TrimPrefix(sigPart, sigPrefix)

	data := make([]byte, size)
	if size > 0 {
		if _, err := io.ReadFull(c.br, data); err != nil {
			return fmt.Errorf("read chunk data: %w", err)
		}
	}
	if _, err := io.ReadFull(c.br, make([]byte, 2)); err != nil {
		return fmt.Errorf("read chunk trailer: %w", err)
	}

	chunkStringToSign := strings.Join([]string{
		chunkAlgorithmName,
		c.amzDate,
		c.scope,
		c.previousSignature,
		emptyStringSHA256Hex,
		hashHex(data),
	}, "\n")
	expected := hex.EncodeToString(hmacSHA256(c.signingKey, []byte(chunkStringToSign)))
	if subtle.ConstantTimeCompare([]byte(expected), []byte(strings.ToLower(chunkSignature))) != 1 {
		return fmt.Errorf("%w: chunk signature mismatch", ErrBodyVerificationFailed)
	}
	c.previousSignature = chunkSignature

	if size == 0 {
		c.done = true
		return nil
	}
	c.pending = data
	return nil
}
