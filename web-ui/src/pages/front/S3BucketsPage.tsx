import { useEffect, useRef, useState } from "react";
import { useOutletContext } from "react-router-dom";
import { ApiError } from "../../api/client";
import { logout } from "../../api/auth";
import { listFiles, type FileNode, type FolderRef } from "../../api/files";
import { createS3Bucket, deleteS3Bucket, listS3Buckets, setS3BucketPublicRead, type S3Bucket } from "../../api/s3";
import { listS3SyncTargets } from "../../api/s3sync";
import type { AuthOutletContext } from "../../App";
import FrontSidebar from "./FrontSidebar";

// 真实实现,对应 docs/slices/25-s3-endpoint-and-buckets.md 确认过的设计和
// designs/zonevault/pages/front/s3-buckets.html 原型。绑定目录的选择器改用
// FolderPicker(和 HomeShell.tsx 移动弹窗同一个组件,逐级拉取子目录),不是
// 原型里演示用的扁平 <select>——真实目录树可能很大,原型确认之后
// HomeShell.tsx 的移动/批量移动弹窗已经统一换成这个逐级导航模式,这里跟随
// 现有实现,不引入第二套"列出全部目录"的交互。校验交给后端权威判断(§4.1
// 的错误码表),这里只做"未选择/未填写"这类前置校验,不重复实现服务端的
// 命名规则和嵌套冲突检测。

type LoadState = "loading" | "loaded" | "error";

// 解绑弹窗里同步目标的查询结果(docs/slices/50-bucket-unbind-sync-cascade.md §3):
// 解绑会连带删除这个桶的同步目标,确认之前要先查出来摆在弹窗里。
type UnbindSync = { kind: "checking" } | { kind: "none" } | { kind: "has-target"; label: string } | { kind: "unknown" };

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

function BucketIcon() {
  return (
    <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
      <path d="M5 8h14l-1.4 11.2a2 2 0 0 1-2 1.8H8.4a2 2 0 0 1-2-1.8L5 8z"></path>
      <path d="M8 8a4 4 0 0 1 8 0"></path>
    </svg>
  );
}

function FolderIcon() {
  return (
    <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
      <path d="M3 7a2 2 0 0 1 2-2h4l2 2h8a2 2 0 0 1 2 2v8a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2V7z"></path>
    </svg>
  );
}

// FolderPicker 是 HomeShell.tsx 同名组件的独立副本,只在弹窗里用,不像侧栏
// 外壳那样每个页面都要保持一致——两份互相独立演化不会有遗漏风险,暂不抽取。
function FolderPicker({ onChange }: { onChange: (folderId: string | null) => void }) {
  const [folderId, setFolderId] = useState<string | null>(null);
  const [crumb, setCrumb] = useState<FolderRef[]>([]);
  const [folders, setFolders] = useState<FileNode[]>([]);
  const [loadState, setLoadState] = useState<LoadState>("loading");

  useEffect(() => {
    setLoadState("loading");
    listFiles(folderId)
      .then((res) => {
        setFolders(res.items.filter((it) => it.type === "folder"));
        setLoadState("loaded");
      })
      .catch(() => setLoadState("error"));
    onChange(folderId);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [folderId]);

  function enter(node: FileNode) {
    setCrumb((c) => [...c, { id: node.id, name: node.name, parentId: folderId }]);
    setFolderId(node.id);
  }

  function goToRoot() {
    setCrumb([]);
    setFolderId(null);
  }

  function goToIndex(index: number) {
    const next = crumb.slice(0, index + 1);
    setCrumb(next);
    setFolderId(next[next.length - 1].id);
  }

  return (
    <div className="folder-picker">
      <div className="folder-picker-crumb">
        <button type="button" className={"crumb" + (crumb.length === 0 ? " is-current" : "")} onClick={goToRoot}>
          全部文件
        </button>
        {crumb.map((c, i) => (
          <span key={c.id}>
            <span className="crumb-sep">/</span>
            <button type="button" className={"crumb" + (i === crumb.length - 1 ? " is-current" : "")} onClick={() => goToIndex(i)}>
              {c.name}
            </button>
          </span>
        ))}
      </div>
      <div className="folder-picker-list">
        {loadState === "loading" && (
          <div className="table-loading" style={{ padding: "18px 0" }}>
            <span className="spinner" aria-hidden="true" />
          </div>
        )}
        {loadState === "error" && (
          <div className="table-error" style={{ padding: "18px 0" }}>
            <div className="alert danger">
              <span className="dot" />
              <div>加载子目录失败。</div>
            </div>
          </div>
        )}
        {loadState === "loaded" && folders.length === 0 && <p className="folder-picker-empty">没有子文件夹</p>}
        {loadState === "loaded" &&
          folders.map((f) => (
            <button key={f.id} type="button" className="folder-picker-item" onClick={() => enter(f)}>
              <FolderIcon />
              {f.name}
            </button>
          ))}
      </div>
    </div>
  );
}

export default function S3BucketsPage() {
  const { onLoggedOut } = useOutletContext<AuthOutletContext>();
  const [loggingOut, setLoggingOut] = useState(false);
  const [logoutError, setLogoutError] = useState<string | null>(null);

  const [items, setItems] = useState<S3Bucket[]>([]);
  const [loadState, setLoadState] = useState<LoadState>("loading");
  const [pageAlert, setPageAlert] = useState<{ kind: "success" | "danger"; text: string } | null>(null);

  const [createOpen, setCreateOpen] = useState(false);
  const [createName, setCreateName] = useState("");
  const [createFolderId, setCreateFolderId] = useState<string | null>(null);
  const [createSubmitting, setCreateSubmitting] = useState(false);
  const [nameError, setNameError] = useState<string | null>(null);
  const [folderError, setFolderError] = useState<string | null>(null);

  const [unbindTarget, setUnbindTarget] = useState<S3Bucket | null>(null);
  const [unbindFileCount, setUnbindFileCount] = useState<number | null>(null);
  const [unbindSubmitting, setUnbindSubmitting] = useState(false);
  const [unbindSync, setUnbindSync] = useState<UnbindSync>({ kind: "none" });
  // 同步目标查询属于哪个桶:结果回来时弹窗已换成别的桶就丢弃,避免把上一个
  // 桶的查询结果显示到下一个桶的弹窗里。
  const unbindSyncBucketRef = useRef<string | null>(null);

  const [publicTarget, setPublicTarget] = useState<{ bucket: S3Bucket; enabled: boolean } | null>(null);
  const [publicSubmitting, setPublicSubmitting] = useState(false);
  const [publicError, setPublicError] = useState<string | null>(null);
  const [usageTarget, setUsageTarget] = useState<S3Bucket | null>(null);
  const publicBusyRef = useRef(false);
  const publicDialogRef = useRef<HTMLDivElement>(null);
  const publicTriggerRef = useRef<HTMLElement | null>(null);

  // 两个公开读弹窗共用键盘约束，保存中不允许关闭；关闭后恢复触发按钮焦点。
  useEffect(() => {
    if (!publicTarget && !usageTarget) return;
    const dialog = publicDialogRef.current;
    dialog?.querySelector<HTMLButtonElement>(".dialog-foot button")?.focus();
    const onKey = (event: KeyboardEvent) => {
      if (event.key === "Escape" && !publicBusyRef.current) {
        setPublicTarget(null);
        setUsageTarget(null);
      }
      if (event.key !== "Tab" || !dialog) return;
      const buttons = Array.from(dialog.querySelectorAll<HTMLButtonElement>("button:not(:disabled)"));
      if (!buttons.length) { event.preventDefault(); return; }
      const first = buttons[0];
      const last = buttons[buttons.length - 1];
      if (!buttons.includes(document.activeElement as HTMLButtonElement)) {
        event.preventDefault(); first.focus();
      } else if (event.shiftKey && document.activeElement === first) {
        event.preventDefault(); last.focus();
      } else if (!event.shiftKey && document.activeElement === last) {
        event.preventDefault(); first.focus();
      }
    };
    document.addEventListener("keydown", onKey);
    return () => {
      document.removeEventListener("keydown", onKey);
      if (publicTriggerRef.current?.isConnected) publicTriggerRef.current.focus();
    };
  }, [publicTarget, usageTarget]);

  async function handlePublicSave() {
    if (!publicTarget || publicBusyRef.current) return;
    publicBusyRef.current = true;
    setPublicSubmitting(true);
    setPublicError(null);
    try {
      const result = await setS3BucketPublicRead(publicTarget.bucket.id, publicTarget.enabled);
      setItems(current => current.map(b => b.id === result.id ? { ...b, publicRead: result.publicRead } : b));
      setPublicTarget(null);
      setPageAlert({ kind: "success", text: `已${result.publicRead ? "开启" : "关闭"}存储桶 “${publicTarget.bucket.name}” 的公开读。` });
    } catch (err) {
      if (err instanceof ApiError && err.code === "NOT_AUTHENTICATED") { onLoggedOut(); return; }
      if (err instanceof ApiError && err.code === "INVALID_REQUEST") {
        setPublicError("保存失败，公开读状态未改变。请重试。");
      } else {
        setPublicError("未能确认保存结果，请重试。");
        // 即使响应丢失，服务端可能已经保存。核对列表但不修改重试的目标值。
        try {
          const latest = await listS3Buckets();
          setItems(latest);
          setLoadState("loaded");
          if (!latest.some(b => b.id === publicTarget.bucket.id)) {
            setPublicTarget(null);
            setPageAlert({ kind: "danger", text: "存储桶已不存在或无法访问，请检查列表。" });
          }
        } catch (refreshError) {
          if (refreshError instanceof ApiError && refreshError.code === "NOT_AUTHENTICATED") onLoggedOut();
          // 无法核对时保留最后确认的状态和明确目标，供用户重试。
        }
      }
    } finally {
      publicBusyRef.current = false;
      setPublicSubmitting(false);
    }
  }

  function load() {
    setLoadState("loading");
    listS3Buckets()
      .then((res) => {
        setItems(res);
        setLoadState("loaded");
      })
      .catch(() => setLoadState("error"));
  }

  useEffect(() => {
    load();
  }, []);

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

  function openCreateDialog() {
    setCreateName("");
    setCreateFolderId(null);
    setNameError(null);
    setFolderError(null);
    setCreateOpen(true);
  }

  async function handleConfirmCreate() {
    const name = createName.trim();
    setNameError(null);
    setFolderError(null);
    if (name === "") {
      setNameError("请输入桶名称");
      return;
    }
    if (createFolderId === null) {
      setFolderError("请选择要绑定的目录（不能绑定根目录）");
      return;
    }
    setCreateSubmitting(true);
    try {
      await createS3Bucket(name, createFolderId);
      setCreateOpen(false);
      setPageAlert({ kind: "success", text: `已创建存储桶 "${name}"。` });
      load();
    } catch (err) {
      if (err instanceof ApiError) {
        switch (err.code) {
          case "INVALID_BUCKET_NAME":
          case "BUCKET_NAME_TAKEN":
            setNameError(err.message || "桶名称不可用");
            break;
          case "FOLDER_NOT_FOUND":
          case "FOLDER_ALREADY_BOUND":
          case "FOLDER_NESTED_CONFLICT":
            setFolderError(err.message || "该目录不可用");
            break;
          default:
            setNameError(errorMessage(err));
        }
      } else {
        setNameError(errorMessage(err));
      }
    } finally {
      setCreateSubmitting(false);
    }
  }

  async function openUnbindDialog(bucket: S3Bucket) {
    setUnbindTarget(bucket);
    setUnbindFileCount(null);
    setUnbindSync({ kind: "checking" });
    unbindSyncBucketRef.current = bucket.id;
    void lookupUnbindSync(bucket);
    try {
      const res = await listFiles(bucket.rootFileId);
      setUnbindFileCount(res.total);
    } catch {
      // 拿不到文件数不影响解绑本身,弹窗退化成不展示具体数量。
    }
  }

  // 复用"S3 同步"页的列表接口按 bucketId 找同步目标,不为此新增接口
  // (docs/slices/50-bucket-unbind-sync-cascade.md §3/§4)。查询失败不阻断解绑,
  // 弹窗退化成一段"如果配置了……"的通用提示。
  async function lookupUnbindSync(bucket: S3Bucket) {
    let next: UnbindSync;
    try {
      const target = (await listS3SyncTargets()).find((t) => t.bucketId === bucket.id);
      next = target ? { kind: "has-target", label: `${bucket.name} ↔ ${target.remoteBucket}` } : { kind: "none" };
    } catch (err) {
      if (err instanceof ApiError && err.code === "NOT_AUTHENTICATED") { onLoggedOut(); return; }
      next = { kind: "unknown" };
    }
    if (unbindSyncBucketRef.current === bucket.id) setUnbindSync(next);
  }

  async function handleConfirmUnbind() {
    if (!unbindTarget) return;
    setUnbindSubmitting(true);
    try {
      await deleteS3Bucket(unbindTarget.id);
      setUnbindTarget(null);
      const syncNote = unbindSync.kind === "has-target" ? `，同步目标 "${unbindSync.label}" 已一并删除；` : "，";
      setPageAlert({ kind: "success", text: `已解绑存储桶 "${unbindTarget.name}"${syncNote}目录和其中的文件仍然保留。` });
      load();
    } catch (err) {
      setUnbindTarget(null);
      setPageAlert({ kind: "danger", text: errorMessage(err) });
    } finally {
      setUnbindSubmitting(false);
    }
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
            <BucketIcon />
            <span>存储桶</span>
            <span className="tag tag-neutral">共 {items.length} 个</span>
          </div>
          <div className="top-row-spacer"></div>
          <button type="button" className="btn btn-primary" onClick={openCreateDialog}>
            <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
              <line x1="12" y1="5" x2="12" y2="19"></line>
              <line x1="5" y1="12" x2="19" y2="12"></line>
            </svg>
            新建桶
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
          <p className="bucket-public-intro">公开读适合图床：开启后，任何人都可通过文件链接查看桶内文件。上传、删除和浏览文件列表仍需访问密钥。</p>
          {loadState === "loading" && (
            <div className="table-loading" style={{ flex: "1 1 auto" }}>
              <span className="spinner" aria-hidden="true" />
              <p>正在加载存储桶…</p>
            </div>
          )}

          {loadState === "error" && (
            <div className="table-error" style={{ flex: "1 1 auto" }}>
              <div className="alert danger">
                <span className="dot" />
                <div>加载存储桶失败，请检查网络后重试。</div>
              </div>
              <button type="button" className="btn btn-secondary" onClick={load}>
                <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
                  <path d="M21 12a9 9 0 1 1-3-6.7"></path>
                  <polyline points="21 3 21 9 15 9"></polyline>
                </svg>
                重试
              </button>
            </div>
          )}

          {loadState === "loaded" && items.length === 0 && (
            <div className="drop-zone">
              <div className="drop-icon-badge">
                <BucketIcon />
              </div>
              <h3>还没有绑定任何存储桶</h3>
              <p>把一个已有目录绑定成“桶”，之后这个目录里的文件既能在“全部文件”里管理，也能被 S3 客户端（rclone、aws-cli 等）读写。点击右上角“新建桶”开始。</p>
            </div>
          )}

          {loadState === "loaded" && items.length > 0 && (
            <div className="panel-card table-card">
              <div className="data-table-wrap">
                <table className="data-table">
                  <thead>
                    <tr>
                      <th>桶名称</th>
                      <th>绑定目录</th>
                      <th>创建时间</th>
                      <th>公开读</th>
                      <th className="align-right">操作</th>
                    </tr>
                  </thead>
                  <tbody>
                    {items.map((b) => (
                      <tr key={b.id}>
                        <td>
                          <span className="bucket-name">
                            <BucketIcon />
                            {b.name}
                          </span>
                        </td>
                        <td className="mono">{b.rootPath}</td>
                        <td className="mono">{formatDateTime(b.createdAt)}</td>
                        <td>
                          <button type="button" className="bucket-public-toggle" role="switch" aria-checked={b.publicRead} aria-label={`${b.name} 公开读`}
                            onClick={(event) => { publicTriggerRef.current = event.currentTarget; setPublicError(null); setPublicTarget({ bucket: b, enabled: !b.publicRead }); }}>
                            <span className="bucket-public-track" aria-hidden="true"></span>{b.publicRead ? "已开启" : "已关闭"}
                          </button>
                        </td>
                        <td className="align-right">
                          {b.publicRead && <button type="button" className="op-btn" onClick={(event) => { publicTriggerRef.current = event.currentTarget; setUsageTarget(b); }}>链接用法</button>}
                          <button type="button" className="op-btn danger" onClick={() => openUnbindDialog(b)}>
                            解绑
                          </button>
                        </td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            </div>
          )}
        </div>
      </div>

      {(publicTarget || usageTarget) && (
        <div className="dialog-mask is-open" onClick={(event) => {
          if (event.target === event.currentTarget && !publicBusyRef.current) { setPublicTarget(null); setUsageTarget(null); }
        }}>
          <div className="dialog-panel" role="dialog" aria-modal="true" aria-labelledby="bucketPublicTitle" ref={publicDialogRef}>
            <div className="dialog-head">
              <h2 className="dialog-title" id="bucketPublicTitle">{publicTarget ? (publicTarget.enabled ? "开启公开读" : "关闭公开读") : "图床链接用法"}</h2>
              <button type="button" className="dialog-close" aria-label="关闭" disabled={publicSubmitting} onClick={() => { setPublicTarget(null); setUsageTarget(null); }}>×</button>
            </div>
            <div className="dialog-body">
              {publicTarget ? <>
                <p>存储桶 <strong className="target-path">{publicTarget.bucket.name}</strong></p>
                <p>{publicTarget.enabled
                  ? "开启后，任何人都可通过链接读取此桶绑定目录中的所有现有文件，以及后续上传或移入的文件。上传、删除和浏览文件列表仍需访问密钥。"
                  : "关闭后，该桶的文件路径链接将停止接受新的匿名读取请求。已单独开启的文件分享链接仍然有效；已下载或被浏览器、CDN 缓存的副本不会被撤回。"}</p>
                {publicError && <div className="alert danger" role="alert"><span className="dot" /><div>{publicError}</div></div>}
              </> : usageTarget && <>
                <p>在上传客户端中，把自定义域名或链接前缀设置为：</p>
                <code className="bucket-public-code">https://s3.example.com/{usageTarget.name}/</code>
                <p>示例中的 https://s3.example.com 请替换成外部可访问的 S3 地址。若客户端会自动追加桶名，前缀只填写 S3 地址。</p>
                <p>上传路径为 <span className="mono">2026/09/cat.jpg</span> 时：</p>
                <code className="bucket-public-code">https://s3.example.com/{usageTarget.name}/2026/09/cat.jpg</code>
                <p>中文和空格等字符需进行 URL 编码，路径中的 / 保留。文件移动或重命名后，请更新图片链接。刚上传的文件可能需要稍等才能打开。</p>
              </>}
            </div>
            <div className="dialog-foot">
              {publicTarget ? <>
                <button type="button" className="btn btn-secondary" disabled={publicSubmitting} onClick={() => setPublicTarget(null)}>取消</button>
                <button type="button" className="btn btn-primary" disabled={publicSubmitting} onClick={handlePublicSave}>{publicSubmitting ? "正在保存…" : publicTarget.enabled ? "确认开启" : "确认关闭"}</button>
              </> : <button type="button" className="btn btn-primary" onClick={() => setUsageTarget(null)}>知道了</button>}
            </div>
          </div>
        </div>
      )}

      {createOpen && (
        <div
          className="dialog-mask is-open"
          onClick={(e) => {
            if (e.target === e.currentTarget && !createSubmitting) setCreateOpen(false);
          }}
        >
          <div className="dialog-panel">
            <div className="dialog-head">
              <h2 className="dialog-title">新建存储桶</h2>
              <button type="button" className="dialog-close" aria-label="关闭" disabled={createSubmitting} onClick={() => setCreateOpen(false)}>
                ×
              </button>
            </div>
            <div className="dialog-body">
              <div className="form-field">
                <label htmlFor="newBucketName">桶名称</label>
                <input
                  id="newBucketName"
                  type="text"
                  placeholder="例如 my-backup-bucket"
                  maxLength={63}
                  className={nameError ? "is-invalid" : undefined}
                  value={createName}
                  onChange={(e) => setCreateName(e.target.value)}
                />
                <div className="hint">3-63 位小写字母、数字、连字符或点，且不能以连字符/点开头或结尾，也不能形如 IP 地址</div>
                {nameError && <div className="field-error">{nameError}</div>}
              </div>
              <div className="form-field">
                <label>绑定目录</label>
                <FolderPicker onChange={setCreateFolderId} />
                <div className="hint">桶内对象就是这个目录下的文件，两边实时同步；一个目录只能绑定一个桶</div>
                {folderError && <div className="field-error">{folderError}</div>}
              </div>
            </div>
            <div className="dialog-foot">
              <button type="button" className="btn btn-secondary" disabled={createSubmitting} onClick={() => setCreateOpen(false)}>
                取消
              </button>
              <button type="button" className="btn btn-primary" disabled={createSubmitting} onClick={handleConfirmCreate}>
                {createSubmitting ? (
                  <>
                    <span className="spinner" aria-hidden="true" />
                    创建中…
                  </>
                ) : (
                  "创建"
                )}
              </button>
            </div>
          </div>
        </div>
      )}

      {unbindTarget && (
        <div
          className="dialog-mask is-open"
          onClick={(e) => {
            if (e.target === e.currentTarget && !unbindSubmitting) setUnbindTarget(null);
          }}
        >
          <div className="dialog-panel">
            <div className="dialog-head">
              <h2 className="dialog-title">解绑存储桶</h2>
              <button type="button" className="dialog-close" aria-label="关闭" disabled={unbindSubmitting} onClick={() => setUnbindTarget(null)}>
                ×
              </button>
            </div>
            <div className="dialog-body">
              <p>
                确定要解绑存储桶 <span className="target-path">{unbindTarget.name}</span> 吗？
              </p>
              <p>
                解绑后，绑定的目录 <span className="target-path">{unbindTarget.rootPath}</span> 和其中的文件<strong>不会被删除</strong>，
                仍然保留在“全部文件”里，只是不再能通过 S3 访问。
              </p>
              {unbindFileCount !== null && unbindFileCount > 0 && (
                <p style={{ color: "var(--text-secondary)" }}>
                  该目录当前包含 <b>{unbindFileCount}</b> 个文件/文件夹。
                </p>
              )}
              {unbindSync.kind === "checking" && (
                <p className="unbind-sync-checking">
                  <span className="spinner" aria-hidden="true" />
                  正在检查该桶是否配置了同步目标…
                </p>
              )}
              {unbindSync.kind === "has-target" && (
                <div className="alert warning unbind-sync-note">
                  <span className="dot" />
                  <div>
                    该桶配置了同步目标 <b>{unbindSync.label}</b>，解绑会<b>一并删除这个同步目标</b>和已记录的同步基线。外部桶里的文件不受影响；之后如果重新绑定并添加同步，需要重新填写外部端点和密钥，第一次同步会被当作首次同步处理（只互相补齐，不删除任何内容）。
                  </div>
                </div>
              )}
              {unbindSync.kind === "unknown" && (
                <div className="alert warning unbind-sync-note">
                  <span className="dot" />
                  <div>
                    暂时无法确认该桶是否配置了同步目标。如果配置了，解绑会<b>一并删除这个同步目标</b>和已记录的同步基线，外部桶里的文件不受影响。
                  </div>
                </div>
              )}
            </div>
            <div className="dialog-foot">
              <button type="button" className="btn btn-secondary" disabled={unbindSubmitting} onClick={() => setUnbindTarget(null)}>
                取消
              </button>
              <button type="button" className="btn btn-danger" disabled={unbindSubmitting || unbindSync.kind === "checking"} onClick={handleConfirmUnbind}>
                {unbindSubmitting ? (
                  <>
                    <span className="spinner" aria-hidden="true" />
                    解绑中…
                  </>
                ) : (
                  "确认解绑"
                )}
              </button>
            </div>
          </div>
        </div>
      )}
    </div>
  );
}
