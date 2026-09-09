// test_connection.go 实现 docs/slices/36-s3-bucket-sync.md §4.4 的两个
// test-connection 端点:新建场景四个字段都必填;编辑场景允许省略
// secretAccessKey,省略时用该 target 已存库的密钥代入(§4.3)。两者最终
// 都落到同一个探测动作:HeadBucket。
package s3sync

import (
	"context"

	"github.com/aws/aws-sdk-go-v2/aws"
	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/google/uuid"
)

// probeConnection 是两个 TestConnection* 的共同尾巴:装配客户端后发一次
// HeadBucket,不做任何本地/远端的写入或列举——只判断"能不能连上、认证
// 是否有效、桶是否存在"这三件事,足够覆盖 §4.4 的三个 UPSTREAM_* 错误码。
func probeConnection(ctx context.Context, endpoint, remoteBucket, accessKeyID, secretAccessKey, region string) *Error {
	client := buildClient(endpoint, accessKeyID, secretAccessKey, region)
	if _, err := client.HeadBucket(ctx, &awss3.HeadBucketInput{Bucket: aws.String(remoteBucket)}); err != nil {
		return classifyUpstreamErr(err)
	}
	return nil
}

// TestConnectionNew 实现 POST .../targets/test-connection:新建场景,四个
// 凭证/端点字段都必填(§4.4);region 选填,留空按 us-east-1 处理(§3.3)。
func (s *Service) TestConnectionNew(ctx context.Context, endpoint, remoteBucket, accessKeyID, secretAccessKey, region string) *Error {
	if ferr := validateEndpoint(endpoint); ferr != nil {
		return ferr
	}
	if ferr := validateRemoteBucket(remoteBucket); ferr != nil {
		return ferr
	}
	if ferr := validateAccessKeyID(accessKeyID); ferr != nil {
		return ferr
	}
	if secretAccessKey == "" {
		return invalidRequest("secretAccessKey 不能为空")
	}
	return probeConnection(ctx, endpoint, remoteBucket, accessKeyID, secretAccessKey, region)
}

// TestConnectionExisting 实现 POST .../targets/{id}/test-connection:编辑
// 场景,secretAccessKey 留空(空字符串)时用该 id 已存库的密钥代入;
// endpoint/remoteBucket/accessKeyId/region 仍然用调用方传入的表单当前值
// (可能是用户刚改过、还没保存的),不是库里的旧值(§4.3 已确认)。
func (s *Service) TestConnectionExisting(ctx context.Context, ownerID, id uuid.UUID, endpoint, remoteBucket, accessKeyID, secretAccessKey, region string) *Error {
	if ferr := validateEndpoint(endpoint); ferr != nil {
		return ferr
	}
	if ferr := validateRemoteBucket(remoteBucket); ferr != nil {
		return ferr
	}
	if ferr := validateAccessKeyID(accessKeyID); ferr != nil {
		return ferr
	}

	cfg, err := s.resolve()
	if err != nil {
		return &Error{Code: CodeInternal, Err: err}
	}
	existing, ferr := s.getOwnedTarget(ctx, cfg, ownerID, id)
	if ferr != nil {
		return ferr
	}

	secret := secretAccessKey
	if secret == "" {
		secret = existing.SecretAccessKey
	}
	return probeConnection(ctx, endpoint, remoteBucket, accessKeyID, secret, region)
}
