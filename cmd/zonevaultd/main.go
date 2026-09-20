// zonevaultd 命令是 ZoneVault 的服务端。
//
// 启动流程是:读取 config.json、连接 MySQL、把 schema 更新到最新(或用 -check
// 只校验),然后在 listen_addr 上提供 HTTP API 和内嵌的 React UI。
// `set-admin-password` 是一个独立的一次性子命令(见 set_admin_password.go),
// 不会启动服务。
package main

import (
	"context"
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "github.com/go-sql-driver/mysql"

	"zonevault/internal/auth"
	"zonevault/internal/config"
	"zonevault/internal/devices"
	"zonevault/internal/files"
	"zonevault/internal/httpapi"
	"zonevault/internal/messages"
	"zonevault/internal/migrate"
	"zonevault/internal/s3"
	"zonevault/internal/s3api"
	"zonevault/internal/s3sync"
	"zonevault/internal/uploadcache"
	"zonevault/internal/webui"
	"zonevault/internal/zonewrite"
)

const (
	connectTimeout = 30 * time.Second
	schemaTimeout  = 5 * time.Minute
)

func main() {
	if err := run(os.Args[1:], os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "zonevaultd: "+err.Error())
		os.Exit(1)
	}
}

func run(args []string, stdin io.Reader, out io.Writer) error {
	if len(args) > 0 && args[0] == "set-admin-password" {
		return runSetAdminPassword(args[1:], stdin, out)
	}

	fs := flag.NewFlagSet("zonevaultd", flag.ContinueOnError)
	configPath := fs.String("config", "config.json", "path to config.json")
	checkOnly := fs.Bool("check", false, "verify the schema and exit non-zero if it is not up to date, without changing anything")
	if err := fs.Parse(args); err != nil {
		return err
	}

	cfg, err := config.Load(*configPath)
	if err != nil {
		return err
	}
	// docs/slices/47-single-instance-lock.md:同一个缓存目录同时只允许一个实例。
	// 必须在连数据库、跑迁移和启动对账之前拿到——后启动的实例一旦跑到对账,就会
	// 清空另一个实例进行中的分段上传、截断它正在写的 zone。-check 只读,不参与
	// 互斥。进程退出时内核释放这把锁。
	if !*checkOnly {
		lock, err := uploadcache.AcquireInstanceLock(cfg.UploadCache.Dir)
		if err != nil {
			return err
		}
		defer lock.Release()
	}
	source, err := migrate.EmbeddedSource()
	if err != nil {
		return err
	}

	// multiStatements 开着是因为一个迁移文件里可能不止一条语句。这个连接池
	// 只在 schema 这一步用,serve() 打开自己的连接池之前会先把它关掉。
	schemaDB, err := sql.Open("mysql", cfg.MySQL.DSN(true))
	if err != nil {
		return fmt.Errorf("open mysql: %w", err)
	}
	schemaDB.SetMaxOpenConns(4)

	pingCtx, cancelPing := context.WithTimeout(context.Background(), connectTimeout)
	defer cancelPing()
	if err := schemaDB.PingContext(pingCtx); err != nil {
		schemaDB.Close()
		return fmt.Errorf("connect to mysql %s:%d/%s: %w", cfg.MySQL.Host, cfg.MySQL.Port, cfg.MySQL.Database, err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), schemaTimeout)
	runner := &migrate.Runner{DB: schemaDB, Source: source}

	if *checkOnly {
		defer cancel()
		defer schemaDB.Close()
		status, err := runner.Check(ctx)
		if err != nil {
			return err
		}
		fmt.Fprintln(out, checkSummary(status))
		if !status.Initialized || len(status.Pending) > 0 {
			return errors.New("schema is not up to date")
		}
		return nil
	}

	status, err := runner.Run(ctx)
	cancel()
	schemaDB.Close()
	if err != nil {
		return err
	}
	fmt.Fprintln(out, runSummary(status))

	return serve(cfg, out)
}

// serve 打开应用侧的数据库连接池并阻塞,持续处理 HTTP 请求,直到监听失败为止。
func serve(cfg *config.Config, out io.Writer) error {
	// multiStatements 这里保持关闭:不像上面的迁移连接池,应用查询永远只有
	// 一条语句。
	db, err := sql.Open("mysql", cfg.MySQL.DSN(false))
	if err != nil {
		return fmt.Errorf("open mysql: %w", err)
	}
	defer db.Close()

	pingCtx, cancel := context.WithTimeout(context.Background(), connectTimeout)
	defer cancel()
	if err := db.PingContext(pingCtx); err != nil {
		return fmt.Errorf("connect to mysql %s:%d/%s: %w", cfg.MySQL.Host, cfg.MySQL.Port, cfg.MySQL.Database, err)
	}

	ui, err := webui.Handler()
	if err != nil {
		return fmt.Errorf("load embedded web UI: %w", err)
	}

	uploadCache := &uploadcache.Service{Dir: cfg.UploadCache.Dir, MaxBytes: uint64(cfg.UploadCache.MaxBytes), DB: db}
	reconcileCtx, cancelReconcile := context.WithTimeout(context.Background(), connectTimeout)
	defer cancelReconcile()
	if err := uploadCache.Reconcile(reconcileCtx); err != nil {
		return fmt.Errorf("reconcile upload cache: %w", err)
	}

	filesService := &files.Service{DB: db}
	// authService 同时给下面的 /api/v1/ mux 和会话过期行清理协程用
	// (docs/slices/49-session-expiry-sweep.md §2),所以在这里命名,不再在
	// mux.Handle 那一行里临时构造。
	authService := &auth.Service{DB: db}
	// devicesService 既服务 /api/v1/admin/devices,也是 zonewrite 问"哪个设备
	// 可写、挂在哪"的唯一出口——设备表的列名只有 internal/devices 知道。
	devicesService := &devices.Service{DB: db}
	messagesService := &messages.Service{DB: db}
	s3Service := &s3.Service{DB: db, Files: filesService}
	// docs/slices/39-s3-multipart-upload.md §3.3:分段上传会话不跨服务重启
	// 存活,启动时清空全部进行中会话的元数据行和物理暂存文件,和上面
	// uploadCache.Reconcile 同一个时机(开始监听之前)。
	if err := s3Service.ResetAllMultipartUploads(reconcileCtx); err != nil {
		return fmt.Errorf("reset multipart uploads: %w", err)
	}
	if err := os.RemoveAll(filepath.Join(cfg.UploadCache.Dir, "multipart")); err != nil {
		return fmt.Errorf("clear multipart staging dir: %w", err)
	}
	// internal/files 不能直接依赖 internal/s3(方向相反会成环),改成在组装层
	// 用函数值接上:Move/BatchMove/Delete/BatchDelete 靠这个钩子判断某个
	// file id 是不是任意桶的根目录(docs/slices/25-s3-endpoint-and-buckets.md §5.3)。
	filesService.BucketRootFileIDs = s3Service.BucketRootFileIDs
	zoneWrite := &zonewrite.Service{DB: db, UploadCache: uploadCache, Files: filesService, Devices: devicesService, Messages: messagesService}
	// docs/slices/36-s3-bucket-sync.md:S3 桶双向同步,ZoneVault 反过来作为
	// S3 客户端连接外部端点,复用同一套 Files/UploadCache/ZoneWrite/S3
	// 依赖,不新增监听端口,挂在下面同一个 /api/v1/ mux 上。
	// MaxObjectBytes 为 0(config.json 没写 s3.sync_max_object_bytes)即不设
	// 独立上限,拉取能不能成功由上传缓存配额决定
	// (docs/slices/51-sync-large-object-pull.md §2)。
	s3SyncService := &s3sync.Service{DB: db, Files: filesService, UploadCache: uploadCache, ZoneWrite: zoneWrite, S3: s3Service, Messages: messagesService,
		MaxObjectBytes: uint64(cfg.S3.SyncMaxObjectBytes)}
	// docs/slices/50-bucket-unbind-sync-cascade.md §5:删除桶(Web 解绑、原生
	// S3 DeleteBucket)时在同一个事务里连带删除这个桶的同步目标和基线;和上面
	// filesService.BucketRootFileIDs 一样在组装层用函数值接上,internal/s3 不
	// 依赖 internal/s3sync。
	s3Service.OnDeleteBucket = s3SyncService.DeleteForBucketTx
	// 同一切片:清理切片 50 之前解绑桶遗留下来的孤儿同步目标和悬空基线行。
	// 开始监听、启动定时同步协程之前做,和上面 ResetAllMultipartUploads 一样
	// 失败即中止启动。
	removedTargets, err := s3SyncService.PurgeOrphans(reconcileCtx)
	if err != nil {
		return fmt.Errorf("purge orphaned s3 sync targets: %w", err)
	}
	if removedTargets > 0 {
		fmt.Fprintf(out, "removed %d orphaned s3 sync target(s)\n", removedTargets)
	}
	// docs/slices/10-zone-write.md §3.5:zonewrite.Reconcile 在 files.LoadAll
	// 之前跑(顺序不严格要求,但和文档记录的顺序保持一致)——它只碰
	// zone_contents/zone_content_segments/upload_tasks,不改 files 表。
	if err := zoneWrite.Reconcile(reconcileCtx); err != nil {
		return fmt.Errorf("reconcile zone write: %w", err)
	}
	if err := filesService.LoadAll(reconcileCtx); err != nil {
		return fmt.Errorf("load files tree: %w", err)
	}

	// 后台消费 upload_tasks 的 goroutine,进程存活期间持续跑,和 HTTP 监听
	// 一起用 http.ListenAndServe 的阻塞语义自然退出(§3.5:不引入定时轮询
	// 之外的触发机制)。
	go zoneWrite.Run(context.Background(), time.Second)

	// docs/slices/37-s3-scheduled-sync.md §1.4/§5.3:后台定时同步协程,60 秒
	// 扫描一次 schedule_enabled=1 的目标,和上面 zoneWrite.Run 同一种启动方式。
	go s3SyncService.RunScheduler(context.Background(), time.Minute)

	// docs/slices/44-storage-stats-and-trash-retention.md §5:回收站保留策略,
	// 每小时扫描一次物理删除超过 30 天的回收站条目——30 天粒度不需要分钟级
	// 精度,不用像上面 s3sync 那样 60 秒扫一次。
	go filesService.RunTrashRetentionSweep(context.Background(), time.Hour)

	// docs/slices/49-session-expiry-sweep.md §2:会话过期行清理,每小时扫一次
	// 删掉 expires_at 已过的 sessions 行。会话 TTL 是 12 小时,过期行多留最多
	// 一小时没有副作用,粒度取和上面回收站保留策略一样的 1 小时。
	go authService.RunSessionSweep(context.Background(), time.Hour)

	// docs/slices/25-s3-endpoint-and-buckets.md §1.5/§4.2:原生 S3 协议是
	// 独立监听端口,和 :28282 的 Web API 完全隔离。config.json 不配置 "s3"
	// 小节(ListenAddr 为空)时完全不起这个监听器,保持现有部署的暴露面
	// 不变——这是明确要求,不是留空实现。
	if cfg.S3.ListenAddr != "" {
		s3Server := &http.Server{Addr: cfg.S3.ListenAddr, Handler: s3api.NewHandler(s3Service, uploadCache, zoneWrite, uint64(cfg.S3.MaxObjectBytes))}
		go func() {
			fmt.Fprintf(out, "s3 protocol listening on %s\n", cfg.S3.ListenAddr)
			if err := s3Server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
				fmt.Fprintln(os.Stderr, "zonevaultd: s3 protocol listener: "+err.Error())
			}
		}()
	}

	mux := http.NewServeMux()
	mux.Handle("/api/v1/", httpapi.NewMux(authService, devicesService, filesService, uploadCache, zoneWrite, messagesService, s3Service, s3SyncService, cfg.CookieSecure))
	// docs/slices/33-file-share-links.md §4.3:无认证的分享文件路由,和
	// "/api/v1/"、"/"(SPA)平级单独注册,不能挂在 httpapi.NewMux 返回的
	// /api/v1/ 子树里(那样实际地址会变成 "/api/v1/public/s/{token}")。
	// 替代切片 29 的 "/public/files/"。
	mux.Handle("/public/s/", httpapi.NewPublicMux(filesService, zoneWrite))
	mux.Handle("/", ui)

	fmt.Fprintf(out, "listening on %s\n", cfg.ListenAddr)
	return http.ListenAndServe(cfg.ListenAddr, mux)
}

func checkSummary(s *migrate.Status) string {
	switch {
	case !s.Initialized:
		return fmt.Sprintf("schema check: not initialized, %d migration(s) pending: %s",
			len(s.Pending), names(s.Pending))
	case len(s.Pending) > 0:
		return fmt.Sprintf("schema check: at version %04d, %d migration(s) pending: %s",
			s.Current, len(s.Pending), names(s.Pending))
	default:
		return fmt.Sprintf("schema check: up to date at version %04d (%d applied)", s.Current, len(s.Applied))
	}
}

func runSummary(s *migrate.Status) string {
	// 全新的数据库靠版本 0000 拿到记账表,而 0000 是通过 bootstrap 而不是
	// 常规的待执行循环跑的,所以这里要单独说明,不能把这次空跑报告成
	// "已是最新"。
	prefix := ""
	if s.Bootstrapped {
		prefix = "schema initialized"
		if len(s.Migrated) == 0 {
			return fmt.Sprintf("%s at version %04d (%d applied)", prefix, s.Current, len(s.Applied))
		}
		prefix += " and migrated"
	} else {
		if len(s.Migrated) == 0 {
			return fmt.Sprintf("schema up to date at version %04d (%d applied, 0 pending)", s.Current, len(s.Applied))
		}
		prefix = "schema migrated"
	}
	from := s.Current - uint64(len(s.Migrated))
	return fmt.Sprintf("%s %04d -> %04d: applied %s", prefix, from, s.Current, names(s.Migrated))
}

func names(ms []migrate.Migration) string {
	out := make([]string, len(ms))
	for i, m := range ms {
		out[i] = m.FileName
	}
	return strings.Join(out, ", ")
}
