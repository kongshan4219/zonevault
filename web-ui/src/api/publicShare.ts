// 无认证的目录分享浏览页(docs/slices/34-folder-share-links.md §3.4)专用的
// 极简客户端——目标路由本身不带 cookie、不套 { error: { code, message } }
// 那套信封(后端 internal/httpapi/public_handlers.go 的注释里说明过理由:
// 这条路由面向浏览器地址栏/<img>/CDN 回源，不是本项目自己的 API 客户端)，
// 所以不复用 client.ts 的 adminFetch/toApiError，单独一个轻量实现。

import { PREVIEW_GENERIC_ERROR, PREVIEW_STATUS_MESSAGES } from "./files";

export interface SharedItem {
  name: string;
  type: "file" | "folder";
  sizeBytes?: number;
  modifiedAt?: string;
}

export interface SharedFolderListing {
  // rootName 是分享根目录（token 本身对应的节点）的真实名字，不是 name——
  // 分享根目录的名字不会出现在 URL 路径里，面包屑第一段要靠这个字段。
  rootName: string;
  name: string;
  items: SharedItem[];
}

function encodedSegments(token: string, segments: string[]): string {
  return [encodeURIComponent(token), ...segments.map(encodeURIComponent)].join("/");
}

// sharedFolderApiUrl 是 GET /public/s/{token}/{path...} 的完整路径——目标是
// 文件夹时返回目录清单 JSON，本函数专门给 fetchSharedFolder 用。
function sharedFolderApiUrl(token: string, segments: string[]): string {
  return `/public/s/${encodedSegments(token, segments)}`;
}

// sharedFileHref 是子节点是文件时，"下载"链接应该指向的地址——和上面是
// 同一个后端路由，只是目标节点类型不同，行为从 JSON 清单变成字节流，交给
// 浏览器原生处理，不用 fetch。
export function sharedFileHref(token: string, segments: string[]): string {
  return `/public/s/${encodedSegments(token, segments)}`;
}

// sharedFolderPagePath 是子节点是文件夹时，点击应该导航到的前端路由地址
// （/shared/:token/* ，客户端路由，不发请求）。
export function sharedFolderPagePath(token: string, segments: string[]): string {
  return `/shared/${encodedSegments(token, segments)}`;
}

export async function fetchSharedFolder(token: string, segments: string[]): Promise<SharedFolderListing> {
  let res: Response;
  try {
    res = await fetch(sharedFolderApiUrl(token, segments));
  } catch {
    throw new Error("网络异常，请稍后重试。");
  }
  if (!res.ok) {
    throw new Error("这个分享链接不存在、已经过期，或者分享的文件夹已经被删除。");
  }
  return (await res.json()) as SharedFolderListing;
}

// ---- 目录分享浏览页的预览(docs/slices/41-shared-folder-preview.md) ----
// internal/httpapi/public_handlers.go 的 writeSharedFileContent 本来就无条件
// 按 previewContentType 白名单决定 inline/attachment，sharedFileHref 这个
// 既有地址直接就能当预览内容源，不需要像认证态 previewContentUrl 那样额外
// 传 disposition=inline 查询参数。这两个函数和 api/files.ts 的
// checkPreviewAvailable/fetchPreviewText 一一对应，只是用不带 cookie 的普通
// fetch(和本文件其它函数风格一致)替代 adminFetch。

export async function checkSharedPreviewAvailable(token: string, segments: string[]): Promise<string | null> {
  try {
    const res = await fetch(sharedFileHref(token, segments), { method: "HEAD" });
    if (res.ok) return null;
    return PREVIEW_STATUS_MESSAGES[res.status] ?? PREVIEW_GENERIC_ERROR;
  } catch {
    return PREVIEW_GENERIC_ERROR;
  }
}

export async function fetchSharedPreviewText(token: string, segments: string[]): Promise<string> {
  const res = await fetch(sharedFileHref(token, segments));
  if (!res.ok) {
    throw new Error(PREVIEW_STATUS_MESSAGES[res.status] ?? PREVIEW_GENERIC_ERROR);
  }
  return res.text();
}
