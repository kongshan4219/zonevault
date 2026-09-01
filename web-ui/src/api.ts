// docs/slices/01-login.md §5 里那套版本化 HTTP API 的一个轻量客户端。
// 每个接口返回的错误信封结构都一样:{ error: { code, message, lockedUntil? } }。

export class ApiError extends Error {
  code: string;
  lockedUntil?: string;

  constructor(code: string, message: string, lockedUntil?: string) {
    super(message);
    this.code = code;
    this.lockedUntil = lockedUntil;
  }
}

interface ErrorEnvelope {
  error?: {
    code?: string;
    message?: string;
    lockedUntil?: string;
  };
}

async function toApiError(res: Response): Promise<ApiError> {
  try {
    const body = (await res.json()) as ErrorEnvelope;
    if (body.error?.code) {
      return new ApiError(body.error.code, body.error.message ?? "", body.error.lockedUntil);
    }
  } catch {
    // 响应体不是预期的信封结构;走到下面的兜底通用错误。
  }
  return new ApiError("UNKNOWN", `请求失败 (HTTP ${res.status})`);
}

// mustChangePassword(docs/slices/19-web-change-password.md §1)为 true 时,
// 前端要强制跳转到改密页——登录本身不再因为这个原因失败。
export interface LoginResult {
  isAdmin: boolean;
  isSuperAdmin: boolean;
  mustChangePassword: boolean;
}

// SessionResult 比 LoginResult 多一个 username:登录时前端已经有表单里刚
// 输入的用户名,刷新场景走的是这个接口,前端没有其它来源能拿到用户名
// (docs/slices/03-session-restore.md §4)。
export interface SessionResult {
  username: string;
  isAdmin: boolean;
  isSuperAdmin: boolean;
  mustChangePassword: boolean;
}

export async function login(username: string, password: string): Promise<LoginResult> {
  let res: Response;
  try {
    res = await fetch("/api/v1/auth/login", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      credentials: "same-origin",
      body: JSON.stringify({ username, password }),
    });
  } catch {
    throw new ApiError("NETWORK", "无法连接到服务器，请检查网络后重试。");
  }
  if (!res.ok) {
    throw await toApiError(res);
  }
  const body = (await res.json()) as Partial<LoginResult>;
  return {
    isAdmin: body.isAdmin === true,
    isSuperAdmin: body.isSuperAdmin === true,
    mustChangePassword: body.mustChangePassword === true,
  };
}

// checkSession 用浏览器自动带上的现有 zv_session Cookie 做无感校验
// (docs/slices/03-session-restore.md §5)。401 走 toApiError 抛出
// ApiError("NOT_AUTHENTICATED", ...),调用方按这个 code 区分"未登录"和真正
// 的网络错误。
export async function checkSession(): Promise<SessionResult> {
  let res: Response;
  try {
    res = await fetch("/api/v1/auth/session", {
      method: "GET",
      credentials: "same-origin",
    });
  } catch {
    throw new ApiError("NETWORK", "无法连接到服务器，请检查网络后重试。");
  }
  if (!res.ok) {
    throw await toApiError(res);
  }
  const body = (await res.json()) as Partial<SessionResult>;
  return {
    username: body.username ?? "",
    isAdmin: body.isAdmin === true,
    isSuperAdmin: body.isSuperAdmin === true,
    mustChangePassword: body.mustChangePassword === true,
  };
}

export async function logout(): Promise<void> {
  try {
    await fetch("/api/v1/auth/logout", {
      method: "POST",
      credentials: "same-origin",
    });
  } catch {
    // 尽力而为即可:占位视图无论如何都会切回登录表单(见
    // PlaceholderHome),这里网络请求失败只是意味着下一次受保护请求带的是
    // 一个过期 Cookie,而不是完全没有 Cookie。
  }
}

// changePassword 实现 docs/slices/19-web-change-password.md §4 的
// POST /api/v1/auth/change-password。用 adminFetch 是因为它是这个文件里现成
// 的"带凭据 fetch + 统一错误转换"包装,和是不是管理员接口无关。
export async function changePassword(currentPassword: string, newPassword: string): Promise<void> {
  const res = await adminFetch("/api/v1/auth/change-password", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ currentPassword, newPassword }),
  });
  if (!res.ok) throw await toApiError(res);
}

// ---- docs/slices/04-admin-console.md §5 的后台用户管理接口 ----
// 下面这组函数比上面三个多了一个共享的 adminFetch 包装,是因为这里有六个
// 结构几乎一样的调用,重复六份 try/catch 比抽一个小 helper 更难读;上面
// login/checkSession/logout 已经各自独立成型,不在这次改动里顺手合并。

async function adminFetch(path: string, init?: RequestInit): Promise<Response> {
  try {
    return await fetch(path, { credentials: "same-origin", ...init });
  } catch {
    throw new ApiError("NETWORK", "无法连接到服务器，请检查网络后重试。");
  }
}

export type UserState = "ACTIVE" | "DISABLED";
export type UserStatusFilter = "all" | "active" | "disabled" | "locked";

export interface AdminUser {
  id: number;
  username: string;
  isAdmin: boolean;
  state: UserState;
  locked: boolean;
  lockedUntil: string | null;
  lastLoginAt: string | null;
  createdAt: string;
}

export interface ListUsersParams {
  q?: string;
  status?: UserStatusFilter;
  page?: number;
  pageSize?: number;
}

export interface ListUsersResult {
  items: AdminUser[];
  total: number;
}

export async function listUsers(params: ListUsersParams): Promise<ListUsersResult> {
  const q = new URLSearchParams();
  if (params.q) q.set("q", params.q);
  if (params.status) q.set("status", params.status);
  if (params.page) q.set("page", String(params.page));
  if (params.pageSize) q.set("pageSize", String(params.pageSize));
  const res = await adminFetch(`/api/v1/admin/users?${q.toString()}`);
  if (!res.ok) throw await toApiError(res);
  return (await res.json()) as ListUsersResult;
}

export interface CreateUserParams {
  username: string;
  password: string;
  isAdmin: boolean;
  mustChangePassword: boolean;
}

export async function createUser(params: CreateUserParams): Promise<AdminUser> {
  const res = await adminFetch("/api/v1/admin/users", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(params),
  });
  if (!res.ok) throw await toApiError(res);
  return (await res.json()) as AdminUser;
}

export async function setUserEnabled(id: number, enabled: boolean): Promise<void> {
  const res = await adminFetch(`/api/v1/admin/users/${id}/${enabled ? "enable" : "disable"}`, {
    method: "POST",
  });
  if (!res.ok) throw await toApiError(res);
}

export async function setUserRole(id: number, isAdmin: boolean): Promise<void> {
  const res = await adminFetch(`/api/v1/admin/users/${id}/role`, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ isAdmin }),
  });
  if (!res.ok) throw await toApiError(res);
}

// resetUserPassword 返回后端新生成的一次性明文密码(docs/slices/04-admin-console.md
// §4.6):只在这一次调用里出现,调用方展示给管理员一次后不再能找回。
export async function resetUserPassword(id: number): Promise<string> {
  const res = await adminFetch(`/api/v1/admin/users/${id}/reset-password`, {
    method: "POST",
  });
  if (!res.ok) throw await toApiError(res);
  const body = (await res.json()) as { password?: string };
  return body.password ?? "";
}

// unlockUser 同时清零锁定截止时间和失败次数(docs/slices/12-admin-unlock.md §5),
// 与账号自然到期后的既有行为一致。
export async function unlockUser(id: number): Promise<void> {
  const res = await adminFetch(`/api/v1/admin/users/${id}/unlock`, {
    method: "POST",
  });
  if (!res.ok) throw await toApiError(res);
}

// ---- docs/slices/06-device-discovery.md §4 的设备发现与登记接口 ----

export type DeviceType = "hm-smr" | "nvme" | "sata" | "other" | "unknown";
export type DeviceStatus = "missing" | "unmounted" | "not-zonefs" | "bad-layout" | "not-writable" | "ok";

// ScanItem 是宽松扫描(GET .../devices/scan)的一行,对应 3.4 节:任一字段
// 读失败在后端就已经降级(型号空字符串、容量 0),前端不需要再判断"读失败"
// 这件事本身。
export interface ScanItem {
  devicePath: string;
  type: DeviceType;
  model: string;
  capacityBytes: number;
  registered: boolean;
}

export async function scanDevices(): Promise<ScanItem[]> {
  const res = await adminFetch("/api/v1/admin/devices/scan");
  if (!res.ok) throw await toApiError(res);
  const body = (await res.json()) as { items?: ScanItem[] };
  return body.items ?? [];
}

// ProbeResult 是严格探测(GET .../devices/probe)的结果,对应 3.5 节。
// type != "hm-smr" 或 deviceId/serial 均取不到都不是错误,后端仍然正常
// 返回;前端据此决定"登记此设备"按钮是否禁用(3.5 节两条禁用原因)。
export interface ProbeResult {
  devicePath: string;
  type: DeviceType;
  deviceId: string;
  serial: string;
  model: string;
  vendor: string;
  capacityBytes: number;
  zoneSizeBytes: number;
  nrZones: number;
  maxOpenZones: number;
  logicalBlockSize: number;
  mountPoint: string | null;
  registered: boolean;
}

export async function probeDevice(devicePath: string): Promise<ProbeResult> {
  const q = new URLSearchParams({ devicePath });
  const res = await adminFetch(`/api/v1/admin/devices/probe?${q.toString()}`);
  if (!res.ok) throw await toApiError(res);
  return (await res.json()) as ProbeResult;
}

// Device 是已登记设备一行(GET .../devices),对应 3.2 节的登记身份字段加上
// 实时计算的 status(3.3 节六值)。
export interface Device {
  id: number;
  deviceId: string;
  devicePath: string;
  serial: string | null;
  model: string | null;
  vendor: string | null;
  capacityBytes: number;
  zoneSizeBytes: number;
  nrZones: number;
  maxOpenZones: number;
  logicalBlockSize: number;
  registeredAt: string;
  status: DeviceStatus;
}

export async function listDevices(): Promise<Device[]> {
  const res = await adminFetch("/api/v1/admin/devices");
  if (!res.ok) throw await toApiError(res);
  const body = (await res.json()) as { items?: Device[] };
  return body.items ?? [];
}

// RegisterDeviceParams 只带路径和探测详情里已经拿到的 deviceId(3.6 节:
// 登记不是表单,其余身份字段全部由服务端重新探测得到,不信任客户端在扫描时
// 读到的旧值)。
export interface RegisterDeviceParams {
  devicePath: string;
  deviceId: string;
}

export async function registerDevice(params: RegisterDeviceParams): Promise<Device> {
  const res = await adminFetch("/api/v1/admin/devices", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(params),
  });
  if (!res.ok) throw await toApiError(res);
  return (await res.json()) as Device;
}

// CheckItem 是详情页校验清单的一项;ok 为 null 表示"上一项未通过,不适用"
// (3.3 节)。
export interface CheckItem {
  ok: boolean | null;
  detail: string;
}

export interface DeviceChecks {
  mounted: CheckItem;
  zonefs: CheckItem;
  layout: CheckItem;
  writable: CheckItem;
}

export interface DeviceDetail extends Device {
  mountPoint: string | null;
  checks: DeviceChecks;
  serviceUid: number;
  serviceGid: number;
}

export async function getDeviceDetail(id: number): Promise<DeviceDetail> {
  const res = await adminFetch(`/api/v1/admin/devices/${id}`);
  if (!res.ok) throw await toApiError(res);
  return (await res.json()) as DeviceDetail;
}

export async function unregisterDevice(id: number): Promise<void> {
  const res = await adminFetch(`/api/v1/admin/devices/${id}`, { method: "DELETE" });
  if (!res.ok) throw await toApiError(res);
}

// formatDevice 是切片 07 唯一的新设备接口。客户端只提交卷标;设备路径、
// uid/gid、权限及执行前实时状态全部由服务端确定。
export async function formatDevice(id: number, label: string): Promise<void> {
  const res = await adminFetch(`/api/v1/admin/devices/${id}/format`, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ label }),
  });
  if (!res.ok) throw await toApiError(res);
}

// ---- docs/slices/08-file-browser.md §4 的文件管理占位接口 ----
// 后端只维护一棵按用户隔离的内存目录树,不接触真实 zonefs 读写(§3.2);真实
// 存储引擎留给后续切片。这组函数是"我的文件"页面(HomeShell)的数据来源。

export type FileNodeType = "folder" | "file";

// docs/slices/16-defer-file-commit.md:文件节点不再有 pending 中间态——能
// 出现在这里的文件必然已经写完 zone,不再带 status 字段。
export interface FileNode {
  id: number;
  name: string;
  type: FileNodeType;
  sizeBytes: number;
  modifiedAt: string;
}

export interface FolderRef {
  id: number;
  name: string;
  parentId: number | null;
}

export interface ListFilesResult {
  folder: FolderRef | null;
  items: FileNode[];
}

export async function listFiles(parentId: number | null): Promise<ListFilesResult> {
  const path = parentId !== null ? `/api/v1/files?parentId=${parentId}` : "/api/v1/files";
  const res = await adminFetch(path);
  if (!res.ok) throw await toApiError(res);
  return (await res.json()) as ListFilesResult;
}

export async function createFolder(parentId: number | null, name: string): Promise<FileNode> {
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

async function sha256HexOf(file: File): Promise<string> {
  const buf = await file.arrayBuffer();
  const digest = await crypto.subtle.digest("SHA-256", buf);
  return Array.from(new Uint8Array(digest))
    .map((b) => b.toString(16).padStart(2, "0"))
    .join("");
}

// UploadAccepted 是上传接口的成功响应(docs/slices/16-defer-file-commit.md
// §4):这一刻还没有真正的文件节点,只是回显请求参数,确认"已经排队等待
// 写入"——真正的节点要等后台 worker 写完 zone 后,靠下一次 listFiles 才能
// 看到。
export interface UploadAccepted {
  name: string;
  parentId: number | null;
  sizeBytes: number;
}

async function uploadCommit(sha256: string, parentId: number | null, name: string): Promise<UploadAccepted> {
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
  parentId: number | null,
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
export async function uploadLanded(parentId: number | null, name: string): Promise<boolean> {
  const res = await listFiles(parentId);
  return res.items.some((it) => it.type === "file" && it.name === name);
}

export async function uploadFile(parentId: number | null, file: File, callbacks?: UploadCallbacks): Promise<UploadAccepted> {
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
export function downloadFile(id: number): void {
  const a = document.createElement("a");
  a.href = `/api/v1/files/${id}/content`;
  a.rel = "noopener";
  document.body.appendChild(a);
  a.click();
  a.remove();
}

export interface MoveFileParams {
  name: string;
  parentId: number | null;
}

export async function moveFile(id: number, params: MoveFileParams): Promise<FileNode> {
  const res = await adminFetch(`/api/v1/files/${id}/move`, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(params),
  });
  if (!res.ok) throw await toApiError(res);
  return (await res.json()) as FileNode;
}

export async function deleteFile(id: number): Promise<void> {
  const res = await adminFetch(`/api/v1/files/${id}`, { method: "DELETE" });
  if (!res.ok) throw await toApiError(res);
}

// ---- docs/slices/11-admin-dashboard.md §4 的后台看板聚合接口 ----

export interface OverviewResponse {
  devices: { total: number; ok: number; abnormal: number };
  users: { total: number; active: number; disabled: number; locked: number };
  files: { total: number };
  storage: { logicalBytes: number; physicalBytes: number };
  uploadQueue: { taskCount: number; pendingBytes: number };
}

export async function getOverview(): Promise<OverviewResponse> {
  const res = await adminFetch("/api/v1/admin/overview");
  if (!res.ok) throw await toApiError(res);
  return (await res.json()) as OverviewResponse;
}

// ---- docs/slices/13-shallow-gc.md §4 的浅 GC 手动触发接口 ----

export interface ShallowGCResult {
  zonesReclaimed: number;
  bytesReclaimed: number;
}

export async function runShallowGC(): Promise<ShallowGCResult> {
  const res = await adminFetch("/api/v1/admin/gc/run", { method: "POST" });
  if (!res.ok) throw await toApiError(res);
  return (await res.json()) as ShallowGCResult;
}

// ---- docs/slices/14-zone-usage.md §4 的 Zone 用量只读快照接口 ----

export type ZoneUsage =
  | { available: false }
  | {
      available: true;
      devicePath: string;
      totalZones: number;
      idleZones: number;
      partialZones: number;
      fullZones: number;
      reclaimableZones: number;
      reclaimableBytes: number;
    };

export async function getZoneUsage(): Promise<ZoneUsage> {
  const res = await adminFetch("/api/v1/admin/zones/usage");
  if (!res.ok) throw await toApiError(res);
  return (await res.json()) as ZoneUsage;
}

// ---- docs/slices/17-deep-gc.md §4 的深度回收（压缩）接口,均要求超级管理员 ----

export type DeepGCCandidates = { available: false } | { available: true; candidateZones: number; estimatedBytes: number };

export async function getDeepGCCandidates(thresholdPercent: number): Promise<DeepGCCandidates> {
  const res = await adminFetch(`/api/v1/admin/gc/deep/candidates?threshold=${thresholdPercent}`);
  if (!res.ok) throw await toApiError(res);
  return (await res.json()) as DeepGCCandidates;
}

// DeepGCResult 的 failedAtIndex/errorMessage 只在 failed=true 时有值(§3.5)。
export interface DeepGCResult {
  reclaimed: number;
  bytesReclaimed: number;
  failed: boolean;
  failedAtIndex?: number;
  errorMessage?: string;
}

export async function runDeepGC(thresholdPercent: number, count: number): Promise<DeepGCResult> {
  const res = await adminFetch("/api/v1/admin/gc/deep/run", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ threshold: thresholdPercent, count }),
  });
  if (!res.ok) throw await toApiError(res);
  return (await res.json()) as DeepGCResult;
}
