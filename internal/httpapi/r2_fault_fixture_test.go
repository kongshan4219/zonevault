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
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/smithy-go/middleware"
	"github.com/google/uuid"

	"zonevault/internal/files"
	"zonevault/internal/messages"
	"zonevault/internal/s3"
	"zonevault/internal/s3sync"
)

type r2Baseline struct{ MD5, ETag string }
type r2Receipt struct {
	Task, Key, MD5, ETag string
	State                int
}
type r2Queue struct {
	ID, Path, SHA256 string
	Size             int64
}
type r2Snapshot struct {
	Label          string                `json:"label"`
	Baseline       map[string]r2Baseline `json:"baseline"`
	Receipts       []r2Receipt           `json:"receipts"`
	Queue          []r2Queue             `json:"queue"`
	Cache          map[string]int64      `json:"physicalCache"`
	Remaining      uint64                `json:"remaining"`
	LastSyncAt     any                   `json:"lastSyncAt"`
	LastSyncFailed bool                  `json:"lastSyncFailed"`
	Files          map[string]string     `json:"filesMD5"`
	Messages       int                   `json:"failureMessages"`
}

type r2FaultFixture struct {
	t                           *testing.T
	cli                         publicS3CLI
	prefix, tables, evidenceDir string
	server                      *httptest.Server
	s                           *Server
	client                      *http.Client
	net                         *r2FaultClient
	owner                       uuid.UUID
	root                        files.Node
	target                      s3sync.Target
	cookie                      *http.Cookie
	tick                        atomic.Int64
	active                      atomic.Int64
	mu                          sync.Mutex
	evidence                    []any
	step                        int
}

// 独立客户端的上传文件每次分配，允许屏障回调与主测试使用同一 CLI 装配。
func (c publicS3CLI) putBytes(key string, data []byte) error {
	f, err := os.CreateTemp(c.dir, "r2-upload-*")
	if err != nil {
		return err
	}
	name := f.Name()
	defer os.Remove(name)
	if _, err = f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	_, err = c.run("s3", "cp", name, "s3://"+c.cfg.Bucket+"/"+key, "--only-show-errors")
	return err
}

func newR2FaultFixture(t *testing.T, cli publicS3CLI, prefix, evidenceDir string) *r2FaultFixture {
	t.Helper()
	f := &r2FaultFixture{t: t, cli: cli, prefix: prefix, evidenceDir: evidenceDir, client: &http.Client{Timeout: 3 * time.Minute}}
	db, tablePrefix := newFixture(t)
	f.tables = tablePrefix
	insertUser(t, db, tablePrefix, "r2-fault-test", "isolated test password")
	f.owner = idOf(t, db, tablePrefix, "r2-fault-test")
	f.s = newFileTestServer(t, db, tablePrefix, epoch)
	f.s.Messages = &messages.Service{DB: db, Table: tablePrefix + "failure_messages"}
	f.s.ZoneWrite.Messages = f.s.Messages
	f.s.S3 = &s3.Service{DB: db, Files: f.s.Files, CredentialsTable: tablePrefix + "s3_credentials", BucketsTable: tablePrefix + "buckets"}
	f.net = &r2FaultClient{base: awshttp.NewBuildableClient().WithTimeout(90 * time.Second), endpoint: cli.cfg.Endpoint, bucket: cli.cfg.Bucket, prefix: prefix}
	f.s.S3Sync = &s3sync.Service{DB: db, Files: f.s.Files, S3: f.s.S3, UploadCache: f.s.UploadCache, ZoneWrite: f.s.ZoneWrite, TargetsTable: tablePrefix + "s3_sync_targets", BaselineTable: tablePrefix + "s3_sync_baseline_entries", Now: func() time.Time { return epoch.Add(time.Duration(f.tick.Load()) * time.Second) }}
	f.s.S3Sync.ClientOptions = []func(*awss3.Options){func(o *awss3.Options) {
		o.HTTPClient = f.net
		o.APIOptions = append(o.APIOptions, func(stack *middleware.Stack) error {
			return stack.Initialize.Add(middleware.InitializeMiddlewareFunc("R2TestSmallPages", func(ctx context.Context, in middleware.InitializeInput, next middleware.InitializeHandler) (middleware.InitializeOutput, middleware.Metadata, error) {
				if list, ok := in.Parameters.(*awss3.ListObjectsV2Input); ok {
					list.MaxKeys = aws.Int32(2)
				}
				return next.HandleInitialize(ctx, in)
			}), middleware.Before)
		})
	}}
	f.s.S3Sync.InstallPublisher()
	mux := NewMux(f.s.Auth, f.s.Devices, f.s.Files, f.s.UploadCache, f.s.ZoneWrite, f.s.Messages, f.s.S3, f.s.S3Sync, false)
	f.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/run") {
			f.active.Add(1)
			defer f.active.Add(-1)
		}
		mux.ServeHTTP(w, r)
	}))
	t.Cleanup(func() {
		defer func() {
			cli.cleanup(t, prefix)
			keys, err := cli.keys()
			if err != nil {
				t.Error(err)
			}
			uploads, uerr := cli.multipart()
			if uerr != nil {
				t.Error(uerr)
			}
			f.record(map[string]any{"phase": "cleanup-independent-recheck", "objects": keys, "multipart": uploads, "readable": err == nil && uerr == nil})
			for _, key := range keys {
				if strings.HasPrefix(key, prefix) {
					t.Error("owned object remains")
				}
			}
			for _, upload := range uploads {
				if strings.HasPrefix(upload.Key, prefix) {
					t.Error("owned multipart remains")
				}
			}
			f.writeEvidence()
		}()
		f.net.set(nil)
		f.server.Close()
		if f.target.ID != uuid.Nil {
			f.snapshot("before-cleanup")
		}
	})
	f.json("POST", "/api/v1/auth/login", map[string]string{"username": "r2-fault-test", "password": "isolated test password"}, 200, nil)
	f.json("POST", "/api/v1/files/folders", map[string]string{"name": "r2-fault"}, 201, &f.root)
	var bucket s3.Bucket
	f.json("POST", "/api/v1/s3/buckets", map[string]any{"name": "r2-fault", "rootFileId": f.root.ID}, 201, &bucket)
	f.json("POST", "/api/v1/s3-sync/targets", map[string]any{"bucketId": bucket.ID, "endpoint": cli.cfg.Endpoint, "remoteBucket": cli.cfg.Bucket, "region": cli.cfg.Region, "accessKeyId": cli.cfg.AccessKeyID, "secretAccessKey": cli.cfg.SecretAccessKey}, 201, &f.target)
	f.snapshot("initial")
	return f
}
func (f *r2FaultFixture) record(v any) {
	f.mu.Lock()
	f.evidence = append(f.evidence, v)
	f.mu.Unlock()
}
func (f *r2FaultFixture) redact(s string) string {
	for _, secret := range []string{f.cli.cfg.AccessKeyID, f.cli.cfg.SecretAccessKey} {
		if secret != "" {
			s = strings.ReplaceAll(s, secret, "[REDACTED]")
		}
	}
	return s
}
func (f *r2FaultFixture) writeEvidence() {
	if f.evidenceDir == "" {
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	out := map[string]any{"case": f.t.Name(), "prefix": f.prefix, "passed": !f.t.Failed(), "events": f.evidence, "wire": f.net.evidence(), "finishedAt": time.Now().UTC()}
	data, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		f.t.Error(err)
		return
	}
	path := filepath.Join(f.evidenceDir, strings.ReplaceAll(f.t.Name(), "/", "_")+".json")
	if err = os.WriteFile(path, []byte(f.redact(string(data))+"\n"), 0600); err != nil {
		f.t.Error(err)
	}
}
func (f *r2FaultFixture) request(ctx context.Context, method, path string, body io.Reader, contentType string) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, method, f.server.URL+path, body)
	if err != nil {
		return 0, nil, err
	}
	if f.cookie != nil {
		req.AddCookie(f.cookie)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	response, err := f.client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer response.Body.Close()
	data, err := io.ReadAll(response.Body)
	if path == "/api/v1/auth/login" {
		for _, cookie := range response.Cookies() {
			f.cookie = cookie
		}
	}
	return response.StatusCode, data, err
}
func (f *r2FaultFixture) json(method, path string, input any, want int, output any) {
	f.t.Helper()
	var body io.Reader
	if input != nil {
		data, err := json.Marshal(input)
		if err != nil {
			f.t.Fatal("encode request")
		}
		body = bytes.NewReader(data)
	}
	status, data, err := f.request(context.Background(), method, path, body, "application/json")
	if err != nil {
		f.t.Fatal(f.redact(err.Error()))
	}
	if status != want {
		f.t.Fatalf("HTTP %s %s status=%d want=%d", method, path, status, want)
	}
	if output != nil {
		if err = json.Unmarshal(data, output); err != nil {
			f.t.Fatal("decode response")
		}
	}
}
func (f *r2FaultFixture) key(name string) string { return f.prefix + name }
func (f *r2FaultFixture) path() string           { return "/api/v1/s3-sync/targets/" + f.target.ID.String() }
func (f *r2FaultFixture) scope() {
	f.t.Helper()
	keys, err := f.cli.keys()
	if err != nil {
		f.t.Fatal(err)
	}
	uploads, err := f.cli.multipart()
	if err != nil {
		f.t.Fatal(err)
	}
	for _, key := range keys {
		if !strings.HasPrefix(key, f.prefix) {
			f.t.Fatal("foreign object; do not sync")
		}
	}
	for _, upload := range uploads {
		if !strings.HasPrefix(upload.Key, f.prefix) {
			f.t.Fatal("foreign multipart; do not sync")
		}
	}
}
func (f *r2FaultFixture) sync(method string, want int) (s3sync.RunResult, []byte) {
	f.t.Helper()
	f.scope()
	f.tick.Add(1)
	f.step++
	phase := fmt.Sprintf("%02d-%s", f.step, method)
	f.net.setPhase(phase)
	suffix := "/run"
	if method == "GET" {
		suffix = "/preview"
	}
	status, data, err := f.request(context.Background(), method, f.path()+suffix, nil, "")
	if err != nil {
		f.t.Fatal(f.redact(err.Error()))
	}
	var value any
	if err = json.Unmarshal(data, &value); err != nil {
		f.t.Fatal("invalid sync JSON")
	}
	f.record(map[string]any{"phase": phase, "status": status, "response": value})
	if status != want {
		f.t.Fatalf("sync status=%d want=%d", status, want)
	}
	var result s3sync.RunResult
	if status == 200 {
		if err = json.Unmarshal(data, &result); err != nil {
			f.t.Fatal(err)
		}
		if result.Conflicts == nil || (method == "POST" && result.Failed == nil) {
			f.t.Fatal("null result arrays")
		}
		if method == "GET" {
			var obj map[string]any
			_ = json.Unmarshal(data, &obj)
			if _, ok := obj["failed"]; ok {
				f.t.Fatal("preview has failed")
			}
		}
	}
	f.snapshot(phase)
	return result, data
}
func (f *r2FaultFixture) run() s3sync.RunResult     { r, _ := f.sync("POST", 200); return r }
func (f *r2FaultFixture) preview() s3sync.RunResult { r, _ := f.sync("GET", 200); return r }
func (f *r2FaultFixture) counts(r s3sync.RunResult, u, d, dl, dr, c, fail int) {
	f.t.Helper()
	if r.Uploaded != u || r.Downloaded != d || r.DeletedLocal != dl || r.DeletedRemote != dr || len(r.Conflicts) != c || len(r.Failed) != fail {
		f.t.Fatalf("unexpected counts U/D/DL/DR/C/F=%d/%d/%d/%d/%d/%d want=%d/%d/%d/%d/%d/%d", r.Uploaded, r.Downloaded, r.DeletedLocal, r.DeletedRemote, len(r.Conflicts), len(r.Failed), u, d, dl, dr, c, fail)
	}
}
func (f *r2FaultFixture) stable() {
	f.t.Helper()
	f.net.set(nil)
	f.drain()
	for i := 0; i < 2; i++ {
		f.counts(f.preview(), 0, 0, 0, 0, 0, 0)
		f.counts(f.run(), 0, 0, 0, 0, 0, 0)
	}
	snapshot := f.snapshot("stable")
	if len(snapshot.Queue) != 0 || len(snapshot.Cache) != 0 || snapshot.Remaining != f.s.UploadCache.MaxBytes {
		f.t.Fatal("stable cache not empty")
	}
	for _, receipt := range snapshot.Receipts {
		if receipt.State == 1 {
			f.t.Fatal("published receipt not promoted")
		}
	}
}
func (f *r2FaultFixture) drain() { f.t.Helper(); drainQueue(f.t, f.s) }
func (f *r2FaultFixture) parent(key string) uuid.UUID {
	f.t.Helper()
	parent := f.root.ID
	parts := strings.Split(key, "/")
	for _, part := range parts[:len(parts)-1] {
		node, ok := f.s.Files.FindChild(context.Background(), f.owner, &parent, part)
		if !ok {
			f.json("POST", "/api/v1/files/folders", map[string]any{"name": part, "parentId": parent}, 201, &node)
		}
		parent = node.ID
	}
	return parent
}
func (f *r2FaultFixture) node(key string) (files.Node, bool) {
	parent := f.root.ID
	parts := strings.Split(key, "/")
	for i, part := range parts {
		node, ok := f.s.Files.FindChild(context.Background(), f.owner, &parent, part)
		if !ok || i == len(parts)-1 {
			return node, ok
		}
		parent = node.ID
	}
	return files.Node{}, false
}
func (f *r2FaultFixture) upload(parent, name string, data []byte) {
	f.t.Helper()
	body, kind := buildMultipartUpload(f.t, fmt.Sprintf("%x", sha256.Sum256(data)), parent, name, string(data))
	status, _, err := f.request(context.Background(), "POST", "/api/v1/files/upload", body, kind)
	if err != nil || status != 202 {
		f.t.Fatalf("local upload status=%d error=%v", status, err)
	}
}
func (f *r2FaultFixture) putLocal(key string, data []byte) {
	f.t.Helper()
	parent := f.parent(key)
	f.deleteLocal(key)
	parts := strings.Split(key, "/")
	f.upload(parent.String(), parts[len(parts)-1], data)
	f.drain()
}
func (f *r2FaultFixture) deleteLocal(key string) {
	if node, ok := f.node(key); ok {
		f.json("DELETE", "/api/v1/files/"+node.ID.String(), nil, 204, nil)
	}
}
func (f *r2FaultFixture) prepareEdit(data []byte) files.Node {
	f.upload("", "prepared-edit", data)
	f.drain()
	node, ok := f.s.Files.FindChild(context.Background(), f.owner, nil, "prepared-edit")
	if !ok {
		f.t.Fatal("edit source missing")
	}
	return node
}
func (f *r2FaultFixture) moveEdit(node files.Node, key string) {
	f.deleteLocal(key)
	parent := f.parent(key)
	parts := strings.Split(key, "/")
	f.json("POST", "/api/v1/files/"+node.ID.String()+"/move", map[string]any{"name": parts[len(parts)-1], "parentId": parent}, 200, nil)
}
func (f *r2FaultFixture) putRemote(key string, data []byte) {
	f.t.Helper()
	if err := f.cli.putBytes(key, data); err != nil {
		f.t.Fatal(err)
	}
}
func (f *r2FaultFixture) deleteRemote(key string) {
	f.cli.must(f.t, "s3api", "delete-object", "--bucket", f.cli.cfg.Bucket, "--key", key)
}
func (f *r2FaultFixture) head(key string) string {
	var head struct{ ETag string }
	data := f.cli.must(f.t, "s3api", "head-object", "--bucket", f.cli.cfg.Bucket, "--key", key)
	if err := json.Unmarshal(data, &head); err != nil {
		f.t.Fatal(err)
	}
	return head.ETag
}
func (f *r2FaultFixture) assertLocal(key string, want []byte) {
	f.t.Helper()
	node, ok := f.node(key)
	if !ok {
		f.t.Fatalf("local missing: %s", key)
	}
	status, data, err := f.request(context.Background(), "GET", "/api/v1/files/"+node.ID.String()+"/content", nil, "")
	if err != nil || status != 200 {
		f.t.Fatalf("read local status=%d", status)
	}
	gotHash, wantHash := fmt.Sprintf("%x", sha256.Sum256(data)), fmt.Sprintf("%x", sha256.Sum256(want))
	f.record(map[string]any{"verify": "local-http", "key": key, "bytes": len(data), "sha256": gotHash, "expectedBytes": len(want), "expectedSHA256": wantHash})
	if len(data) != len(want) || gotHash != wantHash {
		f.t.Fatal("local bytes/SHA-256 mismatch")
	}
}
func (f *r2FaultFixture) assertRemote(key string, want []byte) {
	f.t.Helper()
	f.cli.assertContent(f.t, key, want)
	f.record(map[string]any{"verify": "independent-aws-cli", "key": key, "bytes": len(want), "sha256": fmt.Sprintf("%x", sha256.Sum256(want)), "etag": f.head(key)})
}
func (f *r2FaultFixture) absent(key string) {
	f.t.Helper()
	if _, ok := f.node(key); ok {
		f.t.Fatal("local should be absent")
	}
	keys, err := f.cli.keys()
	if err != nil {
		f.t.Fatal(err)
	}
	for _, k := range keys {
		if k == key {
			f.t.Fatal("remote should be absent")
		}
	}
}
func (f *r2FaultFixture) seedBaseline(key string, data []byte) {
	f.putLocal(key, data)
	f.putRemote(key, data)
	f.counts(f.run(), 0, 0, 0, 0, 0, 0)
}
func (f *r2FaultFixture) trigger(name, sql string) func() {
	f.t.Helper()
	name = f.tables + name
	if _, err := f.s.S3Sync.DB.ExecContext(context.Background(), "CREATE TRIGGER `"+name+"` "+sql); err != nil {
		f.t.Fatal(err)
	}
	drop := func() {
		if _, err := f.s.S3Sync.DB.ExecContext(context.Background(), "DROP TRIGGER IF EXISTS `"+name+"`"); err != nil {
			f.t.Error(err)
		}
	}
	f.t.Cleanup(drop)
	return drop
}
func (f *r2FaultFixture) fault(rule *r2FaultRule) { f.net.set(rule) }
func (f *r2FaultFixture) requireHits(rule *r2FaultRule, min int) {
	f.t.Helper()
	f.net.mu.Lock()
	hits := rule.hits
	injected := rule.injected
	f.net.mu.Unlock()
	if hits < min {
		f.t.Fatalf("fault did not hit enough times: got=%d min=%d", hits, min)
	}
	if rule.Mode != "hook" && injected < min {
		f.t.Fatalf("matched request did not reach injection boundary: got=%d min=%d", injected, min)
	}
}
func (f *r2FaultFixture) unchanged(before r2Snapshot, key string) {
	f.t.Helper()
	after := f.snapshot("invariant-check")
	if !reflect.DeepEqual(before.Baseline[key], after.Baseline[key]) {
		f.t.Fatal("failed key baseline changed")
	}
}
func (f *r2FaultFixture) snapshot(label string) r2Snapshot {
	f.t.Helper()
	db := f.s.S3Sync.DB
	ctx := context.Background()
	snap := r2Snapshot{Label: label, Baseline: map[string]r2Baseline{}, Receipts: []r2Receipt{}, Queue: []r2Queue{}, Cache: map[string]int64{}, Files: map[string]string{}, Remaining: f.s.UploadCache.Remaining()}
	rows, err := db.QueryContext(ctx, "SELECT object_key,coalesce(local_md5,''),coalesce(remote_etag,'') FROM `"+f.tables+"s3_sync_baseline_entries` ORDER BY object_key")
	if err != nil {
		f.t.Fatal(err)
	}
	for rows.Next() {
		var key string
		var b r2Baseline
		if err = rows.Scan(&key, &b.MD5, &b.ETag); err != nil {
			f.t.Fatal(err)
		}
		snap.Baseline[key] = b
	}
	rows.Close()
	rows, err = db.QueryContext(ctx, "SELECT hex(task_id),object_key,local_md5,remote_etag,state FROM `"+f.tables+"s3_sync_publications` ORDER BY object_key")
	if err != nil {
		f.t.Fatal(err)
	}
	for rows.Next() {
		var r r2Receipt
		if err = rows.Scan(&r.Task, &r.Key, &r.MD5, &r.ETag, &r.State); err != nil {
			f.t.Fatal(err)
		}
		snap.Receipts = append(snap.Receipts, r)
	}
	rows.Close()
	rows, err = db.QueryContext(ctx, "SELECT hex(id),path,sha256,size_bytes FROM `"+f.tables+"upload_tasks` ORDER BY path")
	if err != nil {
		f.t.Fatal(err)
	}
	for rows.Next() {
		var q r2Queue
		if err = rows.Scan(&q.ID, &q.Path, &q.SHA256, &q.Size); err != nil {
			f.t.Fatal(err)
		}
		snap.Queue = append(snap.Queue, q)
	}
	rows.Close()
	if err = db.QueryRowContext(ctx, "SELECT last_sync_at,last_sync_failed FROM `"+f.tables+"s3_sync_targets` WHERE id=?", f.target.ID[:]).Scan(&snap.LastSyncAt, &snap.LastSyncFailed); err != nil {
		f.t.Fatal(err)
	}
	if err = db.QueryRowContext(ctx, "SELECT count(*) FROM `"+f.tables+"failure_messages`").Scan(&snap.Messages); err != nil {
		f.t.Fatal(err)
	}
	err = f.s.Files.InspectTree(f.owner, f.root.ID, func(nodes map[string]files.Node) error {
		for key, node := range nodes {
			if node.ContentID != nil {
				md5, _, err := f.s.ZoneWrite.MD5ForContent(ctx, *node.ContentID)
				if err != nil {
					return err
				}
				snap.Files[key] = md5
			}
		}
		return nil
	})
	if err != nil {
		f.t.Fatal(err)
	}
	entries, err := os.ReadDir(f.s.UploadCache.Dir)
	if err != nil {
		f.t.Fatal(err)
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			f.t.Fatal(err)
		}
		snap.Cache[entry.Name()] = info.Size()
	}
	f.record(snap)
	return snap
}

func r2Sample(tag byte, size int) []byte {
	data := make([]byte, size)
	for i := range data {
		data[i] = tag + byte(i/(5<<20)) + byte(i%251)
	}
	return data
}
func (c publicS3CLI) verifyBytes(key string, want []byte) error {
	file, err := os.CreateTemp(c.dir, "r2-verify-*")
	if err != nil {
		return err
	}
	name := file.Name()
	file.Close()
	defer os.Remove(name)
	if _, err = c.run("s3api", "get-object", "--bucket", c.cfg.Bucket, "--key", key, name); err != nil {
		return err
	}
	got, err := os.ReadFile(name)
	if err != nil {
		return err
	}
	if len(got) != len(want) || sha256.Sum256(got) != sha256.Sum256(want) {
		return fmt.Errorf("independent remote bytes/SHA-256 mismatch")
	}
	return nil
}
