import { copyText } from "../../lib/clipboard";
import { useEffect, useRef, useState, type DragEvent } from "react";
import { useLocation, useNavigate, useOutletContext } from "react-router-dom";
import { ApiError } from "../../api/client";
import { logout } from "../../api/auth";
import {
  batchDeleteFiles,
  batchMoveFiles,
  checkPreviewAvailable,
  createFolder,
  deleteFile,
  downloadFile,
  fetchPreviewText,
  listFiles,
  moveFile,
  previewContentUrl,
  previewKindOf,
  PREVIEW_MAX_TEXT_BYTES,
  getFileLocation,
  setFileShare,
  unsetFileShare,
  type FileNode,
  type FileSortBy,
  type FileSortDir,
  type FileTypeFilter,
  type FolderRef,
  type GlobalSearchResult,
  type PreviewKind,
} from "../../api/files";
import { listS3Buckets } from "../../api/s3";
import type { AuthOutletContext } from "../../App";
import FrontSidebar from "./FrontSidebar";
import { useUpload, type DirUploadNode, type UploadItem } from "./useUpload";
import { useArchiveDownload } from "./useArchiveDownload";
import ArchiveDownloadDialog from "./ArchiveDownloadDialog";
import GlobalSearchBox from "./GlobalSearchBox";
import GlobalSearchResults from "./GlobalSearchResults";
import { directoryURL, positivePage, readNavigationState, rootDirectory, searchPageSize, searchURL, type NavigationState, type SearchContext } from "./searchNavigation";
import "./global-search.css";

// 真实实现,对应 docs/slices/08-file-browser.md 确认过的设计和
// designs/zonevault/pages/front/all-files.html 原型:目录导航、列表/网格视图、
// 新建文件夹、上传、下载、重命名/移动、删除。文件元数据由后端持久化，
// 上传经缓存和后台 zone 写入完成后发布文件节点，下载读取真实内容；
// 当前发布边界见 docs/slices/16-defer-file-commit.md。

type LoadState = "loading" | "loaded" | "error";
type ViewMode = "list" | "grid";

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
// docs/slices/42-file-list-search-sort-filter.md:放大镜图标,搜索框和"无匹配
// 结果"空态共用。
const SEARCH_ICON_PATHS = (
  <>
    <circle cx="10.5" cy="10.5" r="6.5"></circle>
    <line x1="20" y1="20" x2="15.3" y2="15.3"></line>
  </>
);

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

// 预览弹层(切片 35)音频态用的图标——图片/视频/PDF 预览时直接展示真实
// 内容,不需要占位图标,只有音频用图标+文件名+原生 <audio> 控件的卡片布局。
function AudioIcon() {
  return (
    <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
      <path d="M9 18V5l12-2v13"></path>
      <circle cx="6" cy="18" r="3"></circle>
      <circle cx="18" cy="16" r="3"></circle>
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
    let active = true;
    setLoadState("loading");
    listFiles(folderId)
      .then((res) => {
        if (!active) return;
        setFolders(res.items.filter((it) => it.type === "folder"));
        setLoadState("loaded");
      })
      .catch(() => { if (active) setLoadState("error"); });
    onChange(folderId);
    return () => { active = false; };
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
  const { onLoggedOut } = useOutletContext<AuthOutletContext>();
  const [loggingOut, setLoggingOut] = useState(false);
  const [logoutError, setLogoutError] = useState<string | null>(null);
  const [viewMode, setViewMode] = useState<ViewMode>("list");
  const fileInputRef = useRef<HTMLInputElement>(null);
  const dirInputRef = useRef<HTMLInputElement>(null);

  const [breadcrumb, setBreadcrumb] = useState<FolderRef[]>([]);
  const location = useLocation();
  const navigate = useNavigate();
  const routeParams = new URLSearchParams(location.search);
  const isSearch = routeParams.get("view") === "search";
  const committedQuery = (routeParams.get("q") ?? "").trim();
  const resultPage = positivePage(routeParams.get("page"));
  const resultPageSize = searchPageSize(routeParams.get("pageSize"));
  const currentFolderId = isSearch ? null : routeParams.get("folder") || null;
  const navigationState = readNavigationState(location.state);
  const searchContext = navigationState.searchContext;
  const resultScroll = useRef(0);
  const locationRequest = useRef(0);
  const [locating, setLocating] = useState(false);
  const [locationFailure, setLocationFailure] = useState<{ item: GlobalSearchResult; q: string; missing: boolean } | null>(null);
  const directoryActive = useRef(!isSearch);
  directoryActive.current = !isSearch;

  const [items, setItems] = useState<FileNode[]>([]);
  const [loadState, setLoadState] = useState<LoadState>("loading");
  const [pageAlert, setPageAlert] = useState<{ kind: "success" | "warning" | "danger"; text: string } | null>(null);

  // docs/slices/25-s3-endpoint-and-buckets.md §3.4:桶根目录的删除/移动保护。
  // rootFileId -> 桶名称,加载失败按"没有任何桶根"处理(保护降级为不生效,
  // 不影响页面其它功能——底层 files 包本身仍然会拒绝真正命中的请求)。
  const [bucketRoots, setBucketRoots] = useState<Map<string, string>>(new Map());
  // 桶根的完整虚拟路径,只给"删除"用来判断子孙保护(见下面 nestedBucketRoot
  // ——后端 files.Delete 会拒绝子树里任何一个是桶根的删除,不只是节点自己,
  // 这里按路径前缀补上同等的前端判断,和 bucketRoots 的 id 精确匹配互补,不
  // 取代它)。移动/分享后端只检查节点自己是不是桶根(内容随父目录一起搬走
  // 不影响桶绑定的 file id),不需要这份按路径的子孙判断。
  const [bucketRootPaths, setBucketRootPaths] = useState<{ name: string; path: string }[]>([]);

  useEffect(() => {
    listS3Buckets()
      .then((buckets) => {
        setBucketRoots(new Map(buckets.map((b) => [b.rootFileId, b.name])));
        setBucketRootPaths(buckets.map((b) => ({ name: b.name, path: b.rootPath })));
      })
      .catch(() => {
        setBucketRoots(new Map());
        setBucketRootPaths([]);
      });
  }, []);

  function bucketBoundTooltip(id: string): string | undefined {
    const name = bucketRoots.get(id);
    return name ? `这是存储桶 “${name}” 绑定的目录，请先解绑后再移动` : undefined;
  }

  // docs/slices/34-folder-share-links.md §1.6/§3.1:桶根目录不支持单独分享
  // ——公开访问已经有切片 31 的桶公开读，复用同一份 bucketRoots 判断，只是
  // 提示文案换成分享场景自己的说法。
  function shareBucketBoundTooltip(id: string): string | undefined {
    const name = bucketRoots.get(id);
    return name ? `这是存储桶 “${name}” 绑定的目录，不支持单独分享，可以在“存储桶”里开启桶的公开读` : undefined;
  }

  // it 在当前目录(breadcrumb)下的完整虚拟路径,和后端 files.fullPathOf 同一套
  // "/段/段" 记法。
  function folderPath(it: FileNode): string {
    const base = breadcrumb.map((c) => c.name).join("/");
    return base ? `/${base}/${it.name}` : `/${it.name}`;
  }

  // it 是文件夹且路径上真包含(不含自己)某个桶根时返回那个桶,否则 undefined。
  // 按路径前缀匹配,拼接时带上分隔符再比较,避免"/Photos"误判成"/PhotosOld"的
  // 前缀。
  function nestedBucketRoot(it: FileNode): { name: string; path: string } | undefined {
    if (it.type !== "folder") return undefined;
    const prefix = folderPath(it) + "/";
    return bucketRootPaths.find((b) => b.path.startsWith(prefix));
  }

  // 删除按钮的禁用判断:节点自己是桶根,或者它的子孙里有桶根——两种情况
  // 后端 files.Delete/BatchDelete 都会在真正执行前拒绝(整棵子树校验,见
  // internal/files/files.go trashOne),这里让禁用状态和 tooltip 提前说明,
  // 不用等提交后才从错误横幅里看到原因。
  function deleteBoundTooltip(it: FileNode): string | undefined {
    const ownName = bucketRoots.get(it.id);
    if (ownName) return `这是存储桶 “${ownName}” 绑定的目录，请先解绑后再删除`;
    const nested = nestedBucketRoot(it);
    return nested ? `这个目录下包含存储桶 “${nested.name}” 绑定的目录，请先解绑后再删除` : undefined;
  }

  function isDeleteBlockedByBucket(it: FileNode): boolean {
    return bucketRoots.has(it.id) || nestedBucketRoot(it) !== undefined;
  }

  // docs/slices/20-file-list-pagination.md:paged 关闭=无限滚动,打开=传统分页
  // (默认);两种模式共用 pageSize/page/total,只是渲染和加载方式不同。
  const [paged, setPaged] = useState(true);
  const [pageSize, setPageSize] = useState(DEFAULT_PAGE_SIZE);
  const [page, setPage] = useState(1);
  const [total, setTotal] = useState(0);
  const [loadingMore, setLoadingMore] = useState(false);

  // docs/slices/42-file-list-search-sort-filter.md §3:searchQuery/typeFilter
  // 切目录重置(和分页位置一样是"这次浏览"的临时状态);sortBy/sortDir 跨目录
  // 保留(和 paged/pageSize 一样是会话偏好)。
  const [searchQuery, setSearchQuery] = useState("");
  const [typeFilter, setTypeFilter] = useState<FileTypeFilter>("all");
  const [sortBy, setSortBy] = useState<FileSortBy>("name");
  const [sortDir, setSortDir] = useState<FileSortDir>("asc");
  const searchDebounceRef = useRef<number | null>(null);
  const hasActiveFilter = searchQuery.trim() !== "" || typeFilter !== "all";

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

  // docs/slices/35-file-preview.md §3.3:previewTargetIdRef 是异步竞态守卫——
  // 快速切换预览目标(或直接关闭弹层)时，晚到达的 HEAD/GET 响应不应该覆盖
  // 新状态,判定方式是"响应回来时,当前弹层目标是不是还是发起请求时的那个 id"。
  type PreviewPhase = "loading" | "loaded" | "error" | "oversize";
  const [previewTarget, setPreviewTarget] = useState<FileNode | null>(null);
  const [previewPhase, setPreviewPhase] = useState<PreviewPhase>("loading");
  const [previewErrorMessage, setPreviewErrorMessage] = useState<string | null>(null);
  const [previewText, setPreviewText] = useState<string | null>(null);
  const previewTargetIdRef = useRef<string | null>(null);

  // docs/slices/33-file-share-links.md §3.6:未分享/已分享两态共用一个弹窗,
  // phase 决定展示哪一半内容,confirm/generating 共用确认表单(含有效期
  // 下拉),shared/regenerating/revoking 共用链接展示。有效期下拉只在
  // confirm 态可编辑,shared 态展示的是只读文案(§2 关键交互结论:"重新生成"
  // 沿用当前有效期,不重新选)。
  type ShareDialogPhase = "confirm" | "generating" | "shared" | "regenerating" | "revoking";
  type ShareExpiryChoice = "forever" | "1h" | "1d" | "7d" | "30d" | "custom";
  const [shareTarget, setShareTarget] = useState<FileNode | null>(null);
  const [sharePhase, setSharePhase] = useState<ShareDialogPhase>("confirm");
  const [shareError, setShareError] = useState<string | null>(null);
  const [shareCopied, setShareCopied] = useState(false);
  const [shareExpiryChoice, setShareExpiryChoice] = useState<ShareExpiryChoice>("forever");
  const [shareExpiryCustom, setShareExpiryCustom] = useState("");

  // docs/slices/22-batch-file-operations.md §3.1:不做跨页多选，选中集合只
  // 存 id，随时对着当前 items 解出名称/类型，不需要单独的快照结构。
  const [selectedIds, setSelectedIds] = useState<Set<string>>(new Set());
  const selectedItems = items.filter((it) => selectedIds.has(it.id));
  const archive = useArchiveDownload({
    onRefresh: () => { setSelectedIds(new Set()); load(currentFolderId); },
    onLogin: () => { onLoggedOut(); },
    onError: (text) => setPageAlert({ kind: "danger", text }),
  });
  const selectionHasBucketRoot = selectedItems.some((it) => bucketRoots.has(it.id));
  // 批量删除按钮专用:除了选中项自己是桶根,选中的文件夹子孙里有桶根也要
  // 挡住(和单条删除按钮的 isDeleteBlockedByBucket 同一条规则)。批量移动
  // 不受影响,继续用上面的 selectionHasBucketRoot。
  const selectionBlocksDelete = selectedItems.some((it) => isDeleteBlockedByBucket(it));

  const [batchMoveOpen, setBatchMoveOpen] = useState(false);
  const [batchMoveTargetFolderId, setBatchMoveTargetFolderId] = useState<string | null>(null);
  const [batchMoveError, setBatchMoveError] = useState<string | null>(null);
  const [batchMoveSubmitting, setBatchMoveSubmitting] = useState(false);

  const [batchDeleteOpen, setBatchDeleteOpen] = useState(false);
  const [batchDeleteSubmitting, setBatchDeleteSubmitting] = useState(false);

  // 每次替换数据批次即撤销旧请求及旧确认目标的资格；追加只属于当前批次。
  const listRequestRef = useRef(0);
  const appendRequestRef = useRef<number | null>(null);
  const folderRef = useRef(currentFolderId);
  folderRef.current = currentFolderId;
  // 异步操作只请求“刷新”，不能把开始操作时捕获的查询参数带回界面。
  const queryRef = useRef({ pageSize, searchQuery, typeFilter, sortBy, sortDir });
  queryRef.current = { pageSize, searchQuery, typeFilter, sortBy, sortDir };
  const listMountedRef = useRef(true);
  const actionLocks = useRef(new Set<string>());
  const [batchTargets, setBatchTargets] = useState<FileNode[]>([]);
  const routeKey = useRef(location.key);
  // 浏览器后退与前进也在渲染开始时撤销旧请求，不能等下一轮 effect 才失效。
  if (routeKey.current !== location.key) {
    routeKey.current = location.key;
    listRequestRef.current += 1;
    locationRequest.current += 1;
  }

  function invalidateList() {
    listRequestRef.current += 1;
    appendRequestRef.current = null;
    setLoadingMore(false);
    setItems([]);
    setSelectedIds(new Set());
    setLoadState("loading");
    setBatchMoveOpen(false);
    setBatchDeleteOpen(false);
    setMoveTarget(null);
    setDeleteTarget(null);
    closeShareDialog();
  }

  function load(
    folderId: string | null,
    opts?: { restoreBatches?: number; page?: number; pageSize?: number; search?: string; typeFilter?: FileTypeFilter; sortBy?: FileSortBy; sortDir?: FileSortDir },
  ) {
    // 上传等异步回调可能保留旧目录闭包，不能让它重新发起旧目录加载。
    if (!listMountedRef.current || !directoryActive.current || folderId !== folderRef.current) return;
    const query = queryRef.current;
    if (searchDebounceRef.current !== null) window.clearTimeout(searchDebounceRef.current);
    invalidateList();
    const request = listRequestRef.current;
    const size = opts?.pageSize ?? query.pageSize;
    const targetPage = opts?.restoreBatches ? 1 : opts?.page ?? 1;
    setPage(targetPage);
    listFiles(folderId, targetPage, size, {
      search: opts?.search ?? query.searchQuery,
      typeFilter: opts?.typeFilter ?? query.typeFilter,
      sortBy: opts?.sortBy ?? query.sortBy,
      sortDir: opts?.sortDir ?? query.sortDir,
    })
      .then(async (res) => {
        let restoredPage = targetPage;
        const restoredItems = [...res.items];
        const last = Math.min(opts?.restoreBatches ?? 1, Math.ceil(res.total / size));
        while (restoredPage < last) {
          if (request !== listRequestRef.current) return;
          const next = await listFiles(folderId, restoredPage + 1, size, {
            search: opts?.search ?? query.searchQuery, typeFilter: opts?.typeFilter ?? query.typeFilter,
            sortBy: opts?.sortBy ?? query.sortBy, sortDir: opts?.sortDir ?? query.sortDir,
          });
          if (request !== listRequestRef.current) return;
          restoredItems.push(...next.items); restoredPage += 1; res = next;
        }
        if (request !== listRequestRef.current) return;
        setBreadcrumb(res.breadcrumbs);
        setItems(restoredItems);
        setPage(restoredPage);
        setSelectedIds(new Set());
        setTotal(res.total);
        setLoadState("loaded");
      })
      .catch(() => { if (request === listRequestRef.current) setLoadState("error"); });
  }

  function loadMore() {
    if (!directoryActive.current || paged || loadState !== "loaded" || appendRequestRef.current !== null || items.length >= total) return;
    const request = listRequestRef.current;
    appendRequestRef.current = request;
    const nextPage = page + 1;
    setLoadingMore(true);
    listFiles(currentFolderId, nextPage, pageSize, { search: searchQuery, typeFilter, sortBy, sortDir })
      .then((res) => {
        if (request !== listRequestRef.current) return;
        setBreadcrumb(res.breadcrumbs);
        setItems((prev) => [...prev, ...res.items]);
        setTotal(res.total);
        setPage(nextPage);
      })
      .catch(() => {
        if (request === listRequestRef.current) setPageAlert({ kind: "danger", text: "加载更多失败，请重试。" });
      })
      .finally(() => {
        if (request !== listRequestRef.current) return;
        appendRequestRef.current = null;
        setLoadingMore(false);
      });
  }

  function goToPage(target: number) {
    const totalPages = Math.max(1, Math.ceil(total / pageSize));
    const clamped = Math.max(1, Math.min(target, totalPages));
    invalidateList();
    const request = listRequestRef.current;
    listFiles(currentFolderId, clamped, pageSize, { search: searchQuery, typeFilter, sortBy, sortDir })
      .then((res) => {
        if (request !== listRequestRef.current) return;
        setBreadcrumb(res.breadcrumbs);
        setItems(res.items);
        setTotal(res.total);
        setPage(clamped);
        setLoadState("loaded");
      })
      .catch(() => { if (request === listRequestRef.current) setLoadState("error"); });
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

  // 搜索框按输入去抖动(300ms)再发请求,避免逐字敲击时打出一串请求;
  // 类型筛选/排序是离散的一次选择,和 handlePageSizeChange 一样不需要去抖。
  function handleSearchInput(e: React.ChangeEvent<HTMLInputElement>) {
    const next = e.target.value;
    invalidateList();
    setSearchQuery(next);
    if (searchDebounceRef.current !== null) window.clearTimeout(searchDebounceRef.current);
    searchDebounceRef.current = window.setTimeout(() => {
      setSelectedIds(new Set());
      load(currentFolderId, { search: next });
    }, 300);
  }

  function handleClearSearch() {
    if (searchDebounceRef.current !== null) window.clearTimeout(searchDebounceRef.current);
    setSearchQuery("");
    setSelectedIds(new Set());
    load(currentFolderId, { search: "" });
  }

  // "没有找到匹配的内容"空态的"清除搜索和筛选"按钮：同时清空 searchQuery/
  // typeFilter,不动 sortBy/sortDir(排序不是导致零结果的原因)。
  function handleClearSearchAndFilter() {
    if (searchDebounceRef.current !== null) window.clearTimeout(searchDebounceRef.current);
    setSearchQuery("");
    setTypeFilter("all");
    setSelectedIds(new Set());
    load(currentFolderId, { search: "", typeFilter: "all" });
  }

  function handleTypeFilterChange(e: React.ChangeEvent<HTMLSelectElement>) {
    const next = e.target.value as FileTypeFilter;
    setTypeFilter(next);
    setSelectedIds(new Set());
    load(currentFolderId, { typeFilter: next });
  }

  function handleSortChange(e: React.ChangeEvent<HTMLSelectElement>) {
    const [by, dir] = e.target.value.split("-") as [FileSortBy, FileSortDir];
    setSortBy(by);
    setSortDir(dir);
    setSelectedIds(new Set());
    load(currentFolderId, { sortBy: by, sortDir: dir });
  }

  function cancelLocation() {
    ++locationRequest.current;
    setLocating(false);
    setLocationFailure(null);
  }

  function changeRoute(url: string, state: NavigationState, replace = false) {
    cancelLocation();
    invalidateList();
    directoryActive.current = false;
    if (searchDebounceRef.current !== null) window.clearTimeout(searchDebounceRef.current);
    setPageAlert(null);
    setBreadcrumb([]);
    navigate(url, { state, replace });
  }

  function makeSearchContext(q: string, targetPage = 1, size = DEFAULT_PAGE_SIZE): SearchContext {
    return {
      q, page: targetPage, pageSize: size, scrollY: 0,
      origin: searchContext?.origin ?? (isSearch ? rootDirectory : {
        folderId: currentFolderId, page, pageSize, paged, search: searchQuery, typeFilter, sortBy, sortDir, viewMode,
      }),
    };
  }

  function submitGlobalSearch(q: string, targetPage = 1, size = DEFAULT_PAGE_SIZE, corrected = false) {
    resultScroll.current = 0;
    changeRoute(searchURL(q, targetPage, size), {
      searchContext: makeSearchContext(q, targetPage, size),
      notice: corrected ? "结果数量已变化，已返回最后一个有效页。" : undefined, pageAdjusted: corrected,
    }, corrected);
  }

  function exitGlobalSearch() {
    const origin = searchContext?.origin ?? rootDirectory;
    changeRoute(directoryURL(origin.folderId), { directory: origin });
  }

  function returnToSearch() {
    if (!searchContext) return;
    changeRoute(searchURL(searchContext.q, searchContext.page, searchContext.pageSize), { searchContext });
  }

  async function openGlobalSearchResult(item: GlobalSearchResult, q = committedQuery) {
    const request = ++locationRequest.current;
    const context = makeSearchContext(q, isSearch ? resultPage : 1, isSearch ? resultPageSize : DEFAULT_PAGE_SIZE);
    context.scrollY = isSearch ? resultScroll.current : 0;
    setLocationFailure(null); setLocating(true);
    try {
      const resolved = await getFileLocation(item.id);
      if (request !== locationRequest.current || !listMountedRef.current) return;
      const changed = resolved.target.name !== item.name || resolved.target.parentId !== item.parentId || resolved.target.path !== item.path;
      // 保存当前历史条目的滚动位置，浏览器后退与“返回搜索结果”使用同一上下文。
      if (isSearch && q === committedQuery) navigate(location.pathname + location.search, { replace: true, state: { ...navigationState, searchContext: context } });
      changeRoute(directoryURL(resolved.folder?.id ?? null), { searchContext: context,
        notice: changed ? "目标的位置或名称已变化，已打开当前位置。" : undefined });
    } catch (err) {
      if (request !== locationRequest.current || !listMountedRef.current) return;
      setLocationFailure({ item, q, missing: err instanceof ApiError && err.code === "NOT_FOUND" });
    } finally {
      if (request === locationRequest.current && listMountedRef.current) setLocating(false);
    }
  }

  // loadMoreRef 让滚动监听器只需要注册一次(依赖数组为空),同时始终调用
  // 到最新一次渲染里闭包的 loadMore——避免因为分页状态变化频繁重新绑定
  // window 的 scroll 监听器。
  const loadMoreRef = useRef(loadMore);
  loadMoreRef.current = loadMore;

  useEffect(() => {
    listMountedRef.current = true;
    setSelectedIds(new Set());
    setLocating(false); setLocationFailure(null); setBreadcrumb([]);
    if (searchDebounceRef.current !== null) window.clearTimeout(searchDebounceRef.current);
    if (isSearch) { invalidateList(); return; }
    const restored = navigationState.directory;
    setSearchQuery(restored?.search ?? "");
    setTypeFilter(restored?.typeFilter ?? "all");
    if (restored) {
      setPageSize(restored.pageSize); setPaged(restored.paged); setViewMode(restored.viewMode);
      setSortBy(restored.sortBy); setSortDir(restored.sortDir);
    }
    load(currentFolderId, { ...restored, restoreBatches: restored?.paged === false ? restored.page : undefined, search: restored?.search ?? "", typeFilter: restored?.typeFilter ?? "all" });
    // 每个历史条目重新读取目录与祖先链，包括返回同一个目录。
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [location.key]);

  useEffect(() => {
    function onScroll() {
      const nearBottom = window.innerHeight + window.scrollY >= document.body.offsetHeight - 160;
      if (nearBottom) loadMoreRef.current();
    }
    window.addEventListener("scroll", onScroll);
    return () => {
      listMountedRef.current = false;
      locationRequest.current += 1;
      window.removeEventListener("scroll", onScroll);
      listRequestRef.current += 1;
      shareSessionRef.current += 1;
      if (searchDebounceRef.current !== null) window.clearTimeout(searchDebounceRef.current);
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

  function goToRoot() { changeRoute("/", { searchContext }); }

  function goToBreadcrumbIndex(index: number) {
    changeRoute(directoryURL(breadcrumb[index].id), { searchContext });
  }

  function openFolder(node: FileNode) {
    changeRoute(directoryURL(node.id), { searchContext });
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
    if (actionLocks.current.has("handleConfirmMove")) return;
    const request = listRequestRef.current;
    actionLocks.current.add("handleConfirmMove");
    setMoveSubmitting(true);
    setMoveError(null);
    try {
      await moveFile(moveTarget.id, { name: moveName, parentId: moveTargetFolderId });
      if (request !== listRequestRef.current) return;
      setMoveTarget(null);
      load(currentFolderId);
    } catch (err) {
      if (request !== listRequestRef.current) return;
      setMoveError(errorMessage(err));
    } finally {
      actionLocks.current.delete("handleConfirmMove");
      setMoveSubmitting(false);
    }
  }

  // ---- 下载 ----
  // docs/slices/16-defer-file-commit.md:文件节点只有在真正写完 zone 之后才
  // 会出现在列表里,不再有"内容还在写入存储中"的中间态需要本地拦截。

  function handleDownload(node: FileNode) {
    downloadFile(node.id);
  }

  // ---- 预览(docs/slices/35-file-preview.md) ----
  // 只有 previewKindOf(node.name) 非空的文件才会走到这里(不可预览类型不
  // 出现"预览"入口/可点文件名,见 §1.4 决策 1/3)。图片/视频/音频/PDF 四类
  // 先发一次 HEAD 探活(§3.3),成功后把对应原生标签的 src 设成内容地址,
  // 内容本身交给浏览器原生按 Range 加载,不经过这里的 JS 读字节;文本类
  // 直接读正文展示。

  function handlePreview(node: FileNode) {
    void openPreview(node);
  }

  async function openPreview(node: FileNode) {
    const kind = previewKindOf(node.name);
    if (!kind) return;

    previewTargetIdRef.current = node.id;
    setPreviewTarget(node);
    setPreviewErrorMessage(null);
    setPreviewText(null);

    if (kind === "text" && node.sizeBytes > PREVIEW_MAX_TEXT_BYTES) {
      setPreviewPhase("oversize");
      return;
    }

    setPreviewPhase("loading");

    if (kind === "text") {
      try {
        const text = await fetchPreviewText(node.id);
        if (previewTargetIdRef.current !== node.id) return;
        setPreviewText(text);
        setPreviewPhase("loaded");
      } catch (err) {
        if (previewTargetIdRef.current !== node.id) return;
        setPreviewErrorMessage(err instanceof Error ? err.message : "内容暂时无法读取，请稍后重试。");
        setPreviewPhase("error");
      }
      return;
    }

    const failMessage = await checkPreviewAvailable(node.id);
    if (previewTargetIdRef.current !== node.id) return;
    if (failMessage) {
      setPreviewErrorMessage(failMessage);
      setPreviewPhase("error");
    } else {
      setPreviewPhase("loaded");
    }
  }

  function closePreview() {
    previewTargetIdRef.current = null;
    setPreviewTarget(null);
  }

  // ---- 删除 ----

  async function handleConfirmDelete() {
    if (!deleteTarget || actionLocks.current.has("handleConfirmDelete")) return;
    const request = listRequestRef.current;
    actionLocks.current.add("handleConfirmDelete");
    setDeleteSubmitting(true);
    try {
      await deleteFile(deleteTarget.id);
      if (request !== listRequestRef.current) return;
      setDeleteTarget(null);
      load(currentFolderId);
    } catch (err) {
      if (request !== listRequestRef.current) return;
      setDeleteTarget(null);
      setPageAlert({ kind: "danger", text: errorMessage(err) });
    } finally {
      actionLocks.current.delete("handleConfirmDelete");
      setDeleteSubmitting(false);
    }
  }

  // ---- 分享链接(docs/slices/33-file-share-links.md,替代切片29公开链接;
  // docs/slices/34-folder-share-links.md 扩展到文件夹,状态机/接口调用不变,
  // 只在弹窗文案上按 shareTarget.type 区分文件/文件夹) ----

  function updateItemShareState(id: string, share: FileNode["share"]) {
    setItems((prev) => prev.map((it) => (it.id === id ? { ...it, share } : it)));
  }

  const shareSessionRef = useRef(0);
  function closeShareDialog() {
    shareSessionRef.current += 1;
    setShareTarget(null);
  }

  function openShareDialog(node: FileNode) {
    shareSessionRef.current += 1;
    setShareTarget(node);
    setSharePhase(node.share ? "shared" : "confirm");
    setShareError(null);
    setShareCopied(false);
    setShareExpiryChoice("forever");
    setShareExpiryCustom("");
  }

  // 把"未分享"表单的下拉选项换算成绝对时间——预设只是前端语义糖,后端只认
  // 一个具体的 expiresAt(docs/slices/33-file-share-links.md §4.1)。
  function computeExpiresAt(choice: ShareExpiryChoice, customValue: string): string | undefined {
    if (choice === "forever") return undefined;
    if (choice === "custom") {
      const timestamp = customValue ? new Date(customValue).getTime() : NaN;
      if (!Number.isFinite(timestamp) || timestamp <= Date.now()) throw new ApiError("INVALID_EXPIRY", "请选择有效且晚于当前时间的自定义到期时间");
      return new Date(timestamp).toISOString();
    }
    const offsetMs = { "1h": 3600_000, "1d": 86400_000, "7d": 7 * 86400_000, "30d": 30 * 86400_000 }[choice];
    return new Date(Date.now() + offsetMs).toISOString();
  }

  // 有效期展示文案由前端动态算,后端不记忆用户当初选的哪个预设(§3.4)。
  function shareExpiryLabel(expiresAt: string | null): string {
    if (!expiresAt) return "永久有效";
    const target = new Date(expiresAt);
    const abs = target.toLocaleString("zh-CN", { hour12: false });
    const diffMs = target.getTime() - Date.now();
    if (diffMs <= 0) return `已于 ${abs} 过期`;
    const days = Math.round(diffMs / 86400_000);
    if (days >= 1) return `约 ${days} 天后过期（${abs}）`;
    const hours = Math.round(diffMs / 3600_000);
    if (hours >= 1) return `约 ${hours} 小时后过期（${abs}）`;
    const minutes = Math.max(1, Math.round(diffMs / 60_000));
    return `约 ${minutes} 分钟后过期（${abs}）`;
  }

  async function handleGenerateShare() {
    if (!shareTarget) return;
    const session = shareSessionRef.current;
    const lock = `share:${session}`;
    if (actionLocks.current.has(lock)) return;
    actionLocks.current.add(lock);
    setSharePhase("generating");
    setShareError(null);
    try {
      const updated = await setFileShare(shareTarget.id, computeExpiresAt(shareExpiryChoice, shareExpiryCustom));
      if (session !== shareSessionRef.current) return;
      updateItemShareState(updated.id, updated.share);
      setShareTarget(updated);
      setSharePhase("shared");
    } catch (err) {
      if (session !== shareSessionRef.current) return;
      setShareError(errorMessage(err));
      setSharePhase("confirm");
    } finally {
      actionLocks.current.delete(lock);
    }
  }

  // "重新生成"只换 token,沿用当前有效期原样传回,不重新弹出选择(§2)。
  async function handleRegenerateShare() {
    if (!shareTarget?.share) return;
    const session = shareSessionRef.current;
    const lock = `share:${session}`;
    if (actionLocks.current.has(lock)) return;
    actionLocks.current.add(lock);
    setSharePhase("regenerating");
    setShareError(null);
    try {
      const updated = await setFileShare(shareTarget.id, shareTarget.share.expiresAt ?? undefined);
      if (session !== shareSessionRef.current) return;
      updateItemShareState(updated.id, updated.share);
      setShareTarget(updated);
      setSharePhase("shared");
    } catch (err) {
      if (session !== shareSessionRef.current) return;
      setShareError(errorMessage(err));
      setSharePhase("shared");
    } finally {
      actionLocks.current.delete(lock);
    }
  }

  async function handleRevokeShare() {
    if (!shareTarget) return;
    const session = shareSessionRef.current;
    const lock = `share:${session}`;
    if (actionLocks.current.has(lock)) return;
    actionLocks.current.add(lock);
    setSharePhase("revoking");
    setShareError(null);
    try {
      await unsetFileShare(shareTarget.id);
      if (session !== shareSessionRef.current) return;
      updateItemShareState(shareTarget.id, null);
      setShareTarget(null);
    } catch (err) {
      if (session !== shareSessionRef.current) return;
      setShareError(errorMessage(err));
      setSharePhase("shared");
    } finally {
      actionLocks.current.delete(lock);
    }
  }

  // 与密钥页共用 HTTP 兼容复制，仅成功后展示“已复制”。
  function handleCopyShareLink() {
    if (!shareTarget?.share) return;
    const mark = () => {
      setShareCopied(true);
      window.setTimeout(() => setShareCopied(false), 1400);
    };
    void copyText(shareTarget.share.url).then((ok) => {
      if (ok) mark();
    });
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
    if (!selectedItems.length) return;
    setBatchTargets(selectedItems);
    setBatchMoveTargetFolderId(currentFolderId);
    setBatchMoveError(null);
    setBatchMoveOpen(true);
  }

  async function handleConfirmBatchMove() {
    if (!batchTargets.length || !batchMoveOpen || actionLocks.current.has("handleConfirmBatchMove")) return;
    const request = listRequestRef.current;
    actionLocks.current.add("handleConfirmBatchMove");
    setBatchMoveSubmitting(true);
    setBatchMoveError(null);
    try {
      await batchMoveFiles({ ids: batchTargets.map((it) => it.id), parentId: batchMoveTargetFolderId });
      if (request !== listRequestRef.current) return;
      setBatchMoveOpen(false);
      setSelectedIds(new Set());
      load(currentFolderId);
    } catch (err) {
      if (request !== listRequestRef.current) return;
      setBatchMoveError(errorMessage(err));
    } finally {
      actionLocks.current.delete("handleConfirmBatchMove");
      setBatchMoveSubmitting(false);
    }
  }

  async function handleConfirmBatchDelete() {
    if (!batchTargets.length || !batchDeleteOpen || actionLocks.current.has("handleConfirmBatchDelete")) return;
    const request = listRequestRef.current;
    actionLocks.current.add("handleConfirmBatchDelete");
    setBatchDeleteSubmitting(true);
    try {
      await batchDeleteFiles(batchTargets.map((it) => it.id));
      if (request !== listRequestRef.current) return;
      setBatchDeleteOpen(false);
      setSelectedIds(new Set());
      load(currentFolderId);
    } catch (err) {
      if (request !== listRequestRef.current) return;
      setBatchDeleteOpen(false);
      setPageAlert({ kind: "danger", text: errorMessage(err) });
    } finally {
      actionLocks.current.delete("handleConfirmBatchDelete");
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

  const previewKind: PreviewKind | null = previewTarget ? previewKindOf(previewTarget.name) : null;

  return (
    <div className={"shell home-files" + (isSearch ? " search-mode" : "")}>
      <FrontSidebar
        onHomeClick={() => changeRoute("/", {})}
        loggingOut={loggingOut}
        onLogout={handleLogout}
        uploadArea={isSearch ? <button className="upload-cta" disabled title="进入文件夹后可上传">上传</button> :
          <>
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
          </>
        }
      />
      <input ref={fileInputRef} type="file" multiple style={{ display: "none" }} onChange={handleFileInputChange} />
      <input
        ref={dirInputRef}
        type="file"
        multiple
        style={{ display: "none" }}
        onChange={handleDirInputChange}
        {...({ webkitdirectory: "" } as Record<string, string>)}
      />

      <div className="main">
        <header className="top-row">
          {isSearch ? <span className="search-top-label">全局搜索</span> : selectedIds.size > 0 ? (
            <div className="selection-bar is-open">
              <button type="button" className="dialog-close" aria-label="退出多选" onClick={closeSelection}>
                ×
              </button>
              <span className="selection-count">已选择 {selectedIds.size} 项</span>
              <button type="button" className="selection-link" onClick={toggleSelectAll}>
                {selectedIds.size === items.length ? "取消全选" : "全选"}
              </button>
              <button type="button" className="btn btn-secondary" onClick={() => void archive.start(selectedItems, currentFolderId)}>
                <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
                  <path d="M12 3v12"></path>
                  <polyline points="7 10 12 15 17 10"></polyline>
                  <path d="M5 19h14"></path>
                </svg>
                打包下载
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
                disabled={selectionBlocksDelete}
                title={selectionBlocksDelete ? "选中项包含存储桶绑定的目录，请先解绑后再删除" : undefined}
                onClick={() => { if (selectedItems.length) { setBatchTargets(selectedItems); setBatchDeleteOpen(true); } }}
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
              <button type="button" className={"crumb" + (breadcrumb.length === 0 && !currentFolderId ? " is-current" : "")} disabled={!currentFolderId} onClick={goToRoot}>
                全部文件
              </button>
              {breadcrumb.map((c, i) => (
                <span key={c.id}>
                  <span className="crumb-sep">/</span>
                  <button
                    type="button"
                    className={"crumb" + (i === breadcrumb.length - 1 ? " is-current" : "")}
                    disabled={i === breadcrumb.length - 1}
                    onClick={() => goToBreadcrumbIndex(i)}
                  >
                    {c.name}
                  </button>
                </span>
              ))}
            </div>
          )}

          <div className="top-row-spacer"></div>

          <GlobalSearchBox key={location.key} initialQuery={isSearch ? committedQuery : searchContext?.q ?? ""}
            onSubmit={submitGlobalSearch} onOpen={(r, q) => void openGlobalSearchResult(r, q)} onIntent={cancelLocation} />

          {!isSearch && <>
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
          </>}
        </header>

        {isSearch && logoutError && <div className="search-notice" data-kind="error" role="alert">{logoutError}</div>}
        {!isSearch && searchContext && <div className="search-return-bar"><button onClick={returnToSearch}>← 返回搜索结果</button><span className="return-query">“{searchContext.q}” · 第 {searchContext.page} 页</span><button className="exit-search" onClick={exitGlobalSearch}>退出搜索</button></div>}
        {navigationState.notice && <div className="search-notice" role="status"><span>{navigationState.notice}</span></div>}
        {locating && <div className="search-notice" role="status"><span className="spinner" />正在确认目标位置…</div>}
        {locationFailure && <div className="search-notice" data-kind="error" role="alert"><span>{locationFailure.missing ? "目标已删除或当前不可访问。" : "暂时无法确认目标位置，请重试。"}</span>
          {!locationFailure.missing && <button className="btn btn-secondary" onClick={() => void openGlobalSearchResult(locationFailure.item, locationFailure.q)}>重试打开位置</button>}
          <button className="btn btn-secondary" onClick={() => submitGlobalSearch(locationFailure.q, isSearch ? resultPage : 1, isSearch ? resultPageSize : DEFAULT_PAGE_SIZE)}>刷新搜索结果</button>
        </div>}
        {isSearch ? <GlobalSearchResults key={location.key} q={committedQuery} page={resultPage} pageSize={resultPageSize}
          scrollY={searchContext?.scrollY ?? 0} pageAdjusted={navigationState.pageAdjusted ?? false} onScroll={top => { resultScroll.current = top; }}
          onPage={(p, size, corrected) => submitGlobalSearch(committedQuery, p, size, corrected)}
          onClear={() => submitGlobalSearch("")} onExit={exitGlobalSearch} onOpen={r => void openGlobalSearchResult(r)} /> : <>
        {/* 搜索/排序/筛选（切片 42）：只作用于当前目录的直接子项，不递归子
            文件夹。loading 态也保持挂载——重新加载是搜索/排序/筛选本身触发
            的，中途卸载会导致搜索框失焦；只在真正空文件夹（无筛选条件下
            0 条）和加载失败两种情况隐藏。 */}
        {loadState !== "error" && !(loadState === "loaded" && items.length === 0 && !hasActiveFilter) && (
          <div className="filter-row">
            <div className="search-box">
              <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
                {SEARCH_ICON_PATHS}
              </svg>
              <input
                type="text"
                placeholder="搜索当前文件夹"
                aria-label="搜索当前文件夹"
                autoComplete="off"
                value={searchQuery}
                onChange={handleSearchInput}
              />
              {searchQuery && (
                <button type="button" className="search-clear" aria-label="清除搜索" onClick={handleClearSearch}>
                  ×
                </button>
              )}
            </div>
            <select className="mini-select" aria-label="按类型筛选" value={typeFilter} onChange={handleTypeFilterChange}>
              <option value="all">全部类型</option>
              <option value="folder">仅文件夹</option>
              <option value="file">仅文件</option>
            </select>
            <select className="mini-select" aria-label="排序方式" value={`${sortBy}-${sortDir}`} onChange={handleSortChange}>
              <option value="name-asc">名称 A→Z</option>
              <option value="name-desc">名称 Z→A</option>
              <option value="size-desc">大小：从大到小</option>
              <option value="size-asc">大小：从小到大</option>
              <option value="modified-desc">修改时间：最新优先</option>
              <option value="modified-asc">修改时间：最早优先</option>
            </select>
          </div>
        )}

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

          {loadState === "loaded" && items.length === 0 && !hasActiveFilter && (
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

          {/* 搜索/类型筛选把当前目录滤成 0 条——和"这个文件夹本身是空的"区分
              开（docs/slices/42-file-list-search-sort-filter.md §2）。 */}
          {loadState === "loaded" && items.length === 0 && hasActiveFilter && (
            <div className="drop-zone">
              <div className="drop-icon-badge">
                <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.5" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
                  {SEARCH_ICON_PATHS}
                </svg>
              </div>
              <h3>没有找到匹配的内容</h3>
              <p>试试更换关键字，或清除类型筛选。</p>
              <button type="button" className="btn btn-secondary" onClick={handleClearSearchAndFilter}>
                清除搜索和筛选
              </button>
            </div>
          )}

          {loadState === "loaded" && items.length > 0 && viewMode === "list" && (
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
                          ) : previewKindOf(it.name) ? (
                            <button type="button" className="entry-name is-previewable" onClick={() => handlePreview(it)}>
                              <FileIcon />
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
                        <td className="muted-cell file-meta">{it.type === "folder" ? "—" : formatBytes(it.sizeBytes)}</td>
                        <td className="muted-cell file-meta">{formatDateTime(it.modifiedAt)}</td>
                        <td className="align-right">
                          <div className="row-ops">
                            {it.type === "file" && previewKindOf(it.name) && (
                              <button type="button" className="op-btn" onClick={() => handlePreview(it)}>
                                预览
                              </button>
                            )}
                            {it.type === "file" && (
                              <button type="button" className="op-btn" onClick={() => handleDownload(it)}>
                                下载
                              </button>
                            )}
                            {it.type === "folder" && (
                              <button type="button" className="op-btn" onClick={() => void archive.start([it], currentFolderId)}>打包下载</button>
                            )}
                            <button
                              type="button"
                              className={"op-btn" + (it.share ? " is-shared" : "")}
                              disabled={bucketRoots.has(it.id)}
                              title={shareBucketBoundTooltip(it.id)}
                              onClick={() => openShareDialog(it)}
                            >
                              {it.share ? "已分享" : "分享"}
                            </button>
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
                              disabled={isDeleteBlockedByBucket(it)}
                              title={deleteBoundTooltip(it)}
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
                  ) : previewKindOf(it.name) ? (
                    <button type="button" className="grid-name is-previewable" onClick={() => handlePreview(it)}>
                      {it.name}
                    </button>
                  ) : (
                    <div className="grid-name">{it.name}</div>
                  )}
                  <div className="grid-meta">{it.type === "folder" ? "文件夹" : formatBytes(it.sizeBytes)}</div>
                  <div className="row-ops">
                    {it.type === "file" && previewKindOf(it.name) && (
                      <button type="button" className="op-btn" onClick={() => handlePreview(it)}>
                        预览
                      </button>
                    )}
                    {it.type === "file" && (
                      <button type="button" className="op-btn" onClick={() => handleDownload(it)}>
                        下载
                      </button>
                    )}
                    {it.type === "folder" && (
                      <button type="button" className="op-btn" onClick={() => void archive.start([it], currentFolderId)}>打包下载</button>
                    )}
                    <button
                      type="button"
                      className={"op-btn" + (it.share ? " is-shared" : "")}
                      disabled={bucketRoots.has(it.id)}
                      title={shareBucketBoundTooltip(it.id)}
                      onClick={() => openShareDialog(it)}
                    >
                      {it.share ? "已分享" : "分享"}
                    </button>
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
                      disabled={isDeleteBlockedByBucket(it)}
                      title={deleteBoundTooltip(it)}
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
        </>}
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

      {archive.state && <ArchiveDownloadDialog state={archive.state} onClose={archive.close} onAction={archive.act} />}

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

      {shareTarget && (
        <div
          className="dialog-mask is-open"
          onClick={(e) => {
            if (e.target === e.currentTarget && sharePhase !== "generating" && sharePhase !== "regenerating" && sharePhase !== "revoking")
              setShareTarget(null);
          }}
        >
          <div className="dialog-panel">
            <div className="dialog-head">
              <h2 className="dialog-title">
                {sharePhase === "confirm" || sharePhase === "generating"
                  ? shareTarget.type === "folder"
                    ? "分享这个文件夹"
                    : "分享这个文件"
                  : "分享链接"}
              </h2>
              <button
                type="button"
                className="dialog-close"
                aria-label="关闭"
                disabled={sharePhase === "generating" || sharePhase === "regenerating" || sharePhase === "revoking"}
                onClick={closeShareDialog}
              >
                ×
              </button>
            </div>
            <div className="dialog-body">
              {shareError && (
                <div className="alert danger">
                  <span className="dot" />
                  <div>{shareError}</div>
                </div>
              )}
              {(sharePhase === "confirm" || sharePhase === "generating") && (
                <>
                  <p>
                    {shareTarget.type === "folder" ? (
                      <>
                        分享后，任何拿到链接的人都可以不登录 ZoneVault 直接浏览{" "}
                        <span className="target-path">{shareTarget.name}</span>{" "}
                        里的内容（含子文件夹），并查看/下载里面的文件。适合把一批文件、相册整体分享给别人看。
                      </>
                    ) : (
                      <>
                        分享后，任何拿到链接的人都可以直接查看/下载 <span className="target-path">{shareTarget.name}</span>
                        ，不需要登录 ZoneVault。适合把图片当图床贴到别处，或者临时把文件发给别人看。
                      </>
                    )}
                  </p>
                  <div className="form-field">
                    <label htmlFor="shareExpirySelect">链接有效期</label>
                    <select
                      id="shareExpirySelect"
                      value={shareExpiryChoice}
                      disabled={sharePhase === "generating"}
                      onChange={(e) => setShareExpiryChoice(e.target.value as ShareExpiryChoice)}
                    >
                      <option value="forever">永久有效</option>
                      <option value="1h">1 小时后过期</option>
                      <option value="1d">1 天后过期</option>
                      <option value="7d">7 天后过期</option>
                      <option value="30d">30 天后过期</option>
                      <option value="custom">自定义…</option>
                    </select>
                  </div>
                  {shareExpiryChoice === "custom" && (
                    <div className="form-field">
                      <label htmlFor="shareExpiryCustomInput">过期时间</label>
                      <input
                        type="datetime-local"
                        id="shareExpiryCustomInput"
                        disabled={sharePhase === "generating"}
                        value={shareExpiryCustom}
                        onChange={(e) => setShareExpiryCustom(e.target.value)}
                      />
                    </div>
                  )}
                </>
              )}
              {(sharePhase === "shared" || sharePhase === "regenerating" || sharePhase === "revoking") && shareTarget.share && (
                <>
                  <div className="alert warning">
                    <span className="dot" />
                    <div>
                      {shareTarget.type === "folder" ? (
                        <>
                          <strong>这个文件夹现在任何拿到链接的人都能直接浏览</strong>（含子文件夹），不需要登录。取消分享后链接立即失效。
                        </>
                      ) : (
                        <>
                          <strong>这个文件现在任何拿到链接的人都能直接查看</strong>，不需要登录。取消分享后链接立即失效。
                        </>
                      )}
                    </div>
                  </div>
                  <div className="credential-row">
                    <label>分享链接</label>
                    <div className="credential-value-box">
                      <span className="mono">{shareTarget.share.url}</span>
                      <button type="button" className={"copy-btn" + (shareCopied ? " is-copied" : "")} onClick={handleCopyShareLink}>
                        {shareCopied ? "已复制" : "复制"}
                      </button>
                    </div>
                  </div>
                  <p className="share-expiry-note">{shareExpiryLabel(shareTarget.share.expiresAt)}</p>
                </>
              )}
            </div>
            <div className="dialog-foot">
              {(sharePhase === "confirm" || sharePhase === "generating") && (
                <>
                  <button type="button" className="btn btn-secondary" disabled={sharePhase === "generating"} onClick={closeShareDialog}>
                    取消
                  </button>
                  <button type="button" className="btn btn-primary" disabled={sharePhase === "generating"} onClick={handleGenerateShare}>
                    {sharePhase === "generating" ? (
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
              {(sharePhase === "shared" || sharePhase === "regenerating" || sharePhase === "revoking") && (
                <>
                  <button
                    type="button"
                    className="btn btn-secondary"
                    disabled={sharePhase === "regenerating" || sharePhase === "revoking"}
                    onClick={handleRegenerateShare}
                  >
                    {sharePhase === "regenerating" ? (
                      <>
                        <span className="spinner" aria-hidden="true" />
                        生成中…
                      </>
                    ) : (
                      "重新生成"
                    )}
                  </button>
                  <button
                    type="button"
                    className="btn btn-danger"
                    disabled={sharePhase === "regenerating" || sharePhase === "revoking"}
                    onClick={handleRevokeShare}
                  >
                    {sharePhase === "revoking" ? (
                      <>
                        <span className="spinner" aria-hidden="true" />
                        取消中…
                      </>
                    ) : (
                      "取消分享"
                    )}
                  </button>
                  <button
                    type="button"
                    className="btn btn-secondary"
                    disabled={sharePhase === "regenerating" || sharePhase === "revoking"}
                    onClick={closeShareDialog}
                  >
                    关闭
                  </button>
                </>
              )}
            </div>
          </div>
        </div>
      )}

      {previewTarget && (
        <div
          className="dialog-mask is-open"
          onClick={(e) => {
            if (e.target === e.currentTarget) closePreview();
          }}
        >
          <div className="dialog-panel dialog-wide">
            <div className="dialog-head">
              <h2 className="dialog-title">{previewTarget.name}</h2>
              <button type="button" className="dialog-close" aria-label="关闭" onClick={closePreview}>
                ×
              </button>
            </div>

            {previewPhase === "loading" && (
              <div className="dialog-body">
                <div className="preview-state">
                  <span className="spinner spinner-lg" aria-hidden="true" />
                  <p>正在加载内容…</p>
                </div>
              </div>
            )}

            {previewPhase === "error" && (
              <div className="dialog-body">
                <div className="alert danger">
                  <span className="dot" />
                  <div>{previewErrorMessage}</div>
                </div>
              </div>
            )}

            {previewPhase === "oversize" && (
              <div className="dialog-body">
                <div className="preview-state">
                  <div className="preview-state-badge">
                    <FileIcon />
                  </div>
                  <p>这个文本文件超过 2MB，不支持预览，请下载后查看。</p>
                </div>
              </div>
            )}

            {previewPhase === "loaded" && previewKind === "image" && (
              <div className="preview-body">
                <img src={previewContentUrl(previewTarget.id)} alt={previewTarget.name} />
              </div>
            )}

            {previewPhase === "loaded" && previewKind === "video" && (
              <div className="preview-body">
                <video src={previewContentUrl(previewTarget.id)} controls />
              </div>
            )}

            {previewPhase === "loaded" && previewKind === "pdf" && (
              <div className="preview-body">
                <iframe src={previewContentUrl(previewTarget.id)} title={previewTarget.name} />
              </div>
            )}

            {previewPhase === "loaded" && previewKind === "audio" && (
              <div className="preview-body">
                <div className="preview-audio-card">
                  <div className="preview-audio-icon">
                    <AudioIcon />
                  </div>
                  <div className="target-path">{previewTarget.name}</div>
                  <div className="preview-meta">
                    {formatBytes(previewTarget.sizeBytes)} · 音频
                  </div>
                  <audio src={previewContentUrl(previewTarget.id)} controls />
                </div>
              </div>
            )}

            {previewPhase === "loaded" && previewKind === "text" && (
              <div className="preview-body preview-text-wrap">
                <pre className="preview-text">{previewText}</pre>
              </div>
            )}

            <div className="dialog-foot">
              {previewPhase === "oversize" && (
                <button type="button" className="btn btn-secondary" onClick={() => handleDownload(previewTarget)}>
                  下载
                </button>
              )}
              <button type="button" className="btn btn-secondary" onClick={closePreview}>
                关闭
              </button>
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
                将选中的 <b>{batchTargets.length}</b> 项移动到：
              </p>
              <div className="selection-chip-list">
                {batchTargets.map((it) => (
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
                确定要删除选中的 <b>{batchTargets.length}</b> 项吗？
              </p>
              <div className="selection-chip-list">
                {batchTargets.map((it) => (
                  <span key={it.id} className="selection-chip">
                    {it.type === "folder" ? <FolderIcon /> : <FileIcon />}
                    {it.name}
                  </span>
                ))}
              </div>
              {batchTargets.some((it) => it.type === "folder") && (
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
