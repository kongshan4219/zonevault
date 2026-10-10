package s3sync

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"zonevault/internal/database"
	"zonevault/internal/storage"
	"zonevault/internal/testdb"
)

var (
	testDBOnce   sync.Once
	testDBHandle *database.DB

	testDBErr error
)

type stackSlot struct {
	prefix string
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
	if cleanupDB != nil {
		cleanupDB()
	}
	os.Exit(code)
}

// dropSlotTables 不接 *testing.T:TestMain 里没有 T,而且这是尽力而为的收尾,
// 失败不该改变已经跑完的测试结果,只往 stderr 打一行。

// listPrefixed 列出当前库里所有以 prefix 开头的表。用 Go 过滤而不是 SQL 的
// LIKE:'_' 是 LIKE 的通配符,而这些前缀里全是下划线。
func listPrefixed(t *testing.T, db *database.DB, prefix string) []string {
	t.Helper()
	rows, err := db.QueryContext(testCtx(t),
		"SELECT name FROM sqlite_schema WHERE type = 'table'")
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

// dropPrefixed 清理本次 fixture 的指定前缀，供建表失败后的重新初始化使用。
func dropPrefixed(t *testing.T, db *database.DB, prefix string) {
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
func ensureSlotTables(t *testing.T, db *database.DB, slot *stackSlot) {
	t.Helper()
	if !slot.ready {
		// 清掉本次建表失败可能留下的部分结构，再完整建立 fixture。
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
func createSyncStackTables(t *testing.T, db *database.DB, prefix string) {
	t.Helper()
	testdb.CreateAll(t, db, prefix)
}

func testDB(t *testing.T) *database.DB {
	t.Helper()
	testDBOnce.Do(func() { testDBHandle, cleanupDB, testDBErr = testdb.Open() })
	if testDBErr != nil {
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

func createFilesTable(t *testing.T, db *database.DB, prefix string) {
	t.Helper()
	testdb.Create(t, db, prefix, "files")
}

// createZoneWriteTables 建好 zonewrite 后台 worker 真正落地内容要用的表:
// upload_tasks/zone_contents/zone_content_segments/devices,和
// internal/s3api/objects_test.go 的 newObjectTestEnvWithMaxBytes 是同一套
// 迁移序列。
func createZoneWriteTables(t *testing.T, db *database.DB, prefix string) {
	t.Helper()
	testdb.Create(t, db, prefix, "devices", "upload_tasks", "zone_contents", "zone_content_segments")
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

func insertDevice(t *testing.T, db *database.DB, prefix, deviceID, devicePath string, now time.Time) uuid.UUID {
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

var cleanupDB func()
