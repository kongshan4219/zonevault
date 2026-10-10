// testdb 为测试提供独立文件库和真实 SQLite 基线，不读取运行配置。
package testdb

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"zonevault/internal/database"
	"zonevault/internal/instancelock"
	"zonevault/internal/migrate"
)

// Root 是数据库 fixture 的磁盘目录，不使用可能为 tmpfs 的 /tmp。
const Root = "/srv/cache/zonevault-sqlite-tests"

// Open 为一个测试包建立独立文件库，返回必须在 TestMain 中调用的清理函数。
func Open() (*database.DB, func(), error) {
	if err := os.MkdirAll(Root, 0o700); err != nil {
		return nil, nil, err
	}
	dir, err := os.MkdirTemp(Root, "zvtest-")
	if err != nil {
		return nil, nil, err
	}
	lock, err := instancelock.Acquire(filepath.Join(dir, "fixture.lock"))
	if err != nil {
		os.RemoveAll(dir)
		return nil, nil, err
	}
	if err := os.WriteFile(filepath.Join(dir, "fixture.owner"), []byte(ownerMarker), 0o600); err != nil {
		lock.Release()
		os.RemoveAll(dir)
		return nil, nil, err
	}
	db, err := database.Open(filepath.Join(dir, "metadata.db"))
	if err != nil {
		lock.Release()
		os.RemoveAll(dir)
		return nil, nil, err
	}
	cleanup := func() {
		if err := db.Close(); err != nil {
			fmt.Fprintln(os.Stderr, "close fixture:", err)
		}
		// 先在持锁时删除目录；测试结束后不会再次使用该路径。
		if err := os.RemoveAll(dir); err != nil {
			fmt.Fprintln(os.Stderr, "remove fixture:", err)
		}
		lock.Release()
	}
	return db, cleanup, nil
}

const ownerMarker = "zonevault-sqlite-fixture-v1\n"

// CleanStale 只删除具有本项目标记且未持锁的 fixture，不读取任何运行配置。
// 调用者仍须在没有测试运行时执行，避免与刚创建 fixture 的初始化窗口重叠。
func CleanStale(root string) (int, error) {
	entries, err := os.ReadDir(root)
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	removed := 0
	for _, entry := range entries {
		if !entry.IsDir() || !strings.HasPrefix(entry.Name(), "zvtest-") {
			continue
		}
		dir := filepath.Join(root, entry.Name())
		marker, err := os.ReadFile(filepath.Join(dir, "fixture.owner"))
		if err != nil || string(marker) != ownerMarker {
			continue
		}
		lock, err := instancelock.Acquire(filepath.Join(dir, "fixture.lock"))
		if errors.Is(err, instancelock.ErrInstanceLocked) {
			continue
		}
		if err != nil {
			return removed, err
		}
		err = os.RemoveAll(dir)
		lock.Release()
		if err != nil {
			return removed, err
		}
		removed++
	}
	return removed, nil
}

var identifier = regexp.MustCompile("`([A-Za-z0-9_]+)`")
var prefixPattern = regexp.MustCompile(`^zvtest_[a-zA-Z0-9_]+_$`)

// Create 从实际嵌入 SQL 建表，并应用该表后续迁移。索引也加前缀，
// 因为 SQLite 的索引名属于整个库。
func Create(t *testing.T, db *database.DB, prefix string, tables ...string) {
	t.Helper()
	if !prefixPattern.MatchString(prefix) {
		t.Fatalf("invalid fixture prefix %q", prefix)
	}
	source, err := migrate.EmbeddedSource()
	if err != nil {
		t.Fatal(err)
	}
	for _, table := range tables {
		found := false
		for _, m := range source {
			if m.Name != table && !(table == "devices" && m.Name == "devices_registration") {
				continue
			}
			found = true
			ddl := identifier.ReplaceAllStringFunc(m.SQL, func(token string) string {
				name := strings.Trim(token, "`")
				if name == table || strings.HasPrefix(name, "idx_") || strings.HasPrefix(name, "uq_") {
					return "`" + prefix + name + "`"
				}
				return token
			})
			if _, err := db.ExecContext(context.Background(), ddl); err != nil {
				t.Fatalf("create %s: %v", table, err)
			}
		}
		if !found {
			t.Fatalf("missing baseline table %s", table)
		}
	}
}

// CreateAll 建立业务表，不播种账号，账号由各测试显式提供。
func CreateAll(t *testing.T, db *database.DB, prefix string) {
	t.Helper()
	source, err := migrate.EmbeddedSource()
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range source {
		if m.Name != "schema_migrations" && m.Name != "users_seed_admin" && m.Name != "devices_registration" {
			Create(t, db, prefix, m.Name)
		}
	}
}
