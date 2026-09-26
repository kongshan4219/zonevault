import { useEffect, useRef, useState } from "react";
import { ApiError } from "../../api/client";
import { downloadArchive, prepareArchive, type ArchiveItem } from "../../api/archive";

type ArchivePhase = "preparing" | "handed-off" | "error";
export type ErrorAction = "retry" | "refresh" | "login" | "close";
export interface ArchiveState {
  returnFocus: HTMLElement | null;
  id: number;
  parentId: string | null;
  items: ArchiveItem[];
  name: string;
  phase: ArchivePhase;
  error?: ApiError;
}

// 只跟踪准备与启动反馈；浏览器自己的下载生命周期不由页面模拟。
export function useArchiveDownload(options: { onRefresh: () => void; onLogin: () => void; onError: (message: string) => void }) {
  const [state, setState] = useState<ArchiveState | null>(null);
  const active = useRef<ArchiveState | null>(null);
  const sequence = useRef(0);
  const abort = useRef<AbortController | null>(null);
  const mounted = useRef(true);
  const callbacks = useRef(options);
  useEffect(() => { callbacks.current = options; }, [options]);

  useEffect(() => {
    mounted.current = true;
    return () => {
      mounted.current = false;
      abort.current?.abort();
      active.current = null;
    };
  }, []);

  function publish(next: ArchiveState | null) {
    active.current = next;
    setState(next);
  }

  function close() {
    abort.current?.abort();
    abort.current = null;
    publish(null);
  }

  async function start(items: ArchiveItem[], parentId: string | null) {
    if (items.length === 0) return;
    const returnFocus = active.current?.returnFocus ?? (document.activeElement instanceof HTMLElement ? document.activeElement : null);
    abort.current?.abort();
    const controller = new AbortController();
    abort.current = controller;
    const request: ArchiveState = {
      returnFocus, id: ++sequence.current, parentId, items: items.map(({ id, name, type }) => ({ id, name, type })),
      name: items.length === 1 ? `${items[0].name}.zip` : "ZoneVault-所选文件.zip", phase: "preparing",
    };
    publish(request);
    try {
      const ids = request.items.map((item) => item.id);
      const prepared = await prepareArchive(parentId, ids, controller.signal);
      if (controller.signal.aborted || !mounted.current || active.current?.id !== request.id) return;
      const handedOff: ArchiveState = { ...request, items: prepared.items, name: prepared.archiveName, phase: "handed-off" };
      downloadArchive(parentId, ids, prepared.snapshot, (error) => {
        if (!mounted.current) return;
        if (active.current?.id === request.id) {
          publish({ ...handedOff, phase: "error", error });
        } else {
          callbacks.current.onError(`“${handedOff.name}”未能开始下载：${error.message}`);
        }
      });
      abort.current = null;
      publish(handedOff);
    } catch (error) {
      // adminFetch 会把 AbortError 包装成网络错误，因此以本次取消信号和编号为准。
      if (controller.signal.aborted || !mounted.current || active.current?.id !== request.id) return;
      publish({ ...request, phase: "error", error: error instanceof ApiError ? error : new ApiError("UNKNOWN", "未能开始下载，请重试。") });
    }
  }

  function act(action: ErrorAction) {
    const current = active.current;
    if (!current) return;
    if (action === "retry") { void start(current.items, current.parentId); return; }
    close();
    if (action === "refresh") callbacks.current.onRefresh();
    if (action === "login") callbacks.current.onLogin();
  }

  return {
    start,
    state, close, act,
  };
}
