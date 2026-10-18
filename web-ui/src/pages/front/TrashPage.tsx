import { useEffect, useState } from "react";
import { useOutletContext } from "react-router-dom";
import { ApiError } from "../../api/client";
import { logout } from "../../api/auth";
import { emptyTrash, listTrash, purgeFiles, restoreFiles, type TrashEntry } from "../../api/files";
import type { AuthOutletContext } from "../../App";
import FrontSidebar from "./FrontSidebar";

// 真实实现,对应 docs/slices/23-recycle-bin.md 确认过的设计和
// designs/zonevault/pages/front/trash.html 原型。侧栏外壳和 HomeShell 等其它
// 前台页面共用 FrontSidebar.tsx。

type LoadState = "loading" | "loaded" | "error";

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

const PAGE_SIZE_OPTIONS = [10, 20, 50, 100, 200] as const;
const DEFAULT_PAGE_SIZE = 20;

function pagerWindow(current: number, total: number): (number | "…")[] {
  if (total <= 7) return Array.from({ length: total }, (_, i) => i + 1);
  const set = new Set<number>([1, total, current - 1, current, current + 1]);
  const sorted = Array.from(set)
    .filter((n) => n >= 1 && n <= total)
    .sort((a, b) => a - b);
  const result: (number | "…")[] = [];
  for (let i = 0; i < sorted.length; i++) {
    if (i > 0 && sorted[i] - sorted[i - 1] > 1) result.push("…");
    result.push(sorted[i]);
  }
  return result;
}

function FolderIcon() {
  return (
    <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
      <path d="M3 7a2 2 0 0 1 2-2h4l2 2h8a2 2 0 0 1 2 2v8a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2V7z"></path>
    </svg>
  );
}

function FileIcon() {
  return (
    <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
      <path d="M14 3H7a2 2 0 0 0-2 2v14a2 2 0 0 0 2 2h10a2 2 0 0 0 2-2V8z"></path>
      <polyline points="14 3 14 8 19 8"></polyline>
    </svg>
  );
}

export default function TrashPage() {
  const { onLoggedOut } = useOutletContext<AuthOutletContext>();
  const [loggingOut, setLoggingOut] = useState(false);
  const [logoutError, setLogoutError] = useState<string | null>(null);

  const [items, setItems] = useState<TrashEntry[]>([]);
  const [loadState, setLoadState] = useState<LoadState>("loading");
  const [pageAlert, setPageAlert] = useState<{ kind: "success" | "warning" | "danger"; text: string } | null>(null);

  const [pageSize, setPageSize] = useState(DEFAULT_PAGE_SIZE);
  const [page, setPage] = useState(1);
  const [total, setTotal] = useState(0);

  const [selectedIds, setSelectedIds] = useState<Set<string>>(new Set());
  const selectedItems = items.filter((it) => selectedIds.has(it.id));

  const [purgeTarget, setPurgeTarget] = useState<TrashEntry | null>(null);
  const [purgeSubmitting, setPurgeSubmitting] = useState(false);
  const [batchPurgeOpen, setBatchPurgeOpen] = useState(false);
  const [batchPurgeSubmitting, setBatchPurgeSubmitting] = useState(false);
  const [emptyTrashOpen, setEmptyTrashOpen] = useState(false);
  const [emptyTrashSubmitting, setEmptyTrashSubmitting] = useState(false);
  const [restoreSubmittingId, setRestoreSubmittingId] = useState<string | null>(null);
  const [batchRestoreSubmitting, setBatchRestoreSubmitting] = useState(false);

  function load(targetPage?: number, targetPageSize?: number) {
    const p = targetPage ?? page;
    const size = targetPageSize ?? pageSize;
    setLoadState("loading");
    listTrash(p, size)
      .then((res) => {
        setItems(res.items);
        setTotal(res.total);
        setPage(p);
        setLoadState("loaded");
      })
      .catch(() => setLoadState("error"));
  }

  useEffect(() => {
    load(1, pageSize);
    // eslint-disable-next-line react-hooks/exhaustive-deps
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

  function goToPage(target: number) {
    const totalPages = Math.max(1, Math.ceil(total / pageSize));
    const clamped = Math.max(1, Math.min(target, totalPages));
    setSelectedIds(new Set());
    load(clamped, pageSize);
  }

  function handlePageSizeChange(e: React.ChangeEvent<HTMLSelectElement>) {
    const next = Number(e.target.value);
    setPageSize(next);
    setSelectedIds(new Set());
    load(1, next);
  }

  function toggleSelect(id: string) {
    setSelectedIds((prev) => {
      const next = new Set(prev);
      if (next.has(id)) next.delete(id);
      else next.add(id);
      return next;
    });
  }

  function toggleSelectAll() {
    setSelectedIds((prev) => (prev.size === items.length ? new Set() : new Set(items.map((it) => it.id))));
  }

  function closeSelection() {
    setSelectedIds(new Set());
  }

  // ---- 还原:不弹确认框,成功后用页面内提示条告知(和 all-files.html/
  // trash.html 原型已确认的交互一致)----

  async function handleRestoreOne(entry: TrashEntry) {
    setRestoreSubmittingId(entry.id);
    try {
      await restoreFiles([entry.id]);
      setSelectedIds((prev) => {
        if (!prev.has(entry.id)) return prev;
        const next = new Set(prev);
        next.delete(entry.id);
        return next;
      });
      setPageAlert({ kind: "success", text: `已将 ${entry.name} 还原到原位置。` });
      load();
    } catch (err) {
      setPageAlert({ kind: "danger", text: errorMessage(err) });
    } finally {
      setRestoreSubmittingId(null);
    }
  }

  async function handleRestoreSelected() {
    const ids = Array.from(selectedIds);
    setBatchRestoreSubmitting(true);
    try {
      await restoreFiles(ids);
      setPageAlert({ kind: "success", text: `已将 ${ids.length} 项还原到原位置。` });
      setSelectedIds(new Set());
      load();
    } catch (err) {
      setPageAlert({ kind: "danger", text: errorMessage(err) });
    } finally {
      setBatchRestoreSubmitting(false);
    }
  }

  // ---- 彻底删除 ----

  async function handleConfirmPurge() {
    if (!purgeTarget) return;
    setPurgeSubmitting(true);
    try {
      await purgeFiles([purgeTarget.id]);
      const purgedId = purgeTarget.id;
      setPurgeTarget(null);
      setSelectedIds((prev) => {
        if (!prev.has(purgedId)) return prev;
        const next = new Set(prev);
        next.delete(purgedId);
        return next;
      });
      setPageAlert({ kind: "success", text: "已彻底删除该项，无法再找回。" });
      load();
    } catch (err) {
      setPurgeTarget(null);
      setPageAlert({ kind: "danger", text: errorMessage(err) });
    } finally {
      setPurgeSubmitting(false);
    }
  }

  async function handleConfirmBatchPurge() {
    const ids = Array.from(selectedIds);
    setBatchPurgeSubmitting(true);
    try {
      await purgeFiles(ids);
      setBatchPurgeOpen(false);
      setSelectedIds(new Set());
      setPageAlert({ kind: "success", text: `已彻底删除选中的 ${ids.length} 项，无法再找回。` });
      load();
    } catch (err) {
      setBatchPurgeOpen(false);
      setPageAlert({ kind: "danger", text: errorMessage(err) });
    } finally {
      setBatchPurgeSubmitting(false);
    }
  }

  async function handleConfirmEmptyTrash() {
    const count = total;
    setEmptyTrashSubmitting(true);
    try {
      await emptyTrash();
      setEmptyTrashOpen(false);
      setSelectedIds(new Set());
      setPageAlert({ kind: "success", text: `已清空回收站，共彻底删除 ${count} 项。` });
      load(1, pageSize);
    } catch (err) {
      setEmptyTrashOpen(false);
      setPageAlert({ kind: "danger", text: errorMessage(err) });
    } finally {
      setEmptyTrashSubmitting(false);
    }
  }

  const totalPages = Math.max(1, Math.ceil(total / pageSize));

  return (
    <div className="shell">
      <FrontSidebar
        loggingOut={loggingOut}
        onLogout={handleLogout}
        uploadArea={
          <button className="upload-cta" type="button" disabled title="回收站内不能上传，请先返回“全部文件”">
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
          {selectedIds.size > 0 ? (
            <div className="selection-bar is-open">
              <button type="button" className="dialog-close" aria-label="退出多选" onClick={closeSelection}>
                ×
              </button>
              <span className="selection-count">已选择 {selectedIds.size} 项</span>
              <button type="button" className="selection-link" onClick={toggleSelectAll}>
                {selectedIds.size === items.length ? "取消全选" : "全选"}
              </button>
              <button type="button" className="btn btn-secondary" disabled={batchRestoreSubmitting} onClick={handleRestoreSelected}>
                {batchRestoreSubmitting ? (
                  <>
                    <span className="spinner" aria-hidden="true" />
                    还原中…
                  </>
                ) : (
                  "还原"
                )}
              </button>
              <button type="button" className="btn btn-danger" onClick={() => setBatchPurgeOpen(true)}>
                彻底删除
              </button>
            </div>
          ) : (
            <div className="breadcrumb">
              <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
                <polyline points="4 6 20 6"></polyline>
                <path d="M18 6l-1 14a2 2 0 0 1-2 2H9a2 2 0 0 1-2-2L6 6"></path>
                <path d="M9 6V4a2 2 0 0 1 2-2h2a2 2 0 0 1 2 2v2"></path>
              </svg>
              <span>回收站</span>
              <span className="tag tag-neutral">共 {total} 项</span>
            </div>
          )}

          <div className="top-row-spacer"></div>

          <button type="button" className="btn btn-danger" disabled={total === 0} onClick={() => setEmptyTrashOpen(true)}>
            清空回收站
          </button>

          <div className="paging-control">
            <select
              className="page-size-select"
              aria-label="每页条数"
              title="每页条数"
              value={pageSize}
              onChange={handlePageSizeChange}
            >
              {PAGE_SIZE_OPTIONS.map((n) => (
                <option key={n} value={n}>
                  {n} 条/页
                </option>
              ))}
            </select>
          </div>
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
              <p>正在加载回收站…</p>
            </div>
          )}

          {loadState === "error" && (
            <div className="table-error" style={{ flex: "1 1 auto" }}>
              <div className="alert danger">
                <span className="dot" />
                <div>回收站加载失败，请检查网络后重试。</div>
              </div>
              <button type="button" className="btn btn-secondary" onClick={() => load()}>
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
                <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.5" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
                  <polyline points="4 6 20 6"></polyline>
                  <path d="M18 6l-1 14a2 2 0 0 1-2 2H9a2 2 0 0 1-2-2L6 6"></path>
                  <path d="M9 6V4a2 2 0 0 1 2-2h2a2 2 0 0 1 2 2v2"></path>
                </svg>
              </div>
              <h3>回收站是空的</h3>
              <p>被删除的文件和文件夹会出现在这里，可以随时还原，也可以彻底删除。</p>
            </div>
          )}

          {loadState === "loaded" && items.length > 0 && (
            <div className="panel-card table-card">
              <div className="data-table-wrap">
                <table className="data-table">
                  <thead>
                    <tr>
                      <th className="col-check">
                        <input
                          type="checkbox"
                          className="row-check"
                          aria-label="全选"
                          checked={items.length > 0 && selectedIds.size === items.length}
                          ref={(el) => {
                            if (el) el.indeterminate = selectedIds.size > 0 && selectedIds.size < items.length;
                          }}
                          onChange={toggleSelectAll}
                        />
                      </th>
                      <th>名称</th>
                      <th>原路径</th>
                      <th>删除时间</th>
                      <th className="align-right">操作</th>
                    </tr>
                  </thead>
                  <tbody>
                    {items.map((it) => (
                      <tr key={it.id} className={selectedIds.has(it.id) ? "is-selected" : undefined}>
                        <td className="col-check">
                          <input
                            type="checkbox"
                            className="row-check"
                            aria-label={`选择 ${it.name}`}
                            checked={selectedIds.has(it.id)}
                            onChange={() => toggleSelect(it.id)}
                          />
                        </td>
                        <td>
                          <span className={"entry-name" + (it.type === "folder" ? " is-folder" : "")}>
                            {it.type === "folder" ? <FolderIcon /> : <FileIcon />}
                            <span>{it.name}</span>
                          </span>
                        </td>
                        <td className="muted-cell mono">{it.parentPath}</td>
                        <td className="muted-cell mono">{formatDateTime(it.deletedAt)}</td>
                        <td className="align-right">
                          <div className="row-ops">
                            <button
                              type="button"
                              className="op-btn"
                              disabled={restoreSubmittingId === it.id}
                              onClick={() => handleRestoreOne(it)}
                            >
                              {restoreSubmittingId === it.id ? "还原中…" : "还原"}
                            </button>
                            <button type="button" className="op-btn danger" onClick={() => setPurgeTarget(it)}>
                              彻底删除
                            </button>
                          </div>
                        </td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            </div>
          )}

          {loadState === "loaded" && items.length > 0 && total > pageSize && (
            <div className="list-footer is-visible">
              <div className="pager">
                <button type="button" className="pager-btn" disabled={page <= 1} onClick={() => goToPage(page - 1)}>
                  上一页
                </button>
                {pagerWindow(page, totalPages).map((p, i) =>
                  p === "…" ? (
                    <span key={`ellipsis-${i}`} className="pager-ellipsis">
                      …
                    </span>
                  ) : (
                    <button
                      key={p}
                      type="button"
                      className={"pager-btn" + (p === page ? " is-active" : "")}
                      disabled={p === page}
                      onClick={() => goToPage(p)}
                    >
                      {p}
                    </button>
                  ),
                )}
                <button type="button" className="pager-btn" disabled={page >= totalPages} onClick={() => goToPage(page + 1)}>
                  下一页
                </button>
                <span className="pager-summary">
                  第 {page} / {totalPages} 页 · 共 {total} 项
                </span>
              </div>
            </div>
          )}
        </div>
      </div>

      {purgeTarget && (
        <div
          className="dialog-mask is-open"
          onClick={(e) => {
            if (e.target === e.currentTarget && !purgeSubmitting) setPurgeTarget(null);
          }}
        >
          <div className="dialog-panel">
            <div className="dialog-head">
              <h2 className="dialog-title">彻底删除</h2>
              <button type="button" className="dialog-close" aria-label="关闭" disabled={purgeSubmitting} onClick={() => setPurgeTarget(null)}>
                ×
              </button>
            </div>
            <div className="dialog-body">
              <p>
                确定要彻底删除 <span className="target-path">{purgeTarget.name}</span> 吗？
              </p>
              {purgeTarget.type === "folder" && (
                <p style={{ color: "var(--danger)" }}>这是一个文件夹，其中的所有内容也会一并被彻底删除。</p>
              )}
              <p style={{ color: "var(--danger)", fontWeight: 600 }}>此操作无法撤销，删除后将无法通过回收站找回。</p>
            </div>
            <div className="dialog-foot">
              <button type="button" className="btn btn-secondary" disabled={purgeSubmitting} onClick={() => setPurgeTarget(null)}>
                取消
              </button>
              <button type="button" className="btn btn-danger" disabled={purgeSubmitting} onClick={handleConfirmPurge}>
                {purgeSubmitting ? (
                  <>
                    <span className="spinner" aria-hidden="true" />
                    删除中…
                  </>
                ) : (
                  "彻底删除"
                )}
              </button>
            </div>
          </div>
        </div>
      )}

      {batchPurgeOpen && (
        <div
          className="dialog-mask is-open"
          onClick={(e) => {
            if (e.target === e.currentTarget && !batchPurgeSubmitting) setBatchPurgeOpen(false);
          }}
        >
          <div className="dialog-panel">
            <div className="dialog-head">
              <h2 className="dialog-title">批量彻底删除</h2>
              <button
                type="button"
                className="dialog-close"
                aria-label="关闭"
                disabled={batchPurgeSubmitting}
                onClick={() => setBatchPurgeOpen(false)}
              >
                ×
              </button>
            </div>
            <div className="dialog-body">
              <p>
                确定要彻底删除选中的 <b>{selectedItems.length}</b> 项吗？
              </p>
              <div className="selection-chip-list">
                {selectedItems.map((it) => (
                  <span key={it.id} className="selection-chip">
                    {it.type === "folder" ? <FolderIcon /> : <FileIcon />}
                    {it.name}
                  </span>
                ))}
              </div>
              {selectedItems.some((it) => it.type === "folder") && (
                <p style={{ color: "var(--danger)" }}>其中包含文件夹，里面的所有内容也会一并被彻底删除。</p>
              )}
              <p style={{ color: "var(--danger)", fontWeight: 600 }}>此操作无法撤销，删除后将无法通过回收站找回。</p>
            </div>
            <div className="dialog-foot">
              <button
                type="button"
                className="btn btn-secondary"
                disabled={batchPurgeSubmitting}
                onClick={() => setBatchPurgeOpen(false)}
              >
                取消
              </button>
              <button type="button" className="btn btn-danger" disabled={batchPurgeSubmitting} onClick={handleConfirmBatchPurge}>
                {batchPurgeSubmitting ? (
                  <>
                    <span className="spinner" aria-hidden="true" />
                    删除中…
                  </>
                ) : (
                  "彻底删除"
                )}
              </button>
            </div>
          </div>
        </div>
      )}

      {emptyTrashOpen && (
        <div
          className="dialog-mask is-open"
          onClick={(e) => {
            if (e.target === e.currentTarget && !emptyTrashSubmitting) setEmptyTrashOpen(false);
          }}
        >
          <div className="dialog-panel">
            <div className="dialog-head">
              <h2 className="dialog-title">清空回收站</h2>
              <button
                type="button"
                className="dialog-close"
                aria-label="关闭"
                disabled={emptyTrashSubmitting}
                onClick={() => setEmptyTrashOpen(false)}
              >
                ×
              </button>
            </div>
            <div className="dialog-body">
              <p>
                回收站内全部 <b>{total}</b> 项将被彻底删除。
              </p>
              <p style={{ color: "var(--danger)", fontWeight: 600 }}>此操作无法撤销，清空后将无法找回。</p>
            </div>
            <div className="dialog-foot">
              <button
                type="button"
                className="btn btn-secondary"
                disabled={emptyTrashSubmitting}
                onClick={() => setEmptyTrashOpen(false)}
              >
                取消
              </button>
              <button type="button" className="btn btn-danger" disabled={emptyTrashSubmitting} onClick={handleConfirmEmptyTrash}>
                {emptyTrashSubmitting ? (
                  <>
                    <span className="spinner" aria-hidden="true" />
                    清空中…
                  </>
                ) : (
                  "清空回收站"
                )}
              </button>
            </div>
          </div>
        </div>
      )}
    </div>
  );
}
