package s3sync

import (
	"bytes"
	"context"
	"errors"
	"io"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/feature/s3/manager"
	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"
)

// pausedContentUpload 只替换 SDK 的单对象发送，不访问任何外部端点。
type pausedContentUpload struct {
	manager.UploadAPIClient
	ready  chan struct{}
	resume chan struct{}
	got    []byte
}

func (u *pausedContentUpload) PutObject(ctx context.Context, in *awss3.PutObjectInput, _ ...func(*awss3.Options)) (*awss3.PutObjectOutput, error) {
	close(u.ready)
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-u.resume:
	}
	data, err := io.ReadAll(in.Body)
	u.got = data
	return &awss3.PutObjectOutput{ETag: aws.String("synthetic-etag")}, err
}

func TestUploadToRemoteHoldsContentReadUntilCompletion(t *testing.T) {
	for _, abort := range []bool{false, true} {
		t.Run(map[bool]string{false: "complete", true: "cancel"}[abort], func(t *testing.T) {
			env := newSyncTestEnv(t, testEpoch)
			bucket := env.newLocalBucket(t, "held-read")
			want := bytes.Repeat([]byte("a"), 4096)
			env.putLocalFile(t, bucket.RootFileID, "held.bin", want)
			node, ok := env.local.files.FindChild(testCtx(t), env.ownerID, &bucket.RootFileID, "held.bin")
			if !ok {
				t.Fatal("local content missing")
			}
			uploader := &pausedContentUpload{ready: make(chan struct{}), resume: make(chan struct{})}
			ctx, cancel := context.WithCancel(testCtx(t))
			defer cancel()
			done := make(chan *Error, 1)
			go func() {
				defer close(done)
				_, err := env.svc.uploadToRemote(ctx, decideCtx{remoteBucket: "synthetic", uploader: manager.NewUploader(uploader)}, "held.bin", *node.ContentID)
				done <- err
			}()
			defer func() { cancel(); <-done }()
			select {
			case <-uploader.ready:
			case <-time.After(3 * time.Second):
				t.Fatal("uploader did not reach body")
			}
			gcCtx, stop := context.WithTimeout(testCtx(t), 100*time.Millisecond)
			_, err := env.local.zoneWrite.RunShallowGC(gcCtx, nil)
			stop()
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("GC bypassed active upload: %v", err)
			}
			if abort {
				cancel()
			} else {
				close(uploader.resume)
			}
			select {
			case err := <-done:
				if abort && err == nil {
					t.Fatal("canceled upload succeeded")
				}
				if !abort && (err != nil || !bytes.Equal(uploader.got, want)) {
					t.Fatalf("uploaded data changed: %v", err)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("uploader did not finish")
			}
			gcCtx, stop = context.WithTimeout(testCtx(t), time.Second)
			defer stop()
			if _, err := env.local.zoneWrite.RunShallowGC(gcCtx, nil); err != nil {
				t.Fatalf("upload read guard leaked: %v", err)
			}
		})
	}
}
