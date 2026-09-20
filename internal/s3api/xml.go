// xml.go 定义 §4.2 用到的 S3 XML 响应/错误信封结构,以及写出它们的 helper。
// 标准库 encoding/xml 手写(§1.6 已确认决策),不引入任何第三方 S3 SDK。
package s3api

import (
	"encoding/xml"
	"net/http"
	"time"

	"github.com/google/uuid"
)

const xmlNamespace = "http://s3.amazonaws.com/doc/2006-03-01/"
const xmlHeader = `<?xml version="1.0" encoding="UTF-8"?>` + "\n"

// iso8601 是 S3 响应里时间戳的标准格式(带毫秒,UTC,"Z" 结尾)。
func iso8601(t time.Time) string {
	return t.UTC().Format("2006-01-02T15:04:05.000Z")
}

func writeXML(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/xml")
	w.WriteHeader(status)
	w.Write([]byte(xmlHeader))
	enc := xml.NewEncoder(w)
	enc.Encode(body)
}

// xmlError 是 S3 标准错误信封。
type xmlError struct {
	XMLName   xml.Name `xml:"Error"`
	Code      string   `xml:"Code"`
	Message   string   `xml:"Message"`
	Resource  string   `xml:"Resource,omitempty"`
	RequestID string   `xml:"RequestId,omitempty"`
}

// s3StatusForCode 把 S3 标准错误码映射到对应的 HTTP 状态码,和真实 S3 的
// 约定保持一致,客户端(aws-cli/rclone)靠这个判断要不要重试/怎么提示用户。
func s3StatusForCode(code string) int {
	switch code {
	case CodeSignatureDoesNotMatch, "AccessDenied", "InvalidAccessKeyId":
		return http.StatusForbidden
	case "NoSuchBucket", "NoSuchKey", "NoSuchUpload":
		return http.StatusNotFound
	case "BucketAlreadyExists", "BucketAlreadyOwnedByYou", "BucketNotEmpty":
		return http.StatusConflict
	case "InvalidBucketName", "InvalidArgument", "EntityTooLarge", "InvalidPart", "InvalidPartOrder":
		return http.StatusBadRequest
	case "InvalidRange":
		return http.StatusRequestedRangeNotSatisfiable
	case "NotImplemented":
		return http.StatusNotImplemented
	case "ServiceUnavailable":
		return http.StatusServiceUnavailable
	default:
		return http.StatusInternalServerError
	}
}

// writeXMLError 写出 §4.2 描述的标准 S3 错误信封,状态码由错误码本身决定。
func writeXMLError(w http.ResponseWriter, r *http.Request, code, message string) {
	if r.Method == http.MethodHead {
		w.WriteHeader(s3StatusForCode(code))
		return
	}
	writeXML(w, s3StatusForCode(code), xmlError{
		Code: code, Message: message, Resource: r.URL.Path,
	})
}

type bucketOwner struct {
	ID          string `xml:"ID"`
	DisplayName string `xml:"DisplayName"`
}

// ownerFor 本地部署没有真正的"账号显示名"概念,用 user id 本身充当
// ID/DisplayName——够客户端展示,不需要额外去查 auth 包的用户名(避免
// s3api 依赖 auth 包)。
func ownerFor(userID uuid.UUID) bucketOwner {
	id := userID.String()
	return bucketOwner{ID: id, DisplayName: id}
}

type listBucketsBucket struct {
	Name         string `xml:"Name"`
	CreationDate string `xml:"CreationDate"`
}

type listAllMyBucketsResult struct {
	XMLName xml.Name            `xml:"ListAllMyBucketsResult"`
	Xmlns   string              `xml:"xmlns,attr"`
	Owner   bucketOwner         `xml:"Owner"`
	Buckets []listBucketsBucket `xml:"Buckets>Bucket"`
}

type listBucketContent struct {
	Key          string `xml:"Key"`
	LastModified string `xml:"LastModified"`
	ETag         string `xml:"ETag"`
	Size         int64  `xml:"Size"`
	StorageClass string `xml:"StorageClass"`
}

type listBucketCommonPrefix struct {
	Prefix string `xml:"Prefix"`
}

type listBucketResult struct {
	XMLName               xml.Name                 `xml:"ListBucketResult"`
	Xmlns                 string                   `xml:"xmlns,attr"`
	Name                  string                   `xml:"Name"`
	Prefix                string                   `xml:"Prefix"`
	Delimiter             string                   `xml:"Delimiter,omitempty"`
	MaxKeys               int                      `xml:"MaxKeys"`
	KeyCount              int                      `xml:"KeyCount"`
	IsTruncated           bool                     `xml:"IsTruncated"`
	ContinuationToken     string                   `xml:"ContinuationToken,omitempty"`
	NextContinuationToken string                   `xml:"NextContinuationToken,omitempty"`
	StartAfter            string                   `xml:"StartAfter,omitempty"`
	Contents              []listBucketContent      `xml:"Contents"`
	CommonPrefixes        []listBucketCommonPrefix `xml:"CommonPrefixes"`
}

type locationConstraint struct {
	XMLName xml.Name `xml:"LocationConstraint"`
	Xmlns   string   `xml:"xmlns,attr"`
	Value   string   `xml:",chardata"`
}

// versioningConfiguration 是"未启用"版本控制的合法响应——真实 S3 对从未
// 开启过版本控制的桶就是返回这样一个空元素,不是错误(§4.2 表格最后一行)。
type versioningConfiguration struct {
	XMLName xml.Name `xml:"VersioningConfiguration"`
	Xmlns   string   `xml:"xmlns,attr"`
}

// 分段上传(docs/slices/39-s3-multipart-upload.md §4)用到的请求/响应体。

type initiateMultipartUploadResult struct {
	XMLName  xml.Name `xml:"InitiateMultipartUploadResult"`
	Xmlns    string   `xml:"xmlns,attr"`
	Bucket   string   `xml:"Bucket"`
	Key      string   `xml:"Key"`
	UploadID string   `xml:"UploadId"`
}

// completeMultipartUploadPart 是 CompleteMultipartUpload 请求体里一个
// <Part> 元素。ETag 带客户端自己加的双引号,校验前要先去掉。
type completeMultipartUploadPart struct {
	PartNumber int    `xml:"PartNumber"`
	ETag       string `xml:"ETag"`
}

type completeMultipartUploadRequest struct {
	XMLName xml.Name                      `xml:"CompleteMultipartUpload"`
	Parts   []completeMultipartUploadPart `xml:"Part"`
}

type completeMultipartUploadResult struct {
	XMLName xml.Name `xml:"CompleteMultipartUploadResult"`
	Xmlns   string   `xml:"xmlns,attr"`
	Bucket  string   `xml:"Bucket"`
	Key     string   `xml:"Key"`
	ETag    string   `xml:"ETag"`
}
