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

// ---- docs/slices/45-gc-execution-progress.md §4 的分块 NDJSON 流式响应
// 读取帮手,浅 GC/深 GC 两个执行接口共用。响应体按 "\n" 拆行,每行独立
// JSON.parse,tolerant 于 chunk 边界切碎一行(留到下一块再拼)。onLine 对
// 每一行调用一次,返回 true 表示这一行是终止行。

// GCStreamDisconnected 对应已确认的设计决策"客户端断线不中止服务端执行"
// (docs/slices/45-gc-execution-progress.md §3):流在收到终止行之前就结束
// (网络中断,不是服务端主动关闭),这不等于"失败"——服务端可能还在继续跑,
// 甚至已经跑完成功了,调用方要能把这种情况和真正的失败区分开,不能提示
// "失败了"。
export class GCStreamDisconnected extends Error {
  constructor() {
    super("GC 执行流在收到最终结果前断开，无法确认执行结果");
    this.name = "GCStreamDisconnected";
  }
}

async function readGCStream(res: Response, onLine: (line: Record<string, unknown>) => boolean): Promise<void> {
  const reader = res.body?.getReader();
  if (!reader) throw new GCStreamDisconnected();
  const decoder = new TextDecoder();
  let buffer = "";
  try {
    for (;;) {
      let chunk: ReadableStreamReadResult<Uint8Array>;
      try {
        chunk = await reader.read();
      } catch {
        throw new GCStreamDisconnected();
      }
      buffer += chunk.done ? decoder.decode() : decoder.decode(chunk.value, { stream: true });
      const lines = buffer.split("\n");
      buffer = lines.pop() ?? "";
      if (chunk.done && buffer.trim()) lines.push(buffer);
      for (const rawLine of lines) {
        if (!rawLine.trim()) continue;
        let line: Record<string, unknown>;
        try {
          line = JSON.parse(rawLine) as Record<string, unknown>;
          if (!line || typeof line !== "object") throw new Error();
        } catch {
          throw new GCStreamDisconnected();
        }
        // 终止事件即是权威结果，不再等待 EOF，也不让之后的断流覆盖结果。
        // 回调中的明确服务端失败保持原有类型，不转换成未知。
        if (onLine(line)) return;
      }
      if (chunk.done) throw new GCStreamDisconnected();
    }
  } finally {
    // 取消本地读取不代表取消服务端 GC；清理错误不能覆盖已知结果。
    void reader.cancel().catch(() => {});
    reader.releaseLock();
  }
}

// isStreamedResponse 区分"真的进入了流式模式"(Content-Type: application/
// x-ndjson)和"根本没有 zone 需要处理,后端走的还是一次性 JSON"(docs/slices/
// 45-gc-execution-progress.md §4:onProgress 从未被调用过的情况)——两种
// 响应体形状不同,必须先分流,不能都当 NDJSON 解析。
function isStreamedResponse(res: Response): boolean {
  return res.headers.get("Content-Type")?.startsWith("application/x-ndjson") ?? false;
}

// ---- docs/slices/13-shallow-gc.md §4/docs/slices/45-gc-execution-progress.md
// §4 的浅 GC 手动触发接口 ----

export interface ShallowGCResult {
  zonesReclaimed: number;
  bytesReclaimed: number;
}

// GCProgress 是执行流中间进度事件:"scanning" 对应浅 GC 清理死内容阶段
// (总数未知),"progress" 是 done/total 已知之后的每一步。
export type GCProgress = { phase: "scanning" } | { phase: "progress"; done: number; total: number };

// ShallowGCFailedError 包装浅 GC 执行流中途失败的终止行(type:"error")——
// code/message 是过去 mapGCError 映射到 409/500 的同一套文案,现在只能
// 通过流的最后一行表达;zonesReclaimed/bytesReclaimed 是失败前已经真实
// 回收的部分,和深 GC 的 partial 语义对齐。
export class ShallowGCFailedError extends Error {
  code: string;
  zonesReclaimed: number;
  bytesReclaimed: number;
  constructor(code: string, message: string, zonesReclaimed: number, bytesReclaimed: number) {
    super(message);
    this.name = "ShallowGCFailedError";
    this.code = code;
    this.zonesReclaimed = zonesReclaimed;
    this.bytesReclaimed = bytesReclaimed;
  }
}

export async function runShallowGC(onProgress?: (progress: GCProgress) => void): Promise<ShallowGCResult> {
  const res = await adminFetch("/api/v1/admin/gc/run", { method: "POST" }).catch(() => { throw new GCStreamDisconnected(); });
  if (!res.ok) throw await toApiError(res);
  if (!isStreamedResponse(res)) {
    // touched 总数为零,没有 zone 需要处理——完全等同切片 13 原来的一次性
    // JSON 成功路径。
    return (await res.json().catch(() => { throw new GCStreamDisconnected(); })) as ShallowGCResult;
  }
  let result: ShallowGCResult | null = null;
  await readGCStream(res, (line) => {
    switch (line.type) {
      case "scanning":
        onProgress?.({ phase: "scanning" });
        return false;
      case "progress":
        onProgress?.({ phase: "progress", done: (line.done as number) ?? 0, total: (line.total as number) ?? 0 });
        return false;
      case "result":
        result = { zonesReclaimed: (line.zonesReclaimed as number) ?? 0, bytesReclaimed: (line.bytesReclaimed as number) ?? 0 };
        return true;
      case "error":
        throw new ShallowGCFailedError(
          line.code as string,
          line.message as string,
          (line.zonesReclaimed as number) ?? 0,
          (line.bytesReclaimed as number) ?? 0,
        );
      default:
        return false;
    }
  });
  return result ?? { zonesReclaimed: 0, bytesReclaimed: 0 };
}

// ---- docs/slices/14-zone-usage.md §4 的 Zone 用量只读快照接口 ----

// gcInProgress 是 docs/slices/45-gc-execution-progress.md 补充确认的字段:
// 是否已经有一个浅/深 GC 在执行中(不区分是哪一种),和 available 是两件独立
// 的事,两种响应形状都带。调用方据此把"手动回收空间"/"执行深度回收"两个
// 按钮都禁用,不需要具体进度,只是防止重复发起(服务端 409 GC_ALREADY_RUNNING
// 是兜底,这里是不让请求发出去)。
export type ZoneUsage =
  | { available: false; gcInProgress: boolean }
  | {
      available: true;
      gcInProgress: boolean;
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

// runDeepGC 的 onProgress 里的 total 是服务端算出的实际候选处理数量,可能
// 比传入的 count 小(候选池比 count 小的情况),调用方要以流里报的 total 为
// 准,不能假设已经从自己的请求参数里知道(docs/slices/
// 45-gc-execution-progress.md §4)。深 GC 不需要浅 GC 那种 "scanning" 不
// 确定态——count 是管理员自己填的,一开始就知道分母。
export async function runDeepGC(
  thresholdPercent: number,
  count: number,
  onProgress?: (progress: { done: number; total: number }) => void,
): Promise<DeepGCResult> {
  const res = await adminFetch("/api/v1/admin/gc/deep/run", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ threshold: thresholdPercent, count }),
  }).catch(() => { throw new GCStreamDisconnected(); });
  if (!res.ok) throw await toApiError(res);
  if (!isStreamedResponse(res)) {
    // 本次实际候选处理数量为零——完全等同切片 17 原来的一次性 JSON 成功
    // 路径(reclaimed=0,failed=false)。
    return (await res.json().catch(() => { throw new GCStreamDisconnected(); })) as DeepGCResult;
  }
  let result: DeepGCResult | null = null;
  await readGCStream(res, (line) => {
    if (line.type === "progress") {
      onProgress?.({ done: (line.done as number) ?? 0, total: (line.total as number) ?? 0 });
      return false;
    }
    if (line.type === "result") {
      result = {
        reclaimed: (line.reclaimed as number) ?? 0,
        bytesReclaimed: (line.bytesReclaimed as number) ?? 0,
        failed: Boolean(line.failed),
        failedAtIndex: line.failedAtIndex as number | undefined,
        errorMessage: line.errorMessage as string | undefined,
      };
      return true;
    }
    return false;
  });
  return result ?? { reclaimed: 0, bytesReclaimed: 0, failed: false };
}
