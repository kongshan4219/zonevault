package httpapi

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"zonevault/internal/auth"
)

// readUserFields/idOf 是这个文件本地的小 helper;internal/auth/admin_test.go
// 里有同名的 helper,但那是另一个包,不能跨包复用未导出的函数。
func readUserFields(t *testing.T, db *sql.DB, prefix, username string) (isAdmin bool, state string, mustChange bool, passwordHash string) {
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

func idOf(t *testing.T, db *sql.DB, prefix, username string) uint64 {
	t.Helper()
	var id uint64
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

	// 用新账号真的能登录,且因为 mustChangePassword=true 返回改密要求。
	loginRec := doLogin(t, s, `{"username":"lucy","password":"at-least-8-chars"}`)
	if loginRec.Code != 403 {
		t.Fatalf("login as new user: status = %d, body = %s", loginRec.Code, loginRec.Body.String())
	}
	if env := decodeError(t, loginRec); env.Error.Code != auth.CodePasswordResetRequired {
		t.Errorf("login code = %s, want %s", env.Error.Code, auth.CodePasswordResetRequired)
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

func TestHandleDisableAndEnableUser(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "admin", "correct horse", withAdmin())
	insertUser(t, db, prefix, "target", "correct horse")
	s := newTestServer(db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "admin", "correct horse")
	targetID := strconv.FormatUint(idOf(t, db, prefix, "target"), 10)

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
	selfID := strconv.FormatUint(idOf(t, db, prefix, "admin"), 10)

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

	rec := doAdminRequest(t, s, s.handleDisableUser, "POST", "/api/v1/admin/users/{id}/disable", cookie, "", "999999")
	if rec.Code != 404 {
		t.Fatalf("status = %d, want 404, body = %s", rec.Code, rec.Body.String())
	}
	if env := decodeError(t, rec); env.Error.Code != auth.CodeUserNotFound {
		t.Errorf("code = %s, want %s", env.Error.Code, auth.CodeUserNotFound)
	}
}

func TestHandleSetUserRole(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "admin", "correct horse", withAdmin())
	insertUser(t, db, prefix, "target", "correct horse")
	s := newTestServer(db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "admin", "correct horse")
	targetID := strconv.FormatUint(idOf(t, db, prefix, "target"), 10)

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
	selfID := strconv.FormatUint(idOf(t, db, prefix, "admin"), 10)

	rec := doAdminRequest(t, s, s.handleSetUserRole, "POST", "/api/v1/admin/users/{id}/role", cookie, `{"isAdmin":false}`, selfID)
	if rec.Code != 400 {
		t.Fatalf("status = %d, want 400, body = %s", rec.Code, rec.Body.String())
	}
	if env := decodeError(t, rec); env.Error.Code != auth.CodeCannotModifySelf {
		t.Errorf("code = %s, want %s", env.Error.Code, auth.CodeCannotModifySelf)
	}
}

func TestHandleResetPasswordReturnsAWorkingPassword(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "admin", "correct horse", withAdmin())
	insertUser(t, db, prefix, "target", "old-password")
	s := newTestServer(db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "admin", "correct horse")
	targetID := strconv.FormatUint(idOf(t, db, prefix, "target"), 10)

	rec := doAdminRequest(t, s, s.handleResetPassword, "POST", "/api/v1/admin/users/{id}/reset-password", cookie, "", targetID)
	if rec.Code != 200 {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var body resetPasswordResponse
	json.Unmarshal(rec.Body.Bytes(), &body)
	if body.Password == "" {
		t.Fatal("response password is empty")
	}

	// 用新密码登录应该要求先改密(mustChangePassword 被强制置 true)。
	loginRec := doLogin(t, s, `{"username":"target","password":"`+body.Password+`"}`)
	if loginRec.Code != 403 {
		t.Fatalf("login with new password: status = %d, body = %s", loginRec.Code, loginRec.Body.String())
	}
	if env := decodeError(t, loginRec); env.Error.Code != auth.CodePasswordResetRequired {
		t.Errorf("code = %s, want %s", env.Error.Code, auth.CodePasswordResetRequired)
	}

	// 旧密码不再有效。
	oldLoginRec := doLogin(t, s, `{"username":"target","password":"old-password"}`)
	if oldLoginRec.Code != 401 {
		t.Fatalf("login with old password: status = %d, want 401", oldLoginRec.Code)
	}
}

func TestHandleResetPasswordUnknownID(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "admin", "correct horse", withAdmin())
	s := newTestServer(db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "admin", "correct horse")

	rec := doAdminRequest(t, s, s.handleResetPassword, "POST", "/api/v1/admin/users/{id}/reset-password", cookie, "", "999999")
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
	mux := NewMux(svc)

	loginReq := httptest.NewRequest("POST", "/api/v1/auth/login", strings.NewReader(`{"username":"admin","password":"correct horse"}`))
	loginRec := httptest.NewRecorder()
	mux.ServeHTTP(loginRec, loginReq)
	if loginRec.Code != 200 {
		t.Fatalf("login: status = %d, body = %s", loginRec.Code, loginRec.Body.String())
	}
	cookie := loginRec.Result().Cookies()[0]

	targetID := strconv.FormatUint(idOf(t, db, prefix, "target"), 10)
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
}
