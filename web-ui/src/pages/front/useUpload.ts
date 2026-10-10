import { useEffect, useRef, useState } from "react";
import { ApiError } from "../../api/client";
import { createFolder, uploadFile, uploadLanded } from "../../api/files";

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
  targetFolderId: string | null;
  // 目录树文件叶子(processDirFileNode 推入)会打上这个标记:HomeShell 顶层
  // 摊平面板只渲染独立多文件上传(不带这个标记),否则同一个文件会既在目录树
  // 节点下出现,又在顶层被摊平出来重复一行。这类条目完成后也不会像独立上传
  // 那样在 1.8s 后从 uploads 里移除(见 finishUploadPoll),否则目录节点的
  // 聚合完成度会在条目被移除后再也查不到对应状态,永远卡在未完成。
  origin?: "dir";
}

// docs/slices/21-directory-upload.md §3:目录上传树,和上面的扁平 uploads 并列
// 存在、不改动其内部逻辑——文件真正的上传/轮询仍然走 runUpload,树只是在此之
// 上加了一层"目录如何分组展示、文件的 targetFolderId 从哪来"的编排。
export interface DirUploadNode {
  type: "file" | "dir";
  key: string;
  name: string;
  children: DirUploadNode[];
  // type === "file" 时有效:建目录还没轮到这个文件时 file 已经有、uploadKey
  // 还没有,渲染成"等待目录创建…";uploadKey 一旦赋值就去 uploads 里找真实状态。
  file?: File;
  uploadKey?: string;
  // type === "dir" 时有效:只有"这个目录本身创建失败"需要单独标记,未失败的
  // 目录节点没有独立状态,是否"完成"由子节点聚合得出。
  status?: "error";
  errorMessage?: string;
  // 重试用的内部记账,不参与展示。
  retryParentId?: string;
  sourceFiles?: File[];
  sourceTargetFolderId?: string | null;
}

// 上传成功进入 "writing" 后没有任务状态接口可查,只能轮询目标目录的列表看
// 文件名是否出现;单次轮询间隔 1.2s、最多 1000 次(约 20 分钟,docs/slices/
// 46-upload-poll-timeout.md)——大目录上传要经过决策 7 的全局单写锁排队,
// 排到后面耗时超过旧的 3 分钟阈值是正常情况,不是卡住;真超过这个更长的
// 时长,大概率是写入本身很慢或任务被静默丢弃(docs/DEPLOYMENT.md §2),不再
// 当作前端能处理的错误,只是提示用户自行刷新确认。
const UPLOAD_POLL_INTERVAL_MS = 1200;
const UPLOAD_POLL_MAX_ATTEMPTS = 1000;

// docs/slices/21-directory-upload.md §1 决策 4:限流并发,同一时刻最多这么多
// 个文件在传字节,避免大目录瞬间打满浏览器并发连接数和服务端 upload_cache
// 准入配额。目录创建本身不占字节,不限流。
const DIR_UPLOAD_CONCURRENCY = 4;

function errorMessage(err: unknown): string {
  return err instanceof ApiError && err.message ? err.message : "操作失败，请稍后重试";
}

function newKey(): string {
  return `${Date.now()}-${Math.random().toString(36).slice(2)}`;
}

// 简单的并发信号量:限制同时在途的"文件传字节"阶段数量,不限制目录创建、
// 也不限制上传成功后的落地轮询(那一段不占浏览器并发连接、不占带宽)。
function createSemaphore(limit: number) {
  let active = 0;
  const queue: (() => void)[] = [];
  function acquire(): Promise<() => void> {
    return new Promise((resolve) => {
      function attempt() {
        if (active < limit) {
          active++;
          resolve(() => {
            active--;
            const next = queue.shift();
            if (next) next();
          });
        } else {
          queue.push(attempt);
        }
      }
      attempt();
    });
  }
  return { acquire };
}

export function useUpload(currentFolderId: string | null, onUploadLanded: (folderId: string | null) => void) {
  const [uploads, setUploads] = useState<UploadItem[]>([]);
  const [dirUploads, setDirUploads] = useState<DirUploadNode[]>([]);
  const pollTimers = useRef<Map<string, number>>(new Map());
  const dirUploadSemaphore = useRef(createSemaphore(DIR_UPLOAD_CONCURRENCY));

  // 轮询回调可能是若干次渲染之前排下的定时器,需要一个 ref 才能在触发时拿到
  // "现在正在看哪个目录",而不是排定时器那一刻的值;目录上传的编排(建目录、
  // 逐文件上传)全程异步、跨多次事件循环,同样需要靠 ref 读最新值。
  const currentFolderIdRef = useRef(currentFolderId);
  const landedCallbackRef = useRef(onUploadLanded);
  landedCallbackRef.current = onUploadLanded;
  const mountedRef = useRef(true);

  // 文件、目录创建与重试共用当前回调；卸载或已离开目标目录时不刷新。
  function notifyUploadLanded(folderId: string | null) {
    if (mountedRef.current && currentFolderIdRef.current === folderId) landedCallbackRef.current(folderId);
  }
  useEffect(() => {
    currentFolderIdRef.current = currentFolderId;
  }, [currentFolderId]);

  useEffect(() => {
    mountedRef.current = true;
    const timers = pollTimers.current;
    return () => {
      mountedRef.current = false;
      timers.forEach((timer) => window.clearTimeout(timer));
      timers.clear();
    };
  }, []);

  function startUploads(files: FileList | File[]) {
    const list = Array.from(files);
    if (list.length === 0) return;
    const targetFolderId = currentFolderId;
    list.forEach((file) => {
      const key = newKey();
      setUploads((u) => [...u, { key, name: file.name, loaded: 0, total: file.size || 1, status: "hashing", file, targetFolderId }]);
      runUpload(key, file, targetFolderId);
    });
  }

  // 返回值只在"传字节"这一段(uploadFile 的 promise)结算,不包含后续落地轮询——
  // 目录上传的并发池靠这个来判断"这个文件让出并发名额了没有"。
  function runUpload(key: string, file: File, targetFolderId: string | null): Promise<void> {
    setUploads((u) => u.map((it) => (it.key === key ? { ...it, status: "hashing", errorMessage: undefined, loaded: 0 } : it)));
    return uploadFile(targetFolderId, file, {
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

  function finishUploadPoll(key: string, targetFolderId: string | null) {
    pollTimers.current.delete(key);
    setUploads((u) => u.map((it) => (it.key === key ? { ...it, status: "done", loaded: it.total } : it)));
    notifyUploadLanded(targetFolderId);
    // 目录树文件叶子不参与这次自动移除:它的 uploadKey 还要留给所属目录节点
    // 持续查完成度,移除后聚合就永远查不到这一项的状态了。
    window.setTimeout(() => {
      setUploads((u) => u.filter((it) => it.key !== key || it.origin === "dir"));
    }, 1800);
  }

  function pollUploadLanding(key: string, targetFolderId: string | null, name: string, attempt: number) {
    if (!mountedRef.current) return;
    uploadLanded(targetFolderId, name)
      .then((landed) => {
        if (!mountedRef.current) return;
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

  function scheduleNextUploadPoll(key: string, targetFolderId: string | null, name: string, attempt: number) {
    if (!mountedRef.current) return;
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

  // ---- 目录上传:建目录树 + 逐文件复用上面的上传管线 ----
  // docs/slices/21-directory-upload.md §4:不新增接口,前端按 webkitRelativePath
  // 从根到叶逐级调用 POST /folders 重建目录树,每一级拿到真实 id 后,文件直接
  // 喂给 runUpload(与普通文件上传完全一样的管线),只是 targetFolderId 换成
  // 目录上传重建出的 id。

  // dirUploads 是一棵深层可变对象树,内部节点的字段变化(目录建失败、文件拿到
  // uploadKey)靠 bumpDirUploads 触发一次浅拷贝重渲染,不需要把整棵树都做成
  // React state。
  function bumpDirUploads() {
    setDirUploads((d) => [...d]);
  }

  // 只重建根目录名之下的结构(根节点本身在 beginDirectoryUpload 里单独处理),
  // 根目录创建失败时就不必调用这个函数——失败节点的 children 天然保持空,
  // 不会出现"内部子树已经建好但整体标了失败"这种不一致状态。
  function buildDirChildren(files: File[]): DirUploadNode[] {
    const children: DirUploadNode[] = [];
    const dirNodeByPath = new Map<string, DirUploadNode>();

    files.forEach((file) => {
      const relPath = (file as File & { webkitRelativePath: string }).webkitRelativePath;
      const parts = relPath.split("/");
      const dirParts = parts.slice(1, -1);
      const fileName = parts[parts.length - 1];

      let pathKey = "";
      let siblingList = children;
      dirParts.forEach((seg) => {
        const nextKey = pathKey ? `${pathKey}/${seg}` : seg;
        let node = dirNodeByPath.get(nextKey);
        if (!node) {
          node = { type: "dir", key: newKey(), name: seg, children: [] };
          siblingList.push(node);
          dirNodeByPath.set(nextKey, node);
        }
        pathKey = nextKey;
        siblingList = node.children;
      });

      siblingList.push({ type: "file", key: newKey(), name: fileName, file, children: [] });
    });

    return children;
  }

  // 处理单个文件节点:抢到并发名额后才真正调用 runUpload,让出名额只等"传字节"
  // 这一段结束,不等后续的落地轮询。
  async function processDirFileNode(node: DirUploadNode, parentId: string) {
    const release = await dirUploadSemaphore.current.acquire();
    const key = newKey();
    node.uploadKey = key;
    setUploads((u) => [
      ...u,
      { key, name: node.name, loaded: 0, total: node.file!.size || 1, status: "hashing", file: node.file!, targetFolderId: parentId, origin: "dir" },
    ]);
    bumpDirUploads();
    try {
      await runUpload(key, node.file!, parentId);
    } finally {
      release();
    }
  }

  // 递归创建一棵子目录:成功后并发处理其下的文件节点、串行递归其下的子目录
  // 节点;失败只标记这一个子树为错误,不影响已经解析出 parentId 的其它分支
  // (docs/slices/21-directory-upload.md §1 决策 2)。
  async function createDirSubtree(node: DirUploadNode, parentId: string) {
    let folderId: string;
    try {
      const created = await createFolder(parentId, node.name);
      folderId = created.id;
    } catch (err) {
      node.status = "error";
      node.errorMessage = errorMessage(err);
      node.retryParentId = parentId;
      bumpDirUploads();
      return;
    }
    notifyUploadLanded(parentId);
    bumpDirUploads();

    node.children.filter((c) => c.type === "file").forEach((c) => {
      processDirFileNode(c, folderId);
    });
    node.children.filter((c) => c.type === "dir").forEach((c) => {
      createDirSubtree(c, folderId);
    });
  }

  function beginDirectoryUpload(files: File[], targetFolderId: string | null, replaceKey?: string) {
    const rootName = (files[0] as File & { webkitRelativePath: string }).webkitRelativePath.split("/")[0];
    // 根节点先以空 children 上屏(建根目录还没成功,子节点无从谈起);只有根目录
    // 创建成功后才补上 children,失败分支不会碰这个字段——天然保持空,不会出现
    // "内部子树已经建好但整体标了失败"的不一致状态。
    const rootNode: DirUploadNode = { type: "dir", key: replaceKey ?? newKey(), name: rootName, children: [] };
    rootNode.sourceFiles = files;
    rootNode.sourceTargetFolderId = targetFolderId;

    setDirUploads((d) => (replaceKey ? d.map((n) => (n.key === replaceKey ? rootNode : n)) : [...d, rootNode]));

    createFolder(targetFolderId, rootName)
      .then((created) => {
        notifyUploadLanded(targetFolderId);
        rootNode.children = buildDirChildren(files);
        bumpDirUploads();
        rootNode.children.filter((c) => c.type === "file").forEach((c) => {
          processDirFileNode(c, created.id);
        });
        rootNode.children.filter((c) => c.type === "dir").forEach((c) => {
          createDirSubtree(c, created.id);
        });
      })
      .catch((err) => {
        rootNode.status = "error";
        rootNode.errorMessage = errorMessage(err);
        rootNode.retryParentId = targetFolderId ?? undefined;
        bumpDirUploads();
      });
  }

  function startDirectoryUpload(files: FileList | File[]) {
    const list = Array.from(files).filter((f) => (f as File & { webkitRelativePath?: string }).webkitRelativePath);
    if (list.length === 0) return;
    beginDirectoryUpload(list, currentFolderId);
  }

  // 目录树节点重试:根节点失败→整棵树重新发起一次(原地替换这一项,不新增一行);
  // 非根目录节点失败(只有并发竞态才会出现,见 §1 决策 2)→只重建这一个子树,
  // 不动已经成功的祖先。
  function retryDirNode(root: DirUploadNode, node: DirUploadNode) {
    if (node === root) {
      if (node.sourceFiles) beginDirectoryUpload(node.sourceFiles, node.sourceTargetFolderId ?? null, node.key);
      return;
    }
    if (node.retryParentId === undefined) return;
    node.status = undefined;
    node.errorMessage = undefined;
    bumpDirUploads();
    createDirSubtree(node, node.retryParentId);
  }

  function dismissAll() {
    pollTimers.current.forEach((timer) => window.clearTimeout(timer));
    pollTimers.current.clear();
    setUploads([]);
    setDirUploads([]);
  }

  return { uploads, startUploads, retryUpload, dirUploads, startDirectoryUpload, retryDirNode, dismissAll };
}
