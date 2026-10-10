package auth

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestPasswordRoundTripPreservesWhitespace(t *testing.T) {
	for _, password := range []string{"password123", " password123", "password123 ", "\tpassword123\n", "        ", "\u3000password123\u3000"} {
		for _, mode := range []string{"create", "change", "forced-change"} {
			t.Run(fmt.Sprintf("%s/%q", mode, password), func(t *testing.T) {
				db, prefix := newFixture(t)
				svc := newService(db, prefix, epoch)
				initialPassword := password
				if mode != "create" {
					initialPassword = "initial-password"
				}
				user, err := svc.CreateUser(testCtx(t), uuid.Nil, CreateUserParams{Username: "roundtrip", Password: initialPassword, MustChangePassword: mode == "forced-change"})
				if err != nil {
					t.Fatal(err)
				}
				if mode != "create" {
					// 主动和强制改密都必须保存新密码的完整字节。
					if e := svc.ChangePassword(testCtx(t), user.ID, initialPassword, password, "synthetic-session"); e != nil {
						t.Fatal(e)
					}
				}
				if _, e := svc.Login(testCtx(t), " roundtrip ", password); e != nil {
					t.Fatalf("accepted password cannot authenticate: %v", e)
				}
				if _, e := svc.Login(testCtx(t), "roundtrip", password+"wrong"); e == nil || e.Code != CodeInvalidCredentials {
					t.Fatalf("wrong password: %v", e)
				}
			})
		}
	}
	if _, e := (&Service{}).Login(context.Background(), "roundtrip", ""); e == nil || e.Code != CodeInvalidRequest {
		t.Fatalf("empty login: %v", e)
	}
}

// TestAdminMutationSerializesAuthorization 在授权检查之后、写入之前用时钟协调，
// 只操作独立 SQLite 中的合成用户。提升若已提交，旧请求不得再修改管理员。
func TestAdminMutationSerializesAuthorization(t *testing.T) {
	for _, operation := range []string{"role", "disable", "enable", "reset", "unlock"} {
		t.Run(operation, func(t *testing.T) {
			db, prefix := newFixture(t)
			target := seedUser{Username: "target", Password: "testpass"}
			if operation == "enable" {
				target.State = StateDisabled
			}
			if operation == "unlock" {
				until := epoch.Add(time.Hour)
				target.FailedLoginCount = 5
				target.LockedUntil = &until
			}
			for _, u := range []seedUser{{Username: "admin", Password: "testpass", IsAdmin: true}, {Username: "operator", Password: "testpass", IsAdmin: true}, target} {
				insertUser(t, db, prefix, u)
			}
			adminID, operatorID, targetID := idOf(t, db, prefix, "admin"), idOf(t, db, prefix, "operator"), idOf(t, db, prefix, "target")
			svc, super := newService(db, prefix, epoch), newService(db, prefix, epoch)
			reached, resume := make(chan struct{}), make(chan struct{})
			svc.Now = func() time.Time { close(reached); <-resume; return epoch }
			result := make(chan *AdminError, 1)
			go func() {
				var e *AdminError
				switch operation {
				case "role":
					e = svc.SetUserRole(context.Background(), operatorID, targetID, false)
				case "disable":
					e = svc.SetUserEnabled(context.Background(), operatorID, targetID, false)
				case "enable":
					e = svc.SetUserEnabled(context.Background(), operatorID, targetID, true)
				case "reset":
					_, e = svc.ResetUserPassword(context.Background(), operatorID, targetID)
				case "unlock":
					e = svc.UnlockUser(context.Background(), operatorID, targetID)
				}
				result <- e
			}()
			select {
			case <-reached:
			case <-time.After(5 * time.Second):
				t.Fatal("mutation did not reach pre-write coordination point")
			}
			ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
			promotion := super.SetUserRole(ctx, adminID, targetID, true)
			cancel()
			close(resume)
			mutation := <-result
			if promotion == nil && mutation == nil {
				t.Errorf("promotion committed between authorization and mutation; stale %s succeeded", operation)
			}
			if mutation != nil {
				t.Fatalf("ordinary mutation before promotion: %v", mutation)
			}
			if promotion != nil {
				if !errors.Is(promotion.Err, context.DeadlineExceeded) {
					t.Fatalf("unexpected promotion error: %v", promotion)
				}
				if e := super.SetUserRole(testCtx(t), adminID, targetID, true); e != nil {
					t.Fatal(e)
				}
			}
			isAdmin, _, _, _ := readUserFields(t, db, prefix, "target")
			if !isAdmin {
				t.Error("stale role update overwrote committed promotion")
			}
			// 另一串行顺序：提升已提交，再执行普通管理员操作，必须拒绝且不改目标。
			svc.Now = func() time.Time { return epoch }
			_, beforeState, beforeMust, beforeHash := readUserFields(t, db, prefix, "target")
			beforeFailed, beforeLocked, _ := userRow(t, db, prefix, targetID)
			var e *AdminError
			switch operation {
			case "role":
				e = svc.SetUserRole(testCtx(t), operatorID, targetID, false)
			case "disable":
				e = svc.SetUserEnabled(testCtx(t), operatorID, targetID, false)
			case "enable":
				e = svc.SetUserEnabled(testCtx(t), operatorID, targetID, true)
			case "reset":
				_, e = svc.ResetUserPassword(testCtx(t), operatorID, targetID)
			case "unlock":
				e = svc.UnlockUser(testCtx(t), operatorID, targetID)
			}
			if e == nil || e.Code != CodeCannotModifyAdmin {
				t.Fatalf("post-promotion mutation: %v", e)
			}
			_, state, must, hash := readUserFields(t, db, prefix, "target")
			failed, locked, _ := userRow(t, db, prefix, targetID)
			if failed != beforeFailed || locked != beforeLocked || state != beforeState || must != beforeMust || hash != beforeHash {
				t.Error("rejected request changed target")
			}
		})
	}
}
