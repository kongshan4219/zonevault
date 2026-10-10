// config 包负责从 config.json 加载 ZoneVault 的运行时配置。
package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"zonevault/internal/database"
)

// Config 只镜像 config.json 中已确认切片需要的那部分字段。未知字段会被忽略,
// 这样后续切片新增自己的配置段时,不会影响已经在用的字段。
type Config struct {
	// CookieSecure 在 HTTPS 反向代理部署时显式开启；缺省允许开发阶段 HTTP。
	CookieSecure bool              `json:"cookie_secure"`
	SQLite       SQLiteConfig      `json:"sqlite"`
	ListenAddr   string            `json:"listen_addr"`
	UploadCache  UploadCacheConfig `json:"upload_cache"`
	S3           S3Config          `json:"s3"`
}

// S3Config 描述切片 25 的独立 S3 协议监听器
// (docs/slices/25-s3-endpoint-and-buckets.md §1.5)。ListenAddr 为空(config.json
// 里完全不写 "s3" 段,或写了但留空)即视为该协议层未启用,serve() 不会为它
// 起第二个监听器——保持现有部署的暴露面不变是明确要求。
type S3Config struct {
	ListenAddr string `json:"listen_addr"`

	// MaxObjectBytes 是单次 PutObject 的硬顶(docs/slices/26-s3-object-read-write.md
	// §1.4 决策 2),0(未配置)时由 internal/s3api 取默认值,不在这里强制要求非零
	// ——本节点整体是可选的(ListenAddr 为空即不启用协议层),不应该在没启用时
	// 也要求配置这个字段。
	MaxObjectBytes ByteSize `json:"max_object_bytes"`

	// SyncMaxObjectBytes 是桶同步从外部桶拉取单个对象的显式上限
	// (docs/slices/51-sync-large-object-pull.md §2)。0(未配置)表示不设
	// 独立上限,能不能拉取完全由 upload_cache.max_bytes 决定——拉取路径在
	// 下载前要按对象声明大小预占整份缓存配额。这个字段和 ListenAddr 无关:
	// 桶同步不要求启用 S3 协议监听器,不启用时它照样生效。
	SyncMaxObjectBytes ByteSize `json:"sync_max_object_bytes"`
}

// UploadCacheConfig 描述切片 09 上传缓存目录:上传的字节先落在这里,由后续
// 切片消费进真实 zone 存储。Dir 不存在时由 zonevaultd 启动时创建。
type UploadCacheConfig struct {
	Dir      string   `json:"dir"`
	MaxBytes ByteSize `json:"max_bytes"`
}

// ByteSize 是 max_bytes 这类配置字段的取值类型:兼容纯字节数(JSON 数字,
// 旧配置写法继续有效)和带单位后缀的字符串(如 "1g"/"1G"/"512m"/"512M",
// 大小写不敏感,K/M/G/T 按 1024 进制换算),运维手写配置时不用心算字节数。
type ByteSize uint64

// byteSizeUnits 的 key 已经是小写,匹配前先把后缀字符归一化成小写。
var byteSizeUnits = map[byte]uint64{
	'k': 1 << 10,
	'm': 1 << 20,
	'g': 1 << 30,
	't': 1 << 40,
}

// UnmarshalJSON 优先按字符串解析(可带单位后缀),输入本身是 JSON 数字时按
// 纯字节数解析,两种写法在 config.json 里都合法。
func (b *ByteSize) UnmarshalJSON(data []byte) error {
	var s string
	if err := json.Unmarshal(data, &s); err == nil {
		v, err := parseByteSize(s)
		if err != nil {
			return fmt.Errorf("invalid byte size %q: %w", s, err)
		}
		*b = ByteSize(v)
		return nil
	}
	var n uint64
	if err := json.Unmarshal(data, &n); err != nil {
		return fmt.Errorf("invalid byte size: %s", data)
	}
	*b = ByteSize(n)
	return nil
}

// parseByteSize 解析形如 "1073741824"、"1g"、"512M" 的字符串:单位后缀是
// 最后一个字符,不区分大小写;没有后缀(纯数字)时按字节数解析。
func parseByteSize(s string) (uint64, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, fmt.Errorf("empty value")
	}
	last := s[len(s)-1]
	if last >= 'A' && last <= 'Z' {
		last += 'a' - 'A'
	}
	unit, hasUnit := byteSizeUnits[last]
	numPart := s
	if hasUnit {
		numPart = strings.TrimSpace(s[:len(s)-1])
	}
	if numPart == "" {
		return 0, fmt.Errorf("missing number before unit %q", string(s[len(s)-1]))
	}
	n, err := strconv.ParseUint(numPart, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("parse number %q: %w", numPart, err)
	}
	if !hasUnit {
		return n, nil
	}
	if n != 0 && n > (^uint64(0))/unit {
		return 0, fmt.Errorf("value overflows uint64")
	}
	return n * unit, nil
}

// SQLiteConfig 指定本地元数据库文件，路径独立于上传缓存。
type SQLiteConfig struct {
	Path string `json:"path"`
}

// Load 读取并校验 config.json。
func Load(path string) (*Config, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read config: %w", err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	if _, legacy := fields["mysql"]; legacy {
		return nil, fmt.Errorf("%s: mysql config is no longer supported; configure sqlite.path and a new empty upload cache", path)
	}
	var cfg Config
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	if err := cfg.SQLite.Validate(); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if cfg.ListenAddr == "" {
		return nil, fmt.Errorf("%s: listen_addr is empty", path)
	}
	if cfg.UploadCache.Dir == "" {
		return nil, fmt.Errorf("%s: upload_cache.dir is empty", path)
	}
	if cfg.UploadCache.MaxBytes == 0 {
		return nil, fmt.Errorf("%s: upload_cache.max_bytes must be greater than 0", path)
	}
	if err := database.ValidateLocation(cfg.SQLite.Path, cfg.UploadCache.Dir); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &cfg, nil
}

// Validate 检查绝对文件路径，避免改变工作目录后误建空库。
func (s SQLiteConfig) Validate() error {
	if !filepath.IsAbs(s.Path) {
		return fmt.Errorf("sqlite.path must be an absolute database file path")
	}
	_, err := database.CanonicalPath(s.Path)
	return err
}
