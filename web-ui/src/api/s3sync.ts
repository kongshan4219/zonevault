// docs/slices/36-s3-bucket-sync.md §4.4 的 S3 桶双向同步 Web 管理接口。
// 每个用户只能看到/操作自己的同步目标,不接受指定别的用户。

import { adminFetch, toApiError } from "./client";

export interface S3SyncTarget {
  id: string;
  bucketId: string;
  bucketName: string;
  endpoint: string;
  remoteBucket: string;
  // SigV4 签名区域,留空按 us-east-1 处理(§3.3,用户已确认补上,见设计
  // 文档 §6)。列表/详情接口总是回显实际生效的值(留空时就是 "us-east-1"
  // 本身),不会回显空字符串。
  region: string;
  // 定时同步(docs/slices/37-s3-scheduled-sync.md §3.1/§4.2):默认关闭,
  // 开启时按固定间隔(分钟)自动执行,不弹出预览/首次同步确认。
  scheduleEnabled: boolean;
  scheduleIntervalMinutes: number;
  accessKeyId: string;
  lastSyncAt: string | null;
  lastSyncFailed: boolean;
}

export async function listS3SyncTargets(): Promise<S3SyncTarget[]> {
  const res = await adminFetch("/api/v1/s3-sync/targets");
  if (!res.ok) throw await toApiError(res);
  const body = (await res.json()) as { items: S3SyncTarget[] };
  return body.items;
}

export interface CreateS3SyncTargetInput {
  bucketId: string;
  endpoint: string;
  remoteBucket: string;
  // 选填,留空按 us-east-1 处理。
  region: string;
  // 定时同步选填,scheduleEnabled=false 时 scheduleIntervalMinutes 不参与
  // 校验(§3.1)。
  scheduleEnabled: boolean;
  scheduleIntervalMinutes: number;
  accessKeyId: string;
  secretAccessKey: string;
}

export async function createS3SyncTarget(input: CreateS3SyncTargetInput): Promise<S3SyncTarget> {
  const res = await adminFetch("/api/v1/s3-sync/targets", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(input),
  });
  if (!res.ok) throw await toApiError(res);
  return (await res.json()) as S3SyncTarget;
}

export interface UpdateS3SyncTargetInput {
  endpoint: string;
  remoteBucket: string;
  // 选填,留空按 us-east-1 处理——和 secretAccessKey 不是同一种"留空"
  // 语义,不是"保留原值"。
  region: string;
  // 和 region 一样每次都按传入值覆盖,不是"保留原值"的语义。
  scheduleEnabled: boolean;
  scheduleIntervalMinutes: number;
  accessKeyId: string;
  // 留空字符串 = 不修改已保存的密钥(§3.3)。
  secretAccessKey: string;
}

export async function updateS3SyncTarget(id: string, input: UpdateS3SyncTargetInput): Promise<S3SyncTarget> {
  const res = await adminFetch(`/api/v1/s3-sync/targets/${id}`, {
    method: "PATCH",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(input),
  });
  if (!res.ok) throw await toApiError(res);
  return (await res.json()) as S3SyncTarget;
}

export async function deleteS3SyncTarget(id: string): Promise<void> {
  const res = await adminFetch(`/api/v1/s3-sync/targets/${id}`, { method: "DELETE" });
  if (!res.ok) throw await toApiError(res);
}

export interface TestConnectionInput {
  endpoint: string;
  remoteBucket: string;
  // 选填,留空按 us-east-1 处理,和 endpoint/remoteBucket/accessKeyId 一样
  // 用表单当前值,不是库里的旧值(§4.3)。
  region: string;
  accessKeyId: string;
  // 编辑场景可以省略(空字符串代入已存库的密钥,§4.3);新建场景必填。
  secretAccessKey: string;
}

export async function testS3SyncConnectionNew(input: TestConnectionInput): Promise<void> {
  const res = await adminFetch("/api/v1/s3-sync/targets/test-connection", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(input),
  });
  if (!res.ok) throw await toApiError(res);
}

export async function testS3SyncConnectionExisting(id: string, input: TestConnectionInput): Promise<void> {
  const res = await adminFetch(`/api/v1/s3-sync/targets/${id}/test-connection`, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(input),
  });
  if (!res.ok) throw await toApiError(res);
}

export interface S3SyncConflict {
  key: string;
  conflictCopyKey: string;
}

export interface S3SyncFailure {
  key: string;
  reason: string;
}

export interface S3SyncRunResult {
  isFirstSync: boolean;
  uploaded: number;
  downloaded: number;
  deletedLocal: number;
  deletedRemote: number;
  conflicts: S3SyncConflict[];
  failed: S3SyncFailure[];
}

// 同步阻塞至执行完成才返回(§4.1 决策 1),调用方要给这个请求配一个足够长
// 的超时/不设超时,不能按普通接口的短超时处理。
export async function runS3Sync(id: string): Promise<S3SyncRunResult> {
  const res = await adminFetch(`/api/v1/s3-sync/targets/${id}/run`, { method: "POST" });
  if (!res.ok) throw await toApiError(res);
  return (await res.json()) as S3SyncRunResult;
}

// S3SyncPreviewResult 是只读预览接口(§3.4/§4.4,用户已确认补上,见设计
// 文档 §6)的响应形状:字段和 S3SyncRunResult 同一套,但没有 failed——
// 预览只比对不执行,还没有真正尝试传输,无从谈起失败。
export interface S3SyncPreviewResult {
  isFirstSync: boolean;
  uploaded: number;
  downloaded: number;
  deletedLocal: number;
  deletedRemote: number;
  conflicts: S3SyncConflict[];
}

// previewS3Sync 只比对不执行,供"同步预览"弹窗展示真实的比对计数——两次
// 调用之间远端可能变化,数字允许有轻微误差(对齐 17-deep-gc
// candidates/run 分离的先例,§4.4 已确认)。
export async function previewS3Sync(id: string): Promise<S3SyncPreviewResult> {
  const res = await adminFetch(`/api/v1/s3-sync/targets/${id}/preview`);
  if (!res.ok) throw await toApiError(res);
  return (await res.json()) as S3SyncPreviewResult;
}
