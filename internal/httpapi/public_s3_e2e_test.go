package httpapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"zonevault/internal/files"
	"zonevault/internal/s3"
	"zonevault/internal/s3sync"
)

// publicS3Config 只从显式指定的本机私有文件读取，不能输出整个结构或请求体。
type publicS3Config struct {
	Endpoint        string `json:"endpoint"`
	Bucket          string `json:"bucket"`
	Region          string `json:"region"`
	AccessKeyID     string `json:"accessKeyId"`
	SecretAccessKey string `json:"secretAccessKey"`
}

type publicS3CLI struct {
	cfg publicS3Config
	dir string
	env []string
}

func (c publicS3CLI) run(args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	base := []string{"--endpoint-url", c.cfg.Endpoint, "--region", c.cfg.Region, "--output", "json"}
	cmd := exec.CommandContext(ctx, "aws", append(base, args...)...)
	cmd.Env = c.env
	data, err := cmd.CombinedOutput()
	if err != nil {
		// CLI 通常不打印凭据，但错误路径仍显式脱敏。
		message := strings.ReplaceAll(string(data), c.cfg.SecretAccessKey, "[REDACTED]")
		message = strings.ReplaceAll(message, c.cfg.AccessKeyID, "[REDACTED]")
		return nil, fmt.Errorf("AWS CLI %s: %w: %s", args[0], err, message)
	}
	return data, nil
}

func (c publicS3CLI) must(t *testing.T, args ...string) []byte {
	t.Helper()
	data, err := c.run(args...)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func (c publicS3CLI) keys() ([]string, error) {
	data, err := c.run("s3api", "list-objects-v2", "--bucket", c.cfg.Bucket)
	if err != nil {
		return nil, err
	}
	var response struct {
		Contents []struct{ Key string }
	}
	if err := json.Unmarshal(data, &response); err != nil {
		return nil, err
	}
	keys := make([]string, 0, len(response.Contents))
	for _, item := range response.Contents {
		keys = append(keys, item.Key)
	}
	return keys, nil
}

func (c publicS3CLI) multipart() ([]struct{ Key, UploadID string }, error) {
	data, err := c.run("s3api", "list-multipart-uploads", "--bucket", c.cfg.Bucket)
	if err != nil {
		return nil, err
	}
	var out struct {
		Uploads []struct{ Key, UploadID string }
	}
	err = json.Unmarshal(data, &out)
	return out.Uploads, err
}

func (c publicS3CLI) put(t *testing.T, key string, data []byte) {
	t.Helper()
	path := filepath.Join(c.dir, "upload.bin")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	c.must(t, "s3", "cp", path, "s3://"+c.cfg.Bucket+"/"+key, "--only-show-errors")
}

func (c publicS3CLI) assertContent(t *testing.T, key string, want []byte) {
	t.Helper()
	path := filepath.Join(c.dir, "download.bin")
	c.must(t, "s3api", "get-object", "--bucket", c.cfg.Bucket, "--key", key, path)
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != len(want) || sha256.Sum256(got) != sha256.Sum256(want) {
		t.Fatalf("remote SHA-256/size mismatch: key=%s gotBytes=%d wantBytes=%d gotSHA256=%x wantSHA256=%x", key, len(got), len(want), sha256.Sum256(got), sha256.Sum256(want))
	}
}

// cleanup 只清理本轮前缀；目录占位必须在子对象之后删除。
func (c publicS3CLI) cleanup(t *testing.T, prefix string) {
	t.Helper()
	data, err := c.run("s3api", "list-multipart-uploads", "--bucket", c.cfg.Bucket, "--prefix", prefix)
	if err != nil {
		t.Errorf("list unfinished multipart: %v", err)
	} else {
		var response struct {
			Uploads []struct{ Key, UploadID string }
		}
		if err := json.Unmarshal(data, &response); err != nil {
			t.Error(err)
		}
		for _, upload := range response.Uploads {
			if !strings.HasPrefix(upload.Key, prefix) {
				t.Error("multipart list returned a foreign key")
				continue
			}
			if _, err := c.run("s3api", "abort-multipart-upload", "--bucket", c.cfg.Bucket, "--key", upload.Key, "--upload-id", upload.UploadID); err != nil {
				t.Error(err)
			}
		}
		check, err := c.run("s3api", "list-multipart-uploads", "--bucket", c.cfg.Bucket, "--prefix", prefix)
		if err != nil {
			t.Errorf("recheck unfinished multipart: %v", err)
		} else {
			response.Uploads = nil
			if err := json.Unmarshal(check, &response); err != nil {
				t.Error(err)
			}
			if len(response.Uploads) != 0 {
				t.Errorf("unfinished multipart sessions remain=%d", len(response.Uploads))
			}
		}
	}
	keys, err := c.keys()
	if err != nil {
		t.Error(err)
		return
	}
	sort.Slice(keys, func(i, j int) bool { return len(keys[i]) > len(keys[j]) })
	for _, key := range keys {
		if strings.HasPrefix(key, prefix) {
			if _, err := c.run("s3api", "delete-object", "--bucket", c.cfg.Bucket, "--key", key); err != nil {
				t.Error(err)
			}
		}
	}
	keys, err = c.keys()
	if err != nil {
		t.Error(err)
		return
	}
	for _, key := range keys {
		if strings.HasPrefix(key, prefix) {
			t.Errorf("test object remains: %s", key)
		}
	}
	t.Logf("public S3 cleanup checked; bucket objects remaining=%d", len(keys))
}

// newPublicS3CLI 复用私有配置与独立 CLI 装配，不主动创建或清理远端对象。
func newPublicS3CLI(t *testing.T) publicS3CLI {
	t.Helper()
	configPath := os.Getenv("ZONEVAULT_PUBLIC_S3_CONFIG")
	if configPath == "" {
		t.Skip("set ZONEVAULT_PUBLIC_S3_CONFIG to an authorized private test configuration")
	}
	if _, err := exec.LookPath("aws"); err != nil {
		t.Fatal("public S3 integration requires the installed AWS CLI")
	}
	info, err := os.Stat(configPath)
	if err != nil || info.Mode().Perm()&0077 != 0 {
		t.Fatal("public S3 config must exist and be private (0600)")
	}
	raw, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	var cfg publicS3Config
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatal("invalid public S3 config")
	}
	if cfg.Endpoint != "https://11ce74d0f7d97df11edb7cd9b5f82eef.r2.cloudflarestorage.com" || cfg.Bucket != "zonevault" || cfg.AccessKeyID == "" || cfg.SecretAccessKey == "" {
		t.Fatal("config is not the authorized public S3 test bucket")
	}
	if cfg.Region == "" {
		cfg.Region = "auto"
	}
	dir := t.TempDir()
	cliConfig := filepath.Join(dir, "aws-config")
	if err := os.WriteFile(cliConfig, []byte("[default]\ns3 =\n    addressing_style = path\n    signature_version = s3v4\n    multipart_threshold = 5MB\n    multipart_chunksize = 5MB\n"), 0600); err != nil {
		t.Fatal(err)
	}
	cli := publicS3CLI{cfg: cfg, dir: dir}
	for _, value := range os.Environ() {
		if !strings.HasPrefix(value, "AWS_") {
			cli.env = append(cli.env, value)
		}
	}
	cli.env = append(cli.env, "AWS_ACCESS_KEY_ID="+cfg.AccessKeyID, "AWS_SECRET_ACCESS_KEY="+cfg.SecretAccessKey,
		"AWS_CONFIG_FILE="+cliConfig, "AWS_SHARED_CREDENTIALS_FILE="+filepath.Join(dir, "no-credentials"),
		"AWS_REQUEST_CHECKSUM_CALCULATION=when_required", "AWS_EC2_METADATA_DISABLED=true", "AWS_PAGER=")
	return cli
}

// TestPublicS3SyncHTTP 是显式启用的公网集成验证工具。默认 make test 不访问公网；
// 使用真实 HTTP 路由、SQLite 迁移、缓存和写入 worker，本地设备为合成 zone。
func TestPublicS3SyncHTTP(t *testing.T) {
	cli := newPublicS3CLI(t)
	cfg := cli.cfg
	keys, err := cli.keys()
	if err != nil {
		t.Fatal(err)
	}
	// 生产同步覆盖整桶；空桶前置检查避免将其他测试的数据纳入本轮基线。
	uploads, err := cli.multipart()
	if err != nil {
		t.Fatal(err)
	}
	if len(keys) != 0 || len(uploads) != 0 {
		t.Fatal("public test bucket is not empty; leave all existing data untouched")
	}
	runPrefix := "zonevault-e2e-" + uuid.NewString() + "-"
	t.Cleanup(func() { cli.cleanup(t, runPrefix) })
	t.Logf("public S3 run prefix=%s", runPrefix)

	db, tablePrefix := newFixture(t)
	insertUser(t, db, tablePrefix, "public-s3-test", "isolated test password")
	s := newFileTestServer(t, db, tablePrefix, epoch)
	s.S3 = &s3.Service{DB: db, Files: s.Files, CredentialsTable: tablePrefix + "s3_credentials", BucketsTable: tablePrefix + "buckets"}
	s.S3Sync = &s3sync.Service{DB: db, Files: s.Files, S3: s.S3, UploadCache: s.UploadCache, ZoneWrite: s.ZoneWrite,
		TargetsTable: tablePrefix + "s3_sync_targets", BaselineTable: tablePrefix + "s3_sync_baseline_entries"}
	s.S3Sync.InstallPublisher()
	server := httptest.NewServer(NewMux(s.Auth, s.Devices, s.Files, s.UploadCache, s.ZoneWrite, s.Messages, s.S3, s.S3Sync, false))
	t.Cleanup(server.Close)
	client := &http.Client{Timeout: 3 * time.Minute}
	var cookie *http.Cookie
	request := func(method, path string, body io.Reader, contentType string, want int) []byte {
		t.Helper()
		req, err := http.NewRequest(method, server.URL+path, body)
		if err != nil {
			t.Fatal(err)
		}
		if cookie != nil {
			req.AddCookie(cookie)
		}
		if contentType != "" {
			req.Header.Set("Content-Type", contentType)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("HTTP %s %s: %v", method, path, err)
		}
		defer resp.Body.Close()
		data, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != want {
			t.Fatalf("HTTP %s %s status=%d want=%d", method, path, resp.StatusCode, want)
		}
		if path == "/api/v1/auth/login" {
			for _, item := range resp.Cookies() {
				cookie = item
			}
		}
		return data
	}
	jsonRequest := func(method, path string, input any, want int, output any) {
		t.Helper()
		var body io.Reader
		if input != nil {
			encoded, err := json.Marshal(input)
			if err != nil {
				t.Fatal("encode integration request")
			}
			body = bytes.NewReader(encoded)
		}
		data := request(method, path, body, "application/json", want)
		if output != nil && json.Unmarshal(data, output) != nil {
			t.Fatal("decode integration response")
		}
	}
	jsonRequest("POST", "/api/v1/auth/login", map[string]string{"username": "public-s3-test", "password": "isolated test password"}, 200, nil)
	ownerID := idOf(t, db, tablePrefix, "public-s3-test")
	var root files.Node
	jsonRequest("POST", "/api/v1/files/folders", map[string]string{"name": "public-s3"}, 201, &root)
	var bucket s3.Bucket
	jsonRequest("POST", "/api/v1/s3/buckets", map[string]any{"name": "public-s3", "rootFileId": root.ID}, 201, &bucket)
	targetInput := map[string]any{"bucketId": bucket.ID, "endpoint": cfg.Endpoint, "remoteBucket": cfg.Bucket,
		"accessKeyId": cfg.AccessKeyID, "secretAccessKey": cfg.SecretAccessKey, "region": cfg.Region}
	jsonRequest("POST", "/api/v1/s3-sync/targets/test-connection", targetInput, 200, nil)
	var target s3sync.Target
	jsonRequest("POST", "/api/v1/s3-sync/targets", targetInput, 201, &target)
	targetPath := "/api/v1/s3-sync/targets/" + target.ID.String()
	localNode := func(key string) (files.Node, bool) {
		t.Helper()
		parent := root.ID
		parts := strings.Split(key, "/")
		for i, part := range parts {
			node, found := s.Files.FindChild(context.Background(), ownerID, &parent, part)
			if !found || i == len(parts)-1 {
				return node, found
			}
			parent = node.ID
		}
		return files.Node{}, false
	}
	putLocal := func(key string, content []byte) {
		t.Helper()
		parent := root.ID
		parts := strings.Split(key, "/")
		for _, part := range parts[:len(parts)-1] {
			node, found := s.Files.FindChild(context.Background(), ownerID, &parent, part)
			if !found {
				jsonRequest("POST", "/api/v1/files/folders", map[string]any{"name": part, "parentId": parent}, 201, &node)
			}
			parent = node.ID
		}
		if node, found := localNode(key); found {
			request("DELETE", "/api/v1/files/"+node.ID.String(), nil, "", 204)
		}
		body, kind := buildMultipartUpload(t, fmt.Sprintf("%x", sha256.Sum256(content)), parent.String(), parts[len(parts)-1], string(content))
		request("POST", "/api/v1/files/upload", body, kind, 202)
		drainQueue(t, s)
	}
	assertLocal := func(key string, want []byte) {
		t.Helper()
		node, found := localNode(key)
		if !found {
			t.Fatalf("local object missing: %s", key)
		}
		data := request("GET", "/api/v1/files/"+node.ID.String()+"/content", nil, "", 200)
		if len(data) != len(want) || sha256.Sum256(data) != sha256.Sum256(want) {
			t.Fatalf("local HTTP download SHA-256/size mismatch: %s", key)
		}
	}
	run := func(wantUp, wantDown, wantDeleteLocal, wantDeleteRemote int) {
		t.Helper()
		keys, err := cli.keys()
		if err != nil {
			t.Fatal(err)
		}
		for _, key := range keys {
			if !strings.HasPrefix(key, runPrefix) {
				t.Fatal("foreign object appeared; stop before synchronization")
			}
		}
		var preview s3sync.PreviewResult
		jsonRequest("GET", targetPath+"/preview", nil, 200, &preview)
		if preview.Uploaded != wantUp || preview.Downloaded != wantDown || preview.DeletedLocal != wantDeleteLocal || preview.DeletedRemote != wantDeleteRemote || len(preview.Conflicts) != 0 {
			t.Errorf("unexpected preview counts: up=%d down=%d deleteLocal=%d deleteRemote=%d conflicts=%d", preview.Uploaded, preview.Downloaded, preview.DeletedLocal, preview.DeletedRemote, len(preview.Conflicts))
		}
		var result s3sync.RunResult
		jsonRequest("POST", targetPath+"/run", nil, 200, &result)
		failures := strings.ReplaceAll(fmt.Sprint(result.Failed), cfg.SecretAccessKey, "[REDACTED]")
		failures = strings.ReplaceAll(failures, cfg.AccessKeyID, "[REDACTED]")
		t.Logf("sync result uploaded=%d downloaded=%d deletedLocal=%d deletedRemote=%d conflicts=%d failed=%s", result.Uploaded, result.Downloaded, result.DeletedLocal, result.DeletedRemote, len(result.Conflicts), failures)
		if len(result.Failed) != 0 || len(result.Conflicts) != 0 || result.Uploaded != wantUp || result.Downloaded != wantDown || result.DeletedLocal != wantDeleteLocal || result.DeletedRemote != wantDeleteRemote {
			t.Fatal("unexpected public synchronization result")
		}
		drainQueue(t, s)
	}
	smallLocal, smallRemote := bytes.Repeat([]byte("local!"), 683), bytes.Repeat([]byte("remote"), 683)
	largeLocal, largeRemote := bytes.Repeat([]byte("L"), 11<<20), bytes.Repeat([]byte("R"), 11<<20)
	for i := range largeLocal {
		// 每个 5 MiB 分段使用不同字节，完整哈希同时发现错序和重复分段。
		largeLocal[i] += byte(i / (5 << 20))
		largeRemote[i] += byte(i / (5 << 20))
	}
	localSmallKey, remoteSmallKey := runPrefix+"local-small.bin", runPrefix+"remote-small.bin"
	localLargeKey, remoteLargeKey := runPrefix+"local-large.bin", runPrefix+"remote-large.bin"
	localNestedKey, remoteNestedKey := runPrefix+"local-dir/nested.txt", runPrefix+"remote-dir/nested.txt"
	putLocal(localNestedKey, smallLocal)
	cli.put(t, remoteNestedKey, smallRemote)
	run(1, 1, 0, 0)
	cli.assertContent(t, localNestedKey, smallLocal)
	assertLocal(remoteNestedKey, smallRemote)
	run(0, 0, 0, 0)

	putLocal(localSmallKey, smallLocal)
	putLocal(localLargeKey, largeLocal)
	cli.put(t, remoteSmallKey, smallRemote)
	cli.put(t, remoteLargeKey, largeRemote)
	run(2, 2, 0, 0)
	cli.assertContent(t, localSmallKey, smallLocal)
	cli.assertContent(t, localLargeKey, largeLocal)
	assertLocal(remoteSmallKey, smallRemote)
	assertLocal(remoteLargeKey, largeRemote)
	for _, key := range []string{localLargeKey, remoteLargeKey} {
		var head struct{ ETag string }
		if err := json.Unmarshal(cli.must(t, "s3api", "head-object", "--bucket", cfg.Bucket, "--key", key), &head); err != nil {
			t.Fatal(err)
		}
		// 兼容服务的 ETag 不必采用 AWS 的 -N 格式；不把 ETag 当内容校验和。
		t.Logf("large object verified (5 MiB multipart threshold) key=%s etag=%s size=%d", key, head.ETag, 11<<20)
	}
	run(0, 0, 0, 0)

	updatedLocal, updatedRemote := []byte("local update"), []byte("remote update")
	putLocal(localSmallKey, updatedLocal)
	cli.put(t, remoteSmallKey, updatedRemote)
	run(1, 1, 0, 0)
	cli.assertContent(t, localSmallKey, updatedLocal)
	assertLocal(remoteSmallKey, updatedRemote)
	run(0, 0, 0, 0)
	node, found := localNode(localSmallKey)
	if !found {
		t.Fatal("local deletion candidate missing")
	}
	request("DELETE", "/api/v1/files/"+node.ID.String(), nil, "", 204)
	cli.must(t, "s3api", "delete-object", "--bucket", cfg.Bucket, "--key", remoteSmallKey)
	run(0, 0, 1, 1)
	if _, found := localNode(remoteSmallKey); found {
		t.Fatal("remote deletion did not propagate locally")
	}
	keys, err = cli.keys()
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range keys {
		if key == localSmallKey {
			t.Fatal("local deletion did not propagate remotely")
		}
	}
	run(0, 0, 0, 0)
}
