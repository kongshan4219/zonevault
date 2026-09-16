// 本文件测试 docs/slices/36-s3-bucket-sync.md §4.4 的 8 个 Web 管理接口
// (含用户已确认补上的只读预览接口,见设计文档 §6)。Run()/Preview() 的
// 比对/传输算法本身已经在 internal/s3sync 包用真实(合成)设备 + 复用
// internal/s3api 的"假外部 S3"服务器端到端验证过,这里只覆盖 HTTP 层
// 自己的职责:鉴权、路由、JSON 请求/响应形状、错误码到状态码的映射——不
// 重新搭一遍那一整套设备/zonewrite fixture,所以本文件里的 Run/Preview
// 用例只覆盖"目标不存在"这类不需要真实传输就能触发的路径。
// SYNC_ALREADY_RUNNING 的并发保护本身(进程内 map+互斥锁)已经在
// internal/s3sync 的 TestRunRejectsConcurrentRunsOnSameTarget 验证过,
// 这里不重复:那把锁是 s3sync.Service 的私有字段,httpapi 是不同的包,
// 拿不到访问权限来人为造出"已经在跑"的状态,没必要为了这一个状态专门在
// s3sync 包导出测试专用方法。
package httpapi

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"zonevault/internal/migrate"
	"zonevault/internal/s3"
	"zonevault/internal/s3sync"
)

// newS3SyncTestServer 在 newS3TestServer 的基础上再接一个 s3sync.Service,
// 指向本包共用的 s3_sync_* 两张表。s3sync.Run() 需要的 UploadCache/
// ZoneWrite 依赖这里留空——本文件不测试 Run() 的真实传输(见文件头注释)。
func newS3SyncTestServer(t *testing.T, db *sql.DB, prefix string, now time.Time) *Server {
	t.Helper()
	// 表统一在 createHTTPAPITables 里建,整包只建一次;这里只做接线。
	s := newS3TestServer(t, db, prefix, now)
	s.S3Sync = &s3sync.Service{
		DB: db, Files: s.Files, S3: s.S3,
		TargetsTable: prefix + "s3_sync_targets", BaselineTable: prefix + "s3_sync_baseline_entries",
		Now: func() time.Time { return now },
	}
	return s
}

// setupS3SyncTables 建出 s3_sync_targets/s3_sync_baseline_entries 两张表,
// 重放它们在生产环境经历过的迁移序列(0036/0037 建表 → 0038 加 region →
// 0039 加 schedule)。
func setupS3SyncTables(t *testing.T, db *sql.DB, prefix string) {
	t.Helper()
	applyS3SyncMigration(t, db, "s3_sync_targets", "s3_sync_targets", prefix)
	applyS3SyncMigration(t, db, "s3_sync_targets_add_region", "s3_sync_targets", prefix)
	applyS3SyncMigration(t, db, "s3_sync_targets_add_schedule", "s3_sync_targets", prefix)
	applyS3SyncMigration(t, db, "s3_sync_baseline_entries", "s3_sync_baseline_entries", prefix)
}

// applyS3SyncMigration 和 setupFilesTable 用的是同一个思路(按迁移名 + 表名
// 重放一条迁移 DDL),独立命名避免和包里其它同类 helper 撞名。
func applyS3SyncMigration(t *testing.T, db *sql.DB, migrationName, table, prefix string) {
	t.Helper()
	source, err := migrate.EmbeddedSource()
	if err != nil {
		t.Fatalf("load embedded migrations: %v", err)
	}
	for _, cand := range source {
		if cand.Name != migrationName {
			continue
		}
		ddl := strings.ReplaceAll(stripBackfill(cand.SQL), "`"+table+"`", "`"+prefix+table+"`")
		if !strings.Contains(ddl, "`"+prefix+table+"`") {
			t.Fatalf("could not point the %s migration at %s%s", migrationName, prefix, table)
		}
		ddl = checkConstraintNamePattern.ReplaceAllString(ddl, "`"+prefix+"$1`")
		if _, err := db.ExecContext(testCtx(t), ddl); err != nil {
			t.Fatalf("apply %s migration against %s%s: %v", migrationName, prefix, table, err)
		}
		return
	}
	t.Fatalf("embedded migration %q not found", migrationName)
}

func mustCreateBucketForSync(t *testing.T, s *Server, ownerID uuid.UUID, name string) s3.Bucket {
	t.Helper()
	folder, ferr := s.Files.CreateFolder(testCtx(t), ownerID, nil, name)
	if ferr != nil {
		t.Fatalf("CreateFolder: %v", ferr)
	}
	b, serr := s.S3.CreateBucket(testCtx(t), ownerID, name, folder.ID)
	if serr != nil {
		t.Fatalf("CreateBucket: %v", serr)
	}
	return b
}

func TestS3SyncEndpointsRejectMissingSession(t *testing.T) {
	db, prefix := newFixture(t)
	s := newS3SyncTestServer(t, db, prefix, epoch)

	rec := doAdminRequest(t, s, s.handleListS3SyncTargets, "GET", "/api/v1/s3-sync/targets", nil, "", "")
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", rec.Code)
	}
}

func TestHandleCreateAndListS3SyncTargets(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "member", "correct horse")
	s := newS3SyncTestServer(t, db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "member", "correct horse")

	userID := idOf(t, db, prefix, "member")
	bucket := mustCreateBucketForSync(t, s, userID, "backup-nas")

	body := `{"bucketId":"` + bucket.ID.String() + `","endpoint":"https://s3.example.com","remoteBucket":"remote-bucket","accessKeyId":"AKID","secretAccessKey":"secret1234"}`
	createRec := doAdminRequest(t, s, s.handleCreateS3SyncTarget, "POST", "/api/v1/s3-sync/targets", cookie, body, "")
	if createRec.Code != http.StatusCreated {
		t.Fatalf("create status = %d, body = %s", createRec.Code, createRec.Body.String())
	}
	var created s3SyncTargetResponse
	if err := json.Unmarshal(createRec.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if created.BucketName != "backup-nas" || created.LastSyncAt != nil || created.LastSyncFailed {
		t.Fatalf("created = %+v, want bucketName=backup-nas and never-synced defaults", created)
	}
	if created.Region != "us-east-1" {
		t.Fatalf("created.Region = %q, want default us-east-1 when omitted from the request (§3.3, 用户已确认补上, 见设计文档 §6)", created.Region)
	}
	if strings.Contains(createRec.Body.String(), "secret1234") {
		t.Fatalf("create response leaked secretAccessKey: %s", createRec.Body.String())
	}

	listRec := doAdminRequest(t, s, s.handleListS3SyncTargets, "GET", "/api/v1/s3-sync/targets", cookie, "", "")
	if listRec.Code != http.StatusOK {
		t.Fatalf("list status = %d, body = %s", listRec.Code, listRec.Body.String())
	}
	var listBody listS3SyncTargetsResponse
	json.Unmarshal(listRec.Body.Bytes(), &listBody)
	if len(listBody.Items) != 1 || listBody.Items[0].ID != created.ID {
		t.Fatalf("list = %+v, want the one target just created", listBody)
	}

	// 该桶已经配置过同步目标,再建一次应该报冲突。
	dupRec := doAdminRequest(t, s, s.handleCreateS3SyncTarget, "POST", "/api/v1/s3-sync/targets", cookie, body, "")
	if dupRec.Code != http.StatusConflict {
		t.Fatalf("duplicate create status = %d, want 409, body = %s", dupRec.Code, dupRec.Body.String())
	}
	if env := decodeError(t, dupRec); env.Error.Code != s3sync.CodeBucketAlreadyHasTarget {
		t.Errorf("code = %s, want %s", env.Error.Code, s3sync.CodeBucketAlreadyHasTarget)
	}
}

// TestHandleCreateS3SyncTargetWithExplicitRegion 覆盖 §3.3 用户已确认补上的
// region 字段:请求体显式传值时原样存储/回显,不落到默认值。
func TestHandleCreateS3SyncTargetWithExplicitRegion(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "member", "correct horse")
	s := newS3SyncTestServer(t, db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "member", "correct horse")

	userID := idOf(t, db, prefix, "member")
	bucket := mustCreateBucketForSync(t, s, userID, "backup-nas")

	body := `{"bucketId":"` + bucket.ID.String() + `","endpoint":"https://s3.example.com","remoteBucket":"remote-bucket","region":"ap-northeast-1","accessKeyId":"AKID","secretAccessKey":"secret1234"}`
	createRec := doAdminRequest(t, s, s.handleCreateS3SyncTarget, "POST", "/api/v1/s3-sync/targets", cookie, body, "")
	if createRec.Code != http.StatusCreated {
		t.Fatalf("create status = %d, body = %s", createRec.Code, createRec.Body.String())
	}
	var created s3SyncTargetResponse
	if err := json.Unmarshal(createRec.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if created.Region != "ap-northeast-1" {
		t.Fatalf("created.Region = %q, want ap-northeast-1", created.Region)
	}
}

// TestHandleCreateAndUpdateS3SyncTargetSchedule 覆盖 docs/slices/
// 37-s3-scheduled-sync.md §4.2:scheduleEnabled/scheduleIntervalMinutes
// 通过创建/编辑接口正确落库/回显,越界值报 400 INVALID_REQUEST。
func TestHandleCreateAndUpdateS3SyncTargetSchedule(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "member", "correct horse")
	s := newS3SyncTestServer(t, db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "member", "correct horse")

	userID := idOf(t, db, prefix, "member")
	bucket := mustCreateBucketForSync(t, s, userID, "backup-nas")

	body := `{"bucketId":"` + bucket.ID.String() + `","endpoint":"https://s3.example.com","remoteBucket":"remote-bucket","scheduleEnabled":true,"scheduleIntervalMinutes":360,"accessKeyId":"AKID","secretAccessKey":"secret1234"}`
	createRec := doAdminRequest(t, s, s.handleCreateS3SyncTarget, "POST", "/api/v1/s3-sync/targets", cookie, body, "")
	if createRec.Code != http.StatusCreated {
		t.Fatalf("create status = %d, body = %s", createRec.Code, createRec.Body.String())
	}
	var created s3SyncTargetResponse
	if err := json.Unmarshal(createRec.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !created.ScheduleEnabled || created.ScheduleIntervalMinutes != 360 {
		t.Fatalf("created = %+v, want scheduleEnabled=true scheduleIntervalMinutes=360", created)
	}

	// 越界值(29 < 30 下限)应该报 400,不落库。
	badBody := `{"bucketId":"` + bucket.ID.String() + `","endpoint":"https://s3.example.com","remoteBucket":"other-bucket","scheduleEnabled":true,"scheduleIntervalMinutes":29,"accessKeyId":"AKID","secretAccessKey":"secret1234"}`
	badRec := doAdminRequest(t, s, s.handleCreateS3SyncTarget, "POST", "/api/v1/s3-sync/targets", cookie, badBody, "")
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("create with out-of-range interval status = %d, want 400, body = %s", badRec.Code, badRec.Body.String())
	}
	if env := decodeError(t, badRec); env.Error.Code != s3sync.CodeInvalidRequest {
		t.Errorf("code = %s, want %s", env.Error.Code, s3sync.CodeInvalidRequest)
	}

	updateBody := `{"endpoint":"https://s3.example.com","remoteBucket":"remote-bucket","scheduleEnabled":false,"scheduleIntervalMinutes":0,"accessKeyId":"AKID","secretAccessKey":""}`
	updateRec := doAdminRequest(t, s, s.handleUpdateS3SyncTarget, "PATCH", "/api/v1/s3-sync/targets/"+created.ID.String(), cookie, updateBody, created.ID.String())
	if updateRec.Code != http.StatusOK {
		t.Fatalf("update status = %d, body = %s", updateRec.Code, updateRec.Body.String())
	}
	var updated s3SyncTargetResponse
	json.Unmarshal(updateRec.Body.Bytes(), &updated)
	if updated.ScheduleEnabled || updated.ScheduleIntervalMinutes != 120 {
		t.Fatalf("updated = %+v, want scheduleEnabled=false and interval defaulted back to 120 (0 落库时按默认值处理)", updated)
	}
}

func TestHandleUpdateS3SyncTargetKeepsSecretWhenBlank(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "member", "correct horse")
	s := newS3SyncTestServer(t, db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "member", "correct horse")

	userID := idOf(t, db, prefix, "member")
	bucket := mustCreateBucketForSync(t, s, userID, "backup-nas")
	created, ferr := s.S3Sync.Create(testCtx(t), userID, s3sync.CreateTargetInput{
		BucketID: bucket.ID, Endpoint: "https://s3.example.com", RemoteBucket: "remote-bucket",
		AccessKeyID: "AKID", SecretAccessKey: "secret1234",
	})
	if ferr != nil {
		t.Fatalf("Create: %v", ferr)
	}

	updateBody := `{"endpoint":"https://new.example.com","remoteBucket":"new-bucket","accessKeyId":"AKIDNEW","secretAccessKey":""}`
	updateRec := doAdminRequest(t, s, s.handleUpdateS3SyncTarget, "PATCH", "/api/v1/s3-sync/targets/"+created.ID.String(), cookie, updateBody, created.ID.String())
	if updateRec.Code != http.StatusOK {
		t.Fatalf("update status = %d, body = %s", updateRec.Code, updateRec.Body.String())
	}
	var updated s3SyncTargetResponse
	json.Unmarshal(updateRec.Body.Bytes(), &updated)
	if updated.Endpoint != "https://new.example.com" || updated.AccessKeyID != "AKIDNEW" {
		t.Fatalf("updated = %+v, want endpoint/accessKeyId changed", updated)
	}

	reloaded, ferr := s.S3Sync.List(testCtx(t), userID)
	if ferr != nil || len(reloaded) != 1 {
		t.Fatalf("List after update: items=%+v err=%v", reloaded, ferr)
	}
	if reloaded[0].SecretAccessKey != "secret1234" {
		t.Fatalf("SecretAccessKey = %q, want unchanged after blank update", reloaded[0].SecretAccessKey)
	}
}

func TestHandleDeleteS3SyncTarget(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "member", "correct horse")
	s := newS3SyncTestServer(t, db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "member", "correct horse")

	userID := idOf(t, db, prefix, "member")
	bucket := mustCreateBucketForSync(t, s, userID, "backup-nas")
	created, ferr := s.S3Sync.Create(testCtx(t), userID, s3sync.CreateTargetInput{
		BucketID: bucket.ID, Endpoint: "https://s3.example.com", RemoteBucket: "remote-bucket",
		AccessKeyID: "AKID", SecretAccessKey: "secret1234",
	})
	if ferr != nil {
		t.Fatalf("Create: %v", ferr)
	}

	deleteRec := doAdminRequest(t, s, s.handleDeleteS3SyncTarget, "DELETE", "/api/v1/s3-sync/targets/"+created.ID.String(), cookie, "", created.ID.String())
	if deleteRec.Code != http.StatusNoContent {
		t.Fatalf("delete status = %d, body = %s", deleteRec.Code, deleteRec.Body.String())
	}

	missingID := uuid.New().String()
	missingRec := doAdminRequest(t, s, s.handleDeleteS3SyncTarget, "DELETE", "/api/v1/s3-sync/targets/"+missingID, cookie, "", missingID)
	if missingRec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", missingRec.Code)
	}
}

func TestHandleTestS3SyncConnectionNewValidation(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "member", "correct horse")
	s := newS3SyncTestServer(t, db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "member", "correct horse")

	body := `{"endpoint":"not-a-url","remoteBucket":"b","accessKeyId":"a","secretAccessKey":"s"}`
	rec := doAdminRequest(t, s, s.handleTestS3SyncConnectionNew, "POST", "/api/v1/s3-sync/targets/test-connection", cookie, body, "")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400, body = %s", rec.Code, rec.Body.String())
	}
	if env := decodeError(t, rec); env.Error.Code != s3sync.CodeInvalidRequest {
		t.Errorf("code = %s, want %s", env.Error.Code, s3sync.CodeInvalidRequest)
	}
}

func TestHandleRunS3SyncUnknownTargetReturnsNotFound(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "member", "correct horse")
	s := newS3SyncTestServer(t, db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "member", "correct horse")

	missingID := uuid.New().String()
	rec := doAdminRequest(t, s, s.handleRunS3Sync, "POST", "/api/v1/s3-sync/targets/"+missingID+"/run", cookie, "", missingID)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404, body = %s", rec.Code, rec.Body.String())
	}
	if env := decodeError(t, rec); env.Error.Code != s3sync.CodeTargetNotFound {
		t.Errorf("code = %s, want %s", env.Error.Code, s3sync.CodeTargetNotFound)
	}
}

// TestHandlePreviewS3SyncUnknownTargetReturnsNotFound 和
// TestHandleRunS3SyncUnknownTargetReturnsNotFound 是同一个思路:预览接口
// 是用户已确认补上的新增端点(§4.4/§6),这里只覆盖不需要真实远端传输就能
// 触发的"目标不存在"路径,真实比对逻辑已经在 internal/s3sync 包验证过。
func TestHandlePreviewS3SyncUnknownTargetReturnsNotFound(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "member", "correct horse")
	s := newS3SyncTestServer(t, db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "member", "correct horse")

	missingID := uuid.New().String()
	rec := doAdminRequest(t, s, s.handlePreviewS3Sync, "GET", "/api/v1/s3-sync/targets/"+missingID+"/preview", cookie, "", missingID)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404, body = %s", rec.Code, rec.Body.String())
	}
	if env := decodeError(t, rec); env.Error.Code != s3sync.CodeTargetNotFound {
		t.Errorf("code = %s, want %s", env.Error.Code, s3sync.CodeTargetNotFound)
	}
}

// TestS3SyncRoutesAreRegisteredOnTheRealMux 和 TestS3RoutesAreRegisteredOnTheRealMux
// 是同一个思路:确认字面量路径("test-connection"/"run")和 "{id}" 通配符
// 在真实 mux 上按预期优先级分发。
func TestS3SyncRoutesAreRegisteredOnTheRealMux(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "member", "correct horse")
	s := newS3SyncTestServer(t, db, prefix, epoch)
	mux := NewMux(s.Auth, s.Devices, s.Files, s.UploadCache, s.ZoneWrite, s.Messages, s.S3, s.S3Sync, false)

	loginReq := httptest.NewRequest("POST", "/api/v1/auth/login", strings.NewReader(`{"username":"member","password":"correct horse"}`))
	loginRec := httptest.NewRecorder()
	mux.ServeHTTP(loginRec, loginReq)
	if loginRec.Code != 200 {
		t.Fatalf("login status = %d, body = %s", loginRec.Code, loginRec.Body.String())
	}
	cookie := loginRec.Result().Cookies()[0]

	testConnReq := httptest.NewRequest("POST", "/api/v1/s3-sync/targets/test-connection", strings.NewReader(`{"endpoint":"not-a-url","remoteBucket":"b","accessKeyId":"a","secretAccessKey":"s"}`))
	testConnReq.AddCookie(cookie)
	testConnRec := httptest.NewRecorder()
	mux.ServeHTTP(testConnRec, testConnReq)
	if testConnRec.Code != http.StatusBadRequest {
		t.Fatalf("test-connection status = %d, want 400 (routed to the literal path, not {id}), body = %s", testConnRec.Code, testConnRec.Body.String())
	}

	missingID := uuid.New().String()
	runReq := httptest.NewRequest("POST", "/api/v1/s3-sync/targets/"+missingID+"/run", nil)
	runReq.AddCookie(cookie)
	runRec := httptest.NewRecorder()
	mux.ServeHTTP(runRec, runReq)
	if runRec.Code != http.StatusNotFound {
		t.Fatalf("run status = %d, want 404, body = %s", runRec.Code, runRec.Body.String())
	}

	previewReq := httptest.NewRequest("GET", "/api/v1/s3-sync/targets/"+missingID+"/preview", nil)
	previewReq.AddCookie(cookie)
	previewRec := httptest.NewRecorder()
	mux.ServeHTTP(previewRec, previewReq)
	if previewRec.Code != http.StatusNotFound {
		t.Fatalf("preview status = %d, want 404, body = %s", previewRec.Code, previewRec.Body.String())
	}
}
