// perfbaseline 是只由显式脚本入口调用的负载与证据工具，不接入运行服务。
package perfbaseline

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"io"

	"golang.org/x/sys/unix"
)

type zeros struct{}

func (zeros) Read(p []byte) (int, error) { clear(p); return len(p), nil }

// payload 使用 AES-CTR 的固定种子字节流，支持独立计算 Range，不保存大对象副本。
func payload(seed string, offset, size int64) io.Reader {
	key := sha256.Sum256([]byte(seed))
	block, _ := aes.NewCipher(key[:])
	iv := make([]byte, aes.BlockSize)
	binary.BigEndian.PutUint64(iv[8:], uint64(offset/16))
	r := &cipher.StreamReader{S: cipher.NewCTR(block, iv), R: zeros{}}
	if skip := offset % 16; skip != 0 {
		_, _ = io.CopyN(io.Discard, r, skip)
	}
	return io.LimitReader(r, size)
}
func digest(seed string, offset, size int64) string {
	h := sha256.New()
	_, _ = io.Copy(h, payload(seed, offset, size))
	return hex.EncodeToString(h.Sum(nil))
}
func mono() int64 {
	var t unix.Timespec
	if err := unix.ClockGettime(unix.CLOCK_MONOTONIC, &t); err != nil {
		panic(err)
	}
	return t.Nano()
}

type object struct {
	Name      string `json:"name"`
	Size      int64  `json:"size"`
	Seed      string `json:"seed"`
	SHA       string `json:"sha256"`
	ID        string `json:"id,omitempty"`
	Parent    string `json:"parent,omitempty"`
	Accepted  bool   `json:"accepted"`
	Attempted bool   `json:"attempted"`
}

func makeObject(name string, size int64, seed string) object {
	return object{Name: name, Size: size, Seed: seed, SHA: digest(seed, 0, size)}
}
