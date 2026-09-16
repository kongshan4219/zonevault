// 这套 DB/设备 fixture 工具是特意从 internal/s3api/handlers_test.go 和
// internal/s3api/objects_test.go 复制过来的(AGENTS.md §6:各包 fixture 刻意
// 不共用):只连一次 config.json 里的 MySQL,整包共用两套 zvtest_<pid>_ 前缀
// 的表(local/remote 各一套),建表只做一次,测试之间用 DELETE 清行
// (切片 48);合成 HM-SMR 设备让
// zonewrite 的后台 worker 能在真实(合成)写入流水线上落地内容。
package s3sync

import (
	"context"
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

	"database/sql"

	_ "github.com/go-sql-driver/mysql"
	"github.com/google/uuid"

	"zonevault/internal/config"
	"zonevault/internal/migrate"
	"zonevault/internal/storage"
)

var backfillBlockPattern = regexp.MustCompile(`(?s)-- BEGIN BACKFILL.*?-- END BACKFILL\n?`)

func stripBackfill(sql string) string {
	return backfillBlockPattern.ReplaceAllString(sql, "")
}

var (
	testDBOnce   sync.Once
	testDBHandle *sql.DB
	testDBSkip   string
	testDBErr    error
)

// 切片 48(docs/slices/48-test-fixture-speedup.md):整包共用表,建表只做一次,
// 测试之间用 DELETE 清行——远程 MySQL 一条 CREATE/ALTER TABLE 要 0.2–1.2s,
// 一条 DELETE 只要 1ms。
//
// 本包和其它包不一样的地方:一个测试最多同时要两套互不相干的表(newSyncTestEnv
// 的 local 侧和 remote 侧各起一整套技术栈),所以共用表按两个槽位准备,
// newStack 每次领一个当前测试还没占用的槽位。包内测试串行,槽位的占用标记
// 不需要加锁。
type stackSlot struct {
	prefix string
	// tables 存的是这个槽位带前缀的完整表名,在第一次建表之后从
	// information_schema 回读填上。不手写清单:手写的迟早会和建表流程对不上,
	// 漏登记的表不会被清空,它的行会漏进下一个测试,这种污染极难排查。
	tables []string
	ready  bool // 这个槽位的表建好了没有
	inUse  bool // 当前测试是否已经领走了这个槽位
}

// 两个槽位的前缀互相都不是对方的前缀,按前缀扫表时不会误伤。
var stackSlots = []*stackSlot{
	{prefix: fmt.Sprintf("zvtest_%d_a_", os.Getpid())},
	{prefix: fmt.Sprintf("zvtest_%d_b_", os.Getpid())},
}

// TestMain 在整包跑完之后统一删掉两个槽位的表。
func TestMain(m *testing.M) {
	code := m.Run()
	if testDBHandle != nil {
		for _, slot := range stackSlots {
			dropSlotTables(testDBHandle, slot)
		}
		testDBHandle.Close()
	}
	os.Exit(code)
}

// dropSlotTables 不接 *testing.T:TestMain 里没有 T,而且这是尽力而为的收尾,
// 失败不该改变已经跑完的测试结果,只往 stderr 打一行。
func dropSlotTables(db *sql.DB, slot *stackSlot) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	for _, name := range slot.tables {
		if _, err := db.ExecContext(ctx, "DROP TABLE IF EXISTS `"+name+"`"); err != nil {
			fmt.Fprintf(os.Stderr, "drop %s: %v\n", name, err)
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

// claimStackSlot 领一个当前测试还没占用的槽位,测试结束时归还。
func claimStackSlot(t *testing.T) *stackSlot {
	t.Helper()
	for _, slot := range stackSlots {
		if slot.inUse {
			continue
		}
		slot.inUse = true
		t.Cleanup(func() { slot.inUse = false })
		return slot
	}
	t.Fatalf("stack 槽位不够用:一个测试最多同时用 %d 套表", len(stackSlots))
	return nil
}

// ensureSlotTables 第一次用到这个槽位时建表,之后每次只清空行。清行放在
// setup 而不是 teardown:上一个测试无论怎么失败或 panic,下一个测试拿到的
// 都是空表。建表失败时 ready 保持 false,下一个测试会重试。
func ensureSlotTables(t *testing.T, db *sql.DB, slot *stackSlot) {
	t.Helper()
	if !slot.ready {
		// 同一个 pid 上一次跑剩下的表(比如上次跑到一半被 Ctrl-C 打断)先
		// 清掉,否则 CREATE TABLE 会撞名。
		dropPrefixed(t, db, slot.prefix)
		createSyncStackTables(t, db, slot.prefix)
		// 建完之后回读一遍,slot.tables 就是"实际建出来的全部表",不依赖
		// 任何人手工维护的清单。
		slot.tables = listPrefixed(t, db, slot.prefix)
		slot.ready = true
		return // 刚建出来就是空的,不用再清一遍
	}
	ctx := testCtx(t)
	for _, name := range slot.tables {
		if _, err := db.ExecContext(ctx, "DELETE FROM `"+name+"`"); err != nil {
			t.Fatalf("clear %s: %v", name, err)
		}
	}
}

// createSyncStackTables 建出一个槽位要用的全部表,顺序就是这些表在生产环境
// 经历过的迁移顺序。s3_sync_targets/s3_sync_baseline_entries/failure_messages
// 三组表只有 local 一侧用得到,但两个槽位都建——多几张空表没有影响,省掉
// newSyncTestEnv/newCRUDTestEnv 各自再补一轮 DDL。
func createSyncStackTables(t *testing.T, db *sql.DB, prefix string) {
	t.Helper()
	applyMigration(t, db, "s3_credentials", "s3_credentials", prefix)
	applyMigration(t, db, "s3_credentials_ids_to_uuid", "s3_credentials", prefix)
	applyMigration(t, db, "buckets", "buckets", prefix)
	applyMigration(t, db, "buckets_ids_to_uuid", "buckets", prefix)
	applyMigration(t, db, "buckets_add_public_read", "buckets", prefix)
	createFilesTable(t, db, prefix)
	applyMigration(t, db, "trashed_files", "trashed_files", prefix)
	applyMigration(t, db, "trashed_files_ids_to_uuid", "trashed_files", prefix)
	createZoneWriteTables(t, db, prefix)
	applyMigration(t, db, "s3_sync_targets", "s3_sync_targets", prefix)
	applyMigration(t, db, "s3_sync_targets_add_region", "s3_sync_targets", prefix)
	applyMigration(t, db, "s3_sync_targets_add_schedule", "s3_sync_targets", prefix)
	applyMigration(t, db, "s3_sync_baseline_entries", "s3_sync_baseline_entries", prefix)
	applyMigration(t, db, "failure_messages", "failure_messages", prefix)
	applyMigration(t, db, "failure_messages_ids_to_uuid", "failure_messages", prefix)
	applyMigration(t, db, "failure_messages_add_kind", "failure_messages", prefix)
}

func testDB(t *testing.T) *sql.DB {
	t.Helper()
	testDBOnce.Do(func() {
		path := os.Getenv("ZONEVAULT_TEST_CONFIG")
		if path == "" {
			path = filepath.Join("..", "..", "config.json")
		}
		if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
			testDBSkip = fmt.Sprintf("%s not found; set ZONEVAULT_TEST_CONFIG to run the s3sync tests", path)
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

var checkConstraintNamePattern = regexp.MustCompile("`(chk_[a-zA-Z0-9_]+)`")

func applyMigration(t *testing.T, db *sql.DB, name, table, prefix string) {
	t.Helper()
	source, err := migrate.EmbeddedSource()
	if err != nil {
		t.Fatalf("load embedded migrations: %v", err)
	}
	ctx := testCtx(t)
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
	ddl := strings.ReplaceAll(stripBackfill(m.SQL), "`"+table+"`", "`"+prefix+table+"`")
	if !strings.Contains(ddl, "`"+prefix+table+"`") {
		t.Fatalf("could not point the %s migration at %s%s", name, prefix, table)
	}
	ddl = checkConstraintNamePattern.ReplaceAllString(ddl, "`"+prefix+"$1`")
	if _, err := db.ExecContext(ctx, ddl); err != nil {
		t.Fatalf("apply %s migration against %s%s: %v", name, prefix, table, err)
	}
}

// createFilesTable 依次重放 files 表真实经历过的全部迁移,保证 fixture 表
// 形状和正式表完全一致(和 internal/s3api/handlers_test.go 的
// handlerCreateFilesTable 是同一份recipe)。
func createFilesTable(t *testing.T, db *sql.DB, prefix string) {
	t.Helper()
	applyMigration(t, db, "files", "files", prefix)
	applyMigration(t, db, "files_drop_status", "files", prefix)
	applyMigration(t, db, "files_add_deleted_at", "files", prefix)
	applyMigration(t, db, "files_drop_soft_delete", "files", prefix)
	applyMigration(t, db, "files_add_is_public", "files", prefix)
	applyMigration(t, db, "files_ids_to_uuid", "files", prefix)
	if _, err := db.ExecContext(testCtx(t), "ALTER TABLE `"+prefix+"files` DROP COLUMN `id_old`"); err != nil {
		t.Fatalf("drop id_old from %sfiles: %v", prefix, err)
	}
	// 0035 同时建 file_shares 表并触达 files 表本身,即使这个包不使用分享
	// 功能,files 表的 DDL 历史仍然要求这一步存在。
	source, err := migrate.EmbeddedSource()
	if err != nil {
		t.Fatalf("load embedded migrations: %v", err)
	}
	var shareLinks migrate.Migration
	for _, cand := range source {
		if cand.Name == "files_share_links" {
			shareLinks = cand
			break
		}
	}
	shareLinksDDL := strings.ReplaceAll(shareLinks.SQL, "`files`", "`"+prefix+"files`")
	shareLinksDDL = strings.ReplaceAll(shareLinksDDL, "`file_shares`", "`"+prefix+"file_shares`")
	if _, err := db.ExecContext(testCtx(t), shareLinksDDL); err != nil {
		t.Fatalf("apply files_share_links migration against %sfile_shares: %v", prefix, err)
	}
}

// createZoneWriteTables 建好 zonewrite 后台 worker 真正落地内容要用的表:
// upload_tasks/zone_contents/zone_content_segments/devices,和
// internal/s3api/objects_test.go 的 newObjectTestEnvWithMaxBytes 是同一套
// 迁移序列。
func createZoneWriteTables(t *testing.T, db *sql.DB, prefix string) {
	t.Helper()
	applyMigration(t, db, "upload_tasks", "upload_tasks", prefix)
	applyMigration(t, db, "upload_tasks_add_target_file_id", "upload_tasks", prefix)
	applyMigration(t, db, "upload_tasks_drop_target_file_id", "upload_tasks", prefix)
	applyMigration(t, db, "upload_tasks_add_overwrite", "upload_tasks", prefix)
	applyMigration(t, db, "upload_tasks_ids_to_uuid", "upload_tasks", prefix)
	applyMigration(t, db, "zone_contents", "zone_contents", prefix)
	applyMigration(t, db, "zone_content_segments", "zone_content_segments", prefix)
	applyMigration(t, db, "zone_contents_add_md5", "zone_contents", prefix)
	applyMigration(t, db, "zone_contents_ids_to_uuid", "zone_contents", prefix)
	if _, err := db.ExecContext(testCtx(t), "ALTER TABLE `"+prefix+"zone_contents` DROP COLUMN `id_old`"); err != nil {
		t.Fatalf("drop id_old from %szone_contents: %v", prefix, err)
	}
	applyMigration(t, db, "zone_content_segments_ids_to_uuid", "zone_content_segments", prefix)
	applyMigration(t, db, "devices", "devices", prefix)
	applyMigration(t, db, "devices_ids_to_uuid", "devices", prefix)
	if _, err := db.ExecContext(testCtx(t), "ALTER TABLE `"+prefix+"devices` DROP COLUMN `id_old`"); err != nil {
		t.Fatalf("drop id_old from %sdevices: %v", prefix, err)
	}
}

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

var deviceSeq atomic.Uint64

// diskTempDir 建一个真实磁盘上的临时目录,不用默认的 t.TempDir()——写入路径
// 用 O_DIRECT,而 t.TempDir() 默认落在系统 TMPDIR(通常是 tmpfs,不支持
// O_DIRECT)。
func diskTempDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp(".", "zvtest-mount-*")
	if err != nil {
		t.Fatalf("mkdir disk-backed temp dir: %v", err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

const testDeviceZoneSizeBytes = 524288 * 512

func newRegisterableDevice(t *testing.T, nrSeqZones int) (scanner *storage.Scanner, deviceID, devicePath, mountPoint string) {
	t.Helper()
	n := deviceSeq.Add(1)
	deviceID = fmt.Sprintf("naa.synctestdevice%04d", n)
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

var testEpoch = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
