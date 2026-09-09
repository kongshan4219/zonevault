// docs/slices/36-s3-bucket-sync.md §4.4 的 S3 桶双向同步 Web 管理接口。
// 每个用户只能看到/操作自己的同步目标,不接受指定别的用户。

import { adminFetch, toApiError } from "./client";

export interface S3SyncTarget {
  id: string;
  bucketId: string;
  bucketName: string;
  endpoint: string;
  remoteBucket: string;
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
