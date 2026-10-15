package s3sync

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"
)

// TLS 服务端故意不解析 aws-chunked：兼容端点必须收到原始对象字节，不能
// 把分块封装或尾部校验和误当成文件内容；同测普通 PUT 与多段上传。
func TestCompatibleUploadPreservesRawBytes(t *testing.T) {
	for _, size := range []int{4096, 11 << 20} {
		t.Run(strconv.Itoa(size), func(t *testing.T) {
			content := bytes.Repeat([]byte("x"), size)
			for i := range content {
				content[i] += byte(i / (5 << 20))
			}
			var mu sync.Mutex
			parts := map[int][]byte{}
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if !strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 ") {
					t.Error("request must still use SigV4")
				}
				if r.Method == http.MethodPost && r.URL.Query().Has("uploads") {
					io.WriteString(w, `<InitiateMultipartUploadResult><UploadId>test-upload</UploadId></InitiateMultipartUploadResult>`)
					return
				}
				if r.Method == http.MethodPost {
					io.WriteString(w, `<CompleteMultipartUploadResult><ETag>"multipart-3"</ETag></CompleteMultipartUploadResult>`)
					return
				}
				if r.Method != http.MethodPut {
					t.Errorf("unexpected request: %s", r.Method)
					w.WriteHeader(500)
					return
				}
				if strings.Contains(r.Header.Get("Content-Encoding"), "aws-chunked") || r.Header.Get("X-Amz-Trailer") != "" {
					t.Error("optional request checksum introduced aws-chunked framing")
				}
				data, err := io.ReadAll(r.Body)
				if err != nil {
					t.Error(err)
				}
				number, _ := strconv.Atoi(r.URL.Query().Get("partNumber"))
				mu.Lock()
				parts[number] = data
				mu.Unlock()
				w.Header().Set("ETag", `"part-etag"`)
			}))
			defer server.Close()
			options := buildClient(server.URL, "test-key", "test-secret", "").Options()
			options.HTTPClient = server.Client()
			client := awss3.New(options)
			_, err := buildUploader(client).Upload(context.Background(), &awss3.PutObjectInput{
				Bucket: aws.String("test-bucket"), Key: aws.String("object"), Body: bytes.NewReader(content),
			})
			if err != nil {
				t.Fatal(err)
			}
			mu.Lock()
			defer mu.Unlock()
			var got []byte
			if size <= 5<<20 {
				got = parts[0]
			} else {
				if len(parts) != 3 {
					t.Fatalf("multipart parts=%d want=3", len(parts))
				}
				for i := 1; i <= 3; i++ {
					got = append(got, parts[i]...)
				}
			}
			if !bytes.Equal(got, content) {
				t.Fatalf("uploaded body differs: gotBytes=%d wantBytes=%d", len(got), len(content))
			}
		})
	}
}

func TestRemoteDirectoryMarkersAcrossPages(t *testing.T) {
	pages := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		pages++
		w.Header().Set("Content-Type", "application/xml")
		if r.URL.Query().Get("continuation-token") == "" {
			io.WriteString(w, `<ListBucketResult><IsTruncated>true</IsTruncated><NextContinuationToken>next</NextContinuationToken><Contents><Key>directory/</Key><Size>0</Size></Contents><Contents><Key>empty.txt</Key><Size>0</Size></Contents></ListBucketResult>`)
			return
		}
		io.WriteString(w, `<ListBucketResult><IsTruncated>false</IsTruncated><Contents><Key>directory/nested/</Key><Size>0</Size></Contents><Contents><Key>has-content/</Key><Size>9</Size></Contents><Contents><Key>unknown-size/</Key></Contents></ListBucketResult>`)
	}))
	defer server.Close()
	objects, err := (&Service{}).listRemoteObjects(context.Background(), buildClient(server.URL, "test-key", "test-secret", ""), "test-bucket")
	if err != nil {
		t.Fatal(err)
	}
	if pages != 2 || len(objects) != 3 {
		t.Fatalf("pages=%d objects=%v", pages, objects)
	}
	for _, key := range []string{"empty.txt", "has-content/", "unknown-size/"} {
		if _, ok := objects[key]; !ok {
			t.Errorf("ordinary zero-byte file or ambiguous data was hidden: %s", key)
		}
	}
}

func TestDirectoryMarkersDoNotCauseSyncOrMirrorDeletion(t *testing.T) {
	env := newSyncTestEnv(t, testEpoch)
	bucket := env.newLocalBucket(t, "markers")
	env.putLocalFile(t, bucket.RootFileID, "keep.txt", []byte("keep"))
	etag := env.putRemoteObject(t, "keep.txt", []byte("keep"))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Query().Get("list-type") == "2" {
			w.Header().Set("Content-Type", "application/xml")
			fmt.Fprintf(w, `<ListBucketResult><IsTruncated>false</IsTruncated><Contents><Key>keep.txt</Key><Size>4</Size><ETag>%s</ETag></Contents><Contents><Key>folder/</Key><Size>0</Size></Contents><Contents><Key>invalid/</Key><Size>2</Size></Contents></ListBucketResult>`, etag)
			return
		}
		t.Errorf("unexpected object operation: %s %s", r.Method, r.URL.Path)
		w.WriteHeader(500)
	}))
	defer server.Close()
	target, err := env.svc.Create(context.Background(), env.ownerID, CreateTargetInput{
		BucketID: bucket.ID, Endpoint: server.URL, RemoteBucket: "test-bucket", AccessKeyID: "key", SecretAccessKey: "secret",
	})
	if err != nil {
		t.Fatal(err)
	}
	cfg, resolveErr := env.svc.resolve()
	if resolveErr != nil {
		t.Fatal(resolveErr)
	}
	// 兼容历史基线中孤立的目录标记；清理基线不能删除远端标记或本地文件。
	markerETag := `"marker"`
	if err := env.svc.commitRun(context.Background(), cfg, target.ID, &execState{baselineUpserts: map[string]baselineRow{"folder/": {remoteETag: &markerETag}}}, testEpoch); err != nil {
		t.Fatal(err)
	}
	preview, perr := env.svc.Preview(context.Background(), env.ownerID, target.ID)
	if perr != nil || preview.Downloaded != 1 || preview.Uploaded != 0 || preview.DeletedLocal != 0 || preview.DeletedRemote != 0 {
		t.Fatalf("preview=%+v error=%v", preview, perr)
	}
	result, rerr := env.svc.Run(context.Background(), env.ownerID, target.ID)
	if rerr != nil || len(result.Failed) != 1 || result.Failed[0].Key != "invalid/" || result.Downloaded != 0 || result.Uploaded != 0 || result.DeletedLocal != 0 || result.DeletedRemote != 0 {
		t.Fatalf("result=%+v error=%v", result, rerr)
	}
	if _, found := env.local.files.FindChild(context.Background(), env.ownerID, &bucket.RootFileID, "keep.txt"); !found {
		t.Fatal("valid local object was deleted")
	}
	baseline, berr := env.svc.loadBaseline(context.Background(), cfg, target.ID)
	if berr != nil || len(baseline) != 1 {
		t.Fatalf("baseline=%v error=%v", baseline, berr)
	}
	if _, ok := baseline["keep.txt"]; !ok {
		t.Fatal("valid object baseline missing")
	}
}
