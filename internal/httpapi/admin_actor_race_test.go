package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
	"zonevault/internal/auth"
)

// 暂停真实 CheckSession 读快照后的时钟读取，先提交撤权/停用及目标停用，
// 再恢复旧 HTTP 请求。旧请求若仍能启用目标，不符合任何合法串行顺序。
func TestAdminActorSnapshotCannotAuthorizeMutation(t *testing.T) {
	for _, revocation := range []string{"role", "disabled", "password-reset"} {
		t.Run(revocation, func(t *testing.T) {
			db, prefix := newFixture(t)
			insertUser(t, db, prefix, "admin", "synthetic", withAdmin())
			insertUser(t, db, prefix, "operator", "synthetic", withAdmin())
			insertUser(t, db, prefix, "target", "synthetic")
			server := newTestServer(db, prefix, epoch)
			cookie := loginAndGetCookie(t, server, "operator", "synthetic")
			adminID, actorID, targetID := idOf(t, db, prefix, "admin"), idOf(t, db, prefix, "operator"), idOf(t, db, prefix, "target")
			super := &auth.Service{DB: db, UsersTable: prefix + "users", SessionsTable: prefix + "sessions", Now: func() time.Time { return epoch }}
			reached, resume := make(chan struct{}), make(chan struct{})
			var once sync.Once
			server.Auth.Now = func() time.Time { once.Do(func() { close(reached); <-resume }); return epoch }
			req := httptest.NewRequest("POST", "/api/v1/admin/users/"+targetID.String()+"/enable", nil)
			req.AddCookie(cookie)
			mux := NewMux(server.Auth, nil, nil, nil, nil, nil, nil, nil, false)
			rec := httptest.NewRecorder()
			done := make(chan struct{})
			go func() { defer close(done); mux.ServeHTTP(rec, req) }()
			<-reached
			var e *auth.AdminError
			switch revocation {
			case "role":
				e = super.SetUserRole(context.Background(), adminID, actorID, false)
			case "disabled":
				e = super.SetUserEnabled(context.Background(), adminID, actorID, false)
			case "password-reset":
				_, e = super.ResetUserPassword(context.Background(), adminID, actorID)
			}
			if e != nil {
				close(resume)
				<-done
				t.Fatal(e)
			}
			if e := super.SetUserEnabled(context.Background(), adminID, targetID, false); e != nil {
				close(resume)
				<-done
				t.Fatal(e)
			}
			close(resume)
			<-done
			if rec.Code != http.StatusForbidden {
				t.Errorf("stale request: HTTP %d %s", rec.Code, rec.Body.String())
			}
			want := map[string]string{"role": auth.CodeForbidden, "disabled": auth.CodeAccountDisabled, "password-reset": auth.CodePasswordResetRequired}[revocation]
			if !strings.Contains(rec.Body.String(), want) {
				t.Errorf("missing error %s: %s", want, rec.Body.String())
			}
			_, state, _, _ := readUserFields(t, db, prefix, "target")
			if state != auth.StateDisabled {
				t.Errorf("stale request re-enabled target: %s", state)
			}
		})
	}
}
