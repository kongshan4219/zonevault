import { useEffect, useState } from "react";
import { getOverview, runShallowGC, type OverviewResponse, type ShallowGCResult } from "./api";

// 后台看板(docs/slices/11-admin-dashboard.md §3/§4),对应
// designs/zonevault/pages/admin-dashboard.html 确认过的原型:KPI 网格
// （设备/用户/文件/存储去重）+ 独立一行的上传队列卡片,数据来自
// GET /api/v1/admin/overview 一次性聚合返回,零查询参数。

type LoadState = "loading" | "loaded" | "error";

// GcState 是切片 13 浅 GC 卡片的五态状态机(docs/slices/13-shallow-gc.md
// §3.1),独立于上面看板整体的 LoadState——结果只存在于当前页面会话内存
// 中,不跨刷新持久化。
type GcState = "idle" | "running" | "success" | "empty" | "error";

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

  function runGC() {
    setGcState("running");
    runShallowGC()
      .then((result) => {
        setGcResult(result);
        setGcState(result.zonesReclaimed > 0 ? "success" : "empty");
      })
      .catch(() => {
        setGcState("error");
      });
  }

  function load(isRefresh: boolean) {
    if (isRefresh) {
      setRefreshing(true);
      setRefreshError(false);
    } else {
      setLoadState("loading");
    }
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
    load(false);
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
              {overview.files.total === 0 ? (
                <div className="kpi-sub muted">暂无文件对象</div>
              ) : (
                <div className="kpi-sub">
                  <span className="tag tag-success">已写入 {overview.files.committed}</span>
                  <span className="tag tag-warning">待写入 {overview.files.pending}</span>
                </div>
              )}
            </div>

            <div className="panel-card kpi-card">
              <div className="kpi-label">存储去重</div>
              <div className="kpi-value mono accent">
                {overview.storage.physicalBytes > 0 ? `${(overview.storage.logicalBytes / overview.storage.physicalBytes).toFixed(2)}×` : "-"}
              </div>
              <div className="kpi-sub muted">
                {overview.storage.physicalBytes > 0
                  ? `逻辑 ${formatBytes(overview.storage.logicalBytes)} · 物理 ${formatBytes(overview.storage.physicalBytes)}`
                  : "暂无已写入内容"}
              </div>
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

          <div className="panel-card gc-card">
            <div className="gc-card-row">
              <div className="queue-icon">
                <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
                  <rect x="4" y="4" width="16" height="16" rx="2.5"></rect>
                  <path d="M8.5 12.5l2.5 2.5 5-5"></path>
                </svg>
              </div>
              <div className="queue-body">
                <p className="queue-title">浅 GC · 手动回收空间</p>
                <p className="queue-hint">一个 Zone 里的内容全部失去存活引用后才会被回收；仍有存活文件的 Zone 不会被处理，不保证收回全部可释放空间</p>
              </div>
              <button type="button" className="btn btn-secondary" disabled={gcState === "running"} onClick={runGC}>
                {gcState === "running" ? (
                  <span className="spinner" aria-hidden="true" />
                ) : (
                  <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
                    <path d="M21 12a9 9 0 1 1-3-6.7"></path>
                    <polyline points="21 3 21 9 15 9"></polyline>
                  </svg>
                )}
                {gcState === "running" ? "回收中…" : "手动回收空间"}
              </button>
            </div>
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
          </div>
        </>
      )}
    </div>
  );
}
