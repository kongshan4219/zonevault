import { useEffect, useRef, useState, type CSSProperties, type DragEvent } from "react";
import { useNavigate, useOutletContext } from "react-router-dom";
import { ApiError } from "../../api/client";
import { logout } from "../../api/auth";
import {
  batchDeleteFiles,
  batchMoveFiles,
  createFolder,
  deleteFile,
  downloadFile,
  listFiles,
  moveFile,
  setFilePublic,
  unsetFilePublic,
  type FileNode,
  type FolderRef,
} from "../../api/files";
import { listS3Buckets } from "../../api/s3";
import type { AuthOutletContext } from "../../App";
import ChangePasswordDialog from "../../components/ChangePasswordDialog";
import FailureMessages from "../../components/FailureMessages";
import { useUpload, type DirUploadNode, type UploadItem } from "./useUpload";

// 真实实现,对应 docs/slices/08-file-browser.md 确认过的设计和
// designs/zonevault/pages/file-browser.html 原型:目录导航、列表/网格视图、
// 新建文件夹、上传、下载、重命名/移动、删除。后端是占位实现(内存目录树,
// 不接触真实 zonefs 读写,见该文档 §3),这里的交互和状态管理已经是真实的
// HTTP 往返,不是原型里的纯客户端模拟。

type LoadState = "loading" | "loaded" | "error";
type ViewMode = "list" | "grid";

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

// docs/slices/20-file-list-pagination.md §3:顶部栏"每页/每批条数"下拉框的
// 固定档位,原型 all-files.html 确认过的一组值。
const PAGE_SIZE_OPTIONS = [10, 20, 50, 100, 200] as const;
const DEFAULT_PAGE_SIZE = 50;

// pagerWindow 和原型 all-files.html 的 pageWindow 是同一个思路:总页数不多
// 时全部列出,否则只保留首页、末页、当前页前后一页,中间用"…"占位。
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
  initialFolderId: string | null;
  initialBreadcrumb: FolderRef[];
  onChange: (folderId: string | null) => void;
}) {
  const [folderId, setFolderId] = useState<string | null>(initialFolderId);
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

// docs/slices/21-directory-upload.md §3:递归数一个目录节点下的叶子文件总数,
// 及其中已完成(done/instant)的数量——不单独存字段,每次渲染现算。
function countDirLeaf(node: DirUploadNode, uploads: UploadItem[]): { total: number; done: number } {
  if (node.type === "file") {
    const uploadKey = node.uploadKey;
    if (!uploadKey) return { total: 1, done: 0 };
    const item = uploads.find((u) => u.key === uploadKey);
    const done = !!item && (item.status === "done" || item.status === "instant");
    return { total: 1, done: done ? 1 : 0 };
  }
  let total = 0;
  let done = 0;
  node.children.forEach((c) => {
    const r = countDirLeaf(c, uploads);
    total += r.total;
    done += r.done;
  });
  return { total, done };
}

// 单个文件的上传行——普通多文件上传和目录树里的文件叶子节点共用同一套状态机
// 文案/进度条(docs/slices/21-directory-upload.md §3),重试都直接落到 retryUpload。
function UploadFileRow({ item, onRetry }: { item: UploadItem; onRetry: () => void }) {
  const pct = Math.min(100, Math.round((item.loaded / item.total) * 100));
  const statusClass =
    item.status === "hashing"
      ? " is-hashing"
      : item.status === "instant"
        ? " is-instant"
        : item.status === "writing"
          ? " is-writing"
          : item.status === "done"
            ? " is-done"
            : item.status === "error"
              ? " is-error"
              : item.status === "unknown"
                ? " is-unknown"
                : "";
  return (
    <div className={"upload-row" + statusClass}>
      <div className="upload-row-top">
        <span className="upload-row-name">{item.name}</span>
        <span className="upload-row-status">
          {item.status === "hashing" && "校验中…"}
          {item.status === "uploading" && `上传中… ${pct}%`}
          {item.status === "instant" && (
            <>
              秒传完成
              <span className="hint">内容与你之前传过的一致</span>
            </>
          )}
          {item.status === "writing" && "写入 zone 中…"}
          {item.status === "done" && "已完成"}
          {item.status === "error" && (item.errorMessage || "上传失败")}
          {item.status === "unknown" && (
            <>
              写入耗时较长
              <span className="hint">请稍后手动刷新查看是否已完成</span>
            </>
          )}
        </span>
      </div>
      <div className="upload-progress-track">
        <span className="upload-progress-bar" style={{ width: item.status === "uploading" ? `${pct}%` : undefined }}></span>
      </div>
      {item.status === "error" && (
        <button type="button" className="upload-row-retry" onClick={onRetry}>
          重试
        </button>
      )}
    </div>
  );
}

// 目录树里的一个节点:文件叶子复用 UploadFileRow(建目录还没轮到它时 file 已经
// 有、uploadKey 还没有,渲染成等待态);目录节点展示递归聚合的完成度,未失败时
// 整行可点击下钻,失败时整行标红并给出重试,不展示其内部结构
// (docs/slices/21-directory-upload.md §1 决策 2/§3)。
function DirUploadTreeNode({
  node,
  uploads,
  onRetryFile,
  onDrill,
  onRetryDir,
}: {
  node: DirUploadNode;
  uploads: UploadItem[];
  onRetryFile: (item: UploadItem) => void;
  onDrill: (node: DirUploadNode) => void;
  onRetryDir: (node: DirUploadNode) => void;
}) {
  if (node.type === "file") {
    const uploadKey = node.uploadKey;
    if (!uploadKey) {
      return (
        <div className="upload-row">
          <div className="upload-row-top">
            <span className="upload-row-name">{node.name}</span>
            <span className="upload-row-status">等待目录创建…</span>
          </div>
          <div className="upload-progress-track">
            <span className="upload-progress-bar"></span>
          </div>
        </div>
      );
    }
    const item = uploads.find((u) => u.key === uploadKey);
    if (!item) return null;
    return <UploadFileRow item={item} onRetry={() => onRetryFile(item)} />;
  }

  const isError = node.status === "error";
  const agg = countDirLeaf(node, uploads);
  const isDone = !isError && agg.total > 0 && agg.done === agg.total;
  const pct = isError ? 100 : agg.total > 0 ? Math.round((agg.done / agg.total) * 100) : 0;

  return (
    <div
      className={"upload-row is-dir" + (isError ? " is-error" : isDone ? " is-done" : "")}
      onClick={() => {
        if (!isError) onDrill(node);
      }}
    >
      <div className="upload-row-top">
        <span className="upload-row-name-dir">
          <FolderIcon />
          <span>{node.name}</span>
        </span>
        <span className="upload-row-status">
          {isError ? (
            node.errorMessage || "该目录下已存在同名文件或文件夹"
          ) : isDone ? (
            "已完成"
          ) : (
            <>
              {agg.done}/{agg.total} 项
              <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
                <polyline points="9 6 15 12 9 18"></polyline>
              </svg>
            </>
          )}
        </span>
      </div>
      <div className="upload-progress-track">
        <span className="upload-progress-bar" style={{ width: `${pct}%` }}></span>
      </div>
      {isError && (
        <button
          type="button"
          className="upload-row-retry"
          onClick={(e) => {
            e.stopPropagation();
            onRetryDir(node);
          }}
        >
          重试
        </button>
      )}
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
  const dirInputRef = useRef<HTMLInputElement>(null);

  const [breadcrumb, setBreadcrumb] = useState<FolderRef[]>([]);
  const currentFolderId = breadcrumb.length ? breadcrumb[breadcrumb.length - 1].id : null;

  const [items, setItems] = useState<FileNode[]>([]);
  const [loadState, setLoadState] = useState<LoadState>("loading");
  const [pageAlert, setPageAlert] = useState<{ kind: "success" | "warning" | "danger"; text: string } | null>(null);

  // docs/slices/25-s3-endpoint-and-buckets.md §3.4:桶根目录的删除/移动保护。
  // rootFileId -> 桶名称,加载失败按"没有任何桶根"处理(保护降级为不生效,
  // 不影响页面其它功能——底层 files 包本身仍然会拒绝真正命中的请求)。
  const [bucketRoots, setBucketRoots] = useState<Map<string, string>>(new Map());

  useEffect(() => {
    listS3Buckets()
      .then((buckets) => setBucketRoots(new Map(buckets.map((b) => [b.rootFileId, b.name]))))
      .catch(() => setBucketRoots(new Map()));
  }, []);

  function bucketBoundTooltip(id: string): string | undefined {
    const name = bucketRoots.get(id);
    return name ? `这是存储桶 “${name}” 绑定的目录，请先解绑后再删除/移动` : undefined;
  }

  // docs/slices/20-file-list-pagination.md:paged 关闭=无限滚动,打开=传统分页
  // (默认);两种模式共用 pageSize/page/total,只是渲染和加载方式不同。
  const [paged, setPaged] = useState(true);
  const [pageSize, setPageSize] = useState(DEFAULT_PAGE_SIZE);
  const [page, setPage] = useState(1);
  const [total, setTotal] = useState(0);
  const [loadingMore, setLoadingMore] = useState(false);

  const [dragActive, setDragActive] = useState(false);
  const dragCounter = useRef(0);

  const { uploads, startUploads, retryUpload, dirUploads, startDirectoryUpload, retryDirNode, dismissAll } = useUpload(
    currentFolderId,
    load,
  );
  // docs/slices/21-directory-upload.md §3:目录树的下钻导航——一个栈,栈顶是
  // 当前正在查看的目录节点;为空表示在顶层(和普通文件上传行混排展示)。
  const [drillStack, setDrillStack] = useState<DirUploadNode[]>([]);

  const [newFolderOpen, setNewFolderOpen] = useState(false);
  const [newFolderName, setNewFolderName] = useState("");
  const [newFolderError, setNewFolderError] = useState<string | null>(null);
  const [newFolderSubmitting, setNewFolderSubmitting] = useState(false);

  const [moveTarget, setMoveTarget] = useState<FileNode | null>(null);
  const [moveName, setMoveName] = useState("");
  const [moveTargetFolderId, setMoveTargetFolderId] = useState<string | null>(null);
  const [moveError, setMoveError] = useState<string | null>(null);
  const [moveSubmitting, setMoveSubmitting] = useState(false);

  const [deleteTarget, setDeleteTarget] = useState<FileNode | null>(null);
  const [deleteSubmitting, setDeleteSubmitting] = useState(false);

  // docs/slices/29-public-file-links.md §3.3:未公开/已公开两态共用一个弹窗,
  // phase 决定展示哪一半内容,confirm/loading 共用确认表单，success/revoking
  // 共用链接展示。
  type PublicDialogPhase = "confirm" | "loading" | "success" | "revoking";
  const [publicTarget, setPublicTarget] = useState<FileNode | null>(null);
  const [publicPhase, setPublicPhase] = useState<PublicDialogPhase>("confirm");
  const [publicError, setPublicError] = useState<string | null>(null);
  const [publicCopied, setPublicCopied] = useState(false);

  // docs/slices/22-batch-file-operations.md §3.1:不做跨页多选，选中集合只
  // 存 id，随时对着当前 items 解出名称/类型，不需要单独的快照结构。
  const [selectedIds, setSelectedIds] = useState<Set<string>>(new Set());
  const selectedItems = items.filter((it) => selectedIds.has(it.id));
  const selectionHasBucketRoot = selectedItems.some((it) => bucketRoots.has(it.id));

  const [batchMoveOpen, setBatchMoveOpen] = useState(false);
  const [batchMoveTargetFolderId, setBatchMoveTargetFolderId] = useState<string | null>(null);
  const [batchMoveError, setBatchMoveError] = useState<string | null>(null);
  const [batchMoveSubmitting, setBatchMoveSubmitting] = useState(false);

  const [batchDeleteOpen, setBatchDeleteOpen] = useState(false);
  const [batchDeleteSubmitting, setBatchDeleteSubmitting] = useState(false);

  // load 本身不碰 selectedIds——docs/slices/22-batch-file-operations.md §3.2
  // 要求"切目录/翻页/切每页条数/切分页模式"清空选中,但"单条目操作成功"只应该
  // 从选中集合里摘掉那一项,不能整体清空,而两类调用都会走到这个函数,所以清空
  // 逻辑放在各自的调用处(下面的 currentFolderId 副作用、handleTogglePaged、
  // handlePageSizeChange),不放在这里。
  function load(folderId: string | null, opts?: { pageSize?: number }) {
    const size = opts?.pageSize ?? pageSize;
    setLoadState("loading");
    setPage(1);
    listFiles(folderId, 1, size)
      .then((res) => {
        setItems(res.items);
        setTotal(res.total);
        setLoadState("loaded");
      })
      .catch(() => setLoadState("error"));
  }

  // loadMore 同时服务"无限滚动自动触发"和"加载更多"兜底按钮两条路径,
  // 自带 paged/loadingMore/已加载完毕 三重保护,调用方不用重复判断。
  function loadMore() {
    if (paged || loadingMore) return;
    if (items.length >= total) return;
    const nextPage = page + 1;
    setLoadingMore(true);
    listFiles(currentFolderId, nextPage, pageSize)
      .then((res) => {
        setItems((prev) => [...prev, ...res.items]);
        setTotal(res.total);
        setPage(nextPage);
      })
      .catch(() => setPageAlert({ kind: "danger", text: "加载更多失败，请重试。" }))
      .finally(() => setLoadingMore(false));
  }

  function goToPage(target: number) {
    const totalPages = Math.max(1, Math.ceil(total / pageSize));
    const clamped = Math.max(1, Math.min(target, totalPages));
    setLoadState("loading");
    setSelectedIds(new Set());
    listFiles(currentFolderId, clamped, pageSize)
      .then((res) => {
        setItems(res.items);
        setTotal(res.total);
        setPage(clamped);
        setLoadState("loaded");
      })
      .catch(() => setLoadState("error"));
  }

  function handleTogglePaged() {
    setPaged((v) => !v);
    setSelectedIds(new Set());
    load(currentFolderId);
  }

  function handlePageSizeChange(e: React.ChangeEvent<HTMLSelectElement>) {
    const next = Number(e.target.value);
    setPageSize(next);
    setSelectedIds(new Set());
    load(currentFolderId, { pageSize: next });
  }

  // loadMoreRef 让滚动监听器只需要注册一次(依赖数组为空),同时始终调用
  // 到最新一次渲染里闭包的 loadMore——避免因为分页状态变化频繁重新绑定
  // window 的 scroll 监听器。
  const loadMoreRef = useRef(loadMore);
  loadMoreRef.current = loadMore;

  useEffect(() => {
    setSelectedIds(new Set());
    load(currentFolderId);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [currentFolderId]);

  useEffect(() => {
    function onScroll() {
      const nearBottom = window.innerHeight + window.scrollY >= document.body.offsetHeight - 160;
      if (nearBottom) loadMoreRef.current();
    }
    window.addEventListener("scroll", onScroll);
    return () => window.removeEventListener("scroll", onScroll);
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
      const movedId = moveTarget.id;
      setMoveTarget(null);
      setSelectedIds((prev) => {
        if (!prev.has(movedId)) return prev;
        const next = new Set(prev);
        next.delete(movedId);
        return next;
      });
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
      const deletedId = deleteTarget.id;
      setDeleteTarget(null);
      setSelectedIds((prev) => {
        if (!prev.has(deletedId)) return prev;
        const next = new Set(prev);
        next.delete(deletedId);
        return next;
      });
      load(currentFolderId);
    } catch (err) {
      setDeleteTarget(null);
      setPageAlert({ kind: "danger", text: errorMessage(err) });
    } finally {
      setDeleteSubmitting(false);
    }
  }

  // ---- 公开链接(docs/slices/29-public-file-links.md) ----

  function updateItemPublicState(id: string, isPublic: boolean, publicUrl: string | null) {
    setItems((prev) => prev.map((it) => (it.id === id ? { ...it, isPublic, publicUrl } : it)));
  }

  function openPublicDialog(node: FileNode) {
    setPublicTarget(node);
    setPublicPhase(node.isPublic ? "success" : "confirm");
    setPublicError(null);
    setPublicCopied(false);
  }

  async function handleConfirmPublish() {
    if (!publicTarget) return;
    setPublicPhase("loading");
    setPublicError(null);
    try {
      const updated = await setFilePublic(publicTarget.id);
      updateItemPublicState(updated.id, true, updated.publicUrl);
      setPublicTarget(updated);
      setPublicPhase("success");
    } catch (err) {
      setPublicError(errorMessage(err));
      setPublicPhase("confirm");
    }
  }

  async function handleConfirmRevokePublic() {
    if (!publicTarget) return;
    setPublicPhase("revoking");
    setPublicError(null);
    try {
      await unsetFilePublic(publicTarget.id);
      updateItemPublicState(publicTarget.id, false, null);
      setPublicTarget(null);
    } catch (err) {
      setPublicError(errorMessage(err));
      setPublicPhase("success");
    }
  }

  // handleCopyPublicLink 和 S3 密钥页 CopyButton 同一套交互:点击后短暂显示
  // "已复制"再变回来,即使 Clipboard API 不可用也照样进入"已复制"态(降级
  // 时用户仍然能从选中的文本手动复制,不阻塞这个视觉反馈)。
  function handleCopyPublicLink() {
    if (!publicTarget?.publicUrl) return;
    const mark = () => {
      setPublicCopied(true);
      window.setTimeout(() => setPublicCopied(false), 1400);
    };
    if (navigator.clipboard && navigator.clipboard.writeText) {
      navigator.clipboard.writeText(publicTarget.publicUrl).then(mark, mark);
    } else {
      mark();
    }
  }

  // ---- 批量操作(docs/slices/22-batch-file-operations.md) ----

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

  function openBatchMoveDialog() {
    setBatchMoveTargetFolderId(currentFolderId);
    setBatchMoveError(null);
    setBatchMoveOpen(true);
  }

  async function handleConfirmBatchMove() {
    setBatchMoveSubmitting(true);
    setBatchMoveError(null);
    try {
      await batchMoveFiles({ ids: Array.from(selectedIds), parentId: batchMoveTargetFolderId });
      setBatchMoveOpen(false);
      setSelectedIds(new Set());
      load(currentFolderId);
    } catch (err) {
      setBatchMoveError(errorMessage(err));
    } finally {
      setBatchMoveSubmitting(false);
    }
  }

  async function handleConfirmBatchDelete() {
    setBatchDeleteSubmitting(true);
    try {
      await batchDeleteFiles(Array.from(selectedIds));
      setBatchDeleteOpen(false);
      setSelectedIds(new Set());
      load(currentFolderId);
    } catch (err) {
      setBatchDeleteOpen(false);
      setPageAlert({ kind: "danger", text: errorMessage(err) });
    } finally {
      setBatchDeleteSubmitting(false);
    }
  }

  // ---- 上传 ----
  // 状态机和轮询逻辑在 useUpload 里,这里只负责把文件从输入框/拖拽事件送进去。

  function handleFileInputChange(e: React.ChangeEvent<HTMLInputElement>) {
    if (e.target.files) startUploads(e.target.files);
    e.target.value = "";
  }

  function handleDirInputChange(e: React.ChangeEvent<HTMLInputElement>) {
    if (e.target.files) startDirectoryUpload(e.target.files);
    e.target.value = "";
  }

  function handleDismissAllUploads() {
    setDrillStack([]);
    dismissAll();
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
          <FailureMessages />
        </div>

        <div className="upload-menu">
          <button className="upload-cta" type="button" onClick={() => fileInputRef.current?.click()}>
            <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
              <path d="M12 16V4"></path>
              <polyline points="6 10 12 4 18 10"></polyline>
              <path d="M4 20h16"></path>
            </svg>
            上传
          </button>
          <div className="upload-dropdown" role="menu">
            <button className="menu-item" type="button" role="menuitem" onClick={() => fileInputRef.current?.click()}>
              <FileIcon />
              上传文件
            </button>
            <button className="menu-item" type="button" role="menuitem" onClick={() => dirInputRef.current?.click()}>
              <FolderIcon />
              上传目录
            </button>
          </div>
        </div>
        <input ref={fileInputRef} type="file" multiple style={{ display: "none" }} onChange={handleFileInputChange} />
        <input
          ref={dirInputRef}
          type="file"
          multiple
          style={{ display: "none" }}
          onChange={handleDirInputChange}
          {...({ webkitdirectory: "" } as Record<string, string>)}
        />

        <nav className="side-nav" aria-label="文件导航">
          <button type="button" className="side-nav-item is-active" onClick={goToRoot}>
            <FolderIcon />
            全部文件
          </button>
          <button type="button" className="side-nav-item" onClick={() => navigate("/trash")}>
            <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
              <polyline points="4 6 20 6"></polyline>
              <path d="M18 6l-1 14a2 2 0 0 1-2 2H9a2 2 0 0 1-2-2L6 6"></path>
              <path d="M9 6V4a2 2 0 0 1 2-2h2a2 2 0 0 1 2 2v2"></path>
            </svg>
            回收站
          </button>
          <div className="side-nav-group">
            <div className="side-nav-label">S3</div>
            <button type="button" className="side-nav-item" onClick={() => navigate("/s3-credentials")}>
              <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
                <circle cx="7.5" cy="15.5" r="4.5"></circle>
                <path d="M11 12l9-9"></path>
                <path d="M15 8l3 3"></path>
                <path d="M18 5l3 3"></path>
              </svg>
              访问密钥
            </button>
            <button type="button" className="side-nav-item" onClick={() => navigate("/s3-buckets")}>
              <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
                <path d="M5 8h14l-1.4 11.2a2 2 0 0 1-2 1.8H8.4a2 2 0 0 1-2-1.8L5 8z"></path>
                <path d="M8 8a4 4 0 0 1 8 0"></path>
              </svg>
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
          {selectedIds.size > 0 ? (
            <div className="selection-bar is-open">
              <button type="button" className="dialog-close" aria-label="退出多选" onClick={closeSelection}>
                ×
              </button>
              <span className="selection-count">已选择 {selectedIds.size} 项</span>
              <button type="button" className="selection-link" onClick={toggleSelectAll}>
                {selectedIds.size === items.length ? "取消全选" : "全选"}
              </button>
              <button type="button" className="btn btn-secondary" disabled title="批量下载功能开发中，请使用每行的下载按钮">
                <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
                  <path d="M12 3v12"></path>
                  <polyline points="7 10 12 15 17 10"></polyline>
                  <path d="M5 19h14"></path>
                </svg>
                下载
              </button>
              <button
                type="button"
                className="btn btn-secondary"
                disabled={selectionHasBucketRoot}
                title={selectionHasBucketRoot ? "选中项包含存储桶绑定的目录，请先解绑后再移动" : undefined}
                onClick={openBatchMoveDialog}
              >
                <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
                  <path d="M3 7a2 2 0 0 1 2-2h4l2 2h8a2 2 0 0 1 2 2v8a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2V7z"></path>
                  <polyline points="9.5 13.5 12 11 14.5 13.5"></polyline>
                  <line x1="12" y1="11" x2="12" y2="17"></line>
                </svg>
                移动
              </button>
              <button
                type="button"
                className="btn btn-danger"
                disabled={selectionHasBucketRoot}
                title={selectionHasBucketRoot ? "选中项包含存储桶绑定的目录，请先解绑后再删除" : undefined}
                onClick={() => setBatchDeleteOpen(true)}
              >
                <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
                  <polyline points="4 7 20 7"></polyline>
                  <path d="M6 7l1 13a2 2 0 0 0 2 2h6a2 2 0 0 0 2-2l1-13"></path>
                  <path d="M9 7V5a1 1 0 0 1 1-1h4a1 1 0 0 1 1 1v2"></path>
                  <line x1="10" y1="11" x2="10" y2="17"></line>
                  <line x1="14" y1="11" x2="14" y2="17"></line>
                </svg>
                删除
              </button>
            </div>
          ) : (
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
          )}

          <div className="top-row-spacer"></div>

          {selectedIds.size === 0 && (
            <button className="btn btn-secondary" type="button" onClick={openNewFolderDialog}>
              <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
                <path d={FOLDER_ICON_PATH}></path>
                <line x1="12" y1="10.5" x2="12" y2="14.5"></line>
                <line x1="10" y1="12.5" x2="14" y2="12.5"></line>
              </svg>
              新建文件夹
            </button>
          )}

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

          <div className="paging-control">
            <label className="switch">
              <input type="checkbox" className="switch-input" checked={paged} onChange={handleTogglePaged} />
              <span className="switch-track" aria-hidden="true"></span>
              <span className="switch-label">分页</span>
            </label>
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
                      <th>类型</th>
                      <th>大小</th>
                      <th>修改时间</th>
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
                            {it.type === "file" && (
                              <button
                                type="button"
                                className={"op-btn" + (it.isPublic ? " is-public" : "")}
                                onClick={() => openPublicDialog(it)}
                              >
                                {it.isPublic ? "已公开" : "公开"}
                              </button>
                            )}
                            <button
                              type="button"
                              className="op-btn"
                              disabled={bucketRoots.has(it.id)}
                              title={bucketBoundTooltip(it.id)}
                              onClick={() => openMoveDialog(it)}
                            >
                              重命名/移动
                            </button>
                            <button
                              type="button"
                              className="op-btn danger"
                              disabled={bucketRoots.has(it.id)}
                              title={bucketBoundTooltip(it.id)}
                              onClick={() => setDeleteTarget(it)}
                            >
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
                <div
                  key={it.id}
                  className={"grid-card" + (it.type === "folder" ? " is-folder" : "") + (selectedIds.has(it.id) ? " is-selected" : "")}
                >
                  <input
                    type="checkbox"
                    className="grid-check"
                    aria-label={`选择 ${it.name}`}
                    checked={selectedIds.has(it.id)}
                    onChange={() => toggleSelect(it.id)}
                  />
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
                    {it.type === "file" && (
                      <button
                        type="button"
                        className={"op-btn" + (it.isPublic ? " is-public" : "")}
                        onClick={() => openPublicDialog(it)}
                      >
                        {it.isPublic ? "已公开" : "公开"}
                      </button>
                    )}
                    <button
                      type="button"
                      className="op-btn"
                      disabled={bucketRoots.has(it.id)}
                      title={bucketBoundTooltip(it.id)}
                      onClick={() => openMoveDialog(it)}
                    >
                      重命名
                    </button>
                    <button
                      type="button"
                      className="op-btn danger"
                      disabled={bucketRoots.has(it.id)}
                      title={bucketBoundTooltip(it.id)}
                      onClick={() => setDeleteTarget(it)}
                    >
                      删除
                    </button>
                  </div>
                </div>
              ))}
            </div>
          )}

          {loadState === "loaded" && items.length > 0 && total > pageSize && (
            <div className="list-footer is-visible">
              {paged ? (
                <div className="pager">
                  <button type="button" className="pager-btn" disabled={page <= 1} onClick={() => goToPage(page - 1)}>
                    上一页
                  </button>
                  {pagerWindow(page, Math.max(1, Math.ceil(total / pageSize))).map((p, i) =>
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
                  <button
                    type="button"
                    className="pager-btn"
                    disabled={page >= Math.max(1, Math.ceil(total / pageSize))}
                    onClick={() => goToPage(page + 1)}
                  >
                    下一页
                  </button>
                  <span className="pager-summary">
                    第 {page} / {Math.max(1, Math.ceil(total / pageSize))} 页 · 共 {total} 项
                  </span>
                </div>
              ) : (
                <div className="infinite-status">
                  {loadingMore ? (
                    <>
                      <span className="spinner" aria-hidden="true" />
                      正在加载更多…
                    </>
                  ) : items.length >= total ? (
                    `已加载全部 ${total} 项`
                  ) : (
                    <>
                      向下滚动自动加载更多（已显示 {items.length} / {total} 项）
                      <button type="button" className="load-more-btn" onClick={loadMore}>
                        加载更多
                      </button>
                    </>
                  )}
                </div>
              )}
            </div>
          )}
        </div>
      </div>

      {(uploads.length > 0 || dirUploads.length > 0) && (
        <div className="upload-panel is-open">
          <div className="upload-panel-head">
            {drillStack.length === 0 ? (
              <>
                <span>上传</span>
                <span className="count">{uploads.filter((u) => !u.origin).length + dirUploads.length} 项</span>
              </>
            ) : (
              <button type="button" className="upload-panel-back" onClick={() => setDrillStack((s) => s.slice(0, -1))}>
                <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
                  <polyline points="15 6 9 12 15 18"></polyline>
                </svg>
                <span>{drillStack[drillStack.length - 1].name}</span>
              </button>
            )}
            <span className="spacer"></span>
            <button type="button" aria-label="关闭" onClick={handleDismissAllUploads}>
              ×
            </button>
          </div>
          <div className="upload-panel-body">
            {drillStack.length === 0 ? (
              <>
                {uploads
                  .filter((u) => !u.origin)
                  .map((u) => (
                    <UploadFileRow key={u.key} item={u} onRetry={() => retryUpload(u)} />
                  ))}
                {dirUploads.map((n) => (
                  <DirUploadTreeNode
                    key={n.key}
                    node={n}
                    uploads={uploads}
                    onRetryFile={retryUpload}
                    onDrill={(node) => setDrillStack((s) => [...s, node])}
                    onRetryDir={(node) => retryDirNode(node, node)}
                  />
                ))}
              </>
            ) : (
              drillStack[drillStack.length - 1].children.map((c) => (
                <DirUploadTreeNode
                  key={c.key}
                  node={c}
                  uploads={uploads}
                  onRetryFile={retryUpload}
                  onDrill={(node) => setDrillStack((s) => [...s, node])}
                  onRetryDir={(node) => retryDirNode(drillStack[0], node)}
                />
              ))
            )}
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
                <p style={{ color: "var(--danger)" }}>这是一个文件夹，其中的所有文件和子文件夹都会一并移入回收站。</p>
              )}
              <p style={{ color: "var(--text-muted)", fontSize: 12.5 }}>删除后会移入回收站，可在回收站找回或彻底删除。</p>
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

      {publicTarget && (
        <div
          className="dialog-mask is-open"
          onClick={(e) => {
            if (e.target === e.currentTarget && publicPhase !== "loading" && publicPhase !== "revoking") setPublicTarget(null);
          }}
        >
          <div className="dialog-panel">
            <div className="dialog-head">
              <h2 className="dialog-title">{publicPhase === "success" || publicPhase === "revoking" ? "公开链接" : "公开这个文件"}</h2>
              <button
                type="button"
                className="dialog-close"
                aria-label="关闭"
                disabled={publicPhase === "loading" || publicPhase === "revoking"}
                onClick={() => setPublicTarget(null)}
              >
                ×
              </button>
            </div>
            <div className="dialog-body">
              {publicError && (
                <div className="alert danger">
                  <span className="dot" />
                  <div>{publicError}</div>
                </div>
              )}
              {(publicPhase === "confirm" || publicPhase === "loading") && (
                <p>
                  公开后，任何拿到链接的人都可以直接查看/下载 <span className="target-path">{publicTarget.name}</span>
                  ，不需要登录 ZoneVault。适合把图片当图床贴到别处使用。
                </p>
              )}
              {(publicPhase === "success" || publicPhase === "revoking") && (
                <>
                  <div className="alert warning">
                    <span className="dot" />
                    <div>
                      <strong>这个文件现在任何人都能通过下面的链接直接查看</strong>，不需要登录。取消公开后链接立即失效。
                    </div>
                  </div>
                  <div className="credential-row">
                    <label>公开链接</label>
                    <div className="credential-value-box">
                      <span className="mono">{publicTarget.publicUrl}</span>
                      <button type="button" className={"copy-btn" + (publicCopied ? " is-copied" : "")} onClick={handleCopyPublicLink}>
                        {publicCopied ? "已复制" : "复制"}
                      </button>
                    </div>
                  </div>
                </>
              )}
            </div>
            <div className="dialog-foot">
              {(publicPhase === "confirm" || publicPhase === "loading") && (
                <>
                  <button type="button" className="btn btn-secondary" disabled={publicPhase === "loading"} onClick={() => setPublicTarget(null)}>
                    取消
                  </button>
                  <button type="button" className="btn btn-primary" disabled={publicPhase === "loading"} onClick={handleConfirmPublish}>
                    {publicPhase === "loading" ? (
                      <>
                        <span className="spinner" aria-hidden="true" />
                        生成中…
                      </>
                    ) : (
                      "生成链接"
                    )}
                  </button>
                </>
              )}
              {(publicPhase === "success" || publicPhase === "revoking") && (
                <>
                  <button type="button" className="btn btn-danger" disabled={publicPhase === "revoking"} onClick={handleConfirmRevokePublic}>
                    {publicPhase === "revoking" ? (
                      <>
                        <span className="spinner" aria-hidden="true" />
                        取消中…
                      </>
                    ) : (
                      "取消公开"
                    )}
                  </button>
                  <button type="button" className="btn btn-secondary" disabled={publicPhase === "revoking"} onClick={() => setPublicTarget(null)}>
                    关闭
                  </button>
                </>
              )}
            </div>
          </div>
        </div>
      )}

      {batchMoveOpen && (
        <div
          className="dialog-mask is-open"
          onClick={(e) => {
            if (e.target === e.currentTarget && !batchMoveSubmitting) setBatchMoveOpen(false);
          }}
        >
          <div className="dialog-panel">
            <div className="dialog-head">
              <h2 className="dialog-title">批量移动</h2>
              <button type="button" className="dialog-close" aria-label="关闭" disabled={batchMoveSubmitting} onClick={() => setBatchMoveOpen(false)}>
                ×
              </button>
            </div>
            <div className="dialog-body">
              <p>
                将选中的 <b>{selectedItems.length}</b> 项移动到：
              </p>
              <div className="selection-chip-list">
                {selectedItems.map((it) => (
                  <span key={it.id} className="selection-chip">
                    {it.type === "folder" ? <FolderIcon /> : <FileIcon />}
                    {it.name}
                  </span>
                ))}
              </div>
              <div className="form-field">
                <label>移动到</label>
                <FolderPicker initialFolderId={currentFolderId} initialBreadcrumb={breadcrumb} onChange={setBatchMoveTargetFolderId} />
              </div>
              {batchMoveError && (
                <div className="alert danger">
                  <span className="dot" />
                  <div>{batchMoveError}</div>
                </div>
              )}
            </div>
            <div className="dialog-foot">
              <button type="button" className="btn btn-secondary" disabled={batchMoveSubmitting} onClick={() => setBatchMoveOpen(false)}>
                取消
              </button>
              <button type="button" className="btn btn-primary" disabled={batchMoveSubmitting} onClick={handleConfirmBatchMove}>
                {batchMoveSubmitting ? (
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

      {batchDeleteOpen && (
        <div
          className="dialog-mask is-open"
          onClick={(e) => {
            if (e.target === e.currentTarget && !batchDeleteSubmitting) setBatchDeleteOpen(false);
          }}
        >
          <div className="dialog-panel">
            <div className="dialog-head">
              <h2 className="dialog-title">批量删除</h2>
              <button type="button" className="dialog-close" aria-label="关闭" disabled={batchDeleteSubmitting} onClick={() => setBatchDeleteOpen(false)}>
                ×
              </button>
            </div>
            <div className="dialog-body">
              <p>
                确定要删除选中的 <b>{selectedItems.length}</b> 项吗？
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
                <p style={{ color: "var(--danger)" }}>其中包含非空文件夹，里面的所有文件和子文件夹都会一并移入回收站。</p>
              )}
              <p style={{ color: "var(--text-muted)", fontSize: 12.5 }}>删除后会移入回收站，可在回收站找回或彻底删除。</p>
            </div>
            <div className="dialog-foot">
              <button type="button" className="btn btn-secondary" disabled={batchDeleteSubmitting} onClick={() => setBatchDeleteOpen(false)}>
                取消
              </button>
              <button type="button" className="btn btn-danger" disabled={batchDeleteSubmitting} onClick={handleConfirmBatchDelete}>
                {batchDeleteSubmitting ? (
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
