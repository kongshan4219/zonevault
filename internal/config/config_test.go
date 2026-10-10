package config

import (
	"os"
	"path/filepath"
	"testing"
)

func writeConfig(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("write temp config: %v", err)
	}
	return path
}

func TestLoadReadsSQLiteAndIgnoresUnknownKeys(t *testing.T) {
	cfg, err := Load(writeConfig(t, `{"listen_addr":":28282","sqlite":{"path":"/srv/cache/zonevault-config-test/metadata.db"},"upload_cache":{"dir":"/srv/cache/zonevault-config-test/cache","max_bytes":"1g"},"cookie_secure":true,"unused":42}`))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.SQLite.Path != "/srv/cache/zonevault-config-test/metadata.db" || !cfg.CookieSecure || cfg.UploadCache.MaxBytes != 1<<30 {
		t.Fatalf("config: %+v", cfg)
	}
}

// TestLoadS3SyncMaxObjectBytes 覆盖 docs/slices/51-sync-large-object-pull.md §2:
// 桶同步的拉取上限是可选的,不写这个键就是 0(不设独立上限),写了按和
// upload_cache.max_bytes 一样的 ByteSize 口径解析。
func TestLoadS3SyncMaxObjectBytes(t *testing.T) {
	base := `"listen_addr":":28282","sqlite":{"path":"/srv/cache/zonevault-config-test/metadata.db"},"upload_cache":{"dir":"/tmp/cache","max_bytes":1}`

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
	base := `"listen_addr":":28282","sqlite":{"path":"/srv/cache/zonevault-config-test/metadata.db"}`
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
	base := `"listen_addr":":28282","sqlite":{"path":"/srv/cache/zonevault-config-test/metadata.db"}`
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
	validBase := `"listen_addr":":28282","sqlite":{"path":"/srv/cache/zonevault-config-test/metadata.db"}`
	cases := map[string]string{
		"missing sqlite":       `{"listen_addr":":28282","upload_cache":{"dir":"/tmp/x","max_bytes":1}}`,
		"empty sqlite path":    `{"listen_addr":":28282","sqlite":{"path":""},"upload_cache":{"dir":"/tmp/x","max_bytes":1}}`,
		"legacy mysql":         `{"mysql":{"host":"h","port":3306,"user":"u","database":"d"}}`,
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

// 缺省与显式 false 均支持 LAN HTTP，true 留给 HTTPS 反向代理。
func TestLoadCookieSecure(t *testing.T) {
	base := `"listen_addr":":28282","sqlite":{"path":"/srv/cache/zonevault-config-test/metadata.db"},"upload_cache":{"dir":"/tmp/cache","max_bytes":1}`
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

func TestLoadRejectsLegacyAndCacheDatabase(t *testing.T) {
	for _, fields := range []string{
		`"sqlite":{"path":"relative.db"}`,
		`"sqlite":{"path":"/srv/cache/config-test/cache/metadata.db"}`,
		`"sqlite":{"path":"/srv/cache/config-test/metadata.db"},"mysql":{}`,
	} {
		_, err := Load(writeConfig(t, `{"listen_addr":":1","upload_cache":{"dir":"/srv/cache/config-test/cache","max_bytes":1},`+fields+`}`))
		if err == nil {
			t.Fatalf("accepted %s", fields)
		}
	}
}
