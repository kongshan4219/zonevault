import { useEffect, useRef, useState, type CSSProperties } from "react";
import { useNavigate, useOutletContext } from "react-router-dom";
import { ApiError } from "../../api/client";
import { logout } from "../../api/auth";
import { listFiles, type FileNode, type FolderRef } from "../../api/files";
import { createS3Bucket, deleteS3Bucket, listS3Buckets, type S3Bucket } from "../../api/s3";
import type { AuthOutletContext } from "../../App";
import ChangePasswordDialog from "../../components/ChangePasswordDialog";
import FailureMessages from "../../components/FailureMessages";

// 真实实现,对应 docs/slices/25-s3-endpoint-and-buckets.md 确认过的设计和
// designs/zonevault/pages/front/s3-buckets.html 原型。绑定目录的选择器改用
// FolderPicker(和 HomeShell.tsx 移动弹窗同一个组件,逐级拉取子目录),不是
// 原型里演示用的扁平 <select>——真实目录树可能很大,原型确认之后
// HomeShell.tsx 的移动/批量移动弹窗已经统一换成这个逐级导航模式,这里跟随
// 现有实现,不引入第二套"列出全部目录"的交互。校验交给后端权威判断(§4.1
// 的错误码表),这里只做"未选择/未填写"这类前置校验,不重复实现服务端的
// 命名规则和嵌套冲突检测。

type LoadState = "loading" | "loaded" | "error";

function avatarInitial(username: string): string {
  const first = Array.from(username.trim())[0] ?? "?";
  return first.toUpperCase();
}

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

function KeyIcon() {
  return (
    <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
      <circle cx="7.5" cy="15.5" r="4.5"></circle>
      <path d="M11 12l9-9"></path>
      <path d="M15 8l3 3"></path>
      <path d="M18 5l3 3"></path>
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

function TrashIcon() {
  return (
    <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
      <polyline points="4 6 20 6"></polyline>
      <path d="M18 6l-1 14a2 2 0 0 1-2 2H9a2 2 0 0 1-2-2L6 6"></path>
      <path d="M9 6V4a2 2 0 0 1 2-2h2a2 2 0 0 1 2 2v2"></path>
    </svg>
  );
}

// FolderPicker 是 HomeShell.tsx 同名组件的独立副本(AGENTS.md §6 附近的注释
// 解释过的既定风格:各页面各自复制一份,不抽公共组件)。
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
  const { username, isAdmin, onLoggedOut } = useOutletContext<AuthOutletContext>();
  const navigate = useNavigate();
  const [menuOpen, setMenuOpen] = useState(false);
  const [changePasswordOpen, setChangePasswordOpen] = useState(false);
  const [loggingOut, setLoggingOut] = useState(false);
  const [logoutError, setLogoutError] = useState<string | null>(null);
  const menuRef = useRef<HTMLDivElement>(null);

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

  useEffect(() => {
    function onDocClick(e: MouseEvent) {
      if (menuRef.current && !menuRef.current.contains(e.target as Node)) {
        setMenuOpen(false);
      }
    }
    function onKeyDown(e: KeyboardEvent) {
      if (e.key === "Escape") setMenuOpen(false);
    }
    document.addEventListener("click", onDocClick);
    document.addEventListener("keydown", onKeyDown);
    return () => {
      document.removeEventListener("click", onDocClick);
      document.removeEventListener("keydown", onKeyDown);
    };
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

  function handleOpenAdmin() {
    setMenuOpen(false);
    navigate("/admin");
  }

  function handleOpenChangePassword() {
    setMenuOpen(false);
    setChangePasswordOpen(true);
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
    try {
      const res = await listFiles(bucket.rootFileId);
      setUnbindFileCount(res.total);
    } catch {
      // 拿不到文件数不影响解绑本身,弹窗退化成不展示具体数量。
    }
  }

  async function handleConfirmUnbind() {
    if (!unbindTarget) return;
    setUnbindSubmitting(true);
    try {
      await deleteS3Bucket(unbindTarget.id);
      setUnbindTarget(null);
      setPageAlert({ kind: "success", text: `已解绑存储桶 "${unbindTarget.name}"，目录和其中的文件仍然保留。` });
      load();
    } catch (err) {
      setUnbindTarget(null);
      setPageAlert({ kind: "danger", text: errorMessage(err) });
    } finally {
      setUnbindSubmitting(false);
    }
  }

  const initial = avatarInitial(username);

  return (
    <div className="shell">
      <aside className="sidebar">
        <div className="sidebar-brand">
          <div className="mark">Z</div>
          <div className="name">ZoneVault</div>
          <FailureMessages />
        </div>

        <div className="upload-menu">
          <button className="upload-cta" type="button" disabled title="此页面不能上传，请先返回“全部文件”">
            <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
              <path d="M12 16V4"></path>
              <polyline points="6 10 12 4 18 10"></polyline>
              <path d="M4 20h16"></path>
            </svg>
            上传
          </button>
        </div>

        <nav className="side-nav" aria-label="文件导航">
          <button type="button" className="side-nav-item" onClick={() => navigate("/")}>
            <FolderIcon />
            全部文件
          </button>
          <button type="button" className="side-nav-item" onClick={() => navigate("/trash")}>
            <TrashIcon />
            回收站
          </button>
          <div className="side-nav-group">
            <div className="side-nav-label">S3</div>
            <button type="button" className="side-nav-item" onClick={() => navigate("/s3-credentials")}>
              <KeyIcon />
              访问密钥
            </button>
            <button type="button" className="side-nav-item is-active" onClick={() => {}}>
              <BucketIcon />
              存储桶
            </button>
          </div>
        </nav>

        <div className="storage-meter">
          <div className="storage-bar">
            <i style={{ "--pct": "0%" } as CSSProperties} />
          </div>
          <div className="storage-text">存储用量统计 · 即将开放</div>
        </div>

        <div className="user-menu" ref={menuRef}>
          <button
            className={"user-trigger" + (menuOpen ? " is-open" : "")}
            type="button"
            aria-haspopup="true"
            aria-expanded={menuOpen}
            onClick={(e) => {
              e.stopPropagation();
              setMenuOpen((v) => !v);
            }}
          >
            <span className="avatar">{initial}</span>
            <span className="username">{username}</span>
            <svg className="chevron" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
              <polyline points="6 9 12 15 18 9"></polyline>
            </svg>
          </button>

          <div className={"user-dropdown" + (menuOpen ? " is-open" : "")} role="menu">
            <div className="dropdown-header">
              <span className="avatar" aria-hidden="true">{initial}</span>
              <div>
                <div className="dropdown-username">{username}</div>
                <div className="dropdown-role">{isAdmin ? "管理员" : "普通用户"}</div>
              </div>
            </div>
            {isAdmin && (
              <>
                <div className="menu-divider"></div>
                <button className="menu-item" type="button" role="menuitem" onClick={handleOpenAdmin}>
                  <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
                    <circle cx="12" cy="12" r="3"></circle>
                    <path d="M19.4 15a1.65 1.65 0 0 0 .33 1.82l.06.06a2 2 0 1 1-2.83 2.83l-.06-.06a1.65 1.65 0 0 0-1.82-.33 1.65 1.65 0 0 0-1 1.51V21a2 2 0 0 1-4 0v-.09A1.65 1.65 0 0 0 9 19.4a1.65 1.65 0 0 0-1.82.33l-.06.06a2 2 0 1 1-2.83-2.83l.06-.06a1.65 1.65 0 0 0 .33-1.82 1.65 1.65 0 0 0-1.51-1H3a2 2 0 0 1 0-4h.09A1.65 1.65 0 0 0 4.6 9a1.65 1.65 0 0 0-.33-1.82l-.06-.06a2 2 0 1 1 2.83-2.83l.06.06a1.65 1.65 0 0 0 1.82.33H9a1.65 1.65 0 0 0 1-1.51V3a2 2 0 0 1 4 0v.09a1.65 1.65 0 0 0 1 1.51 1.65 1.65 0 0 0 1.82-.33l.06-.06a2 2 0 1 1 2.83 2.83l-.06.06a1.65 1.65 0 0 0-.33 1.82V9a1.65 1.65 0 0 0 1.51 1H21a2 2 0 0 1 0 4h-.09a1.65 1.65 0 0 0-1.51 1z"></path>
                  </svg>
                  后台管理
                </button>
              </>
            )}
            <div className="menu-divider"></div>
            <button className="menu-item" type="button" role="menuitem" onClick={handleOpenChangePassword}>
              <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
                <rect x="5" y="11" width="14" height="9" rx="2"></rect>
                <path d="M8 11V7a4 4 0 0 1 8 0v4"></path>
              </svg>
              修改密码
            </button>
            <div className="menu-divider"></div>
            <button className="menu-item" type="button" role="menuitem" disabled={loggingOut} onClick={handleLogout}>
              <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
                <path d="M9 21H5a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h4"></path>
                <polyline points="16 17 21 12 16 7"></polyline>
                <line x1="21" y1="12" x2="9" y2="12"></line>
              </svg>
              {loggingOut ? (
                <>
                  <span className="spinner" aria-hidden="true" />
                  登出中…
                </>
              ) : (
                "登出"
              )}
            </button>
          </div>
        </div>
      </aside>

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
            <div className="panel-card">
              <div className="data-table-wrap">
                <table className="data-table">
                  <thead>
                    <tr>
                      <th>桶名称</th>
                      <th>绑定目录</th>
                      <th>创建时间</th>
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
                        <td className="align-right">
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
            </div>
            <div className="dialog-foot">
              <button type="button" className="btn btn-secondary" disabled={unbindSubmitting} onClick={() => setUnbindTarget(null)}>
                取消
              </button>
              <button type="button" className="btn btn-danger" disabled={unbindSubmitting} onClick={handleConfirmUnbind}>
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

      {changePasswordOpen && <ChangePasswordDialog onClose={() => setChangePasswordOpen(false)} />}
    </div>
  );
}
