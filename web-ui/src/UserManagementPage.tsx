import { useEffect, useState, type FormEvent } from "react";
import { useOutletContext } from "react-router-dom";
import type { AuthOutletContext } from "./App";
import {
  ApiError,
  createUser,
  listUsers,
  resetUserPassword,
  setUserEnabled,
  setUserRole,
  unlockUser,
  type AdminUser,
  type UserStatusFilter,
} from "./api";

// 用户管理页(docs/slices/04-admin-console.md §4/§5),对应
// designs/zonevault/pages/admin-console.html 确认过的原型:页头 + 筛选条 +
// 表格 + 分页,列全部来自 users 表已有字段,不发明新列。

const PAGE_SIZE = 20;

interface QueryState {
  q: string;
  status: UserStatusFilter;
  page: number;
}

type LoadState = "loading" | "loaded" | "error";

function errorMessage(err: unknown): string {
  return err instanceof ApiError && err.message ? err.message : "操作失败，请稍后重试";
}

// 管理员权限保护的两条按钮提示文案（docs/slices/05-super-admin-protection.md §2）。
const ADMIN_TARGET_HINT = "不能操作其它管理员账号，只有唯一超级管理员能管理管理员账号";
const GRANT_ADMIN_HINT = "只有唯一超级管理员能授予管理员权限";

function pad2(n: number): string {
  return String(n).padStart(2, "0");
}

function formatDate(iso: string): string {
  const d = new Date(iso);
  return `${d.getFullYear()}-${pad2(d.getMonth() + 1)}-${pad2(d.getDate())}`;
}

function formatDateTime(iso: string): string {
  const d = new Date(iso);
  return `${formatDate(iso)} ${pad2(d.getHours())}:${pad2(d.getMinutes())}`;
}

function formatTime(iso: string): string {
  const d = new Date(iso);
  return `${pad2(d.getHours())}:${pad2(d.getMinutes())}`;
}

function statusTag(u: AdminUser) {
  if (u.state === "DISABLED") return <span className="tag tag-danger">已停用</span>;
  if (u.locked) return <span className="tag tag-warning">锁定中 · 至 {u.lockedUntil ? formatTime(u.lockedUntil) : ""}</span>;
  return <span className="tag tag-success">正常</span>;
}

function roleTag(u: AdminUser) {
  return u.isAdmin ? <span className="tag tag-accent">管理员</span> : <span className="tag tag-neutral">普通用户</span>;
}

export default function UserManagementPage() {
  const { username: currentUsername } = useOutletContext<AuthOutletContext>();
  // viewerIsSuperAdmin：查看者是不是唯一超级管理员 admin，只算一次（不逐行
  // 重复判断）。硬编码 username 识别，见 docs/slices/05-super-admin-protection.md
  // §1 决策 1。
  const viewerIsSuperAdmin = currentUsername === "admin";

  const [query, setQuery] = useState<QueryState>({ q: "", status: "all", page: 1 });
  const [searchInput, setSearchInput] = useState("");
  const [statusInput, setStatusInput] = useState<UserStatusFilter>("all");

  const [rows, setRows] = useState<AdminUser[]>([]);
  const [total, setTotal] = useState(0);
  const [loadState, setLoadState] = useState<LoadState>("loading");
  const [pageAlert, setPageAlert] = useState<string | null>(null);

  const [createOpen, setCreateOpen] = useState(false);
  const [newUsername, setNewUsername] = useState("");
  const [newPassword, setNewPassword] = useState("");
  const [newIsAdmin, setNewIsAdmin] = useState(false);
  const [newMustChange, setNewMustChange] = useState(true);
  const [createSubmitting, setCreateSubmitting] = useState(false);
  const [createError, setCreateError] = useState<string | null>(null);

  const [disableTarget, setDisableTarget] = useState<AdminUser | null>(null);
  const [disableSubmitting, setDisableSubmitting] = useState(false);

  const [resetConfirmTarget, setResetConfirmTarget] = useState<AdminUser | null>(null);
  const [resetSubmitting, setResetSubmitting] = useState(false);
  const [resetResult, setResetResult] = useState<{ username: string; password: string } | null>(null);

  // 和 App.tsx 里 checkSession 的写法一致:用 .then/.catch 链而不是
  // async/await,effect 本身不直接同步 setState;loadState="loading" 由下面
  // 几个触发查询变化的入口(handleSearch/handleReset/handlePageChange/
  // refetch)在各自的事件处理函数里先设置。cancelled 防止筛选条件切换过快时
  // 一个更早发出、更晚返回的请求用旧数据覆盖新数据。
  useEffect(() => {
    let cancelled = false;
    listUsers({ q: query.q, status: query.status, page: query.page, pageSize: PAGE_SIZE })
      .then((result) => {
        if (cancelled) return;
        setRows(result.items);
        setTotal(result.total);
        setLoadState("loaded");
      })
      .catch(() => {
        if (cancelled) return;
        setLoadState("error");
      });
    return () => {
      cancelled = true;
    };
  }, [query]);

  // refetch 用相同筛选条件重新拉一次列表——每次都传一个新对象,依赖 useEffect
  // 按引用比较、总会重新触发,不需要专门判断"条件到底变没变"。
  function refetch() {
    setLoadState("loading");
    setQuery((q) => ({ ...q }));
  }

  function handleSearch() {
    setLoadState("loading");
    setQuery({ q: searchInput.trim(), status: statusInput, page: 1 });
  }

  function handleReset() {
    setSearchInput("");
    setStatusInput("all");
    setLoadState("loading");
    setQuery({ q: "", status: "all", page: 1 });
  }

  function handlePageChange(page: number) {
    setLoadState("loading");
    setQuery((q) => ({ ...q, page }));
  }

  function openCreateDialog() {
    setNewUsername("");
    setNewPassword("");
    setNewIsAdmin(false);
    setNewMustChange(true);
    setCreateError(null);
    setCreateOpen(true);
  }

  const canCreate = newUsername.trim() !== "" && newPassword.length >= 8 && !createSubmitting;

  async function handleCreateSubmit(e: FormEvent) {
    e.preventDefault();
    if (!canCreate) return;
    setCreateSubmitting(true);
    setCreateError(null);
    try {
      await createUser({
        username: newUsername.trim(),
        password: newPassword,
        isAdmin: newIsAdmin,
        mustChangePassword: newMustChange,
      });
      setCreateOpen(false);
      refetch();
    } catch (err) {
      setCreateError(errorMessage(err));
    } finally {
      setCreateSubmitting(false);
    }
  }

  async function handleEnable(user: AdminUser) {
    try {
      await setUserEnabled(user.id, true);
      refetch();
    } catch (err) {
      setPageAlert(errorMessage(err));
    }
  }

  async function handleUnlock(user: AdminUser) {
    try {
      await unlockUser(user.id);
      refetch();
    } catch (err) {
      setPageAlert(errorMessage(err));
    }
  }

  async function handleConfirmDisable() {
    if (!disableTarget) return;
    setDisableSubmitting(true);
    try {
      await setUserEnabled(disableTarget.id, false);
      setDisableTarget(null);
      refetch();
    } catch (err) {
      setPageAlert(errorMessage(err));
      setDisableTarget(null);
    } finally {
      setDisableSubmitting(false);
    }
  }

  async function handleToggleRole(user: AdminUser) {
    try {
      await setUserRole(user.id, !user.isAdmin);
      refetch();
    } catch (err) {
      setPageAlert(errorMessage(err));
    }
  }

  async function handleConfirmReset() {
    if (!resetConfirmTarget) return;
    setResetSubmitting(true);
    try {
      const password = await resetUserPassword(resetConfirmTarget.id);
      setResetResult({ username: resetConfirmTarget.username, password });
      setResetConfirmTarget(null);
    } catch (err) {
      setPageAlert(errorMessage(err));
      setResetConfirmTarget(null);
    } finally {
      setResetSubmitting(false);
    }
  }

  const totalPages = Math.max(1, Math.ceil(total / PAGE_SIZE));

  return (
    <div>
      <div className="page-header">
        <div>
          <h1 className="page-title">用户管理</h1>
          <p className="page-subtitle">管理登录账号、角色与锁定状态</p>
        </div>
        <div className="actions">
          <button type="button" className="btn btn-primary" onClick={openCreateDialog}>
            <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
              <line x1="12" y1="5" x2="12" y2="19"></line>
              <line x1="5" y1="12" x2="19" y2="12"></line>
            </svg>
            新建用户
          </button>
        </div>
      </div>

      {pageAlert && (
        <div id="adminAlertSlot">
          <div className="alert danger">
            <span className="dot" />
            <div>{pageAlert}</div>
          </div>
        </div>
      )}

      <div className="panel-card">
        <div className="filter-bar">
          <div className="filter-item">
            <label htmlFor="userSearch">用户名</label>
            <input
              id="userSearch"
              type="text"
              placeholder="搜索用户名"
              value={searchInput}
              onChange={(e) => setSearchInput(e.target.value)}
              onKeyDown={(e) => {
                if (e.key === "Enter") handleSearch();
              }}
            />
          </div>
          <div className="filter-item">
            <label htmlFor="userStatus">状态</label>
            <select id="userStatus" value={statusInput} onChange={(e) => setStatusInput(e.target.value as UserStatusFilter)}>
              <option value="all">全部</option>
              <option value="active">正常</option>
              <option value="disabled">已停用</option>
              <option value="locked">锁定中</option>
            </select>
          </div>
          <div className="filter-ops">
            <button type="button" className="btn btn-secondary" onClick={handleSearch}>
              查询
            </button>
            <button type="button" className="btn btn-secondary" onClick={handleReset}>
              重置
            </button>
          </div>
        </div>

        <div className="data-table-wrap">
          {loadState === "loaded" && rows.length > 0 && (
            <table className="data-table">
              <thead>
                <tr>
                  <th>用户名</th>
                  <th>角色</th>
                  <th>状态</th>
                  <th>最近登录</th>
                  <th>创建时间</th>
                  <th className="align-right">操作</th>
                </tr>
              </thead>
              <tbody>
                {rows.map((u) => {
                  const isSelf = u.username === currentUsername;
                  // disabledForAdminTarget：目标是管理员账号（admin 本人，或
                  // 任何 isAdmin=true 的其它管理员），且查看者既不是本人也不是
                  // 唯一超级管理员 admin 时，一律不能操作（docs/slices/05-super-
                  // admin-protection.md §3）。这一个表达式同时覆盖“目标是 admin”
                  // 和“目标是别的管理员”两种情况：admin 只有它自己登录时 isSelf
                  // 才为真，viewerIsSuperAdmin 为真时（查看者是 admin）恒为假。
                  const disabledForAdminTarget = u.isAdmin && !isSelf && !viewerIsSuperAdmin;
                  return (
                    <tr key={u.id}>
                      <td className="mono">{u.username}</td>
                      <td>{roleTag(u)}</td>
                      <td>{statusTag(u)}</td>
                      <td className={"mono" + (u.lastLoginAt ? "" : " muted-cell")}>
                        {u.lastLoginAt ? formatDateTime(u.lastLoginAt) : "从未登录"}
                      </td>
                      <td className="mono">{formatDate(u.createdAt)}</td>
                      <td className="align-right">
                        <div className="row-ops">
                          {u.state === "DISABLED" ? (
                            disabledForAdminTarget ? (
                              <button type="button" className="op-btn" disabled title={ADMIN_TARGET_HINT}>
                                启用
                              </button>
                            ) : (
                              <button type="button" className="op-btn" onClick={() => handleEnable(u)}>
                                启用
                              </button>
                            )
                          ) : isSelf ? (
                            <button type="button" className="op-btn" disabled title="不能停用当前登录账号">
                              停用
                            </button>
                          ) : disabledForAdminTarget ? (
                            <button type="button" className="op-btn" disabled title={ADMIN_TARGET_HINT}>
                              停用
                            </button>
                          ) : (
                            <button type="button" className="op-btn danger" onClick={() => setDisableTarget(u)}>
                              停用
                            </button>
                          )}
                          {u.locked &&
                            (disabledForAdminTarget ? (
                              <button type="button" className="op-btn" disabled title={ADMIN_TARGET_HINT}>
                                解锁
                              </button>
                            ) : (
                              <button type="button" className="op-btn" onClick={() => handleUnlock(u)}>
                                解锁
                              </button>
                            ))}
                          {disabledForAdminTarget ? (
                            <button type="button" className="op-btn" disabled title={ADMIN_TARGET_HINT}>
                              重置密码
                            </button>
                          ) : (
                            <button type="button" className="op-btn" onClick={() => setResetConfirmTarget(u)}>
                              重置密码
                            </button>
                          )}
                          {u.isAdmin ? (
                            isSelf ? (
                              <button type="button" className="op-btn" disabled title="不能取消当前登录账号的管理员身份">
                                取消管理员
                              </button>
                            ) : disabledForAdminTarget ? (
                              <button type="button" className="op-btn" disabled title={ADMIN_TARGET_HINT}>
                                取消管理员
                              </button>
                            ) : (
                              <button type="button" className="op-btn" onClick={() => handleToggleRole(u)}>
                                取消管理员
                              </button>
                            )
                          ) : viewerIsSuperAdmin ? (
                            <button type="button" className="op-btn" onClick={() => handleToggleRole(u)}>
                              设为管理员
                            </button>
                          ) : (
                            <button type="button" className="op-btn" disabled title={GRANT_ADMIN_HINT}>
                              设为管理员
                            </button>
                          )}
                        </div>
                      </td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
          )}

          {loadState === "loading" && (
            <div className="table-loading">
              <span className="spinner" aria-hidden="true" />
              <p>正在加载用户列表…</p>
            </div>
          )}

          {loadState === "loaded" && rows.length === 0 && (
            <div className="table-empty">
              <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.4" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
                <circle cx="12" cy="8" r="3.2"></circle>
                <path d="M5 20c0-3.9 3.1-7 7-7s7 3.1 7 7"></path>
              </svg>
              <p>{query.q ? `没有匹配 "${query.q}" 的账号` : "暂无匹配的账号"}</p>
            </div>
          )}

          {loadState === "error" && (
            <div className="table-error">
              <div className="alert danger">
                <span className="dot" />
                <div>加载用户列表失败，请检查网络后重试。</div>
              </div>
              <button type="button" className="btn btn-secondary" onClick={refetch}>
                <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
                  <path d="M21 12a9 9 0 1 1-3-6.7"></path>
                  <polyline points="21 3 21 9 15 9"></polyline>
                </svg>
                重试
              </button>
            </div>
          )}
        </div>

        {loadState === "loaded" && rows.length > 0 && (
          <div className="pagination">
            <span>共 {total} 条</span>
            <div className="pager">
              <button type="button" className="page-btn" disabled={query.page <= 1} onClick={() => handlePageChange(query.page - 1)}>
                ‹
              </button>
              {Array.from({ length: totalPages }, (_, i) => i + 1).map((p) => (
                <button
                  key={p}
                  type="button"
                  className={"page-btn" + (p === query.page ? " is-active" : "")}
                  onClick={() => handlePageChange(p)}
                >
                  {p}
                </button>
              ))}
              <button
                type="button"
                className="page-btn"
                disabled={query.page >= totalPages}
                onClick={() => handlePageChange(query.page + 1)}
              >
                ›
              </button>
            </div>
          </div>
        )}
      </div>

      <p className="footnote">
        连续登录失败 5 次自动锁定 15 分钟，到期自动解除；管理员可对锁定中的账号直接解锁，解锁会同时清零失败次数，与到期自动解除等效；停用账号会立即拒绝其后续登录请求，不影响其已建立的会话在自然过期前继续有效；不能停用或取消当前登录账号的管理员身份，避免误操作把自己锁在后台外面；除唯一超级管理员 admin 外，管理员之间不能互相停用、启用、取消角色、重置密码或解锁，授予管理员权限也只有 admin 能做。
      </p>

      {createOpen && (
        <div
          className="dialog-mask is-open"
          onClick={(e) => {
            if (e.target === e.currentTarget) setCreateOpen(false);
          }}
        >
          <div className="dialog-panel">
            <div className="dialog-head">
              <h2 className="dialog-title">新建用户</h2>
              <button type="button" className="dialog-close" aria-label="关闭" onClick={() => setCreateOpen(false)}>
                ×
              </button>
            </div>
            <form onSubmit={handleCreateSubmit}>
              <div className="dialog-body">
                {createError && (
                  <div className="alert danger">
                    <span className="dot" />
                    <div>{createError}</div>
                  </div>
                )}
                <div className="form-field">
                  <label htmlFor="newUsername">用户名</label>
                  <input
                    id="newUsername"
                    type="text"
                    placeholder="例如 lucy"
                    autoFocus
                    disabled={createSubmitting}
                    value={newUsername}
                    onChange={(e) => setNewUsername(e.target.value)}
                  />
                </div>
                <div className="form-field">
                  <label htmlFor="newPassword">初始密码</label>
                  <input
                    id="newPassword"
                    type="text"
                    placeholder="至少 8 位"
                    disabled={createSubmitting}
                    value={newPassword}
                    onChange={(e) => setNewPassword(e.target.value)}
                  />
                </div>
                <div className="checkbox-row">
                  <input
                    type="checkbox"
                    id="newIsAdmin"
                    checked={newIsAdmin}
                    disabled={createSubmitting || !viewerIsSuperAdmin}
                    onChange={(e) => setNewIsAdmin(e.target.checked)}
                  />
                  <div className="checkbox-text">
                    <label className="checkbox-label" htmlFor="newIsAdmin">
                      设为管理员
                    </label>
                    <span className="checkbox-hint">
                      {viewerIsSuperAdmin ? "管理员可以访问这个后台控制台" : GRANT_ADMIN_HINT}
                    </span>
                  </div>
                </div>
                <div className="checkbox-row">
                  <input
                    type="checkbox"
                    id="newMustChange"
                    checked={newMustChange}
                    disabled={createSubmitting}
                    onChange={(e) => setNewMustChange(e.target.checked)}
                  />
                  <div className="checkbox-text">
                    <label className="checkbox-label" htmlFor="newMustChange">
                      要求首次登录时修改密码
                    </label>
                    <span className="checkbox-hint">开启后，该账号用初始密码登录会被要求先改密</span>
                  </div>
                </div>
              </div>
              <div className="dialog-foot">
                <button type="button" className="btn btn-secondary" disabled={createSubmitting} onClick={() => setCreateOpen(false)}>
                  取消
                </button>
                <button type="submit" className="btn btn-primary" disabled={!canCreate}>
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
            </form>
          </div>
        </div>
      )}

      {disableTarget && (
        <div
          className="dialog-mask is-open"
          onClick={(e) => {
            if (e.target === e.currentTarget) setDisableTarget(null);
          }}
        >
          <div className="dialog-panel">
            <div className="dialog-head">
              <h2 className="dialog-title">停用用户</h2>
              <button type="button" className="dialog-close" aria-label="关闭" onClick={() => setDisableTarget(null)}>
                ×
              </button>
            </div>
            <div className="dialog-body">
              <p>
                停用后 <span className="target-username">{disableTarget.username}</span>{" "}
                将无法登录，直到重新启用；该账号当前已建立的会话不会立即失效，会在自然过期前继续有效。
              </p>
            </div>
            <div className="dialog-foot">
              <button type="button" className="btn btn-secondary" disabled={disableSubmitting} onClick={() => setDisableTarget(null)}>
                取消
              </button>
              <button type="button" className="btn btn-danger" disabled={disableSubmitting} onClick={handleConfirmDisable}>
                {disableSubmitting ? (
                  <>
                    <span className="spinner" aria-hidden="true" />
                    停用中…
                  </>
                ) : (
                  "确认停用"
                )}
              </button>
            </div>
          </div>
        </div>
      )}

      {resetConfirmTarget && (
        <div
          className="dialog-mask is-open"
          onClick={(e) => {
            if (e.target === e.currentTarget) setResetConfirmTarget(null);
          }}
        >
          <div className="dialog-panel">
            <div className="dialog-head">
              <h2 className="dialog-title">重置密码</h2>
              <button type="button" className="dialog-close" aria-label="关闭" onClick={() => setResetConfirmTarget(null)}>
                ×
              </button>
            </div>
            <div className="dialog-body">
              <p>
                确定要为 <span className="target-username">{resetConfirmTarget.username}</span>{" "}
                重置密码吗？系统会生成一个新的随机密码，<strong>原密码立即失效</strong>，该账号下次登录会被要求先修改密码。
              </p>
            </div>
            <div className="dialog-foot">
              <button
                type="button"
                className="btn btn-secondary"
                disabled={resetSubmitting}
                onClick={() => setResetConfirmTarget(null)}
              >
                取消
              </button>
              <button type="button" className="btn btn-primary" disabled={resetSubmitting} onClick={handleConfirmReset}>
                {resetSubmitting ? (
                  <>
                    <span className="spinner" aria-hidden="true" />
                    重置中…
                  </>
                ) : (
                  "确认重置"
                )}
              </button>
            </div>
          </div>
        </div>
      )}

      {resetResult && (
        <div
          className="dialog-mask is-open"
          onClick={(e) => {
            if (e.target === e.currentTarget) setResetResult(null);
          }}
        >
          <div className="dialog-panel">
            <div className="dialog-head">
              <h2 className="dialog-title">已重置密码</h2>
              <button type="button" className="dialog-close" aria-label="关闭" onClick={() => setResetResult(null)}>
                ×
              </button>
            </div>
            <div className="dialog-body">
              <p>
                <span className="target-username">{resetResult.username}</span>{" "}
                的新密码如下，请立即安全地告知本人——这个密码只会展示这一次，关闭后无法再次查看。
              </p>
              <div className="generated-password">{resetResult.password}</div>
            </div>
            <div className="dialog-foot">
              <button type="button" className="btn btn-secondary" onClick={() => setResetResult(null)}>
                完成
              </button>
            </div>
          </div>
        </div>
      )}
    </div>
  );
}
