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

export interface LoginResult {
  isAdmin: boolean;
}

// SessionResult 比 LoginResult 多一个 username:登录时前端已经有表单里刚
// 输入的用户名,刷新场景走的是这个接口,前端没有其它来源能拿到用户名
// (docs/slices/03-session-restore.md §4)。
export interface SessionResult {
  username: string;
  isAdmin: boolean;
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
  return { isAdmin: body.isAdmin === true };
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
  return { username: body.username ?? "", isAdmin: body.isAdmin === true };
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
