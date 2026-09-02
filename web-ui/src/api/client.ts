// 前端 HTTP 出口的传输层:错误信封解析 + 带凭据 fetch 包装。各业务域文件
// (auth/admin/devices/files)只管自己的路径和 DTO,统一走这里的
// ApiError/adminFetch/toApiError——加统一重试或 CSRF 头这类传输层改动只
// 动这一个文件。

export class ApiError extends Error {
  code: string;
  lockedUntil?: string;

  constructor(code: string, message: string, lockedUntil?: string) {
    super(message);
    this.code = code;
    this.lockedUntil = lockedUntil;
  }
}

// 每个接口返回的错误信封结构都一样:{ error: { code, message, lockedUntil? } }。
// 导出是因为 files.ts 的 uploadFileBytes 走 XMLHttpRequest 而不是 fetch,
// 需要照同一个结构手动解析响应体,但共享这一个类型定义。
export interface ErrorEnvelope {
  error?: {
    code?: string;
    message?: string;
    lockedUntil?: string;
  };
}

export async function toApiError(res: Response): Promise<ApiError> {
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

export async function adminFetch(path: string, init?: RequestInit): Promise<Response> {
  try {
    return await fetch(path, { credentials: "same-origin", ...init });
  } catch {
    throw new ApiError("NETWORK", "无法连接到服务器，请检查网络后重试。");
  }
}
