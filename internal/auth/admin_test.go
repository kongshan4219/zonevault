package auth

import (
	"database/sql"
	"fmt"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"
)

// readUserFields 读取本文件测试需要核对的额外列;auth_test.go 的 userRow 只
// 覆盖登录流程关心的那几列,这里另开一个查询而不是改那个共享 helper。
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

func TestListUsersReturnsAllByDefaultOrderedByCreatedAt(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, seedUser{Username: "admin", Password: "x", IsAdmin: true})
	insertUser(t, db, prefix, seedUser{Username: "ops", Password: "x"})
	svc := newService(db, prefix, epoch)

	result, adminErr := svc.ListUsers(testCtx(t), ListUsersParams{})
	if adminErr != nil {
		t.Fatalf("ListUsers: %v", adminErr)
	}
	if result.Total != 2 {
		t.Fatalf("Total = %d, want 2", result.Total)
	}
	if len(result.Items) != 2 || result.Items[0].Username != "admin" || result.Items[1].Username != "ops" {
		t.Fatalf("Items = %+v, want [admin, ops] in insertion order", result.Items)
	}
}

func TestListUsersFiltersByUsernameSubstring(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, seedUser{Username: "admin", Password: "x"})
	insertUser(t, db, prefix, seedUser{Username: "reviewer", Password: "x"})
	svc := newService(db, prefix, epoch)

	result, adminErr := svc.ListUsers(testCtx(t), ListUsersParams{Query: "vie"})
	if adminErr != nil {
		t.Fatalf("ListUsers: %v", adminErr)
	}
	if result.Total != 1 || result.Items[0].Username != "reviewer" {
		t.Fatalf("Items = %+v, want just [reviewer]", result.Items)
	}
}

func TestListUsersFiltersByStatus(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, seedUser{Username: "active-user", Password: "x"})
	insertUser(t, db, prefix, seedUser{Username: "disabled-user", Password: "x", State: StateDisabled})
	until := epoch.Add(10 * time.Minute)
	insertUser(t, db, prefix, seedUser{Username: "locked-user", Password: "x", FailedLoginCount: 5, LockedUntil: &until})
	svc := newService(db, prefix, epoch)

	cases := []struct {
		status string
		want   []string
	}{
		{"active", []string{"active-user"}},
		{"disabled", []string{"disabled-user"}},
		{"locked", []string{"locked-user"}},
	}
	for _, tc := range cases {
		result, adminErr := svc.ListUsers(testCtx(t), ListUsersParams{Status: tc.status})
		if adminErr != nil {
			t.Fatalf("ListUsers(status=%s): %v", tc.status, adminErr)
		}
		if len(result.Items) != len(tc.want) {
			t.Fatalf("status=%s: Items = %+v, want %v", tc.status, result.Items, tc.want)
		}
		for i, u := range result.Items {
			if u.Username != tc.want[i] {
				t.Errorf("status=%s: Items[%d].Username = %q, want %q", tc.status, i, u.Username, tc.want[i])
			}
		}
	}
}

func TestListUsersLockedIsDerivedFromNow(t *testing.T) {
	db, prefix := newFixture(t)
	until := epoch.Add(10 * time.Minute)
	insertUser(t, db, prefix, seedUser{Username: "someone", Password: "x", FailedLoginCount: 5, LockedUntil: &until})

	// Now() 还在锁定期内 -> Locked = true。
	beforeExpiry := newService(db, prefix, epoch)
	result, adminErr := beforeExpiry.ListUsers(testCtx(t), ListUsersParams{})
	if adminErr != nil {
		t.Fatalf("ListUsers: %v", adminErr)
	}
	if !result.Items[0].Locked {
		t.Error("Locked = false before lock expiry, want true")
	}
	if result.Items[0].LockedUntil == nil || !result.Items[0].LockedUntil.Equal(until) {
		t.Errorf("LockedUntil = %v, want %v", result.Items[0].LockedUntil, until)
	}

	// Now() 已经过了锁定期 -> Locked = false,即使 locked_until 这一列本身
	// 没有被清理(§4.2:state 和锁定是两个独立维度,这里只验证派生字段)。
	afterExpiry := newService(db, prefix, until.Add(time.Second))
	result, adminErr = afterExpiry.ListUsers(testCtx(t), ListUsersParams{})
	if adminErr != nil {
		t.Fatalf("ListUsers: %v", adminErr)
	}
	if result.Items[0].Locked {
		t.Error("Locked = true after lock expiry, want false")
	}
}

func TestListUsersPagination(t *testing.T) {
	db, prefix := newFixture(t)
	for i := 0; i < 5; i++ {
		insertUser(t, db, prefix, seedUser{Username: fmt.Sprintf("user-%d", i), Password: "x"})
	}
	svc := newService(db, prefix, epoch)

	page1, adminErr := svc.ListUsers(testCtx(t), ListUsersParams{Page: 1, PageSize: 2})
	if adminErr != nil {
		t.Fatalf("ListUsers page 1: %v", adminErr)
	}
	if page1.Total != 5 || len(page1.Items) != 2 {
		t.Fatalf("page 1: Total=%d len(Items)=%d, want 5/2", page1.Total, len(page1.Items))
	}
	if page1.Items[0].Username != "user-0" || page1.Items[1].Username != "user-1" {
		t.Fatalf("page 1 Items = %+v, want [user-0, user-1]", page1.Items)
	}

	page3, adminErr := svc.ListUsers(testCtx(t), ListUsersParams{Page: 3, PageSize: 2})
	if adminErr != nil {
		t.Fatalf("ListUsers page 3: %v", adminErr)
	}
	if len(page3.Items) != 1 || page3.Items[0].Username != "user-4" {
		t.Fatalf("page 3 Items = %+v, want [user-4]", page3.Items)
	}
}

func TestListUsersLastLoginAtNullBecomesNilPointer(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, seedUser{Username: "never-logged-in", Password: "x"})
	svc := newService(db, prefix, epoch)

	result, adminErr := svc.ListUsers(testCtx(t), ListUsersParams{})
	if adminErr != nil {
		t.Fatalf("ListUsers: %v", adminErr)
	}
	if result.Items[0].LastLoginAt != nil {
		t.Errorf("LastLoginAt = %v, want nil", result.Items[0].LastLoginAt)
	}
}

func TestCreateUserSucceeds(t *testing.T) {
	db, prefix := newFixture(t)
	svc := newService(db, prefix, epoch)

	user, adminErr := svc.CreateUser(testCtx(t), CreateUserParams{
		Username: "lucy", Password: "at-least-8-chars", IsAdmin: false, MustChangePassword: true,
	})
	if adminErr != nil {
		t.Fatalf("CreateUser: %v", adminErr)
	}
	if user.Username != "lucy" || user.IsAdmin || user.State != StateActive {
		t.Errorf("user = %+v, want username=lucy isAdmin=false state=ACTIVE", user)
	}
	isAdmin, state, mustChange, hash := readUserFields(t, db, prefix, "lucy")
	if isAdmin || state != StateActive || !mustChange {
		t.Errorf("stored row isAdmin=%v state=%s mustChange=%v, want false/ACTIVE/true", isAdmin, state, mustChange)
	}
	if bcrypt.CompareHashAndPassword([]byte(hash), []byte("at-least-8-chars")) != nil {
		t.Error("stored password_hash does not match the password that was set")
	}
}

func TestCreateUserRejectsDuplicateUsername(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, seedUser{Username: "admin", Password: "x"})
	svc := newService(db, prefix, epoch)

	_, adminErr := svc.CreateUser(testCtx(t), CreateUserParams{Username: "admin", Password: "at-least-8-chars"})
	if adminErr == nil || adminErr.Code != CodeUsernameTaken {
		t.Fatalf("CreateUser(duplicate) = %v, want %s", adminErr, CodeUsernameTaken)
	}
}

func TestCreateUserRejectsEmptyUsernameOrShortPassword(t *testing.T) {
	db, prefix := newFixture(t)
	svc := newService(db, prefix, epoch)

	cases := []CreateUserParams{
		{Username: "  ", Password: "at-least-8-chars"},
		{Username: "shortpw", Password: "short"},
	}
	for _, tc := range cases {
		_, adminErr := svc.CreateUser(testCtx(t), tc)
		if adminErr == nil || adminErr.Code != CodeInvalidRequest {
			t.Errorf("CreateUser(%+v) = %v, want %s", tc, adminErr, CodeInvalidRequest)
		}
	}
}

func TestSetUserEnabledDisablesAndReenables(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, seedUser{Username: "target", Password: "x"})
	targetID := idOf(t, db, prefix, "target")
	svc := newService(db, prefix, epoch)

	if adminErr := svc.SetUserEnabled(testCtx(t), 999, targetID, false); adminErr != nil {
		t.Fatalf("SetUserEnabled(disable): %v", adminErr)
	}
	_, state, _, _ := readUserFields(t, db, prefix, "target")
	if state != StateDisabled {
		t.Fatalf("state = %s, want %s", state, StateDisabled)
	}

	if adminErr := svc.SetUserEnabled(testCtx(t), 999, targetID, true); adminErr != nil {
		t.Fatalf("SetUserEnabled(enable): %v", adminErr)
	}
	_, state, _, _ = readUserFields(t, db, prefix, "target")
	if state != StateActive {
		t.Fatalf("state = %s, want %s", state, StateActive)
	}
}

func TestSetUserEnabledCannotDisableSelf(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, seedUser{Username: "admin", Password: "x"})
	adminID := idOf(t, db, prefix, "admin")
	svc := newService(db, prefix, epoch)

	adminErr := svc.SetUserEnabled(testCtx(t), adminID, adminID, false)
	if adminErr == nil || adminErr.Code != CodeCannotModifySelf {
		t.Fatalf("SetUserEnabled(self-disable) = %v, want %s", adminErr, CodeCannotModifySelf)
	}
	_, state, _, _ := readUserFields(t, db, prefix, "admin")
	if state != StateActive {
		t.Errorf("state = %s, want unchanged %s", state, StateActive)
	}
}

func TestSetUserEnabledUnknownIDIsNotFound(t *testing.T) {
	db, prefix := newFixture(t)
	svc := newService(db, prefix, epoch)

	adminErr := svc.SetUserEnabled(testCtx(t), 1, 999999, false)
	if adminErr == nil || adminErr.Code != CodeUserNotFound {
		t.Fatalf("SetUserEnabled(unknown id) = %v, want %s", adminErr, CodeUserNotFound)
	}
}

func TestSetUserRoleGrantsAndRevokes(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, seedUser{Username: "target", Password: "x"})
	targetID := idOf(t, db, prefix, "target")
	svc := newService(db, prefix, epoch)

	if adminErr := svc.SetUserRole(testCtx(t), 999, targetID, true); adminErr != nil {
		t.Fatalf("SetUserRole(grant): %v", adminErr)
	}
	isAdmin, _, _, _ := readUserFields(t, db, prefix, "target")
	if !isAdmin {
		t.Fatal("isAdmin = false after granting, want true")
	}

	if adminErr := svc.SetUserRole(testCtx(t), 999, targetID, false); adminErr != nil {
		t.Fatalf("SetUserRole(revoke): %v", adminErr)
	}
	isAdmin, _, _, _ = readUserFields(t, db, prefix, "target")
	if isAdmin {
		t.Fatal("isAdmin = true after revoking, want false")
	}
}

func TestSetUserRoleCannotRevokeSelf(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, seedUser{Username: "admin", Password: "x", IsAdmin: true})
	adminID := idOf(t, db, prefix, "admin")
	svc := newService(db, prefix, epoch)

	adminErr := svc.SetUserRole(testCtx(t), adminID, adminID, false)
	if adminErr == nil || adminErr.Code != CodeCannotModifySelf {
		t.Fatalf("SetUserRole(self-revoke) = %v, want %s", adminErr, CodeCannotModifySelf)
	}
	isAdmin, _, _, _ := readUserFields(t, db, prefix, "admin")
	if !isAdmin {
		t.Error("isAdmin = false, want unchanged true")
	}
}

func TestSetUserRoleGrantingSelfAdminIsAllowed(t *testing.T) {
	// isAdmin=true 且目标是自己不受防自锁限制——只有"取消"自己的管理员身份才
	// 会被挡住(§4.7)。这个分支在实践中不会被真实前端触发(管理员本来就已经
	// 是管理员),但服务端逻辑本身不应该意外拒绝它。
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, seedUser{Username: "admin", Password: "x", IsAdmin: true})
	adminID := idOf(t, db, prefix, "admin")
	svc := newService(db, prefix, epoch)

	if adminErr := svc.SetUserRole(testCtx(t), adminID, adminID, true); adminErr != nil {
		t.Fatalf("SetUserRole(self, isAdmin=true) = %v, want nil", adminErr)
	}
}

func TestResetUserPasswordGeneratesAWorkingPasswordAndForcesChange(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, seedUser{Username: "target", Password: "old-password"})
	targetID := idOf(t, db, prefix, "target")
	svc := newService(db, prefix, epoch)

	password, adminErr := svc.ResetUserPassword(testCtx(t), targetID)
	if adminErr != nil {
		t.Fatalf("ResetUserPassword: %v", adminErr)
	}
	if len(password) != generatedPasswordLength {
		t.Errorf("generated password length = %d, want %d", len(password), generatedPasswordLength)
	}

	_, _, mustChange, hash := readUserFields(t, db, prefix, "target")
	if !mustChange {
		t.Error("must_change_password = false after reset, want true")
	}
	if bcrypt.CompareHashAndPassword([]byte(hash), []byte(password)) != nil {
		t.Error("stored password_hash does not match the returned generated password")
	}
	if bcrypt.CompareHashAndPassword([]byte(hash), []byte("old-password")) == nil {
		t.Error("old password should no longer match after reset")
	}
}

func TestResetUserPasswordUnknownIDIsNotFound(t *testing.T) {
	db, prefix := newFixture(t)
	svc := newService(db, prefix, epoch)

	_, adminErr := svc.ResetUserPassword(testCtx(t), 999999)
	if adminErr == nil || adminErr.Code != CodeUserNotFound {
		t.Fatalf("ResetUserPassword(unknown id) = %v, want %s", adminErr, CodeUserNotFound)
	}
}

func TestGenerateRandomPasswordIsUnpredictable(t *testing.T) {
	seen := map[string]bool{}
	for i := 0; i < 50; i++ {
		p, err := generateRandomPassword()
		if err != nil {
			t.Fatalf("generateRandomPassword: %v", err)
		}
		if len(p) != generatedPasswordLength {
			t.Fatalf("length = %d, want %d", len(p), generatedPasswordLength)
		}
		if seen[p] {
			t.Fatalf("generated the same password twice: %q", p)
		}
		seen[p] = true
	}
}
