import { useEffect, useRef, useState, type CSSProperties } from "react";
import { useNavigate, useOutletContext } from "react-router-dom";
import { ApiError } from "../../api/client";
import { logout } from "../../api/auth";
import { createS3Credential, listS3Credentials, revokeS3Credential, type S3Credential, type S3CredentialCreated } from "../../api/s3";
import type { AuthOutletContext } from "../../App";
import ChangePasswordDialog from "../../components/ChangePasswordDialog";
import FailureMessages from "../../components/FailureMessages";

// 真实实现,对应 docs/slices/25-s3-endpoint-and-buckets.md 确认过的设计和
// designs/zonevault/pages/front/s3-credentials.html 原型。和 TrashPage.tsx
// 同样的先例:各页面各自复制一份侧栏外壳,不抽公共布局组件。

type LoadState = "loading" | "loaded" | "error";
const MAX_NOTE_LENGTH = 64;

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

function BucketIcon() {
  return (
    <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
      <path d="M4 7h16l-1.5 12.5a2 2 0 0 1-2 1.5H7.5a2 2 0 0 1-2-1.5L4 7z"></path>
      <path d="M4 7l1.5-3.5A2 2 0 0 1 7.3 2.5h9.4a2 2 0 0 1 1.8 1L20 7"></path>
    </svg>
  );
}

// CopyButton 是"一次性展示密钥"弹窗里 Access Key ID / Secret 各自的复制
// 按钮,点击后短暂显示"已复制"再变回来(原型 s3-credentials.html 的交互)。
function CopyButton({ value }: { value: string }) {
  const [copied, setCopied] = useState(false);

  function handleCopy() {
    const mark = () => {
      setCopied(true);
      window.setTimeout(() => setCopied(false), 1400);
    };
    if (navigator.clipboard && navigator.clipboard.writeText) {
      navigator.clipboard.writeText(value).then(mark, mark);
    } else {
      mark();
    }
  }

  return (
    <button type="button" className={"copy-btn" + (copied ? " is-copied" : "")} onClick={handleCopy}>
      {copied ? "已复制" : "复制"}
    </button>
  );
}

export default function S3CredentialsPage() {
  const { username, isAdmin, onLoggedOut } = useOutletContext<AuthOutletContext>();
  const navigate = useNavigate();
  const [menuOpen, setMenuOpen] = useState(false);
  const [changePasswordOpen, setChangePasswordOpen] = useState(false);
  const [loggingOut, setLoggingOut] = useState(false);
  const [logoutError, setLogoutError] = useState<string | null>(null);
  const menuRef = useRef<HTMLDivElement>(null);

  const [items, setItems] = useState<S3Credential[]>([]);
  const [loadState, setLoadState] = useState<LoadState>("loading");
  const [pageAlert, setPageAlert] = useState<{ kind: "success" | "danger"; text: string } | null>(null);

  const [createOpen, setCreateOpen] = useState(false);
  const [createNote, setCreateNote] = useState("");
  const [createSubmitting, setCreateSubmitting] = useState(false);
  const [createError, setCreateError] = useState<string | null>(null);

  const [result, setResult] = useState<S3CredentialCreated | null>(null);

  const [revokeTarget, setRevokeTarget] = useState<S3Credential | null>(null);
  const [revokeSubmitting, setRevokeSubmitting] = useState(false);

  function load() {
    setLoadState("loading");
    listS3Credentials()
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
    setCreateNote("");
    setCreateError(null);
    setCreateOpen(true);
  }

  async function handleConfirmCreate() {
    setCreateSubmitting(true);
    setCreateError(null);
    try {
      const created = await createS3Credential(createNote.trim());
      setCreateOpen(false);
      setResult(created);
      load();
    } catch (err) {
      setCreateError(errorMessage(err));
    } finally {
      setCreateSubmitting(false);
    }
  }

  async function handleConfirmRevoke() {
    if (!revokeTarget) return;
    setRevokeSubmitting(true);
    try {
      await revokeS3Credential(revokeTarget.id);
      setRevokeTarget(null);
      setPageAlert({ kind: "success", text: "已撤销该访问密钥，使用它的客户端将立即失效。" });
      load();
    } catch (err) {
      setRevokeTarget(null);
      setPageAlert({ kind: "danger", text: errorMessage(err) });
    } finally {
      setRevokeSubmitting(false);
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
            <button type="button" className="side-nav-item is-active" onClick={() => {}}>
              <KeyIcon />
              访问密钥
            </button>
            <button type="button" className="side-nav-item" onClick={() => navigate("/s3-buckets")}>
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
            <KeyIcon />
            <span>访问密钥</span>
            <span className="tag tag-neutral">共 {items.length} 个</span>
          </div>
          <div className="top-row-spacer"></div>
          <button type="button" className="btn btn-primary" onClick={openCreateDialog}>
            <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
              <line x1="12" y1="5" x2="12" y2="19"></line>
              <line x1="5" y1="12" x2="19" y2="12"></line>
            </svg>
            新建密钥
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
              <p>正在加载访问密钥…</p>
            </div>
          )}

          {loadState === "error" && (
            <div className="table-error" style={{ flex: "1 1 auto" }}>
              <div className="alert danger">
                <span className="dot" />
                <div>加载访问密钥失败，请检查网络后重试。</div>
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
                <KeyIcon />
              </div>
              <h3>还没有创建过访问密钥</h3>
              <p>创建密钥后，可以用 rclone、aws-cli 等工具或自己的程序连接 ZoneVault 的 S3 兼容接口。点击右上角“新建密钥”创建第一个。</p>
            </div>
          )}

          {loadState === "loaded" && items.length > 0 && (
            <div className="panel-card">
              <div className="data-table-wrap">
                <table className="data-table">
                  <thead>
                    <tr>
                      <th>备注</th>
                      <th>Access Key ID</th>
                      <th>创建时间</th>
                      <th>最后使用</th>
                      <th className="align-right">操作</th>
                    </tr>
                  </thead>
                  <tbody>
                    {items.map((c) => (
                      <tr key={c.id}>
                        <td>{c.note ? c.note : <span className="muted-cell">—</span>}</td>
                        <td className="mono">{c.accessKeyId}</td>
                        <td className="mono">{formatDateTime(c.createdAt)}</td>
                        <td className={"mono" + (c.lastUsedAt ? "" : " muted-cell")}>
                          {c.lastUsedAt ? formatDateTime(c.lastUsedAt) : "从未使用"}
                        </td>
                        <td className="align-right">
                          <button type="button" className="op-btn danger" onClick={() => setRevokeTarget(c)}>
                            撤销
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
              <h2 className="dialog-title">新建访问密钥</h2>
              <button type="button" className="dialog-close" aria-label="关闭" disabled={createSubmitting} onClick={() => setCreateOpen(false)}>
                ×
              </button>
            </div>
            <div className="dialog-body">
              <p>创建后会立即生成一对 Access Key ID 和 Secret Access Key，用于 S3 客户端连接。</p>
              <div className="form-field">
                <label htmlFor="newCredNote">备注名称（可选）</label>
                <input
                  id="newCredNote"
                  type="text"
                  placeholder="例如：备份服务器"
                  maxLength={MAX_NOTE_LENGTH}
                  value={createNote}
                  onChange={(e) => setCreateNote(e.target.value)}
                />
              </div>
              {createError && <p style={{ color: "var(--danger)" }}>{createError}</p>}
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

      {result && (
        <div className="dialog-mask is-open">
          <div className="dialog-panel">
            <div className="dialog-head">
              <h2 className="dialog-title">密钥已创建</h2>
              <button type="button" className="dialog-close" aria-label="关闭" onClick={() => setResult(null)}>
                ×
              </button>
            </div>
            <div className="dialog-body">
              <div className="alert warning">
                <span className="dot" />
                <div>
                  <strong>Secret Access Key 只会展示这一次</strong>，请立即复制保存，关闭后将无法再次查看完整密钥。
                </div>
              </div>
              <div className="credential-row">
                <label>Access Key ID</label>
                <div className="credential-value-box">
                  <span className="mono">{result.accessKeyId}</span>
                  <CopyButton value={result.accessKeyId} />
                </div>
              </div>
              <div className="credential-row">
                <label>Secret Access Key</label>
                <div className="credential-value-box">
                  <span className="mono">{result.secretAccessKey}</span>
                  <CopyButton value={result.secretAccessKey} />
                </div>
              </div>
            </div>
            <div className="dialog-foot">
              <button type="button" className="btn btn-primary" onClick={() => setResult(null)}>
                我已保存，关闭
              </button>
            </div>
          </div>
        </div>
      )}

      {revokeTarget && (
        <div
          className="dialog-mask is-open"
          onClick={(e) => {
            if (e.target === e.currentTarget && !revokeSubmitting) setRevokeTarget(null);
          }}
        >
          <div className="dialog-panel">
            <div className="dialog-head">
              <h2 className="dialog-title">撤销访问密钥</h2>
              <button type="button" className="dialog-close" aria-label="关闭" disabled={revokeSubmitting} onClick={() => setRevokeTarget(null)}>
                ×
              </button>
            </div>
            <div className="dialog-body">
              <p>
                确定要撤销 <span className="target-path">{revokeTarget.accessKeyId}</span>（{revokeTarget.note || "无备注"}）吗？
              </p>
              <p style={{ color: "var(--danger)", fontWeight: 600 }}>撤销后使用该密钥的所有客户端将立即失效，且无法恢复。</p>
            </div>
            <div className="dialog-foot">
              <button type="button" className="btn btn-secondary" disabled={revokeSubmitting} onClick={() => setRevokeTarget(null)}>
                取消
              </button>
              <button type="button" className="btn btn-danger" disabled={revokeSubmitting} onClick={handleConfirmRevoke}>
                {revokeSubmitting ? (
                  <>
                    <span className="spinner" aria-hidden="true" />
                    撤销中…
                  </>
                ) : (
                  "确认撤销"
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
