// docs/slices/25-s3-endpoint-and-buckets.md §4.1 的 S3 密钥/桶 Web 管理接口。
// 每个用户只能看到/操作自己的密钥和桶,不接受指定别的用户。

import { ApiError, adminFetch, toApiError } from "./client";

export interface S3Credential {
  id: string;
  accessKeyId: string;
  note: string;
  createdAt: string;
  lastUsedAt: string | null;
}

export interface S3CredentialCreated extends S3Credential {
  secretAccessKey: string;
}

export async function listS3Credentials(): Promise<S3Credential[]> {
  const res = await adminFetch("/api/v1/s3/credentials");
  if (!res.ok) throw await toApiError(res);
  const body = (await res.json()) as { items: S3Credential[] };
  return body.items;
}

export async function createS3Credential(note: string): Promise<S3CredentialCreated> {
  const res = await adminFetch("/api/v1/s3/credentials", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ note }),
  });
  if (!res.ok) throw await toApiError(res);
  return (await res.json()) as S3CredentialCreated;
}

export async function revokeS3Credential(id: string): Promise<void> {
  const res = await adminFetch(`/api/v1/s3/credentials/${id}`, { method: "DELETE" });
  if (!res.ok) throw await toApiError(res);
}

export interface S3Bucket {
  id: string;
  name: string;
  rootFileId: string;
  rootPath: string;
  createdAt: string;
  publicRead: boolean;
}

// 使用明确目标状态，网络结果不确定时重试不会再次翻转权限。
export async function setS3BucketPublicRead(id: string, publicRead: boolean): Promise<{ id: string; publicRead: boolean }> {
  const res = await adminFetch(`/api/v1/s3/buckets/${id}/public-read`, {
    method: "PUT",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ publicRead }),
  });
  if (!res.ok) throw await toApiError(res);
  const result = await res.json() as { id?: unknown; publicRead?: unknown };
  if (result.id !== id || result.publicRead !== publicRead) throw new ApiError("UNKNOWN", "未能确认保存结果，请重试。");
  return { id, publicRead };
}

export async function listS3Buckets(): Promise<S3Bucket[]> {
  const res = await adminFetch("/api/v1/s3/buckets");
  if (!res.ok) throw await toApiError(res);
  const body = (await res.json()) as { items: S3Bucket[] };
  return body.items;
}

export async function createS3Bucket(name: string, rootFileId: string): Promise<S3Bucket> {
  const res = await adminFetch("/api/v1/s3/buckets", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ name, rootFileId }),
  });
  if (!res.ok) throw await toApiError(res);
  return (await res.json()) as S3Bucket;
}

export async function deleteS3Bucket(id: string): Promise<void> {
  const res = await adminFetch(`/api/v1/s3/buckets/${id}`, { method: "DELETE" });
  if (!res.ok) throw await toApiError(res);
}
