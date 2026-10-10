package auth

import (
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"golang.org/x/crypto/bcrypt"

	"zonevault/internal/database"
)

// readUserFields 读取本文件测试需要核对的额外列;auth_test.go 的 userRow 只
// 覆盖登录流程关心的那几列,这里另开一个查询而不是改那个共享 helper。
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

func TestListUsersReturnsAllByDefaultOrderedByCreatedAt(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, seedUser{Username: "admin", Password: "x", IsAdmin: true})
	insertUser(t, db, prefix, seedUser{Username: "ops", Password: "x"})
	svc := newService(db, prefix, epoch)

	result, adminErr := svc.ListUsers(testCtx(t), ListUsersParams{ViewerIsSuperAdmin: true})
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

	result, adminErr := svc.ListUsers(testCtx(t), ListUsersParams{Query: "vie", ViewerIsSuperAdmin: true})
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
		result, adminErr := svc.ListUsers(testCtx(t), ListUsersParams{Status: tc.status, ViewerIsSuperAdmin: true})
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
	result, adminErr := beforeExpiry.ListUsers(testCtx(t), ListUsersParams{ViewerIsSuperAdmin: true})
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
	result, adminErr = afterExpiry.ListUsers(testCtx(t), ListUsersParams{ViewerIsSuperAdmin: true})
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

	page1, adminErr := svc.ListUsers(testCtx(t), ListUsersParams{Page: 1, PageSize: 2, ViewerIsSuperAdmin: true})
	if adminErr != nil {
		t.Fatalf("ListUsers page 1: %v", adminErr)
	}
	if page1.Total != 5 || len(page1.Items) != 2 {
		t.Fatalf("page 1: Total=%d len(Items)=%d, want 5/2", page1.Total, len(page1.Items))
	}
	if page1.Items[0].Username != "user-0" || page1.Items[1].Username != "user-1" {
		t.Fatalf("page 1 Items = %+v, want [user-0, user-1]", page1.Items)
	}

	page3, adminErr := svc.ListUsers(testCtx(t), ListUsersParams{Page: 3, PageSize: 2, ViewerIsSuperAdmin: true})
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

	result, adminErr := svc.ListUsers(testCtx(t), ListUsersParams{ViewerIsSuperAdmin: true})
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

	user, adminErr := svc.CreateUser(testCtx(t), fixtureAdminActor(t, db, prefix), CreateUserParams{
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

	_, adminErr := svc.CreateUser(testCtx(t), fixtureAdminActor(t, db, prefix), CreateUserParams{Username: "admin", Password: "at-least-8-chars"})
	if adminErr == nil || adminErr.Code != CodeUsernameTaken {
		t.Fatalf("CreateUser(duplicate) = %v, want %s", adminErr, CodeUsernameTaken)
	}
}

func TestCreateUserGrantingAdminRequiresSuperAdminActor(t *testing.T) {
	// docs/slices/05-super-admin-protection.md §4 决策 4:新建用户时勾选管理员
	// 也是"授予",只有唯一超级管理员 admin 能做。
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, seedUser{Username: "admin", Password: "x", IsAdmin: true})
	insertUser(t, db, prefix, seedUser{Username: "second-admin", Password: "x", IsAdmin: true})
	adminID := idOf(t, db, prefix, "admin")
	secondAdminID := idOf(t, db, prefix, "second-admin")
	svc := newService(db, prefix, epoch)

	_, adminErr := svc.CreateUser(testCtx(t), secondAdminID, CreateUserParams{
		Username: "new-admin", Password: "at-least-8-chars", IsAdmin: true,
	})
	if adminErr == nil || adminErr.Code != CodeCannotGrantAdmin {
		t.Fatalf("CreateUser(non-super-admin grants) = %v, want %s", adminErr, CodeCannotGrantAdmin)
	}

	user, adminErr := svc.CreateUser(testCtx(t), adminID, CreateUserParams{
		Username: "new-admin", Password: "at-least-8-chars", IsAdmin: true,
	})
	if adminErr != nil {
		t.Fatalf("CreateUser(super admin grants): %v", adminErr)
	}
	if !user.IsAdmin {
		t.Error("isAdmin = false, want true")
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
		_, adminErr := svc.CreateUser(testCtx(t), fixtureAdminActor(t, db, prefix), tc)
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

	if adminErr := svc.SetUserEnabled(testCtx(t), fixtureAdminActor(t, db, prefix), targetID, false); adminErr != nil {
		t.Fatalf("SetUserEnabled(disable): %v", adminErr)
	}
	_, state, _, _ := readUserFields(t, db, prefix, "target")
	if state != StateDisabled {
		t.Fatalf("state = %s, want %s", state, StateDisabled)
	}

	if adminErr := svc.SetUserEnabled(testCtx(t), fixtureAdminActor(t, db, prefix), targetID, true); adminErr != nil {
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

	adminErr := svc.SetUserEnabled(testCtx(t), fixtureAdminActor(t, db, prefix), uuid.New(), false)
	if adminErr == nil || adminErr.Code != CodeUserNotFound {
		t.Fatalf("SetUserEnabled(unknown id) = %v, want %s", adminErr, CodeUserNotFound)
	}
}

func TestSetUserEnabledCannotDisableSuperAdminByOtherAdmin(t *testing.T) {
	// docs/slices/05-super-admin-protection.md §4:其它管理员不能停用唯一
	// 超级管理员 admin。
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, seedUser{Username: "admin", Password: "x", IsAdmin: true})
	insertUser(t, db, prefix, seedUser{Username: "second-admin", Password: "x", IsAdmin: true})
	adminID := idOf(t, db, prefix, "admin")
	secondAdminID := idOf(t, db, prefix, "second-admin")
	svc := newService(db, prefix, epoch)

	adminErr := svc.SetUserEnabled(testCtx(t), secondAdminID, adminID, false)
	if adminErr == nil || adminErr.Code != CodeCannotModifySuperAdmin {
		t.Fatalf("SetUserEnabled(other admin disables admin) = %v, want %s", adminErr, CodeCannotModifySuperAdmin)
	}
	_, state, _, _ := readUserFields(t, db, prefix, "admin")
	if state != StateActive {
		t.Errorf("state = %s, want unchanged %s", state, StateActive)
	}
}

func TestSetUserEnabledAdminsCannotOperateEachOther(t *testing.T) {
	// docs/slices/05-super-admin-protection.md §1"决策 2 的修订":管理员之间
	// (都不是 admin)互相不能停用/启用对方;admin 本人保留对普通管理员的管辖权
	// (决策 3)。
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, seedUser{Username: "admin", Password: "x", IsAdmin: true})
	insertUser(t, db, prefix, seedUser{Username: "first-admin", Password: "x", IsAdmin: true})
	insertUser(t, db, prefix, seedUser{Username: "second-admin", Password: "x", IsAdmin: true})
	adminID := idOf(t, db, prefix, "admin")
	firstAdminID := idOf(t, db, prefix, "first-admin")
	secondAdminID := idOf(t, db, prefix, "second-admin")
	svc := newService(db, prefix, epoch)

	if adminErr := svc.SetUserEnabled(testCtx(t), secondAdminID, firstAdminID, false); adminErr == nil || adminErr.Code != CodeCannotModifyAdmin {
		t.Fatalf("SetUserEnabled(peer admin disables peer admin) = %v, want %s", adminErr, CodeCannotModifyAdmin)
	}

	// admin 本人可以停用普通管理员(决策 3)。
	if adminErr := svc.SetUserEnabled(testCtx(t), adminID, firstAdminID, false); adminErr != nil {
		t.Fatalf("SetUserEnabled(admin disables peer admin): %v", adminErr)
	}
	_, state, _, _ := readUserFields(t, db, prefix, "first-admin")
	if state != StateDisabled {
		t.Fatalf("state = %s, want %s", state, StateDisabled)
	}

	// 另一个不相干的管理员不能把 admin 刚停用的账号重新启用(决策 2 的修订)。
	if adminErr := svc.SetUserEnabled(testCtx(t), secondAdminID, firstAdminID, true); adminErr == nil || adminErr.Code != CodeCannotModifyAdmin {
		t.Fatalf("SetUserEnabled(peer admin re-enables) = %v, want %s", adminErr, CodeCannotModifyAdmin)
	}
	_, state, _, _ = readUserFields(t, db, prefix, "first-admin")
	if state != StateDisabled {
		t.Errorf("state = %s, want unchanged %s", state, StateDisabled)
	}

	// admin 本人可以重新启用。
	if adminErr := svc.SetUserEnabled(testCtx(t), adminID, firstAdminID, true); adminErr != nil {
		t.Fatalf("SetUserEnabled(admin re-enables peer admin): %v", adminErr)
	}
}

func TestSetUserRoleGrantsAndRevokes(t *testing.T) {
	// 授予需要发起者是唯一超级管理员 admin(§4 决策 4),所以这里用 admin 的 id
	// 做发起者,而不是像其它不涉及授予/管理员目标的用例那样用一个随机占位
	// id——随机 id 在这里会在授予这一步被 requireSuperAdminActor 拒绝。
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, seedUser{Username: "admin", Password: "x", IsAdmin: true})
	insertUser(t, db, prefix, seedUser{Username: "target", Password: "x"})
	adminID := idOf(t, db, prefix, "admin")
	targetID := idOf(t, db, prefix, "target")
	svc := newService(db, prefix, epoch)

	if adminErr := svc.SetUserRole(testCtx(t), adminID, targetID, true); adminErr != nil {
		t.Fatalf("SetUserRole(grant): %v", adminErr)
	}
	isAdmin, _, _, _ := readUserFields(t, db, prefix, "target")
	if !isAdmin {
		t.Fatal("isAdmin = false after granting, want true")
	}

	if adminErr := svc.SetUserRole(testCtx(t), adminID, targetID, false); adminErr != nil {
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

func TestSetUserRoleCannotRevokeSuperAdminByOtherAdmin(t *testing.T) {
	// docs/slices/05-super-admin-protection.md §4:其它管理员不能取消唯一
	// 超级管理员 admin 的管理员身份,即便请求体是幂等的 isAdmin=true 也一并挡住。
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, seedUser{Username: "admin", Password: "x", IsAdmin: true})
	insertUser(t, db, prefix, seedUser{Username: "second-admin", Password: "x", IsAdmin: true})
	adminID := idOf(t, db, prefix, "admin")
	secondAdminID := idOf(t, db, prefix, "second-admin")
	svc := newService(db, prefix, epoch)

	for _, isAdmin := range []bool{false, true} {
		adminErr := svc.SetUserRole(testCtx(t), secondAdminID, adminID, isAdmin)
		if adminErr == nil || adminErr.Code != CodeCannotModifySuperAdmin {
			t.Fatalf("SetUserRole(other admin sets admin isAdmin=%v) = %v, want %s", isAdmin, adminErr, CodeCannotModifySuperAdmin)
		}
	}
	isAdmin, _, _, _ := readUserFields(t, db, prefix, "admin")
	if !isAdmin {
		t.Error("isAdmin = false, want unchanged true")
	}
}

func TestSetUserRoleAdminsCannotRevokeEachOther(t *testing.T) {
	// docs/slices/05-super-admin-protection.md §1"决策 2 的修订":管理员之间
	// 不能互相取消管理员身份;admin 本人保留这个权限(决策 3)。
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, seedUser{Username: "admin", Password: "x", IsAdmin: true})
	insertUser(t, db, prefix, seedUser{Username: "first-admin", Password: "x", IsAdmin: true})
	insertUser(t, db, prefix, seedUser{Username: "second-admin", Password: "x", IsAdmin: true})
	adminID := idOf(t, db, prefix, "admin")
	firstAdminID := idOf(t, db, prefix, "first-admin")
	secondAdminID := idOf(t, db, prefix, "second-admin")
	svc := newService(db, prefix, epoch)

	if adminErr := svc.SetUserRole(testCtx(t), secondAdminID, firstAdminID, false); adminErr == nil || adminErr.Code != CodeCannotModifyAdmin {
		t.Fatalf("SetUserRole(peer admin revokes peer admin) = %v, want %s", adminErr, CodeCannotModifyAdmin)
	}

	if adminErr := svc.SetUserRole(testCtx(t), adminID, firstAdminID, false); adminErr != nil {
		t.Fatalf("SetUserRole(admin revokes peer admin): %v", adminErr)
	}
	isAdmin, _, _, _ := readUserFields(t, db, prefix, "first-admin")
	if isAdmin {
		t.Error("isAdmin = true, want false after admin revokes it")
	}
}

func TestSetUserRoleGrantingRequiresSuperAdminActor(t *testing.T) {
	// docs/slices/05-super-admin-protection.md §4 决策 4:把一个当前不是管理员
	// 的账号设为管理员,只有唯一超级管理员 admin 能做。
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, seedUser{Username: "admin", Password: "x", IsAdmin: true})
	insertUser(t, db, prefix, seedUser{Username: "second-admin", Password: "x", IsAdmin: true})
	insertUser(t, db, prefix, seedUser{Username: "member", Password: "x"})
	adminID := idOf(t, db, prefix, "admin")
	secondAdminID := idOf(t, db, prefix, "second-admin")
	memberID := idOf(t, db, prefix, "member")
	svc := newService(db, prefix, epoch)

	if adminErr := svc.SetUserRole(testCtx(t), secondAdminID, memberID, true); adminErr == nil || adminErr.Code != CodeCannotGrantAdmin {
		t.Fatalf("SetUserRole(non-super-admin grants) = %v, want %s", adminErr, CodeCannotGrantAdmin)
	}
	isAdmin, _, _, _ := readUserFields(t, db, prefix, "member")
	if isAdmin {
		t.Error("isAdmin = true, want unchanged false")
	}

	if adminErr := svc.SetUserRole(testCtx(t), adminID, memberID, true); adminErr != nil {
		t.Fatalf("SetUserRole(super admin grants): %v", adminErr)
	}
	isAdmin, _, _, _ = readUserFields(t, db, prefix, "member")
	if !isAdmin {
		t.Error("isAdmin = false, want true after admin grants it")
	}
}

func TestResetUserPasswordGeneratesAWorkingPasswordAndForcesChange(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, seedUser{Username: "target", Password: "old-password"})
	targetID := idOf(t, db, prefix, "target")
	svc := newService(db, prefix, epoch)

	password, adminErr := svc.ResetUserPassword(testCtx(t), fixtureAdminActor(t, db, prefix), targetID)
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

	_, adminErr := svc.ResetUserPassword(testCtx(t), fixtureAdminActor(t, db, prefix), uuid.New())
	if adminErr == nil || adminErr.Code != CodeUserNotFound {
		t.Fatalf("ResetUserPassword(unknown id) = %v, want %s", adminErr, CodeUserNotFound)
	}
}

func TestResetUserPasswordCannotTargetSuperAdminByOtherAdmin(t *testing.T) {
	// docs/slices/05-super-admin-protection.md §4:其它管理员不能给唯一超级
	// 管理员 admin 重置密码。
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, seedUser{Username: "admin", Password: "original", IsAdmin: true})
	insertUser(t, db, prefix, seedUser{Username: "second-admin", Password: "x", IsAdmin: true})
	adminID := idOf(t, db, prefix, "admin")
	secondAdminID := idOf(t, db, prefix, "second-admin")
	svc := newService(db, prefix, epoch)
	_, _, _, originalHash := readUserFields(t, db, prefix, "admin")

	_, adminErr := svc.ResetUserPassword(testCtx(t), secondAdminID, adminID)
	if adminErr == nil || adminErr.Code != CodeCannotModifySuperAdmin {
		t.Fatalf("ResetUserPassword(other admin resets admin) = %v, want %s", adminErr, CodeCannotModifySuperAdmin)
	}
	_, _, mustChange, hash := readUserFields(t, db, prefix, "admin")
	if hash != originalHash {
		t.Error("password_hash changed, want unchanged")
	}
	if mustChange {
		t.Error("must_change_password = true, want unchanged false")
	}
}

func TestResetUserPasswordSuperAdminCanResetOwnPassword(t *testing.T) {
	// admin 给自己重置密码不受本切片影响,切片 04 起就允许(§4.7 只挡停用/角色,
	// 重置密码从来没有自锁风险)。
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, seedUser{Username: "admin", Password: "original", IsAdmin: true})
	adminID := idOf(t, db, prefix, "admin")
	svc := newService(db, prefix, epoch)

	password, adminErr := svc.ResetUserPassword(testCtx(t), adminID, adminID)
	if adminErr != nil {
		t.Fatalf("ResetUserPassword(admin resets own password): %v", adminErr)
	}
	if password == "" {
		t.Fatal("returned password is empty")
	}
}

func TestResetUserPasswordAdminsCannotResetEachOther(t *testing.T) {
	// docs/slices/05-super-admin-protection.md §1"决策 2 的修订":管理员之间
	// 不能互相重置密码;admin 本人保留这个权限(决策 3)。
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, seedUser{Username: "admin", Password: "x", IsAdmin: true})
	insertUser(t, db, prefix, seedUser{Username: "first-admin", Password: "original", IsAdmin: true})
	insertUser(t, db, prefix, seedUser{Username: "second-admin", Password: "x", IsAdmin: true})
	adminID := idOf(t, db, prefix, "admin")
	firstAdminID := idOf(t, db, prefix, "first-admin")
	secondAdminID := idOf(t, db, prefix, "second-admin")
	svc := newService(db, prefix, epoch)
	_, _, _, originalHash := readUserFields(t, db, prefix, "first-admin")

	if _, adminErr := svc.ResetUserPassword(testCtx(t), secondAdminID, firstAdminID); adminErr == nil || adminErr.Code != CodeCannotModifyAdmin {
		t.Fatalf("ResetUserPassword(peer admin resets peer admin) = %v, want %s", adminErr, CodeCannotModifyAdmin)
	}
	_, _, _, hash := readUserFields(t, db, prefix, "first-admin")
	if hash != originalHash {
		t.Error("password_hash changed, want unchanged")
	}

	if _, adminErr := svc.ResetUserPassword(testCtx(t), adminID, firstAdminID); adminErr != nil {
		t.Fatalf("ResetUserPassword(admin resets peer admin): %v", adminErr)
	}
}

func TestUnlockUserClearsLockedUntilAndFailedCount(t *testing.T) {
	db, prefix := newFixture(t)
	lockedUntil := epoch.Add(10 * time.Minute)
	insertUser(t, db, prefix, seedUser{Username: "target", Password: "x", FailedLoginCount: 5, LockedUntil: &lockedUntil})
	targetID := idOf(t, db, prefix, "target")
	svc := newService(db, prefix, epoch)

	if adminErr := svc.UnlockUser(testCtx(t), fixtureAdminActor(t, db, prefix), targetID); adminErr != nil {
		t.Fatalf("UnlockUser: %v", adminErr)
	}
	failedCount, gotLockedUntil, _ := userRow(t, db, prefix, targetID)
	if failedCount != 0 {
		t.Errorf("failed_login_count = %d, want 0", failedCount)
	}
	if gotLockedUntil.Valid {
		t.Errorf("locked_until = %v, want NULL", gotLockedUntil.Time)
	}
}

func TestUnlockUserUnknownIDIsNotFound(t *testing.T) {
	db, prefix := newFixture(t)
	svc := newService(db, prefix, epoch)

	if adminErr := svc.UnlockUser(testCtx(t), fixtureAdminActor(t, db, prefix), uuid.New()); adminErr == nil || adminErr.Code != CodeUserNotFound {
		t.Fatalf("UnlockUser(unknown id) = %v, want %s", adminErr, CodeUserNotFound)
	}
}

func TestUnlockUserIsIdempotentWhenNotLocked(t *testing.T) {
	// docs/slices/12-admin-unlock.md §1 决策 4:目标账号本来就没锁定时同样
	// 成功,不额外报错。
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, seedUser{Username: "target", Password: "x"})
	targetID := idOf(t, db, prefix, "target")
	svc := newService(db, prefix, epoch)

	if adminErr := svc.UnlockUser(testCtx(t), fixtureAdminActor(t, db, prefix), targetID); adminErr != nil {
		t.Fatalf("UnlockUser(already unlocked): %v", adminErr)
	}
	failedCount, gotLockedUntil, _ := userRow(t, db, prefix, targetID)
	if failedCount != 0 || gotLockedUntil.Valid {
		t.Errorf("unexpected locked state after idempotent unlock: failedCount=%d lockedUntil=%v", failedCount, gotLockedUntil)
	}
}

func TestUnlockUserCannotTargetSuperAdminByOtherAdmin(t *testing.T) {
	// docs/slices/05-super-admin-protection.md §4 的管辖权规则同样适用于解锁
	// (docs/slices/12-admin-unlock.md §1 决策 3):其它管理员不能解锁唯一超级
	// 管理员 admin。
	db, prefix := newFixture(t)
	lockedUntil := epoch.Add(10 * time.Minute)
	insertUser(t, db, prefix, seedUser{Username: "admin", Password: "x", IsAdmin: true, FailedLoginCount: 5, LockedUntil: &lockedUntil})
	insertUser(t, db, prefix, seedUser{Username: "second-admin", Password: "x", IsAdmin: true})
	adminID := idOf(t, db, prefix, "admin")
	secondAdminID := idOf(t, db, prefix, "second-admin")
	svc := newService(db, prefix, epoch)

	if adminErr := svc.UnlockUser(testCtx(t), secondAdminID, adminID); adminErr == nil || adminErr.Code != CodeCannotModifySuperAdmin {
		t.Fatalf("UnlockUser(other admin unlocks admin) = %v, want %s", adminErr, CodeCannotModifySuperAdmin)
	}
	failedCount, gotLockedUntil, _ := userRow(t, db, prefix, adminID)
	if failedCount != 5 || !gotLockedUntil.Valid {
		t.Errorf("admin's lock state changed, want unchanged: failedCount=%d lockedUntil=%v", failedCount, gotLockedUntil)
	}
}

func TestUnlockUserSuperAdminCanUnlockSelf(t *testing.T) {
	// docs/slices/12-admin-unlock.md §1 决策 3 的澄清:自己解锁自己不受管辖权
	// 限制,对齐 ResetUserPassword 给自己重置密码的先例。
	db, prefix := newFixture(t)
	lockedUntil := epoch.Add(10 * time.Minute)
	insertUser(t, db, prefix, seedUser{Username: "admin", Password: "x", IsAdmin: true, FailedLoginCount: 5, LockedUntil: &lockedUntil})
	adminID := idOf(t, db, prefix, "admin")
	svc := newService(db, prefix, epoch)

	if adminErr := svc.UnlockUser(testCtx(t), adminID, adminID); adminErr != nil {
		t.Fatalf("UnlockUser(admin unlocks self): %v", adminErr)
	}
	failedCount, gotLockedUntil, _ := userRow(t, db, prefix, adminID)
	if failedCount != 0 || gotLockedUntil.Valid {
		t.Errorf("admin not unlocked: failedCount=%d lockedUntil=%v", failedCount, gotLockedUntil)
	}
}

func TestUnlockUserAdminsCannotUnlockEachOther(t *testing.T) {
	// docs/slices/05-super-admin-protection.md §1"决策 2 的修订":管理员之间
	// 不能互相解锁;admin 本人保留这个权限(决策 3)。
	db, prefix := newFixture(t)
	lockedUntil := epoch.Add(10 * time.Minute)
	insertUser(t, db, prefix, seedUser{Username: "admin", Password: "x", IsAdmin: true})
	insertUser(t, db, prefix, seedUser{Username: "first-admin", Password: "x", IsAdmin: true, FailedLoginCount: 5, LockedUntil: &lockedUntil})
	insertUser(t, db, prefix, seedUser{Username: "second-admin", Password: "x", IsAdmin: true})
	adminID := idOf(t, db, prefix, "admin")
	firstAdminID := idOf(t, db, prefix, "first-admin")
	secondAdminID := idOf(t, db, prefix, "second-admin")
	svc := newService(db, prefix, epoch)

	if adminErr := svc.UnlockUser(testCtx(t), secondAdminID, firstAdminID); adminErr == nil || adminErr.Code != CodeCannotModifyAdmin {
		t.Fatalf("UnlockUser(peer admin unlocks peer admin) = %v, want %s", adminErr, CodeCannotModifyAdmin)
	}
	failedCount, gotLockedUntil, _ := userRow(t, db, prefix, firstAdminID)
	if failedCount != 5 || !gotLockedUntil.Valid {
		t.Error("first-admin's lock state changed, want unchanged")
	}

	if adminErr := svc.UnlockUser(testCtx(t), adminID, firstAdminID); adminErr != nil {
		t.Fatalf("UnlockUser(admin unlocks peer admin): %v", adminErr)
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

// fixtureAdminActor 为服务层调用提供真实的合成管理员，不能用不存在的 UUID 代替授权。
func fixtureAdminActor(t *testing.T, db *database.DB, prefix string) uuid.UUID {
	t.Helper()
	return insertUser(t, db, prefix, seedUser{Username: "actor-" + uuid.NewString(), Password: "synthetic", IsAdmin: true})
}
