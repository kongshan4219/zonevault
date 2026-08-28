// Thin client for the versioned HTTP API described in
// docs/slices/01-login.md §5. Every endpoint returns the same error envelope
// shape: { error: { code, message, lockedUntil? } }.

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
    // Body wasn't the expected envelope; fall through to a generic error.
  }
  return new ApiError("UNKNOWN", `请求失败 (HTTP ${res.status})`);
}

export async function login(username: string, password: string): Promise<void> {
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
}

export async function logout(): Promise<void> {
  try {
    await fetch("/api/v1/auth/logout", {
      method: "POST",
      credentials: "same-origin",
    });
  } catch {
    // Best-effort: the placeholder view switches back to the login form
    // regardless (see PlaceholderHome), so a network failure here just means
    // the next protected request finds a stale cookie instead of none.
  }
}
