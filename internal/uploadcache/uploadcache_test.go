// 这套 DB fixture 工具是特意从 internal/devices/devices_test.go 复制过来的
// (AGENTS.md §6:各包 fixture 刻意不共用):只连一次 config.json 里的 MySQL,
// 整包共用一套 zvtest_<pid>_ 前缀的表,建表只做一次,测试之间用 DELETE 清行
// (切片 48)。
package uploadcache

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
	"testing"
	"time"

	_ "github.com/go-sql-driver/mysql"
	"github.com/google/uuid"

	"zonevault/internal/config"
	"zonevault/internal/migrate"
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
			testDBSkip = fmt.Sprintf("%s not found; set ZONEVAULT_TEST_CONFIG to run the uploadcache tests", path)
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

// backfillPattern 匹配 UUID 迁移文件里 "-- BEGIN BACKFILL" 到
// "-- END BACKFILL" 之间的整段(含两行标记本身)。这些语句只在生产环境真实
// 数据上做跨表值映射,对一张刚建出来、永远是空的 fixture 表毫无意义,而且
// 可能引用这个 fixture 根本没建的其它表——回放前一律剥掉。
var backfillPattern = regexp.MustCompile(`(?s)-- BEGIN BACKFILL.*?-- END BACKFILL\n`)

// applyNamedMigration 按迁移的 Name(不含数字前缀)找到嵌入的 .sql、剥掉
// BACKFILL 段、按前缀改写表名后执行——供 createUploadTasksTable 依次重放
// upload_tasks 真实经历过的每一次迁移,保证这个包的 fixture 表形状和正式表
// 完全一致。
func applyNamedMigration(t *testing.T, db *sql.DB, prefix, migrationName, tableName string) {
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
	sqlText := backfillPattern.ReplaceAllString(m.SQL, "")
	ddl := strings.ReplaceAll(sqlText, "`"+tableName+"`", "`"+prefix+tableName+"`")
	if !strings.Contains(ddl, "`"+prefix+tableName+"`") {
		t.Fatalf("could not point the %s migration at %s%s", migrationName, prefix, tableName)
	}
	if _, err := db.ExecContext(testCtx(t), ddl); err != nil {
		t.Fatalf("apply %s migration against %s%s: %v", migrationName, prefix, tableName, err)
	}
}

// createUploadTasksTable 依次重放 upload_tasks 真实经历过的五次迁移
// (0006 建表 → 0010 加 target_file_id → 0012 删 target_file_id → 0019 加
// overwrite → 0028 id/user_id 换成 UUID,docs/slices/16-defer-file-commit.md
// §5.2、docs/slices/26-s3-object-read-write.md §5.1),保证这个包的 fixture
// 表形状和正式表一致。
func createUploadTasksTable(t *testing.T, db *sql.DB, prefix string) {
	t.Helper()
	applyNamedMigration(t, db, prefix, "upload_tasks", "upload_tasks")
	applyNamedMigration(t, db, prefix, "upload_tasks_add_target_file_id", "upload_tasks")
	applyNamedMigration(t, db, prefix, "upload_tasks_drop_target_file_id", "upload_tasks")
	applyNamedMigration(t, db, prefix, "upload_tasks_add_overwrite", "upload_tasks")
	applyNamedMigration(t, db, prefix, "upload_tasks_ids_to_uuid", "upload_tasks")
}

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
		createUploadTasksTable(t, db, sharedPrefix)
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

// newFixture 返回一个指向本包共用表的 Service,表里保证是空的;缓存目录仍然
// 是每个测试自己的临时目录。
func newFixture(t *testing.T, maxBytes uint64) *Service {
	t.Helper()
	db := testDB(t)
	ensureSharedTables(t, db)

	return &Service{
		Dir:        t.TempDir(),
		MaxBytes:   maxBytes,
		DB:         db,
		TasksTable: sharedPrefix + "upload_tasks",
		Now:        func() time.Time { return epoch },
	}
}

var epoch = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

func TestPathIsolatesByUser(t *testing.T) {
	s := &Service{Dir: "/cache"}
	user1, user2 := uuid.New(), uuid.New()
	p1 := s.Path("abc", user1)
	p2 := s.Path("abc", user2)
	if p1 == p2 {
		t.Fatalf("Path(sha, user1) == Path(sha, user2) = %q, want different paths per user", p1)
	}
	if filepath.Dir(p1) != "/cache" {
		t.Errorf("Path = %q, want under /cache", p1)
	}
}

func TestStageCommitDownloadRoundTrip(t *testing.T) {
	s := newFixture(t, 1<<20)
	owner := uuid.New()
	content := "hello zone"
	tmp, sha, _, size, err := s.StageFile(strings.NewReader(content), uint64(len(content)))
	if err != nil {
		t.Fatalf("StageFile: %v", err)
	}
	if size != uint64(len(content)) {
		t.Fatalf("size = %d, want %d", size, len(content))
	}

	alreadyExisted, err := s.CommitStaged(tmp, sha, owner)
	if err != nil {
		t.Fatalf("CommitStaged: %v", err)
	}
	if alreadyExisted {
		t.Fatal("alreadyExisted = true on first commit, want false")
	}
	if !s.Exists(sha, owner) {
		t.Fatal("Exists = false after commit, want true")
	}
	got, ok := s.StagedSize(sha, owner)
	if !ok || got != size {
		t.Fatalf("StagedSize = (%d, %v), want (%d, true)", got, ok, size)
	}

	data, err := os.ReadFile(s.Path(sha, owner))
	if err != nil {
		t.Fatalf("read staged file: %v", err)
	}
	if string(data) != content {
		t.Errorf("staged content = %q, want %q", data, content)
	}
}

func TestStageFileRejectsOversizedContent(t *testing.T) {
	s := newFixture(t, 1<<20)
	_, _, _, _, err := s.StageFile(strings.NewReader("this is too long"), 4)
	if !errors.Is(err, ErrSizeExceeded) {
		t.Fatalf("err = %v, want ErrSizeExceeded", err)
	}
	entries, _ := os.ReadDir(s.Dir)
	if len(entries) != 0 {
		t.Errorf("cache dir has %d leftover entries after size-exceeded abort, want 0", len(entries))
	}
}

func TestCommitStagedDedupesSameUserSameContent(t *testing.T) {
	s := newFixture(t, 1<<20)
	owner := uuid.New()
	tmp1, sha, _, _, err := s.StageFile(strings.NewReader("same bytes"), 10)
	if err != nil {
		t.Fatalf("StageFile 1: %v", err)
	}
	if _, err := s.CommitStaged(tmp1, sha, owner); err != nil {
		t.Fatalf("CommitStaged 1: %v", err)
	}

	tmp2, sha2, _, _, err := s.StageFile(strings.NewReader("same bytes"), 10)
	if err != nil {
		t.Fatalf("StageFile 2: %v", err)
	}
	if sha2 != sha {
		t.Fatalf("sha2 = %q, want %q (identical content)", sha2, sha)
	}
	alreadyExisted, err := s.CommitStaged(tmp2, sha2, owner)
	if err != nil {
		t.Fatalf("CommitStaged 2: %v", err)
	}
	if !alreadyExisted {
		t.Fatal("alreadyExisted = false on duplicate content for the same user, want true")
	}
	if _, err := os.Stat(tmp2); !os.IsNotExist(err) {
		t.Errorf("temp file %q still exists after dedup discard", tmp2)
	}

	entries, _ := os.ReadDir(s.Dir)
	if len(entries) != 1 {
		t.Errorf("cache dir has %d entries, want exactly 1 physical file for the deduped content", len(entries))
	}
}

func TestDiscardStagedRemovesTempFile(t *testing.T) {
	s := newFixture(t, 1<<20)
	tmp, _, _, _, err := s.StageFile(strings.NewReader("discard me"), 20)
	if err != nil {
		t.Fatalf("StageFile: %v", err)
	}
	s.DiscardStaged(tmp)
	if _, err := os.Stat(tmp); !os.IsNotExist(err) {
		t.Errorf("temp file %q still exists after DiscardStaged", tmp)
	}
}

func TestReserveRejectsWhenOverCapacity(t *testing.T) {
	s := newFixture(t, 100)
	release1, ok := s.Reserve(80)
	if !ok {
		t.Fatal("Reserve(80) with 100 budget = false, want true")
	}
	if _, ok := s.Reserve(30); ok {
		t.Fatal("Reserve(30) after 80 already reserved out of 100 = true, want false (CACHE_BUSY)")
	}
	// actualSize=0:上传被放弃/校验失败,没有真的落盘任何字节,应该把预占的
	// 80 完全释放,而不是转成永久占用。
	release1(0)
	if _, ok := s.Reserve(30); !ok {
		t.Fatal("Reserve(30) after releasing the abandoned reservation = false, want true")
	}
}

func TestReserveReleaseAdjustsToActualSize(t *testing.T) {
	s := newFixture(t, 100)
	release, ok := s.Reserve(50)
	if !ok {
		t.Fatal("Reserve(50) = false, want true")
	}
	// 内容重复丢弃临时文件:真实占用是 0,不是预占的 50。
	release(0)
	release2, ok := s.Reserve(90)
	if !ok {
		t.Fatal("Reserve(90) after releasing down to 0 actual usage = false, want true")
	}
	release2(90)
}

func TestReserveReleaseIsIdempotent(t *testing.T) {
	s := newFixture(t, 100)
	release, ok := s.Reserve(50)
	if !ok {
		t.Fatal("Reserve(50) = false, want true")
	}
	release(0) // 放弃这次预占
	release(0) // 第二次调用不应该再次核销,否则 usedBytes 会被错误地减到负数附近
	if _, ok := s.Reserve(100); !ok {
		t.Fatal("Reserve(100) after idempotent release = false, want true (usedBytes should be back to 0)")
	}
}

func TestInsertTaskAndReconcileMatchesRestoresUsedBytes(t *testing.T) {
	s := newFixture(t, 1<<20)
	owner := uuid.New()
	tmp, sha, _, size, err := s.StageFile(strings.NewReader("persisted across restart"), 64)
	if err != nil {
		t.Fatalf("StageFile: %v", err)
	}
	if _, err := s.CommitStaged(tmp, sha, owner); err != nil {
		t.Fatalf("CommitStaged: %v", err)
	}
	ctx := testCtx(t)
	if err := s.InsertTask(ctx, Task{UserID: owner, SHA256: sha, Path: "/docs/a.txt", SizeBytes: size}); err != nil {
		t.Fatalf("InsertTask: %v", err)
	}

	// 模拟进程重启:重建一个全新的 Service(usedBytes 从 0 起),Reconcile 应该
	// 按表和目录重新算出正确的 usedBytes,而不是保留旧值。
	fresh := &Service{Dir: s.Dir, MaxBytes: s.MaxBytes, DB: s.DB, TasksTable: s.TasksTable, Now: s.Now}
	if err := fresh.Reconcile(ctx); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if _, ok := fresh.Reserve(s.MaxBytes - size + 1); ok {
		t.Fatal("Reserve beyond remaining budget succeeded after Reconcile, want it to respect the restored usedBytes")
	}
}

func TestReconcileDropsOrphanedTaskRow(t *testing.T) {
	s := newFixture(t, 1<<20)
	ctx := testCtx(t)
	// 只插行,不落物理文件:模拟"表有行但文件已经不存在"。
	if err := s.InsertTask(ctx, Task{UserID: uuid.New(), SHA256: strings.Repeat("a", 64), Path: "/x", SizeBytes: 10}); err != nil {
		t.Fatalf("InsertTask: %v", err)
	}
	if err := s.Reconcile(ctx); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	var count int
	if err := s.DB.QueryRowContext(ctx, fmt.Sprintf("SELECT COUNT(*) FROM `%s`", s.TasksTable)).Scan(&count); err != nil {
		t.Fatalf("count rows: %v", err)
	}
	if count != 0 {
		t.Errorf("upload_tasks has %d rows after reconcile, want 0 (orphaned row should be dropped)", count)
	}
}

func TestReconcileRemovesOrphanedCacheFile(t *testing.T) {
	s := newFixture(t, 1<<20)
	// 只落物理文件,不插行:模拟"文件存在但表里没有对应行"。
	orphan := s.Path(strings.Repeat("b", 64), uuid.New())
	if err := os.WriteFile(orphan, []byte("orphan"), 0o600); err != nil {
		t.Fatalf("write orphan file: %v", err)
	}
	if err := s.Reconcile(testCtx(t)); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if _, err := os.Stat(orphan); !os.IsNotExist(err) {
		t.Errorf("orphaned cache file %q still exists after Reconcile", orphan)
	}
}

func TestReconcileKeepsInstanceLockFile(t *testing.T) {
	s := newFixture(t, 1<<20)
	lock, err := AcquireInstanceLock(s.Dir)
	if err != nil {
		t.Fatalf("AcquireInstanceLock: %v", err)
	}
	defer lock.Release()
	orphan := s.Path(strings.Repeat("c", 64), uuid.New())
	if err := os.WriteFile(orphan, []byte("orphan"), 0o600); err != nil {
		t.Fatalf("write orphan file: %v", err)
	}

	if err := s.Reconcile(testCtx(t)); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if _, err := os.Stat(filepath.Join(s.Dir, LockFileName)); err != nil {
		t.Errorf("Reconcile removed the instance lock file: %v", err)
	}
	if _, err := os.Stat(orphan); !os.IsNotExist(err) {
		t.Errorf("orphaned cache file %q still exists after Reconcile", orphan)
	}
	// 锁文件如果被删过,再加锁会落到新 inode 上并成功;这里必须仍然被拒绝。
	if again, err := AcquireInstanceLock(s.Dir); !errors.Is(err, ErrInstanceLocked) {
		again.Release()
		t.Errorf("AcquireInstanceLock after Reconcile = %v, want ErrInstanceLocked", err)
	}
}

func TestQueueStatsOnEmptyQueue(t *testing.T) {
	s := newFixture(t, 1<<20)
	count, bytes, err := s.QueueStats(testCtx(t))
	if err != nil {
		t.Fatalf("QueueStats: %v", err)
	}
	if count != 0 || bytes != 0 {
		t.Fatalf("QueueStats = (%d, %d), want (0, 0) on an empty queue", count, bytes)
	}
}

func TestQueueStatsSumsPendingTasks(t *testing.T) {
	s := newFixture(t, 1<<20)
	ctx := testCtx(t)
	if err := s.InsertTask(ctx, Task{UserID: uuid.New(), SHA256: strings.Repeat("a", 64), Path: "/a.txt", SizeBytes: 100}); err != nil {
		t.Fatalf("InsertTask a: %v", err)
	}
	if err := s.InsertTask(ctx, Task{UserID: uuid.New(), SHA256: strings.Repeat("b", 64), Path: "/b.txt", SizeBytes: 250}); err != nil {
		t.Fatalf("InsertTask b: %v", err)
	}

	count, bytes, err := s.QueueStats(ctx)
	if err != nil {
		t.Fatalf("QueueStats: %v", err)
	}
	if count != 2 || bytes != 350 {
		t.Fatalf("QueueStats = (%d, %d), want (2, 350)", count, bytes)
	}
}

// TestPathQueuedDetectsInFlightDuplicate 覆盖 docs/slices/
// 16-defer-file-commit.md §3.2 新增的前置查重:同一个用户已经有一行
// upload_tasks 排队指向某个虚拟路径时,PathQueued 应该报告命中,按用户隔离
// (不同用户的相同路径互不影响)。
func TestPathQueuedDetectsInFlightDuplicate(t *testing.T) {
	s := newFixture(t, 1<<20)
	ctx := testCtx(t)
	owner1, owner2 := uuid.New(), uuid.New()
	if err := s.InsertTask(ctx, Task{UserID: owner1, SHA256: strings.Repeat("a", 64), Path: "/文档/9月.pdf", SizeBytes: 100}); err != nil {
		t.Fatalf("InsertTask: %v", err)
	}

	queued, err := s.PathQueued(ctx, owner1, "/文档/9月.pdf")
	if err != nil {
		t.Fatalf("PathQueued: %v", err)
	}
	if !queued {
		t.Errorf("queued = false, want true (a task already targets this path)")
	}

	if queued, err := s.PathQueued(ctx, owner1, "/文档/其它文件.pdf"); err != nil || queued {
		t.Errorf("PathQueued(different path) = (%v, %v), want (false, nil)", queued, err)
	}
	if queued, err := s.PathQueued(ctx, owner2, "/文档/9月.pdf"); err != nil || queued {
		t.Errorf("PathQueued(different user, same path) = (%v, %v), want (false, nil)", queued, err)
	}
}

func TestValidSHA256(t *testing.T) {
	if !ValidSHA256(strings.Repeat("a", 64)) {
		t.Error("64 lowercase hex chars should be valid")
	}
	cases := []string{"", strings.Repeat("A", 64), strings.Repeat("a", 63), strings.Repeat("g", 64)}
	for _, c := range cases {
		if ValidSHA256(c) {
			t.Errorf("ValidSHA256(%q) = true, want false", c)
		}
	}
}
