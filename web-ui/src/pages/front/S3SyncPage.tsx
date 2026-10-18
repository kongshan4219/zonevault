import { useEffect, useRef, useState } from "react";
import { useOutletContext } from "react-router-dom";
import { ApiError } from "../../api/client";
import { logout } from "../../api/auth";
import { listS3Buckets, type S3Bucket } from "../../api/s3";
import {
  createS3SyncTarget,
  deleteS3SyncTarget,
  listS3SyncTargets,
  previewS3Sync,
  runS3Sync,
  testS3SyncConnectionExisting,
  testS3SyncConnectionNew,
  updateS3SyncTarget,
  type S3SyncPreviewResult,
  type S3SyncRunResult,
  type S3SyncTarget,
} from "../../api/s3sync";
import type { AuthOutletContext } from "../../App";
import FrontSidebar from "./FrontSidebar";

// 真实实现，对应 docs/slices/36-s3-bucket-sync.md 确认的设计和
// designs/zonevault/pages/front/s3-sync.html 原型（含用户已确认补上的
// region 字段和只读预览接口，见设计文档 §6）。
//
// 非首次同步点"立即同步"时先调 GET .../preview 拿到真实的比对计数，填进
// "同步预览"弹窗（上传/下载/删除本地/删除远端/冲突数 + 冲突列表），和
// 原型视觉一致；首次同步的确认弹窗保持纯文字说明不变（§1.4.2 的零删除
// 并集语义不需要预测数字）。

type LoadState = "loading" | "loaded" | "error";
type TestConnectionState = { status: "idle" | "testing" | "ok" | "fail"; message?: string };

function errorMessage(err: unknown): string {
  return err instanceof ApiError && err.message ? err.message : "操作失败，请稍后重试";
}

function pad2(n: number): string {
  return String(n).padStart(2, "0");
}

function formatDateTime(iso: string): string {
  const d = new Date(iso);
  return `${d.getFullYear()}-${pad2(d.getMonth() + 1)}-${pad2(d.getDate())} ${pad2(d.getHours())}:${pad2(d.getMinutes())}`;
}

function SyncIcon() {
  return (
    <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
      <path d="M21 12a9 9 0 1 1-3-6.7"></path>
      <polyline points="21 3 21 9 15 9"></polyline>
    </svg>
  );
}

function BucketIcon() {
  return (
    <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
      <path d="M5 8h14l-1.4 11.2a2 2 0 0 1-2 1.8H8.4a2 2 0 0 1-2-1.8L5 8z"></path>
      <path d="M8 8a4 4 0 0 1 8 0"></path>
    </svg>
  );
}

function statusTag(t: S3SyncTarget, syncing: boolean) {
  if (syncing) return <span className="tag tag-warning"><span className="spinner" aria-hidden="true" style={{ width: 9, height: 9, borderWidth: 1.5 }} />同步中…</span>;
  if (t.lastSyncAt === null) return <span className="tag tag-neutral">从未同步</span>;
  if (t.lastSyncFailed) return <span className="tag tag-danger">上次失败</span>;
  return <span className="tag tag-success">已同步</span>;
}

function targetLabel(t: S3SyncTarget): string {
  return `${t.bucketName} ↔ ${t.remoteBucket}`;
}

// scheduleCell 是列表页"定时同步"列的展示逻辑(docs/slices/
// 37-s3-scheduled-sync.md §3.2):不持久存"下次执行时间",前端按
// lastSyncAt+interval 自己算,允许有最多 1 分钟量级的误差(由后台扫描
// 周期决定)。
function scheduleCell(t: S3SyncTarget) {
  if (!t.scheduleEnabled) return <span className="muted-cell">未开启</span>;
  const interval = scheduleIntervalLabel(t.scheduleIntervalMinutes);
  if (t.lastSyncAt === null) {
    return (
      <>
        <div>{interval}</div>
        <div className="hint">开启后将尽快执行首次同步</div>
      </>
    );
  }
  const nextMs = new Date(t.lastSyncAt).getTime() + t.scheduleIntervalMinutes * 60_000;
  // 预计时间可能已经过去(比如后台已经按周期自动同步过,但这个列表还没
  // 刷新拿到最新的 lastSyncAt)——这种情况不能照样显示一个过去的时间点,
  // 那会被误读成"该同步的时候没有同步"，实际只是这页数据还没刷新。
  if (nextMs <= Date.now()) {
    return (
      <>
        <div>{interval}</div>
        <div className="hint">已到期，等待下次自动检查</div>
      </>
    );
  }
  return (
    <>
      <div>{interval}</div>
      <div className="hint mono">下次约 {formatDateTime(new Date(nextMs).toISOString())}</div>
    </>
  );
}

interface FormState {
  bucketId: string;
  endpoint: string;
  remoteBucket: string;
  region: string;
  scheduleEnabled: boolean;
  scheduleIntervalMinutes: number;
  accessKeyId: string;
  secretAccessKey: string;
}

const emptyForm: FormState = {
  bucketId: "", endpoint: "", remoteBucket: "", region: "",
  scheduleEnabled: false, scheduleIntervalMinutes: 120,
  accessKeyId: "", secretAccessKey: "",
};

// scheduleIntervalOptions 是原型确认的 8 档预设(designs/zonevault/pages/
// front/s3-sync.html),接口/数据库只做范围校验(30~10080),不强制离散
// 枚举,这里只是前端展示用的固定选项。
const scheduleIntervalOptions: { minutes: number; label: string }[] = [
  { minutes: 30, label: "每 30 分钟" },
  { minutes: 60, label: "每 1 小时" },
  { minutes: 120, label: "每 2 小时" },
  { minutes: 360, label: "每 6 小时" },
  { minutes: 720, label: "每 12 小时" },
  { minutes: 1440, label: "每 1 天" },
  { minutes: 4320, label: "每 3 天" },
  { minutes: 10080, label: "每 7 天" },
];

function scheduleIntervalLabel(minutes: number): string {
  return scheduleIntervalOptions.find((o) => o.minutes === minutes)?.label ?? `每 ${minutes} 分钟`;
}

export default function S3SyncPage() {
  const { onLoggedOut } = useOutletContext<AuthOutletContext>();
  const [loggingOut, setLoggingOut] = useState(false);
  const [logoutError, setLogoutError] = useState<string | null>(null);

  const [items, setItems] = useState<S3SyncTarget[]>([]);
  const [loadState, setLoadState] = useState<LoadState>("loading");
  const [pageAlert, setPageAlert] = useState<{ kind: "success" | "danger"; text: string } | null>(null);

  // ---- 新建/编辑弹窗 ----
  const [formOpen, setFormOpen] = useState(false);
  const [editing, setEditing] = useState<S3SyncTarget | null>(null);
  const [form, setForm] = useState<FormState>(emptyForm);
  const [buckets, setBuckets] = useState<S3Bucket[]>([]);
  const [bucketsLoadState, setBucketsLoadState] = useState<LoadState>("loading");
  const [submitting, setSubmitting] = useState(false);
  const [formError, setFormError] = useState<string | null>(null);
  const [bucketError, setBucketError] = useState<string | null>(null);
  const [endpointError, setEndpointError] = useState<string | null>(null);
  const [remoteBucketError, setRemoteBucketError] = useState<string | null>(null);
  const [accessKeyError, setAccessKeyError] = useState<string | null>(null);
  const [secretKeyError, setSecretKeyError] = useState<string | null>(null);
  const [testState, setTestState] = useState<TestConnectionState>({ status: "idle" });

  // ---- 删除 ----
  const [deleteTarget, setDeleteTarget] = useState<S3SyncTarget | null>(null);
  const [deleteSubmitting, setDeleteSubmitting] = useState(false);

  // ---- 同步：预览加载中 / 确认（含预览数据）/ 进行中 / 结果 / 未能开始 ----
  const [previewLoadingId, setPreviewLoadingId] = useState<string | null>(null);
  const [confirmSyncTarget, setConfirmSyncTarget] = useState<S3SyncTarget | null>(null);
  const [previewData, setPreviewData] = useState<S3SyncPreviewResult | null>(null);
  const [syncingId, setSyncingId] = useState<string | null>(null);
  const [resultTarget, setResultTarget] = useState<S3SyncTarget | null>(null);
  const [resultData, setResultData] = useState<S3SyncRunResult | null>(null);
  const [errorTarget, setErrorTarget] = useState<S3SyncTarget | null>(null);
  const [errorMsg, setErrorMsg] = useState<string>("");
  const [uncertainTargetIds, setUncertainTargetIds] = useState<Set<string>>(() => new Set());
  const [errorUncertain, setErrorUncertain] = useState(false);

  const dialogRef = useRef<HTMLDivElement>(null);
  const triggerRef = useRef<HTMLElement | null>(null);

  function load() {
    setLoadState("loading");
    listS3SyncTargets()
      .then((res) => {
        setItems(res);
        setLoadState("loaded");
      })
      .catch(() => setLoadState("error"));
  }

  useEffect(() => {
    load();
  }, []);

  // 切片 40：定时同步在后台独立运行，这个页面本身不会知道；静默轮询刷新
  // 已完成状态（不包含"正在同步中"这种实时态，见切片文档 §1.3 决策 1）。
  // 只在首次加载成功后才开始轮询,失败时保留已展示的列表和 loadState 不变
  // (不能因为一次轮询失败就把整个面板打成错误态)。
  useEffect(() => {
    if (loadState !== "loaded") return;
    let timerId: number | undefined;

    function refresh() {
      listS3SyncTargets()
        .then((res) => setItems(res))
        .catch((err) => {
          if (err instanceof ApiError && err.code === "NOT_AUTHENTICATED") onLoggedOut();
        });
    }

    function startPolling() {
      stopPolling();
      timerId = window.setInterval(refresh, 30_000);
    }

    function stopPolling() {
      if (timerId !== undefined) {
        window.clearInterval(timerId);
        timerId = undefined;
      }
    }

    function handleVisibilityChange() {
      if (document.visibilityState === "visible") {
        refresh();
        startPolling();
      } else {
        stopPolling();
      }
    }

    if (document.visibilityState === "visible") startPolling();
    document.addEventListener("visibilitychange", handleVisibilityChange);
    return () => {
      stopPolling();
      document.removeEventListener("visibilitychange", handleVisibilityChange);
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [loadState]);

  async function handleLogout() {
    setLoggingOut(true);
    setLogoutError(null);
    try {
      await logout();
      onLoggedOut();
    } catch (err) {
      setLogoutError(errorMessage(err));
    } finally {
      setLoggingOut(false);
    }
  }

  function clearFormErrors() {
    setFormError(null);
    setBucketError(null);
    setEndpointError(null);
    setRemoteBucketError(null);
    setAccessKeyError(null);
    setSecretKeyError(null);
    setTestState({ status: "idle" });
  }

  function openCreateDialog() {
    setEditing(null);
    setForm(emptyForm);
    clearFormErrors();
    setFormOpen(true);
    setBucketsLoadState("loading");
    listS3Buckets()
      .then((res) => {
        setBuckets(res);
        setBucketsLoadState("loaded");
      })
      .catch(() => setBucketsLoadState("error"));
  }

  function openEditDialog(t: S3SyncTarget) {
    setEditing(t);
    setForm({
      bucketId: t.bucketId, endpoint: t.endpoint, remoteBucket: t.remoteBucket, region: t.region,
      scheduleEnabled: t.scheduleEnabled, scheduleIntervalMinutes: t.scheduleIntervalMinutes,
      accessKeyId: t.accessKeyId, secretAccessKey: "",
    });
    clearFormErrors();
    setFormOpen(true);
    setBucketsLoadState("loaded");
    setBuckets([{ id: t.bucketId, name: t.bucketName, rootFileId: "", rootPath: "", createdAt: "", publicRead: false }]);
  }

  // 已经配置过同步的桶不可再选（编辑时例外：允许显示当前正在编辑的这个）。
  const availableBuckets = buckets.filter(
    (b) => b.id === form.bucketId || !items.some((t) => t.bucketId === b.id && (!editing || t.id !== editing.id)),
  );

  async function handleTestConnection() {
    const endpoint = form.endpoint.trim();
    const remoteBucket = form.remoteBucket.trim();
    const region = form.region.trim();
    const accessKeyId = form.accessKeyId.trim();
    const secretAccessKey = form.secretAccessKey.trim();
    if (!endpoint || !remoteBucket || !accessKeyId || (!secretAccessKey && !editing)) {
      setTestState({ status: "fail", message: "请先填写完整的端点、桶名称和密钥再测试连接" });
      return;
    }
    setTestState({ status: "testing" });
    try {
      if (editing) {
        await testS3SyncConnectionExisting(editing.id, { endpoint, remoteBucket, region, accessKeyId, secretAccessKey });
      } else {
        await testS3SyncConnectionNew({ endpoint, remoteBucket, region, accessKeyId, secretAccessKey });
      }
      setTestState({ status: "ok", message: "连接成功，已确认可以访问该桶" });
    } catch (err) {
      if (err instanceof ApiError && err.code === "NOT_AUTHENTICATED") { onLoggedOut(); return; }
      setTestState({ status: "fail", message: errorMessage(err) });
    }
  }

  async function handleConfirmSave() {
    clearFormErrors();
    const bucketId = form.bucketId;
    const endpoint = form.endpoint.trim();
    const remoteBucket = form.remoteBucket.trim();
    const region = form.region.trim();
    const accessKeyId = form.accessKeyId.trim();
    const secretAccessKey = form.secretAccessKey.trim();
    let hasError = false;
    if (!editing && !bucketId) { setBucketError("请选择要同步的本地存储桶"); hasError = true; }
    if (!endpoint || !/^https?:\/\/.+/.test(endpoint)) { setEndpointError("请填写合法的 http/https 地址"); hasError = true; }
    if (!remoteBucket) { setRemoteBucketError("请填写外部桶名称"); hasError = true; }
    if (!accessKeyId) { setAccessKeyError("请填写 Access Key ID"); hasError = true; }
    if (!secretAccessKey && !editing) { setSecretKeyError("请填写 Secret Access Key"); hasError = true; }
    if (hasError) return;

    setSubmitting(true);
    try {
      const scheduleEnabled = form.scheduleEnabled;
      const scheduleIntervalMinutes = form.scheduleIntervalMinutes;
      if (editing) {
        await updateS3SyncTarget(editing.id, { endpoint, remoteBucket, region, scheduleEnabled, scheduleIntervalMinutes, accessKeyId, secretAccessKey });
        setFormOpen(false);
        setPageAlert({ kind: "success", text: `已保存同步目标 "${editing.bucketName} ↔ ${remoteBucket}"。` });
      } else {
        const created = await createS3SyncTarget({ bucketId, endpoint, remoteBucket, region, scheduleEnabled, scheduleIntervalMinutes, accessKeyId, secretAccessKey });
        setFormOpen(false);
        setPageAlert({ kind: "success", text: `已创建同步目标 "${created.bucketName} ↔ ${remoteBucket}"，可以点击"立即同步"开始第一次同步。` });
      }
      load();
    } catch (err) {
      if (err instanceof ApiError) {
        if (err.code === "NOT_AUTHENTICATED") { onLoggedOut(); return; }
        switch (err.code) {
          case "BUCKET_NOT_FOUND":
          case "BUCKET_ALREADY_HAS_TARGET":
            setBucketError(err.message || "该存储桶不可用");
            break;
          case "TARGET_NOT_FOUND":
            setFormOpen(false);
            setPageAlert({ kind: "danger", text: "该同步目标已不存在，请刷新列表。" });
            load();
            break;
          default:
            setFormError(errorMessage(err));
        }
      } else {
        setFormError(errorMessage(err));
      }
    } finally {
      setSubmitting(false);
    }
  }

  async function handleConfirmDelete() {
    if (!deleteTarget) return;
    setDeleteSubmitting(true);
    try {
      await deleteS3SyncTarget(deleteTarget.id);
      setDeleteTarget(null);
      setPageAlert({ kind: "success", text: `已删除同步目标 "${targetLabel(deleteTarget)}"，两侧已同步的文件不受影响。` });
      load();
    } catch (err) {
      if (err instanceof ApiError && err.code === "NOT_AUTHENTICATED") { onLoggedOut(); return; }
      setDeleteTarget(null);
      setPageAlert({ kind: "danger", text: errorMessage(err) });
    } finally {
      setDeleteSubmitting(false);
    }
  }

  // 首次同步不需要预览(§1.4.2 的零删除并集语义不需要预测数字),直接打开
  // 纯文字说明的确认弹窗;非首次同步先调只读预览接口拿真实计数,再打开
  // "同步预览"弹窗(用户已确认补上,见设计文档 §6)。
  async function handleSyncClick(t: S3SyncTarget, trigger: HTMLElement) {
    triggerRef.current = trigger;
    if (t.lastSyncAt === null && !uncertainTargetIds.has(t.id)) {
      setPreviewData(null);
      setConfirmSyncTarget(t);
      return;
    }
    setPreviewLoadingId(t.id);
    try {
      const preview = await previewS3Sync(t.id);
      setPreviewLoadingId(null);
      setPreviewData(preview);
      setConfirmSyncTarget(t);
    } catch (err) {
      setPreviewLoadingId(null);
      if (err instanceof ApiError && err.code === "NOT_AUTHENTICATED") { onLoggedOut(); return; }
      setErrorTarget(t);
      setErrorUncertain(uncertainTargetIds.has(t.id));
      setErrorMsg(errorMessage(err));
    }
  }

  async function handleConfirmRunSync() {
    const t = confirmSyncTarget;
    if (!t) return;
    setConfirmSyncTarget(null);
    setPreviewData(null);
    setSyncingId(t.id);
    try {
      const result = await runS3Sync(t.id);
      setSyncingId(null);
      setItems((cur) => cur.map((x) => (x.id === t.id ? { ...x, lastSyncAt: new Date().toISOString(), lastSyncFailed: result.failed.length > 0 } : x)));
      setUncertainTargetIds((cur) => { const next = new Set(cur); next.delete(t.id); return next; });
      setResultTarget(t);
      setResultData(result);
    } catch (err) {
      setSyncingId(null);
      if (err instanceof ApiError && err.code === "NOT_AUTHENTICATED") { onLoggedOut(); return; }
      // 只有明确的执行前拒绝才能确定本次未开始；网络/内部错误可能发生在部分操作之后。
      const rejectedBeforeRun = err instanceof ApiError && [
        "INVALID_REQUEST", "BUCKET_NOT_FOUND", "TARGET_NOT_FOUND", "SYNC_ALREADY_RUNNING",
        "UPSTREAM_UNREACHABLE", "UPSTREAM_AUTH_FAILED", "UPSTREAM_BUCKET_NOT_FOUND",
      ].includes(err.code);
      const uncertain = !rejectedBeforeRun || uncertainTargetIds.has(t.id);
      if (uncertain) setUncertainTargetIds((cur) => new Set(cur).add(t.id));
      setErrorUncertain(uncertain);
      setErrorTarget(t);
      setErrorMsg(errorMessage(err));
    }
  }

  function handleRetryAfterError() {
    const t = errorTarget;
    setErrorTarget(null);
    if (t) void handleSyncClick(t, triggerRef.current ?? document.body);
  }

  // 各弹窗共享的键盘约束：Escape 关闭（提交中除外），焦点圈定在弹窗内。
  useEffect(() => {
    const anyOpen = formOpen || !!deleteTarget || !!confirmSyncTarget || !!syncingId || !!resultTarget || !!errorTarget;
    if (!anyOpen) return;
    const busy = submitting || deleteSubmitting || !!syncingId;
    const dialog = dialogRef.current;
    dialog?.querySelector<HTMLButtonElement>(".dialog-foot button")?.focus();
    function onKey(event: KeyboardEvent) {
      if (event.key === "Escape" && !busy) {
        setFormOpen(false);
        setDeleteTarget(null);
        setConfirmSyncTarget(null);
        setPreviewData(null);
        setResultTarget(null);
        setErrorTarget(null);
      }
    }
    document.addEventListener("keydown", onKey);
    return () => {
      document.removeEventListener("keydown", onKey);
      if (triggerRef.current?.isConnected) triggerRef.current.focus();
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [formOpen, deleteTarget, confirmSyncTarget, syncingId, resultTarget, errorTarget]);

  function renderStatRow(label: string, value: number, opts?: { danger?: boolean; muted?: boolean }) {
    return (
      <div className={"sync-stat-row" + (opts?.danger ? " is-danger" : "") + (opts?.muted ? " is-muted" : "")}>
        <span className="label">{label}</span>
        <span className="value"><span className="mono">{value}</span> 个</span>
      </div>
    );
  }

  return (
    <div className="shell">
      <FrontSidebar
        loggingOut={loggingOut}
        onLogout={handleLogout}
        uploadArea={
          <button className="upload-cta" type="button" disabled title="此页面不能上传，请先返回“全部文件”">
            <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
              <path d="M12 16V4"></path>
              <polyline points="6 10 12 4 18 10"></polyline>
              <path d="M4 20h16"></path>
            </svg>
            上传
          </button>
        }
      />

      <div className="main">
        <header className="top-row">
          <div className="breadcrumb">
            <SyncIcon />
            <span>S3 同步</span>
            <span className="tag tag-neutral">共 {items.length} 个</span>
          </div>
          <div className="top-row-spacer"></div>
          <button type="button" className="btn btn-primary" onClick={openCreateDialog}>
            <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
              <line x1="12" y1="5" x2="12" y2="19"></line>
              <line x1="5" y1="12" x2="19" y2="12"></line>
            </svg>
            新建同步目标
          </button>
        </header>

        {(pageAlert || logoutError) && (
          <div id="alertSlot">
            <div className={"alert " + (logoutError ? "danger" : pageAlert!.kind)}>
              <span className="dot" />
              <div>{logoutError ?? pageAlert!.text}</div>
            </div>
          </div>
        )}

        <div className="content">
          <p className="sync-intro">
            把已绑定的存储桶和外部 S3 兼容存储（AWS S3、MinIO 等）双向同步：新增或修改的文件互相同步，任一侧删除的文件下次同步也会在另一侧删除。
            首次同步只互相补齐缺少的文件，不会删除任何一边的内容；两侧都被改过、内容不一致的同一个文件会保留两份，另存冲突副本。
          </p>

          {loadState === "loading" && (
            <div className="table-loading" style={{ flex: "1 1 auto" }}>
              <span className="spinner" aria-hidden="true" />
              <p>正在加载同步目标…</p>
            </div>
          )}

          {loadState === "error" && (
            <div className="table-error" style={{ flex: "1 1 auto" }}>
              <div className="alert danger">
                <span className="dot" />
                <div>加载同步目标失败，请检查网络后重试。</div>
              </div>
              <button type="button" className="btn btn-secondary" onClick={load}>
                <SyncIcon />
                重试
              </button>
            </div>
          )}

          {loadState === "loaded" && items.length === 0 && (
            <div className="drop-zone">
              <div className="drop-icon-badge">
                <SyncIcon />
              </div>
              <h3>还没有配置同步目标</h3>
              <p>选择一个已绑定的存储桶，填写外部 S3 端点信息，就能开始双向同步。点击右上角“新建同步目标”开始。</p>
            </div>
          )}

          {loadState === "loaded" && items.length > 0 && (
            <div className="panel-card table-card">
              <div className="data-table-wrap">
                <table className="data-table">
                  <thead>
                    <tr>
                      <th>本地桶</th>
                      <th>外部目标</th>
                      <th>上次同步</th>
                      <th>状态</th>
                      <th>定时同步</th>
                      <th className="align-right">操作</th>
                    </tr>
                  </thead>
                  <tbody>
                    {items.map((t) => {
                      const busy = syncingId === t.id;
                      const loadingPreview = previewLoadingId === t.id;
                      return (
                        <tr key={t.id}>
                          <td>
                            <span className="bucket-name">
                              <BucketIcon />
                              {t.bucketName}
                            </span>
                          </td>
                          <td>
                            <span className="external-target">
                              <span className="mono">{t.remoteBucket}</span>
                              <span className="host">{t.endpoint.replace(/^https?:\/\//, "")}</span>
                            </span>
                          </td>
                          {t.lastSyncAt === null ? <td className="muted-cell">从未同步</td> : <td className="mono">{formatDateTime(t.lastSyncAt)}</td>}
                          <td>{statusTag(t, busy)}</td>
                          <td>{scheduleCell(t)}</td>
                          <td className="align-right">
                            <button type="button" className="op-btn accent" disabled={busy || loadingPreview} onClick={(e) => void handleSyncClick(t, e.currentTarget)}>
                              {loadingPreview ? "正在生成预览…" : "立即同步"}
                            </button>
                            <button type="button" className="op-btn" disabled={busy || loadingPreview} onClick={() => openEditDialog(t)}>编辑</button>
                            <button type="button" className="op-btn danger" disabled={busy || loadingPreview} onClick={() => setDeleteTarget(t)}>删除</button>
                          </td>
                        </tr>
                      );
                    })}
                  </tbody>
                </table>
              </div>
            </div>
          )}
        </div>
      </div>

      {/* 新建 / 编辑同步目标 */}
      {formOpen && (
        <div className="dialog-mask is-open" onClick={(e) => { if (e.target === e.currentTarget && !submitting) setFormOpen(false); }}>
          <div className="dialog-panel" ref={dialogRef} role="dialog" aria-modal="true">
            <div className="dialog-head">
              <h2 className="dialog-title">{editing ? "编辑同步目标" : "新建同步目标"}</h2>
              <button type="button" className="dialog-close" aria-label="关闭" disabled={submitting} onClick={() => setFormOpen(false)}>×</button>
            </div>
            <div className="dialog-body">
              {formError && <div className="alert danger" role="alert"><span className="dot" /><div>{formError}</div></div>}
              <div className="form-field">
                <label htmlFor="syncBucketSelect">本地桶</label>
                {bucketsLoadState === "loading" && <div className="hint">正在加载存储桶…</div>}
                {bucketsLoadState === "error" && <div className="hint">加载存储桶失败，请重新打开本弹窗重试。</div>}
                {bucketsLoadState === "loaded" && availableBuckets.length === 0 && !editing && (
                  <div className="hint">所有已绑定的存储桶都已配置同步，或者还没有绑定任何存储桶。请先到左侧“存储桶”创建一个未配置同步的桶。</div>
                )}
                {bucketsLoadState === "loaded" && (availableBuckets.length > 0 || editing) && (
                  <select
                    id="syncBucketSelect"
                    className={bucketError ? "is-invalid" : undefined}
                    value={form.bucketId}
                    disabled={!!editing}
                    onChange={(e) => setForm((f) => ({ ...f, bucketId: e.target.value }))}
                  >
                    <option value="" disabled>请选择存储桶</option>
                    {availableBuckets.map((b) => (
                      <option key={b.id} value={b.id}>{b.name}</option>
                    ))}
                  </select>
                )}
                {!editing && bucketsLoadState === "loaded" && availableBuckets.length > 0 && (
                  <div className="hint">同步范围就是这个桶绑定的目录，一个桶只能配置一个同步目标</div>
                )}
                {editing && <div className="hint">已配置同步的桶不能更改，如需换一个桶请删除后重新创建</div>}
                {bucketError && <div className="field-error">{bucketError}</div>}
              </div>
              <div className="form-field">
                <label htmlFor="syncEndpoint">外部 S3 端点</label>
                <input
                  id="syncEndpoint"
                  type="text"
                  placeholder="例如 https://s3.us-west-2.amazonaws.com"
                  className={endpointError ? "is-invalid" : undefined}
                  value={form.endpoint}
                  onChange={(e) => setForm((f) => ({ ...f, endpoint: e.target.value }))}
                />
                {endpointError && <div className="field-error">{endpointError}</div>}
              </div>
              <div className="form-field">
                <label htmlFor="syncRemoteBucket">外部桶名称</label>
                <input
                  id="syncRemoteBucket"
                  type="text"
                  placeholder="例如 my-offsite-backup"
                  className={remoteBucketError ? "is-invalid" : undefined}
                  value={form.remoteBucket}
                  onChange={(e) => setForm((f) => ({ ...f, remoteBucket: e.target.value }))}
                />
                {remoteBucketError && <div className="field-error">{remoteBucketError}</div>}
              </div>
              <div className="form-field">
                <label htmlFor="syncRegion">区域（region）</label>
                <input
                  id="syncRegion"
                  type="text"
                  placeholder="留空默认 us-east-1"
                  value={form.region}
                  onChange={(e) => setForm((f) => ({ ...f, region: e.target.value }))}
                />
                <div className="hint">自建 S3 兼容服务（MinIO、Ceph RGW 等）通常可以留空；真实 AWS S3 非 us-east-1 区域的桶需要填写实际区域</div>
              </div>
              <div className="form-field">
                <label htmlFor="syncAccessKey">Access Key ID</label>
                <input
                  id="syncAccessKey"
                  type="text"
                  autoComplete="off"
                  className={accessKeyError ? "is-invalid" : undefined}
                  value={form.accessKeyId}
                  onChange={(e) => setForm((f) => ({ ...f, accessKeyId: e.target.value }))}
                />
                {accessKeyError && <div className="field-error">{accessKeyError}</div>}
              </div>
              <div className="form-field">
                <label htmlFor="syncSecretKey">Secret Access Key</label>
                <input
                  id="syncSecretKey"
                  type="password"
                  autoComplete="off"
                  placeholder={editing ? "••••••••••••••••（留空则不修改）" : undefined}
                  className={secretKeyError ? "is-invalid" : undefined}
                  value={form.secretAccessKey}
                  onChange={(e) => setForm((f) => ({ ...f, secretAccessKey: e.target.value }))}
                />
                {editing && <div className="hint">留空表示不修改已保存的密钥</div>}
                {secretKeyError && <div className="field-error">{secretKeyError}</div>}
              </div>
              <div className="test-connection-row">
                <button type="button" className="btn btn-secondary" disabled={testState.status === "testing"} onClick={handleTestConnection}>
                  {testState.status === "testing" ? "正在测试…" : "测试连接"}
                </button>
                {testState.status === "ok" && <span className="test-connection-result ok">{testState.message}</span>}
                {testState.status === "fail" && <span className="test-connection-result fail">{testState.message}</span>}
              </div>
              <div className="form-field">
                <div className="sync-schedule-row">
                  <div>
                    <label style={{ marginBottom: 2 }}>定时同步</label>
                    <div className="hint">按固定间隔自动执行，不需要每次手动点“立即同步”</div>
                  </div>
                  <button
                    type="button"
                    className="sync-schedule-toggle"
                    role="switch"
                    aria-checked={form.scheduleEnabled}
                    aria-label="定时同步"
                    onClick={() => setForm((f) => ({ ...f, scheduleEnabled: !f.scheduleEnabled }))}
                  >
                    <span className="sync-schedule-track" aria-hidden="true" />
                    {form.scheduleEnabled ? "已开启" : "已关闭"}
                  </button>
                </div>
              </div>
              {form.scheduleEnabled && (
                <div className="form-field">
                  <label htmlFor="syncScheduleInterval">同步间隔</label>
                  <select
                    id="syncScheduleInterval"
                    value={form.scheduleIntervalMinutes}
                    onChange={(e) => setForm((f) => ({ ...f, scheduleIntervalMinutes: Number(e.target.value) }))}
                  >
                    {scheduleIntervalOptions.map((o) => (
                      <option key={o.minutes} value={o.minutes}>{o.label}</option>
                    ))}
                  </select>
                  <div className="hint">
                    开启后，到点会自动执行同步，<strong>不会再弹出同步预览或首次同步确认</strong>——包括镜像删除在内的变更都会自动生效。执行失败会通过消息通知提醒。
                  </div>
                </div>
              )}
            </div>
            <div className="dialog-foot">
              <button type="button" className="btn btn-secondary" disabled={submitting} onClick={() => setFormOpen(false)}>取消</button>
              <button type="button" className="btn btn-primary" disabled={submitting} onClick={handleConfirmSave}>
                {submitting ? (<><span className="spinner" aria-hidden="true" />保存中…</>) : editing ? "保存" : "创建"}
              </button>
            </div>
          </div>
        </div>
      )}

      {/* 删除同步目标 */}
      {deleteTarget && (
        <div className="dialog-mask is-open" onClick={(e) => { if (e.target === e.currentTarget && !deleteSubmitting) setDeleteTarget(null); }}>
          <div className="dialog-panel" ref={dialogRef}>
            <div className="dialog-head">
              <h2 className="dialog-title">删除同步目标</h2>
              <button type="button" className="dialog-close" aria-label="关闭" disabled={deleteSubmitting} onClick={() => setDeleteTarget(null)}>×</button>
            </div>
            <div className="dialog-body">
              <p>确定要删除同步目标 <span className="target-path">{targetLabel(deleteTarget)}</span> 吗？</p>
              <p>删除后不会影响本地或外部任何已同步的文件，只是移除同步关系和已记录的同步基线。之后如果重新添加，下一次同步会被当作首次同步处理（只互相补齐，不删除任何内容）。</p>
            </div>
            <div className="dialog-foot">
              <button type="button" className="btn btn-secondary" disabled={deleteSubmitting} onClick={() => setDeleteTarget(null)}>取消</button>
              <button type="button" className="btn btn-danger" disabled={deleteSubmitting} onClick={handleConfirmDelete}>
                {deleteSubmitting ? (<><span className="spinner" aria-hidden="true" />删除中…</>) : "确认删除"}
              </button>
            </div>
          </div>
        </div>
      )}

      {/* 同步确认：首次同步说明零删除并集（纯文字，不需要预测数字）；
          非首次同步展示只读预览接口算出来的真实比对计数（用户已确认补上，
          见设计文档 §6），对齐已确认原型的"同步预览"视觉。 */}
      {confirmSyncTarget && (
        <div className="dialog-mask is-open" onClick={(e) => { if (e.target === e.currentTarget) { setConfirmSyncTarget(null); setPreviewData(null); } }}>
          <div className={"dialog-panel" + (confirmSyncTarget.lastSyncAt !== null ? " dialog-wide" : "")} ref={dialogRef}>
            <div className="dialog-head">
              <h2 className="dialog-title">{uncertainTargetIds.has(confirmSyncTarget.id) ? "同步重试确认" : confirmSyncTarget.lastSyncAt === null ? "首次同步确认" : "同步预览"}</h2>
              <button type="button" className="dialog-close" aria-label="关闭" onClick={() => { setConfirmSyncTarget(null); setPreviewData(null); }}>×</button>
            </div>
            <div className="dialog-body">
              <p>同步目标 <span className="target-path">{targetLabel(confirmSyncTarget)}</span></p>
              {uncertainTargetIds.has(confirmSyncTarget.id) && <p className="alert warning">上次同步结果无法确认，两侧可能已有部分改动。请先检查两侧实际状态；重试会重新比对并可能继续上传、下载或删除。</p>}
              {confirmSyncTarget.lastSyncAt === null && !uncertainTargetIds.has(confirmSyncTarget.id) ? (
                <div className="alert warning">
                  <span className="dot"></span>
                  <div>本次是<strong>首次同步</strong>：只会把两侧各自缺少的文件互相补齐，不会删除任何一边已有的内容。补齐完成后才会建立同步基线，从下一次同步起才会真正按双向镜像语义删除。</div>
                </div>
              ) : previewData ? (
                <>
                  <div className="sync-stat-list">
                    {renderStatRow("将上传", previewData.uploaded)}
                    {renderStatRow("将下载", previewData.downloaded)}
                    {renderStatRow("将删除本地", previewData.deletedLocal, { danger: previewData.deletedLocal > 0 })}
                    {renderStatRow("将删除远端", previewData.deletedRemote, { danger: previewData.deletedRemote > 0 })}
                  </div>
                  {previewData.conflicts.length > 0 && (
                    <div>
                      <h4>将保留两份的冲突文件：</h4>
                      <div className="sync-conflict-list">
                        {previewData.conflicts.map((c) => (
                          <div key={c.key}><span className="mono">{c.key}</span><span className="arrow">→</span><span className="mono">{c.conflictCopyKey}</span></div>
                        ))}
                      </div>
                    </div>
                  )}
                  <p className="hint">预览和实际执行是两次独立的比对，中间外部数据如果发生变化，实际结果可能和这里的预览数字有细微差异。</p>
                </>
              ) : (
                <div className="alert warning">
                  <span className="dot"></span>
                  <div>本次同步按<strong>双向镜像</strong>语义执行：任一侧自上次同步后新增/修改的文件会同步到另一侧，任一侧删除的文件也会在另一侧删除。</div>
                </div>
              )}
              <p>两侧都存在、但内容不一致的同一个文件会保留两份，另存为冲突副本，不会自动覆盖。</p>
            </div>
            <div className="dialog-foot">
              <button type="button" className="btn btn-secondary" onClick={() => { setConfirmSyncTarget(null); setPreviewData(null); }}>取消</button>
              <button type="button" className="btn btn-primary" onClick={handleConfirmRunSync}>开始同步</button>
            </div>
          </div>
        </div>
      )}

      {/* 同步中：比对/连接失败不会走到这一步 */}
      {syncingId && (
        <div className="dialog-mask is-open">
          <div className="dialog-panel">
            <div className="dialog-head">
              <h2 className="dialog-title">正在同步</h2>
            </div>
            <div className="dialog-body">
              <div className="sync-progress-body">
                <span className="spinner" aria-hidden="true" />
                <p>正在同步 {items.find((t) => t.id === syncingId) ? targetLabel(items.find((t) => t.id === syncingId)!) : ""}…</p>
                <span className="progress-count-text">请勿关闭或刷新本页面，同步完成后会自动提示结果</span>
              </div>
            </div>
          </div>
        </div>
      )}

      {/* 同步结果：成功 / 部分失败 */}
      {resultTarget && resultData && (
        <div className="dialog-mask is-open" onClick={(e) => { if (e.target === e.currentTarget) { setResultTarget(null); setResultData(null); } }}>
          <div className="dialog-panel dialog-wide" ref={dialogRef}>
            <div className="dialog-head">
              <h2 className="dialog-title">{resultData.failed.length > 0 ? "同步部分失败" : "同步完成"}</h2>
              <button type="button" className="dialog-close" aria-label="关闭" onClick={() => { setResultTarget(null); setResultData(null); }}>×</button>
            </div>
            <div className="dialog-body">
              <p>同步目标 <span className="target-path">{targetLabel(resultTarget)}</span></p>
              <div className="sync-stat-list">
                {renderStatRow("已上传", resultData.uploaded)}
                {renderStatRow("已下载", resultData.downloaded)}
                {resultData.isFirstSync ? (
                  <div className="sync-stat-row is-muted">
                    <span className="label">已删除</span>
                    <span className="value">0 个（首次同步不删除任何内容）</span>
                  </div>
                ) : (
                  <>
                    {renderStatRow("已删除本地", resultData.deletedLocal, { danger: resultData.deletedLocal > 0 })}
                    {renderStatRow("已删除远端", resultData.deletedRemote, { danger: resultData.deletedRemote > 0 })}
                  </>
                )}
              </div>
              {resultData.conflicts.length > 0 && (
                <div>
                  <h4>已保留两份的冲突文件：</h4>
                  <div className="sync-conflict-list">
                    {resultData.conflicts.map((c) => (
                      <div key={c.key}><span className="mono">{c.key}</span><span className="arrow">→</span><span className="mono">{c.conflictCopyKey}</span></div>
                    ))}
                  </div>
                </div>
              )}
              {resultData.failed.length > 0 && (
                <div>
                  <div className="alert danger">
                    <span className="dot"></span>
                    <div>{resultData.failed.length} 个对象未能同步，这些文件可能已有部分改动，请检查两侧实际状态，下次同步会重新尝试。</div>
                  </div>
                  <div className="sync-fail-list">
                    {resultData.failed.map((f) => (
                      <div key={f.key}><span className="mono">{f.key}</span><span className="reason"> · {f.reason}</span></div>
                    ))}
                  </div>
                </div>
              )}
            </div>
            <div className="dialog-foot">
              <button type="button" className="btn btn-primary" onClick={() => { setResultTarget(null); setResultData(null); }}>知道了</button>
            </div>
          </div>
        </div>
      )}

      {/* 根据失败阶段区分执行前拒绝与结果无法确认。 */}
      {errorTarget && (
        <div className="dialog-mask is-open" onClick={(e) => { if (e.target === e.currentTarget) setErrorTarget(null); }}>
          <div className="dialog-panel" ref={dialogRef}>
            <div className="dialog-head">
              <h2 className="dialog-title">{errorUncertain ? "同步结果无法确认" : "同步未能开始"}</h2>
              <button type="button" className="dialog-close" aria-label="关闭" onClick={() => setErrorTarget(null)}>×</button>
            </div>
            <div className="dialog-body">
              <p>同步目标 <span className="target-path">{targetLabel(errorTarget)}</span></p>
              <div className="alert danger">
                <span className="dot"></span>
                <div>{errorMsg}</div>
              </div>
              <p>{errorUncertain ? "两侧可能已有部分改动。请先检查两侧实际状态，再决定是否重试；已完成的操作不会自动回滚。" : "本次请求未开始执行同步。其他正在执行的同步或后台任务仍可能修改数据。"}</p>
            </div>
            <div className="dialog-foot">
              <button type="button" className="btn btn-secondary" onClick={() => setErrorTarget(null)}>取消</button>
              <button type="button" className="btn btn-primary" onClick={handleRetryAfterError}>重试</button>
            </div>
          </div>
        </div>
      )}
    </div>
  );
}

