package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-sql-driver/mysql"
)

func writeConfig(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("write temp config: %v", err)
	}
	return path
}

func TestLoadReadsMySQLSectionAndIgnoresUnknownKeys(t *testing.T) {
	// 真实的 config.json 里已经带有属于后续切片的字段,
	// 加载逻辑不应该关心它们。
	path := writeConfig(t, `{
	  "listen_addr": ":28282",
	  "mysql": {
	    "host": "db.example.invalid",
	    "port": 32351,
	    "user": "zonevault",
	    "password": "secret",
	    "database": "zonevault",
	    "tls": "preferred"
	  },
	  "upload_cache": { "dir": "/var/lib/zonevault/cache", "max_bytes": 1073741824 },
	  "cookie_secure": true,
	  "refresh_token_ttl": "168h"
	}`)

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	want := MySQLConfig{
		Host: "db.example.invalid", Port: 32351, User: "zonevault",
		Password: "secret", Database: "zonevault", TLS: "preferred",
	}
	if !cfg.CookieSecure {
		t.Error("cookie_secure=true was not loaded")
	}
	if cfg.MySQL != want {
		t.Errorf("MySQL = %+v, want %+v", cfg.MySQL, want)
	}
	wantCache := UploadCacheConfig{Dir: "/var/lib/zonevault/cache", MaxBytes: 1073741824}
	if cfg.UploadCache != wantCache {
		t.Errorf("UploadCache = %+v, want %+v", cfg.UploadCache, wantCache)
	}
}

// TestLoadS3SyncMaxObjectBytes 覆盖 docs/slices/51-sync-large-object-pull.md §2:
// 桶同步的拉取上限是可选的,不写这个键就是 0(不设独立上限),写了按和
// upload_cache.max_bytes 一样的 ByteSize 口径解析。
func TestLoadS3SyncMaxObjectBytes(t *testing.T) {
	base := `"listen_addr":":28282","mysql":{"host":"h","port":3306,"user":"u","database":"d"},"upload_cache":{"dir":"/tmp/cache","max_bytes":1}`

	cfg, err := Load(writeConfig(t, `{`+base+`,"s3":{"listen_addr":"0.0.0.0:29000","sync_max_object_bytes":"8G"}}`))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.S3.SyncMaxObjectBytes != 8<<30 {
		t.Errorf("SyncMaxObjectBytes = %d, want %d", cfg.S3.SyncMaxObjectBytes, uint64(8<<30))
	}

	// 整段不写,以及写了 s3 段但不写这个键,都应该是 0。
	for name, body := range map[string]string{
		"s3 段缺失":     `{` + base + `}`,
		"s3 段里没有这个键": `{` + base + `,"s3":{"listen_addr":"0.0.0.0:29000"}}`,
	} {
		cfg, err := Load(writeConfig(t, body))
		if err != nil {
			t.Fatalf("Load(%s): %v", name, err)
		}
		if cfg.S3.SyncMaxObjectBytes != 0 {
			t.Errorf("Load(%s): SyncMaxObjectBytes = %d, want 0", name, cfg.S3.SyncMaxObjectBytes)
		}
	}
}

func TestLoadUploadCacheMaxBytesAcceptsUnitSuffixes(t *testing.T) {
	base := `"listen_addr":":28282","mysql":{"host":"h","port":3306,"user":"u","database":"d"}`
	cases := map[string]struct {
		raw  string
		want ByteSize
	}{
		"lowercase g":         {`"1g"`, 1 << 30},
		"uppercase G":         {`"1G"`, 1 << 30},
		"uppercase M":         {`"512M"`, 512 << 20},
		"lowercase m":         {`"512m"`, 512 << 20},
		"lowercase k":         {`"2k"`, 2 << 10},
		"uppercase T":         {`"1T"`, 1 << 40},
		"plain number string": {`"1073741824"`, 1073741824},
		"json number":         {`1073741824`, 1073741824},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			body := `{` + base + `,"upload_cache":{"dir":"/tmp/x","max_bytes":` + tc.raw + `}}`
			cfg, err := Load(writeConfig(t, body))
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if cfg.UploadCache.MaxBytes != tc.want {
				t.Errorf("MaxBytes = %d, want %d", cfg.UploadCache.MaxBytes, tc.want)
			}
		})
	}
}

func TestLoadUploadCacheMaxBytesRejectsGarbage(t *testing.T) {
	base := `"listen_addr":":28282","mysql":{"host":"h","port":3306,"user":"u","database":"d"}`
	cases := []string{`"1x"`, `"g"`, `""`, `"-1g"`, `"1.5g"`}
	for _, raw := range cases {
		t.Run(raw, func(t *testing.T) {
			body := `{` + base + `,"upload_cache":{"dir":"/tmp/x","max_bytes":` + raw + `}}`
			if _, err := Load(writeConfig(t, body)); err == nil {
				t.Fatalf("Load(max_bytes=%s) succeeded, want an error", raw)
			}
		})
	}
}

func TestLoadRejectsBadConfigs(t *testing.T) {
	validBase := `"listen_addr":":28282","mysql":{"host":"h","port":3306,"user":"u","database":"d"}`
	cases := map[string]string{
		"missing host":         `{"mysql":{"port":3306,"user":"u","database":"d"}}`,
		"bad port":             `{"mysql":{"host":"h","port":0,"user":"u","database":"d"}}`,
		"missing user":         `{"mysql":{"host":"h","port":3306,"database":"d"}}`,
		"missing db":           `{"mysql":{"host":"h","port":3306,"user":"u"}}`,
		"unknown tls":          `{"mysql":{"host":"h","port":3306,"user":"u","database":"d","tls":"maybe"}}`,
		"not json":             `{`,
		"missing upload_cache": `{` + validBase + `}`,
		"empty cache dir":      `{` + validBase + `,"upload_cache":{"dir":"","max_bytes":1}}`,
		"zero cache max_bytes": `{` + validBase + `,"upload_cache":{"dir":"/tmp/x","max_bytes":0}}`,
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := Load(writeConfig(t, body)); err == nil {
				t.Fatal("Load succeeded, want an error")
			}
		})
	}
}

func TestLoadReportsMissingFile(t *testing.T) {
	if _, err := Load(filepath.Join(t.TempDir(), "absent.json")); err == nil {
		t.Fatal("Load succeeded on a missing file, want an error")
	}
}

func TestDSN(t *testing.T) {
	m := MySQLConfig{
		Host: "192.0.2.10", Port: 32351, User: "zonevault",
		// 密码里带 DSN 元字符也必须原样保留。
		Password: "p@ss/w:rd?x", Database: "zonevault", TLS: "preferred",
	}

	plain := m.DSN(false)
	if strings.Contains(plain, "multiStatements") {
		t.Errorf("DSN(false) = %q, must not enable multiStatements", plain)
	}
	if !strings.Contains(m.DSN(true), "multiStatements=true") {
		t.Errorf("DSN(true) = %q, want multiStatements enabled", m.DSN(true))
	}

	// 真正要验证的是能被驱动自己的解析器原样解析回来:
	// 这才能证明密码和各项连接配置都完整送达。
	parsed, err := mysql.ParseDSN(plain)
	if err != nil {
		t.Fatalf("ParseDSN(%q): %v", plain, err)
	}
	if parsed.User != m.User || parsed.Passwd != m.Password {
		t.Errorf("credentials = %q/%q, want %q/%q", parsed.User, parsed.Passwd, m.User, m.Password)
	}
	if parsed.Addr != "192.0.2.10:32351" || parsed.DBName != m.Database {
		t.Errorf("target = %q/%q, want %q/%q", parsed.Addr, parsed.DBName, "192.0.2.10:32351", m.Database)
	}
	if parsed.Collation != Collation {
		t.Errorf("collation = %q, want %q", parsed.Collation, Collation)
	}
	if !parsed.ParseTime {
		t.Error("parseTime is off, want on")
	}
	if parsed.Loc != time.UTC {
		t.Errorf("loc = %v, want UTC", parsed.Loc)
	}
	if parsed.TLSConfig != "preferred" {
		t.Errorf("tls = %q, want %q", parsed.TLSConfig, "preferred")
	}
}

func TestDSNOmitsTLSWhenUnset(t *testing.T) {
	m := MySQLConfig{Host: "h", Port: 3306, User: "u", Database: "d"}
	if got := m.DSN(false); strings.Contains(got, "tls=") {
		t.Errorf("DSN = %q, want no tls parameter", got)
	}
}

// 缺省与显式 false 均支持 LAN HTTP，true 留给 HTTPS 反向代理。
func TestLoadCookieSecure(t *testing.T) {
	base := `"listen_addr":":28282","mysql":{"host":"h","port":3306,"user":"u","database":"d"},"upload_cache":{"dir":"/tmp/cache","max_bytes":1}`
	for _, tc := range []struct {
		field         string
		want, invalid bool
	}{
		{"", false, false},
		{`,"cookie_secure":false`, false, false},
		{`,"cookie_secure":true`, true, false},
		{`,"cookie_secure":"false"`, false, true},
	} {
		cfg, err := Load(writeConfig(t, `{`+base+tc.field+`}`))
		if tc.invalid {
			if err == nil {
				t.Error("string cookie_secure accepted")
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if cfg.CookieSecure != tc.want {
			t.Errorf("CookieSecure = %v, want %v", cfg.CookieSecure, tc.want)
		}
	}
}
