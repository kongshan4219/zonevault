import { useEffect, useState } from "react";
import { Link, useParams } from "react-router-dom";
import { fetchSharedFolder, sharedFileHref, sharedFolderPagePath, type SharedFolderListing } from "../../api/publicShare";

// 无认证的目录分享浏览页(docs/slices/34-folder-share-links.md §3.4)，对应
// designs/zonevault/pages/public/shared-folder.html 原型。不复用 HomeShell
// 那套鉴权后外壳——没有登录态、没有上传/多选/重命名/删除等任何写操作入口，
// 只有品牌头 + 面包屑 + 列表 + 每个文件一个"下载"链接。当前路径完全从 URL
// 的 * 通配段现算，不单独维护一份"当前目录"状态，浏览器前进/后退、直接
// 分享某个子路径的深链接都天然可用。

type LoadState = "loading" | "loaded" | "error";

function FolderIcon() {
  return (
    <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
      <path d="M3 7a2 2 0 0 1 2-2h4l2 2h8a2 2 0 0 1 2 2v8a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2V7z"></path>
    </svg>
  );
}

function FileIcon() {
  return (
    <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
      <path d="M14 3H7a2 2 0 0 0-2 2v14a2 2 0 0 0 2 2h10a2 2 0 0 0 2-2V8z"></path>
      <polyline points="14 3 14 8 19 8"></polyline>
    </svg>
  );
}

function formatBytes(n: number): string {
  const units = ["字节", "KiB", "MiB", "GiB", "TiB"];
  let v = n;
  let i = 0;
  while (v >= 1024 && i < units.length - 1) {
    v /= 1024;
    i++;
  }
  if (i === 0) return `${v} ${units[0]}`;
  return `${v.toFixed(1).replace(/\.0$/, "")} ${units[i]}`;
}

function pad2(n: number): string {
  return String(n).padStart(2, "0");
}

function formatDateTime(iso: string): string {
  const d = new Date(iso);
  return `${d.getFullYear()}-${pad2(d.getMonth() + 1)}-${pad2(d.getDate())} ${pad2(d.getHours())}:${pad2(d.getMinutes())}`;
}

export default function SharedFolderPage() {
  const params = useParams();
  const token = params.token ?? "";
  const rawPath = params["*"] ?? "";
  const segments = rawPath ? rawPath.split("/").filter(Boolean) : [];

  const [state, setState] = useState<LoadState>("loading");
  const [listing, setListing] = useState<SharedFolderListing | null>(null);
  const [errorText, setErrorText] = useState("");

  useEffect(() => {
    let cancelled = false;
    setState("loading");
    fetchSharedFolder(token, segments)
      .then((result) => {
        if (cancelled) return;
        setListing(result);
        setState("loaded");
      })
      .catch((err: unknown) => {
        if (cancelled) return;
        setErrorText(err instanceof Error ? err.message : "这个分享链接不存在、已经过期，或者分享的文件夹已经被删除。");
        setState("error");
      });
    return () => {
      cancelled = true;
    };
    // segments 是从 rawPath 现算的新数组，用 rawPath 本身做依赖，避免每次
    // 渲染都因为数组引用变化而重新请求。
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [token, rawPath]);

  const items = listing?.items ?? [];
  const title = listing?.name ?? (segments.length > 0 ? segments[segments.length - 1] : "");

  return (
    <div className="shared-page">
      <header className="shared-header">
        <div className="brand-row">
          <div className="brand-mark">Z</div>
          <div className="brand-text">
            <h1>ZoneVault</h1>
            <p>分享的文件夹 · 只读浏览，无需登录</p>
          </div>
        </div>
      </header>

      {state === "error" ? (
        <div className="shared-panel">
          <div className="shared-invalid">
            <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
              <circle cx="12" cy="12" r="9"></circle>
              <line x1="12" y1="8" x2="12" y2="13"></line>
              <line x1="12" y1="16" x2="12.01" y2="16"></line>
            </svg>
            <h3>链接不可用</h3>
            <p>{errorText}</p>
          </div>
        </div>
      ) : state === "loading" ? (
        <div className="shared-panel">
          <div className="shared-loading">
            <span className="spinner"></span>
            <p>正在加载…</p>
          </div>
        </div>
      ) : (
        <div className="shared-panel">
          <div className="shared-panel-head">
            <div className="shared-title-row">
              <FolderIcon />
              <h2>{title}</h2>
            </div>
            {segments.length > 0 && listing && (
              <div className="breadcrumb">
                <Link className="crumb" to={sharedFolderPagePath(token, [])}>
                  {listing.rootName}
                </Link>
                {segments.map((seg, idx) => {
                  const isLast = idx === segments.length - 1;
                  return (
                    <span key={idx} style={{ display: "contents" }}>
                      <span className="crumb-sep">/</span>
                      {isLast ? (
                        <span className="crumb is-current">{seg}</span>
                      ) : (
                        <Link className="crumb" to={sharedFolderPagePath(token, segments.slice(0, idx + 1))}>
                          {seg}
                        </Link>
                      )}
                    </span>
                  );
                })}
              </div>
            )}
          </div>

          {items.length === 0 ? (
            <div className="shared-empty">
              <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
                <path d="M3 8v-1a2 2 0 0 1 2-2h4l2 2h8a2 2 0 0 1 2 2v9a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2V8z"></path>
              </svg>
              <h3>这个文件夹是空的</h3>
              <p>分享这条链接的人还没有往这个文件夹里放东西。</p>
            </div>
          ) : (
            <div className="data-table-wrap">
              <table className="data-table">
                <thead>
                  <tr>
                    <th>名称</th>
                    <th>大小</th>
                    <th>修改时间</th>
                    <th className="align-right">操作</th>
                  </tr>
                </thead>
                <tbody>
                  {items.map((item) => {
                    const isFolder = item.type === "folder";
                    const childSegments = [...segments, item.name];
                    return (
                      <tr key={item.name}>
                        <td>
                          {isFolder ? (
                            <Link className="entry-name is-folder" to={sharedFolderPagePath(token, childSegments)}>
                              <FolderIcon />
                              <span>{item.name}</span>
                            </Link>
                          ) : (
                            <span className="entry-name">
                              <FileIcon />
                              <span>{item.name}</span>
                            </span>
                          )}
                        </td>
                        <td className="muted-cell">{isFolder ? "—" : formatBytes(item.sizeBytes ?? 0)}</td>
                        <td className="muted-cell">{isFolder ? "—" : item.modifiedAt ? formatDateTime(item.modifiedAt) : "—"}</td>
                        <td className="align-right">
                          {!isFolder && (
                            <a className="op-btn" href={sharedFileHref(token, childSegments)}>
                              下载
                            </a>
                          )}
                        </td>
                      </tr>
                    );
                  })}
                </tbody>
              </table>
            </div>
          )}
        </div>
      )}

      <p className="shared-footnote">由 ZoneVault 用户分享 · 只读浏览，不能在这里登录或管理文件</p>
    </div>
  );
}
