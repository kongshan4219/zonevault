package s3api

import (
	"context"
	"encoding/xml"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestPublicObjectAccess(t *testing.T) {
	env := newObjectTestEnv(t, handlerTestEpoch)
	ctx := context.Background()
	access, secret := mustCreateCredential(t, env.testHandlerEnv, testOwnerID)
	root := mustHandlerFolder(t, env.files, testOwnerID, nil, "图片")
	b, err := env.s3.CreateBucket(ctx, testOwnerID, "images", root.ID)
	if err != nil {
		t.Fatal(err)
	}
	const target = "http://s3.example.internal/images/cat.png"
	put := httptest.NewRecorder()
	env.handler.ServeHTTP(put, env.signedObjectRequest(t, access, secret, handlerTestEpoch, "PUT", target, []byte("0123456789")))
	if put.Code != 200 {
		t.Fatal(put.Body.String())
	}
	env.drainQueue(t)
	request := func(method, url string, headers map[string]string, status int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, url, nil)
		for k, v := range headers {
			r.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		env.handler.ServeHTTP(rec, r)
		if rec.Code != status {
			t.Fatalf("%s %s: %d want %d: %s", method, url, rec.Code, status, rec.Body.String())
		}
		if method == "HEAD" && rec.Body.Len() != 0 {
			t.Fatal("HEAD 包含响应体")
		}
		return rec
	}
	request("GET", target, nil, 403)
	if err := env.s3.SetPublicRead(ctx, testOwnerID, b.ID, true); err != nil {
		t.Fatal(err)
	}
	get := request("GET", target, nil, 200)
	if get.Body.String() != "0123456789" || get.Header().Get("Content-Type") != "image/png" || !strings.HasPrefix(get.Header().Get("Content-Disposition"), "inline;") || get.Header().Get("Cache-Control") != "no-cache" {
		t.Fatalf("图片响应: %v %s", get.Header(), get.Body.String())
	}
	request("HEAD", target, nil, 200)
	rangeRec := request("GET", target, map[string]string{"Range": "bytes=2-4"}, 206)
	if rangeRec.Body.String() != "234" {
		t.Fatal(rangeRec.Body.String())
	}
	etag := get.Header().Get("ETag")
	if etag == "" {
		t.Fatal("缺少 ETag")
	}
	request("GET", target, map[string]string{"If-None-Match": etag}, 304)
	oob := request("GET", target, map[string]string{"Range": "bytes=99-100"}, 416)
	if oob.Header().Get("Cache-Control") != "no-cache" {
		t.Fatal("Range 错误响应遗漏缓存验证约束")
	}
	// 匿名读取和签名读取共用 serveObjectContent,416 的 XML 信封在这条路径上
	// 同样生效(2026-09-20 修复,见 docs/slices/28-range-reads.md §8)。
	var oobErr xmlError
	if err := xml.Unmarshal(oob.Body.Bytes(), &oobErr); err != nil || oobErr.Code != "InvalidRange" {
		t.Fatalf("匿名 416 响应体不是 InvalidRange XML 信封: err=%v body=%q", err, oob.Body.String())
	}
	request("HEAD", target, map[string]string{"Range": "bytes=99-100"}, 416)
	// 合法签名仍使用原来的所有者权限和二进制读取契约。
	ownerRec := httptest.NewRecorder()
	env.handler.ServeHTTP(ownerRec, env.signedObjectRequest(t, access, secret, handlerTestEpoch, "GET", target, nil))
	if ownerRec.Code != 200 || ownerRec.Header().Get("Content-Type") != "application/octet-stream" {
		t.Fatal("签名读取契约改变")
	}
	otherAccess, otherSecret := mustCreateCredential(t, env.testHandlerEnv, testOwnerID2)
	otherRec := httptest.NewRecorder()
	env.handler.ServeHTTP(otherRec, env.signedObjectRequest(t, otherAccess, otherSecret, handlerTestEpoch, "GET", target, nil))
	if otherRec.Code != 404 {
		t.Fatalf("他人签名被降级为匿名: %d", otherRec.Code)
	}
	// 编码文件名应按 key 定位，不得变成查询参数或重复解码。
	encodedTarget := "http://s3.example.internal/images/" + url.PathEscape("猫 #?%.png")
	// 通过文件服务创建另一个引用，覆盖从 Web 进入桶的文件也可公开读取。
	original, exists := env.files.FindChild(ctx, testOwnerID, &root.ID, "cat.png")
	if !exists || original.ContentID == nil {
		t.Fatal("测试原文件缺失")
	}
	if _, err := env.files.CreateFile(ctx, testOwnerID, &root.ID, "猫 #?%.png", original.SizeBytes, *original.ContentID); err != nil {
		t.Fatal(err)
	}
	if rec := request("GET", encodedTarget, nil, 200); rec.Body.String() != "0123456789" {
		t.Fatal("编码 key 读取错误")
	}
	mustHandlerFolder(t, env.files, testOwnerID, &root.ID, "folder")
	request("GET", "http://s3.example.internal/images/folder", nil, 404)
	originalMounts := env.zoneWrite.Devices.Storage.ProcMountsPath
	env.zoneWrite.Devices.Storage.ProcMountsPath = writeMountsFile(t, "")
	request("GET", target, nil, 503)
	request("HEAD", target, nil, 503)
	env.zoneWrite.Devices.Storage.ProcMountsPath = originalMounts
	for _, method := range []string{"GET", "HEAD"} {
		request(method, target, map[string]string{"Authorization": ""}, 403)
		request(method, target, map[string]string{"Authorization": "invalid"}, 403)
		request(method, target+"?X-Amz-Signature=invalid", nil, 403)
		request(method, target+"?acl", nil, 501)
		request(method, "http://s3.example.internal/images/missing", nil, 404)
		request(method, "http://s3.example.internal/absent/cat.png", nil, 403)
		request(method, "http://s3.example.internal/images/%2e%2e/cat.png", nil, 400)
		request(method, "http://s3.example.internal/images/a//cat.png", nil, 400)
		request(method, "http://s3.example.internal/images", nil, 403)
	}
	for _, method := range []string{"PUT", "POST", "DELETE"} {
		request(method, target, nil, 403)
	}
	request("GET", "http://s3.example.internal/images?list-type=2", nil, 403)
	// 桶公开不会自动开启单文件分享，单文件分享也不依赖桶开关。
	node, found := env.files.FindChild(ctx, testOwnerID, &root.ID, "cat.png")
	if !found || node.Share != nil {
		t.Fatal("桶开关修改了单文件状态")
	}
	shared, ferr := env.files.SetShare(ctx, testOwnerID, node.ID, nil)
	if ferr != nil {
		t.Fatal(ferr)
	}
	if err := env.s3.SetPublicRead(ctx, testOwnerID, b.ID, false); err != nil {
		t.Fatal(err)
	}
	request("GET", target, map[string]string{"If-None-Match": etag}, 403)
	if _, ferr := env.files.GetSharedContent(ctx, shared.Share.Token); ferr != nil {
		t.Fatal(ferr)
	}
	if err := env.s3.DeleteBucket(ctx, testOwnerID, b.ID); err != nil {
		t.Fatal(err)
	}
	request("GET", target, nil, 403)
}
