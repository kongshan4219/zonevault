// docs/slices/01-login.md 起的登录/会话/登出/改密接口。

import { ApiError, adminFetch, toApiError } from "./client";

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
// POST /api/v1/auth/change-password。用 adminFetch 是因为它是现成的
// "带凭据 fetch + 统一错误转换"包装,和是不是管理员接口无关。
export async function changePassword(currentPassword: string, newPassword: string): Promise<void> {
  const res = await adminFetch("/api/v1/auth/change-password", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ currentPassword, newPassword }),
  });
  if (!res.ok) throw await toApiError(res);
}
