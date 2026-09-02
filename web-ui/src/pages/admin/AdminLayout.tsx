import { useEffect, useRef, useState } from "react";
import { NavLink, Navigate, Outlet, useLocation, useNavigate, useOutletContext } from "react-router-dom";
import { logout } from "../../api/auth";
import type { AuthOutletContext } from "../../App";

// 后台管理外壳(docs/slices/04-admin-console.md §2),对应
// designs/zonevault/pages/admin-console.html 确认过的布局:骨架借鉴
// smr-manager 的 AdminLayout(分组侧栏 + 定高顶栏),颜色/字体全部沿用
// ZoneVault 现有 token;用户下拉直接复用 HomeShell 已确认的结构。

function avatarInitial(username: string): string {
  const first = Array.from(username.trim())[0] ?? "?";
  return first.toUpperCase();
}

const SECTION_TITLES: Record<string, string> = {
  overview: "看板",
  users: "用户管理",
  devices: "设备与 Zone",
};

export default function AdminLayout() {
  const auth = useOutletContext<AuthOutletContext>();
  const navigate = useNavigate();
  const location = useLocation();
  const [menuOpen, setMenuOpen] = useState(false);
  const [loggingOut, setLoggingOut] = useState(false);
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
      auth.onLoggedOut();
    }
  }

  // 非管理员直接改地址栏访问 /admin/* 时退回首页;真正的权限边界在服务端
  // (每个 /api/v1/admin/* 接口都独立校验 is_admin,见
  // docs/slices/04-admin-console.md §5),这里只是避免非管理员看到一个
  // 请求全部失败的空后台。
  if (!auth.isAdmin) {
    return <Navigate to="/" replace />;
  }

  const section = location.pathname.startsWith("/admin/devices")
    ? "devices"
    : location.pathname.startsWith("/admin/users")
      ? "users"
      : "overview";
  const initial = avatarInitial(auth.username);

  function navItemClass({ isActive }: { isActive: boolean }) {
    return "nav-item" + (isActive ? " is-active" : "");
  }

  return (
    <div className="admin-shell">
      <aside className="admin-sidebar">
        <div className="admin-brand">
          <div className="mark">Z</div>
          <div className="names">
            <div className="name">ZoneVault</div>
            <div className="sub">管理控制台</div>
          </div>
        </div>

        <nav aria-label="后台导航">
          <div className="nav-group">
            <div className="nav-label">总览</div>
            <NavLink to="/admin" end className={navItemClass}>
              <span className="nav-accent"></span>
              <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
                <rect x="3.5" y="3.5" width="7" height="9" rx="1.6"></rect>
                <rect x="13.5" y="3.5" width="7" height="5" rx="1.6"></rect>
                <rect x="13.5" y="11.5" width="7" height="9" rx="1.6"></rect>
                <rect x="3.5" y="15.5" width="7" height="5" rx="1.6"></rect>
              </svg>
              看板
            </NavLink>
          </div>
          <div className="nav-group">
            <div className="nav-label">身份</div>
            <NavLink to="/admin/users" className={navItemClass}>
              <span className="nav-accent"></span>
              <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
                <circle cx="12" cy="8" r="3.2"></circle>
                <path d="M5 20c0-3.9 3.1-7 7-7s7 3.1 7 7"></path>
              </svg>
              用户管理
            </NavLink>
          </div>
          <div className="nav-group">
            <div className="nav-label">存储</div>
            <NavLink to="/admin/devices" className={navItemClass}>
              <span className="nav-accent"></span>
              <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
                <ellipse cx="12" cy="6" rx="8" ry="3"></ellipse>
                <path d="M4 6v6c0 1.66 3.58 3 8 3s8-1.34 8-3V6"></path>
                <path d="M4 12v6c0 1.66 3.58 3 8 3s8-1.34 8-3v-6"></path>
              </svg>
              设备与 Zone
            </NavLink>
          </div>
        </nav>

        <div className="sidebar-foot">
          <button type="button" className="back-link" onClick={() => navigate("/")}>
            <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
              <line x1="19" y1="12" x2="5" y2="12"></line>
              <polyline points="12 19 5 12 12 5"></polyline>
            </svg>
            返回我的文件
          </button>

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
              <span className="username">{auth.username}</span>
              <svg className="chevron" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
                <polyline points="6 9 12 15 18 9"></polyline>
              </svg>
            </button>

            <div className={"user-dropdown" + (menuOpen ? " is-open" : "")} role="menu">
              <div className="dropdown-header">
                <span className="avatar" aria-hidden="true">{initial}</span>
                <div>
                  <div className="dropdown-username">{auth.username}</div>
                  <div className="dropdown-role">管理员</div>
                </div>
              </div>
              <div className="menu-divider"></div>
              <button
                className="menu-item"
                type="button"
                role="menuitem"
                onClick={() => {
                  setMenuOpen(false);
                  navigate("/");
                }}
              >
                <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
                  <line x1="19" y1="12" x2="5" y2="12"></line>
                  <polyline points="12 19 5 12 12 5"></polyline>
                </svg>
                返回我的文件
              </button>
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
        </div>
      </aside>

      <div className="admin-main">
        <header className="admin-topbar">
          <div className="title">{SECTION_TITLES[section]}</div>
          <div className="admin-topbar-spacer"></div>
        </header>

        <main className="admin-content">
          <Outlet context={auth} />
        </main>
      </div>
    </div>
  );
}
