import { useEffect, useRef, useState } from "react";
import {
  GCStreamDisconnected,
  ShallowGCFailedError,
  getDeepGCCandidates,
  getOverview,
  getZoneUsage,
  runDeepGC,
  runShallowGC,
  type DeepGCCandidates,
  type DeepGCResult,
  type OverviewResponse,
  type ShallowGCResult,
  type ZoneUsage,
} from "../../api/admin";

// 后台看板(docs/slices/11-admin-dashboard.md §3/§4),对应
// designs/zonevault/pages/admin-dashboard.html 确认过的原型:KPI 网格
// （设备/用户/文件/存储去重）+ 独立一行的上传队列卡片,数据来自
// GET /api/v1/admin/overview 一次性聚合返回,零查询参数。

type LoadState = "loading" | "loaded" | "error";

// GcState 是切片 13 浅 GC 按钮的状态机(docs/slices/13-shallow-gc.md
// §3.1),独立于上面看板整体的 LoadState——结果只存在于当前页面会话内存
// 中,不跨刷新持久化。"unknown" 是切片 45 新增的第六态:执行流在收到终止
// 行之前断开(网络中断),按已确认的设计决策"客户端断线不中止服务端执行"
// (docs/slices/45-gc-execution-progress.md §3),这不等于失败,不能和
// "error" 共用同一条文案。
type GcState = "idle" | "running" | "success" | "empty" | "error" | "unknown";

// GcProgress 是切片 45 新增的浅 GC 执行进度(docs/slices/
// 45-gc-execution-progress.md §3):"scanning" 对应清理死内容阶段(总数
// 未知),"progress" 是 done/total 已知之后的每一步,"stopped" 是中途失败时
// 定格显示的终态(done/total 保持失败前最后一次 progress 事件的值,不清零)。
type GcProgress = { phase: "scanning" | "progress" | "stopped"; done: number; total: number };

// ZoneUsageState 是切片 14 Zone 用量子卡片区的状态机(docs/slices/
// 14-zone-usage.md §3.1),和 GcState 是两条独立状态机,同挂在合并后的
// "Zone 用量 · 手动回收空间"卡片里。
type ZoneUsageState = "loading" | "content" | "empty" | "error";

// DeepGcCandidateState/DeepGcRunState 是切片 17 深度回收（压缩）的两条独立
// 状态机(docs/slices/17-deep-gc.md §3.1),嵌在同一张合并卡片里,和上面两条
// 状态机相互独立。
type DeepGcCandidateState = "idle" | "loading" | "content" | "empty" | "error";
// "unknown" 和 GcState 的同名新增态同一个理由(切片 45,断线不等于失败)。
type DeepGcRunState = "idle" | "running" | "success" | "partial" | "error" | "unknown";

// DeepGcProgress 是切片 45 新增的深 GC 执行进度。深 GC 不需要 GcProgress 那种
// "scanning" 不确定态——total 来自执行流的第一条 progress 事件(服务端算出的
// 实际候选数,可能比管理员填的"本次执行数量"小),不是提前假设,一开始
// deepGcProgress 是 null,第一条事件到达才出现进度条。stopped=true 时是
// 中途失败定格的终态,done/total 保持失败前最后一次事件的值。
type DeepGcProgress = { done: number; total: number; stopped: boolean };

// formatBytes 和 DeviceManagementPage.tsx/HomeShell.tsx 里的同名函数是同一个
// 实现,ZoneVault 的页面组件刻意不共享这类小工具(和后端各包 fixture 不共用
// 是同一个思路)。
function formatBytes(n: number): string {
  const units = ["字节", "KiB", "MiB", "GiB", "TiB", "PiB"];
  let v = n;
  let i = 0;
  while (v >= 1024 && i < units.length - 1) {
    v /= 1024;
    i++;
  }
  if (i === 0) return `${v} ${units[0]}`;
  const formatted = v.toFixed(1).replace(/\.0$/, "");
  return `${formatted} ${units[i]}`;
}

function KpiSkeleton() {
  return (
    <div className="panel-card kpi-card">
      <div className="skel skel-label" />
      <div className="skel skel-value" />
      <div className="skel skel-sub" />
    </div>
  );
}

export default function AdminDashboardPage() {
  const [overview, setOverview] = useState<OverviewResponse | null>(null);
  const [loadState, setLoadState] = useState<LoadState>("loading");
  const [refreshing, setRefreshing] = useState(false);
  const [refreshError, setRefreshError] = useState(false);
  const [gcState, setGcState] = useState<GcState>("idle");
  const [gcResult, setGcResult] = useState<ShallowGCResult | null>(null);
  const [gcProgress, setGcProgress] = useState<GcProgress | null>(null);
  const [zoneUsageState, setZoneUsageState] = useState<ZoneUsageState>("loading");
  const [zoneUsage, setZoneUsage] = useState<ZoneUsage | null>(null);
  const [deepGcThresholdInput, setDeepGcThresholdInput] = useState("50");
  const [deepGcCandidateState, setDeepGcCandidateState] = useState<DeepGcCandidateState>("idle");
  const [deepGcCandidates, setDeepGcCandidates] = useState<DeepGCCandidates | null>(null);
  const [deepGcExecCountInput, setDeepGcExecCountInput] = useState("20");
  const [deepGcRunState, setDeepGcRunState] = useState<DeepGcRunState>("idle");
  const [deepGcResult, setDeepGcResult] = useState<DeepGCResult | null>(null);
  const [deepGcProgress, setDeepGcProgress] = useState<DeepGcProgress | null>(null);

  // otherGcRunning 是 docs/slices/45-gc-execution-progress.md 补充确认的
  // "禁止重复发起 GC":来自最近一次 zone 用量快照的 gcInProgress,反映的是
  // "服务端现在有没有一个 GC 在跑"——覆盖"另一个标签页/页面刷新前发起的 GC
  // 还没跑完"这种本地 gcState/deepGcRunState 看不到的情况。两个按钮的
  // disabled 条件都是"这个标签页自己在跑" OR "别处有一个在跑",不需要具体
  // 进度,只是防止重复点击(服务端 409 GC_ALREADY_RUNNING 是兜底)。
  const gcActionRef = useRef(false);
  const usageRequestRef = useRef(0);
  const candidateRequestRef = useRef(0);
  const mountedRef = useRef(true);
  const otherGcRunning = zoneUsage?.gcInProgress ?? false;
  const gcStatusUnavailable = zoneUsageState !== "content";
  const localGcRunning = gcState === "running" || deepGcRunState === "running";

  function loadZoneUsage() {
    const request = ++usageRequestRef.current;
    setZoneUsageState("loading");
    getZoneUsage()
      .then((data) => {
        if (!mountedRef.current || request !== usageRequestRef.current) return;
        setZoneUsage(data);
        setZoneUsageState(data.available ? "content" : "empty");
      })
      .catch(() => {
        if (!mountedRef.current || request !== usageRequestRef.current) return;
        setZoneUsageState("error");
      });
  }

  function runGC() {
    if (gcActionRef.current || otherGcRunning || gcStatusUnavailable) return;
    gcActionRef.current = true;
    ++usageRequestRef.current;
    setGcState("running");
    setGcProgress({ phase: "scanning", done: 0, total: 0 });
    runShallowGC((progress) => {
      if (!mountedRef.current) return;
      setGcProgress(
        progress.phase === "scanning" ? { phase: "scanning", done: 0, total: 0 } : { phase: "progress", done: progress.done, total: progress.total },
      );
    })
      .then((result) => {
        if (!mountedRef.current) return;
        setGcProgress(null);
        setGcResult(result);
        setGcState(result.zonesReclaimed > 0 ? "success" : "empty");

      })
      .catch((err) => {
        if (!mountedRef.current) return;
        if (err instanceof ShallowGCFailedError) {
          // 中途失败——进度条定格在失败前最后一次成功的位置(切片 45),
          // 不清空,配合下面的失败提示一起展示"停在哪"。
          setGcProgress((prev) => (prev ? { phase: "stopped", done: prev.done, total: prev.total } : { phase: "stopped", done: 0, total: 0 }));
          setGcState("error");
          return;
        }
        setGcProgress(null);
        setGcState(err instanceof GCStreamDisconnected ? "unknown" : "error");
      })
      .finally(() => {
        gcActionRef.current = false;
        if (mountedRef.current) loadZoneUsage();
      });
  }

  // parseDeepGcThreshold/parseDeepGcExecCount 把输入框的原始字符串换算成
  // 调用接口要用的整数,允许用户中途清空/输入非法值,只在真正发起请求时兜底
  // 到合理默认值——受控 input 如果直接绑定校验后的数字,用户删空重新输入时
  // 光标会被"卡"在自动补回的数字上。
  function parseDeepGcThreshold(): number {
    const n = parseInt(deepGcThresholdInput, 10);
    if (!Number.isFinite(n)) return 50;
    return Math.min(99, Math.max(1, n));
  }

  function parseDeepGcExecCount(maxCandidates: number): number {
    const n = parseInt(deepGcExecCountInput, 10);
    if (!Number.isFinite(n)) return Math.min(maxCandidates, 20);
    return Math.min(maxCandidates, Math.max(1, n));
  }

  // handleDeepGcThresholdChange 对应 docs/slices/17-deep-gc.md §3.1:阈值
  // 输入变更会把候选/执行两条状态机都拨回 idle——候选池随阈值变化,旧结果
  // 不再可信,需要重新查询。
  function handleDeepGcThresholdChange(value: string) {
    if (gcActionRef.current) return;
    ++candidateRequestRef.current;
    setDeepGcThresholdInput(value);
    setDeepGcCandidateState("idle");
    setDeepGcCandidates(null);
    setDeepGcRunState("idle");
    setDeepGcResult(null);
  }

  function loadDeepGcCandidates() {
    const request = ++candidateRequestRef.current;
    const threshold = parseDeepGcThreshold();
    setDeepGcCandidateState("loading");
    getDeepGCCandidates(threshold)
      .then((data) => {
        if (!mountedRef.current || request !== candidateRequestRef.current) return;
        setDeepGcCandidates(data);
        if (!data.available) {
          // 没有唯一可写设备——原型确认的九个状态里没有单独覆盖这一种,复用
          // "查询失败"的重试态,和浅 GC 遇到同样情况时的处理方式一致。
          setDeepGcCandidateState("error");
          return;
        }
        setDeepGcCandidateState(data.candidateZones > 0 ? "content" : "empty");
        if (data.candidateZones > 0) {
          setDeepGcExecCountInput(String(Math.min(data.candidateZones, 20)));
        }
      })
      .catch(() => {
        if (!mountedRef.current || request !== candidateRequestRef.current) return;
        setDeepGcCandidateState("error");
      });
  }

  function runDeepGcAction() {
    if (!deepGcCandidates || !deepGcCandidates.available || gcActionRef.current || otherGcRunning || gcStatusUnavailable) return;
    gcActionRef.current = true;
    ++usageRequestRef.current;
    const threshold = parseDeepGcThreshold();
    const count = parseDeepGcExecCount(deepGcCandidates.candidateZones);
    setDeepGcRunState("running");
    // total 要等执行流的第一条 progress 事件才知道(服务端算出的实际候选数
    // 可能比 count 小),这里先置 null,不提前假设分母(docs/slices/
    // 45-gc-execution-progress.md §4)。
    setDeepGcProgress(null);
    runDeepGC(threshold, count, (progress) => {
      if (!mountedRef.current) return;
      setDeepGcProgress({ done: progress.done, total: progress.total, stopped: false });
    })
      .then((result) => {
        if (!mountedRef.current) return;
        setDeepGcResult(result);
        setDeepGcRunState(result.failed ? (result.reclaimed > 0 ? "partial" : "error") : "success");
        // 失败时进度条定格(切片 45),否则隐藏。
        setDeepGcProgress((prev) => (result.failed && prev ? { ...prev, stopped: true } : null));
        // 和浅 GC 同一个理由(§2"回收后的联动"):执行完之后候选池和 zone
        // 用量都变了,两处都重新拉一遍,避免停在执行前的旧数字。
        loadDeepGcCandidates();
      })
      .catch((err) => {
        if (!mountedRef.current) return;
        setDeepGcProgress(null);
        setDeepGcRunState(err instanceof GCStreamDisconnected ? "unknown" : "error");
      })
      .finally(() => {
        gcActionRef.current = false;
        if (mountedRef.current) loadZoneUsage();
      });
  }

  function load(isRefresh: boolean) {
    if (isRefresh) {
      setRefreshing(true);
      setRefreshError(false);
    } else {
      setLoadState("loading");
    }
    // 和 getOverview() 并发、互不等待(docs/slices/14-zone-usage.md §4 决策
    // 1):zone 用量的现场扫描可能比其它 KPI 的纯 DB 聚合慢得多,不该互相
    // 拖慢。
    loadZoneUsage();
    getOverview()
      .then((data) => {
        setOverview(data);
        setLoadState("loaded");
      })
      .catch(() => {
        // 刷新失败保留已经展示的旧数据,不整页清空(和参考项目
        // smr-manager Dashboard.tsx 的 load() 同一个处理方式,见切片文档
        // §3.1"刷新中"一行);首次加载失败才整页切到错误态。
        if (isRefresh) {
          setRefreshError(true);
        } else {
          setLoadState("error");
        }
      })
      .finally(() => {
        if (isRefresh) setRefreshing(false);
      });
  }

  useEffect(() => {
    mountedRef.current = true;
    load(false);
    return () => { mountedRef.current = false; };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);

  return (
    <div>
      <div className="page-header">
        <div>
          <h1 className="page-title">看板</h1>
          <p className="page-subtitle">设备、用户、文件与上传队列状态一览</p>
        </div>
        <div className="actions">
          <button type="button" className="btn btn-secondary" disabled={refreshing || loadState === "loading"} onClick={() => load(true)}>
            {refreshing ? (
              <span className="spinner" aria-hidden="true" />
            ) : (
              <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
                <path d="M21 12a9 9 0 1 1-3-6.7"></path>
                <polyline points="21 3 21 9 15 9"></polyline>
              </svg>
            )}
            {refreshing ? "刷新中…" : "刷新"}
          </button>
        </div>
      </div>

      {refreshError && (
        <div className="alert danger" style={{ marginBottom: 16 }}>
          <span className="dot" />
          <div>刷新失败，已保留上一次的数据，请稍后重试。</div>
        </div>
      )}

      {loadState === "loading" && (
        <>
          <div className="kpi-grid">
            <KpiSkeleton />
            <KpiSkeleton />
            <KpiSkeleton />
            <KpiSkeleton />
            <KpiSkeleton />
          </div>
          <div className="panel-card queue-card">
            <div className="skel" style={{ width: 44, height: 44, borderRadius: 12 }} />
            <div className="queue-body">
              <div className="skel" style={{ width: 96, height: 14, marginBottom: 8 }} />
              <div className="skel" style={{ width: 260, height: 12 }} />
            </div>
            <div className="skel" style={{ width: 72, height: 20 }} />
          </div>
        </>
      )}

      {loadState === "error" && (
        <div className="table-error">
          <div className="alert danger">
            <span className="dot" />
            <div>看板数据加载失败，请检查网络后重试。</div>
          </div>
          <button type="button" className="btn btn-secondary" onClick={() => load(false)}>
            <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
              <path d="M21 12a9 9 0 1 1-3-6.7"></path>
              <polyline points="21 3 21 9 15 9"></polyline>
            </svg>
            重试
          </button>
        </div>
      )}

      {loadState === "loaded" && overview && (
        <>
          <div className="kpi-grid">
            <div className="panel-card kpi-card">
              <div className="kpi-label">已登记设备</div>
              <div className="kpi-value mono">{overview.devices.total}</div>
              {overview.devices.total === 0 ? (
                <div className="kpi-sub muted">暂无已登记设备</div>
              ) : (
                <div className="kpi-sub">
                  <span className="tag tag-success">正常 {overview.devices.ok}</span>
                  <span className="tag tag-danger">异常 {overview.devices.abnormal}</span>
                </div>
              )}
            </div>

            <div className="panel-card kpi-card">
              <div className="kpi-label">用户账号</div>
              <div className="kpi-value mono">{overview.users.total}</div>
              <div className="kpi-sub">
                <span className="tag tag-success">正常 {overview.users.active}</span>
                <span className="tag tag-danger">已停用 {overview.users.disabled}</span>
                <span className="tag tag-warning">锁定中 {overview.users.locked}</span>
              </div>
            </div>

            <div className="panel-card kpi-card">
              <div className="kpi-label">文件对象</div>
              <div className="kpi-value mono">{overview.files.total}</div>
              {overview.files.total === 0 && <div className="kpi-sub muted">暂无文件对象</div>}
            </div>

            <div className="panel-card kpi-card">
              <div className="kpi-label">存储去重</div>
              <div className="kpi-value mono accent">
                {overview.storage.physicalBytes > 0 ? `${(overview.storage.logicalBytes / overview.storage.physicalBytes).toFixed(2)}×` : "-"}
              </div>
              <div className="kpi-sub muted kpi-storage-detail">
                {overview.storage.physicalBytes > 0 ? (
                  <>
                    <span>逻辑 {formatBytes(overview.storage.logicalBytes)}</span>
                    <span>物理 {formatBytes(overview.storage.physicalBytes)}</span>
                  </>
                ) : "暂无已写入内容"}
              </div>
            </div>

            <div className="panel-card kpi-card">
              <div className="kpi-label">回收站占用</div>
              <div className="kpi-value mono">{overview.trash.itemCount === 0 ? "0 B" : formatBytes(overview.trash.bytes)}</div>
              <div className="kpi-sub muted">{overview.trash.itemCount === 0 ? "回收站是空的" : `共 ${overview.trash.itemCount} 项`}</div>
            </div>
          </div>

          <div className="panel-card queue-card">
            <div className="queue-icon">
              <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
                <path d="M12 3v13"></path>
                <path d="M7 11l5 5 5-5"></path>
                <path d="M4 20h16"></path>
              </svg>
            </div>
            <div className="queue-body">
              <p className="queue-title">上传队列</p>
              <p className="queue-hint">已落地本地缓存目录、等待后台 worker 异步写入真实 zone 存储的任务</p>
            </div>
            <div className="queue-value">
              {overview.uploadQueue.taskCount === 0 ? (
                <span className="empty">当前没有待处理的上传任务</span>
              ) : (
                <>
                  <div>
                    <span className="n">{overview.uploadQueue.taskCount}</span> 个任务待处理
                  </div>
                  <div className="bytes">共 {formatBytes(overview.uploadQueue.pendingBytes)}</div>
                </>
              )}
            </div>
          </div>

          <div className="panel-card zone-usage-card">
            <div className="zone-usage-row">
              <div className="queue-icon">
                <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
                  <rect x="3.5" y="3.5" width="7" height="7" rx="1.4"></rect>
                  <rect x="13.5" y="3.5" width="7" height="7" rx="1.4"></rect>
                  <rect x="3.5" y="13.5" width="7" height="7" rx="1.4"></rect>
                  <rect x="13.5" y="13.5" width="7" height="7" rx="1.4"></rect>
                </svg>
              </div>
              <div className="queue-body">
                <p className="queue-title">Zone 用量 · 手动回收空间</p>
                <p className="queue-hint">
                  {zoneUsageState === "loading" && "正在扫描该设备的 zone 使用情况…"}
                  {zoneUsageState === "error" && "扫描失败，请检查网络后重试"}
                  {zoneUsageState === "empty" && "暂无可用于统计的设备"}
                  {zoneUsageState === "content" && "该设备的 zone 写入进度、可回收与无效数据情况一览（无效数据已包含可整 zone 回收的部分）"}
                </p>
              </div>
              <button
                type="button"
                className="btn btn-secondary"
                disabled={localGcRunning || otherGcRunning || gcStatusUnavailable}
                onClick={runGC}
              >
                {gcState === "running" ? (
                  <span className="spinner" aria-hidden="true" />
                ) : (
                  <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
                    <path d="M21 12a9 9 0 1 1-3-6.7"></path>
                    <polyline points="21 3 21 9 15 9"></polyline>
                  </svg>
                )}
                {gcState === "running" ? "回收中…" : otherGcRunning ? "已有 GC 在执行中" : "手动回收空间"}
              </button>
            </div>

            {zoneUsageState === "loading" && (
              <div className="zone-usage-skel-row">
                <div className="skel" style={{ width: 220, height: 86, borderRadius: 10 }} />
              </div>
            )}

            {zoneUsageState === "error" && (
              <button type="button" className="btn btn-secondary" onClick={loadZoneUsage}>
                <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
                  <path d="M21 12a9 9 0 1 1-3-6.7"></path>
                  <polyline points="21 3 21 9 15 9"></polyline>
                </svg>
                重试
              </button>
            )}

            {zoneUsageState === "content" && zoneUsage && zoneUsage.available && (
              <div className="zone-usage-stats-row">
                <div className="zone-usage-device-card">
                  <div className="zone-usage-device-name">{zoneUsage.devicePath}</div>
                  <div className="zone-usage-device-total">共 {zoneUsage.totalZones} 个 zone</div>
                  <div className="zone-usage-tags">
                    <span className="tag tag-neutral">空闲 {zoneUsage.idleZones}</span>
                    <span className="tag tag-warning">部分写入 {zoneUsage.partialZones}</span>
                    <span className="tag tag-success">已写满 {zoneUsage.fullZones}</span>
                  </div>
                  {zoneUsage.reclaimableZones > 0 ? (
                    <div className="zone-usage-reclaim">
                      可回收 <b>{zoneUsage.reclaimableZones}</b> 个（约 <b>{formatBytes(zoneUsage.reclaimableBytes)}</b>）
                    </div>
                  ) : (
                    <div className="zone-usage-reclaim is-muted">当前没有可回收的 zone</div>
                  )}
                  {zoneUsage.invalidZones > 0 ? (
                    <div className="zone-usage-invalid">
                      无效数据（待回收）<b>{zoneUsage.invalidZones}</b> 个 zone · 约 <b>{formatBytes(zoneUsage.invalidBytes)}</b>
                    </div>
                  ) : (
                    <div className="zone-usage-invalid is-muted">当前没有待回收的无效数据</div>
                  )}
                </div>
              </div>
            )}

            {gcProgress && (
              <div className="gc-progress">
                <p className="gc-progress-label">
                  {gcProgress.phase === "scanning" && "正在清理死内容…"}
                  {gcProgress.phase === "progress" && `正在回收 Zone（${gcProgress.done} / ${gcProgress.total}）`}
                  {gcProgress.phase === "stopped" && `在第 ${gcProgress.done + 1} 个 / 共 ${gcProgress.total} 个 Zone 处停止`}
                </p>
                <div
                  className={`progress-track${gcProgress.phase === "scanning" ? " is-indeterminate" : ""}${
                    gcProgress.phase === "stopped" ? " is-stopped" : ""
                  }`}
                >
                  <div
                    className="progress-fill"
                    style={{
                      width:
                        gcProgress.phase === "scanning"
                          ? "40%"
                          : gcProgress.total > 0
                            ? `${Math.round((gcProgress.done / gcProgress.total) * 100)}%`
                            : "0%",
                    }}
                  />
                </div>
              </div>
            )}

            {gcState === "success" && gcResult && (
              <div className="alert success">
                <span className="dot" />
                <div>
                  回收了 <b>{gcResult.zonesReclaimed}</b> 个 Zone，释放 <b>{formatBytes(gcResult.bytesReclaimed)}</b> 空间
                </div>
              </div>
            )}
            {gcState === "empty" && <p className="gc-result-empty">本次没有可回收空间——大部分 Zone 里仍有存活文件，不是错误</p>}
            {gcState === "error" && (
              <div className="alert danger">
                <span className="dot" />
                <div>回收失败，请检查网络后重试</div>
              </div>
            )}
            {gcState === "unknown" && (
              <div className="alert warning">
                <span className="dot" />
                <div>连接中断，无法确认执行结果，请刷新查看 Zone 用量确认实际情况</div>
              </div>
            )}

            <div className="deep-gc-divider" />

            <div className="deep-gc-section-head">
              <div className="deep-gc-section-icon">
                <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
                  <path d="M4 9V5a1 1 0 0 1 1-1h4"></path>
                  <path d="M20 9V5a1 1 0 0 1-1-1h-4"></path>
                  <path d="M4 15v4a1 1 0 0 0 1 1h4"></path>
                  <path d="M20 15v4a1 1 0 0 0-1 1h-4"></path>
                  <path d="M9 9 4 4"></path>
                  <path d="M15 9l5-5"></path>
                  <path d="M9 15l-5 5"></path>
                  <path d="M15 15l5 5"></path>
                </svg>
              </div>
              <div>
                <p className="deep-gc-section-title">深度回收（压缩）</p>
                <p className="queue-hint">把存活率低于阈值的已写满 zone 里的存活内容搬到别处腾空后回收，比上面的一键回收更彻底，仅超级管理员可执行</p>
              </div>
            </div>

            <div className="deep-gc-form-row">
              <label className="deep-gc-field">
                <span className="deep-gc-field-label">存活率阈值</span>
                <span className="deep-gc-input-wrap">
                  <input
                    type="number"
                    className="deep-gc-input"
                    min={1}
                    max={99}
                    value={deepGcThresholdInput}
                    onChange={(e) => handleDeepGcThresholdChange(e.target.value)}
                  />
                  <span className="deep-gc-input-suffix">%</span>
                </span>
              </label>
              <button type="button" className="btn btn-secondary" disabled={deepGcCandidateState === "loading"} onClick={loadDeepGcCandidates}>
                {deepGcCandidateState === "loading" ? (
                  <span className="spinner" aria-hidden="true" />
                ) : (
                  <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
                    <circle cx="11" cy="11" r="7"></circle>
                    <line x1="21" y1="21" x2="16.65" y2="16.65"></line>
                  </svg>
                )}
                {deepGcCandidateState === "loading" ? "查询中…" : "查询候选"}
              </button>
            </div>
            <p className="deep-gc-hint-inline">只扫描已写满的 zone，存活率＝现存存活字节 ÷ zone 容量；查询本身不修改任何数据</p>

            <div className="deep-gc-candidate-area">
              {deepGcCandidateState === "idle" && <p className="deep-gc-candidate-idle">填好阈值后点击“查询候选”，先看看有多少个 zone 符合条件</p>}

              {deepGcCandidateState === "loading" && (
                <div className="deep-gc-skel-row">
                  <div className="skel" style={{ width: 150, height: 34, borderRadius: 8 }} />
                  <div className="skel" style={{ width: 210, height: 34, borderRadius: 8 }} />
                </div>
              )}

              {deepGcCandidateState === "error" && (
                <button type="button" className="btn btn-secondary" onClick={loadDeepGcCandidates}>
                  <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
                    <path d="M21 12a9 9 0 1 1-3-6.7"></path>
                    <polyline points="21 3 21 9 15 9"></polyline>
                  </svg>
                  重试
                </button>
              )}

              {deepGcCandidateState === "empty" && (
                <p className="deep-gc-candidate-empty">
                  阈值 <b>{deepGcThresholdInput}</b>% 下没有符合条件的 zone——不是错误，调高阈值再试
                </p>
              )}

              {deepGcCandidateState === "content" && deepGcCandidates && deepGcCandidates.available && (
                <div className="deep-gc-candidate-content">
                  <div className="deep-gc-candidate-summary">
                    <div className="deep-gc-candidate-count">
                      <span className="mono">{deepGcCandidates.candidateZones}</span> 个候选 zone
                    </div>
                    <div className="deep-gc-candidate-est">
                      存活率低于 {deepGcThresholdInput}%，全部处理预计释放约 <b>{formatBytes(deepGcCandidates.estimatedBytes)}</b>
                    </div>
                  </div>
                  <div className="deep-gc-exec-row">
                    <label className="deep-gc-field">
                      <span className="deep-gc-field-label">本次执行数量</span>
                      <span className="deep-gc-input-wrap">
                        <input
                          type="number"
                          className="deep-gc-input"
                          min={1}
                          max={deepGcCandidates.candidateZones}
                          value={deepGcExecCountInput}
                          onChange={(e) => setDeepGcExecCountInput(e.target.value)}
                        />
                      </span>
                    </label>
                    <button
                      type="button"
                      className="btn btn-secondary"
                      disabled={localGcRunning || otherGcRunning || gcStatusUnavailable}
                      onClick={runDeepGcAction}
                    >
                      {deepGcRunState === "running" ? (
                        <span className="spinner" aria-hidden="true" />
                      ) : (
                        <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
                          <path d="M4 9V5a1 1 0 0 1 1-1h4"></path>
                          <path d="M20 9V5a1 1 0 0 1-1-1h-4"></path>
                          <path d="M4 15v4a1 1 0 0 0 1 1h4"></path>
                          <path d="M20 15v4a1 1 0 0 0-1 1h-4"></path>
                          <path d="M9 9 4 4"></path>
                          <path d="M15 9l5-5"></path>
                          <path d="M9 15l-5 5"></path>
                          <path d="M15 15l5 5"></path>
                        </svg>
                      )}
                      {deepGcRunState === "running" ? "回收中…" : otherGcRunning ? "已有 GC 在执行中" : "执行深度回收"}
                    </button>
                  </div>
                  {deepGcProgress && (
                    <div className="gc-progress">
                      <p className="gc-progress-label">
                        {deepGcProgress.stopped
                          ? `在第 ${deepGcProgress.done + 1} 个 / 共 ${deepGcProgress.total} 个候选处停止`
                          : `正在搬移候选 Zone（${deepGcProgress.done} / ${deepGcProgress.total}）· 请勿关闭页面…`}
                      </p>
                      <div className={`progress-track${deepGcProgress.stopped ? " is-stopped" : ""}`}>
                        <div
                          className="progress-fill"
                          style={{ width: deepGcProgress.total > 0 ? `${Math.round((deepGcProgress.done / deepGcProgress.total) * 100)}%` : "0%" }}
                        />
                      </div>
                    </div>
                  )}
                </div>
              )}
            </div>

            {deepGcRunState === "success" && deepGcResult && (
              <div className="alert success">
                <span className="dot" />
                <div>
                  处理了 <b>{deepGcResult.reclaimed}</b> 个候选，全部成功回收，释放约 <b>{formatBytes(deepGcResult.bytesReclaimed)}</b> 空间
                </div>
              </div>
            )}
            {deepGcRunState === "partial" && deepGcResult && (
              <div className="alert warning">
                <span className="dot" />
                <div>
                  处理到第 <b>{deepGcResult.failedAtIndex}</b> 个候选时失败，前面 <b>{deepGcResult.reclaimed}</b> 个已成功回收，释放约{" "}
                  <b>{formatBytes(deepGcResult.bytesReclaimed)}</b> 空间——已完成的部分不会回滚，可以调小数量后重试剩余部分
                </div>
              </div>
            )}
            {deepGcRunState === "error" && (
              <div className="alert danger">
                <span className="dot" />
                <div>深度回收失败，请检查网络后重试</div>
              </div>
            )}
            {deepGcRunState === "unknown" && (
              <div className="alert warning">
                <span className="dot" />
                <div>连接中断，无法确认执行结果，请刷新查看 Zone 用量确认实际情况</div>
              </div>
            )}
          </div>
        </>
      )}
    </div>
  );
}
