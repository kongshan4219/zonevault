// run.go 实现 docs/slices/36-s3-bucket-sync.md §4.1 决策 1 确认的同步执行
// 模型:POST .../run 同步阻塞至完成,响应体直接带最终结果。核心是 §1.4 的
// 双向镜像删除算法:拿"本地当前状态""远端当前状态""上次同步的基线快照"
// 三者按 key 逐一比较,推出这次要做的动作。
//
// 关键性质(设计推导,不是显式写在文档里的特例分支):基线为空(从未同步过)
// 时,每个 key 的 wasLocal/wasRemote 恒为 false,下面 decideForKey 里唯一
// 可能触发删除的两个分支(remote 删除导致本地镜像删除、local 删除导致
// 远端镜像删除)都要求 wasRemote/wasLocal 为 true 才会走到,天然不可能触发
// ——首次同步的"零删除并集"(§1.4.2)是这个统一算法在空基线下的自然结果,
// 不需要单独的 isFirstSync 分支;isFirstSync 字段只在结果里报告用
// (§3.4),不参与决策。
package s3sync

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/feature/s3/manager"
	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/google/uuid"

	"zonevault/internal/files"
	"zonevault/internal/idgen"
	"zonevault/internal/uploadcache"
	"zonevault/internal/zonewrite"
)

// tryAcquire/release 实现 §3.2 的进程内并发保护:同一个 targetID 同时只
// 允许一次 Run。
func (s *Service) tryAcquire(targetID uuid.UUID) bool {
	s.running.Lock()
	defer s.running.Unlock()
	if s.runningTargets == nil {
		s.runningTargets = make(map[uuid.UUID]struct{})
	}
	if _, busy := s.runningTargets[targetID]; busy {
		return false
	}
	s.runningTargets[targetID] = struct{}{}
	return true
}

func (s *Service) releaseRunning(targetID uuid.UUID) {
	s.running.Lock()
	defer s.running.Unlock()
	delete(s.runningTargets, targetID)
}

// remoteObject 是远端一侧列出来的对象,ETag 原样保留引号(和 baseline 表
// remote_etag 列的存储约定一致,直接比较不用每次都剥引号)。
type remoteObject struct {
	etag string
	size int64
}

// baselineRow 是 s3_sync_baseline_entries 一行的内存形态,nil 表示对应一侧
// 当时没有这个 key(§5.2)。
type baselineRow struct {
	localMD5   *string
	remoteETag *string
}

func (s *Service) loadBaseline(ctx context.Context, cfg *resolved, targetID uuid.UUID) (map[string]baselineRow, *Error) {
	rows, err := cfg.db.QueryContext(ctx, fmt.Sprintf(
		"SELECT object_key, local_md5, remote_etag FROM `%s` WHERE target_id = ?", cfg.baselineTable), targetID[:])
	if err != nil {
		return nil, &Error{Code: CodeInternal, Err: fmt.Errorf("load baseline: %w", err)}
	}
	defer rows.Close()

	out := make(map[string]baselineRow)
	for rows.Next() {
		var key string
		var localMD5, remoteETag sql.NullString
		if err := rows.Scan(&key, &localMD5, &remoteETag); err != nil {
			return nil, &Error{Code: CodeInternal, Err: fmt.Errorf("scan baseline row: %w", err)}
		}
		var row baselineRow
		if localMD5.Valid {
			v := localMD5.String
			row.localMD5 = &v
		}
		if remoteETag.Valid {
			v := remoteETag.String
			row.remoteETag = &v
		}
		out[key] = row
	}
	if err := rows.Err(); err != nil {
		return nil, &Error{Code: CodeInternal, Err: fmt.Errorf("iterate baseline rows: %w", err)}
	}
	return out, nil
}

// listRemoteObjects 用 ListObjectsV2 分页拉出远端桶的全部对象。这一步失败
// (认证/连接/桶不存在)必须直接向上层返回、不落任何改动——对应原型"比对/
// 连接阶段失败……直接进入'同步未能开始'弹窗，不产生任何改动"(§2)。
func (s *Service) listRemoteObjects(ctx context.Context, client *awss3.Client, bucket string) (map[string]remoteObject, *Error) {
	out := make(map[string]remoteObject)
	paginator := awss3.NewListObjectsV2Paginator(client, &awss3.ListObjectsV2Input{Bucket: aws.String(bucket)})
	for paginator.HasMorePages() {
		page, err := paginator.NextPage(ctx)
		if err != nil {
			return nil, classifyUpstreamErr(err)
		}
		for _, obj := range page.Contents {
			if obj.Key == nil {
				continue
			}
			// 兼容端点可能自动生成零字节目录占位，它不对应本地文件。
			// 只忽略大小明确为零的末尾斜线 key；普通空文件照常同步，
			// 非零或大小缺失的同形 key 仍交给执行阶段明确报错。
			if strings.HasSuffix(*obj.Key, "/") && obj.Size != nil && *obj.Size == 0 {
				continue
			}
			out[*obj.Key] = remoteObject{etag: aws.ToString(obj.ETag), size: aws.ToInt64(obj.Size)}
		}
	}
	return out, nil
}

// etagMatchesMD5 判断远端 ETag 是否等于本地内容的 MD5——真实 S3 只有非
// 分段上传的对象,ETag 才恰好是内容的 MD5 十六进制值;分段上传的 ETag 形如
// "xxxxxxxx-N",带一个连字符,不是任何单一算法的哈希,无法和本地 MD5 直接
// 比较,保守按"不相等"处理(会被判定为内容不同,顶多多生成一次冲突副本或
// 多传一次,不会因为误判"相同"而漏检真正的差异)。
func etagMatchesMD5(etag, md5Hex string) bool {
	if md5Hex == "" {
		return false
	}
	clean := strings.Trim(etag, `"`)
	if strings.Contains(clean, "-") {
		return false
	}
	return strings.EqualFold(clean, md5Hex)
}

// execState 收集一次 Run 过程中逐 key 处理的结果,循环结束后统一落库。
type execState struct {
	result          RunResult
	baselineUpserts map[string]baselineRow
	baselineDeletes []string
}

func (e *execState) setBaseline(key string, localMD5, remoteETag *string) {
	e.baselineUpserts[key] = baselineRow{localMD5: localMD5, remoteETag: remoteETag}
}

func (e *execState) fail(key, reason string) {
	e.result.Failed = append(e.result.Failed, FailedEntry{Key: key, Reason: reason})
}

func strPtr(v string) *string { return &v }

// syncContext 收拢"列本地清单 + 列远端清单 + 读基线 + 排序 key 并集"这部分
// 只读准备工作——Run 和 Preview(§4.4 只读预览接口)都是先做完这一步,
// 再分别决定"执行"还是"只统计不执行"。这一步本身不做任何写入,分开成
// gatherSyncContext 是本轮按用户确认补上 Preview 时做的重构,行为对 Run
// 没有影响。
type syncContext struct {
	target         Target
	bucketRootID   uuid.UUID
	bucketRootPath string
	client         *awss3.Client
	localByKey     map[string]localObject
	remoteObjects  map[string]remoteObject
	baseline       map[string]baselineRow
	sortedKeys     []string
	pendingKeys    map[string]bool
	publications   map[string]uuid.UUID
}

// gatherSyncContext 是 Run/Preview 共用的只读准备阶段:拿到目标配置、
// 本地清单、远端清单、基线快照,并算出三者的 key 并集(按字典序排序,
// 保证同一次调用内部处理顺序确定)。这一步失败(认证/连接/桶不存在等)
// 必须直接向上层返回、不产生任何改动。
func (s *Service) gatherSyncContext(ctx context.Context, cfg *resolved, ownerID, id uuid.UUID) (*syncContext, *Error) {
	target, ferr := s.getOwnedTarget(ctx, cfg, ownerID, id)
	if ferr != nil {
		return nil, ferr
	}

	bucketRootID, ferr := s.resolveBucketRoot(ctx, ownerID, target.BucketID)
	if ferr != nil {
		return nil, ferr
	}
	bucketRootPath, ffErr := s.Files.FullPath(ctx, ownerID, bucketRootID)
	if ffErr != nil {
		return nil, &Error{Code: CodeInternal, Err: ffErr}
	}

	client := buildClient(target.Endpoint, target.AccessKeyID, target.SecretAccessKey, target.Region, s.ClientOptions...)
	remoteObjects, ferr := s.listRemoteObjects(ctx, client, target.RemoteBucket)
	if ferr != nil {
		return nil, ferr
	}

	baseline, ferr := s.loadBaseline(ctx, cfg, id)
	if ferr != nil {
		return nil, ferr
	}

	localByKey := make(map[string]localObject)
	allKeys := make(map[string]struct{}, len(remoteObjects)+len(baseline))
	for k := range remoteObjects {
		allKeys[k] = struct{}{}
	}
	for k := range baseline {
		allKeys[k] = struct{}{}
	}
	rows, err := cfg.db.QueryContext(ctx, fmt.Sprintf("SELECT object_key FROM `%s` WHERE target_id = ?", cfg.publicationsTable()), id[:])
	if err != nil {
		return nil, &Error{Code: CodeInternal, Err: err}
	}
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			rows.Close()
			return nil, &Error{Code: CodeInternal, Err: err}
		}
		allKeys[key] = struct{}{}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, &Error{Code: CodeInternal, Err: err}
	}

	sortedKeys := make([]string, 0, len(allKeys))
	for k := range allKeys {
		sortedKeys = append(sortedKeys, k)
	}
	sort.Strings(sortedKeys)

	sc := &syncContext{
		target: target, bucketRootID: bucketRootID, bucketRootPath: bucketRootPath, client: client,
		localByKey: localByKey, remoteObjects: remoteObjects, baseline: baseline, sortedKeys: sortedKeys,
		pendingKeys: make(map[string]bool), publications: make(map[string]uuid.UUID),
	}
	if ferr := s.refreshLocalState(ctx, cfg, sc, ownerID, id); ferr != nil {
		return nil, ferr
	}
	return sc, nil
}

// Run 实现 POST .../targets/{id}/run:同步阻塞至完成,响应见 §3.4。
func (s *Service) Run(ctx context.Context, ownerID, id uuid.UUID) (RunResult, *Error) {
	if !s.tryAcquire(id) {
		return RunResult{}, &Error{Code: CodeSyncAlreadyRunning}
	}
	defer s.releaseRunning(id)

	cfg, err := s.resolve()
	if err != nil {
		return RunResult{}, &Error{Code: CodeInternal, Err: err}
	}

	sc, ferr := s.gatherSyncContext(ctx, cfg, ownerID, id)
	if ferr != nil {
		s.markRunFailed(ctx, cfg, id)
		return RunResult{}, ferr
	}

	if err := s.promotePublications(ctx, cfg, sc, id); err != nil {
		s.markRunFailed(ctx, cfg, id)
		return RunResult{}, &Error{Code: CodeInternal, Err: err}
	}
	uploader := buildUploader(sc.client)
	now := cfg.now().UTC()

	state := &execState{
		result:          RunResult{IsFirstSync: sc.target.IsFirstSync()},
		baselineUpserts: make(map[string]baselineRow),
	}

	for _, key := range sc.sortedKeys {
		if sc.pendingKeys[key] {
			continue
		}
		local, hasLocal := sc.localByKey[key]
		remote, hasRemote := sc.remoteObjects[key]
		base, hadBaseline := sc.baseline[key]
		s.decideAndExecuteKey(ctx, decideCtx{
			targetID: id, ownerID: ownerID, bucketRootID: sc.bucketRootID, bucketRootPath: sc.bucketRootPath,
			remoteBucket: sc.target.RemoteBucket, client: sc.client, uploader: uploader, cfg: cfg, now: now,
		}, state, key, hasLocal, local, hasRemote, remote, hadBaseline, base)
	}

	if err := s.commitRun(ctx, cfg, id, state, now); err != nil {
		s.markRunFailed(ctx, cfg, id)
		return RunResult{}, &Error{Code: CodeInternal, Err: err}
	}

	sort.Slice(state.result.Failed, func(i, j int) bool { return state.result.Failed[i].Key < state.result.Failed[j].Key })
	sort.Slice(state.result.Conflicts, func(i, j int) bool { return state.result.Conflicts[i].Key < state.result.Conflicts[j].Key })
	// Conflicts/Failed 为空时保持零值 nil slice 会被 encoding/json 序列化成
	// null 而不是 []——前端按数组类型直接 .length/.map,遇到 null 会抛异常
	// 导致整页白屏(用户黑盒验收时实测复现)。这里统一兜底成空切片,保证
	// 响应里这两个字段永远是数组。
	if state.result.Failed == nil {
		state.result.Failed = []FailedEntry{}
	}
	if state.result.Conflicts == nil {
		state.result.Conflicts = []ConflictEntry{}
	}
	return state.result, nil
}

// PreviewResult 是 GET .../targets/{id}/preview 的响应体(§3.4/§4.4):字段
// 和 RunResult 同一套,但没有 Failed——预览只比对不执行,还没有真正尝试
// 传输,无从谈起失败。
type PreviewResult struct {
	IsFirstSync   bool            `json:"isFirstSync"`
	Uploaded      int             `json:"uploaded"`
	Downloaded    int             `json:"downloaded"`
	DeletedLocal  int             `json:"deletedLocal"`
	DeletedRemote int             `json:"deletedRemote"`
	Conflicts     []ConflictEntry `json:"conflicts"`
}

// Preview 实现 GET .../targets/{id}/preview:复用 gatherSyncContext 拿到
// 和 Run 完全一样的本地/远端/基线快照,对每个 key 只调用 decideKey 算出
// 计划中的动作、累加计数,不执行任何上传/下载/删除,也不落库(不刷新
// 基线、不更新 last_sync_at)。不参与 §3.2 的并发锁——预览是纯读操作,
// 和同一目标正在执行的 Run 不冲突;两次调用之间远端可能变化,数字允许有
// 轻微误差(对齐 17-deep-gc candidates/run 分离的先例,§4.4 已确认)。
func (s *Service) Preview(ctx context.Context, ownerID, id uuid.UUID) (PreviewResult, *Error) {
	cfg, err := s.resolve()
	if err != nil {
		return PreviewResult{}, &Error{Code: CodeInternal, Err: err}
	}

	sc, ferr := s.gatherSyncContext(ctx, cfg, ownerID, id)
	if ferr != nil {
		return PreviewResult{}, ferr
	}

	now := cfg.now().UTC()
	result := PreviewResult{IsFirstSync: sc.target.IsFirstSync()}

	for _, key := range sc.sortedKeys {
		if sc.pendingKeys[key] {
			continue
		}
		local, hasLocal := sc.localByKey[key]
		remote, hasRemote := sc.remoteObjects[key]
		base, hadBaseline := sc.baseline[key]
		action := decideKey(hasLocal, local, hasRemote, remote, hadBaseline, base)
		switch action.kind {
		case planUpload:
			result.Uploaded++
		case planDownload:
			result.Downloaded++
		case planConflict:
			result.Conflicts = append(result.Conflicts, ConflictEntry{Key: key, ConflictCopyKey: conflictCopyKey(key, now)})
		case planDeleteLocal:
			result.DeletedLocal++
		case planDeleteRemote:
			result.DeletedRemote++
		}
	}
	sort.Slice(result.Conflicts, func(i, j int) bool { return result.Conflicts[i].Key < result.Conflicts[j].Key })
	// 同上:避免零值 nil slice 序列化成 null 让前端 .length/.map 崩溃。
	if result.Conflicts == nil {
		result.Conflicts = []ConflictEntry{}
	}
	return result, nil
}

// resolveBucketRoot 找 bucketID 当前的根目录 file id,校验它属于 ownerID。
// internal/s3 没有暴露 GetBucketByID,复用 ListBuckets 过滤(和
// bucketOwnedByUser 同一个理由)。如果桶已经被解绑(用户在 S3 桶管理页面
// 删除了绑定,但没有同时删除这条同步目标——docs/slices/
// 36-s3-bucket-sync.md 没有覆盖这个跨切片联动场景,是一个真实的产品设计
// 缺口,已经在交付报告里向用户标注),这里返回 CodeBucketNotFound,不
// 尝试级联清理。
func (s *Service) resolveBucketRoot(ctx context.Context, ownerID, bucketID uuid.UUID) (uuid.UUID, *Error) {
	if s.S3 == nil {
		return uuid.UUID{}, &Error{Code: CodeInternal, Err: errors.New("s3sync: S3 service not configured")}
	}
	buckets, serr := s.S3.ListBuckets(ctx, ownerID)
	if serr != nil {
		return uuid.UUID{}, &Error{Code: CodeInternal, Err: serr}
	}
	for _, b := range buckets {
		if b.ID == bucketID {
			return b.RootFileID, nil
		}
	}
	return uuid.UUID{}, &Error{Code: CodeBucketNotFound}
}

// markRunFailed 是 Run 失败路径上的记账:把这次尝试的时间写进 last_sync_at、
// last_sync_failed 置 1,不碰基线。前置失败(桶已解绑、端点不可达、密钥失效)
// 在 gatherSyncContext 就返回,走不到 commitRun——不记账就意味着 last_sync_at
// 停在旧值(或从未同步时的 NULL),scheduler.go 的 isDue 于是每一轮 60 秒扫描
// 都判定到期,对一个持续失败的目标每 60 秒重试一次、推一条失败消息,和
// docs/slices/37-s3-scheduled-sync.md §3.2 已确认的"不会无限高频重试、反复打
// 外部端点或本地资源"以及"失败时列表页'上次失败'标签置位"两条直接矛盾。
//
// 尽力而为:这条记账本身写失败不改变要返回给调用方的原始错误——调用方要看到
// 的是同步为什么失败,不是记账为什么失败。目标行已经不存在时(CodeTargetNotFound)
// UPDATE 命中 0 行,同样无害。
func (s *Service) markRunFailed(ctx context.Context, cfg *resolved, id uuid.UUID) {
	_, _ = cfg.db.ExecContext(ctx, fmt.Sprintf(
		"UPDATE `%s` SET last_sync_at = ?, last_sync_failed = 1 WHERE id = ?", cfg.targetsTable),
		cfg.now().UTC(), id[:])
}

// commitRun 在一个事务里把这次 Run 的基线变化和目标行的 last_sync_at/
// last_sync_failed 一起落库。
func (s *Service) commitRun(ctx context.Context, cfg *resolved, targetID uuid.UUID, state *execState, now time.Time) error {
	tx, err := cfg.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	for _, key := range state.baselineDeletes {
		if _, err := tx.ExecContext(ctx, fmt.Sprintf(
			"DELETE FROM `%s` WHERE target_id = ? AND object_key = ?", cfg.baselineTable), targetID[:], key); err != nil {
			return fmt.Errorf("delete baseline row: %w", err)
		}
	}
	for key, row := range state.baselineUpserts {
		var localVal, remoteVal any
		if row.localMD5 != nil {
			localVal = *row.localMD5
		}
		if row.remoteETag != nil {
			remoteVal = *row.remoteETag
		}
		newID := idgen.New()
		if _, err := tx.ExecContext(ctx, fmt.Sprintf(
			"INSERT INTO `%s` (id, target_id, object_key, local_md5, remote_etag, updated_at) VALUES (?, ?, ?, ?, ?, ?)"+
				" ON CONFLICT(target_id, object_key) DO UPDATE SET local_md5 = excluded.local_md5, remote_etag = excluded.remote_etag, updated_at = excluded.updated_at",
			cfg.baselineTable), newID[:], targetID[:], key, localVal, remoteVal, now); err != nil {
			return fmt.Errorf("upsert baseline row: %w", err)
		}
	}

	if _, err := tx.ExecContext(ctx, fmt.Sprintf(
		"UPDATE `%s` SET last_sync_at = ?, last_sync_failed = ? WHERE id = ?", cfg.targetsTable),
		now, len(state.result.Failed) > 0, targetID[:]); err != nil {
		return fmt.Errorf("update target: %w", err)
	}
	return tx.Commit()
}

// decideCtx 收拢 decideAndExecuteKey 需要的、每个 key 都一样的只读依赖,
// 避免函数签名爆炸。
type decideCtx struct {
	trackPublication bool
	// 冲突副本也使用发布回执，但确认的是原 key 的两侧版本。
	publicationKey string
	baselineMD5    string
	targetID       uuid.UUID
	expectedLocal  *localObject
	ownerID        uuid.UUID
	bucketRootID   uuid.UUID
	bucketRootPath string
	remoteBucket   string
	client         *awss3.Client
	uploader       *manager.Uploader
	cfg            *resolved
	now            time.Time
}

// planKind 是 decideKey 对一个 key 算出来的"计划动作"分类,Run(执行)和
// Preview(只统计)共用同一套分类,保证两者的判断逻辑不会跑偏。
type planKind int

const (
	planRefreshBaseline    planKind = iota // 内容一致,或两侧相对基线都没变但仍不同(遗留冲突)——不传输,只刷新基线
	planUpload                             // 本地覆盖远端(含本地独有新增)
	planDownload                           // 远端覆盖本地(含远端独有新增),Overwrite 区分是否覆盖已有本地文件
	planConflict                           // 真冲突(§1.4.3):下载远端到冲突副本 key,两侧原内容都不动
	planDeleteLocal                        // 远端删除,镜像删除本地
	planDeleteRemote                       // 本地删除,镜像删除远端
	planDeleteBaselineOnly                 // 两侧都没有,只是基线里的陈旧记录
)

// planAction 是 decideKey 的返回值,不含任何 I/O,可以被 Run 的执行分支和
// Preview 的统计分支共用。
type planAction struct {
	kind      planKind
	overwrite bool // 仅 planDownload 有意义
}

// decideKey 是 §1.4 双向镜像删除算法的核心决策——纯函数,不做任何 I/O:
// 结合一个 key 的本地/远端当前状态和基线,推出这次同步应该做的动作。
// Run 据此执行真正的上传/下载/删除,Preview 据此只统计不执行。
func decideKey(hasLocal bool, local localObject, hasRemote bool, remote remoteObject, hadBaseline bool, base baselineRow) planAction {
	wasLocal := hadBaseline && base.localMD5 != nil
	wasRemote := hadBaseline && base.remoteETag != nil

	switch {
	case hasLocal && hasRemote:
		if etagMatchesMD5(remote.etag, local.md5) {
			// 两侧内容一致,刷新基线即可,不需要任何传输。
			return planAction{kind: planRefreshBaseline}
		}
		localChanged := !wasLocal || base.localMD5 == nil || *base.localMD5 != local.md5
		remoteChanged := !wasRemote || base.remoteETag == nil || *base.remoteETag != remote.etag
		switch {
		case localChanged && remoteChanged:
			// 真冲突(§1.4.3):两侧都保留,把远端版本另存为本地的冲突
			// 副本,原 key 两侧都不动。首次同步(hadBaseline=false)时,
			// 两侧独立出现同名但内容不同的 key 落进这个分支——没有历史
			// 可比较,只能按"两边都改过"处理,同样是真冲突,不是新增。
			return planAction{kind: planConflict}
		case localChanged:
			// 只有本地变了,本地覆盖远端。
			return planAction{kind: planUpload}
		case remoteChanged:
			// 只有远端变了,远端覆盖本地。
			return planAction{kind: planDownload, overwrite: true}
		default:
			// 两侧相对基线都没变,但内容仍然不同——上一次同步遗留、用户
			// 还没手动处理的冲突,不重复上报,原样刷新基线。
			return planAction{kind: planRefreshBaseline}
		}

	case hasLocal && !hasRemote:
		if wasRemote {
			// §1.4.3 已确认修改与删除采用删除优先；即使本地修改也镜像删除。
			return planAction{kind: planDeleteLocal}
		}
		// 远端从未见过这个 key(含首次同步):本地独有,推到远端。
		return planAction{kind: planUpload}

	case !hasLocal && hasRemote:
		if wasLocal {
			// 本地在上次同步后删除了这个 key,镜像删除远端。
			return planAction{kind: planDeleteRemote}
		}
		// 本地从未见过这个 key(含首次同步):远端独有,拉到本地。
		return planAction{kind: planDownload, overwrite: false}

	default:
		// 两侧都没有,只是基线里的陈旧记录(两侧各自独立删除过),清掉即可。
		return planAction{kind: planDeleteBaselineOnly}
	}
}

// decideAndExecuteKey 调用 decideKey 拿到计划动作,再实际执行对应的上传/
// 下载/删除,并把结果累加进 state(计数、基线变更、失败列表)。
func (s *Service) decideAndExecuteKey(ctx context.Context, dc decideCtx, state *execState, key string,
	hasLocal bool, local localObject, hasRemote bool, remote remoteObject, hadBaseline bool, base baselineRow) {

	action := decideKey(hasLocal, local, hasRemote, remote, hadBaseline, base)
	switch action.kind {
	case planRefreshBaseline:
		state.setBaseline(key, strPtr(local.md5), strPtr(remote.etag))

	case planConflict:
		copyKey := conflictCopyKey(key, dc.now)
		dc.trackPublication = true
		dc.publicationKey = key
		dc.baselineMD5 = local.md5
		if _, ferr := s.downloadToLocal(ctx, dc, key, copyKey, false); ferr != nil {
			state.fail(key, "生成冲突副本失败: "+ferr.Error())
			return
		}
		state.result.Conflicts = append(state.result.Conflicts, ConflictEntry{Key: key, ConflictCopyKey: copyKey})

	case planUpload:
		etag, ferr := s.uploadToRemote(ctx, dc, key, local.contentID)
		if ferr != nil {
			state.fail(key, "上传到远端失败: "+ferr.Error())
			return
		}
		state.result.Uploaded++
		state.setBaseline(key, strPtr(local.md5), strPtr(etag))

	case planDownload:
		dc.trackPublication = true
		if hasLocal {
			copy := local
			dc.expectedLocal = &copy
		}
		_, ferr := s.downloadToLocal(ctx, dc, key, key, action.overwrite)
		if ferr != nil {
			state.fail(key, "从远端下载失败: "+ferr.Error())
			return
		}
		state.result.Downloaded++

	case planDeleteLocal:
		if ferr := s.deleteLocalObject(ctx, dc.ownerID, local.nodeID); ferr != nil {
			state.fail(key, "删除本地文件失败: "+ferr.Error())
			return
		}
		state.result.DeletedLocal++
		state.baselineDeletes = append(state.baselineDeletes, key)

	case planDeleteRemote:
		if ferr := deleteRemoteObject(ctx, dc.client, dc.remoteBucket, key); ferr != nil {
			state.fail(key, "删除远端对象失败: "+ferr.Error())
			return
		}
		state.result.DeletedRemote++
		state.baselineDeletes = append(state.baselineDeletes, key)

	case planDeleteBaselineOnly:
		state.baselineDeletes = append(state.baselineDeletes, key)
	}
}

// uploadToRemote 把本地内容(contentID)上传到远端 key,返回上传成功后
// 远端返回的权威 ETag(不假设它等于本地 MD5——manager.Uploader 可能悄悄
// 选择了分段上传)。
func (s *Service) uploadToRemote(ctx context.Context, dc decideCtx, key string, contentID uuid.UUID) (string, *Error) {
	release, err := s.ZoneWrite.AcquireContentRead(ctx)
	if err != nil {
		return "", &Error{Code: CodeInternal, Err: err}
	}
	defer release()
	loc, found, ok, err := s.ZoneWrite.ResolveContent(ctx, contentID)
	if err != nil || !found {
		return "", &Error{Code: CodeInternal, Err: fmt.Errorf("resolve content %s: %w", contentID, err)}
	}
	if !ok {
		return "", &Error{Code: CodeInternal, Err: errors.New("本地内容所在设备当前不可用")}
	}
	segReader := zonewrite.NewSegmentReaderContext(ctx, loc.MountPoint, loc.Segments, loc.TotalLength)
	defer segReader.Close()

	out, uerr := dc.uploader.Upload(ctx, &awss3.PutObjectInput{
		Bucket: aws.String(dc.remoteBucket),
		Key:    aws.String(key),
		Body:   segReader,
	})
	if uerr != nil {
		return "", classifyUpstreamErr(uerr)
	}
	return aws.ToString(out.ETag), nil
}

// downloadToLocal 从远端拉取 key 的内容,走和 S3 PutObject(切片 26)相同的
// "暂存+入队"落盘路径——本次 HTTP 请求(其实是这次 Run)不直接写 zone,真正
// 落地由已经在跑的 zonewrite 后台 worker 完成(§3.2)。返回值 md5Hex 来自
// StageFile 的即时计算结果,不等 worker 落地完成后再反查——即将入队的这份
// 内容的 md5 现在就已经确定,不需要等待。localKey 是本地落盘用的 key,可以
// 和远端 key 不同(冲突副本场景)。
func (s *Service) downloadToLocal(ctx context.Context, dc decideCtx, remoteKey, localKey string, overwrite bool) (string, *Error) {
	segments, ok := splitSyncKey(localKey)
	if !ok {
		return "", &Error{Code: CodeInternal, Err: fmt.Errorf("invalid key %q", localKey)}
	}

	out, err := dc.client.GetObject(ctx, &awss3.GetObjectInput{Bucket: aws.String(dc.remoteBucket), Key: aws.String(remoteKey)})
	if err != nil {
		return "", classifyUpstreamErr(err)
	}
	defer out.Body.Close()
	if out.ContentLength == nil {
		return "", &Error{Code: CodeInternal, Err: errors.New("远端未返回内容长度")}
	}
	declaredSize := uint64(*out.ContentLength)
	// maxObjectSize 为 0 表示没有配置独立上限,这时唯一的边界是下面的缓存
	// 配额预占(docs/slices/51-sync-large-object-pull.md §1 决策 2)。
	if dc.cfg.maxObjectSize > 0 && declaredSize > dc.cfg.maxObjectSize {
		return "", &Error{Code: CodeInternal, Err: fmt.Errorf("对象 %s 超出配置的同步上限 %s",
			formatBytes(declaredSize), formatBytes(dc.cfg.maxObjectSize))}
	}

	if _, ferr := s.Files.EnsureFolderPath(ctx, dc.ownerID, &dc.bucketRootID, segments[:len(segments)-1]); ferr != nil {
		return "", &Error{Code: CodeInternal, Err: ferr}
	}

	upload, ok := s.UploadCache.BeginUpload(declaredSize)
	if !ok {
		// 预占失败有两种成因:对象本身就比缓存总配额大(调大配额才可能成功),
		// 或者当前被其它在途上传占着(等一会儿重试就行)。把剩余和总量都写进
		// 原因里,用户在同步结果弹窗上就能自己分辨是哪一种。
		return "", &Error{Code: CodeInternal, Err: fmt.Errorf("对象 %s 放不进上传缓存（剩余 %s / 共 %s），稍后重试或调大 upload_cache.max_bytes",
			formatBytes(declaredSize), formatBytes(s.UploadCache.Remaining()), formatBytes(s.UploadCache.MaxBytes))}
	}
	defer upload.Close()

	// limit 传本次声明大小,不是全局上限:预占的就是这个数,远端声明小、实际
	// 大时应该立刻命中 ErrSizeExceeded,而不是一路写到全局上限才发现。
	sha256Hex, md5Hex, size, err := upload.Stage(out.Body, declaredSize)
	if err != nil {
		if errors.Is(err, uploadcache.ErrSizeExceeded) {
			return "", &Error{Code: CodeInternal, Err: fmt.Errorf("对象实际大小超出声明值")}
		}
		return "", &Error{Code: CodeInternal, Err: err}
	}

	targetPath := strings.TrimSuffix(dc.bucketRootPath, "/") + "/" + localKey
	task := uploadcache.Task{UserID: dc.ownerID, SHA256: sha256Hex, Path: targetPath, SizeBytes: size, Overwrite: overwrite}
	var insertErr error
	if dc.trackPublication {
		publicationKey, baselineMD5 := localKey, md5Hex
		if dc.publicationKey != "" {
			publicationKey, baselineMD5 = dc.publicationKey, dc.baselineMD5
		}
		// 列举和 GET 之间可能发生远端编辑，回执必须关联实际读取的版本。
		insertErr = s.enqueueDownload(ctx, dc, publicationKey, baselineMD5, aws.ToString(out.ETag), task, dc.expectedLocal, upload)
	} else {
		insertErr = upload.Commit(ctx, task)
	}
	if err := insertErr; err != nil {
		return "", &Error{Code: CodeInternal, Err: err}
	}
	return md5Hex, nil
}

// deleteRemoteObject 删除远端一个 key。真实 S3 的 DeleteObject 本身就是
// 幂等的(key 不存在也返回成功),不需要额外处理"已经不存在"这种情况。
func deleteRemoteObject(ctx context.Context, client *awss3.Client, bucket, key string) *Error {
	if _, err := client.DeleteObject(ctx, &awss3.DeleteObjectInput{Bucket: aws.String(bucket), Key: aws.String(key)}); err != nil {
		return classifyUpstreamErr(err)
	}
	return nil
}

// deleteLocalObject 删除本地一个文件节点,复用现有回收站(和
// internal/s3api 的 handleDeleteObject 是同一个思路)。节点已经不存在时
// 按幂等处理,不算失败。
func (s *Service) deleteLocalObject(ctx context.Context, ownerID, nodeID uuid.UUID) *Error {
	if ferr := s.Files.Delete(ctx, ownerID, nodeID); ferr != nil && ferr.Code != files.CodeNotFound {
		return &Error{Code: CodeInternal, Err: ferr}
	}
	return nil
}
