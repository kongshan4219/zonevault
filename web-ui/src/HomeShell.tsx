import { useEffect, useRef, useState, type CSSProperties, type DragEvent } from "react";
import { useNavigate, useOutletContext } from "react-router-dom";
import {
  ApiError,
  createFolder,
  deleteFile,
  downloadFile,
  listFiles,
  logout,
  moveFile,
  uploadFile,
  uploadLanded,
  type FileNode,
  type FolderRef,
} from "./api";
import type { AuthOutletContext } from "./App";
import ChangePasswordDialog from "./ChangePasswordDialog";

// 真实实现,对应 docs/slices/08-file-browser.md 确认过的设计和
// designs/zonevault/pages/file-browser.html 原型:目录导航、列表/网格视图、
// 新建文件夹、上传、下载、重命名/移动、删除。后端是占位实现(内存目录树,
// 不接触真实 zonefs 读写,见该文档 §3),这里的交互和状态管理已经是真实的
// HTTP 往返,不是原型里的纯客户端模拟。

type LoadState = "loading" | "loaded" | "error";
type ViewMode = "list" | "grid";

// 状态里 "hashing"(前端算 sha256,尚未传字节)和 "instant"(命中免传快速
// 路径,秒传完成)对应 docs/slices/09-upload-cache.md §3.6 的状态机;"writing"
// (缓存已收到,worker 正在写 zone)和 "unknown"(写入耗时过长,轮询放弃但不当
// 作失败)是 docs/slices/16-defer-file-commit.md 新增的——上传接口只回显参数,
// 文件行要等 worker 异步写完 zone 才出现,前端不能再在拿到响应的那一刻就报
// "已完成"。
interface UploadItem {
  key: string;
  name: string;
  loaded: number;
  total: number;
  status: "hashing" | "uploading" | "instant" | "writing" | "done" | "error" | "unknown";
  errorMessage?: string;
  file: File;
  targetFolderId: number | null;
}

// 上传成功进入 "writing" 后没有任务状态接口可查,只能轮询目标目录的列表看
// 文件名是否出现;单次轮询间隔 1.2s、最多 150 次(约 3 分钟)——超过这个时长
// 大概率是写入本身很慢或任务被静默丢弃(docs/DEPLOYMENT.md §2),不再当作
// 前端能处理的错误,只是提示用户自行刷新确认。
const UPLOAD_POLL_INTERVAL_MS = 1200;
const UPLOAD_POLL_MAX_ATTEMPTS = 150;

function avatarInitial(username: string): string {
  const first = Array.from(username.trim())[0] ?? "?";
  return first.toUpperCase();
}

function errorMessage(err: unknown): string {
  return err instanceof ApiError && err.message ? err.message : "操作失败，请稍后重试";
}

function formatBytes(n: number): string {
  const units = ["字节", "KiB", "MiB", "GiB", "TiB"];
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

function pad2(n: number): string {
  return String(n).padStart(2, "0");
}

function formatDateTime(iso: string): string {
  const d = new Date(iso);
  return `${d.getFullYear()}-${pad2(d.getMonth() + 1)}-${pad2(d.getDate())} ${pad2(d.getHours())}:${pad2(d.getMinutes())}`;
}

function extLabel(name: string): string {
  const i = name.lastIndexOf(".");
  return i < 0 ? "文件" : name.slice(i + 1).toUpperCase();
}

const FOLDER_ICON_PATH = "M3 7a2 2 0 0 1 2-2h4l2 2h8a2 2 0 0 1 2 2v8a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2V7z";

function FolderIcon() {
  return (
    <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
      <path d={FOLDER_ICON_PATH}></path>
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

// FolderPicker 是移动/重命名弹窗里的迷你目录导航器:只用已确认的
// GET /api/v1/files 逐级拉取子目录,不需要一个"列出全部目录"的新接口。
function FolderPicker({
  initialFolderId,
  initialBreadcrumb,
  onChange,
}: {
  initialFolderId: number | null;
  initialBreadcrumb: FolderRef[];
  onChange: (folderId: number | null) => void;
}) {
  const [folderId, setFolderId] = useState<number | null>(initialFolderId);
  const [crumb, setCrumb] = useState<FolderRef[]>(initialBreadcrumb);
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

export default function HomeShell() {
  const { username, isAdmin, onLoggedOut } = useOutletContext<AuthOutletContext>();
  const navigate = useNavigate();
  const [menuOpen, setMenuOpen] = useState(false);
  const [changePasswordOpen, setChangePasswordOpen] = useState(false);
  const [loggingOut, setLoggingOut] = useState(false);
  const [logoutError, setLogoutError] = useState<string | null>(null);
  const [viewMode, setViewMode] = useState<ViewMode>("list");
  const menuRef = useRef<HTMLDivElement>(null);
  const fileInputRef = useRef<HTMLInputElement>(null);

  const [breadcrumb, setBreadcrumb] = useState<FolderRef[]>([]);
  const currentFolderId = breadcrumb.length ? breadcrumb[breadcrumb.length - 1].id : null;
  const currentFolderIdRef = useRef(currentFolderId);
  useEffect(() => {
    currentFolderIdRef.current = currentFolderId;
  }, [currentFolderId]);

  const [items, setItems] = useState<FileNode[]>([]);
  const [loadState, setLoadState] = useState<LoadState>("loading");
  const [pageAlert, setPageAlert] = useState<{ kind: "success" | "warning" | "danger"; text: string } | null>(null);

  const [dragActive, setDragActive] = useState(false);
  const dragCounter = useRef(0);

  const [uploads, setUploads] = useState<UploadItem[]>([]);
  const pollTimers = useRef<Map<string, number>>(new Map());

  useEffect(() => {
    const timers = pollTimers.current;
    return () => {
      timers.forEach((timer) => window.clearTimeout(timer));
      timers.clear();
    };
  }, []);

  const [newFolderOpen, setNewFolderOpen] = useState(false);
  const [newFolderName, setNewFolderName] = useState("");
  const [newFolderError, setNewFolderError] = useState<string | null>(null);
  const [newFolderSubmitting, setNewFolderSubmitting] = useState(false);

  const [moveTarget, setMoveTarget] = useState<FileNode | null>(null);
  const [moveName, setMoveName] = useState("");
  const [moveTargetFolderId, setMoveTargetFolderId] = useState<number | null>(null);
  const [moveError, setMoveError] = useState<string | null>(null);
  const [moveSubmitting, setMoveSubmitting] = useState(false);

  const [deleteTarget, setDeleteTarget] = useState<FileNode | null>(null);
  const [deleteSubmitting, setDeleteSubmitting] = useState(false);

  function load(folderId: number | null) {
    setLoadState("loading");
    listFiles(folderId)
      .then((res) => {
        setItems(res.items);
        setLoadState("loaded");
      })
      .catch(() => setLoadState("error"));
  }

  useEffect(() => {
    load(currentFolderId);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [currentFolderId]);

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

  function goToRoot() {
    setBreadcrumb([]);
  }

  function goToBreadcrumbIndex(index: number) {
    setBreadcrumb((b) => b.slice(0, index + 1));
  }

  function openFolder(node: FileNode) {
    setBreadcrumb((b) => [...b, { id: node.id, name: node.name, parentId: currentFolderId }]);
  }

  // ---- 新建文件夹 ----

  function openNewFolderDialog() {
    setNewFolderName("");
    setNewFolderError(null);
    setNewFolderOpen(true);
  }

  async function handleConfirmNewFolder() {
    if (newFolderName.trim() === "") {
      setNewFolderError("文件夹名称不能为空");
      return;
    }
    setNewFolderSubmitting(true);
    setNewFolderError(null);
    try {
      await createFolder(currentFolderId, newFolderName);
      setNewFolderOpen(false);
      load(currentFolderId);
    } catch (err) {
      setNewFolderError(errorMessage(err));
    } finally {
      setNewFolderSubmitting(false);
    }
  }

  // ---- 移动 / 重命名 ----

  function openMoveDialog(node: FileNode) {
    setMoveTarget(node);
    setMoveName(node.name);
    setMoveTargetFolderId(currentFolderId);
    setMoveError(null);
  }

  async function handleConfirmMove() {
    if (!moveTarget) return;
    if (moveName.trim() === "") {
      setMoveError("名称不能为空");
      return;
    }
    setMoveSubmitting(true);
    setMoveError(null);
    try {
      await moveFile(moveTarget.id, { name: moveName, parentId: moveTargetFolderId });
      setMoveTarget(null);
      load(currentFolderId);
    } catch (err) {
      setMoveError(errorMessage(err));
    } finally {
      setMoveSubmitting(false);
    }
  }

  // ---- 下载 ----
  // docs/slices/16-defer-file-commit.md:文件节点只有在真正写完 zone 之后才
  // 会出现在列表里,不再有"内容还在写入存储中"的中间态需要本地拦截。

  function handleDownload(node: FileNode) {
    downloadFile(node.id);
  }

  // ---- 删除 ----

  async function handleConfirmDelete() {
    if (!deleteTarget) return;
    setDeleteSubmitting(true);
    try {
      await deleteFile(deleteTarget.id);
      setDeleteTarget(null);
      load(currentFolderId);
    } catch (err) {
      setDeleteTarget(null);
      setPageAlert({ kind: "danger", text: errorMessage(err) });
    } finally {
      setDeleteSubmitting(false);
    }
  }

  // ---- 上传 ----

  function startUploads(files: FileList | File[]) {
    const list = Array.from(files);
    if (list.length === 0) return;
    const targetFolderId = currentFolderId;
    list.forEach((file) => {
      const key = `${Date.now()}-${Math.random().toString(36).slice(2)}`;
      setUploads((u) => [...u, { key, name: file.name, loaded: 0, total: file.size || 1, status: "hashing", file, targetFolderId }]);
      runUpload(key, file, targetFolderId);
    });
  }

  function runUpload(key: string, file: File, targetFolderId: number | null) {
    setUploads((u) => u.map((it) => (it.key === key ? { ...it, status: "hashing", errorMessage: undefined, loaded: 0 } : it)));
    uploadFile(targetFolderId, file, {
      onHashing: () => {
        setUploads((u) => u.map((it) => (it.key === key ? { ...it, status: "hashing" } : it)));
      },
      onInstant: () => {
        setUploads((u) => u.map((it) => (it.key === key ? { ...it, status: "instant", loaded: it.total } : it)));
      },
      onProgress: (loaded, total) => {
        setUploads((u) => u.map((it) => (it.key === key ? { ...it, status: "uploading", loaded, total } : it)));
      },
    })
      .then((accepted) => {
        setUploads((u) => u.map((it) => (it.key === key ? { ...it, status: "writing", loaded: it.total } : it)));
        pollUploadLanding(key, targetFolderId, accepted.name, 0);
      })
      .catch((err) => {
        setUploads((u) => u.map((it) => (it.key === key ? { ...it, status: "error", errorMessage: errorMessage(err) } : it)));
      });
  }

  // ---- 上传第二阶段:等 worker 把内容真正写进 zone ----
  // 缓存收到字节只是排上了队(docs/slices/16-defer-file-commit.md);这里轮询
  // 目标目录直到文件名出现,再刷新文件树并把这一项标记为完成。

  function finishUploadPoll(key: string, targetFolderId: number | null) {
    pollTimers.current.delete(key);
    setUploads((u) => u.map((it) => (it.key === key ? { ...it, status: "done", loaded: it.total } : it)));
    if (currentFolderIdRef.current === targetFolderId) load(targetFolderId);
    window.setTimeout(() => {
      setUploads((u) => u.filter((it) => it.key !== key));
    }, 1800);
  }

  function pollUploadLanding(key: string, targetFolderId: number | null, name: string, attempt: number) {
    uploadLanded(targetFolderId, name)
      .then((landed) => {
        if (landed) {
          finishUploadPoll(key, targetFolderId);
          return;
        }
        scheduleNextUploadPoll(key, targetFolderId, name, attempt);
      })
      .catch(() => {
        scheduleNextUploadPoll(key, targetFolderId, name, attempt);
      });
  }

  function scheduleNextUploadPoll(key: string, targetFolderId: number | null, name: string, attempt: number) {
    if (attempt + 1 >= UPLOAD_POLL_MAX_ATTEMPTS) {
      pollTimers.current.delete(key);
      setUploads((u) => u.map((it) => (it.key === key ? { ...it, status: "unknown" } : it)));
      return;
    }
    const timer = window.setTimeout(() => {
      pollUploadLanding(key, targetFolderId, name, attempt + 1);
    }, UPLOAD_POLL_INTERVAL_MS);
    pollTimers.current.set(key, timer);
  }

  function handleFileInputChange(e: React.ChangeEvent<HTMLInputElement>) {
    if (e.target.files) startUploads(e.target.files);
    e.target.value = "";
  }

  function handleDragEnter(e: DragEvent<HTMLDivElement>) {
    e.preventDefault();
    dragCounter.current += 1;
    setDragActive(true);
  }
  function handleDragOver(e: DragEvent<HTMLDivElement>) {
    e.preventDefault();
  }
  function handleDragLeave(e: DragEvent<HTMLDivElement>) {
    e.preventDefault();
    dragCounter.current = Math.max(0, dragCounter.current - 1);
    if (dragCounter.current === 0) setDragActive(false);
  }
  function handleDrop(e: DragEvent<HTMLDivElement>) {
    e.preventDefault();
    dragCounter.current = 0;
    setDragActive(false);
    if (e.dataTransfer.files) startUploads(e.dataTransfer.files);
  }

  const initial = avatarInitial(username);

  return (
    <div className="shell">
      <aside className="sidebar">
        <div className="sidebar-brand">
          <div className="mark">Z</div>
          <div className="name">ZoneVault</div>
        </div>

        <button className="upload-cta" type="button" onClick={() => fileInputRef.current?.click()}>
          <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
            <path d="M12 16V4"></path>
            <polyline points="6 10 12 4 18 10"></polyline>
            <path d="M4 20h16"></path>
          </svg>
          上传
        </button>
        <input ref={fileInputRef} type="file" multiple style={{ display: "none" }} onChange={handleFileInputChange} />

        <nav className="side-nav" aria-label="文件导航">
          <button type="button" className="side-nav-item is-active" onClick={goToRoot}>
            <FolderIcon />
            全部文件
          </button>
          <button type="button" className="side-nav-item" disabled title="将在后续切片开放">
            <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
              <circle cx="12" cy="12" r="9"></circle>
              <polyline points="12 7 12 12 16 14"></polyline>
            </svg>
            最近使用
            <span className="badge">即将开放</span>
          </button>
          <button type="button" className="side-nav-item" disabled title="将在后续切片开放">
            <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
              <polygon points="12 3 14.6 8.9 21 9.6 16.2 13.9 17.6 20.2 12 16.9 6.4 20.2 7.8 13.9 3 9.6 9.4 8.9 12 3"></polygon>
            </svg>
            收藏
            <span className="badge">即将开放</span>
          </button>
          <button type="button" className="side-nav-item" disabled title="将在后续切片开放">
            <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
              <polyline points="4 6 20 6"></polyline>
              <path d="M18 6l-1 14a2 2 0 0 1-2 2H9a2 2 0 0 1-2-2L6 6"></path>
              <path d="M9 6V4a2 2 0 0 1 2-2h2a2 2 0 0 1 2 2v2"></path>
            </svg>
            回收站
            <span className="badge">即将开放</span>
          </button>
        </nav>

        <div className="storage-meter">
          <div className="storage-bar">
            <i style={{ "--pct": "0%" } as CSSProperties} />
          </div>
          <div className="storage-text">存储用量统计 · 即将开放</div>
        </div>
      </aside>

      <div className="main">
        <header className="top-row">
          <div className="breadcrumb">
            <FolderIcon />
            <button type="button" className={"crumb" + (breadcrumb.length === 0 ? " is-current" : "")} onClick={goToRoot}>
              全部文件
            </button>
            {breadcrumb.map((c, i) => (
              <span key={c.id}>
                <span className="crumb-sep">/</span>
                <button
                  type="button"
                  className={"crumb" + (i === breadcrumb.length - 1 ? " is-current" : "")}
                  onClick={() => goToBreadcrumbIndex(i)}
                >
                  {c.name}
                </button>
              </span>
            ))}
          </div>

          <div className="top-row-spacer"></div>

          <button className="btn btn-secondary" type="button" onClick={openNewFolderDialog}>
            <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
              <path d={FOLDER_ICON_PATH}></path>
              <line x1="12" y1="10.5" x2="12" y2="14.5"></line>
              <line x1="10" y1="12.5" x2="14" y2="12.5"></line>
            </svg>
            新建文件夹
          </button>

          <div className="view-toggle" role="group" aria-label="视图切换">
            <button
              type="button"
              className={viewMode === "list" ? "is-active" : undefined}
              title="列表视图"
              aria-pressed={viewMode === "list"}
              onClick={() => setViewMode("list")}
            >
              <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
                <line x1="8" y1="6" x2="21" y2="6"></line>
                <line x1="8" y1="12" x2="21" y2="12"></line>
                <line x1="8" y1="18" x2="21" y2="18"></line>
                <line x1="3" y1="6" x2="3.01" y2="6"></line>
                <line x1="3" y1="12" x2="3.01" y2="12"></line>
                <line x1="3" y1="18" x2="3.01" y2="18"></line>
              </svg>
            </button>
            <button
              type="button"
              className={viewMode === "grid" ? "is-active" : undefined}
              title="网格视图"
              aria-pressed={viewMode === "grid"}
              onClick={() => setViewMode("grid")}
            >
              <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
                <rect x="3" y="3" width="7" height="7"></rect>
                <rect x="14" y="3" width="7" height="7"></rect>
                <rect x="14" y="14" width="7" height="7"></rect>
                <rect x="3" y="14" width="7" height="7"></rect>
              </svg>
            </button>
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
        </header>

        {(pageAlert || logoutError) && (
          <div id="alertSlot">
            <div className={"alert " + (logoutError ? "danger" : pageAlert!.kind)}>
              <span className="dot" />
              <div>{logoutError ?? pageAlert!.text}</div>
            </div>
          </div>
        )}

        <div className="content" onDragEnter={handleDragEnter} onDragOver={handleDragOver} onDragLeave={handleDragLeave} onDrop={handleDrop}>
          <div className={"drag-overlay" + (dragActive ? " is-active" : "")}>松开鼠标，上传到当前目录</div>

          {loadState === "loading" && (
            <div className="table-loading" style={{ flex: "1 1 auto" }}>
              <span className="spinner" aria-hidden="true" />
              <p>正在加载文件列表…</p>
            </div>
          )}

          {loadState === "error" && (
            <div className="table-error" style={{ flex: "1 1 auto" }}>
              <div className="alert danger">
                <span className="dot" />
                <div>文件列表加载失败，请检查网络后重试。</div>
              </div>
              <button type="button" className="btn btn-secondary" onClick={() => load(currentFolderId)}>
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
                  <path d="M3 8v-1a2 2 0 0 1 2-2h4l2 2h8a2 2 0 0 1 2 2v9a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2V8z"></path>
                </svg>
              </div>
              <h3>这个文件夹还没有文件</h3>
              <p>将文件拖拽到此处，或点击左侧“上传”按钮开始添加。</p>
            </div>
          )}

          {loadState === "loaded" && items.length > 0 && viewMode === "list" && (
            <div className="panel-card">
              <div className="data-table-wrap">
                <table className="data-table">
                  <thead>
                    <tr>
                      <th>名称</th>
                      <th>类型</th>
                      <th>大小</th>
                      <th>修改时间</th>
                      <th className="align-right">操作</th>
                    </tr>
                  </thead>
                  <tbody>
                    {items.map((it) => (
                      <tr key={it.id}>
                        <td>
                          {it.type === "folder" ? (
                            <button type="button" className="entry-name is-folder" onClick={() => openFolder(it)}>
                              <FolderIcon />
                              <span>{it.name}</span>
                            </button>
                          ) : (
                            <span className="entry-name">
                              <FileIcon />
                              <span>{it.name}</span>
                            </span>
                          )}
                        </td>
                        <td>
                          {it.type === "folder" ? (
                            <span className="tag tag-accent">文件夹</span>
                          ) : (
                            <span className="tag tag-neutral">{extLabel(it.name)}</span>
                          )}
                        </td>
                        <td className="muted-cell">{it.type === "folder" ? "—" : formatBytes(it.sizeBytes)}</td>
                        <td className="muted-cell">{formatDateTime(it.modifiedAt)}</td>
                        <td className="align-right">
                          <div className="row-ops">
                            {it.type === "file" && (
                              <button type="button" className="op-btn" onClick={() => handleDownload(it)}>
                                下载
                              </button>
                            )}
                            <button type="button" className="op-btn" onClick={() => openMoveDialog(it)}>
                              重命名/移动
                            </button>
                            <button type="button" className="op-btn danger" onClick={() => setDeleteTarget(it)}>
                              删除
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

          {loadState === "loaded" && items.length > 0 && viewMode === "grid" && (
            <div className="grid-wrap">
              {items.map((it) => (
                <div key={it.id} className={"grid-card" + (it.type === "folder" ? " is-folder" : "")}>
                  <div className="grid-icon">{it.type === "folder" ? <FolderIcon /> : <FileIcon />}</div>
                  {it.type === "folder" ? (
                    <button type="button" className="grid-name" onClick={() => openFolder(it)}>
                      {it.name}
                    </button>
                  ) : (
                    <div className="grid-name">{it.name}</div>
                  )}
                  <div className="grid-meta">{it.type === "folder" ? "文件夹" : formatBytes(it.sizeBytes)}</div>
                  <div className="row-ops">
                    {it.type === "file" && (
                      <button type="button" className="op-btn" onClick={() => handleDownload(it)}>
                        下载
                      </button>
                    )}
                    <button type="button" className="op-btn" onClick={() => openMoveDialog(it)}>
                      重命名
                    </button>
                    <button type="button" className="op-btn danger" onClick={() => setDeleteTarget(it)}>
                      删除
                    </button>
                  </div>
                </div>
              ))}
            </div>
          )}
        </div>
      </div>

      {uploads.length > 0 && (
        <div className="upload-panel is-open">
          <div className="upload-panel-head">
            <span>上传</span>
            <span className="count">{uploads.length} 项</span>
            <span className="spacer"></span>
            <button
              type="button"
              aria-label="关闭"
              onClick={() => {
                pollTimers.current.forEach((timer) => window.clearTimeout(timer));
                pollTimers.current.clear();
                setUploads([]);
              }}
            >
              ×
            </button>
          </div>
          <div className="upload-panel-body">
            {uploads.map((u) => {
              const pct = Math.min(100, Math.round((u.loaded / u.total) * 100));
              const statusClass =
                u.status === "hashing"
                  ? " is-hashing"
                  : u.status === "instant"
                    ? " is-instant"
                    : u.status === "writing"
                      ? " is-writing"
                      : u.status === "done"
                        ? " is-done"
                        : u.status === "error"
                          ? " is-error"
                          : u.status === "unknown"
                            ? " is-unknown"
                            : "";
              return (
                <div key={u.key} className={"upload-row" + statusClass}>
                  <div className="upload-row-top">
                    <span className="upload-row-name">{u.name}</span>
                    <span className="upload-row-status">
                      {u.status === "hashing" && "校验中…"}
                      {u.status === "uploading" && `上传中… ${pct}%`}
                      {u.status === "instant" && (
                        <>
                          秒传完成
                          <span className="hint">内容与你之前传过的一致</span>
                        </>
                      )}
                      {u.status === "writing" && "写入 zone 中…"}
                      {u.status === "done" && "已完成"}
                      {u.status === "error" && (u.errorMessage || "上传失败")}
                      {u.status === "unknown" && (
                        <>
                          写入耗时较长
                          <span className="hint">请稍后手动刷新查看是否已完成</span>
                        </>
                      )}
                    </span>
                  </div>
                  <div className="upload-progress-track">
                    <span className="upload-progress-bar" style={{ width: u.status === "uploading" ? `${pct}%` : undefined }}></span>
                  </div>
                  {u.status === "error" && (
                    <button type="button" className="upload-row-retry" onClick={() => runUpload(u.key, u.file, u.targetFolderId)}>
                      重试
                    </button>
                  )}
                </div>
              );
            })}
          </div>
        </div>
      )}

      {changePasswordOpen && <ChangePasswordDialog onClose={() => setChangePasswordOpen(false)} />}

      {newFolderOpen && (
        <div
          className="dialog-mask is-open"
          onClick={(e) => {
            if (e.target === e.currentTarget && !newFolderSubmitting) setNewFolderOpen(false);
          }}
        >
          <div className="dialog-panel">
            <div className="dialog-head">
              <h2 className="dialog-title">新建文件夹</h2>
              <button type="button" className="dialog-close" aria-label="关闭" disabled={newFolderSubmitting} onClick={() => setNewFolderOpen(false)}>
                ×
              </button>
            </div>
            <div className="dialog-body">
              <div className="form-field">
                <label htmlFor="newFolderNameInput">文件夹名称</label>
                <input
                  id="newFolderNameInput"
                  type="text"
                  placeholder="例如 项目文档"
                  autoFocus
                  disabled={newFolderSubmitting}
                  value={newFolderName}
                  onChange={(e) => setNewFolderName(e.target.value)}
                />
              </div>
              {newFolderError && (
                <div className="alert danger">
                  <span className="dot" />
                  <div>{newFolderError}</div>
                </div>
              )}
            </div>
            <div className="dialog-foot">
              <button type="button" className="btn btn-secondary" disabled={newFolderSubmitting} onClick={() => setNewFolderOpen(false)}>
                取消
              </button>
              <button type="button" className="btn btn-primary" disabled={newFolderSubmitting} onClick={handleConfirmNewFolder}>
                {newFolderSubmitting ? (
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

      {moveTarget && (
        <div
          className="dialog-mask is-open"
          onClick={(e) => {
            if (e.target === e.currentTarget && !moveSubmitting) setMoveTarget(null);
          }}
        >
          <div className="dialog-panel">
            <div className="dialog-head">
              <h2 className="dialog-title">移动 / 重命名</h2>
              <button type="button" className="dialog-close" aria-label="关闭" disabled={moveSubmitting} onClick={() => setMoveTarget(null)}>
                ×
              </button>
            </div>
            <div className="dialog-body">
              <p>
                当前位置：
                <span className="target-path">
                  /{[...breadcrumb.map((c) => c.name), moveTarget.name].join("/")}
                </span>
              </p>
              <div className="form-field">
                <label htmlFor="moveNameInput">新名称</label>
                <input
                  id="moveNameInput"
                  type="text"
                  disabled={moveSubmitting}
                  value={moveName}
                  onChange={(e) => setMoveName(e.target.value)}
                />
              </div>
              <div className="form-field">
                <label>移动到</label>
                <FolderPicker initialFolderId={currentFolderId} initialBreadcrumb={breadcrumb} onChange={setMoveTargetFolderId} />
              </div>
              {moveError && (
                <div className="alert danger">
                  <span className="dot" />
                  <div>{moveError}</div>
                </div>
              )}
            </div>
            <div className="dialog-foot">
              <button type="button" className="btn btn-secondary" disabled={moveSubmitting} onClick={() => setMoveTarget(null)}>
                取消
              </button>
              <button type="button" className="btn btn-primary" disabled={moveSubmitting} onClick={handleConfirmMove}>
                {moveSubmitting ? (
                  <>
                    <span className="spinner" aria-hidden="true" />
                    移动中…
                  </>
                ) : (
                  "确认移动"
                )}
              </button>
            </div>
          </div>
        </div>
      )}

      {deleteTarget && (
        <div
          className="dialog-mask is-open"
          onClick={(e) => {
            if (e.target === e.currentTarget && !deleteSubmitting) setDeleteTarget(null);
          }}
        >
          <div className="dialog-panel">
            <div className="dialog-head">
              <h2 className="dialog-title">删除</h2>
              <button type="button" className="dialog-close" aria-label="关闭" disabled={deleteSubmitting} onClick={() => setDeleteTarget(null)}>
                ×
              </button>
            </div>
            <div className="dialog-body">
              <p>
                确定要删除 <span className="target-path">{deleteTarget.name}</span> 吗？
              </p>
              {deleteTarget.type === "folder" && (
                <p style={{ color: "var(--danger)" }}>这是一个文件夹，其中的所有文件和子文件夹都会被一并删除。</p>
              )}
            </div>
            <div className="dialog-foot">
              <button type="button" className="btn btn-secondary" disabled={deleteSubmitting} onClick={() => setDeleteTarget(null)}>
                取消
              </button>
              <button type="button" className="btn btn-danger" disabled={deleteSubmitting} onClick={handleConfirmDelete}>
                {deleteSubmitting ? (
                  <>
                    <span className="spinner" aria-hidden="true" />
                    删除中…
                  </>
                ) : (
                  "确认删除"
                )}
              </button>
            </div>
          </div>
        </div>
      )}
    </div>
  );
}
