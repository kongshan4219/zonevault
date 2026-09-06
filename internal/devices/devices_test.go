// 这套 DB fixture 工具是特意从 internal/auth/auth_test.go 复制过来的:只连
// 一次 config.json 里的 MySQL,每个 fixture 用自己专属的 zvtest_<pid>_<n>_
// 表名前缀隔离,用前用后都删掉(AGENTS.md §6)。之所以复制而不是共用,是因为
// 这里只需要 devices 一张表,和 auth 包的 users/sessions 是不同的表集合。
package devices

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	_ "github.com/go-sql-driver/mysql"

	"zonevault/internal/config"
	"zonevault/internal/migrate"
	"zonevault/internal/storage"
)

var (
	testDBOnce   sync.Once
	testDBHandle *sql.DB
	testDBSkip   string
	testDBErr    error
	prefixSeq    atomic.Uint64
)

func testDB(t *testing.T) *sql.DB {
	t.Helper()
	testDBOnce.Do(func() {
		path := os.Getenv("ZONEVAULT_TEST_CONFIG")
		if path == "" {
			path = filepath.Join("..", "..", "config.json")
		}
		if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
			testDBSkip = fmt.Sprintf("%s not found; set ZONEVAULT_TEST_CONFIG to run the devices tests", path)
			return
		}
		cfg, err := config.Load(path)
		if err != nil {
			testDBErr = err
			return
		}
		db, err := sql.Open("mysql", cfg.MySQL.DSN(true))
		if err != nil {
			testDBErr = fmt.Errorf("open mysql: %w", err)
			return
		}
		db.SetMaxOpenConns(8)
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := db.PingContext(ctx); err != nil {
			db.Close()
			testDBErr = fmt.Errorf("connect to %s:%d/%s: %w", cfg.MySQL.Host, cfg.MySQL.Port, cfg.MySQL.Database, err)
			return
		}
		testDBHandle = db
	})
	switch {
	case testDBSkip != "":
		t.Skip(testDBSkip)
	case testDBErr != nil:
		t.Fatal(testDBErr)
	}
	return testDBHandle
}

func testCtx(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	t.Cleanup(cancel)
	return ctx
}

// newFixture 给一个测试分配它自己的 devices 表,用真实的嵌入迁移 SQL
// (0005_devices.up.sql)建出来。
func newFixture(t *testing.T) (*sql.DB, string) {
	t.Helper()
	db := testDB(t)
	prefix := fmt.Sprintf("zvtest_%d_%d_", os.Getpid(), prefixSeq.Add(1))
	dropPrefixed(t, db, prefix)
	createDevicesTable(t, db, prefix)
	t.Cleanup(func() { dropPrefixed(t, db, prefix) })
	return db, prefix
}

func dropPrefixed(t *testing.T, db *sql.DB, prefix string) {
	t.Helper()
	ctx := testCtx(t)
	rows, err := db.QueryContext(ctx,
		"SELECT table_name FROM information_schema.tables WHERE table_schema = DATABASE()")
	if err != nil {
		t.Fatalf("list tables: %v", err)
	}
	var doomed []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			rows.Close()
			t.Fatalf("list tables: %v", err)
		}
		if strings.HasPrefix(name, prefix) {
			doomed = append(doomed, name)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatalf("list tables: %v", err)
	}
	for _, name := range doomed {
		if _, err := db.ExecContext(ctx, "DROP TABLE IF EXISTS `"+name+"`"); err != nil {
			t.Fatalf("drop %s: %v", name, err)
		}
	}
}

// backfillBlockPattern 匹配 UUID 迁移里 "-- BEGIN BACKFILL ... -- END BACKFILL"
// 之间的跨表回填语句:对一张全新的空 fixture 表没有意义,而且可能引用当前
// fixture 根本没建出来的其它表,重放前必须去掉。
var backfillBlockPattern = regexp.MustCompile(`(?s)-- BEGIN BACKFILL.*?-- END BACKFILL\n?`)

func stripBackfill(sql string) string {
	return backfillBlockPattern.ReplaceAllString(sql, "")
}

// createDevicesTable 依次重放 0005(建表)和 0024(id 转 UUID,去掉跨表回填段)
// 两个真实迁移,这样 fixture 的表结构和生产环境最终形态一致。
func createDevicesTable(t *testing.T, db *sql.DB, prefix string) {
	t.Helper()
	source, err := migrate.EmbeddedSource()
	if err != nil {
		t.Fatalf("load embedded migrations: %v", err)
	}
	ctx := testCtx(t)
	for _, name := range []string{"devices", "devices_ids_to_uuid"} {
		var m migrate.Migration
		var found bool
		for _, cand := range source {
			if cand.Name == name {
				m, found = cand, true
				break
			}
		}
		if !found {
			t.Fatalf("embedded migration %q not found", name)
		}
		ddl := stripBackfill(m.SQL)
		ddl = strings.ReplaceAll(ddl, "`devices`", "`"+prefix+"devices`")
		if !strings.Contains(ddl, "`"+prefix+"devices`") {
			t.Fatalf("could not point the %s migration at %sdevices", name, prefix)
		}
		if _, err := db.ExecContext(ctx, ddl); err != nil {
			t.Fatalf("apply %s migration against %sdevices: %v", name, prefix, err)
		}
	}
	// devices 是 0033(drop_legacy_integer_ids)清理的四张表之一,但那个迁移
	// 文件一次性对 users/devices/zone_contents/files 四张表各下一条 DROP
	// COLUMN,不能整份重放(会指向另外三张没加前缀的真表)。这里直接手写
	// 同等效果的单表语句,让 fixture 表结构追上生产环境的最终形态——
	// 不这样做的话 id_old 会留着 NOT NULL 且没有默认值,后续 INSERT 会报
	// Error 1364。
	if _, err := db.ExecContext(ctx, "ALTER TABLE `"+prefix+"devices` DROP COLUMN `id_old`"); err != nil {
		t.Fatalf("drop id_old from %sdevices: %v", prefix, err)
	}
}

var epoch = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

func newTestService(db *sql.DB, prefix string, sc *storage.Scanner) *Service {
	return &Service{
		DB:           db,
		DevicesTable: prefix + "devices",
		Storage:      sc,
		Now:          func() time.Time { return epoch },
	}
}

func countRows(t *testing.T, db *sql.DB, prefix string) int {
	t.Helper()
	var n int
	if err := db.QueryRowContext(testCtx(t), fmt.Sprintf("SELECT COUNT(*) FROM `%sdevices`", prefix)).Scan(&n); err != nil {
		t.Fatalf("count devices: %v", err)
	}
	return n
}

// ---- 合成 sysfs/mounts 树的 helper,和 internal/storage 测试同一个思路,
// 但为了不跨包依赖未导出的东西,这里独立写一份最小实现。 ----

type fakeDevice struct {
	name         string
	zoned        string
	size         string
	model        string
	vendor       string
	serial       string
	deviceWWID   string
	nrZones      string
	chunkSectors string
	maxOpenZones string
	logicalBlock string
}

func writeFakeDevice(t *testing.T, root string, d fakeDevice) {
	t.Helper()
	dir := filepath.Join(root, d.name)
	deviceDir := filepath.Join(dir, "device")
	queueDir := filepath.Join(dir, "queue")
	for _, p := range []string{deviceDir, queueDir} {
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", p, err)
		}
	}
	write := func(path, content string) {
		if content == "" {
			return
		}
		if err := os.WriteFile(path, []byte(content+"\n"), 0o644); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
	}
	write(filepath.Join(queueDir, "zoned"), d.zoned)
	write(filepath.Join(dir, "size"), d.size)
	write(filepath.Join(deviceDir, "model"), d.model)
	write(filepath.Join(deviceDir, "vendor"), d.vendor)
	write(filepath.Join(deviceDir, "serial"), d.serial)
	write(filepath.Join(deviceDir, "wwid"), d.deviceWWID)
	write(filepath.Join(queueDir, "nr_zones"), d.nrZones)
	write(filepath.Join(queueDir, "chunk_sectors"), d.chunkSectors)
	write(filepath.Join(queueDir, "max_open_zones"), d.maxOpenZones)
	write(filepath.Join(queueDir, "logical_block_size"), d.logicalBlock)
}

func writeMounts(t *testing.T, content string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "mounts")
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write mounts: %v", err)
	}
	return path
}

// newRegisterableSDA 搭建一个和真实验收盘同形状的最小可登记 HM-SMR 合成
// 设备:host-managed、有 wwid、挂载在一个带 seq/ 的目录上,seq/ 下有一个
// 可写文件——RegisterDevice 之后紧接着算出的 status 应当是 ok。
func newRegisterableSDA(t *testing.T) (*storage.Scanner, string) {
	t.Helper()
	root := t.TempDir()
	writeFakeDevice(t, root, fakeDevice{
		name: "sda", zoned: "host-managed", size: "27344764928",
		model: "HSH721414ALN6M0", vendor: "ATA", serial: "VFG45YYC",
		deviceWWID: "naa.5000cca274c1e7e1",
		nrZones:    "52156", chunkSectors: "524288", maxOpenZones: "128", logicalBlock: "4096",
	})
	mountDir := t.TempDir()
	seqDir := filepath.Join(mountDir, "seq")
	if err := os.MkdirAll(seqDir, 0o755); err != nil {
		t.Fatalf("mkdir seq: %v", err)
	}
	if err := os.WriteFile(filepath.Join(seqDir, "0"), nil, 0o644); err != nil {
		t.Fatalf("write seq/0: %v", err)
	}
	mountsPath := writeMounts(t, "/dev/sda "+mountDir+" zonefs rw 0 0\n")
	return &storage.Scanner{SysBlockRoot: root, ProcMountsPath: mountsPath}, "naa.5000cca274c1e7e1"
}
