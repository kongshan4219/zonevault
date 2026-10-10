package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"zonevault/internal/auth"
	"zonevault/internal/migrate"
	"zonevault/internal/testdb"
)

// 独立文件库运行真实迁移，再经 CLI 分发、配置加载、逐行输入、保存和登录全链路。
func TestCLIPasswordPreservesAcceptedBytes(t *testing.T) {
	db, cleanup, err := testdb.Open()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)
	source, err := migrate.EmbeddedSource()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := (&migrate.Runner{DB: db, Source: source}).Run(testCtx(t)); err != nil {
		t.Fatal(err)
	}
	var seq int
	var name, path string
	if err := db.QueryRowContext(testCtx(t), "PRAGMA database_list").Scan(&seq, &name, &path); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(t.TempDir(), "synthetic-config.json")
	cfg, _ := json.Marshal(map[string]any{"listen_addr": "127.0.0.1:0", "sqlite": map[string]string{"path": path}, "upload_cache": map[string]any{"dir": t.TempDir(), "max_bytes": "1g"}})
	if err := os.WriteFile(configPath, cfg, 0600); err != nil {
		t.Fatal(err)
	}
	service := &auth.Service{DB: db}
	for _, tc := range []struct {
		name, password string
		valid          bool
	}{
		{"normal", "ordinary-password", true}, {"spaces", " padded-secret ", true}, {"tabs", "\tpadded-secret\t", true},
		{"historical-short", "x", true}, {"bcrypt-limit", strings.Repeat("x", 72), true},
		{"empty", "", false}, {"only-whitespace", "        ", false}, {"over-bcrypt-limit", strings.Repeat("x", 73), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var before string
			if err := db.QueryRowContext(testCtx(t), "SELECT password_hash FROM users WHERE username='admin'").Scan(&before); err != nil {
				t.Fatal(err)
			}
			var output bytes.Buffer
			err := run([]string{"set-admin-password", "-config", configPath}, bytes.NewBufferString(tc.password+"\n"), &output)
			if !tc.valid {
				if err == nil {
					t.Fatal("invalid CLI password accepted")
				}
				var after string
				if e := db.QueryRowContext(testCtx(t), "SELECT password_hash FROM users WHERE username='admin'").Scan(&after); e != nil {
					t.Fatal(e)
				}
				if after != before {
					t.Fatal("rejected CLI input changed password")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if _, e := service.Login(testCtx(t), "admin", tc.password); e != nil {
				t.Fatalf("accepted CLI password cannot log in: %v", e)
			}
			if strings.Contains(output.String(), tc.password) {
				t.Fatal("CLI output exposed password")
			}
		})
	}
}
