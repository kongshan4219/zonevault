import { useEffect, useRef } from "react";
import { createPortal } from "react-dom";
import type { ApiError } from "../../api/client";
import type { ArchiveState, ErrorAction } from "./useArchiveDownload";
import "./archive-download.css";

function archiveError(error: ApiError): { title: string; message: string; action: ErrorAction } {
  switch (error.code) {
    case "NOT_AUTHENTICATED":
      return { title: "登录已过期", message: "请重新登录后，再选择需要下载的文件。此次没有开始下载。", action: "login" };
    case "ACCOUNT_DISABLED":
    case "PASSWORD_RESET_REQUIRED":
      return { title: "需要重新验证账号", message: error.message, action: "login" };
    case "NOT_FOUND":
    case "ARCHIVE_SELECTION_CHANGED":
      return { title: "所选项目已发生变化", message: "部分文件或文件夹已被修改、移走或删除。请刷新列表后重新选择。此次没有开始下载。", action: "refresh" };
    case "UNSAFE_ARCHIVE_PATH":
    case "INVALID_REQUEST":
      return { title: "无法打包所选内容", message: error.message, action: "refresh" };
    case "ARCHIVE_REQUEST_TOO_LARGE":
      return { title: "所选项目过多", message: error.message, action: "close" };
    case "CONTENT_UNAVAILABLE":
      return { title: "存储设备暂时不可用", message: "无法读取所选文件。请稍后重试；如果问题持续，请联系管理员检查设备。", action: "retry" };
    case "NETWORK":
      return { title: "无法连接到服务器", message: "未能完成下载前的检查。请检查网络连接后重试。", action: "retry" };
    default:
      return { title: "未能读取所选内容", message: error.message || "准备下载失败，请稍后重试。", action: "retry" };
  }
}

export default function ArchiveDownloadDialog({ state, onClose, onAction }: {
  state: ArchiveState; onClose: () => void; onAction: (action: ErrorAction) => void;
}) {
  const returnFocus = state.returnFocus;
  const panel = useRef<HTMLDivElement>(null);
  const preferredButton = useRef<HTMLButtonElement>(null);
  const hasFolder = state.items.some((item) => item.type === "folder");
  const error = state.error ? archiveError(state.error) : null;
  const title = state.phase === "preparing" ? "正在准备下载" : state.phase === "handed-off" ? "下载已交给浏览器" : "未能开始下载";

  useEffect(() => {
    const root = document.getElementById("root");
    const wasInert = root?.inert ?? false;
    if (root) root.inert = true;
    return () => {
      if (root) root.inert = wasInert;
      if (returnFocus?.isConnected) returnFocus.focus();
      else document.querySelector<HTMLButtonElement>(".top-row button")?.focus();
    };
  }, [returnFocus]);

  useEffect(() => { preferredButton.current?.focus(); }, [state.phase]);

  return createPortal(
    <div id="archiveDownloadDialog" className="dialog-mask is-open" role="dialog" aria-modal="true" aria-labelledby="archiveDownloadTitle"
      onClick={(event) => { if (event.target === event.currentTarget) onClose(); }}
      onKeyDown={(event) => {
        if (event.key === "Escape") { event.preventDefault(); event.stopPropagation(); onClose(); return; }
        if (event.key !== "Tab") return;
        const buttons = panel.current?.querySelectorAll<HTMLButtonElement>("button:not(:disabled)");
        if (!buttons?.length) return;
        const first = buttons[0];
        const last = buttons[buttons.length - 1];
        if (event.shiftKey && document.activeElement === first) { event.preventDefault(); last.focus(); }
        else if (!event.shiftKey && document.activeElement === last) { event.preventDefault(); first.focus(); }
      }}>
      <div className="dialog-panel" ref={panel}>
        <div className="dialog-head">
          <h2 id="archiveDownloadTitle" className="dialog-title">{title}</h2>
          <button type="button" className="dialog-close" aria-label={state.phase === "preparing" ? "取消准备下载" : "关闭下载提示"} onClick={onClose}>×</button>
        </div>
        <div className="dialog-body">
          <div className="archive-summary">
            <div className="archive-badge" aria-hidden="true">ZIP</div>
            <div className="archive-summary-text">
              <div className="archive-name">{state.name}</div>
              <div className="archive-caption">{state.items.length === 1 && hasFolder ? "整个文件夹 · 保留目录层级" : `已选择 ${state.items.length} 项 · 合为一个 ZIP 文件`}</div>
            </div>
          </div>
          <ul className="archive-items">
            {state.items.map((item) => <li key={item.id}>
              <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.6" aria-hidden="true">
                <path d={item.type === "folder" ? "M3 7a2 2 0 0 1 2-2h4l2 2h8a2 2 0 0 1 2 2v8a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2V7z" : "M14 3H7a2 2 0 0 0-2 2v14a2 2 0 0 0 2 2h10a2 2 0 0 0 2-2V8z"} />
              </svg>
              <span className="archive-item-name">{item.name}</span>
              <span className="archive-item-kind">{item.type === "folder" ? "文件夹及全部内容" : "文件"}</span>
            </li>)}
          </ul>
          {hasFolder && <p className="archive-empty-note">文件夹内的所有内容都会包含在 ZIP 中，包括子文件夹和空文件夹。</p>}
          <div className={`archive-status is-${state.phase}`} role={state.phase === "error" ? "alert" : "status"}>
            <span className="archive-status-mark" aria-hidden="true">{state.phase === "preparing" ? <span className="spinner" /> : state.phase === "error" ? "!" : "↓"}</span>
            <div>
              <div className="archive-status-title">{state.phase === "preparing" ? "正在检查所选内容…" : state.phase === "handed-off" ? "请在浏览器下载列表查看进度" : error?.title}</div>
              <p>{state.phase === "preparing" ? "准备好后将交给浏览器下载。此时可以取消。" : state.phase === "handed-off" ? "关闭此窗口不会取消下载。如果浏览器提示失败，请回到文件列表重新发起。" : error?.message}</p>
            </div>
          </div>
        </div>
        <div className="dialog-foot">
          {state.phase !== "handed-off" && <button type="button" className="btn btn-secondary" ref={state.phase === "preparing" ? preferredButton : undefined} onClick={onClose}>{state.phase === "preparing" ? "取消准备" : "返回列表"}</button>}
          {state.phase === "handed-off" && <button type="button" className="btn btn-primary" ref={preferredButton} onClick={onClose}>知道了</button>}
          {state.phase === "error" && error && <button type="button" className="btn btn-primary" ref={preferredButton} onClick={() => onAction(error.action)}>{({ retry: "重试", refresh: "刷新列表", login: "前往登录", close: "知道了" })[error.action]}</button>}
        </div>
      </div>
    </div>, document.body,
  );
}
