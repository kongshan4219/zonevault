// client.go 构造连接外部 S3 兼容端点用的 aws-sdk-go-v2 客户端,并把 SDK 的
// 错误分类成 docs/slices/36-s3-bucket-sync.md §4.4 的三个 UPSTREAM_* 错误码。
//
// 有意不用 config.LoadDefaultConfig:那条路径会读宿主机的
// ~/.aws/{config,credentials}、环境变量、EC2 IMDS 等一整套凭证链,而这里
// 的凭证永远是调用方(表单/已保存的 target 行)显式传入的四个字段,不需要
// 也不应该受宿主机环境影响——直接用 s3.New(s3.Options{...}) 装配,行为
// 完全由传入参数决定,测试环境下也不会因为机器上恰好有 ~/.aws 配置而跑出
// 不确定的结果。这是纯技术实现取舍,不影响 §1.5 已确认的"用 aws-sdk-go-v2
// 做比对/传输"这个方案本身。
package s3sync

import (
	"errors"
	"net/http"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/feature/s3/manager"
	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"
	smithy "github.com/aws/smithy-go"
	smithyhttp "github.com/aws/smithy-go/transport/http"
)

// defaultRegion 是 §3.3 确认的 region 字段留空时的默认值:对本切片明确
// 支持的 MinIO/Ceph RGW 等自建 S3 兼容服务,区域字符串通常不参与真正的
// 路由校验,任意固定值都能连通,us-east-1 是最通用的选择;真实 AWS S3 的
// 桶如果不在 us-east-1,调用方需要显式填写 region(docs/slices/
// 36-s3-bucket-sync.md §6 已向用户确认这个缺口并补上该字段)。
const defaultRegion = "us-east-1"

// resolveRegion 把"留空按 us-east-1 处理"这条 §3.3 规则收拢到一个地方,
// Create/Update 落库前、buildClient 装配客户端时都用它,保证存库的值和
// 实际参与签名的值一致。
func resolveRegion(region string) string { return defaultOr(region, defaultRegion) }

// buildClient 用调用方给定的端点、区域和凭证装配一个 S3 客户端。UsePathStyle
// 固定为 true——自建 S3 兼容服务通常没有给每个桶配置泛域名 DNS,走
// path-style(https://endpoint/bucket/key)比 virtual-hosted-style
// (https://bucket.endpoint/key)兼容性更好,和 internal/s3api 反过来给
// 外部客户端提供的地址风格选择是同一个理由。RetryMaxAttempts 调小到 2:
// 这里追求的是"connect 阶段快速判断可达性/连接是否能用"(TestConnection)
// 和"单个 key 的一次性传输失败就转入按 key 记录的失败列表,不是隐藏
// 数十秒的默认重试"(Run 内部逐 key 上传/下载),不需要 SDK 默认的 3 次
// 标准重试策略。
func buildClient(endpoint, accessKeyID, secretAccessKey, region string, options ...func(*awss3.Options)) *awss3.Client {
	return awss3.New(awss3.Options{
		Region:           resolveRegion(region),
		Credentials:      credentials.NewStaticCredentialsProvider(accessKeyID, secretAccessKey, ""),
		BaseEndpoint:     aws.String(endpoint),
		UsePathStyle:     true,
		RetryMaxAttempts: 2,
		// 部分兼容服务会把可选校验和的 aws-chunked 封装直接存入对象，
		// 尤其分段上传可能返回成功却改变内容。只在协议要求时计算请求校验和；
		// SigV4 签名及 SDK 默认响应校验仍然保留。
		RequestChecksumCalculation: aws.RequestChecksumCalculationWhenRequired,
	}, options...)
}

// buildUploader 显式同步 manager 的独立校验和策略；它不会继承 client 选项。
func buildUploader(client *awss3.Client) *manager.Uploader {
	return manager.NewUploader(client, func(u *manager.Uploader) {
		u.RequestChecksumCalculation = aws.RequestChecksumCalculationWhenRequired
	})
}

// classifyUpstreamErr 把 SDK 返回的 error 分类成 §4.4 的三个 UPSTREAM_*
// 错误码。真实 S3 的 HeadBucket 在 400/403/404 时不带可解析的错误体
// (docs 里 SDK 注释已经说明),因此按 HTTP 状态码分类,不解析 XML 错误码:
// 404 视为桶不存在,401/403 视为认证失败,其余(含完全连不上、DNS 失败、
// 超时等没有 HTTP 响应的传输层错误)一律归为"无法连接"。
func classifyUpstreamErr(err error) *Error {
	if err == nil {
		return nil
	}
	var respErr *smithyhttp.ResponseError
	if errors.As(err, &respErr) {
		switch respErr.HTTPStatusCode() {
		case http.StatusNotFound:
			return &Error{Code: CodeUpstreamBucketNotFound, Err: err}
		case http.StatusUnauthorized, http.StatusForbidden:
			return &Error{Code: CodeUpstreamAuthFailed, Err: err}
		default:
			return &Error{Code: CodeUpstreamUnreachable, Err: err}
		}
	}
	var apiErr smithy.APIError
	if errors.As(err, &apiErr) {
		return &Error{Code: CodeUpstreamUnreachable, Err: err}
	}
	// 没有任何 HTTP 响应的错误(DNS 解析失败、连接被拒绝、超时等)——
	// 判定为无法连接。
	return &Error{Code: CodeUpstreamUnreachable, Err: err}
}
