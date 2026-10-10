package zonewrite

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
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
	"zonevault/internal/devices"
	"zonevault/internal/files"
	"zonevault/internal/storage"
	"zonevault/internal/testdb"
	"zonevault/internal/uploadcache"
)

var (
	testDBOnce   sync.Once
	testDBHandle *database.DB

	testDBErr error
)

var (
	// sharedPrefix 标识本包 fixture；每次运行已有独立数据库文件。
	sharedPrefix = fmt.Sprintf("zvtest_%d_", os.Getpid())
	sharedTables []string
	// sharedReady 只在串行的测试之间读写,不需要加锁;建表失败时保持 false,
	// 下一个测试会重试,不会拿到建了一半的表。
	sharedReady bool
)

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

// testOwnerID/testOwnerID2 是本包测试里代表"当前用户"的固定 id——原来的整数
// 版本里字面量 1/2 就是这个角色,换成 UUID 之后包级变量能让全文件的调用点
// 保持同一个可读的名字,而不是到处散落 uuid.New() 调用。
var testOwnerID = uuid.New()
var testOwnerID2 = uuid.New()

// fixture 建好这个包测试要用的全部表(devices/files/upload_tasks(+
// target_file_id)/zone_contents/zone_content_segments),返回一个已经接好
// 依赖、指向合成设备的 Service,以及可以直接操作各表的 DB 句柄+前缀。
type fixture struct {
	db     *database.DB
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

// TestMain 在整包跑完之后关闭并删除本包的独立 SQLite fixture。
func TestMain(m *testing.M) {
	code := m.Run()
	if cleanupDB != nil {
		cleanupDB()
	}
	os.Exit(code)
}

// ensureSharedTables 第一次调用时建表,之后每次调用只清空行。清行放在 setup
// 而不是 teardown:上一个测试无论怎么失败或 panic,下一个测试拿到的都是空表。
func ensureSharedTables(t *testing.T, db *database.DB) {
	t.Helper()
	if !sharedReady {
		// 清掉本次建表失败可能留下的部分结构，再完整建立 fixture。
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

func truncateSharedTables(t *testing.T, db *database.DB) {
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

// createZoneWriteTables 建出本包 fixture 要用的全部表,顺序就是这些表在生产
// 环境经历过的迁移顺序。
func createZoneWriteTables(t *testing.T, db *database.DB, prefix string) {
	t.Helper()
	testdb.Create(t, db, prefix, "devices", "upload_tasks", "zone_contents", "zone_content_segments", "files", "trashed_files", "file_shares")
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

var cleanupDB func()
