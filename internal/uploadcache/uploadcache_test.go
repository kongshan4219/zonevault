// 这套 DB fixture 工具是特意从 internal/devices/devices_test.go 复制过来的
// (AGENTS.md §6:各包 fixture 刻意不共用):只连一次 config.json 里的 MySQL,
// 每个 fixture 用自己专属的 zvtest_<pid>_<n>_ 表名前缀隔离,用前用后都删掉。
package uploadcache

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	_ "github.com/go-sql-driver/mysql"

	"zonevault/internal/config"
	"zonevault/internal/migrate"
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

func createUploadTasksTable(t *testing.T, db *sql.DB, prefix string) {
	t.Helper()
	source, err := migrate.EmbeddedSource()
	if err != nil {
		t.Fatalf("load embedded migrations: %v", err)
	}
	ctx := testCtx(t)
	var m migrate.Migration
	var found bool
	for _, cand := range source {
		if cand.Name == "upload_tasks" {
			m, found = cand, true
			break
		}
	}
	if !found {
		t.Fatalf("embedded migration %q not found", "upload_tasks")
	}
	ddl := strings.ReplaceAll(m.SQL, "`upload_tasks`", "`"+prefix+"upload_tasks`")
	if !strings.Contains(ddl, "`"+prefix+"upload_tasks`") {
		t.Fatalf("could not point the upload_tasks migration at %supload_tasks", prefix)
	}
	if _, err := db.ExecContext(ctx, ddl); err != nil {
		t.Fatalf("apply upload_tasks migration against %supload_tasks: %v", prefix, err)
	}

	// docs/slices/10-zone-write.md §3.4:target_file_id 是紧接着的一条独立
	// ALTER 迁移,同样按前缀改写表名后原样跑一遍,这样这个包的 fixture 表
	// 形状和真实 upload_tasks 表(0006 + 0010)完全一致。
	var alter migrate.Migration
	var alterFound bool
	for _, cand := range source {
		if cand.Name == "upload_tasks_add_target_file_id" {
			alter, alterFound = cand, true
			break
		}
	}
	if !alterFound {
		t.Fatalf("embedded migration %q not found", "upload_tasks_add_target_file_id")
	}
	alterDDL := strings.ReplaceAll(alter.SQL, "`upload_tasks`", "`"+prefix+"upload_tasks`")
	if !strings.Contains(alterDDL, "`"+prefix+"upload_tasks`") {
		t.Fatalf("could not point the target_file_id migration at %supload_tasks", prefix)
	}
	if _, err := db.ExecContext(ctx, alterDDL); err != nil {
		t.Fatalf("apply target_file_id migration against %supload_tasks: %v", prefix, err)
	}
}

// newFixture 建好一张专属的 upload_tasks 表和一个专属的临时缓存目录,返回
// 一个可直接使用的 Service。
func newFixture(t *testing.T, maxBytes uint64) *Service {
	t.Helper()
	db := testDB(t)
	prefix := fmt.Sprintf("zvtest_%d_%d_", os.Getpid(), prefixSeq.Add(1))
	dropPrefixed(t, db, prefix)
	createUploadTasksTable(t, db, prefix)
	t.Cleanup(func() { dropPrefixed(t, db, prefix) })

	return &Service{
		Dir:        t.TempDir(),
		MaxBytes:   maxBytes,
		DB:         db,
		TasksTable: prefix + "upload_tasks",
		Now:        func() time.Time { return epoch },
	}
}

var epoch = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

func TestPathIsolatesByUser(t *testing.T) {
	s := &Service{Dir: "/cache"}
	p1 := s.Path("abc", 1)
	p2 := s.Path("abc", 2)
	if p1 == p2 {
		t.Fatalf("Path(sha, 1) == Path(sha, 2) = %q, want different paths per user", p1)
	}
	if filepath.Dir(p1) != "/cache" {
		t.Errorf("Path = %q, want under /cache", p1)
	}
}

func TestStageCommitDownloadRoundTrip(t *testing.T) {
	s := newFixture(t, 1<<20)
	content := "hello zone"
	tmp, sha, size, err := s.StageFile(strings.NewReader(content), uint64(len(content)))
	if err != nil {
		t.Fatalf("StageFile: %v", err)
	}
	if size != uint64(len(content)) {
		t.Fatalf("size = %d, want %d", size, len(content))
	}

	alreadyExisted, err := s.CommitStaged(tmp, sha, 42)
	if err != nil {
		t.Fatalf("CommitStaged: %v", err)
	}
	if alreadyExisted {
		t.Fatal("alreadyExisted = true on first commit, want false")
	}
	if !s.Exists(sha, 42) {
		t.Fatal("Exists = false after commit, want true")
	}
	got, ok := s.StagedSize(sha, 42)
	if !ok || got != size {
		t.Fatalf("StagedSize = (%d, %v), want (%d, true)", got, ok, size)
	}

	data, err := os.ReadFile(s.Path(sha, 42))
	if err != nil {
		t.Fatalf("read staged file: %v", err)
	}
	if string(data) != content {
		t.Errorf("staged content = %q, want %q", data, content)
	}
}

func TestStageFileRejectsOversizedContent(t *testing.T) {
	s := newFixture(t, 1<<20)
	_, _, _, err := s.StageFile(strings.NewReader("this is too long"), 4)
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
	tmp1, sha, _, err := s.StageFile(strings.NewReader("same bytes"), 10)
	if err != nil {
		t.Fatalf("StageFile 1: %v", err)
	}
	if _, err := s.CommitStaged(tmp1, sha, 7); err != nil {
		t.Fatalf("CommitStaged 1: %v", err)
	}

	tmp2, sha2, _, err := s.StageFile(strings.NewReader("same bytes"), 10)
	if err != nil {
		t.Fatalf("StageFile 2: %v", err)
	}
	if sha2 != sha {
		t.Fatalf("sha2 = %q, want %q (identical content)", sha2, sha)
	}
	alreadyExisted, err := s.CommitStaged(tmp2, sha2, 7)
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
	tmp, _, _, err := s.StageFile(strings.NewReader("discard me"), 20)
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
	tmp, sha, size, err := s.StageFile(strings.NewReader("persisted across restart"), 64)
	if err != nil {
		t.Fatalf("StageFile: %v", err)
	}
	if _, err := s.CommitStaged(tmp, sha, 9); err != nil {
		t.Fatalf("CommitStaged: %v", err)
	}
	ctx := testCtx(t)
	if err := s.InsertTask(ctx, Task{UserID: 9, SHA256: sha, Path: "/docs/a.txt", SizeBytes: size}); err != nil {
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
	if err := s.InsertTask(ctx, Task{UserID: 1, SHA256: strings.Repeat("a", 64), Path: "/x", SizeBytes: 10}); err != nil {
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
	orphan := s.Path(strings.Repeat("b", 64), 3)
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
	if err := s.InsertTask(ctx, Task{UserID: 1, SHA256: strings.Repeat("a", 64), Path: "/a.txt", SizeBytes: 100, TargetFileID: 1}); err != nil {
		t.Fatalf("InsertTask a: %v", err)
	}
	if err := s.InsertTask(ctx, Task{UserID: 1, SHA256: strings.Repeat("b", 64), Path: "/b.txt", SizeBytes: 250, TargetFileID: 2}); err != nil {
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
