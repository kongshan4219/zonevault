import { useEffect, useRef, useState, type CSSProperties } from "react";
import { useNavigate, useOutletContext } from "react-router-dom";
import { logout } from "./api";
import type { AuthOutletContext } from "./App";

// 真实实现,对应 designs/zonevault/pages/home-shell.html 确认过的网盘式布局
// (docs/slices/02-home-shell.md)。文件浏览本身(空态之外的真实列表/上传/新建
// 文件夹)还没有存储后端可接,先只做导航壳:侧栏、顶栏、用户菜单里的"登出"和
// "后台管理"是本切片唯一两个有真实功能逻辑的入口,其余按钮保持"即将开放"的
// 禁用态,不假装能用。"后台管理"从切片 02 的占位跳转换成切片 04
// (docs/slices/04-admin-console.md)的真实路由 /admin/users。

function avatarInitial(username: string): string {
  const first = Array.from(username.trim())[0] ?? "?";
  return first.toUpperCase();
}

export default function HomeShell() {
  const { username, isAdmin, onLoggedOut } = useOutletContext<AuthOutletContext>();
  const navigate = useNavigate();
  const [menuOpen, setMenuOpen] = useState(false);
  const [loggingOut, setLoggingOut] = useState(false);
  const [viewMode, setViewMode] = useState<"list" | "grid">("list");
  const menuRef = useRef<HTMLDivElement>(null);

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

  async function handleLogout() {
    setLoggingOut(true);
    try {
      await logout();
    } finally {
      onLoggedOut();
    }
  }

  function handleOpenAdmin() {
    setMenuOpen(false);
    navigate("/admin/users");
  }

  const initial = avatarInitial(username);

  return (
    <div className="shell">
      <aside className="sidebar">
        <div className="sidebar-brand">
          <div className="mark">Z</div>
          <div className="name">ZoneVault</div>
        </div>

        <button className="upload-cta" type="button" disabled title="存储后端尚未接入，即将开放">
          <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
            <path d="M12 16V4"></path>
            <polyline points="6 10 12 4 18 10"></polyline>
            <path d="M4 20h16"></path>
          </svg>
          上传
        </button>

        <nav className="side-nav" aria-label="文件导航">
          <button type="button" className="side-nav-item is-active">
            <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
              <path d="M3 7a2 2 0 0 1 2-2h4l2 2h8a2 2 0 0 1 2 2v8a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2V7z"></path>
            </svg>
            全部文件
          </button>
          <button type="button" className="side-nav-item" disabled title="将在后续切片开放">
            <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
              <circle cx="12" cy="12" r="9"></circle>
              <polyline points="12 7 12 12 16 14"></polyline>
            </svg>
            最近使用
            <span className="badge">即将开放</span>
          </button>
          <button type="button" className="side-nav-item" disabled title="将在后续切片开放">
            <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
              <polygon points="12 3 14.6 8.9 21 9.6 16.2 13.9 17.6 20.2 12 16.9 6.4 20.2 7.8 13.9 3 9.6 9.4 8.9 12 3"></polygon>
            </svg>
            收藏
            <span className="badge">即将开放</span>
          </button>
          <button type="button" className="side-nav-item" disabled title="将在后续切片开放">
            <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
              <polyline points="4 6 20 6"></polyline>
              <path d="M18 6l-1 14a2 2 0 0 1-2 2H9a2 2 0 0 1-2-2L6 6"></path>
              <path d="M9 6V4a2 2 0 0 1 2-2h2a2 2 0 0 1 2 2v2"></path>
            </svg>
            回收站
            <span className="badge">即将开放</span>
          </button>
        </nav>

        <div className="storage-meter">
          <div className="storage-bar">
            <i style={{ "--pct": "0%" } as CSSProperties} />
          </div>
          <div className="storage-text">存储用量统计 · 即将开放</div>
        </div>
      </aside>

      <div className="main">
        <header className="top-row">
          <div className="breadcrumb">
            <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
              <path d="M3 7a2 2 0 0 1 2-2h4l2 2h8a2 2 0 0 1 2 2v8a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2V7z"></path>
            </svg>
            全部文件
          </div>

          <div className="top-row-spacer"></div>

          <button className="btn btn-secondary" type="button" disabled title="存储后端尚未接入，即将开放">
            <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
              <path d="M3 7a2 2 0 0 1 2-2h4l2 2h8a2 2 0 0 1 2 2v8a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2V7z"></path>
              <line x1="12" y1="10.5" x2="12" y2="14.5"></line>
              <line x1="10" y1="12.5" x2="14" y2="12.5"></line>
            </svg>
            新建文件夹
          </button>

          <div className="view-toggle" role="group" aria-label="视图切换">
            <button
              type="button"
              className={viewMode === "list" ? "is-active" : undefined}
              title="列表视图"
              aria-pressed={viewMode === "list"}
              onClick={() => setViewMode("list")}
            >
              <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
                <line x1="8" y1="6" x2="21" y2="6"></line>
                <line x1="8" y1="12" x2="21" y2="12"></line>
                <line x1="8" y1="18" x2="21" y2="18"></line>
                <line x1="3" y1="6" x2="3.01" y2="6"></line>
                <line x1="3" y1="12" x2="3.01" y2="12"></line>
                <line x1="3" y1="18" x2="3.01" y2="18"></line>
              </svg>
            </button>
            <button
              type="button"
              className={viewMode === "grid" ? "is-active" : undefined}
              title="网格视图"
              aria-pressed={viewMode === "grid"}
              onClick={() => setViewMode("grid")}
            >
              <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
                <rect x="3" y="3" width="7" height="7"></rect>
                <rect x="14" y="3" width="7" height="7"></rect>
                <rect x="14" y="14" width="7" height="7"></rect>
                <rect x="3" y="14" width="7" height="7"></rect>
              </svg>
            </button>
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
              <button className="menu-item" type="button" role="menuitem" disabled={loggingOut} onClick={handleLogout}>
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
        </header>

        <div className="content">
          <div className="drop-zone">
            <div className="drop-icon-badge">
              <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.5" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
                <path d="M3 8v-1a2 2 0 0 1 2-2h4l2 2h8a2 2 0 0 1 2 2v9a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2V8z"></path>
              </svg>
            </div>
            <h3>这里还没有文件</h3>
            <p>文件存储功能还在实现中，暂时无法上传或浏览文件。</p>
          </div>
        </div>
      </div>
    </div>
  );
}
