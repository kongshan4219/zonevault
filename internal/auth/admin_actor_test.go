package auth

import (
	"fmt"
	"github.com/google/uuid"
	"testing"
)

// 服务层所有用户管理写入口都须验证当前发起者，而非仅依赖 HTTP 会话快照。
func TestAdminWritesRequireCurrentActor(t *testing.T) {
	for _, operation := range []string{"create", "enable", "disable", "role", "reset", "unlock"} {
		for _, actorState := range []string{"missing", "non-admin", "disabled", "password-reset"} {
			t.Run(operation+"/"+actorState, func(t *testing.T) {
				db, prefix := newFixture(t)
				target := insertUser(t, db, prefix, seedUser{Username: "target", Password: "unchanged"})
				actor := uuid.New()
				if actorState != "missing" {
					actor = insertUser(t, db, prefix, seedUser{Username: "actor", Password: "synthetic", IsAdmin: actorState != "non-admin", State: map[bool]string{true: StateDisabled, false: StateActive}[actorState == "disabled"], MustChangePassword: actorState == "password-reset"})
				}
				svc := newService(db, prefix, epoch)
				_, beforeState, beforeMust, beforeHash := readUserFields(t, db, prefix, "target")
				var e *AdminError
				switch operation {
				case "create":
					_, e = svc.CreateUser(testCtx(t), actor, CreateUserParams{Username: "not-created", Password: "synthetic-password"})
				case "enable":
					e = svc.SetUserEnabled(testCtx(t), actor, target, true)
				case "disable":
					e = svc.SetUserEnabled(testCtx(t), actor, target, false)
				case "role":
					e = svc.SetUserRole(testCtx(t), actor, target, false)
				case "reset":
					_, e = svc.ResetUserPassword(testCtx(t), actor, target)
				case "unlock":
					e = svc.UnlockUser(testCtx(t), actor, target)
				}
				want := map[string]string{"missing": CodeNotAuthenticated, "non-admin": CodeForbidden, "disabled": CodeAccountDisabled, "password-reset": CodePasswordResetRequired}[actorState]
				if e == nil || e.Code != want {
					t.Fatalf("got %v want %s", e, want)
				}
				isAdmin, state, must, hash := readUserFields(t, db, prefix, "target")
				if isAdmin || state != beforeState || must != beforeMust || hash != beforeHash {
					t.Fatal("rejected write modified target")
				}
				var count int
				if err := db.QueryRowContext(testCtx(t), fmt.Sprintf("SELECT count(*) FROM `%susers` WHERE username='not-created'", prefix)).Scan(&count); err != nil || count != 0 {
					t.Fatalf("rejected creation changed users: %d %v", count, err)
				}
			})
		}
	}
}
