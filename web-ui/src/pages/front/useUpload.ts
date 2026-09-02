import { useEffect, useRef, useState } from "react";
import { ApiError } from "../../api/client";
import { uploadFile, uploadLanded } from "../../api/files";

// 上传流程被切片 09、10、16 改过三轮,是 HomeShell 里变化最频繁的部分,从页面
// 布局里独立成一个 hook:自带上传状态机和"等 worker 写完 zone"轮询,只通过
// onUploadLanded 回调通知调用方"当前正在看的目录需要刷新"。

// 状态里 "hashing"(前端算 sha256,尚未传字节)和 "instant"(命中免传快速
// 路径,秒传完成)对应 docs/slices/09-upload-cache.md §3.6 的状态机;"writing"
// (缓存已收到,worker 正在写 zone)和 "unknown"(写入耗时过长,轮询放弃但不当
// 作失败)是 docs/slices/16-defer-file-commit.md 新增的——上传接口只回显参数,
// 文件行要等 worker 异步写完 zone 才出现,前端不能再在拿到响应的那一刻就报
// "已完成"。
export interface UploadItem {
  key: string;
  name: string;
  loaded: number;
  total: number;
  status: "hashing" | "uploading" | "instant" | "writing" | "done" | "error" | "unknown";
  errorMessage?: string;
  file: File;
  targetFolderId: number | null;
}

// 上传成功进入 "writing" 后没有任务状态接口可查,只能轮询目标目录的列表看
// 文件名是否出现;单次轮询间隔 1.2s、最多 150 次(约 3 分钟)——超过这个时长
// 大概率是写入本身很慢或任务被静默丢弃(docs/DEPLOYMENT.md §2),不再当作
// 前端能处理的错误,只是提示用户自行刷新确认。
const UPLOAD_POLL_INTERVAL_MS = 1200;
const UPLOAD_POLL_MAX_ATTEMPTS = 150;

function errorMessage(err: unknown): string {
  return err instanceof ApiError && err.message ? err.message : "操作失败，请稍后重试";
}

export function useUpload(currentFolderId: number | null, onUploadLanded: (folderId: number | null) => void) {
  const [uploads, setUploads] = useState<UploadItem[]>([]);
  const pollTimers = useRef<Map<string, number>>(new Map());

  // 轮询回调可能是若干次渲染之前排下的定时器,需要一个 ref 才能在触发时拿到
  // "现在正在看哪个目录",而不是排定时器那一刻的值。
  const currentFolderIdRef = useRef(currentFolderId);
  useEffect(() => {
    currentFolderIdRef.current = currentFolderId;
  }, [currentFolderId]);

  useEffect(() => {
    const timers = pollTimers.current;
    return () => {
      timers.forEach((timer) => window.clearTimeout(timer));
      timers.clear();
    };
  }, []);

  function startUploads(files: FileList | File[]) {
    const list = Array.from(files);
    if (list.length === 0) return;
    const targetFolderId = currentFolderId;
    list.forEach((file) => {
      const key = `${Date.now()}-${Math.random().toString(36).slice(2)}`;
      setUploads((u) => [...u, { key, name: file.name, loaded: 0, total: file.size || 1, status: "hashing", file, targetFolderId }]);
      runUpload(key, file, targetFolderId);
    });
  }

  function runUpload(key: string, file: File, targetFolderId: number | null) {
    setUploads((u) => u.map((it) => (it.key === key ? { ...it, status: "hashing", errorMessage: undefined, loaded: 0 } : it)));
    uploadFile(targetFolderId, file, {
      onHashing: () => {
        setUploads((u) => u.map((it) => (it.key === key ? { ...it, status: "hashing" } : it)));
      },
      onInstant: () => {
        setUploads((u) => u.map((it) => (it.key === key ? { ...it, status: "instant", loaded: it.total } : it)));
      },
      onProgress: (loaded, total) => {
        setUploads((u) => u.map((it) => (it.key === key ? { ...it, status: "uploading", loaded, total } : it)));
      },
    })
      .then((accepted) => {
        setUploads((u) => u.map((it) => (it.key === key ? { ...it, status: "writing", loaded: it.total } : it)));
        pollUploadLanding(key, targetFolderId, accepted.name, 0);
      })
      .catch((err) => {
        setUploads((u) => u.map((it) => (it.key === key ? { ...it, status: "error", errorMessage: errorMessage(err) } : it)));
      });
  }

  // ---- 上传第二阶段:等 worker 把内容真正写进 zone ----
  // 缓存收到字节只是排上了队(docs/slices/16-defer-file-commit.md);这里轮询
  // 目标目录直到文件名出现,再通知调用方刷新并把这一项标记为完成。

  function finishUploadPoll(key: string, targetFolderId: number | null) {
    pollTimers.current.delete(key);
    setUploads((u) => u.map((it) => (it.key === key ? { ...it, status: "done", loaded: it.total } : it)));
    if (currentFolderIdRef.current === targetFolderId) onUploadLanded(targetFolderId);
    window.setTimeout(() => {
      setUploads((u) => u.filter((it) => it.key !== key));
    }, 1800);
  }

  function pollUploadLanding(key: string, targetFolderId: number | null, name: string, attempt: number) {
    uploadLanded(targetFolderId, name)
      .then((landed) => {
        if (landed) {
          finishUploadPoll(key, targetFolderId);
          return;
        }
        scheduleNextUploadPoll(key, targetFolderId, name, attempt);
      })
      .catch(() => {
        scheduleNextUploadPoll(key, targetFolderId, name, attempt);
      });
  }

  function scheduleNextUploadPoll(key: string, targetFolderId: number | null, name: string, attempt: number) {
    if (attempt + 1 >= UPLOAD_POLL_MAX_ATTEMPTS) {
      pollTimers.current.delete(key);
      setUploads((u) => u.map((it) => (it.key === key ? { ...it, status: "unknown" } : it)));
      return;
    }
    const timer = window.setTimeout(() => {
      pollUploadLanding(key, targetFolderId, name, attempt + 1);
    }, UPLOAD_POLL_INTERVAL_MS);
    pollTimers.current.set(key, timer);
  }

  function retryUpload(item: UploadItem) {
    runUpload(item.key, item.file, item.targetFolderId);
  }

  function dismissAll() {
    pollTimers.current.forEach((timer) => window.clearTimeout(timer));
    pollTimers.current.clear();
    setUploads([]);
  }

  return { uploads, startUploads, retryUpload, dismissAll };
}
