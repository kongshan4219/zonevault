// local.go 实现本地桶一侧的读取:遍历桶绑定目录下的 files 树算出本次同步
// 要比对的 key 集合(和 internal/s3api/listing.go 的 walkBucketKeys 是同一个
// 遍历思路,按包各自独立实现的既有约定——见 internal/s3/s3_test.go 等测试
// fixture 同样不跨包共享的注释),以及冲突副本的命名规则(§1.4.3)。
package s3sync

import (
	"context"
	"strings"
	"time"

	"github.com/google/uuid"

	"zonevault/internal/files"
)

// localObject 是本地桶内一个对象(=一个文件节点)相对桶根目录的 key 和
// 比对/执行同步动作要用到的信息。MD5 通过 zonewrite.MD5ForContent 查,不
// 用 ResolveContent——列举阶段只需要哈希做比对,不需要判断内容所在设备
// 当前是否可读,不能因为某个文件所在设备暂时不可用就让整个同步的"列出
// 本地对象"这一步失败(和 ListObjectsV2 不复用 ResolveContent 是同一个
// 理由)。真正要读字节上传时才会再用 ResolveContent+SegmentReader。
type localObject struct {
	key        string
	nodeID     uuid.UUID
	contentID  uuid.UUID
	sizeBytes  int64
	modifiedAt time.Time
	md5        string // 空字符串表示这份内容没有 md5(历史内容,升级前写入)
}

// walkLocalObjects 递归遍历 rootFileID 整棵子树,产出每一个文件节点对应的
// localObject。目录节点本身不产生对象,只用于递归展开。
func (s *Service) walkLocalObjects(ctx context.Context, ownerID, rootFileID uuid.UUID) ([]localObject, *Error) {
	var out []localObject
	var walk func(folderID uuid.UUID, prefix string) *Error
	walk = func(folderID uuid.UUID, prefix string) *Error {
		_, items, _, ferr := s.Files.ListChildren(ctx, ownerID, &folderID, files.ListChildrenParams{})
		if ferr != nil {
			return &Error{Code: CodeInternal, Err: ferr}
		}
		for _, n := range items {
			key := n.Name
			if prefix != "" {
				key = prefix + "/" + n.Name
			}
			if n.Type == files.TypeFolder {
				if werr := walk(n.ID, key); werr != nil {
					return werr
				}
				continue
			}
			if n.ContentID == nil {
				// 理论上不会发生(files 包是唯一写者,文件节点创建时
				// ContentID 必然已知),真出现就跳过而不是让整次同步失败。
				continue
			}
			md5Hex, _, err := s.ZoneWrite.MD5ForContent(ctx, *n.ContentID)
			if err != nil {
				return &Error{Code: CodeInternal, Err: err}
			}
			out = append(out, localObject{
				key: key, nodeID: n.ID, contentID: *n.ContentID,
				sizeBytes: n.SizeBytes, modifiedAt: n.ModifiedAt, md5: md5Hex,
			})
		}
		return nil
	}
	if werr := walk(rootFileID, ""); werr != nil {
		return nil, werr
	}
	return out, nil
}

// splitSyncKey 和 internal/s3api 的 splitObjectKey 是同一个校验思路,独立
// 实现一份(不复用私有函数)。远端 key 到本地落盘路径也要走同样的段校验,
// 防止远端返回一个包含空段的畸形 key 时拼出错误的本地路径。
func splitSyncKey(key string) ([]string, bool) {
	if key == "" {
		return nil, false
	}
	segments := strings.Split(key, "/")
	for _, seg := range segments {
		if seg == "" {
			return nil, false
		}
	}
	return segments, true
}

// conflictCopyKey 按 §1.4.3 确认的命名规则算出冲突副本的 key:
// "<name>.conflict-remote-<时间戳>.<ext>",只在最后一段(文件名)上插入
// 标记,前面的目录段不变。没有扩展名的文件(如 "README")产出
// "README.conflict-remote-<时间戳>"(不补一个空扩展名)。时间戳格式是
// 本包内部实现细节(设计文档只给了例子,没有钉死具体格式),用不含冒号/
// 空格的紧凑 UTC 数字串,可以直接出现在文件名里。
func conflictCopyKey(key string, at time.Time) string {
	dir, name := "", key
	if idx := strings.LastIndex(key, "/"); idx >= 0 {
		dir, name = key[:idx], key[idx+1:]
	}
	base, ext := name, ""
	if idx := strings.LastIndex(name, "."); idx > 0 {
		base, ext = name[:idx], name[idx:]
	}
	newName := base + ".conflict-remote-" + at.UTC().Format("20060102150405") + ext
	if dir == "" {
		return newName
	}
	return dir + "/" + newName
}
