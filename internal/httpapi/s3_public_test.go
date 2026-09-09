package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestDecodePublicRead(t *testing.T) {
	for _, body := range []string{"", "{}", "null", "[]", `{"publicRead":null}`, `{"publicRead":1}`, `{"publicRead":"true"}`, `{"publicRead":true,"publicRead":false}`, `{"publicRead":true,"ownerId":"x"}`, `{"PublicRead":true}`, `{"publicRead":true} {}`} {
		if _, err := decodePublicRead(strings.NewReader(body)); err == nil {
			t.Errorf("接受了非法请求 %s", body)
		}
	}
	for _, body := range []string{`{"publicRead":true}`, ` { "publicRead": false } `} {
		if _, err := decodePublicRead(strings.NewReader(body)); err != nil {
			t.Errorf("拒绝合法请求 %s", body)
		}
	}
}

func TestS3PublicReadManagement(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "member", "correct horse")
	insertUser(t, db, prefix, "other", "correct horse")
	s := newS3TestServer(t, db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "member", "correct horse")
	otherCookie := loginAndGetCookie(t, s, "other", "correct horse")
	owner := idOf(t, db, prefix, "member")
	root, err := s.Files.CreateFolder(testCtx(t), owner, nil, "图片")
	if err != nil {
		t.Fatal(err)
	}
	b, serr := s.S3.CreateBucket(testCtx(t), owner, "images", root.ID)
	if serr != nil {
		t.Fatal(serr)
	}
	for _, tc := range []struct {
		body   string
		cookie *http.Cookie
		status int
	}{
		{`{"publicRead":true}`, nil, 401},
		{`{"publicRead":true}`, otherCookie, 404},
		{`{}`, cookie, 400},
		{`{"publicRead":true,"publicRead":false}`, cookie, 400},
		{`{"publicRead":true}` + strings.Repeat(" ", 4096), cookie, 400},
		{`{"publicRead":true}`, cookie, 200},
		{`{"publicRead":true}`, cookie, 200},
		{`{"publicRead":false}`, cookie, 200},
	} {
		req := httptest.NewRequest("PUT", "/api/v1/s3/buckets/"+b.ID.String()+"/public-read", strings.NewReader(tc.body))
		if tc.cookie != nil {
			req.AddCookie(tc.cookie)
		}
		rec := httptest.NewRecorder()
		NewMux(s.Auth, s.Devices, s.Files, s.UploadCache, s.ZoneWrite, s.Messages, s.S3, s.S3Sync, s.CookieSecure).ServeHTTP(rec, req)
		if rec.Code != tc.status {
			t.Fatalf("%s: %d %s", tc.body, rec.Code, rec.Body.String())
		}
		if tc.status == 200 {
			var got struct {
				PublicRead bool `json:"publicRead"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			if got.PublicRead != strings.Contains(tc.body, "true") {
				t.Fatal("状态响应不匹配")
			}
		}
	}
	list := doAdminRequest(t, s, s.handleListS3Buckets, "GET", "/api/v1/s3/buckets", cookie, "", "")
	if !strings.Contains(list.Body.String(), `"publicRead":false`) {
		t.Fatal(list.Body.String())
	}
}
