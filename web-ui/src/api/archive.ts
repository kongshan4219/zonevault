import { adminFetch, ApiError, toApiError, type ErrorEnvelope } from "./client";
import type { FileNode } from "./files";

export type ArchiveItem = Pick<FileNode, "id" | "name" | "type">;

export interface PreparedArchive {
  archiveName: string;
  snapshot: string;
  items: ArchiveItem[];
}

const archiveURL = "/api/v1/files/archive";
let downloadSequence = 0;

// 准备和原生表单采用相同编码，不在 URL 中携带大量选中 ID。
export async function prepareArchive(parentId: string | null, ids: string[], signal: AbortSignal): Promise<PreparedArchive> {
  const response = await adminFetch(archiveURL, {
    method: "POST",
    body: new URLSearchParams({ payload: JSON.stringify({ phase: "prepare", parentId, ids }) }),
    signal,
  });
  if (!response.ok) throw await toApiError(response);
  return response.json() as Promise<PreparedArchive>;
}

// ZIP 字节直接交浏览器保存。承载元素独立于弹窗和 React 路由的生命周期，
// 关闭提示不能取消已提交的请求；附件完成没有可供页面可靠监听的事件。
export function downloadArchive(
  parentId: string | null,
  ids: string[],
  snapshot: string,
  onStartError: (error: ApiError) => void,
): void {
  const frame = document.createElement("iframe");
  frame.name = `zonevault-archive-${++downloadSequence}`;
  frame.title = "打包下载";
  frame.hidden = true;
  frame.setAttribute("aria-hidden", "true");
  frame.src = "about:blank";
  frame.addEventListener("load", () => {
    try {
      const doc = frame.contentDocument;
      // 初始空页，以及已交给浏览器下载后的空页，都不代表传输成功或失败。
      if (!doc || doc.URL === "about:blank") return;
      // 原生 JSON 查看页可能附带格式化控件，优先读取承载响应正文的 pre。
      const body = JSON.parse(doc.querySelector("pre")?.textContent ?? doc.body.textContent ?? "") as ErrorEnvelope;
      onStartError(new ApiError(body.error?.code ?? "UNKNOWN", body.error?.message ?? "未能开始下载，请重新尝试。"));
      frame.remove();
    } catch {
      // 浏览器自己的网络错误页可能不可访问；交接后不据此猜测下载状态。
    }
  });
  document.body.append(frame);

  const form = document.createElement("form");
  form.method = "POST";
  form.action = archiveURL;
  form.target = frame.name;
  form.hidden = true;
  const payload = document.createElement("input");
  payload.type = "hidden";
  payload.name = "payload";
  payload.value = JSON.stringify({ phase: "download", parentId, ids, snapshot });
  form.append(payload);
  document.body.append(form);
  try {
    form.submit();
  } catch (error) {
    frame.remove();
    throw error;
  } finally {
    form.remove();
  }
}
