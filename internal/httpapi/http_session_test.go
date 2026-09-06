package httpapi

import (
	"crypto/tls"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

// 用 CookieJar 模拟普通 LAN HTTP，而不是直接 AddCookie 绕过 Secure 限制。
func TestLANHTTPSessionRoundTrip(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "member", "correct horse")
	s := newTestServer(db, prefix, epoch)
	u, _ := url.Parse("http://192.0.2.1:28282/")
	jar, _ := cookiejar.New(nil)
	login := doLogin(t, s, `{"username":"member","password":"correct horse"}`)
	if login.Code != http.StatusOK {
		t.Fatalf("login status = %d", login.Code)
	}
	jar.SetCookies(u, login.Result().Cookies())
	cookies := jar.Cookies(u)
	if len(cookies) != 1 {
		t.Fatal("HTTP session cookie was not retained")
	}
	for i := 0; i < 2; i++ {
		if rec := doSession(t, s, cookies[0]); rec.Code != http.StatusOK {
			t.Fatalf("session check %d = %d", i, rec.Code)
		}
	}
	req := httptest.NewRequest("POST", u.String()+"api/v1/auth/logout", nil)
	req.AddCookie(cookies[0])
	rec := httptest.NewRecorder()
	s.handleLogout(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("logout = %d", rec.Code)
	}
	jar.SetCookies(u, rec.Result().Cookies())
	if len(jar.Cookies(u)) != 0 {
		t.Fatal("logout did not clear HTTP cookie")
	}
	if rec := doSession(t, s, cookies[0]); rec.Code != http.StatusUnauthorized {
		t.Fatalf("old session remains valid: %d", rec.Code)
	}
}

func TestSessionCookieTransportPolicy(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "member", "correct horse")
	for _, tc := range []struct {
		name                             string
		configured, tls, forwarded, want bool
	}{
		{"lan-http", false, false, false, false},
		{"direct-tls", false, true, false, true},
		{"nginx-https", true, false, true, true},
		{"spoofed-forwarded-header", false, false, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newTestServer(db, prefix, epoch)
			s.CookieSecure = tc.configured
			for _, path := range []string{"login", "logout"} {
				req := httptest.NewRequest("POST", "http://192.0.2.1/api/v1/auth/"+path,
					strings.NewReader(`{"username":"member","password":"correct horse"}`))
				if tc.tls {
					req.TLS = &tls.ConnectionState{}
				}
				if tc.forwarded {
					req.Header.Set("X-Forwarded-Proto", "https")
				}
				rec := httptest.NewRecorder()
				if path == "login" {
					s.handleLogin(rec, req)
				} else {
					s.handleLogout(rec, req)
				}
				cookies := rec.Result().Cookies()
				if rec.Code != http.StatusOK || len(cookies) != 1 {
					t.Fatalf("%s = %d, cookies=%d", path, rec.Code, len(cookies))
				}
				c := cookies[0]
				if c.Secure != tc.want || !c.HttpOnly || c.SameSite != http.SameSiteLaxMode || c.Path != "/" {
					t.Fatalf("%s cookie policy mismatch (Secure=%v)", path, c.Secure)
				}
			}
		})
	}
}
