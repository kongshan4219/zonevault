// docs/slices/24-write-failure-notifications.md §4 的写入失败消息通知接口。
// 每个用户只能看到/操作自己的消息,不接受指定别的用户。

import { adminFetch, toApiError } from "./client";

export interface FailureMessage {
  id: number;
  path: string;
  createdAt: string;
  read: boolean;
}

export interface ListMessagesResult {
  items: FailureMessage[];
  unreadCount: number;
}

export async function listMessages(): Promise<ListMessagesResult> {
  const res = await adminFetch("/api/v1/messages");
  if (!res.ok) throw await toApiError(res);
  return (await res.json()) as ListMessagesResult;
}

export async function markAllMessagesRead(): Promise<void> {
  const res = await adminFetch("/api/v1/messages/read-all", { method: "POST" });
  if (!res.ok) throw await toApiError(res);
}

export async function clearMessages(): Promise<void> {
  const res = await adminFetch("/api/v1/messages", { method: "DELETE" });
  if (!res.ok) throw await toApiError(res);
}
