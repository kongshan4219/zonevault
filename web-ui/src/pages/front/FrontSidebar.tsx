import { useEffect, useRef, useState, type ReactNode } from "react";
import { useLocation, useNavigate, useOutletContext } from "react-router-dom";
import type { AuthOutletContext } from "../../App";
import ChangePasswordDialog from "../../components/ChangePasswordDialog";
import FailureMessages from "../../components/FailureMessages";
import { getStorageStats } from "../../api/files";

// HomeShell/TrashPage/S3CredentialsPage/S3BucketsPage 共用的侧栏外壳:品牌区、
// 上传入口(各页面内容不同,通过 uploadArea 传入)、导航、存储用量占位、用户
// 下拉。此前这四个页面各自复制一份,曾经漏掉过 storage-meter 占位块导致用户
// 区域跟着一起错位(margin-top: auto 的撑开元素少了)——按用户要求改成共用
// 组件,避免同类遗漏再次发生。登出的提交状态/错误仍然由调用方持有并传入
// (loggingOut/onLogout):错误提示要落在各页面 main 区域已有的 alertSlot 里,
// 和该页面自己的 pageAlert 合并展示,不在侧栏这一层单独另起一处提示。
// 管理后台 AdminLayout 的侧栏是另一套视觉设计(分组导航、无上传/存储用量、
// 多一个返回链接),不在这次合并范围内。

// docs/slices/44-storage-stats-and-trash-retention.md §2:和项目里另外 4 处
// (HomeShell.tsx 等)各自独立实现的 formatBytes 同一套写法,不做成共享工具
// 函数,沿用现状"不共享、各自本地实现"的惯例。
function formatBytes(n: number): string {
  const units = ["字节", "KiB", "MiB", "GiB", "TiB"];
  let v = n;
  let i = 0;
  while (v >= 1024 && i < units.length - 1) {
    v /= 1024;
    i++;
  }
  if (i === 0) return `${v} ${units[0]}`;
  const formatted = v.toFixed(1).replace(/\.0$/, "");
  return `${formatted} ${units[i]}`;
}

function avatarInitial(username: string): string {
  const first = Array.from(username.trim())[0] ?? "?";
  return first.toUpperCase();
}

function FolderIcon() {
  return (
    <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
      <path d="M3 7a2 2 0 0 1 2-2h4l2 2h8a2 2 0 0 1 2 2v8a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2V7z"></path>
    </svg>
  );
}

function TrashIcon() {
  return (
    <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
      <polyline points="4 6 20 6"></polyline>
      <path d="M18 6l-1 14a2 2 0 0 1-2 2H9a2 2 0 0 1-2-2L6 6"></path>
      <path d="M9 6V4a2 2 0 0 1 2-2h2a2 2 0 0 1 2 2v2"></path>
    </svg>
  );
}

function KeyIcon() {
  return (
    <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
      <circle cx="7.5" cy="15.5" r="4.5"></circle>
      <path d="M11 12l9-9"></path>
      <path d="M15 8l3 3"></path>
      <path d="M18 5l3 3"></path>
    </svg>
  );
}

function BucketIcon() {
  return (
    <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
      <path d="M5 8h14l-1.4 11.2a2 2 0 0 1-2 1.8H8.4a2 2 0 0 1-2-1.8L5 8z"></path>
      <path d="M8 8a4 4 0 0 1 8 0"></path>
    </svg>
  );
}

function SyncIcon() {
  return (
    <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
      <path d="M21 12a9 9 0 1 1-3-6.7"></path>
      <polyline points="21 3 21 9 15 9"></polyline>
    </svg>
  );
}

export default function FrontSidebar({
  uploadArea,
  onHomeClick,
  loggingOut,
  onLogout,
}: {
  // 上传入口的内容:HomeShell 传入真正可用的上传按钮+下拉+隐藏 input,其它
  // 页面传入一个禁用态按钮(各自的提示文案不同,不在这里统一)。
  uploadArea: ReactNode;
  // "全部文件"入口的点击行为:HomeShell 已经在 / 上,点击应该重置本地面包屑
  // 而不是重新 navigate("/")(同路径的 navigate 不会触发它内部状态重置);
  // 其它页面留空,走默认的 navigate("/")。
  onHomeClick?: () => void;
  loggingOut: boolean;
  onLogout: () => void;
}) {
  const { username, isAdmin } = useOutletContext<AuthOutletContext>();
  const navigate = useNavigate();
  const location = useLocation();
  const [menuOpen, setMenuOpen] = useState(false);
  const [changePasswordOpen, setChangePasswordOpen] = useState(false);
  const menuRef = useRef<HTMLDivElement>(null);

  // docs/slices/44-storage-stats-and-trash-retention.md §3:usedBytes 为
  // null 期间保留占位文案;请求失败静默保留占位文案,不打断使用(这是装饰性
  // 统计展示,不是关键路径)。FrontSidebar 被四个页面各自独立渲染,不是共享
  // 的路由级 layout,切换页面即重新挂载、重新拉取一次,足够新鲜。
  const [usedBytes, setUsedBytes] = useState<number | null>(null);
  useEffect(() => {
    getStorageStats()
      .then((res) => setUsedBytes(res.usedBytes))
      .catch(() => {});
  }, []);

  useEffect(() => {
    function onDocClick(e: MouseEvent) {
      if (menuRef.current && !menuRef.current.contains(e.target as Node)) {
        setMenuOpen(false);
      }
    }
    function onKeyDown(e: KeyboardEvent) {
      if (e.key === "Escape") setMenuOpen(false);
    }
    document.addEventListener("click", onDocClick);
    document.addEventListener("keydown", onKeyDown);
    return () => {
      document.removeEventListener("click", onDocClick);
      document.removeEventListener("keydown", onKeyDown);
    };
  }, []);

  function handleOpenAdmin() {
    setMenuOpen(false);
    navigate("/admin");
  }

  function handleOpenChangePassword() {
    setMenuOpen(false);
    setChangePasswordOpen(true);
  }

  const initial = avatarInitial(username);
  const path = location.pathname;

  return (
    <aside className="sidebar">
      <div className="sidebar-brand">
        <div className="mark">Z</div>
        <div className="name">ZoneVault</div>
        <FailureMessages />
      </div>

      <div className="upload-menu">{uploadArea}</div>

      <nav className="side-nav" aria-label="文件导航">
        <button
          type="button"
          className={"side-nav-item" + (path === "/" ? " is-active" : "")}
          onClick={onHomeClick ?? (() => navigate("/"))}
        >
          <FolderIcon />
          全部文件
        </button>
        <button
          type="button"
          className={"side-nav-item" + (path === "/trash" ? " is-active" : "")}
          onClick={() => navigate("/trash")}
        >
          <TrashIcon />
          回收站
        </button>
        <div className="side-nav-group">
          <div className="side-nav-label">S3</div>
          <button
            type="button"
            className={"side-nav-item" + (path === "/s3-credentials" ? " is-active" : "")}
            onClick={() => navigate("/s3-credentials")}
          >
            <KeyIcon />
            访问密钥
          </button>
          <button
            type="button"
            className={"side-nav-item" + (path === "/s3-buckets" ? " is-active" : "")}
            onClick={() => navigate("/s3-buckets")}
          >
            <BucketIcon />
            存储桶
          </button>
          <button
            type="button"
            className={"side-nav-item" + (path === "/s3-sync" ? " is-active" : "")}
            onClick={() => navigate("/s3-sync")}
          >
            <SyncIcon />
            同步
          </button>
        </div>
      </nav>

      <div className="storage-meter">
        <div className="storage-text">{usedBytes === null ? "存储用量统计…" : `已使用 ${formatBytes(usedBytes)}`}</div>
      </div>

      <div className="user-menu" ref={menuRef}>
        <button
          className={"user-trigger" + (menuOpen ? " is-open" : "")}
          type="button"
          aria-haspopup="true"
          aria-expanded={menuOpen}
          onClick={(e) => {
            e.stopPropagation();
            setMenuOpen((v) => !v);
          }}
        >
          <span className="avatar">{initial}</span>
          <span className="username">{username}</span>
          <svg className="chevron" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
            <polyline points="6 9 12 15 18 9"></polyline>
          </svg>
        </button>

        <div className={"user-dropdown" + (menuOpen ? " is-open" : "")} role="menu">
          <div className="dropdown-header">
            <span className="avatar" aria-hidden="true">{initial}</span>
            <div>
              <div className="dropdown-username">{username}</div>
              <div className="dropdown-role">{isAdmin ? "管理员" : "普通用户"}</div>
            </div>
          </div>
          {isAdmin && (
            <>
              <div className="menu-divider"></div>
              <button className="menu-item" type="button" role="menuitem" onClick={handleOpenAdmin}>
                <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
                  <circle cx="12" cy="12" r="3"></circle>
                  <path d="M19.4 15a1.65 1.65 0 0 0 .33 1.82l.06.06a2 2 0 1 1-2.83 2.83l-.06-.06a1.65 1.65 0 0 0-1.82-.33 1.65 1.65 0 0 0-1 1.51V21a2 2 0 0 1-4 0v-.09A1.65 1.65 0 0 0 9 19.4a1.65 1.65 0 0 0-1.82.33l-.06.06a2 2 0 1 1-2.83-2.83l.06-.06a1.65 1.65 0 0 0 .33-1.82 1.65 1.65 0 0 0-1.51-1H3a2 2 0 0 1 0-4h.09A1.65 1.65 0 0 0 4.6 9a1.65 1.65 0 0 0-.33-1.82l-.06-.06a2 2 0 1 1 2.83-2.83l.06.06a1.65 1.65 0 0 0 1.82.33H9a1.65 1.65 0 0 0 1-1.51V3a2 2 0 0 1 4 0v.09a1.65 1.65 0 0 0 1 1.51 1.65 1.65 0 0 0 1.82-.33l.06-.06a2 2 0 1 1 2.83 2.83l-.06.06a1.65 1.65 0 0 0-.33 1.82V9a1.65 1.65 0 0 0 1.51 1H21a2 2 0 0 1 0 4h-.09a1.65 1.65 0 0 0-1.51 1z"></path>
                </svg>
                后台管理
              </button>
            </>
          )}
          <div className="menu-divider"></div>
          <button className="menu-item" type="button" role="menuitem" onClick={handleOpenChangePassword}>
            <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
              <rect x="5" y="11" width="14" height="9" rx="2"></rect>
              <path d="M8 11V7a4 4 0 0 1 8 0v4"></path>
            </svg>
            修改密码
          </button>
          <div className="menu-divider"></div>
          <button className="menu-item" type="button" role="menuitem" disabled={loggingOut} onClick={onLogout}>
            <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
              <path d="M9 21H5a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h4"></path>
              <polyline points="16 17 21 12 16 7"></polyline>
              <line x1="21" y1="12" x2="9" y2="12"></line>
            </svg>
            {loggingOut ? (
              <>
                <span className="spinner" aria-hidden="true" />
                登出中…
              </>
            ) : (
              "登出"
            )}
          </button>
        </div>
      </div>

      {changePasswordOpen && <ChangePasswordDialog onClose={() => setChangePasswordOpen(false)} />}
    </aside>
  );
}
