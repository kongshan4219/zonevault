// listing.go 实现 docs/slices/25-s3-endpoint-and-buckets.md §4.2 的
// ListObjectsV2:桶内对象就是绑定目录下的 files 树节点(§2 架构)。这里只读
// 树的元数据算 key/size/修改时间,ETag 需要的 md5 通过 contentID 交给
// handlers.go 的 etagFor 另外查(docs/slices/26-s3-object-read-write.md
// §1.5),不在这个文件里引入 zonewrite 依赖。
package s3api

import (
	"context"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"

	"zonevault/internal/files"
)

// objectRecord 是桶内一个对象(=一个文件节点)相对桶根目录的 key 和它的
// 元数据。
type objectRecord struct {
	key        string
	sizeBytes  int64
	modifiedAt time.Time
	// contentID 对应 files.Node.ContentID,ListObjectsV2 据此查
	// zone_contents.md5 填 ETag(docs/slices/26-s3-object-read-write.md
	// §1.5);理论上文件节点必然有值,这里仍用指针只是原样保留
	// files.Node 的类型形状。
	contentID *uuid.UUID
}

// walkBucketKeys 递归遍历 rootFileID 整棵子树,把每一个文件节点转成一条
// objectRecord,key 是相对桶根目录、用 "/" 连接的路径,不带开头的 "/"。
// 目录节点本身不产生对象(S3 语义里目录只是 key 前缀的产物,不是对象),但
// 会被递归展开。这一步只受桶内对象数量约束,和 files 包既有的 O(节点数)
// 线性风格一致(§1.3 命名空间约束表);数据量预期不大,不在本切片引入额外
// 索引。
func walkBucketKeys(ctx context.Context, filesSvc *files.Service, ownerID, rootFileID uuid.UUID) ([]objectRecord, error) {
	var out []objectRecord
	var walk func(folderID uuid.UUID, prefix string) error
	walk = func(folderID uuid.UUID, prefix string) error {
		_, items, _, ferr := filesSvc.ListChildren(ctx, ownerID, &folderID, files.ListChildrenParams{})
		if ferr != nil {
			return ferr
		}
		for _, n := range items {
			key := n.Name
			if prefix != "" {
				key = prefix + "/" + n.Name
			}
			if n.Type == files.TypeFolder {
				if err := walk(n.ID, key); err != nil {
					return err
				}
				continue
			}
			out = append(out, objectRecord{key: key, sizeBytes: n.SizeBytes, modifiedAt: n.ModifiedAt, contentID: n.ContentID})
		}
		return nil
	}
	if err := walk(rootFileID, ""); err != nil {
		return nil, err
	}
	return out, nil
}

// listEntry 是 prefix/delimiter 分组之后、参与统一分页排序的一条记录:要么
// 是一个真实对象(isPrefix=false),要么是一个 CommonPrefix(isPrefix=true)。
// 真实 S3 对 Contents 和 CommonPrefixes 按同一个字典序合并分页,这里同样
// 把两者放进一个切片统一排序、统一按 max-keys/游标截断,再拆回两个列表。
type listEntry struct {
	key      string
	isPrefix bool
	record   objectRecord
}

// ListObjectsV2Params 对应 §4.2 表格里 ListObjectsV2 支持的查询参数。
type ListObjectsV2Params struct {
	Prefix            string
	Delimiter         string
	MaxKeys           int
	ContinuationToken string
	StartAfter        string
}

// ListObjectsV2Result 是分组、分页之后的结果,handlers.go 直接拿去填 XML。
type ListObjectsV2Result struct {
	Contents              []objectRecord
	CommonPrefixes        []string
	IsTruncated           bool
	NextContinuationToken string
	KeyCount              int
	MaxKeys               int
}

const defaultMaxKeys = 1000

// computeListObjectsV2 实现 prefix/delimiter 分组 + continuation-token/
// start-after 分页,纯内存计算,不做任何 IO。NextContinuationToken 直接用
// "分组后最后一条 entry 的 key" 明文表示——ZoneVault 自己生成也自己消费,
// S3 协议本身不保证 token 的具体格式,不需要伪装成 AWS 的不透明编码。
func computeListObjectsV2(records []objectRecord, params ListObjectsV2Params) ListObjectsV2Result {
	maxKeys := params.MaxKeys
	if maxKeys <= 0 || maxKeys > defaultMaxKeys {
		maxKeys = defaultMaxKeys
	}

	commonPrefixSet := map[string]struct{}{}
	var entries []listEntry
	for _, rec := range records {
		if !strings.HasPrefix(rec.key, params.Prefix) {
			continue
		}
		rest := rec.key[len(params.Prefix):]
		if params.Delimiter != "" {
			if idx := strings.Index(rest, params.Delimiter); idx >= 0 {
				prefix := params.Prefix + rest[:idx+len(params.Delimiter)]
				if _, seen := commonPrefixSet[prefix]; !seen {
					commonPrefixSet[prefix] = struct{}{}
					entries = append(entries, listEntry{key: prefix, isPrefix: true})
				}
				continue
			}
		}
		entries = append(entries, listEntry{key: rec.key, isPrefix: false, record: rec})
	}

	sort.Slice(entries, func(i, j int) bool { return entries[i].key < entries[j].key })

	cursor := params.ContinuationToken
	if cursor == "" {
		cursor = params.StartAfter
	}
	start := 0
	if cursor != "" {
		start = sort.Search(len(entries), func(i int) bool { return entries[i].key > cursor })
	}
	entries = entries[start:]

	var result ListObjectsV2Result
	result.MaxKeys = maxKeys
	truncated := false
	if len(entries) > maxKeys {
		truncated = true
		entries = entries[:maxKeys]
	}
	for _, e := range entries {
		if e.isPrefix {
			result.CommonPrefixes = append(result.CommonPrefixes, e.key)
		} else {
			result.Contents = append(result.Contents, e.record)
		}
	}
	result.KeyCount = len(entries)
	result.IsTruncated = truncated
	if truncated && len(entries) > 0 {
		result.NextContinuationToken = entries[len(entries)-1].key
	}
	return result
}
