// multipart.go 实现 docs/slices/39-s3-multipart-upload.md §5 的分段上传会话
// 存储:s3_multipart_uploads(一次会话)/s3_multipart_parts(会话内的一个
// 已上传分段)两张表的增删查。本文件只管数据,不碰分段的物理暂存文件——
// 那部分由 internal/s3api 直接管理(§3.1 的固定路径命名),不经过这里。
package s3

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"zonevault/internal/idgen"
)

// MultipartUpload 是 s3_multipart_uploads 表一行的读出形态。
type MultipartUpload struct {
	ID        uuid.UUID
	UserID    uuid.UUID
	BucketID  uuid.UUID
	Key       string
	CreatedAt time.Time
}

// MultipartPart 是 s3_multipart_parts 表一行的读出形态。
type MultipartPart struct {
	UploadID   uuid.UUID
	PartNumber int
	MD5        string
	SizeBytes  uint64
	CreatedAt  time.Time
}

// CreateMultipartUpload 新建一次分段上传会话,返回的 ID 就是 S3 协议里的
// UploadId。不做 key 语法/桶归属校验——调用方(internal/s3api)在这之前已经
// 按 PutObject 同一套规则校验过。
func (s *Service) CreateMultipartUpload(ctx context.Context, userID, bucketID uuid.UUID, key string) (MultipartUpload, error) {
	cfg, err := s.resolve()
	if err != nil {
		return MultipartUpload{}, err
	}
	now := cfg.now().UTC()
	id := idgen.New()
	if _, err := cfg.db.ExecContext(ctx, fmt.Sprintf(
		"INSERT INTO `%s` (id, user_id, bucket_id, object_key, created_at) VALUES (?, ?, ?, ?, ?)", cfg.multipartUploadsTable),
		id[:], userID[:], bucketID[:], key, now,
	); err != nil {
		return MultipartUpload{}, fmt.Errorf("s3: create multipart upload: %w", err)
	}
	return MultipartUpload{ID: id, UserID: userID, BucketID: bucketID, Key: key, CreatedAt: now}, nil
}

// GetMultipartUpload 按 UploadId 查一行会话。found=false 覆盖"根本不存在"
// 这一种情况——调用方还需要额外比较 UserID/BucketID/Key 是否匹配当前请求
// (docs/slices/39-s3-multipart-upload.md §4.2),那两种情况和"不存在"一样
// 统一报 NoSuchUpload,不在这里区分。
func (s *Service) GetMultipartUpload(ctx context.Context, id uuid.UUID) (MultipartUpload, bool, error) {
	cfg, err := s.resolve()
	if err != nil {
		return MultipartUpload{}, false, err
	}
	var u MultipartUpload
	row := cfg.db.QueryRowContext(ctx, fmt.Sprintf(
		"SELECT id, user_id, bucket_id, object_key, created_at FROM `%s` WHERE id = ?", cfg.multipartUploadsTable), id[:])
	if err := row.Scan(&u.ID, &u.UserID, &u.BucketID, &u.Key, &u.CreatedAt); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return MultipartUpload{}, false, nil
		}
		return MultipartUpload{}, false, fmt.Errorf("s3: get multipart upload: %w", err)
	}
	return u, true, nil
}

// PutPart 记录一个已经落盘完成的分段(md5/size 已经算好)。同一个
// (uploadID, partNumber) 再次调用直接覆盖——S3 协议允许在 Complete/Abort
// 之前重新上传同一个分段号(docs/slices/39-s3-multipart-upload.md §3.1)。
func (s *Service) PutPart(ctx context.Context, uploadID uuid.UUID, partNumber int, md5Hex string, sizeBytes uint64) error {
	cfg, err := s.resolve()
	if err != nil {
		return err
	}
	now := cfg.now().UTC()
	if _, err := cfg.db.ExecContext(ctx, fmt.Sprintf(
		"INSERT INTO `%s` (upload_id, part_number, md5, size_bytes, created_at) VALUES (?, ?, ?, ?, ?) ON CONFLICT(upload_id, part_number) DO UPDATE SET md5 = excluded.md5, size_bytes = excluded.size_bytes, created_at = excluded.created_at", cfg.multipartPartsTable),
		uploadID[:], partNumber, md5Hex, sizeBytes, now,
	); err != nil {
		return fmt.Errorf("s3: put part: %w", err)
	}
	return nil
}

// GetPart 查一个分段是否已经存在,供 UploadPart 覆盖上传前取旧分段的大小
// (释放旧配额用,docs/slices/39-s3-multipart-upload.md §3.1)。
func (s *Service) GetPart(ctx context.Context, uploadID uuid.UUID, partNumber int) (MultipartPart, bool, error) {
	cfg, err := s.resolve()
	if err != nil {
		return MultipartPart{}, false, err
	}
	var p MultipartPart
	row := cfg.db.QueryRowContext(ctx, fmt.Sprintf(
		"SELECT upload_id, part_number, md5, size_bytes, created_at FROM `%s` WHERE upload_id = ? AND part_number = ?",
		cfg.multipartPartsTable), uploadID[:], partNumber)
	if err := row.Scan(&p.UploadID, &p.PartNumber, &p.MD5, &p.SizeBytes, &p.CreatedAt); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return MultipartPart{}, false, nil
		}
		return MultipartPart{}, false, fmt.Errorf("s3: get part: %w", err)
	}
	return p, true, nil
}

// ListParts 返回一次会话的全部分段,不保证顺序(调用方自己按 PartNumber
// 排序/索引,见 CompleteMultipartUpload 的校验逻辑)。
func (s *Service) ListParts(ctx context.Context, uploadID uuid.UUID) ([]MultipartPart, error) {
	cfg, err := s.resolve()
	if err != nil {
		return nil, err
	}
	rows, err := cfg.db.QueryContext(ctx, fmt.Sprintf(
		"SELECT upload_id, part_number, md5, size_bytes, created_at FROM `%s` WHERE upload_id = ?",
		cfg.multipartPartsTable), uploadID[:])
	if err != nil {
		return nil, fmt.Errorf("s3: list parts: %w", err)
	}
	defer rows.Close()
	var parts []MultipartPart
	for rows.Next() {
		var p MultipartPart
		if err := rows.Scan(&p.UploadID, &p.PartNumber, &p.MD5, &p.SizeBytes, &p.CreatedAt); err != nil {
			return nil, fmt.Errorf("s3: scan part: %w", err)
		}
		parts = append(parts, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("s3: iterate parts: %w", err)
	}
	return parts, nil
}

// DeleteMultipartUpload 删除一次会话及其全部分段的元数据行(不碰物理暂存
// 文件,那是调用方 internal/s3api 的职责)。UploadId 不存在时是无操作,不
// 报错——Complete/Abort 成功路径末尾都会调用它,调用方已经在此之前确认过
// 会话存在。
func (s *Service) DeleteMultipartUpload(ctx context.Context, uploadID uuid.UUID) error {
	cfg, err := s.resolve()
	if err != nil {
		return err
	}
	if _, err := cfg.db.ExecContext(ctx, fmt.Sprintf(
		"DELETE FROM `%s` WHERE upload_id = ?", cfg.multipartPartsTable), uploadID[:]); err != nil {
		return fmt.Errorf("s3: delete parts: %w", err)
	}
	if _, err := cfg.db.ExecContext(ctx, fmt.Sprintf(
		"DELETE FROM `%s` WHERE id = ?", cfg.multipartUploadsTable), uploadID[:]); err != nil {
		return fmt.Errorf("s3: delete multipart upload: %w", err)
	}
	return nil
}

// ResetAllMultipartUploads 清空两张表的全部行——分段上传会话不跨服务重启
// 存活(docs/slices/39-s3-multipart-upload.md §3.3),cmd/zonevaultd 在启动
// 时、开始监听之前调用一次,和 uploadcache.Reconcile 同一个时机。调用方
// 自己负责同时删除 <upload_cache.dir>/multipart/ 目录——这里只管数据库。
func (s *Service) ResetAllMultipartUploads(ctx context.Context) error {
	cfg, err := s.resolve()
	if err != nil {
		return err
	}
	if _, err := cfg.db.ExecContext(ctx, fmt.Sprintf("DELETE FROM `%s`", cfg.multipartPartsTable)); err != nil {
		return fmt.Errorf("s3: reset multipart parts: %w", err)
	}
	if _, err := cfg.db.ExecContext(ctx, fmt.Sprintf("DELETE FROM `%s`", cfg.multipartUploadsTable)); err != nil {
		return fmt.Errorf("s3: reset multipart uploads: %w", err)
	}
	return nil
}
