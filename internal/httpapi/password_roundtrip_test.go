package httpapi

import (
	"encoding/json"
	"fmt"
	"testing"
)

func TestPasswordWhitespaceHTTPRoundTrip(t *testing.T) {
	for _, forced := range []bool{false, true} {
		t.Run(fmt.Sprint(forced), func(t *testing.T) {
			db, prefix := newFixture(t)
			insertUser(t, db, prefix, "admin", "synthetic-pass", withAdmin())
			s := newTestServer(db, prefix, epoch)
			adminCookie := loginAndGetCookie(t, s, "admin", "synthetic-pass")
			encode := func(v any) string {
				b, e := json.Marshal(v)
				if e != nil {
					t.Fatal(e)
				}
				return string(b)
			}
			password := " \t synthetic-pass \n"
			body := encode(map[string]any{"username": "padded", "password": password, "isAdmin": false, "mustChangePassword": forced})
			created := doAdminRequest(t, s, s.handleCreateUser, "POST", "/api/v1/admin/users", adminCookie, body, "")
			if created.Code != 201 {
				t.Fatalf("create: %d %s", created.Code, created.Body.String())
			}
			logged := doLogin(t, s, encode(map[string]string{"username": "padded", "password": password}))
			if logged.Code != 200 {
				t.Fatalf("login: %d %s", logged.Code, logged.Body.String())
			}
			cookie := logged.Result().Cookies()[0]
			// 已接受的纯空白密码按原值比较，长度要求与创建/改密一致，不新增密码策略。
			newPassword := "        "
			changed := doAdminRequest(t, s, s.handleChangePassword, "POST", "/api/v1/auth/change-password", cookie, encode(map[string]string{"currentPassword": password, "newPassword": newPassword}), "")
			if changed.Code != 200 {
				t.Fatalf("change: %d %s", changed.Code, changed.Body.String())
			}
			logged = doLogin(t, s, encode(map[string]string{"username": "padded", "password": newPassword}))
			if logged.Code != 200 {
				t.Fatalf("new login: %d %s", logged.Code, logged.Body.String())
			}
			var result loginResponse
			if err := json.Unmarshal(logged.Body.Bytes(), &result); err != nil {
				t.Fatal(err)
			}
			if result.MustChangePassword {
				t.Fatal("forced change not cleared")
			}
			rejected := doLogin(t, s, encode(map[string]string{"username": "padded", "password": ""}))
			if rejected.Code != 400 {
				t.Fatalf("empty password: %d", rejected.Code)
			}
		})
	}
}
