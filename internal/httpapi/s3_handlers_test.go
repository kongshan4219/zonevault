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

	"zonevault/internal/files"
	"zonevault/internal/migrate"
	"zonevault/internal/s3"
)

// newS3TestServer 在 newTestServer 的基础上再接上 files.Service 和
// s3.Service,都指向本包共用的 zvtest_ 前缀表——和 file_handlers_test.go 的
// newFileTestServer 是同一个思路,只是多接一个 s3.Service。
func newS3TestServer(t *testing.T, db *sql.DB, prefix string, now time.Time) *Server {
	t.Helper()
	// 表统一在 createHTTPAPITables 里建,整包只建一次;这里只做接线。
	s := newTestServer(db, prefix, now)
	s.Files = &files.Service{DB: db, FilesTable: prefix + "files", TrashTable: prefix + "trashed_files", SharesTable: prefix + "file_shares", Now: func() time.Time { return now }}
	s.S3 = &s3.Service{
		DB: db, Files: s.Files,
		CredentialsTable: prefix + "s3_credentials", BucketsTable: prefix + "buckets",
		Now: func() time.Time { return now },
	}
	return s
}

// setupS3Tables 建出 s3_credentials/buckets 两张表,重放它们在生产环境经历过
// 的迁移序列(0017/0018 建表 → 0031/0032 换 UUID 主键 → 0034 加 public_read)。
func setupS3Tables(t *testing.T, db *sql.DB, prefix string) {
	t.Helper()
	source, err := migrate.EmbeddedSource()
	if err != nil {
		t.Fatalf("load embedded migrations: %v", err)
	}
	find := func(name string) migrate.Migration {
		for _, cand := range source {
			if cand.Name == name {
				return cand
			}
		}
		t.Fatalf("embedded migration %q not found", name)
		return migrate.Migration{}
	}
	for _, table := range []string{"s3_credentials", "buckets"} {
		m := find(table)
		ddl := strings.ReplaceAll(m.SQL, "`"+table+"`", "`"+prefix+table+"`")
		if _, err := db.ExecContext(testCtx(t), ddl); err != nil {
			t.Fatalf("apply %s migration against %s%s: %v", table, prefix, table, err)
		}
		idsToUUID := find(table + "_ids_to_uuid")
		idsToUUIDDDL := strings.ReplaceAll(stripBackfill(idsToUUID.SQL), "`"+table+"`", "`"+prefix+table+"`")
		if _, err := db.ExecContext(testCtx(t), idsToUUIDDDL); err != nil {
			t.Fatalf("apply %s_ids_to_uuid migration against %s%s: %v", table, prefix, table, err)
		}
	}

	publicMigration := find("buckets_add_public_read")
	publicDDL := strings.ReplaceAll(publicMigration.SQL, "`buckets`", "`"+prefix+"buckets`")
	if _, err := db.ExecContext(testCtx(t), publicDDL); err != nil {
		t.Fatalf("apply public read migration: %v", err)
	}
}

func TestS3EndpointsRejectMissingSession(t *testing.T) {
	db, prefix := newFixture(t)
	s := newS3TestServer(t, db, prefix, epoch)

	rec := doAdminRequest(t, s, s.handleListS3Credentials, "GET", "/api/v1/s3/credentials", nil, "", "")
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", rec.Code)
	}
	rec2 := doAdminRequest(t, s, s.handleListS3Buckets, "GET", "/api/v1/s3/buckets", nil, "", "")
	if rec2.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", rec2.Code)
	}
}

func TestHandleCreateAndListS3Credentials(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "member", "correct horse")
	s := newS3TestServer(t, db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "member", "correct horse")

	createRec := doAdminRequest(t, s, s.handleCreateS3Credential, "POST", "/api/v1/s3/credentials", cookie, `{"note":"备份服务器"}`, "")
	if createRec.Code != http.StatusCreated {
		t.Fatalf("create status = %d, body = %s", createRec.Code, createRec.Body.String())
	}
	var created createS3CredentialResponse
	if err := json.Unmarshal(createRec.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if created.SecretAccessKey == "" || created.AccessKeyID == "" {
		t.Fatalf("created = %+v, want non-empty AccessKeyID/SecretAccessKey", created)
	}

	listRec := doAdminRequest(t, s, s.handleListS3Credentials, "GET", "/api/v1/s3/credentials", cookie, "", "")
	if listRec.Code != http.StatusOK {
		t.Fatalf("list status = %d, body = %s", listRec.Code, listRec.Body.String())
	}
	var listBody listS3CredentialsResponse
	json.Unmarshal(listRec.Body.Bytes(), &listBody)
	if len(listBody.Items) != 1 || listBody.Items[0].AccessKeyID != created.AccessKeyID {
		t.Fatalf("list = %+v, want the one credential just created", listBody)
	}
	// 列表接口不应该吐出 secret 明文。
	if strings.Contains(listRec.Body.String(), created.SecretAccessKey) {
		t.Fatalf("list response leaked secretAccessKey: %s", listRec.Body.String())
	}
}

func TestHandleRevokeS3Credential(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "member", "correct horse")
	s := newS3TestServer(t, db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "member", "correct horse")

	createRec := doAdminRequest(t, s, s.handleCreateS3Credential, "POST", "/api/v1/s3/credentials", cookie, `{}`, "")
	var created createS3CredentialResponse
	json.Unmarshal(createRec.Body.Bytes(), &created)

	revokeRec := doAdminRequest(t, s, s.handleRevokeS3Credential, "DELETE", "/api/v1/s3/credentials/"+created.ID.String(), cookie, "", created.ID.String())
	if revokeRec.Code != http.StatusNoContent {
		t.Fatalf("revoke status = %d, body = %s", revokeRec.Code, revokeRec.Body.String())
	}

	missingID := uuid.New().String()
	missingRec := doAdminRequest(t, s, s.handleRevokeS3Credential, "DELETE", "/api/v1/s3/credentials/"+missingID, cookie, "", missingID)
	if missingRec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", missingRec.Code)
	}
}

func TestHandleCreateAndListS3Buckets(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "member", "correct horse")
	s := newS3TestServer(t, db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "member", "correct horse")

	folder, ferr := s.Files.CreateFolder(testCtx(t), idOf(t, db, prefix, "member"), nil, "备份")
	if ferr != nil {
		t.Fatalf("CreateFolder: %v", ferr)
	}

	body := `{"name":"backup-nas","rootFileId":"` + folder.ID.String() + `"}`
	createRec := doAdminRequest(t, s, s.handleCreateS3Bucket, "POST", "/api/v1/s3/buckets", cookie, body, "")
	if createRec.Code != http.StatusCreated {
		t.Fatalf("create status = %d, body = %s", createRec.Code, createRec.Body.String())
	}
	var created s3BucketResponse
	json.Unmarshal(createRec.Body.Bytes(), &created)
	if created.Name != "backup-nas" || created.RootFileID != folder.ID || created.RootPath != "/备份" {
		t.Fatalf("created = %+v, want name=backup-nas rootFileId=%s rootPath=/备份", created, folder.ID)
	}

	listRec := doAdminRequest(t, s, s.handleListS3Buckets, "GET", "/api/v1/s3/buckets", cookie, "", "")
	var listBody listS3BucketsResponse
	json.Unmarshal(listRec.Body.Bytes(), &listBody)
	if len(listBody.Items) != 1 || listBody.Items[0].Name != "backup-nas" {
		t.Fatalf("list = %+v, want the one bucket just created", listBody)
	}
}

func TestHandleCreateS3BucketMapsErrorCodes(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "member", "correct horse")
	s := newS3TestServer(t, db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "member", "correct horse")

	badNameRec := doAdminRequest(t, s, s.handleCreateS3Bucket, "POST", "/api/v1/s3/buckets", cookie, `{"name":"AB","rootFileId":"`+uuid.New().String()+`"}`, "")
	if badNameRec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", badNameRec.Code)
	}
	if env := decodeError(t, badNameRec); env.Error.Code != s3.CodeInvalidBucketName {
		t.Errorf("code = %s, want %s", env.Error.Code, s3.CodeInvalidBucketName)
	}

	missingFolderRec := doAdminRequest(t, s, s.handleCreateS3Bucket, "POST", "/api/v1/s3/buckets", cookie, `{"name":"backup-nas","rootFileId":"`+uuid.New().String()+`"}`, "")
	if missingFolderRec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", missingFolderRec.Code)
	}
	if env := decodeError(t, missingFolderRec); env.Error.Code != s3.CodeFolderNotFound {
		t.Errorf("code = %s, want %s", env.Error.Code, s3.CodeFolderNotFound)
	}
}

func TestHandleDeleteS3Bucket(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "member", "correct horse")
	s := newS3TestServer(t, db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "member", "correct horse")

	memberID := idOf(t, db, prefix, "member")
	folder, ferr := s.Files.CreateFolder(testCtx(t), memberID, nil, "备份")
	if ferr != nil {
		t.Fatalf("CreateFolder: %v", ferr)
	}
	mustFileForHTTPTest(t, s.Files, memberID, folder.ID)

	createRec := doAdminRequest(t, s, s.handleCreateS3Bucket, "POST", "/api/v1/s3/buckets", cookie,
		`{"name":"backup-nas","rootFileId":"`+folder.ID.String()+`"}`, "")
	var created s3BucketResponse
	json.Unmarshal(createRec.Body.Bytes(), &created)

	deleteRec := doAdminRequest(t, s, s.handleDeleteS3Bucket, "DELETE", "/api/v1/s3/buckets/"+created.ID.String(), cookie, "", created.ID.String())
	if deleteRec.Code != http.StatusNoContent {
		t.Fatalf("delete status = %d, body = %s", deleteRec.Code, deleteRec.Body.String())
	}

	// 解绑不要求目录为空,文件应该原样保留在"全部文件"里。
	node, gerr := s.Files.GetNode(testCtx(t), memberID, folder.ID)
	if gerr != nil {
		t.Fatalf("GetNode(folder) after unbind: %v, want folder to survive", gerr)
	}
	if node.Name != "备份" {
		t.Fatalf("node = %+v, want the same folder to survive unbind", node)
	}

	missingID := uuid.New().String()
	missingRec := doAdminRequest(t, s, s.handleDeleteS3Bucket, "DELETE", "/api/v1/s3/buckets/"+missingID, cookie, "", missingID)
	if missingRec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", missingRec.Code)
	}
}

func mustFileForHTTPTest(t *testing.T, filesSvc *files.Service, ownerID, parentID uuid.UUID) {
	t.Helper()
	if _, err := filesSvc.CreateFile(testCtx(t), ownerID, &parentID, "a.txt", 10, uuid.New()); err != nil {
		t.Fatalf("CreateFile: %v", err)
	}
}

// TestS3RoutesAreRegisteredOnTheRealMux 和 TestFileRoutesAreRegisteredOnTheRealMux
// 是同一个思路:确认 "/api/v1/s3/credentials"、"/api/v1/s3/buckets" 这组路径
// 在真实 mux 上按预期的方法分发,不是只在单元测试里直接调用 handler 函数才
// 能生效。
func TestS3RoutesAreRegisteredOnTheRealMux(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "member", "correct horse")
	s := newS3TestServer(t, db, prefix, epoch)
	mux := NewMux(s.Auth, s.Devices, s.Files, s.UploadCache, s.ZoneWrite, s.Messages, s.S3, s.S3Sync, false)

	loginReq := httptest.NewRequest("POST", "/api/v1/auth/login", strings.NewReader(`{"username":"member","password":"correct horse"}`))
	loginRec := httptest.NewRecorder()
	mux.ServeHTTP(loginRec, loginReq)
	if loginRec.Code != 200 {
		t.Fatalf("login status = %d, body = %s", loginRec.Code, loginRec.Body.String())
	}
	cookie := loginRec.Result().Cookies()[0]

	req := httptest.NewRequest("GET", "/api/v1/s3/credentials", nil)
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/s3/credentials status = %d, body = %s", rec.Code, rec.Body.String())
	}

	req2 := httptest.NewRequest("GET", "/api/v1/s3/buckets", nil)
	req2.AddCookie(cookie)
	rec2 := httptest.NewRecorder()
	mux.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/s3/buckets status = %d, body = %s", rec2.Code, rec2.Body.String())
	}
}
