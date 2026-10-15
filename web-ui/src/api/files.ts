// docs/slices/08-file-browser.md §4 起的文件管理接口。
// 文件元数据按用户隔离并持久化到 SQLite；上传经缓存队列和后台 worker
// 写入 zone，下载读取实际内容。这组函数是"我的文件"页面(HomeShell)的数据来源。

import { ApiError, adminFetch, toApiError, type ErrorEnvelope } from "./client";
import { sha256HexOf } from "../lib/sha256";

export type FileNodeType = "folder" | "file";

// docs/slices/16-defer-file-commit.md:文件节点不再有 pending 中间态——能
// 出现在这里的文件必然已经写完 zone,不再带 status 字段。
// docs/slices/33-file-share-links.md §3.3:share 恒对文件夹/未分享/分享已
// 过期是 null;url 由后端拼好完整地址,前端不需要知道 /public/s/ 这个路径
// 前缀。expiresAt 为 null 表示永久有效,是绝对时间——前端展示相对文案时
// 自己拿它和当前时间现算,不依赖后端记住"用户当初选的哪个预设"。
export interface FileShare {
  url: string;
  expiresAt: string | null;
}

export interface FileNode {
  id: string;
  name: string;
  type: FileNodeType;
  sizeBytes: number;
  modifiedAt: string;
  share: FileShare | null;
}

export interface FolderRef {
  id: string;
  name: string;
  parentId: string | null;
}

export interface ListFilesResult {
  breadcrumbs: FolderRef[];
  folder: FolderRef | null;
  items: FileNode[];
  total: number;
}

export type FileTypeFilter = "all" | "folder" | "file";
export type FileSortBy = "name" | "size" | "modified";
export type FileSortDir = "asc" | "desc";

// docs/slices/42-file-list-search-sort-filter.md §4:全部可选,省略时行为和
// 这几个参数引入前完全一致。typeFilter 为 "all"(默认)时不带 type 查询参数。
export interface ListFilesFilterOptions {
  search?: string;
  typeFilter?: FileTypeFilter;
  sortBy?: FileSortBy;
  sortDir?: FileSortDir;
}

// docs/slices/20-file-list-pagination.md §4:page/pageSize 都不传时行为和
// 分页功能上线前完全一致(返回全部条目)——uploadLanded 就是靠这一点才能
// 继续用零参数调用探测上传是否落地,不用因为分页而改动。opts 同理全部可选。
export async function listFiles(
  parentId: string | null,
  page?: number,
  pageSize?: number,
  opts?: ListFilesFilterOptions,
): Promise<ListFilesResult> {
  const params = new URLSearchParams();
  if (parentId !== null) params.set("parentId", String(parentId));
  if (page !== undefined) params.set("page", String(page));
  if (pageSize !== undefined) params.set("pageSize", String(pageSize));
  if (opts?.search) params.set("search", opts.search);
  if (opts?.typeFilter && opts.typeFilter !== "all") params.set("type", opts.typeFilter);
  if (opts?.sortBy) params.set("sortBy", opts.sortBy);
  if (opts?.sortDir) params.set("sortDir", opts.sortDir);
  const qs = params.toString();
  const path = qs ? `/api/v1/files?${qs}` : "/api/v1/files";
  const res = await adminFetch(path);
  if (!res.ok) throw await toApiError(res);
  return (await res.json()) as ListFilesResult;
}

// ---- docs/slices/43-global-file-search.md §4 的全局跨目录搜索 ----
// 和上面的 listFiles(目录内搜索,切片 42)是两个独立入口:这里搜的是当前
// 用户名下全部存活节点；默认 8 条供快速搜索，全部结果显式传入分页参数。
// total 是未分页的命中数，固定按文件夹、名称和 UUID 排序。

export interface GlobalSearchResult {
  id: string;
  name: string;
  type: FileNodeType;
  parentId: string | null;
  // path 是命中项所在目录的虚拟路径,根目录下是 "/",前端直接展示不用再拼。
  path: string;
}

export interface GlobalSearchOutcome {
  items: GlobalSearchResult[];
  total: number;
}

// searchFiles 在 query trim 后为空时直接返回空结果,不发请求——和后端
// GET /api/v1/files/search 在 q 为空时的响应形状一致,调用方(HomeShell)
// 也不会在空输入时调这个函数,这里的短路只是双重保险。
export async function searchFiles(query: string, page = 1, pageSize = 8): Promise<GlobalSearchOutcome> {
  const q = query.trim();
  if (!q) return { items: [], total: 0 };
  const res = await adminFetch(`/api/v1/files/search?q=${encodeURIComponent(q)}&page=${page}&pageSize=${pageSize}`);
  if (!res.ok) throw await toApiError(res);
  return (await res.json()) as GlobalSearchOutcome;
}

export interface FileLocation {
  target: GlobalSearchResult;
  folder: FolderRef | null;
  breadcrumbs: FolderRef[];
}

export async function getFileLocation(id: string): Promise<FileLocation> {
  const res = await adminFetch(`/api/v1/files/${encodeURIComponent(id)}/location`);
  if (!res.ok) throw await toApiError(res);
  return await res.json() as FileLocation;
}

// ---- docs/slices/44-storage-stats-and-trash-retention.md §4 的存储用量统计 ----
// 只返回当前登录用户自己的用量,不接受参数、不能查别人。

export interface StorageStats {
  usedBytes: number;
}

export async function getStorageStats(): Promise<StorageStats> {
  const res = await adminFetch("/api/v1/files/stats");
  if (!res.ok) throw await toApiError(res);
  return (await res.json()) as StorageStats;
}

export async function createFolder(parentId: string | null, name: string): Promise<FileNode> {
  const res = await adminFetch("/api/v1/files/folders", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ parentId, name }),
  });
  if (!res.ok) throw await toApiError(res);
  return (await res.json()) as FileNode;
}

// ---- docs/slices/09-upload-cache.md §4 的真实上传缓存接入 ----
// 上传分两步:先在浏览器本地算出 sha256 并试探"免传"快速路径(不传一个
// 字节);未命中(CACHE_MISS)再回退到走真实字节的完整上传。两条路径的
// sha256 都由前端算出、服务端独立复算校验(§3.5/§4.2)。

// UploadAccepted 是上传接口的成功响应(docs/slices/16-defer-file-commit.md
// §4):这一刻还没有真正的文件节点,只是回显请求参数,确认"已经排队等待
// 写入"——真正的节点要等后台 worker 写完 zone 后,靠下一次 listFiles 才能
// 看到。
export interface UploadAccepted {
  name: string;
  parentId: string | null;
  sizeBytes: number;
}

async function uploadCommit(sha256: string, parentId: string | null, name: string): Promise<UploadAccepted> {
  const res = await adminFetch("/api/v1/files/upload/commit", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ sha256, parentId, name }),
  });
  if (!res.ok) throw await toApiError(res);
  return (await res.json()) as UploadAccepted;
}

// uploadFileBytes 用 XMLHttpRequest 而不是 fetch,因为需要 upload.onprogress
// 事件驱动悬浮上传面板的真实进度条(服务端真实流式接收整个请求体,前端的
// 进度条也应该反映真实的字节传输过程,不是假动画)。sha256 字段必须排在
// file 字段之前发送(服务端用流式 multipart 解析器,不能回看,§4.2)。
function uploadFileBytes(
  sha256: string,
  parentId: string | null,
  file: File,
  onProgress?: (loaded: number, total: number) => void,
): Promise<UploadAccepted> {
  return new Promise((resolve, reject) => {
    const form = new FormData();
    form.append("sha256", sha256);
    if (parentId !== null) form.append("parentId", String(parentId));
    form.append("file", file);

    const xhr = new XMLHttpRequest();
    xhr.open("POST", "/api/v1/files/upload");
    xhr.withCredentials = true;
    if (onProgress) {
      xhr.upload.onprogress = (e) => {
        if (e.lengthComputable) onProgress(e.loaded, e.total);
      };
    }
    xhr.onload = () => {
      if (xhr.status >= 200 && xhr.status < 300) {
        try {
          resolve(JSON.parse(xhr.responseText) as UploadAccepted);
        } catch {
          reject(new ApiError("UNKNOWN", "上传响应格式不正确"));
        }
        return;
      }
      let code = "UNKNOWN";
      let message = `请求失败 (HTTP ${xhr.status})`;
      try {
        const body = JSON.parse(xhr.responseText) as ErrorEnvelope;
        if (body.error?.code) {
          code = body.error.code;
          message = body.error.message ?? message;
        }
      } catch {
        // 响应体不是预期的信封结构,用上面的兜底通用错误。
      }
      reject(new ApiError(code, message));
    };
    xhr.onerror = () => reject(new ApiError("NETWORK", "无法连接到服务器，请检查网络后重试。"));
    xhr.send(form);
  });
}

export interface UploadCallbacks {
  // 前端算 sha256 期间调用一次(原型的"校验中…"状态)。
  onHashing?: () => void;
  // 命中免传快速路径、没有传一个字节就完成时调用(原型的"秒传完成"状态)。
  onInstant?: () => void;
  onProgress?: (loaded: number, total: number) => void;
}

// uploadLanded 检查目标目录下是否已经出现这个文件名。上传接口只回显请求
// 参数,真正的节点由后台 worker 异步写完 zone 才创建,没有专门的任务状态查询
// 接口,前端只能靠反复拉取列表判断“是否已经落地”(docs/slices/16-defer-file-commit.md)。
export async function uploadLanded(parentId: string | null, name: string): Promise<boolean> {
  const res = await listFiles(parentId);
  return res.items.some((it) => it.type === "file" && it.name === name);
}

export async function uploadFile(parentId: string | null, file: File, callbacks?: UploadCallbacks): Promise<UploadAccepted> {
  callbacks?.onHashing?.();
  const sha256 = await sha256HexOf(file);

  try {
    const accepted = await uploadCommit(sha256, parentId, file.name);
    callbacks?.onInstant?.();
    return accepted;
  } catch (err) {
    if (!(err instanceof ApiError) || err.code !== "CACHE_MISS") {
      throw err;
    }
    // 未命中:静默回退到完整上传,不把 CACHE_MISS 展示给用户(§4.1)。
  }

  return uploadFileBytes(sha256, parentId, file, callbacks?.onProgress);
}

// downloadFile 直接导航到接口地址触发浏览器保存对话框;真实文件名来自响应头
// Content-Disposition(§3.6),这里不需要 fetch+blob 那一套。
export function downloadFile(id: string): void {
  const a = document.createElement("a");
  a.href = `/api/v1/files/${id}/content`;
  a.rel = "noopener";
  document.body.appendChild(a);
  a.click();
  a.remove();
}

// ---- 文件预览(docs/slices/35-file-preview.md) ----
// 预览白名单和后端 internal/httpapi/file_handlers.go 的
// previewMIMEByExt/previewTextExt 保持同一份扩展名列表，两处各自维护，
// 改动时需要同步；后端才是真正决定 Content-Type 的一方(§4.1)，这里的
// 白名单只用来决定要不要出现"预览"入口。
export type PreviewKind = "image" | "video" | "audio" | "pdf" | "text";

const PREVIEW_EXT_KIND: Record<string, PreviewKind> = {
  jpg: "image", jpeg: "image", png: "image", gif: "image", webp: "image", bmp: "image", ico: "image",
  mp4: "video", webm: "video",
  mp3: "audio", wav: "audio", ogg: "audio", m4a: "audio",
  pdf: "pdf",
  txt: "text", md: "text", log: "text", json: "text", csv: "text", yaml: "text", yml: "text",
  xml: "text", go: "text", py: "text", js: "text", ts: "text", java: "text", c: "text", cpp: "text",
  h: "text", sh: "text", conf: "text", toml: "text", css: "text", ini: "text",
};

export function previewKindOf(name: string): PreviewKind | null {
  const i = name.lastIndexOf(".");
  if (i < 0) return null;
  return PREVIEW_EXT_KIND[name.slice(i + 1).toLowerCase()] ?? null;
}

// 文本预览大小上限(§1.3):纯前端请求前置判断，用列表里已经带着的
// sizeBytes 就能决定，不需要为此多发一次网络请求。
export const PREVIEW_MAX_TEXT_BYTES = 2 * 1024 * 1024;

export function previewContentUrl(id: string): string {
  return `/api/v1/files/${id}/content?disposition=inline`;
}

export const PREVIEW_STATUS_MESSAGES: Record<number, string> = {
  503: "存放这个文件的设备当前不可用，请稍后重试。",
  404: "这个文件可能已经被删除或移动，请刷新页面后重试。",
};

export const PREVIEW_GENERIC_ERROR = "内容暂时无法读取，请稍后重试。";

// checkPreviewAvailable 给图片/视频/音频/PDF 四类用：先用 HEAD 探活(§3.3,
// 后端 net/http.ServeContent 原生支持 HEAD，不需要额外改动)，成功返回
// null，失败返回对应错误文案；调用方确认成功后再把 <img>/<video>/<audio>/
// <iframe> 的 src 设成 previewContentUrl(id),内容本身交给浏览器原生按需
// 加载,不经过这里。
export async function checkPreviewAvailable(id: string): Promise<string | null> {
  try {
    const res = await adminFetch(previewContentUrl(id), { method: "HEAD" });
    if (res.ok) return null;
    return PREVIEW_STATUS_MESSAGES[res.status] ?? PREVIEW_GENERIC_ERROR;
  } catch {
    return PREVIEW_GENERIC_ERROR;
  }
}

// fetchPreviewText 给文本类预览用：直接读正文。调用方自己按 sizeBytes 和
// PREVIEW_MAX_TEXT_BYTES 提前判断是否超限，超限时根本不应该调用这个函数。
export async function fetchPreviewText(id: string): Promise<string> {
  const res = await adminFetch(previewContentUrl(id));
  if (!res.ok) {
    throw new Error(PREVIEW_STATUS_MESSAGES[res.status] ?? PREVIEW_GENERIC_ERROR);
  }
  return res.text();
}

export interface MoveFileParams {
  name: string;
  parentId: string | null;
}

export async function moveFile(id: string, params: MoveFileParams): Promise<FileNode> {
  const res = await adminFetch(`/api/v1/files/${id}/move`, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(params),
  });
  if (!res.ok) throw await toApiError(res);
  return (await res.json()) as FileNode;
}

export async function deleteFile(id: string): Promise<void> {
  const res = await adminFetch(`/api/v1/files/${id}`, { method: "DELETE" });
  if (!res.ok) throw await toApiError(res);
}

// ---- docs/slices/33-file-share-links.md §4 的分享链接接口 ----
// 只对文件生效。setFileShare 同时承担"生成"和"重新生成"两个交互——不管
// 调用前是否已有活跃分享,效果都是换发一个新 token(替代切片 29"目标状态
// 相同就 no-op"的幂等结论);expiresAt 省略或为 undefined 表示永久有效。
// unsetFileShare 幂等,取消一个本来就没有分享的文件同样成功。

export async function setFileShare(id: string, expiresAt?: string): Promise<FileNode> {
  const res = await adminFetch(`/api/v1/files/${id}/share`, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(expiresAt ? { expiresAt } : {}),
  });
  if (!res.ok) throw await toApiError(res);
  return (await res.json()) as FileNode;
}

export async function unsetFileShare(id: string): Promise<void> {
  const res = await adminFetch(`/api/v1/files/${id}/share`, { method: "DELETE" });
  if (!res.ok) throw await toApiError(res);
}

// ---- docs/slices/22-batch-file-operations.md §4 的批量操作 ----
// 此处封装批量移动和删除；切片 53 的目录/多选打包下载由
// useArchiveDownload 调用 /api/v1/files/archive，两阶段沿用当前可见选择。

export interface BatchMoveParams {
  ids: string[];
  parentId: string | null;
}

export async function batchMoveFiles(params: BatchMoveParams): Promise<FileNode[]> {
  const res = await adminFetch("/api/v1/files/batch/move", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(params),
  });
  if (!res.ok) throw await toApiError(res);
  return (await res.json()) as FileNode[];
}

export async function batchDeleteFiles(ids: string[]): Promise<void> {
  const res = await adminFetch("/api/v1/files/batch/delete", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ ids }),
  });
  if (!res.ok) throw await toApiError(res);
}

// ---- docs/slices/23-recycle-bin.md §4 的回收站接口 ----
// 单条/批量删除(上面的 deleteFile/batchDeleteFiles)从切片 23 起都是软删除,
// 接口路径和响应形状不变,真正的"彻底删除"在这里。

export interface TrashEntry extends FileNode {
  deletedAt: string;
  // parentPath 是软删除那一刻所在目录的路径,纯展示用,不代表还原目标
  // 仍然存在(原目录可能之后又被删除,还原时由后端判定)。
  parentPath: string;
}

export interface ListTrashResult {
  items: TrashEntry[];
  total: number;
}

// listTrash 只列出回收站"顶层项"——文件夹整体删除时,它内部的子项不会单独
// 出现在这里(docs/slices/23-recycle-bin.md §5),page/pageSize 都不传时返回
// 全部条目,和 listFiles 同一套约定。
export async function listTrash(page?: number, pageSize?: number): Promise<ListTrashResult> {
  const params = new URLSearchParams();
  if (page !== undefined) params.set("page", String(page));
  if (pageSize !== undefined) params.set("pageSize", String(pageSize));
  const qs = params.toString();
  const path = qs ? `/api/v1/files/trash?${qs}` : "/api/v1/files/trash";
  const res = await adminFetch(path);
  if (!res.ok) throw await toApiError(res);
  return (await res.json()) as ListTrashResult;
}

// restoreFiles 是全有全无:任意一个 id 还原失败(找不到、原位置同名冲突等),
// 整批都不生效,不返回部分成功的结果。
export async function restoreFiles(ids: string[]): Promise<FileNode[]> {
  const res = await adminFetch("/api/v1/files/trash/restore", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ ids }),
  });
  if (!res.ok) throw await toApiError(res);
  return (await res.json()) as FileNode[];
}

// purgeFiles 物理删除回收站里的指定项,对已经不在回收站/不存在的 id 也容忍
// (幂等),不要求"顶层项"。
export async function purgeFiles(ids: string[]): Promise<void> {
  const res = await adminFetch("/api/v1/files/trash/purge", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ ids }),
  });
  if (!res.ok) throw await toApiError(res);
}

export async function emptyTrash(): Promise<void> {
  const res = await adminFetch("/api/v1/files/trash/empty", { method: "POST" });
  if (!res.ok) throw await toApiError(res);
}
