// targets.go 实现 docs/slices/36-s3-bucket-sync.md §4.4 的目标管理四件套:
// List/Create/Update/Delete,校验规则见 §3.3。
package s3sync

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"

	"zonevault/internal/database"
	"zonevault/internal/idgen"
)

const minRemoteBucketLength = 1
const maxRemoteBucketLength = 63

// validateEndpoint/validateRemoteBucket/validateAccessKeyID 对应 §3.3 的新建
// /编辑表单校验规则。remoteBucket 只做长度粗校验,不套用 AWS 桶命名正则——
// 这是"别人的" S3 实现(MinIO 等),命名规则未必和 AWS 一致,交给外部服务在
// 真正请求时判断(§3.3 已确认)。
func validateEndpoint(endpoint string) *Error {
	if !strings.HasPrefix(endpoint, "http://") && !strings.HasPrefix(endpoint, "https://") {
		return invalidRequest("endpoint 必须以 http:// 或 https:// 开头")
	}
	return nil
}

func validateRemoteBucket(name string) *Error {
	if len(name) < minRemoteBucketLength || len(name) > maxRemoteBucketLength {
		return invalidRequest(fmt.Sprintf("remoteBucket 长度需在 %d-%d 字符之间", minRemoteBucketLength, maxRemoteBucketLength))
	}
	return nil
}

func validateAccessKeyID(v string) *Error {
	if strings.TrimSpace(v) == "" {
		return invalidRequest("accessKeyId 不能为空")
	}
	return nil
}

// validateScheduleInterval 对应 §3.1 的校验规则:scheduleEnabled=true 时
// scheduleIntervalMinutes 必须落在 30~10080(30 分钟~7 天)之间;
// scheduleEnabled=false 时这个值不参与任何判断,不做范围校验。
func validateScheduleInterval(enabled bool, minutes int) *Error {
	if enabled && (minutes < 30 || minutes > 10080) {
		return invalidRequest("scheduleIntervalMinutes 必须在 30~10080 分钟之间")
	}
	return nil
}

// resolveScheduleInterval 和 resolveRegion(client.go)同一个"留空取默认值"
// 思路:0 表示调用方没有传,落库时用默认的 120 分钟(2 小时)。
func resolveScheduleInterval(minutes int) int {
	if minutes == 0 {
		return 120
	}
	return minutes
}

// CreateTargetInput 对应 POST .../targets 的请求体,四个凭证/端点字段新建
// 时全部必填(§3.3);Region 选填,留空按 us-east-1 处理。
type CreateTargetInput struct {
	BucketID                uuid.UUID
	Endpoint                string
	RemoteBucket            string
	Region                  string
	ScheduleEnabled         bool
	ScheduleIntervalMinutes int
	AccessKeyID             string
	SecretAccessKey         string
}

// UpdateTargetInput 对应 PATCH .../targets/{id}。SecretAccessKey 留空字符串
// 表示"不修改"——和 §3.3"编辑时留空 = 不修改已保存的值"、以及本包其它
// 编辑场景(§4.3 测试连接省略 secret)统一用同一个"空字符串代表未提供"的
// 约定,不用 *string 区分"传了空串"和"没传",简化调用方(§4.3 已经说明
// 这是纯技术实现取舍,不改变任何已确认的产品行为)。bucketId 不在这里——
// 编辑时不可更改(§3.3),改桶等于换了同步范围,语义上应该删除重建。Region
// 和 secretAccessKey 不是同一种"留空"语义:留空按 us-east-1 处理(不是
// "保留原值"),和 endpoint/remoteBucket/accessKeyId 一样每次都按传入值
// 覆盖。
type UpdateTargetInput struct {
	Endpoint                string
	RemoteBucket            string
	Region                  string
	ScheduleEnabled         bool
	ScheduleIntervalMinutes int
	AccessKeyID             string
	SecretAccessKey         string
}

// scanTargetRow 是 List/getOwnedTarget 共用的行扫描逻辑。
func scanTargetRow(row interface{ Scan(...any) error }) (Target, error) {
	var t Target
	var lastSyncAt sql.NullTime
	if err := row.Scan(&t.ID, &t.OwnerID, &t.BucketID, &t.Endpoint, &t.RemoteBucket, &t.Region,
		&t.ScheduleEnabled, &t.ScheduleIntervalMinutes,
		&t.AccessKeyID, &t.SecretAccessKey, &lastSyncAt, &t.LastSyncFailed, &t.CreatedAt); err != nil {
		return Target{}, err
	}
	if lastSyncAt.Valid {
		v := lastSyncAt.Time
		t.LastSyncAt = &v
	}
	return t, nil
}

const targetColumns = "id, owner_id, bucket_id, endpoint, remote_bucket, region, schedule_enabled, schedule_interval_minutes, access_key_id, secret_access_key, last_sync_at, last_sync_failed, created_at"

// List 实现 GET .../targets:列出当前用户的全部同步目标,BucketName 通过
// internal/s3.ListBuckets 联查一次性拼好(§3.1),不用前端再查一次。
func (s *Service) List(ctx context.Context, ownerID uuid.UUID) ([]Target, *Error) {
	cfg, err := s.resolve()
	if err != nil {
		return nil, &Error{Code: CodeInternal, Err: err}
	}
	rows, qerr := cfg.db.QueryContext(ctx, fmt.Sprintf(
		"SELECT %s FROM `%s` WHERE owner_id = ? ORDER BY created_at DESC", targetColumns, cfg.targetsTable), ownerID[:])
	if qerr != nil {
		return nil, &Error{Code: CodeInternal, Err: fmt.Errorf("list targets: %w", qerr)}
	}
	defer rows.Close()

	var items []Target
	for rows.Next() {
		t, serr := scanTargetRow(rows)
		if serr != nil {
			return nil, &Error{Code: CodeInternal, Err: fmt.Errorf("list targets scan: %w", serr)}
		}
		items = append(items, t)
	}
	if rerr := rows.Err(); rerr != nil {
		return nil, &Error{Code: CodeInternal, Err: fmt.Errorf("list targets rows: %w", rerr)}
	}

	if s.S3 != nil {
		buckets, serr := s.S3.ListBuckets(ctx, ownerID)
		if serr == nil {
			names := make(map[uuid.UUID]string, len(buckets))
			for _, b := range buckets {
				names[b.ID] = b.Name
			}
			for i := range items {
				items[i].BucketName = names[items[i].BucketID]
			}
		}
	}
	return items, nil
}

// getOwnedTarget 按 id + ownerID 查一行,找不到统一报 CodeTargetNotFound——
// 和 internal/files 的"存在但是别人的"与"完全不存在"不区分是同一个思路。
func (s *Service) getOwnedTarget(ctx context.Context, cfg *resolved, ownerID, id uuid.UUID) (Target, *Error) {
	row := cfg.db.QueryRowContext(ctx, fmt.Sprintf(
		"SELECT %s FROM `%s` WHERE id = ? AND owner_id = ?", targetColumns, cfg.targetsTable), id[:], ownerID[:])
	t, err := scanTargetRow(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Target{}, &Error{Code: CodeTargetNotFound}
		}
		return Target{}, &Error{Code: CodeInternal, Err: fmt.Errorf("get target: %w", err)}
	}
	return t, nil
}

// bucketOwnedByUser 校验 bucketID 存在且属于 ownerID(§3.3),复用
// internal/s3.ListBuckets 而不是直接查 buckets 表——本包不知道
// s3.Service.BucketsTable 的具体表名/结构,归属校验的权威判断留给
// internal/s3 自己(和它没有暴露 GetBucketByID 是同一个"按需暴露"风格,
// 这里用 ListBuckets 过滤,数据量是单用户的桶数,不是全局表,可以接受)。
func (s *Service) bucketOwnedByUser(ctx context.Context, ownerID, bucketID uuid.UUID) *Error {
	if s.S3 == nil {
		return &Error{Code: CodeInternal, Err: errors.New("s3sync: S3 service not configured")}
	}
	buckets, serr := s.S3.ListBuckets(ctx, ownerID)
	if serr != nil {
		return &Error{Code: CodeInternal, Err: serr}
	}
	for _, b := range buckets {
		if b.ID == bucketID {
			return nil
		}
	}
	return &Error{Code: CodeBucketNotFound}
}

// Create 实现 POST .../targets,校验规则见 §3.3。
func (s *Service) Create(ctx context.Context, ownerID uuid.UUID, in CreateTargetInput) (Target, *Error) {
	if in.BucketID == uuid.Nil {
		return Target{}, invalidRequest("bucketId 不能为空")
	}
	if ferr := validateEndpoint(in.Endpoint); ferr != nil {
		return Target{}, ferr
	}
	if ferr := validateRemoteBucket(in.RemoteBucket); ferr != nil {
		return Target{}, ferr
	}
	if ferr := validateAccessKeyID(in.AccessKeyID); ferr != nil {
		return Target{}, ferr
	}
	if strings.TrimSpace(in.SecretAccessKey) == "" {
		return Target{}, invalidRequest("secretAccessKey 不能为空")
	}
	if ferr := validateScheduleInterval(in.ScheduleEnabled, in.ScheduleIntervalMinutes); ferr != nil {
		return Target{}, ferr
	}
	if ferr := s.bucketOwnedByUser(ctx, ownerID, in.BucketID); ferr != nil {
		return Target{}, ferr
	}

	cfg, err := s.resolve()
	if err != nil {
		return Target{}, &Error{Code: CodeInternal, Err: err}
	}

	now := cfg.now().UTC()
	id := idgen.New()
	region := resolveRegion(in.Region)
	intervalMinutes := resolveScheduleInterval(in.ScheduleIntervalMinutes)
	_, execErr := cfg.db.ExecContext(ctx, fmt.Sprintf(
		"INSERT INTO `%s` (id, owner_id, bucket_id, endpoint, remote_bucket, region, schedule_enabled, schedule_interval_minutes, access_key_id, secret_access_key, last_sync_at, last_sync_failed, created_at)"+
			" VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, NULL, 0, ?)", cfg.targetsTable),
		id[:], ownerID[:], in.BucketID[:], in.Endpoint, in.RemoteBucket, region, in.ScheduleEnabled, intervalMinutes, in.AccessKeyID, in.SecretAccessKey, now)
	if execErr != nil {
		if isDuplicateKeyErr(execErr) {
			return Target{}, &Error{Code: CodeBucketAlreadyHasTarget}
		}
		return Target{}, &Error{Code: CodeInternal, Err: fmt.Errorf("create target: %w", execErr)}
	}
	return Target{
		ID: id, OwnerID: ownerID, BucketID: in.BucketID, Endpoint: in.Endpoint, RemoteBucket: in.RemoteBucket, Region: region,
		ScheduleEnabled: in.ScheduleEnabled, ScheduleIntervalMinutes: intervalMinutes,
		AccessKeyID: in.AccessKeyID, SecretAccessKey: in.SecretAccessKey, CreatedAt: now,
	}, nil
}

// Update 实现 PATCH .../targets/{id}:bucketId 不可改;secretAccessKey 留空
// (空字符串)= 不修改已保存的值(§3.3/§4.4)。
func (s *Service) Update(ctx context.Context, ownerID, id uuid.UUID, in UpdateTargetInput) (Target, *Error) {
	// 编辑与执行共用目标锁，避免旧范围的执行结果写回新范围。
	if !s.tryAcquire(id) {
		return Target{}, &Error{Code: CodeSyncAlreadyRunning}
	}
	defer s.releaseRunning(id)

	if ferr := validateEndpoint(in.Endpoint); ferr != nil {
		return Target{}, ferr
	}
	if ferr := validateRemoteBucket(in.RemoteBucket); ferr != nil {
		return Target{}, ferr
	}
	if ferr := validateAccessKeyID(in.AccessKeyID); ferr != nil {
		return Target{}, ferr
	}
	if ferr := validateScheduleInterval(in.ScheduleEnabled, in.ScheduleIntervalMinutes); ferr != nil {
		return Target{}, ferr
	}

	cfg, err := s.resolve()
	if err != nil {
		return Target{}, &Error{Code: CodeInternal, Err: err}
	}

	existing, ferr := s.getOwnedTarget(ctx, cfg, ownerID, id)
	if ferr != nil {
		return Target{}, ferr
	}

	secret := existing.SecretAccessKey
	if strings.TrimSpace(in.SecretAccessKey) != "" {
		secret = in.SecretAccessKey
	}
	region := resolveRegion(in.Region)
	intervalMinutes := resolveScheduleInterval(in.ScheduleIntervalMinutes)

	tx, err := cfg.db.BeginTx(ctx, nil)
	if err != nil {
		return Target{}, &Error{Code: CodeInternal, Err: err}
	}
	defer tx.Rollback()
	scopeChanged := strings.TrimRight(existing.Endpoint, "/") != strings.TrimRight(in.Endpoint, "/") || existing.RemoteBucket != in.RemoteBucket
	if scopeChanged {
		if _, err := tx.ExecContext(ctx, fmt.Sprintf("UPDATE `%s` SET state = 2 WHERE target_id = ?", cfg.publicationsTable()), id[:]); err != nil {
			return Target{}, &Error{Code: CodeInternal, Err: err}
		}
		if _, err := tx.ExecContext(ctx, fmt.Sprintf("DELETE FROM `%s` WHERE target_id = ?", cfg.baselineTable), id[:]); err != nil {
			return Target{}, &Error{Code: CodeInternal, Err: err}
		}
		if _, err := tx.ExecContext(ctx, fmt.Sprintf("UPDATE `%s` SET last_sync_at = NULL, last_sync_failed = 0 WHERE id = ?", cfg.targetsTable), id[:]); err != nil {
			return Target{}, &Error{Code: CodeInternal, Err: err}
		}
		existing.LastSyncAt = nil
		existing.LastSyncFailed = false
	}
	if _, execErr := tx.ExecContext(ctx, fmt.Sprintf(
		"UPDATE `%s` SET endpoint = ?, remote_bucket = ?, region = ?, schedule_enabled = ?, schedule_interval_minutes = ?, access_key_id = ?, secret_access_key = ? WHERE id = ?", cfg.targetsTable),
		in.Endpoint, in.RemoteBucket, region, in.ScheduleEnabled, intervalMinutes, in.AccessKeyID, secret, id[:]); execErr != nil {
		return Target{}, &Error{Code: CodeInternal, Err: fmt.Errorf("update target: %w", execErr)}
	}

	if err := tx.Commit(); err != nil {
		return Target{}, &Error{Code: CodeInternal, Err: err}
	}

	existing.Endpoint = in.Endpoint
	existing.RemoteBucket = in.RemoteBucket
	existing.Region = region
	existing.ScheduleEnabled = in.ScheduleEnabled
	existing.ScheduleIntervalMinutes = intervalMinutes
	existing.AccessKeyID = in.AccessKeyID
	existing.SecretAccessKey = secret
	return existing, nil
}

// Delete 实现 DELETE .../targets/{id}:同一个事务里删掉目标行和它全部的
// 基线快照行(§5.2),不影响 files/zone 数据。
func (s *Service) Delete(ctx context.Context, ownerID, id uuid.UUID) *Error {
	cfg, err := s.resolve()
	if err != nil {
		return &Error{Code: CodeInternal, Err: err}
	}

	tx, err := cfg.db.BeginTx(ctx, nil)
	if err != nil {
		return &Error{Code: CodeInternal, Err: err}
	}
	defer tx.Rollback()

	res, execErr := tx.ExecContext(ctx, fmt.Sprintf(
		"DELETE FROM `%s` WHERE id = ? AND owner_id = ?", cfg.targetsTable), id[:], ownerID[:])
	if execErr != nil {
		return &Error{Code: CodeInternal, Err: fmt.Errorf("delete target: %w", execErr)}
	}
	n, raErr := res.RowsAffected()
	if raErr != nil {
		return &Error{Code: CodeInternal, Err: raErr}
	}
	if n == 0 {
		return &Error{Code: CodeTargetNotFound}
	}
	if _, execErr := tx.ExecContext(ctx, fmt.Sprintf(
		"DELETE FROM `%s` WHERE target_id = ?", cfg.baselineTable), id[:]); execErr != nil {
		return &Error{Code: CodeInternal, Err: fmt.Errorf("delete baseline entries: %w", execErr)}
	}
	if _, err := tx.ExecContext(ctx, fmt.Sprintf("UPDATE `%s` SET state = 2 WHERE target_id = ?", cfg.publicationsTable()), id[:]); err != nil {
		return &Error{Code: CodeInternal, Err: err}
	}
	if err := tx.Commit(); err != nil {
		return &Error{Code: CodeInternal, Err: err}
	}
	return nil
}

// DeleteForBucketTx 在调用方的事务里删除这个桶的同步目标及其全部基线行
// (docs/slices/50-bucket-unbind-sync-cascade.md §5)。cmd/zonevaultd 把它接到
// s3.Service.OnDeleteBucket:Web 解绑和原生 S3 DeleteBucket 删除 buckets 行时
// 在同一个事务里调用,一起提交或一起回滚。uq_s3_sync_targets_bucket_id 保证
// 至多一个目标;没有目标时什么也不做。
func (s *Service) DeleteForBucketTx(ctx context.Context, tx *database.Tx, bucketID uuid.UUID) error {
	cfg, err := s.resolve()
	if err != nil {
		return err
	}
	var targetID uuid.UUID
	err = tx.QueryRowContext(ctx, fmt.Sprintf(
		"SELECT id FROM `%s` WHERE bucket_id = ?", cfg.targetsTable), bucketID[:]).Scan(&targetID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("s3sync: find target for bucket: %w", err)
	}
	return deleteTargetRows(ctx, tx, cfg, targetID)
}

// PurgeOrphans 删除已经没有对应桶的同步目标(连同基线行),再删除已经没有对应
// 目标的基线行,返回删掉的同步目标个数(docs/slices/50-bucket-unbind-sync-cascade.md
// §5)。cmd/zonevaultd 在启动时、开始监听之前调用一次:切片 50 之前解绑桶不会
// 连带删除同步目标,生产库里可能留有这样的孤儿;之后解绑恰逢同步进行中,
// commitRun 的 upsert 仍可能把基线行写回一个已删除的 target_id。启动时还没有
// 任何 Run 在跑,两步都不会和同步竞争。
//
// 桶 id 集合向 internal/s3 要,不在这里联表查 buckets——本包不知道那张表的
// 表名和列名;同步目标数量很少,在 Go 里比对足够。
func (s *Service) PurgeOrphans(ctx context.Context) (int, error) {
	cfg, err := s.resolve()
	if err != nil {
		return 0, err
	}
	if s.S3 == nil {
		return 0, errors.New("s3sync: S3 service not configured")
	}
	bucketIDs, err := s.S3.BucketIDs(ctx)
	if err != nil {
		return 0, err
	}

	rows, err := cfg.db.QueryContext(ctx, fmt.Sprintf("SELECT id, bucket_id FROM `%s`", cfg.targetsTable))
	if err != nil {
		return 0, fmt.Errorf("s3sync: list targets for orphan check: %w", err)
	}
	var orphans []uuid.UUID
	for rows.Next() {
		var id, bucketID uuid.UUID
		if serr := rows.Scan(&id, &bucketID); serr != nil {
			rows.Close()
			return 0, fmt.Errorf("s3sync: scan target for orphan check: %w", serr)
		}
		if _, ok := bucketIDs[bucketID]; !ok {
			orphans = append(orphans, id)
		}
	}
	rows.Close()
	if rerr := rows.Err(); rerr != nil {
		return 0, fmt.Errorf("s3sync: iterate targets for orphan check: %w", rerr)
	}

	removed := 0
	for _, id := range orphans {
		if derr := s.deleteTargetInTx(ctx, cfg, id); derr != nil {
			return removed, derr
		}
		removed++
	}

	if _, err := cfg.db.ExecContext(ctx, fmt.Sprintf(
		"DELETE FROM `%s` WHERE target_id NOT IN (SELECT id FROM `%s`)", cfg.baselineTable, cfg.targetsTable)); err != nil {
		return removed, fmt.Errorf("s3sync: purge dangling baseline entries: %w", err)
	}
	return removed, s.prunePublications(ctx, cfg)
}

// deleteTargetInTx 在自己开的事务里删除一个同步目标及其基线行。
func (s *Service) deleteTargetInTx(ctx context.Context, cfg *resolved, targetID uuid.UUID) error {
	tx, err := cfg.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := deleteTargetRows(ctx, tx, cfg, targetID); err != nil {
		return err
	}
	return tx.Commit()
}

// deleteTargetRows 删除一个同步目标的基线行和目标行本身,不校验归属——调用方
// 是系统级的级联与清理,不是某个用户发起的删除(那条路径是上面的 Delete)。
func deleteTargetRows(ctx context.Context, tx *database.Tx, cfg *resolved, targetID uuid.UUID) error {
	if _, err := tx.ExecContext(ctx, fmt.Sprintf("UPDATE `%s` SET state = 2 WHERE target_id = ?", cfg.publicationsTable()), targetID[:]); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, fmt.Sprintf(
		"DELETE FROM `%s` WHERE target_id = ?", cfg.baselineTable), targetID[:]); err != nil {
		return fmt.Errorf("s3sync: delete baseline entries: %w", err)
	}
	if _, err := tx.ExecContext(ctx, fmt.Sprintf(
		"DELETE FROM `%s` WHERE id = ?", cfg.targetsTable), targetID[:]); err != nil {
		return fmt.Errorf("s3sync: delete target: %w", err)
	}
	return nil
}
