// 这套 DB fixture 工具是特意从 internal/uploadcache/uploadcache_test.go 复制
// 过来的(AGENTS.md §6:各包 fixture 刻意不共用):只连一次 config.json 里的
// MySQL,整包共用一套 zvtest_<pid>_ 前缀的表,建表只做一次,测试之间用
// DELETE 清行(切片 48)。本文件的测试聚焦 httpapi 集成测试没有覆盖到的部分:Reconcile 的
// 崩溃回滚/孤儿清理,以及"唯一可写设备"的 0 个/多个边界。dedup、pending 状态
// 写穿透这些端到端行为已经在 internal/httpapi/file_handlers_test.go 里通过
// 真实 HTTP 请求 + drainQueue 验证过,这里不重复。
package zonewrite

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	_ "github.com/go-sql-driver/mysql"
	"github.com/google/uuid"

	"zonevault/internal/config"
	"zonevault/internal/devices"
	"zonevault/internal/files"
	"zonevault/internal/migrate"
	"zonevault/internal/storage"
	"zonevault/internal/uploadcache"
)

var (
	testDBOnce   sync.Once
	testDBHandle *sql.DB
	testDBSkip   string
	testDBErr    error
)

// 切片 48(docs/slices/48-test-fixture-speedup.md):整包共用一套 zvtest_ 表。
// 远程 MySQL 一条 CREATE/ALTER TABLE 要 0.2–1.2s,一条 DELETE 只要 1ms,逐个
// 测试建表再删表曾经占掉本包九成以上的耗时。共用是安全的:本仓库没有任何
// t.Parallel(),包内测试严格串行。
var (
	// sharedPrefix 一个包一套;pid 保证并发跑的其它包不会撞上。
	sharedPrefix = fmt.Sprintf("zvtest_%d_", os.Getpid())
	// sharedTables 存的是带前缀的完整表名,在第一次建表之后从
	// information_schema 回读填上。不手写清单:手写的迟早会和建表流程对不
	// 上,漏登记的表不会被清空,它的行会漏进下一个测试,这种污染极难排查。
	sharedTables []string
	// sharedReady 只在串行的测试之间读写,不需要加锁;建表失败时保持 false,
	// 下一个测试会重试,不会拿到建了一半的表。
	sharedReady bool
)

func testDB(t *testing.T) *sql.DB {
	t.Helper()
	testDBOnce.Do(func() {
		path := os.Getenv("ZONEVAULT_TEST_CONFIG")
		if path == "" {
			path = filepath.Join("..", "..", "config.json")
		}
		if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
			testDBSkip = fmt.Sprintf("%s not found; set ZONEVAULT_TEST_CONFIG to run the zonewrite tests", path)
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

func applyMigration(t *testing.T, db *sql.DB, prefix, migrationName, tableName string) {
	t.Helper()
	source, err := migrate.EmbeddedSource()
	if err != nil {
		t.Fatalf("load embedded migrations: %v", err)
	}
	var m migrate.Migration
	var found bool
	for _, cand := range source {
		if cand.Name == migrationName {
			m, found = cand, true
			break
		}
	}
	if !found {
		t.Fatalf("embedded migration %q not found", migrationName)
	}
	ddl := stripBackfill(m.SQL)
	ddl = strings.ReplaceAll(ddl, "`"+tableName+"`", "`"+prefix+tableName+"`")
	if !strings.Contains(ddl, "`"+prefix+tableName+"`") {
		t.Fatalf("could not point the %s migration at %s%s", migrationName, prefix, tableName)
	}
	// CHECK 约束的名字是整个 schema 级别唯一的,不是表级别的(和
	// internal/httpapi/auth_handlers_test.go 对 chk_users_state 的处理是
	// 同一个原因),用正则统一处理这个表定义/后续 ALTER 里出现的全部 chk_*
	// 约束名——不锚定在 "CONSTRAINT " 关键字之后,因为 DROP CHECK 语法
	// (docs/slices/16-defer-file-commit.md 的 0011 迁移)引用约束名时不带
	// 这个关键字。
	ddl = checkConstraintNamePattern.ReplaceAllString(ddl, "`"+prefix+"$1`")
	if _, err := db.ExecContext(testCtx(t), ddl); err != nil {
		t.Fatalf("apply %s migration against %s%s: %v", migrationName, prefix, tableName, err)
	}
}

var checkConstraintNamePattern = regexp.MustCompile("`(chk_[a-zA-Z0-9_]+)`")

// backfillBlockPattern 匹配 UUID 迁移里 "-- BEGIN BACKFILL ... -- END BACKFILL"
// 之间的跨表回填语句:对一张全新的空 fixture 表没有意义,而且可能引用当前
// fixture 根本没建出来的其它表,重放前必须去掉。
var backfillBlockPattern = regexp.MustCompile(`(?s)-- BEGIN BACKFILL.*?-- END BACKFILL\n?`)

func stripBackfill(sql string) string {
	return backfillBlockPattern.ReplaceAllString(sql, "")
}

// dropIDOld 手写 0033(drop_legacy_integer_ids)对单张表的效果:那份迁移把
// users/devices/zone_contents/files 四张表的 DROP COLUMN 挤在一个文件里,不能
// 整份重放(会指向其它没加前缀的真表)。不这样做的话 id_old 会留着 NOT NULL
// 且没有默认值,后续 INSERT 会报 Error 1364。
func dropIDOld(t *testing.T, db *sql.DB, prefix, table string) {
	t.Helper()
	if _, err := db.ExecContext(testCtx(t), "ALTER TABLE `"+prefix+table+"` DROP COLUMN `id_old`"); err != nil {
		t.Fatalf("drop id_old from %s%s: %v", prefix, table, err)
	}
}

// testOwnerID/testOwnerID2 是本包测试里代表"当前用户"的固定 id——原来的整数
// 版本里字面量 1/2 就是这个角色,换成 UUID 之后包级变量能让全文件的调用点
// 保持同一个可读的名字,而不是到处散落 uuid.New() 调用。
var testOwnerID = uuid.New()
var testOwnerID2 = uuid.New()

// fixture 建好这个包测试要用的全部表(devices/files/upload_tasks(+
// target_file_id)/zone_contents/zone_content_segments),返回一个已经接好
// 依赖、指向合成设备的 Service,以及可以直接操作各表的 DB 句柄+前缀。
type fixture struct {
	db     *sql.DB
	prefix string
	svc    *Service
	files  *files.Service
	uc     *uploadcache.Service
	now    time.Time

	// deviceRowID 是预先登记好的合成设备在 devices 表里的主键;
	// deviceScanner 指向它的合成 sysfs/mounts 树。
	deviceRowID   uuid.UUID
	deviceScanner *storage.Scanner
	mountPoint    string
}

var epoch = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

// TestMain 在整包跑完之后统一删表——建表只发生一次,删表也只发生一次。
func TestMain(m *testing.M) {
	code := m.Run()
	if testDBHandle != nil {
		dropSharedTables(testDBHandle)
		testDBHandle.Close()
	}
	os.Exit(code)
}

// dropSharedTables 不接 *testing.T:TestMain 里没有 T,而且这是尽力而为的
// 收尾,失败不该改变已经跑完的测试结果,只往 stderr 打一行。
func dropSharedTables(db *sql.DB) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	for _, name := range sharedTables {
		if _, err := db.ExecContext(ctx, "DROP TABLE IF EXISTS `"+name+"`"); err != nil {
			fmt.Fprintf(os.Stderr, "drop %s: %v\n", name, err)
		}
	}
}

// ensureSharedTables 第一次调用时建表,之后每次调用只清空行。清行放在 setup
// 而不是 teardown:上一个测试无论怎么失败或 panic,下一个测试拿到的都是空表。
func ensureSharedTables(t *testing.T, db *sql.DB) {
	t.Helper()
	if !sharedReady {
		// 同一个 pid 上一次跑剩下的表(比如上次跑到一半被 Ctrl-C 打断)先
		// 清掉,否则 CREATE TABLE 会撞名。
		dropPrefixed(t, db, sharedPrefix)
		createZoneWriteTables(t, db, sharedPrefix)
		// 建完之后回读一遍,sharedTables 就是"实际建出来的全部表",不依赖
		// 任何人手工维护的清单。
		sharedTables = listPrefixed(t, db, sharedPrefix)
		sharedReady = true
		return // 刚建出来就是空的,不用再清一遍
	}
	truncateSharedTables(t, db)
}

func truncateSharedTables(t *testing.T, db *sql.DB) {
	t.Helper()
	ctx := testCtx(t)
	for _, name := range sharedTables {
		if _, err := db.ExecContext(ctx, "DELETE FROM `"+name+"`"); err != nil {
			t.Fatalf("clear %s: %v", name, err)
		}
	}
}

// listPrefixed 列出当前库里所有以 prefix 开头的表。用 Go 过滤而不是 SQL 的
// LIKE:'_' 是 LIKE 的通配符,而这些前缀里全是下划线。
func listPrefixed(t *testing.T, db *sql.DB, prefix string) []string {
	t.Helper()
	rows, err := db.QueryContext(testCtx(t),
		"SELECT table_name FROM information_schema.tables WHERE table_schema = DATABASE()")
	if err != nil {
		t.Fatalf("list tables: %v", err)
	}
	var found []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			rows.Close()
			t.Fatalf("list tables: %v", err)
		}
		if strings.HasPrefix(name, prefix) {
			found = append(found, name)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatalf("list tables: %v", err)
	}
	return found
}

// dropPrefixed 删掉所有以 prefix 开头的表,只在建表之前清理上一次跑的残留时
// 用得到。
func dropPrefixed(t *testing.T, db *sql.DB, prefix string) {
	t.Helper()
	ctx := testCtx(t)
	for _, name := range listPrefixed(t, db, prefix) {
		if _, err := db.ExecContext(ctx, "DROP TABLE IF EXISTS `"+name+"`"); err != nil {
			t.Fatalf("drop %s: %v", name, err)
		}
	}
}

// createZoneWriteTables 建出本包 fixture 要用的全部表,顺序就是这些表在生产
// 环境经历过的迁移顺序。
func createZoneWriteTables(t *testing.T, db *sql.DB, prefix string) {
	t.Helper()
	applyMigration(t, db, prefix, "devices", "devices")
	applyMigration(t, db, prefix, "devices_ids_to_uuid", "devices")
	applyMigration(t, db, prefix, "files", "files")
	applyMigration(t, db, prefix, "files_drop_status", "files")
	// docs/slices/23-recycle-bin.md §5:0013 加 deleted_at/active_name(第一版
	// 软删除设计),0015 又把这两列撤掉换成回收站第二版设计(独立的
	// trashed_files 表)。两条都按前缀重放一遍,保证 fixture 表经历和正式表
	// 完全一样的 DDL 序列。
	applyMigration(t, db, prefix, "files_add_deleted_at", "files")
	applyMigration(t, db, prefix, "files_drop_soft_delete", "files")
	applyMigration(t, db, prefix, "files_add_is_public", "files")
	applyMigration(t, db, prefix, "files_ids_to_uuid", "files")
	applyMigration(t, db, prefix, "trashed_files", "trashed_files")
	applyMigration(t, db, prefix, "trashed_files_ids_to_uuid", "trashed_files")
	applyMigration(t, db, prefix, "upload_tasks", "upload_tasks")
	applyMigration(t, db, prefix, "upload_tasks_add_target_file_id", "upload_tasks")
	applyMigration(t, db, prefix, "upload_tasks_drop_target_file_id", "upload_tasks")
	applyMigration(t, db, prefix, "upload_tasks_add_overwrite", "upload_tasks")
	applyMigration(t, db, prefix, "upload_tasks_ids_to_uuid", "upload_tasks")
	applyMigration(t, db, prefix, "zone_contents", "zone_contents")
	applyMigration(t, db, prefix, "zone_content_segments", "zone_content_segments")
	applyMigration(t, db, prefix, "zone_contents_add_md5", "zone_contents")
	applyMigration(t, db, prefix, "zone_contents_ids_to_uuid", "zone_contents")
	applyMigration(t, db, prefix, "zone_content_segments_ids_to_uuid", "zone_content_segments")
	// devices/files/zone_contents 是 0033(drop_legacy_integer_ids)清理的
	// id_old 归档列所属的四张表里的三张(第四张 users 本包不涉及)。
	dropIDOld(t, db, prefix, "devices")
	dropIDOld(t, db, prefix, "files")
	dropIDOld(t, db, prefix, "zone_contents")

	// docs/slices/33-file-share-links.md §5:0035 建 file_shares 表 + 收尾
	// 迁移存量 is_public 数据/删列,同时触达 files/file_shares 两张表,
	// applyMigration 只按一个表名做替换不够用,单独处理。
	source, err := migrate.EmbeddedSource()
	if err != nil {
		t.Fatalf("load embedded migrations: %v", err)
	}
	var shareLinks migrate.Migration
	var shareLinksFound bool
	for _, cand := range source {
		if cand.Name == "files_share_links" {
			shareLinks, shareLinksFound = cand, true
			break
		}
	}
	if !shareLinksFound {
		t.Fatalf("embedded migration %q not found", "files_share_links")
	}
	shareLinksDDL := strings.ReplaceAll(shareLinks.SQL, "`files`", "`"+prefix+"files`")
	shareLinksDDL = strings.ReplaceAll(shareLinksDDL, "`file_shares`", "`"+prefix+"file_shares`")
	if _, err := db.ExecContext(testCtx(t), shareLinksDDL); err != nil {
		t.Fatalf("apply files_share_links migration against %sfile_shares: %v", prefix, err)
	}
}

// newFixture 返回一套指向本包共用表的依赖,表里保证是空的;上传缓存目录和
// 合成设备仍然是每个测试自己的临时目录。
func newFixture(t *testing.T) *fixture {
	t.Helper()
	db := testDB(t)
	ensureSharedTables(t, db)
	prefix := sharedPrefix

	nowFn := func() time.Time { return epoch }

	filesSvc := &files.Service{DB: db, FilesTable: prefix + "files", TrashTable: prefix + "trashed_files", SharesTable: prefix + "file_shares", Now: nowFn}
	ucSvc := &uploadcache.Service{Dir: t.TempDir(), MaxBytes: 1 << 30, DB: db, TasksTable: prefix + "upload_tasks", Now: nowFn}

	scanner, deviceID, devicePath, mountPoint := newRegisterableDevice(t, 4)
	deviceRowID := insertDevice(t, db, prefix, deviceID, devicePath, nowFn())

	svc := &Service{
		DB:                       db,
		UploadTasksTable:         prefix + "upload_tasks",
		ZoneContentsTable:        prefix + "zone_contents",
		ZoneContentSegmentsTable: prefix + "zone_content_segments",
		UploadCache:              ucSvc,
		Files:                    filesSvc,
		Devices:                  &devices.Service{DB: db, DevicesTable: prefix + "devices", Storage: scanner, Now: nowFn},
		Now:                      nowFn,
	}
	return &fixture{
		db: db, prefix: prefix, svc: svc, files: filesSvc, uc: ucSvc, now: epoch,
		deviceRowID: deviceRowID, deviceScanner: scanner, mountPoint: mountPoint,
	}
}

// fakeDevice/writeFakeDevice/writeMountsFile/newRegisterableDevice 和
// internal/devices/devices_test.go 的 newRegisterableSDA 是同一个思路。
type fakeDevice struct {
	name, zoned, size, model, vendor, serial, deviceWWID string
	nrZones, chunkSectors, maxOpenZones, logicalBlock    string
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

func writeMountsFile(t *testing.T, content string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "mounts")
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write mounts: %v", err)
	}
	return path
}

const testDeviceZoneSizeBytes = 524288 * 512

var deviceSeq atomic.Uint64

// diskTempDir 建一个真实磁盘上的临时目录,不用默认的 t.TempDir()——写入路径
// 用 O_DIRECT(见 internal/storage.ZoneFS.AppendFrom 的注释),而 t.TempDir()
// 默认落在系统 TMPDIR(通常是 /tmp,很多环境下挂载成 tmpfs),tmpfs 不支持
// O_DIRECT。用当前包目录("."就是 go test 运行时的工作目录)保证落在仓库
// 所在的真实文件系统上。
func diskTempDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp(".", "zvtest-mount-*")
	if err != nil {
		t.Fatalf("mkdir disk-backed temp dir: %v", err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

func newRegisterableDevice(t *testing.T, nrSeqZones int) (scanner *storage.Scanner, deviceID, devicePath, mountPoint string) {
	t.Helper()
	n := deviceSeq.Add(1)
	deviceID = fmt.Sprintf("naa.testdevice%04d", n)
	root := t.TempDir()
	writeFakeDevice(t, root, fakeDevice{
		name: "sda", zoned: "host-managed", size: "27344764928",
		model: "TEST-HMSMR", vendor: "ATA", serial: "TESTSERIAL",
		deviceWWID:   deviceID,
		nrZones:      strconv.Itoa(nrSeqZones),
		chunkSectors: "524288", maxOpenZones: "128", logicalBlock: "4096",
	})
	mountPoint = diskTempDir(t)
	seqDir := filepath.Join(mountPoint, "seq")
	if err := os.MkdirAll(seqDir, 0o755); err != nil {
		t.Fatalf("mkdir seq: %v", err)
	}
	for i := 0; i < nrSeqZones; i++ {
		if err := os.WriteFile(filepath.Join(seqDir, strconv.Itoa(i)), nil, 0o644); err != nil {
			t.Fatalf("write seq/%d: %v", i, err)
		}
	}
	mountsPath := writeMountsFile(t, "/dev/sda "+mountPoint+" zonefs rw 0 0\n")
	return &storage.Scanner{SysBlockRoot: root, ProcMountsPath: mountsPath}, deviceID, "/dev/sda", mountPoint
}

func insertDevice(t *testing.T, db *sql.DB, prefix, deviceID, devicePath string, now time.Time) uuid.UUID {
	t.Helper()
	id := uuid.New()
	_, err := db.ExecContext(testCtx(t), fmt.Sprintf(
		"INSERT INTO `%sdevices` (id, device_id, device_path, capacity_bytes, zone_size_bytes, nr_zones, max_open_zones, logical_block_size, registered_at)"+
			" VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)", prefix),
		id[:], deviceID, devicePath, uint64(27344764928), uint64(testDeviceZoneSizeBytes), uint32(4), uint32(128), uint32(4096), now)
	if err != nil {
		t.Fatalf("insert device: %v", err)
	}
	return id
}

// uploadOne 走一遍和真实 HTTP handler 等价的最小上传流程(docs/slices/
// 16-defer-file-commit.md:落缓存文件、插队列行),不再预先建 files 节点——
// 节点由 ConsumeOne 真正处理完这一行之后才会出现,调用方需要的话用
// mustGetByName 按名字取。
func uploadOne(t *testing.T, fx *fixture, name, content string) {
	t.Helper()
	sum := sha256Sum(content)
	dest := fx.uc.Path(sum, testOwnerID)
	if err := os.WriteFile(dest, []byte(content), 0o644); err != nil {
		t.Fatalf("seed cache file: %v", err)
	}
	if err := fx.uc.InsertTask(testCtx(t), uploadcache.Task{
		UserID: testOwnerID, SHA256: sum, Path: "/" + name, SizeBytes: uint64(len(content)),
	}); err != nil {
		t.Fatalf("InsertTask: %v", err)
	}
}

// mustGetByName 在 ownerID 的根目录下按名字找一个节点,供 ConsumeOne 处理完
// 之后取回真正创建出的文件行(创建前没有可预知的 id,见 uploadOne)。
func mustGetByName(t *testing.T, fx *fixture, ownerID uuid.UUID, name string) files.Node {
	t.Helper()
	_, items, _, ferr := fx.files.ListChildren(testCtx(t), ownerID, nil, files.ListChildrenParams{})
	if ferr != nil {
		t.Fatalf("ListChildren: %v", ferr)
	}
	for _, it := range items {
		if it.Name == name {
			return it
		}
	}
	t.Fatalf("no node named %q found under owner %s's root", name, ownerID)
	return files.Node{}
}

func sha256Sum(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}
