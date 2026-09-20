// env_test.go 组装 Run() 端到端测试要用的两套独立技术栈:
//   - "local" 一侧就是本包在生产环境下会用的 files/uploadcache/zonewrite/
//     s3(建绑定桶)/s3sync 五个服务,配一台合成 HM-SMR 设备,和生产代码路径
//     完全一致。
//   - "remote" 一侧不是手写一个 XML mock server——而是直接复用切片 25/26
//     已经验证过的 internal/s3api.NewHandler,配它自己独立的一套
//     files/uploadcache/zonewrite/s3(建凭据+桶)服务和另一台合成设备,用
//     httptest.NewServer 包起来。这样"假的外部 S3"实际上是 ZoneVault 自己
//     已经跑通 SigV4/ListObjectsV2/PutObject/GetObject/DeleteObject 的真实
//     实现,本包的 aws-sdk-go-v2 客户端代码要经过真实的签名+协议往返才能
//     通过测试,比手写一个简化 mock 服务器覆盖面更真实,也不用额外造一遍
//     ListObjectsV2 的 XML 序列化逻辑。
package s3sync

import (
	"bytes"
	"context"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"

	"zonevault/internal/devices"
	"zonevault/internal/files"
	"zonevault/internal/messages"
	"zonevault/internal/s3"
	"zonevault/internal/s3api"
	"zonevault/internal/uploadcache"
	"zonevault/internal/zonewrite"
)

// stack 打包一整套"能真正落地内容"的依赖,local/remote 两侧各自持有一份,
// 表前缀、设备、临时目录全部互相独立。
type stack struct {
	prefix      string
	files       *files.Service
	s3          *s3.Service
	uploadCache *uploadcache.Service
	zoneWrite   *zonewrite.Service
}

func (st stack) drain(t *testing.T) {
	t.Helper()
	ctx := testCtx(t)
	for i := 0; i < 200; i++ {
		processed, err := st.zoneWrite.ConsumeOne(ctx)
		if err != nil {
			t.Fatalf("ConsumeOne: %v", err)
		}
		if !processed {
			return
		}
	}
	t.Fatalf("drain: 队列在 200 轮之后仍未清空,可能死循环")
}

func newStack(t *testing.T, now time.Time) stack {
	t.Helper()
	db := testDB(t)
	// 建表统一在 fixture_test.go 的 createSyncStackTables 里做,每个槽位只做
	// 一次;这里拿到的是清空过的共用表。
	slot := claimStackSlot(t)
	ensureSlotTables(t, db, slot)
	prefix := slot.prefix

	nowFn := func() time.Time { return now }
	filesSvc := &files.Service{DB: db, FilesTable: prefix + "files", TrashTable: prefix + "trashed_files", SharesTable: prefix + "file_shares", Now: nowFn}
	s3Svc := &s3.Service{
		DB: db, Files: filesSvc,
		CredentialsTable: prefix + "s3_credentials", BucketsTable: prefix + "buckets", Now: nowFn,
	}
	uploadCache := &uploadcache.Service{
		Dir: t.TempDir(), MaxBytes: 1 << 30, DB: db, TasksTable: prefix + "upload_tasks", Now: nowFn,
	}
	scanner, deviceID, devicePath, _ := newRegisterableDevice(t, 8)
	insertDevice(t, db, prefix, deviceID, devicePath, now)
	devicesSvc := &devices.Service{DB: db, DevicesTable: prefix + "devices", Storage: scanner, Now: nowFn}
	zoneWrite := &zonewrite.Service{
		DB:                       db,
		UploadTasksTable:         prefix + "upload_tasks",
		ZoneContentsTable:        prefix + "zone_contents",
		ZoneContentSegmentsTable: prefix + "zone_content_segments",
		UploadCache:              uploadCache,
		Files:                    filesSvc,
		Devices:                  devicesSvc,
		Now:                      nowFn,
	}
	return stack{prefix: prefix, files: filesSvc, s3: s3Svc, uploadCache: uploadCache, zoneWrite: zoneWrite}
}

// syncTestEnv 打包 Run() 端到端测试要用的全部依赖。
type syncTestEnv struct {
	now time.Time

	local    stack
	svc      *Service
	ownerID  uuid.UUID
	messages *messages.Service

	remote       stack
	remoteServer *httptest.Server
	remoteBucket string
	accessKeyID  string
	secretKey    string
}

// newSyncTestEnv 建好 local/remote 两套技术栈,各自建一个桶(local 侧还
// 建好 s3sync 用的两张表),remote 侧额外注册一把 S3 凭据、包一层
// httptest.Server 模拟外部端点。
func newSyncTestEnv(t *testing.T, now time.Time) *syncTestEnv {
	t.Helper()
	ownerID := uuid.New()

	local := newStack(t, now)
	messagesSvc := &messages.Service{DB: testDB(t), Table: local.prefix + "failure_messages", Now: func() time.Time { return now }}
	svc := &Service{
		DB: testDB(t), Files: local.files, UploadCache: local.uploadCache, ZoneWrite: local.zoneWrite, S3: local.s3,
		Messages:     messagesSvc,
		TargetsTable: local.prefix + "s3_sync_targets", BaselineTable: local.prefix + "s3_sync_baseline_entries",
		Now: func() time.Time { return now },
	}

	remote := newStack(t, now)
	remoteHandler := s3api.NewHandler(remote.s3, remote.uploadCache, remote.zoneWrite, 0)
	remoteServer := httptest.NewServer(remoteHandler)
	t.Cleanup(remoteServer.Close)

	cred, secret, err := remote.s3.CreateCredential(context.Background(), ownerID, "")
	if err != nil {
		t.Fatalf("CreateCredential: %v", err)
	}
	remoteFolder, ferr := remote.files.CreateFolder(context.Background(), ownerID, nil, "remote-root")
	if ferr != nil {
		t.Fatalf("CreateFolder(remote root): %v", ferr)
	}
	if _, serr := remote.s3.CreateBucket(context.Background(), ownerID, "remote-bucket", remoteFolder.ID); serr != nil {
		t.Fatalf("CreateBucket(remote): %v", serr)
	}

	return &syncTestEnv{
		now: now, local: local, svc: svc, ownerID: ownerID, messages: messagesSvc,
		remote: remote, remoteServer: remoteServer, remoteBucket: "remote-bucket",
		accessKeyID: cred.AccessKeyID, secretKey: secret,
	}
}

// newLocalBucket 建一个本地绑定桶,供测试写入本地文件树、创建同步目标。
func (env *syncTestEnv) newLocalBucket(t *testing.T, name string) (bucket s3.Bucket) {
	t.Helper()
	folder, ferr := env.local.files.CreateFolder(context.Background(), env.ownerID, nil, name)
	if ferr != nil {
		t.Fatalf("CreateFolder(local %s): %v", name, ferr)
	}
	b, serr := env.local.s3.CreateBucket(context.Background(), env.ownerID, name, folder.ID)
	if serr != nil {
		t.Fatalf("CreateBucket(local %s): %v", name, serr)
	}
	return b
}

// createTarget 建一个指向 env.remoteServer 的同步目标。
func (env *syncTestEnv) createTarget(t *testing.T, bucketID uuid.UUID) Target {
	t.Helper()
	target, serr := env.svc.Create(context.Background(), env.ownerID, CreateTargetInput{
		BucketID: bucketID, Endpoint: env.remoteServer.URL, RemoteBucket: env.remoteBucket,
		AccessKeyID: env.accessKeyID, SecretAccessKey: env.secretKey,
	})
	if serr != nil {
		t.Fatalf("Create target: %v", serr)
	}
	return target
}

// putLocalFile 把 content 落进本地桶目录下 name 对应的路径,走真实的
// "暂存 + 入队 + drain" 流水线,和生产环境的 S3 PutObject/Web 上传是同一条
// 落地路径,产出的文件有真实 contentID/md5,可以直接被 walkLocalObjects
// 读到。
func (env *syncTestEnv) putLocalFile(t *testing.T, bucketRootID uuid.UUID, name string, content []byte) {
	t.Helper()
	ctx := context.Background()
	tmpPath, sha256Hex, _, size, err := env.local.uploadCache.StageFile(bytes.NewReader(content), uint64(len(content)))
	if err != nil {
		t.Fatalf("StageFile: %v", err)
	}
	if _, err := env.local.uploadCache.CommitStaged(tmpPath, sha256Hex, env.ownerID); err != nil {
		t.Fatalf("CommitStaged: %v", err)
	}
	rootPath, ferr := env.local.files.FullPath(ctx, env.ownerID, bucketRootID)
	if ferr != nil {
		t.Fatalf("FullPath: %v", ferr)
	}
	if err := env.local.uploadCache.InsertTask(ctx, uploadcache.Task{
		UserID: env.ownerID, SHA256: sha256Hex, Path: rootPath + "/" + name, SizeBytes: size, Overwrite: true,
	}); err != nil {
		t.Fatalf("InsertTask: %v", err)
	}
	env.local.drain(t)
}

// putRemoteObject 通过真实的 aws-sdk-go-v2 客户端(和生产代码 uploadToRemote
// 走同一个 buildClient 构造方式)把 content 写进远端 key,供测试预置"远端
// 已经有这个对象"的场景。remote 一侧的 PutObject 和本地一样是"落缓存即
// 成功、真正落地由后台 worker 异步完成"(docs/slices/26-s3-object-read-write.md
// §1.4 决策 1),这里立即 drain 一次 remote 的队列,模拟真实外部 S3/MinIO
// "PutObject 返回 200 时对象已经可读"的语义——调用方不需要每次都记得手动
// drain remote。
func (env *syncTestEnv) putRemoteObject(t *testing.T, key string, content []byte) string {
	t.Helper()
	etag := mustPutObject(t, env.remoteServer.URL, env.accessKeyID, env.secretKey, env.remoteBucket, key, content)
	env.remote.drain(t)
	return etag
}

// putRemoteFileDirect 把 content 直接写进 remote 那套技术栈的桶根目录下,
// 走 remote 自己的 uploadcache/zonewrite 落地流水线,不经过 S3 PutObject
// 协议入口。只在"这个对象没法通过 PutObject 预置"时使用(目前只有 0 字节
// 对象,见 objectsize_test.go 的说明),其余场景一律用 putRemoteObject,
// 那条路径覆盖面更真实。
func (env *syncTestEnv) putRemoteFileDirect(t *testing.T, name string, content []byte) {
	t.Helper()
	ctx := context.Background()
	root, ok := env.remote.files.FindChild(ctx, env.ownerID, nil, "remote-root")
	if !ok {
		t.Fatalf("remote root folder not found")
	}
	tmpPath, sha256Hex, _, size, err := env.remote.uploadCache.StageFile(bytes.NewReader(content), uint64(len(content)))
	if err != nil {
		t.Fatalf("StageFile(remote %s): %v", name, err)
	}
	if _, err := env.remote.uploadCache.CommitStaged(tmpPath, sha256Hex, env.ownerID); err != nil {
		t.Fatalf("CommitStaged(remote %s): %v", name, err)
	}
	rootPath, ferr := env.remote.files.FullPath(ctx, env.ownerID, root.ID)
	if ferr != nil {
		t.Fatalf("FullPath(remote root): %v", ferr)
	}
	if err := env.remote.uploadCache.InsertTask(ctx, uploadcache.Task{
		UserID: env.ownerID, SHA256: sha256Hex, Path: rootPath + "/" + name, SizeBytes: size, Overwrite: true,
	}); err != nil {
		t.Fatalf("InsertTask(remote %s): %v", name, err)
	}
	env.remote.drain(t)
}

// runSync 是 env.svc.Run 的包装:Run() 内部通过真实 PutObject 把本地新增/
// 修改的内容推到 remote 这个"假外部 S3"时,同样要经过它自己的异步落地
// 才能被下一次 ListObjectsV2/GetObject 看到——每次 Run 之后立即 drain
// remote 一次,后续断言/下一次 Run 才能看到刚上传的内容,和 putRemoteObject
// 是同一个理由。
func (env *syncTestEnv) runSync(t *testing.T, targetID uuid.UUID) (RunResult, *Error) {
	t.Helper()
	result, ferr := env.svc.Run(context.Background(), env.ownerID, targetID)
	env.remote.drain(t)
	return result, ferr
}

func (env *syncTestEnv) getRemoteObject(t *testing.T, key string) ([]byte, bool) {
	t.Helper()
	return mustGetObject(t, env.remoteServer.URL, env.accessKeyID, env.secretKey, env.remoteBucket, key)
}
