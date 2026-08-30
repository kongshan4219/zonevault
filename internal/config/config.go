// config 包负责从 config.json 加载 ZoneVault 的运行时配置。
package config

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"strconv"
	"time"

	"github.com/go-sql-driver/mysql"
)

// Collation 应用于每个连接和 ZoneVault 创建的每张表。二进制排序规则保证比较时
// 大小写和重音敏感。
const Collation = "utf8mb4_bin"

// Config 只镜像 config.json 中已确认切片需要的那部分字段。未知字段会被忽略,
// 这样后续切片新增自己的配置段时,不会影响已经在用的字段。
type Config struct {
	MySQL       MySQLConfig       `json:"mysql"`
	ListenAddr  string            `json:"listen_addr"`
	UploadCache UploadCacheConfig `json:"upload_cache"`
}

// UploadCacheConfig 描述切片 09 上传缓存目录:上传的字节先落在这里,由后续
// 切片消费进真实 zone 存储。Dir 不存在时由 zonevaultd 启动时创建。
type UploadCacheConfig struct {
	Dir      string `json:"dir"`
	MaxBytes uint64 `json:"max_bytes"`
}

// MySQLConfig 描述连接运行时元数据库所需的信息。
type MySQLConfig struct {
	Host     string `json:"host"`
	Port     int    `json:"port"`
	User     string `json:"user"`
	Password string `json:"password"`
	Database string `json:"database"`
	TLS      string `json:"tls"`
}

// tlsModes 是 go-sql-driver 自己就能识别的 tls= 取值,不需要额外注册 TLS 配置。
var tlsModes = map[string]bool{
	"":            true,
	"false":       true,
	"true":        true,
	"skip-verify": true,
	"preferred":   true,
}

// Load 读取并校验 config.json。
func Load(path string) (*Config, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read config: %w", err)
	}
	var cfg Config
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	if err := cfg.MySQL.Validate(); err != nil {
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
	return &cfg, nil
}

// Validate 检查 mysql 配置段是否可用。
func (m MySQLConfig) Validate() error {
	switch {
	case m.Host == "":
		return fmt.Errorf("mysql.host is empty")
	case m.Port <= 0 || m.Port > 65535:
		return fmt.Errorf("mysql.port %d is out of range", m.Port)
	case m.User == "":
		return fmt.Errorf("mysql.user is empty")
	case m.Database == "":
		return fmt.Errorf("mysql.database is empty")
	case !tlsModes[m.TLS]:
		return fmt.Errorf("mysql.tls %q is not one of false, true, skip-verify, preferred", m.TLS)
	}
	return nil
}

// DSN 构造 go-sql-driver 使用的连接字符串。
//
// multiStatements 只对迁移连接开启,应用连接池永远不开:单个迁移文件可能包含多条
// 语句,而业务查询不应该出现这种情况。
func (m MySQLConfig) DSN(multiStatements bool) string {
	c := mysql.NewConfig()
	c.Net = "tcp"
	c.Addr = net.JoinHostPort(m.Host, strconv.Itoa(m.Port))
	c.User = m.User
	c.Passwd = m.Password
	c.DBName = m.Database
	c.Collation = Collation
	c.Loc = time.UTC
	c.ParseTime = true
	c.TLSConfig = m.TLS
	c.MultiStatements = multiStatements
	return c.FormatDSN()
}
