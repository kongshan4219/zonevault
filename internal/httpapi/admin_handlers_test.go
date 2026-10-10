package httpapi

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"zonevault/internal/auth"
	"zonevault/internal/database"
	"zonevault/internal/devices"
	"zonevault/internal/files"
	"zonevault/internal/messages"
	"zonevault/internal/s3"
	"zonevault/internal/s3sync"
	"zonevault/internal/uploadcache"
	"zonevault/internal/zonewrite"
)

// readUserFields/idOf 是这个文件本地的小 helper;internal/auth/admin_test.go
// 里有同名的 helper,但那是另一个包,不能跨包复用未导出的函数。
func readUserFields(t *testing.T, db *database.DB, prefix, username string) (isAdmin bool, state string, mustChange bool, passwordHash string) {
	t.Helper()
	err := db.QueryRowContext(testCtx(t), fmt.Sprintf(
		"SELECT is_admin, state, must_change_password, password_hash FROM `%susers` WHERE username = ?", prefix),
		username,
	).Scan(&isAdmin, &state, &mustChange, &passwordHash)
	if err != nil {
		t.Fatalf("read user fields for %s: %v", username, err)
	}
	return isAdmin, state, mustChange, passwordHash
}

func idOf(t *testing.T, db *database.DB, prefix, username string) uuid.UUID {
	t.Helper()
	var id uuid.UUID
	err := db.QueryRowContext(testCtx(t), fmt.Sprintf(
		"SELECT id FROM `%susers` WHERE username = ?", prefix), username,
	).Scan(&id)
	if err != nil {
		t.Fatalf("look up id for %s: %v", username, err)
	}
	return id
}

// loginAndGetCookie 登录一个已插入的用户,返回它的会话 Cookie,给后面需要
// "以这个用户身份发请求"的测试复用。
func loginAndGetCookie(t *testing.T, s *Server, username, password string) *http.Cookie {
	t.Helper()
	rec := doLogin(t, s, `{"username":"`+username+`","password":"`+password+`"}`)
	if rec.Code != 200 {
		t.Fatalf("login as %s failed: status=%d body=%s", username, rec.Code, rec.Body.String())
	}
	return rec.Result().Cookies()[0]
}

func doAdminRequest(t *testing.T, s *Server, handler http.HandlerFunc, method, path string, cookie *http.Cookie, body string, pathID string) *httptest.ResponseRecorder {
	t.Helper()
	var req *http.Request
	if body != "" {
		req = httptest.NewRequest(method, path, bytes.NewBufferString(body))
	} else {
		req = httptest.NewRequest(method, path, nil)
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	if pathID != "" {
		req.SetPathValue("id", pathID)
	}
	rec := httptest.NewRecorder()
	handler(rec, req)
	return rec
}

// decodeGCStreamResult 解析浅 GC/深 GC 执行接口的 NDJSON 流式响应体
// (docs/slices/45-gc-execution-progress.md §4),取最后一行(终止行,type
// 是 "result" 或浅 GC 的 "error")解到 dst 里——dst 按需要的字段定义结构体,
// 未出现在最后一行里的字段保持零值,不需要单独处理 "scanning"/"progress"
// 这些中间行。
func decodeGCStreamResult(t *testing.T, rec *httptest.ResponseRecorder, dst any) {
	t.Helper()
	lines := decodeGCStreamLines(t, rec)
	if len(lines) == 0 {
		t.Fatalf("empty GC stream body")
	}
	last := lines[len(lines)-1]
	if err := json.Unmarshal([]byte(last), dst); err != nil {
		t.Fatalf("decode last GC stream line: %v, line = %s, full body = %s", err, last, rec.Body.String())
	}
}

// decodeGCStreamLines 按行拆开 NDJSON 流式响应体的原始 JSON 文本,用于测试
// 需要检查进度行序列(不只是最后一行终止结果)的场景。
func decodeGCStreamLines(t *testing.T, rec *httptest.ResponseRecorder) []string {
	t.Helper()
	raw := strings.TrimRight(rec.Body.String(), "\n")
	if raw == "" {
		return nil
	}
	return strings.Split(raw, "\n")
}

func TestAdminEndpointsRejectMissingSession(t *testing.T) {
	db, prefix := newFixture(t)
	s := newTestServer(db, prefix, epoch)

	rec := doAdminRequest(t, s, s.handleListUsers, "GET", "/api/v1/admin/users", nil, "", "")
	if rec.Code != 401 {
		t.Fatalf("status = %d, want 401", rec.Code)
	}
	if env := decodeError(t, rec); env.Error.Code != auth.CodeNotAuthenticated {
		t.Errorf("code = %s, want %s", env.Error.Code, auth.CodeNotAuthenticated)
	}
}

func TestAdminEndpointsRejectNonAdminSession(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "member", "correct horse")
	s := newTestServer(db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "member", "correct horse")

	rec := doAdminRequest(t, s, s.handleListUsers, "GET", "/api/v1/admin/users", cookie, "", "")
	if rec.Code != 403 {
		t.Fatalf("status = %d, want 403", rec.Code)
	}
	if env := decodeError(t, rec); env.Error.Code != auth.CodeForbidden {
		t.Errorf("code = %s, want %s", env.Error.Code, auth.CodeForbidden)
	}
}

func TestHandleListUsersReturnsItemsAndTotal(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "admin", "correct horse", withAdmin())
	insertUser(t, db, prefix, "ops", "correct horse")
	s := newTestServer(db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "admin", "correct horse")

	rec := doAdminRequest(t, s, s.handleListUsers, "GET", "/api/v1/admin/users", cookie, "", "")
	if rec.Code != 200 {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var body listUsersResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode body: %v", err)
	}
	if body.Total != 2 || len(body.Items) != 2 {
		t.Fatalf("body = %+v, want total=2 len(items)=2", body)
	}
	if body.Items[0].Username != "admin" || !body.Items[0].IsAdmin {
		t.Errorf("Items[0] = %+v, want admin/isAdmin=true", body.Items[0])
	}
}

func TestHandleListUsersFiltersByQueryAndStatus(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "admin", "correct horse", withAdmin())
	insertUser(t, db, prefix, "disabled-guy", "correct horse", withState(auth.StateDisabled))
	s := newTestServer(db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "admin", "correct horse")

	rec := doAdminRequest(t, s, s.handleListUsers, "GET", "/api/v1/admin/users?status=disabled", cookie, "", "")
	if rec.Code != 200 {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var body listUsersResponse
	json.Unmarshal(rec.Body.Bytes(), &body)
	if body.Total != 1 || body.Items[0].Username != "disabled-guy" {
		t.Fatalf("body = %+v, want just disabled-guy", body)
	}
}

// TestHandleListUsersScopesToSelfAndRegularUsersForRegularAdmin 覆盖
// docs/slices/15-admin-list-scope.md §1/§2:普通管理员(is_admin=true 但不是
// 唯一超级管理员 admin)登录时,列表只包含自己 + 所有普通用户,admin 本人和
// 其它管理员账号都不出现,分页 total 同口径收紧。
func TestHandleListUsersScopesToSelfAndRegularUsersForRegularAdmin(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "admin", "correct horse", withAdmin())
	insertUser(t, db, prefix, "second-admin", "correct horse", withAdmin())
	insertUser(t, db, prefix, "member-one", "correct horse")
	insertUser(t, db, prefix, "member-two", "correct horse")
	s := newTestServer(db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "second-admin", "correct horse")

	rec := doAdminRequest(t, s, s.handleListUsers, "GET", "/api/v1/admin/users", cookie, "", "")
	if rec.Code != 200 {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var body listUsersResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode body: %v", err)
	}
	if body.Total != 3 {
		t.Fatalf("Total = %d, want 3 (self + 2 regular users, admin 和 second-admin 之外)", body.Total)
	}
	seen := map[string]bool{}
	for _, u := range body.Items {
		seen[u.Username] = true
	}
	if seen["admin"] {
		t.Error("items 里出现了 admin,普通管理员不应该看到唯一超级管理员账号")
	}
	if !seen["second-admin"] {
		t.Error("items 里缺少 second-admin,普通管理员应该能看到自己")
	}
	if !seen["member-one"] || !seen["member-two"] {
		t.Errorf("items 缺少普通用户,want member-one/member-two 都在, got %+v", body.Items)
	}
}

// TestHandleListUsersSuperAdminSeesEveryone 覆盖同一份切片文档:admin 本人
// 登录时列表行为不变,看到所有账号,含其它管理员——这是决策 4"过滤规则"里
// 明确要保持不变的一半。
func TestHandleListUsersSuperAdminSeesEveryone(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "admin", "correct horse", withAdmin())
	insertUser(t, db, prefix, "second-admin", "correct horse", withAdmin())
	insertUser(t, db, prefix, "member-one", "correct horse")
	s := newTestServer(db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "admin", "correct horse")

	rec := doAdminRequest(t, s, s.handleListUsers, "GET", "/api/v1/admin/users", cookie, "", "")
	if rec.Code != 200 {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var body listUsersResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode body: %v", err)
	}
	if body.Total != 3 {
		t.Fatalf("Total = %d, want 3 (admin 本人不受收紧影响,看到所有账号)", body.Total)
	}
}

// TestHandleAdminOverviewCountsAllUsersRegardlessOfViewer 覆盖决策 2:看板
// 统计口径不收紧,普通管理员和 admin 看到的用户总数一致。用
// newFileTestServer(而不是只挂 Auth 的 newTestServer)是因为
// handleAdminOverview 还要读 Devices/Files/ZoneWrite/UploadCache,见
// TestHandleAdminOverviewAggregatesAcrossServices 同样的写法。
func TestHandleAdminOverviewCountsAllUsersRegardlessOfViewer(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "admin", "correct horse", withAdmin())
	insertUser(t, db, prefix, "second-admin", "correct horse", withAdmin())
	insertUser(t, db, prefix, "member-one", "correct horse")
	s := newFileTestServer(t, db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "second-admin", "correct horse")

	rec := doAdminRequest(t, s, s.handleAdminOverview, "GET", "/api/v1/admin/overview", cookie, "", "")
	if rec.Code != 200 {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var body overviewResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode body: %v", err)
	}
	if body.Users.Total != 3 || body.Users.Active != 3 {
		t.Fatalf("Users = %+v, want Total=3 Active=3 (普通管理员看到的看板统计应该和 admin 一致,不按查看者身份收紧)", body.Users)
	}
}

func TestHandleCreateUserSucceeds(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "admin", "correct horse", withAdmin())
	s := newTestServer(db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "admin", "correct horse")

	rec := doAdminRequest(t, s, s.handleCreateUser, "POST", "/api/v1/admin/users", cookie,
		`{"username":"lucy","password":"at-least-8-chars","isAdmin":false,"mustChangePassword":true}`, "")
	if rec.Code != 201 {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var body adminUserResponse
	json.Unmarshal(rec.Body.Bytes(), &body)
	if body.Username != "lucy" || body.IsAdmin || body.State != auth.StateActive {
		t.Errorf("body = %+v, want username=lucy isAdmin=false state=ACTIVE", body)
	}

	// 用新账号真的能登录,登录成功但响应体标注 mustChangePassword=true
	// (docs/slices/19-web-change-password.md §1:登录不再因为这个原因失败)。
	loginRec := doLogin(t, s, `{"username":"lucy","password":"at-least-8-chars"}`)
	if loginRec.Code != 200 {
		t.Fatalf("login as new user: status = %d, body = %s", loginRec.Code, loginRec.Body.String())
	}
	var loginBody loginResponse
	if err := json.Unmarshal(loginRec.Body.Bytes(), &loginBody); err != nil {
		t.Fatalf("decode login body: %v", err)
	}
	if !loginBody.MustChangePassword {
		t.Errorf("login body = %+v, want mustChangePassword=true", loginBody)
	}
}

func TestHandleCreateUserDuplicateUsername(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "admin", "correct horse", withAdmin())
	s := newTestServer(db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "admin", "correct horse")

	rec := doAdminRequest(t, s, s.handleCreateUser, "POST", "/api/v1/admin/users", cookie,
		`{"username":"admin","password":"at-least-8-chars"}`, "")
	if rec.Code != 409 {
		t.Fatalf("status = %d, want 409, body = %s", rec.Code, rec.Body.String())
	}
	if env := decodeError(t, rec); env.Error.Code != auth.CodeUsernameTaken {
		t.Errorf("code = %s, want %s", env.Error.Code, auth.CodeUsernameTaken)
	}
}

func TestHandleCreateUserInvalidBody(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "admin", "correct horse", withAdmin())
	s := newTestServer(db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "admin", "correct horse")

	cases := []string{
		`{not json`,
		`{"username":"","password":"at-least-8-chars"}`,
		`{"username":"shortpw","password":"short"}`,
	}
	for _, body := range cases {
		rec := doAdminRequest(t, s, s.handleCreateUser, "POST", "/api/v1/admin/users", cookie, body, "")
		if rec.Code != 400 {
			t.Errorf("body=%q: status = %d, want 400", body, rec.Code)
		}
	}
}

func TestHandleCreateUserGrantingAdminRequiresSuperAdmin(t *testing.T) {
	// docs/slices/05-super-admin-protection.md §4 决策 4:新建用户时勾选管理员
	// 只有唯一超级管理员 admin 能做。
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "admin", "correct horse", withAdmin())
	insertUser(t, db, prefix, "second-admin", "correct horse", withAdmin())
	s := newTestServer(db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "second-admin", "correct horse")

	rec := doAdminRequest(t, s, s.handleCreateUser, "POST", "/api/v1/admin/users", cookie,
		`{"username":"new-admin","password":"at-least-8-chars","isAdmin":true}`, "")
	if rec.Code != 400 {
		t.Fatalf("status = %d, want 400, body = %s", rec.Code, rec.Body.String())
	}
	if env := decodeError(t, rec); env.Error.Code != auth.CodeCannotGrantAdmin {
		t.Errorf("code = %s, want %s", env.Error.Code, auth.CodeCannotGrantAdmin)
	}
}

func TestHandleDisableAndEnableUser(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "admin", "correct horse", withAdmin())
	insertUser(t, db, prefix, "target", "correct horse")
	s := newTestServer(db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "admin", "correct horse")
	targetID := idOf(t, db, prefix, "target").String()

	rec := doAdminRequest(t, s, s.handleDisableUser, "POST", "/api/v1/admin/users/{id}/disable", cookie, "", targetID)
	if rec.Code != 200 {
		t.Fatalf("disable: status = %d, body = %s", rec.Code, rec.Body.String())
	}
	// 被停用之后不能再登录。
	loginRec := doLogin(t, s, `{"username":"target","password":"correct horse"}`)
	if loginRec.Code != 403 {
		t.Fatalf("login after disable: status = %d, want 403", loginRec.Code)
	}

	rec = doAdminRequest(t, s, s.handleEnableUser, "POST", "/api/v1/admin/users/{id}/enable", cookie, "", targetID)
	if rec.Code != 200 {
		t.Fatalf("enable: status = %d, body = %s", rec.Code, rec.Body.String())
	}
	loginRec = doLogin(t, s, `{"username":"target","password":"correct horse"}`)
	if loginRec.Code != 200 {
		t.Fatalf("login after enable: status = %d, want 200", loginRec.Code)
	}
}

func TestHandleDisableUserCannotTargetSelf(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "admin", "correct horse", withAdmin())
	s := newTestServer(db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "admin", "correct horse")
	selfID := idOf(t, db, prefix, "admin").String()

	rec := doAdminRequest(t, s, s.handleDisableUser, "POST", "/api/v1/admin/users/{id}/disable", cookie, "", selfID)
	if rec.Code != 400 {
		t.Fatalf("status = %d, want 400, body = %s", rec.Code, rec.Body.String())
	}
	if env := decodeError(t, rec); env.Error.Code != auth.CodeCannotModifySelf {
		t.Errorf("code = %s, want %s", env.Error.Code, auth.CodeCannotModifySelf)
	}
}

func TestHandleDisableUserUnknownID(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "admin", "correct horse", withAdmin())
	s := newTestServer(db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "admin", "correct horse")

	rec := doAdminRequest(t, s, s.handleDisableUser, "POST", "/api/v1/admin/users/{id}/disable", cookie, "", uuid.New().String())
	if rec.Code != 404 {
		t.Fatalf("status = %d, want 404, body = %s", rec.Code, rec.Body.String())
	}
	if env := decodeError(t, rec); env.Error.Code != auth.CodeUserNotFound {
		t.Errorf("code = %s, want %s", env.Error.Code, auth.CodeUserNotFound)
	}
}

func TestHandleDisableUserCannotTargetSuperAdmin(t *testing.T) {
	// docs/slices/05-super-admin-protection.md §4:其它管理员不能停用唯一
	// 超级管理员 admin。
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "admin", "correct horse", withAdmin())
	insertUser(t, db, prefix, "second-admin", "correct horse", withAdmin())
	s := newTestServer(db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "second-admin", "correct horse")
	adminTargetID := idOf(t, db, prefix, "admin").String()

	rec := doAdminRequest(t, s, s.handleDisableUser, "POST", "/api/v1/admin/users/{id}/disable", cookie, "", adminTargetID)
	if rec.Code != 400 {
		t.Fatalf("status = %d, want 400, body = %s", rec.Code, rec.Body.String())
	}
	if env := decodeError(t, rec); env.Error.Code != auth.CodeCannotModifySuperAdmin {
		t.Errorf("code = %s, want %s", env.Error.Code, auth.CodeCannotModifySuperAdmin)
	}
	_, state, _, _ := readUserFields(t, db, prefix, "admin")
	if state != auth.StateActive {
		t.Errorf("state = %s, want unchanged %s", state, auth.StateActive)
	}
}

func TestHandleDisableUserAdminsCannotOperateEachOther(t *testing.T) {
	// docs/slices/05-super-admin-protection.md §1"决策 2 的修订":管理员之间
	// 互相不能停用/启用对方;admin 本人保留这个权限(决策 3)。
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "admin", "correct horse", withAdmin())
	insertUser(t, db, prefix, "first-admin", "correct horse", withAdmin())
	insertUser(t, db, prefix, "second-admin", "correct horse", withAdmin())
	s := newTestServer(db, prefix, epoch)
	firstAdminTargetID := idOf(t, db, prefix, "first-admin").String()

	peerCookie := loginAndGetCookie(t, s, "second-admin", "correct horse")
	rec := doAdminRequest(t, s, s.handleDisableUser, "POST", "/api/v1/admin/users/{id}/disable", peerCookie, "", firstAdminTargetID)
	if rec.Code != 400 {
		t.Fatalf("status = %d, want 400, body = %s", rec.Code, rec.Body.String())
	}
	if env := decodeError(t, rec); env.Error.Code != auth.CodeCannotModifyAdmin {
		t.Errorf("code = %s, want %s", env.Error.Code, auth.CodeCannotModifyAdmin)
	}

	superCookie := loginAndGetCookie(t, s, "admin", "correct horse")
	rec = doAdminRequest(t, s, s.handleDisableUser, "POST", "/api/v1/admin/users/{id}/disable", superCookie, "", firstAdminTargetID)
	if rec.Code != 200 {
		t.Fatalf("admin disables peer admin: status = %d, body = %s", rec.Code, rec.Body.String())
	}
	_, state, _, _ := readUserFields(t, db, prefix, "first-admin")
	if state != auth.StateDisabled {
		t.Fatalf("state = %s, want %s", state, auth.StateDisabled)
	}

	rec = doAdminRequest(t, s, s.handleEnableUser, "POST", "/api/v1/admin/users/{id}/enable", peerCookie, "", firstAdminTargetID)
	if rec.Code != 400 {
		t.Fatalf("peer admin re-enables: status = %d, want 400, body = %s", rec.Code, rec.Body.String())
	}
	if env := decodeError(t, rec); env.Error.Code != auth.CodeCannotModifyAdmin {
		t.Errorf("code = %s, want %s", env.Error.Code, auth.CodeCannotModifyAdmin)
	}
}

func TestHandleSetUserRole(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "admin", "correct horse", withAdmin())
	insertUser(t, db, prefix, "target", "correct horse")
	s := newTestServer(db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "admin", "correct horse")
	targetID := idOf(t, db, prefix, "target").String()

	rec := doAdminRequest(t, s, s.handleSetUserRole, "POST", "/api/v1/admin/users/{id}/role", cookie, `{"isAdmin":true}`, targetID)
	if rec.Code != 200 {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	isAdmin, _, _, _ := readUserFields(t, db, prefix, "target")
	if !isAdmin {
		t.Error("target should now be admin")
	}
}

func TestHandleSetUserRoleCannotRevokeSelf(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "admin", "correct horse", withAdmin())
	s := newTestServer(db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "admin", "correct horse")
	selfID := idOf(t, db, prefix, "admin").String()

	rec := doAdminRequest(t, s, s.handleSetUserRole, "POST", "/api/v1/admin/users/{id}/role", cookie, `{"isAdmin":false}`, selfID)
	if rec.Code != 400 {
		t.Fatalf("status = %d, want 400, body = %s", rec.Code, rec.Body.String())
	}
	if env := decodeError(t, rec); env.Error.Code != auth.CodeCannotModifySelf {
		t.Errorf("code = %s, want %s", env.Error.Code, auth.CodeCannotModifySelf)
	}
}

func TestHandleSetUserRoleCannotTargetSuperAdmin(t *testing.T) {
	// docs/slices/05-super-admin-protection.md §4:其它管理员不能取消唯一
	// 超级管理员 admin 的管理员身份。
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "admin", "correct horse", withAdmin())
	insertUser(t, db, prefix, "second-admin", "correct horse", withAdmin())
	s := newTestServer(db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "second-admin", "correct horse")
	adminTargetID := idOf(t, db, prefix, "admin").String()

	rec := doAdminRequest(t, s, s.handleSetUserRole, "POST", "/api/v1/admin/users/{id}/role", cookie, `{"isAdmin":false}`, adminTargetID)
	if rec.Code != 400 {
		t.Fatalf("status = %d, want 400, body = %s", rec.Code, rec.Body.String())
	}
	if env := decodeError(t, rec); env.Error.Code != auth.CodeCannotModifySuperAdmin {
		t.Errorf("code = %s, want %s", env.Error.Code, auth.CodeCannotModifySuperAdmin)
	}
	isAdmin, _, _, _ := readUserFields(t, db, prefix, "admin")
	if !isAdmin {
		t.Error("isAdmin = false, want unchanged true")
	}
}

func TestHandleSetUserRoleAdminsCannotRevokeEachOther(t *testing.T) {
	// docs/slices/05-super-admin-protection.md §1"决策 2 的修订":管理员之间
	// 不能互相取消管理员身份;admin 本人保留这个权限(决策 3)。
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "admin", "correct horse", withAdmin())
	insertUser(t, db, prefix, "first-admin", "correct horse", withAdmin())
	insertUser(t, db, prefix, "second-admin", "correct horse", withAdmin())
	s := newTestServer(db, prefix, epoch)
	firstAdminTargetID := idOf(t, db, prefix, "first-admin").String()

	peerCookie := loginAndGetCookie(t, s, "second-admin", "correct horse")
	rec := doAdminRequest(t, s, s.handleSetUserRole, "POST", "/api/v1/admin/users/{id}/role", peerCookie, `{"isAdmin":false}`, firstAdminTargetID)
	if rec.Code != 400 {
		t.Fatalf("status = %d, want 400, body = %s", rec.Code, rec.Body.String())
	}
	if env := decodeError(t, rec); env.Error.Code != auth.CodeCannotModifyAdmin {
		t.Errorf("code = %s, want %s", env.Error.Code, auth.CodeCannotModifyAdmin)
	}

	superCookie := loginAndGetCookie(t, s, "admin", "correct horse")
	rec = doAdminRequest(t, s, s.handleSetUserRole, "POST", "/api/v1/admin/users/{id}/role", superCookie, `{"isAdmin":false}`, firstAdminTargetID)
	if rec.Code != 200 {
		t.Fatalf("admin revokes peer admin: status = %d, body = %s", rec.Code, rec.Body.String())
	}
	isAdmin, _, _, _ := readUserFields(t, db, prefix, "first-admin")
	if isAdmin {
		t.Error("isAdmin = true, want false after admin revokes it")
	}
}

func TestHandleSetUserRoleGrantingRequiresSuperAdmin(t *testing.T) {
	// docs/slices/05-super-admin-protection.md §4 决策 4:把一个普通用户设为
	// 管理员只有唯一超级管理员 admin 能做。
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "admin", "correct horse", withAdmin())
	insertUser(t, db, prefix, "second-admin", "correct horse", withAdmin())
	insertUser(t, db, prefix, "member", "correct horse")
	s := newTestServer(db, prefix, epoch)
	memberTargetID := idOf(t, db, prefix, "member").String()

	peerCookie := loginAndGetCookie(t, s, "second-admin", "correct horse")
	rec := doAdminRequest(t, s, s.handleSetUserRole, "POST", "/api/v1/admin/users/{id}/role", peerCookie, `{"isAdmin":true}`, memberTargetID)
	if rec.Code != 400 {
		t.Fatalf("status = %d, want 400, body = %s", rec.Code, rec.Body.String())
	}
	if env := decodeError(t, rec); env.Error.Code != auth.CodeCannotGrantAdmin {
		t.Errorf("code = %s, want %s", env.Error.Code, auth.CodeCannotGrantAdmin)
	}

	superCookie := loginAndGetCookie(t, s, "admin", "correct horse")
	rec = doAdminRequest(t, s, s.handleSetUserRole, "POST", "/api/v1/admin/users/{id}/role", superCookie, `{"isAdmin":true}`, memberTargetID)
	if rec.Code != 200 {
		t.Fatalf("admin grants: status = %d, body = %s", rec.Code, rec.Body.String())
	}
	isAdmin, _, _, _ := readUserFields(t, db, prefix, "member")
	if !isAdmin {
		t.Error("isAdmin = false, want true after admin grants it")
	}
}

func TestHandleResetPasswordReturnsAWorkingPassword(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "admin", "correct horse", withAdmin())
	insertUser(t, db, prefix, "target", "old-password")
	s := newTestServer(db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "admin", "correct horse")
	targetID := idOf(t, db, prefix, "target").String()

	rec := doAdminRequest(t, s, s.handleResetPassword, "POST", "/api/v1/admin/users/{id}/reset-password", cookie, "", targetID)
	if rec.Code != 200 {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var body resetPasswordResponse
	json.Unmarshal(rec.Body.Bytes(), &body)
	if body.Password == "" {
		t.Fatal("response password is empty")
	}

	// 用新密码登录应该成功,但响应体标注 mustChangePassword=true——登录本身
	// 不再因为这个原因失败(docs/slices/19-web-change-password.md §1,修复
	// 此前"改完密码永久登不进去"的死锁)。
	loginRec := doLogin(t, s, `{"username":"target","password":"`+body.Password+`"}`)
	if loginRec.Code != 200 {
		t.Fatalf("login with new password: status = %d, body = %s", loginRec.Code, loginRec.Body.String())
	}
	var loginBody loginResponse
	json.Unmarshal(loginRec.Body.Bytes(), &loginBody)
	if !loginBody.MustChangePassword {
		t.Errorf("login body = %+v, want mustChangePassword=true", loginBody)
	}
	targetCookie := loginRec.Result().Cookies()[0]

	// 在改密之前,受保护接口一律 403 PASSWORD_RESET_REQUIRED——即便 target
	// 不是管理员,requireAdmin 也是先检查 MustChangePassword 才轮到
	// is_admin,所以拿到的不是 FORBIDDEN(§4 确认的检查顺序)。
	blockedRec := doAdminRequest(t, s, s.handleListUsers, "GET", "/api/v1/admin/users", targetCookie, "", "")
	if blockedRec.Code != 403 {
		t.Fatalf("blocked request: status = %d, body = %s", blockedRec.Code, blockedRec.Body.String())
	}
	if env := decodeError(t, blockedRec); env.Error.Code != auth.CodePasswordResetRequired {
		t.Errorf("blocked code = %s, want %s", env.Error.Code, auth.CodePasswordResetRequired)
	}

	// 旧密码不再有效。
	oldLoginRec := doLogin(t, s, `{"username":"target","password":"old-password"}`)
	if oldLoginRec.Code != 401 {
		t.Fatalf("login with old password: status = %d, want 401", oldLoginRec.Code)
	}
}

func TestHandleResetPasswordCannotTargetSuperAdmin(t *testing.T) {
	// docs/slices/05-super-admin-protection.md §4:其它管理员不能给唯一超级
	// 管理员 admin 重置密码;admin 给自己重置密码不受影响。
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "admin", "correct horse", withAdmin())
	insertUser(t, db, prefix, "second-admin", "correct horse", withAdmin())
	s := newTestServer(db, prefix, epoch)
	_, _, _, originalHash := readUserFields(t, db, prefix, "admin")
	adminTargetID := idOf(t, db, prefix, "admin").String()

	cookie := loginAndGetCookie(t, s, "second-admin", "correct horse")
	rec := doAdminRequest(t, s, s.handleResetPassword, "POST", "/api/v1/admin/users/{id}/reset-password", cookie, "", adminTargetID)
	if rec.Code != 400 {
		t.Fatalf("status = %d, want 400, body = %s", rec.Code, rec.Body.String())
	}
	if env := decodeError(t, rec); env.Error.Code != auth.CodeCannotModifySuperAdmin {
		t.Errorf("code = %s, want %s", env.Error.Code, auth.CodeCannotModifySuperAdmin)
	}
	_, _, _, hash := readUserFields(t, db, prefix, "admin")
	if hash != originalHash {
		t.Error("password_hash changed, want unchanged")
	}

	selfCookie := loginAndGetCookie(t, s, "admin", "correct horse")
	selfRec := doAdminRequest(t, s, s.handleResetPassword, "POST", "/api/v1/admin/users/{id}/reset-password", selfCookie, "", adminTargetID)
	if selfRec.Code != 200 {
		t.Fatalf("admin resets own password: status = %d, body = %s", selfRec.Code, selfRec.Body.String())
	}
}

func TestHandleResetPasswordAdminsCannotResetEachOther(t *testing.T) {
	// docs/slices/05-super-admin-protection.md §1"决策 2 的修订":管理员之间
	// 不能互相重置密码;admin 本人保留这个权限(决策 3)。
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "admin", "correct horse", withAdmin())
	insertUser(t, db, prefix, "first-admin", "correct horse", withAdmin())
	insertUser(t, db, prefix, "second-admin", "correct horse", withAdmin())
	s := newTestServer(db, prefix, epoch)
	_, _, _, originalHash := readUserFields(t, db, prefix, "first-admin")
	firstAdminTargetID := idOf(t, db, prefix, "first-admin").String()

	peerCookie := loginAndGetCookie(t, s, "second-admin", "correct horse")
	rec := doAdminRequest(t, s, s.handleResetPassword, "POST", "/api/v1/admin/users/{id}/reset-password", peerCookie, "", firstAdminTargetID)
	if rec.Code != 400 {
		t.Fatalf("status = %d, want 400, body = %s", rec.Code, rec.Body.String())
	}
	if env := decodeError(t, rec); env.Error.Code != auth.CodeCannotModifyAdmin {
		t.Errorf("code = %s, want %s", env.Error.Code, auth.CodeCannotModifyAdmin)
	}
	_, _, _, hash := readUserFields(t, db, prefix, "first-admin")
	if hash != originalHash {
		t.Error("password_hash changed, want unchanged")
	}

	superCookie := loginAndGetCookie(t, s, "admin", "correct horse")
	rec = doAdminRequest(t, s, s.handleResetPassword, "POST", "/api/v1/admin/users/{id}/reset-password", superCookie, "", firstAdminTargetID)
	if rec.Code != 200 {
		t.Fatalf("admin resets peer admin: status = %d, body = %s", rec.Code, rec.Body.String())
	}
}

func TestHandleResetPasswordUnknownID(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "admin", "correct horse", withAdmin())
	s := newTestServer(db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "admin", "correct horse")

	rec := doAdminRequest(t, s, s.handleResetPassword, "POST", "/api/v1/admin/users/{id}/reset-password", cookie, "", uuid.New().String())
	if rec.Code != 404 {
		t.Fatalf("status = %d, want 404, body = %s", rec.Code, rec.Body.String())
	}
}

// readLockState 读取本文件解锁测试需要核对的锁定相关列。
func readLockState(t *testing.T, db *database.DB, prefix, username string) (failedCount uint, lockedUntil sql.NullTime) {
	t.Helper()
	err := db.QueryRowContext(testCtx(t), fmt.Sprintf(
		"SELECT failed_login_count, locked_until FROM `%susers` WHERE username = ?", prefix), username,
	).Scan(&failedCount, &lockedUntil)
	if err != nil {
		t.Fatalf("read lock state for %s: %v", username, err)
	}
	return failedCount, lockedUntil
}

func TestHandleUnlockUserClearsLockAndAllowsLogin(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "admin", "correct horse", withAdmin())
	insertUser(t, db, prefix, "target", "correct horse", withFailedCount(5))
	setLockedUntil(t, db, prefix, "target", epoch.Add(10*time.Minute))
	s := newTestServer(db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "admin", "correct horse")
	targetID := idOf(t, db, prefix, "target").String()

	// 解锁前:锁定中的账号即使密码正确也被拒绝。
	lockedLoginRec := doLogin(t, s, `{"username":"target","password":"correct horse"}`)
	if env := decodeError(t, lockedLoginRec); env.Error.Code != auth.CodeAccountLocked {
		t.Fatalf("login before unlock: code = %s, want %s", env.Error.Code, auth.CodeAccountLocked)
	}

	rec := doAdminRequest(t, s, s.handleUnlockUser, "POST", "/api/v1/admin/users/{id}/unlock", cookie, "", targetID)
	if rec.Code != 200 {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	failedCount, lockedUntil := readLockState(t, db, prefix, "target")
	if failedCount != 0 {
		t.Errorf("failed_login_count = %d, want 0", failedCount)
	}
	if lockedUntil.Valid {
		t.Errorf("locked_until = %v, want NULL", lockedUntil.Time)
	}

	// 解锁后:同一个正确密码应该能登录成功。
	loginRec := doLogin(t, s, `{"username":"target","password":"correct horse"}`)
	if loginRec.Code != 200 {
		t.Fatalf("login after unlock: status = %d, body = %s", loginRec.Code, loginRec.Body.String())
	}
}

func TestHandleUnlockUserAlreadyUnlockedIsIdempotent(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "admin", "correct horse", withAdmin())
	insertUser(t, db, prefix, "target", "correct horse")
	s := newTestServer(db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "admin", "correct horse")
	targetID := idOf(t, db, prefix, "target").String()

	rec := doAdminRequest(t, s, s.handleUnlockUser, "POST", "/api/v1/admin/users/{id}/unlock", cookie, "", targetID)
	if rec.Code != 200 {
		t.Fatalf("status = %d, want 200 (idempotent), body = %s", rec.Code, rec.Body.String())
	}
}

func TestHandleUnlockUserCannotTargetSuperAdmin(t *testing.T) {
	// docs/slices/05-super-admin-protection.md §4 的管辖权规则同样适用于解锁
	// (docs/slices/12-admin-unlock.md §1 决策 3):其它管理员不能解锁唯一超级
	// 管理员 admin。
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "admin", "correct horse", withAdmin(), withFailedCount(5))
	setLockedUntil(t, db, prefix, "admin", epoch.Add(10*time.Minute))
	insertUser(t, db, prefix, "second-admin", "correct horse", withAdmin())
	s := newTestServer(db, prefix, epoch)
	adminTargetID := idOf(t, db, prefix, "admin").String()

	cookie := loginAndGetCookie(t, s, "second-admin", "correct horse")
	rec := doAdminRequest(t, s, s.handleUnlockUser, "POST", "/api/v1/admin/users/{id}/unlock", cookie, "", adminTargetID)
	if rec.Code != 400 {
		t.Fatalf("status = %d, want 400, body = %s", rec.Code, rec.Body.String())
	}
	if env := decodeError(t, rec); env.Error.Code != auth.CodeCannotModifySuperAdmin {
		t.Errorf("code = %s, want %s", env.Error.Code, auth.CodeCannotModifySuperAdmin)
	}
	failedCount, lockedUntil := readLockState(t, db, prefix, "admin")
	if failedCount != 5 || !lockedUntil.Valid {
		t.Error("admin's lock state changed, want unchanged")
	}
}

func TestHandleUnlockUserSuperAdminCanUnlockSelfViaExistingSession(t *testing.T) {
	// docs/slices/12-admin-unlock.md §1 决策 3 的澄清:锁定只挡"新的登录尝试",
	// 不会使已建立的会话失效。这里先让 admin 正常登录拿到会话,再模拟它被
	// 别处的暴力破解锁定,验证它仍能用这个已有会话给自己解锁。
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "admin", "correct horse", withAdmin())
	s := newTestServer(db, prefix, epoch)
	adminCookie := loginAndGetCookie(t, s, "admin", "correct horse")
	adminTargetID := idOf(t, db, prefix, "admin").String()

	if _, err := db.ExecContext(testCtx(t), fmt.Sprintf(
		"UPDATE `%susers` SET failed_login_count = 5 WHERE username = 'admin'", prefix)); err != nil {
		t.Fatalf("simulate concurrent lockout: %v", err)
	}
	setLockedUntil(t, db, prefix, "admin", epoch.Add(10*time.Minute))

	rec := doAdminRequest(t, s, s.handleUnlockUser, "POST", "/api/v1/admin/users/{id}/unlock", adminCookie, "", adminTargetID)
	if rec.Code != 200 {
		t.Fatalf("admin unlocks self via existing session: status = %d, body = %s", rec.Code, rec.Body.String())
	}
	failedCount, lockedUntil := readLockState(t, db, prefix, "admin")
	if failedCount != 0 || lockedUntil.Valid {
		t.Error("admin not unlocked")
	}
}

func TestHandleUnlockUserAdminsCannotUnlockEachOther(t *testing.T) {
	// docs/slices/05-super-admin-protection.md §1"决策 2 的修订":管理员之间
	// 不能互相解锁;admin 本人保留这个权限(决策 3)。
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "admin", "correct horse", withAdmin())
	insertUser(t, db, prefix, "first-admin", "correct horse", withAdmin(), withFailedCount(5))
	setLockedUntil(t, db, prefix, "first-admin", epoch.Add(10*time.Minute))
	insertUser(t, db, prefix, "second-admin", "correct horse", withAdmin())
	s := newTestServer(db, prefix, epoch)
	firstAdminTargetID := idOf(t, db, prefix, "first-admin").String()

	peerCookie := loginAndGetCookie(t, s, "second-admin", "correct horse")
	rec := doAdminRequest(t, s, s.handleUnlockUser, "POST", "/api/v1/admin/users/{id}/unlock", peerCookie, "", firstAdminTargetID)
	if rec.Code != 400 {
		t.Fatalf("status = %d, want 400, body = %s", rec.Code, rec.Body.String())
	}
	if env := decodeError(t, rec); env.Error.Code != auth.CodeCannotModifyAdmin {
		t.Errorf("code = %s, want %s", env.Error.Code, auth.CodeCannotModifyAdmin)
	}

	superCookie := loginAndGetCookie(t, s, "admin", "correct horse")
	rec = doAdminRequest(t, s, s.handleUnlockUser, "POST", "/api/v1/admin/users/{id}/unlock", superCookie, "", firstAdminTargetID)
	if rec.Code != 200 {
		t.Fatalf("admin unlocks peer admin: status = %d, body = %s", rec.Code, rec.Body.String())
	}
}

func TestHandleUnlockUserUnknownID(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "admin", "correct horse", withAdmin())
	s := newTestServer(db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "admin", "correct horse")

	rec := doAdminRequest(t, s, s.handleUnlockUser, "POST", "/api/v1/admin/users/{id}/unlock", cookie, "", uuid.New().String())
	if rec.Code != 404 {
		t.Fatalf("status = %d, want 404, body = %s", rec.Code, rec.Body.String())
	}
}

func TestAdminRoutesAreRegisteredOnTheRealMux(t *testing.T) {
	// 除了直接调用 handler 的单元测试,单独确认路由确实挂在 NewMux 返回的
	// mux 上,{id} 通配符解析正确——这一点直接调用 handler 加 SetPathValue
	// 测不到,必须走真实的 ServeMux.ServeHTTP。
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "admin", "correct horse", withAdmin())
	insertUser(t, db, prefix, "target", "correct horse")
	svc := &auth.Service{
		DB:            db,
		UsersTable:    prefix + "users",
		SessionsTable: prefix + "sessions",
		Now:           func() time.Time { return epoch },
	}
	mux := NewMux(svc, &devices.Service{DB: db, DevicesTable: prefix + "devices"}, &files.Service{}, &uploadcache.Service{}, &zonewrite.Service{}, &messages.Service{}, &s3.Service{}, &s3sync.Service{}, false)

	loginReq := httptest.NewRequest("POST", "/api/v1/auth/login", strings.NewReader(`{"username":"admin","password":"correct horse"}`))
	loginRec := httptest.NewRecorder()
	mux.ServeHTTP(loginRec, loginReq)
	if loginRec.Code != 200 {
		t.Fatalf("login: status = %d, body = %s", loginRec.Code, loginRec.Body.String())
	}
	cookie := loginRec.Result().Cookies()[0]

	targetID := idOf(t, db, prefix, "target").String()
	req := httptest.NewRequest("POST", "/api/v1/admin/users/"+targetID+"/disable", nil)
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("disable via real mux: status = %d, body = %s", rec.Code, rec.Body.String())
	}
	_, state, _, _ := readUserFields(t, db, prefix, "target")
	if state != auth.StateDisabled {
		t.Errorf("state = %s, want %s", state, auth.StateDisabled)
	}

	setLockedUntil(t, db, prefix, "target", epoch.Add(10*time.Minute))
	unlockReq := httptest.NewRequest("POST", "/api/v1/admin/users/"+targetID+"/unlock", nil)
	unlockReq.AddCookie(cookie)
	unlockRec := httptest.NewRecorder()
	mux.ServeHTTP(unlockRec, unlockReq)
	if unlockRec.Code != 200 {
		t.Fatalf("unlock via real mux: status = %d, body = %s", unlockRec.Code, unlockRec.Body.String())
	}
	_, lockedUntil := readLockState(t, db, prefix, "target")
	if lockedUntil.Valid {
		t.Errorf("locked_until = %v, want NULL after unlock via real mux", lockedUntil.Time)
	}
}

func TestHandleRunGCRequiresAdmin(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "user", "correct horse")
	s := newTestServer(db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "user", "correct horse")

	rec := doAdminRequest(t, s, s.handleRunGC, "POST", "/api/v1/admin/gc/run", cookie, "", "")
	if rec.Code != 403 {
		t.Fatalf("status = %d, want 403, body = %s", rec.Code, rec.Body.String())
	}
}

// TestHandleRunGCReclaimsAfterFileDeleted 是端到端集成测试:真实走
// POST /api/v1/files/upload → drainQueue(真实写进合成 zonefs)→
// DELETE /api/v1/files/{id} → POST /api/v1/admin/gc/run 这条完整链路,
// 不是直接调用 internal/zonewrite.Service(那一层已经在
// internal/zonewrite/gc_test.go 覆盖过算法本身的各种边界)。这里只需要
// 证明 HTTP 层把这条链路正确串起来。
func TestHandleRunGCReclaimsAfterFileDeleted(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "admin", "correct horse", withAdmin())
	s := newFileTestServer(t, db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "admin", "correct horse")

	uploadRec := doMultipartUpload(t, s, cookie, "", "浅gc.txt", "浅 GC 测试内容")
	if uploadRec.Code != http.StatusAccepted {
		t.Fatalf("upload: status = %d, body = %s", uploadRec.Code, uploadRec.Body.String())
	}
	drainQueue(t, s)
	created := mustFindFileByName(t, s, cookie, "浅gc.txt")

	delRec := doAdminRequest(t, s, s.handleDeleteFile, "DELETE", "/api/v1/files/{id}", cookie, "", created.ID.String())
	if delRec.Code != http.StatusNoContent {
		t.Fatalf("delete: status = %d, body = %s", delRec.Code, delRec.Body.String())
	}
	// 切片 23 起 DELETE 只是软删除、移入回收站,content_id 仍然"被引用"
	// (docs/slices/23-recycle-bin.md §5),GC 不会提前回收;这里清空回收站
	// 补上"彻底删除"这一步,复现内容真正失去引用的场景。
	emptyRec := doAdminRequest(t, s, s.handleEmptyTrash, "POST", "/api/v1/files/trash/empty", cookie, "", "")
	if emptyRec.Code != http.StatusNoContent {
		t.Fatalf("empty trash: status = %d, body = %s", emptyRec.Code, emptyRec.Body.String())
	}

	rec := doAdminRequest(t, s, s.handleRunGC, "POST", "/api/v1/admin/gc/run", cookie, "", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("gc run: status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var body gcRunResponse
	decodeGCStreamResult(t, rec, &body)
	if body.ZonesReclaimed != 1 {
		t.Errorf("zonesReclaimed = %d, want 1", body.ZonesReclaimed)
	}
	if body.BytesReclaimed != uint64(testDeviceZoneSizeBytes) {
		t.Errorf("bytesReclaimed = %d, want %d", body.BytesReclaimed, uint64(testDeviceZoneSizeBytes))
	}

	// 再跑一次:已经回收过的内容不会重复计入。
	again := doAdminRequest(t, s, s.handleRunGC, "POST", "/api/v1/admin/gc/run", cookie, "", "")
	var againBody gcRunResponse
	decodeGCStreamResult(t, again, &againBody)
	if againBody.ZonesReclaimed != 0 {
		t.Errorf("second run zonesReclaimed = %d, want 0", againBody.ZonesReclaimed)
	}
}

// TestHandleRunGCAlreadyRunning 验证 docs/slices/
// 45-gc-execution-progress.md 补充确认的"禁止并发发起 GC":复用
// TestHandleRunGCReclaimsAfterFileDeleted 同一套"上传→删除→清空回收站"
// 设置制造一个真实的 touched zone,直接调用 s.ZoneWrite.RunShallowGC 在
// goroutine 里跑,靠它自己的 onProgress 第一次被调用来确认 beginGC() 已经
// 抢到标记(这一刻它一定持有 mu),这时候通过 HTTP 层再发一次请求应该立刻
// 收到 409,不会挂起等锁。
func TestHandleRunGCAlreadyRunning(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "admin", "correct horse", withAdmin())
	s := newFileTestServer(t, db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "admin", "correct horse")

	uploadRec := doMultipartUpload(t, s, cookie, "", "并发浅gc.txt", "并发浅 GC 测试内容")
	if uploadRec.Code != http.StatusAccepted {
		t.Fatalf("upload: status = %d, body = %s", uploadRec.Code, uploadRec.Body.String())
	}
	drainQueue(t, s)
	created := mustFindFileByName(t, s, cookie, "并发浅gc.txt")
	if delRec := doAdminRequest(t, s, s.handleDeleteFile, "DELETE", "/api/v1/files/{id}", cookie, "", created.ID.String()); delRec.Code != http.StatusNoContent {
		t.Fatalf("delete: status = %d, body = %s", delRec.Code, delRec.Body.String())
	}
	if emptyRec := doAdminRequest(t, s, s.handleEmptyTrash, "POST", "/api/v1/files/trash/empty", cookie, "", ""); emptyRec.Code != http.StatusNoContent {
		t.Fatalf("empty trash: status = %d, body = %s", emptyRec.Code, emptyRec.Body.String())
	}

	started := make(chan struct{})
	release := make(chan struct{})
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		_, _ = s.ZoneWrite.RunShallowGC(context.Background(), func(done, total int) {
			if done == 0 {
				close(started)
				<-release
			}
		})
	}()
	// 必须等后台这次真的跑完(不只是放行 release)才能让测试函数返回——
	// 否则 newFixture 注册的 DB/临时目录清理可能在这个 goroutine 还在用
	// 它们的时候就执行了。
	t.Cleanup(func() {
		close(release)
		<-finished
	})
	<-started

	rec := doAdminRequest(t, s, s.handleRunGC, "POST", "/api/v1/admin/gc/run", cookie, "", "")
	if rec.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409, body = %s", rec.Code, rec.Body.String())
	}
	if env := decodeError(t, rec); env.Error.Code != codeGCAlreadyRunning {
		t.Errorf("error.code = %s, want %s", env.Error.Code, codeGCAlreadyRunning)
	}
}

// TestHandleRunGCStreamsProgressLines 验证 docs/slices/
// 45-gc-execution-progress.md §4 的 NDJSON 行形状:和
// TestHandleRunGCReclaimsAfterFileDeleted 同一套"上传→删除→清空回收站"
// 设置(单个文件独占一个 zone),精确断言流的每一行,不只是最后一行终止行。
func TestHandleRunGCStreamsProgressLines(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "admin", "correct horse", withAdmin())
	s := newFileTestServer(t, db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "admin", "correct horse")

	uploadRec := doMultipartUpload(t, s, cookie, "", "流式浅gc.txt", "流式浅 GC 测试内容")
	if uploadRec.Code != http.StatusAccepted {
		t.Fatalf("upload: status = %d, body = %s", uploadRec.Code, uploadRec.Body.String())
	}
	drainQueue(t, s)
	created := mustFindFileByName(t, s, cookie, "流式浅gc.txt")

	delRec := doAdminRequest(t, s, s.handleDeleteFile, "DELETE", "/api/v1/files/{id}", cookie, "", created.ID.String())
	if delRec.Code != http.StatusNoContent {
		t.Fatalf("delete: status = %d, body = %s", delRec.Code, delRec.Body.String())
	}
	emptyRec := doAdminRequest(t, s, s.handleEmptyTrash, "POST", "/api/v1/files/trash/empty", cookie, "", "")
	if emptyRec.Code != http.StatusNoContent {
		t.Fatalf("empty trash: status = %d, body = %s", emptyRec.Code, emptyRec.Body.String())
	}

	rec := doAdminRequest(t, s, s.handleRunGC, "POST", "/api/v1/admin/gc/run", cookie, "", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("gc run: status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/x-ndjson" {
		t.Errorf("Content-Type = %q, want application/x-ndjson", ct)
	}
	lines := decodeGCStreamLines(t, rec)
	want := []string{
		`{"type":"scanning"}`,
		`{"type":"progress","total":1}`,
		`{"type":"progress","done":1,"total":1}`,
		`{"type":"result","zonesReclaimed":1,"bytesReclaimed":` + strconv.FormatUint(uint64(testDeviceZoneSizeBytes), 10) + `}`,
	}
	if len(lines) != len(want) {
		t.Fatalf("lines = %v, want %v", lines, want)
	}
	for i, w := range want {
		if lines[i] != w {
			t.Errorf("line[%d] = %s, want %s", i, lines[i], w)
		}
	}
}

// TestGCStreamEventsSerializeZeroFieldsExplicitly 是 gcResultEvent/
// gcErrorEvent/deepGCResultEvent 刻意不对 zonesReclaimed/bytesReclaimed/
// reclaimed/failed 用 omitempty 的回归用例(docs/slices/
// 45-gc-execution-progress.md §4):这几个字段合法取零值(比如 touched
// zone 里还有存活内容、一个都没真的被回收),必须显式下发,不能因为是零值
// 就从 JSON 里消失——否则客户端没法把"这一行是零结果的终止行"和"这一行
// 是别的类型"区分开。同时确认 gcProgressEvent/deepGCProgressEvent 的
// done=0 确实按设计被省略(第一条 progress 事件建立分母的正常形态)。
func TestGCStreamEventsSerializeZeroFieldsExplicitly(t *testing.T) {
	cases := []struct {
		name string
		v    any
		want string
	}{
		{"gc result zero", gcResultEvent{Type: "result"}, `{"type":"result","zonesReclaimed":0,"bytesReclaimed":0}`},
		{"gc error zero reclaimed", gcErrorEvent{Type: "error", Code: "GC_FAILED", Message: "boom"}, `{"type":"error","code":"GC_FAILED","message":"boom","zonesReclaimed":0,"bytesReclaimed":0}`},
		{"gc progress first tick omits done", gcProgressEvent{Type: "progress", Done: 0, Total: 3}, `{"type":"progress","total":3}`},
		{"deep gc result zero", deepGCResultEvent{Type: "result"}, `{"type":"result","reclaimed":0,"bytesReclaimed":0,"failed":false}`},
		{"deep gc progress first tick omits done", deepGCProgressEvent{Type: "progress", Done: 0, Total: 5}, `{"type":"progress","total":5}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			b, err := json.Marshal(tc.v)
			if err != nil {
				t.Fatalf("Marshal: %v", err)
			}
			if got := string(b); got != tc.want {
				t.Errorf("got %s, want %s", got, tc.want)
			}
		})
	}
}

func TestHandleRunGCNoWritableDevice(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "admin", "correct horse", withAdmin())
	s := newFileTestServer(t, db, prefix, epoch)
	// newFileTestServer 预先登记好一台 status=ok 的合成设备,删掉它模拟
	// "没有任何已登记设备"。
	if _, err := db.ExecContext(testCtx(t), "DELETE FROM `"+prefix+"devices`"); err != nil {
		t.Fatalf("delete devices: %v", err)
	}
	cookie := loginAndGetCookie(t, s, "admin", "correct horse")

	rec := doAdminRequest(t, s, s.handleRunGC, "POST", "/api/v1/admin/gc/run", cookie, "", "")
	if rec.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409, body = %s", rec.Code, rec.Body.String())
	}
	env := decodeError(t, rec)
	if env.Error.Code != codeNoWritableDevice {
		t.Errorf("error.code = %s, want %s", env.Error.Code, codeNoWritableDevice)
	}
}

func TestHandleZoneUsageRequiresAdmin(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "user", "correct horse")
	s := newTestServer(db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "user", "correct horse")

	rec := doAdminRequest(t, s, s.handleZoneUsage, "GET", "/api/v1/admin/zones/usage", cookie, "", "")
	if rec.Code != 403 {
		t.Fatalf("status = %d, want 403, body = %s", rec.Code, rec.Body.String())
	}
}

// TestHandleZoneUsageReflectsRealZoneState 是端到端集成测试:真实走
// POST /api/v1/files/upload → drainQueue(真实写进合成 zonefs)→
// DELETE /api/v1/files/{id} 之后,GET /api/v1/admin/zones/usage 应该如实
// 反映出"这份内容已经没有存活引用,它落的那个 zone 可回收"。
func TestHandleZoneUsageReflectsRealZoneState(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "admin", "correct horse", withAdmin())
	s := newFileTestServer(t, db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "admin", "correct horse")

	uploadRec := doMultipartUpload(t, s, cookie, "", "zone用量.txt", "zone 用量测试内容")
	if uploadRec.Code != http.StatusAccepted {
		t.Fatalf("upload: status = %d, body = %s", uploadRec.Code, uploadRec.Body.String())
	}
	drainQueue(t, s)
	created := mustFindFileByName(t, s, cookie, "zone用量.txt")

	beforeRec := doAdminRequest(t, s, s.handleZoneUsage, "GET", "/api/v1/admin/zones/usage", cookie, "", "")
	if beforeRec.Code != http.StatusOK {
		t.Fatalf("zone usage before delete: status = %d, body = %s", beforeRec.Code, beforeRec.Body.String())
	}
	var before zoneUsageResponse
	if err := json.Unmarshal(beforeRec.Body.Bytes(), &before); err != nil {
		t.Fatalf("decode zone usage response: %v, body = %s", err, beforeRec.Body.String())
	}
	if !before.Available {
		t.Fatalf("available = false, want true")
	}
	if before.GCInProgress {
		t.Errorf("gcInProgress = true, want false (no GC has been triggered in this test)")
	}
	if before.DevicePath != "/dev/sda" {
		t.Errorf("devicePath = %q, want /dev/sda", before.DevicePath)
	}
	if before.TotalZones != 4 {
		t.Errorf("totalZones = %d, want 4", before.TotalZones)
	}
	if before.IdleZones+before.PartialZones+before.FullZones != before.TotalZones {
		t.Errorf("idle(%d)+partial(%d)+full(%d) != total(%d)", before.IdleZones, before.PartialZones, before.FullZones, before.TotalZones)
	}
	if before.ReclaimableZones != 0 {
		t.Errorf("reclaimableZones = %d, want 0 (file still alive)", before.ReclaimableZones)
	}
	if before.InvalidZones != 0 || before.InvalidBytes != 0 {
		t.Errorf("invalid = (%d, %d), want (0, 0): file still alive", before.InvalidZones, before.InvalidBytes)
	}

	delRec := doAdminRequest(t, s, s.handleDeleteFile, "DELETE", "/api/v1/files/{id}", cookie, "", created.ID.String())
	if delRec.Code != http.StatusNoContent {
		t.Fatalf("delete: status = %d, body = %s", delRec.Code, delRec.Body.String())
	}
	// 软删除只是移入回收站,content_id 仍然"被引用",还不到"可回收"——
	// 清空回收站之后才真正失去引用(docs/slices/23-recycle-bin.md §5)。
	emptyRec := doAdminRequest(t, s, s.handleEmptyTrash, "POST", "/api/v1/files/trash/empty", cookie, "", "")
	if emptyRec.Code != http.StatusNoContent {
		t.Fatalf("empty trash: status = %d, body = %s", emptyRec.Code, emptyRec.Body.String())
	}

	afterRec := doAdminRequest(t, s, s.handleZoneUsage, "GET", "/api/v1/admin/zones/usage", cookie, "", "")
	var after zoneUsageResponse
	if err := json.Unmarshal(afterRec.Body.Bytes(), &after); err != nil {
		t.Fatalf("decode zone usage response: %v, body = %s", err, afterRec.Body.String())
	}
	if after.ReclaimableZones != 1 {
		t.Errorf("reclaimableZones = %d, want 1 (file deleted and purged, zone now reclaimable)", after.ReclaimableZones)
	}
	if after.ReclaimableBytes != uint64(testDeviceZoneSizeBytes) {
		t.Errorf("reclaimableBytes = %d, want %d", after.ReclaimableBytes, uint64(testDeviceZoneSizeBytes))
	}
	// docs/slices/32-zone-invalid-data-visibility.md:ReclaimableZones 是
	// InvalidZones 的子集,但 InvalidBytes 是真实内容字节数,不是整 zone 容量
	// (上传的测试内容远小于一个 zone)。
	if after.InvalidZones != 1 {
		t.Errorf("invalidZones = %d, want 1", after.InvalidZones)
	}
	if after.InvalidBytes == 0 || after.InvalidBytes >= after.ReclaimableBytes {
		t.Errorf("invalidBytes = %d, want >0 and < reclaimableBytes(%d) (真实内容远小于整 zone 容量)", after.InvalidBytes, after.ReclaimableBytes)
	}

	// 只读:GET 请求本身不应该触发任何回收——再跑一次浅 GC 应该仍然真的
	// 回收到这个 zone,证明 zones/usage 没有提前把账本删掉或把 zone Reset。
	gcRec := doAdminRequest(t, s, s.handleRunGC, "POST", "/api/v1/admin/gc/run", cookie, "", "")
	var gcBody gcRunResponse
	decodeGCStreamResult(t, gcRec, &gcBody)
	if gcBody.ZonesReclaimed != 1 {
		t.Errorf("gc zonesReclaimed = %d, want 1 (zones/usage must not have already reclaimed it)", gcBody.ZonesReclaimed)
	}
}

func TestHandleZoneUsageUnavailableWhenNoWritableDevice(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "admin", "correct horse", withAdmin())
	s := newFileTestServer(t, db, prefix, epoch)
	if _, err := db.ExecContext(testCtx(t), "DELETE FROM `"+prefix+"devices`"); err != nil {
		t.Fatalf("delete devices: %v", err)
	}
	cookie := loginAndGetCookie(t, s, "admin", "correct horse")

	rec := doAdminRequest(t, s, s.handleZoneUsage, "GET", "/api/v1/admin/zones/usage", cookie, "", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (unavailable is not an error), body = %s", rec.Code, rec.Body.String())
	}
	// docs/slices/45-gc-execution-progress.md 补充:gcInProgress 是唯一在
	// available=false 时也下发的字段("有没有 GC 在跑"和"有没有可写设备"是
	// 两件独立的事),其余字段仍然保持"不下发全零"。
	if got := rec.Body.String(); got != `{"available":false,"gcInProgress":false}`+"\n" {
		t.Errorf("body = %q, want exactly {\"available\":false,\"gcInProgress\":false} (no other fields)", got)
	}
}

// TestHandleRunGCNowRequiresSuperAdmin 是 docs/slices/17-deep-gc.md §1 决策 6
// 的回归用例:浅 GC 鉴权从 requireAdmin 提升到 requireSuperAdmin 之后,一个
// is_admin=true 但不是唯一超级管理员(用户名不是 admin)的普通管理员不应该
// 再能执行浅 GC——这一点在切片 13 验收时是允许的,本切片刻意改变了它。
func TestHandleRunGCNowRequiresSuperAdmin(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "other-admin", "correct horse", withAdmin())
	s := newFileTestServer(t, db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "other-admin", "correct horse")

	rec := doAdminRequest(t, s, s.handleRunGC, "POST", "/api/v1/admin/gc/run", cookie, "", "")
	if rec.Code != 403 {
		t.Fatalf("status = %d, want 403, body = %s", rec.Code, rec.Body.String())
	}
	if env := decodeError(t, rec); env.Error.Code != auth.CodeForbidden {
		t.Errorf("code = %s, want %s", env.Error.Code, auth.CodeForbidden)
	}
}

func TestHandleDeepGCCandidatesRequiresSuperAdmin(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "other-admin", "correct horse", withAdmin())
	s := newTestServer(db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "other-admin", "correct horse")

	rec := doAdminRequest(t, s, s.handleDeepGCCandidates, "GET", "/api/v1/admin/gc/deep/candidates?threshold=50", cookie, "", "")
	if rec.Code != 403 {
		t.Fatalf("status = %d, want 403, body = %s", rec.Code, rec.Body.String())
	}
	if env := decodeError(t, rec); env.Error.Code != auth.CodeForbidden {
		t.Errorf("code = %s, want %s", env.Error.Code, auth.CodeForbidden)
	}
}

func TestHandleRunDeepGCRequiresSuperAdmin(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "other-admin", "correct horse", withAdmin())
	s := newTestServer(db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "other-admin", "correct horse")

	rec := doAdminRequest(t, s, s.handleRunDeepGC, "POST", "/api/v1/admin/gc/deep/run", cookie, `{"threshold":50,"count":1}`, "")
	if rec.Code != 403 {
		t.Fatalf("status = %d, want 403, body = %s", rec.Code, rec.Body.String())
	}
	if env := decodeError(t, rec); env.Error.Code != auth.CodeForbidden {
		t.Errorf("code = %s, want %s", env.Error.Code, auth.CodeForbidden)
	}
}

// TestHandleDeepGCCandidatesInvalidThreshold/TestHandleRunDeepGCInvalidThresholdAndCount
// 用 newTestServer(ZoneWrite 是 nil)而不是 newFileTestServer:参数校验在
// handler 里发生在触碰 s.ZoneWrite 之前,不需要真的起一台合成设备。
func TestHandleDeepGCCandidatesInvalidThreshold(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "admin", "correct horse", withAdmin())
	s := newTestServer(db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "admin", "correct horse")

	for _, threshold := range []string{"", "0", "100", "abc", "50.5"} {
		rec := doAdminRequest(t, s, s.handleDeepGCCandidates, "GET", "/api/v1/admin/gc/deep/candidates?threshold="+threshold, cookie, "", "")
		if rec.Code != http.StatusBadRequest {
			t.Errorf("threshold=%q: status = %d, want 400, body = %s", threshold, rec.Code, rec.Body.String())
			continue
		}
		if env := decodeError(t, rec); env.Error.Code != codeInvalidThreshold {
			t.Errorf("threshold=%q: code = %s, want %s", threshold, env.Error.Code, codeInvalidThreshold)
		}
	}
}

func TestHandleRunDeepGCInvalidThresholdAndCount(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "admin", "correct horse", withAdmin())
	s := newTestServer(db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "admin", "correct horse")

	cases := []struct {
		body     string
		wantCode string
	}{
		{`{"threshold":0,"count":1}`, codeInvalidThreshold},
		{`{"threshold":100,"count":1}`, codeInvalidThreshold},
		{`{"threshold":50,"count":0}`, codeInvalidCount},
		{`{"threshold":50}`, codeInvalidCount},
		{`{}`, codeInvalidThreshold},
	}
	for _, tc := range cases {
		rec := doAdminRequest(t, s, s.handleRunDeepGC, "POST", "/api/v1/admin/gc/deep/run", cookie, tc.body, "")
		if rec.Code != http.StatusBadRequest {
			t.Errorf("body=%s: status = %d, want 400, body = %s", tc.body, rec.Code, rec.Body.String())
			continue
		}
		if env := decodeError(t, rec); env.Error.Code != tc.wantCode {
			t.Errorf("body=%s: code = %s, want %s", tc.body, env.Error.Code, tc.wantCode)
		}
	}
}

func TestHandleDeepGCCandidatesUnavailableWhenNoWritableDevice(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "admin", "correct horse", withAdmin())
	s := newFileTestServer(t, db, prefix, epoch)
	if _, err := db.ExecContext(testCtx(t), "DELETE FROM `"+prefix+"devices`"); err != nil {
		t.Fatalf("delete devices: %v", err)
	}
	cookie := loginAndGetCookie(t, s, "admin", "correct horse")

	rec := doAdminRequest(t, s, s.handleDeepGCCandidates, "GET", "/api/v1/admin/gc/deep/candidates?threshold=50", cookie, "", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (unavailable is not an error), body = %s", rec.Code, rec.Body.String())
	}
	if got := rec.Body.String(); got != `{"available":false}`+"\n" {
		t.Errorf("body = %q, want exactly {\"available\":false}", got)
	}
}

func TestHandleRunDeepGCNoWritableDevice(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "admin", "correct horse", withAdmin())
	s := newFileTestServer(t, db, prefix, epoch)
	if _, err := db.ExecContext(testCtx(t), "DELETE FROM `"+prefix+"devices`"); err != nil {
		t.Fatalf("delete devices: %v", err)
	}
	cookie := loginAndGetCookie(t, s, "admin", "correct horse")

	rec := doAdminRequest(t, s, s.handleRunDeepGC, "POST", "/api/v1/admin/gc/deep/run", cookie, `{"threshold":50,"count":1}`, "")
	if rec.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409, body = %s", rec.Code, rec.Body.String())
	}
	if env := decodeError(t, rec); env.Error.Code != codeNoWritableDevice {
		t.Errorf("error.code = %s, want %s", env.Error.Code, codeNoWritableDevice)
	}
}

// TestHandleDeepGCEndToEndMigratesLiveContentAndPreservesDownload 是端到端
// 集成测试:真实走 POST /api/v1/files/upload → drainQueue → GET
// .../gc/deep/candidates → POST .../gc/deep/run 这条完整链路。把设备
// zone_size_bytes 改小到 4096(和页对齐大小相同),一次真实小文件上传后 zone
// 的物理文件大小就正好等于 zoneSizeBytes(alignUp 补零撑满),不需要另外
// 构造"已写满"。上传的内容全程存活(不删除),深 GC 应该把它迁移到另一个
// zone 而不是删除,迁移后文件应该仍然能正常下载、内容不变——证明 HTTP 层
// 把候选查询/执行这条链路和真实的迁移算法正确串起来了。
func TestHandleDeepGCEndToEndMigratesLiveContentAndPreservesDownload(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "admin", "correct horse", withAdmin())
	s := newFileTestServer(t, db, prefix, epoch)
	if _, err := db.ExecContext(testCtx(t), "UPDATE `"+prefix+"devices` SET zone_size_bytes = 4096"); err != nil {
		t.Fatalf("shrink zone_size_bytes: %v", err)
	}
	cookie := loginAndGetCookie(t, s, "admin", "correct horse")

	const content = "深 GC 端到端测试内容"
	uploadRec := doMultipartUpload(t, s, cookie, "", "deepgc.txt", content)
	if uploadRec.Code != http.StatusAccepted {
		t.Fatalf("upload: status = %d, body = %s", uploadRec.Code, uploadRec.Body.String())
	}
	drainQueue(t, s)
	created := mustFindFileByName(t, s, cookie, "deepgc.txt")

	candRec := doAdminRequest(t, s, s.handleDeepGCCandidates, "GET", "/api/v1/admin/gc/deep/candidates?threshold=99", cookie, "", "")
	if candRec.Code != http.StatusOK {
		t.Fatalf("candidates: status = %d, body = %s", candRec.Code, candRec.Body.String())
	}
	var cand deepGCCandidatesResponse
	if err := json.Unmarshal(candRec.Body.Bytes(), &cand); err != nil {
		t.Fatalf("decode candidates: %v, body = %s", err, candRec.Body.String())
	}
	if !cand.Available {
		t.Fatalf("available = false, want true")
	}
	if cand.CandidateZones != 1 {
		t.Fatalf("candidateZones = %d, want 1 (single small upload fills+dominates one 4096-byte zone)", cand.CandidateZones)
	}
	if cand.EstimatedBytes != 4096 {
		t.Errorf("estimatedBytes = %d, want 4096", cand.EstimatedBytes)
	}

	runRec := doAdminRequest(t, s, s.handleRunDeepGC, "POST", "/api/v1/admin/gc/deep/run", cookie, `{"threshold":99,"count":10}`, "")
	if runRec.Code != http.StatusOK {
		t.Fatalf("run: status = %d, body = %s", runRec.Code, runRec.Body.String())
	}
	if ct := runRec.Header().Get("Content-Type"); ct != "application/x-ndjson" {
		t.Errorf("Content-Type = %q, want application/x-ndjson", ct)
	}
	// docs/slices/45-gc-execution-progress.md §4:total 是服务端算出的实际
	// 候选数(这里是 1),不是请求里的 count(10)——请求参数和响应分母不是
	// 同一个数字,这是流式协议的关键契约点,单独断言原始行验证。
	wantLines := []string{
		`{"type":"progress","total":1}`,
		`{"type":"progress","done":1,"total":1}`,
		`{"type":"result","reclaimed":1,"bytesReclaimed":4096,"failed":false}`,
	}
	gotLines := decodeGCStreamLines(t, runRec)
	if len(gotLines) != len(wantLines) {
		t.Fatalf("lines = %v, want %v", gotLines, wantLines)
	}
	for i, w := range wantLines {
		if gotLines[i] != w {
			t.Errorf("line[%d] = %s, want %s", i, gotLines[i], w)
		}
	}

	var run deepGCRunResponse
	decodeGCStreamResult(t, runRec, &run)
	if run.Failed {
		t.Fatalf("run.Failed = true, errorMessage = %s", run.ErrorMessage)
	}
	if run.Reclaimed != 1 {
		t.Errorf("reclaimed = %d, want 1", run.Reclaimed)
	}
	if run.BytesReclaimed != 4096 {
		t.Errorf("bytesReclaimed = %d, want 4096", run.BytesReclaimed)
	}

	downloadRec := doAdminRequest(t, s, s.handleDownloadFile, "GET", "/api/v1/files/{id}/content", cookie, "", created.ID.String())
	if downloadRec.Code != http.StatusOK {
		t.Fatalf("download after migration: status = %d, body = %s", downloadRec.Code, downloadRec.Body.String())
	}
	if got := downloadRec.Body.String(); got != content {
		t.Errorf("downloaded content = %q, want %q (must survive migration byte-for-byte)", got, content)
	}
}

// TestHandleRunDeepGCAlreadyRunning 是 TestHandleRunGCAlreadyRunning 的深
// GC 版本(docs/slices/45-gc-execution-progress.md 补充确认):复用上面
// TestHandleDeepGCEndToEndMigratesLiveContentAndPreservesDownload 同一套
// "缩小 zone_size_bytes 到 4096 + 一次小文件上传"设置制造一个真实候选,
// 靠 onProgress 第一次被调用确认 beginGC() 已经抢到标记,这时候通过 HTTP
// 层再发一次执行请求应该立刻收到 409,不会挂起等锁。
func TestHandleRunDeepGCAlreadyRunning(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "admin", "correct horse", withAdmin())
	s := newFileTestServer(t, db, prefix, epoch)
	if _, err := db.ExecContext(testCtx(t), "UPDATE `"+prefix+"devices` SET zone_size_bytes = 4096"); err != nil {
		t.Fatalf("shrink zone_size_bytes: %v", err)
	}
	cookie := loginAndGetCookie(t, s, "admin", "correct horse")

	uploadRec := doMultipartUpload(t, s, cookie, "", "并发深gc.txt", "并发深 GC 测试内容")
	if uploadRec.Code != http.StatusAccepted {
		t.Fatalf("upload: status = %d, body = %s", uploadRec.Code, uploadRec.Body.String())
	}
	drainQueue(t, s)

	started := make(chan struct{})
	release := make(chan struct{})
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		_, _ = s.ZoneWrite.RunDeepGC(context.Background(), 99, 10, func(done, total int) {
			if done == 0 {
				close(started)
				<-release
			}
		})
	}()
	t.Cleanup(func() {
		close(release)
		<-finished
	})
	<-started

	rec := doAdminRequest(t, s, s.handleRunDeepGC, "POST", "/api/v1/admin/gc/deep/run", cookie, `{"threshold":99,"count":10}`, "")
	if rec.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409, body = %s", rec.Code, rec.Body.String())
	}
	if env := decodeError(t, rec); env.Error.Code != codeGCAlreadyRunning {
		t.Errorf("error.code = %s, want %s", env.Error.Code, codeGCAlreadyRunning)
	}
}
