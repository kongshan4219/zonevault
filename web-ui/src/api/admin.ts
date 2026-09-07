// docs/slices/04-admin-console.md §5 起的后台聚合接口:用户管理、看板汇总、
// 浅/深 GC、Zone 用量——都要求管理员权限,且都不属于设备或文件这两个更具体
// 的业务域,归在一起。

import { adminFetch, toApiError } from "./client";

// ---- docs/slices/04-admin-console.md §5 的后台用户管理接口 ----
// 下面这组函数比其它 API 多了一个共享的 adminFetch 包装,是因为这里有六个
// 结构几乎一样的调用,重复六份 try/catch 比抽一个小 helper 更难读。

export type UserState = "ACTIVE" | "DISABLED";
export type UserStatusFilter = "all" | "active" | "disabled" | "locked";

export interface AdminUser {
  id: string;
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

export async function setUserEnabled(id: string, enabled: boolean): Promise<void> {
  const res = await adminFetch(`/api/v1/admin/users/${id}/${enabled ? "enable" : "disable"}`, {
    method: "POST",
  });
  if (!res.ok) throw await toApiError(res);
}

export async function setUserRole(id: string, isAdmin: boolean): Promise<void> {
  const res = await adminFetch(`/api/v1/admin/users/${id}/role`, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ isAdmin }),
  });
  if (!res.ok) throw await toApiError(res);
}

// resetUserPassword 返回后端新生成的一次性明文密码(docs/slices/04-admin-console.md
// §4.6):只在这一次调用里出现,调用方展示给管理员一次后不再能找回。
export async function resetUserPassword(id: string): Promise<string> {
  const res = await adminFetch(`/api/v1/admin/users/${id}/reset-password`, {
    method: "POST",
  });
  if (!res.ok) throw await toApiError(res);
  const body = (await res.json()) as { password?: string };
  return body.password ?? "";
}

// unlockUser 同时清零锁定截止时间和失败次数(docs/slices/12-admin-unlock.md §5),
// 与账号自然到期后的既有行为一致。
export async function unlockUser(id: string): Promise<void> {
  const res = await adminFetch(`/api/v1/admin/users/${id}/unlock`, {
    method: "POST",
  });
  if (!res.ok) throw await toApiError(res);
}

// ---- docs/slices/11-admin-dashboard.md §4 的后台看板聚合接口 ----

export interface OverviewResponse {
  devices: { total: number; ok: number; abnormal: number };
  users: { total: number; active: number; disabled: number; locked: number };
  files: { total: number };
  storage: { logicalBytes: number; physicalBytes: number };
  uploadQueue: { taskCount: number; pendingBytes: number };
  // trash 是切片 23 新增字段:已软删除但尚未彻底删除的节点占用(docs/slices/
  // 23-recycle-bin.md §4)。
  trash: { itemCount: number; bytes: number };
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
      // docs/slices/32-zone-invalid-data-visibility.md §4:字节精确统计的
      // 无效数据,覆盖范围包含 reclaimableZones/reclaimableBytes 对应的整
      // zone 部分,两者不可相加。
      invalidZones: number;
      invalidBytes: number;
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
