// sdk_test.go 提供测试专用的小工具:用真实的 aws-sdk-go-v2 客户端(和生产
// 代码 buildClient 同一个构造方式)直接对 env.remoteServer 做 PutObject/
// GetObject,供测试预置"远端已经有这个对象"的场景/校验 Run() 执行后的
// 远端结果,不需要另外造一个假的 S3 客户端。
package s3sync

import (
	"bytes"
	"context"
	"errors"
	"io"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/feature/s3/manager"
	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"
	smithy "github.com/aws/smithy-go"
)

func mustPutObject(t *testing.T, endpoint, accessKeyID, secretAccessKey, bucket, key string, content []byte) string {
	t.Helper()
	client := buildClient(endpoint, accessKeyID, secretAccessKey, "")
	out, err := manager.NewUploader(client).Upload(context.Background(), &awss3.PutObjectInput{
		Bucket: aws.String(bucket), Key: aws.String(key), Body: bytes.NewReader(content),
	})
	if err != nil {
		t.Fatalf("test PutObject(%s): %v", key, err)
	}
	return aws.ToString(out.ETag)
}

// mustGetObject 返回 (nil, false) 表示对象不存在(NoSuchKey),其它错误直接
// 让测试失败。
func mustGetObject(t *testing.T, endpoint, accessKeyID, secretAccessKey, bucket, key string) ([]byte, bool) {
	t.Helper()
	client := buildClient(endpoint, accessKeyID, secretAccessKey, "")
	out, err := client.GetObject(context.Background(), &awss3.GetObjectInput{Bucket: aws.String(bucket), Key: aws.String(key)})
	if err != nil {
		var apiErr smithy.APIError
		if errors.As(err, &apiErr) && apiErr.ErrorCode() == "NoSuchKey" {
			return nil, false
		}
		t.Fatalf("test GetObject(%s): %v", key, err)
	}
	defer out.Body.Close()
	data, err := io.ReadAll(out.Body)
	if err != nil {
		t.Fatalf("read GetObject(%s) body: %v", key, err)
	}
	return data, true
}
