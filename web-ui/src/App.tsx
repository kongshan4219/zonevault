import { useEffect, useState } from "react";
import { BrowserRouter, Navigate, Outlet, Routes, Route } from "react-router-dom";
import LoginPage from "./pages/LoginPage";
import HomeShell from "./pages/front/HomeShell";
import TrashPage from "./pages/front/TrashPage";
import S3CredentialsPage from "./pages/front/S3CredentialsPage";
import S3BucketsPage from "./pages/front/S3BucketsPage";
import S3SyncPage from "./pages/front/S3SyncPage";
import AdminLayout from "./pages/admin/AdminLayout";
import AdminDashboardPage from "./pages/admin/AdminDashboardPage";
import UserManagementPage from "./pages/admin/UserManagementPage";
import DeviceManagementPage from "./pages/admin/DeviceManagementPage";
import SharedFolderPage from "./pages/public/SharedFolder";
import SessionCheck from "./components/SessionCheck";
import ForcedChangePassword from "./components/ForcedChangePassword";
import { ApiError } from "./api/client";
import { checkSession, type LoginResult } from "./api/auth";

// 切片 04(docs/slices/04-admin-console.md §1 决策 3)引入了 react-router-dom,
// 推翻了 docs/slices/01-login.md §3 决策 8 / docs/slices/02-home-shell.md §3
// 决策 1"不引入路由库"的先例——后台会有多个子页面,继续用本地 state 切视图
// 不再够用。会话校验("checking")仍然是挂载路由之前的独立前置步骤,和之前
// 一样。

export interface Session {
  username: string;
  isAdmin: boolean;
  isSuperAdmin: boolean;
  // mustChangePassword(docs/slices/19-web-change-password.md §3)为 true 时,
  // App 不挂载 <BrowserRouter> 的路由树,直接渲染强制改密全屏页——和下面
  // "未登录 → 渲染 LoginPage"是同一层级的分支,不是某个路由下的子页面。
  mustChangePassword: boolean;
}

// AuthOutletContext 是登录后受保护路由树共享的会话信息,通过 <Outlet
// context={...}> 逐层往下传,子页面用 useOutletContext<AuthOutletContext>()
// 读取,不用一层层手动传 props。
export interface AuthOutletContext {
  username: string;
  isAdmin: boolean;
  isSuperAdmin: boolean;
  onLoggedOut: () => void;
}

// isSharedRoute 判断当前地址是不是无认证的目录分享浏览页(docs/slices/
// 34-folder-share-links.md §3.4)。这条路由是访问者打开分享链接时的入口,
// 不该等这里的会话校验跑完才渲染——和下面 mustChangePassword 那条注释说的
// "同一层级的分支"是一回事:发现是这条路由就直接跳过 checkSession()，不占
// 一次多余的 /api/v1/auth/session 请求，也不会先闪一下会话校验的加载态。
function isSharedRoute(): boolean {
  return window.location.pathname.startsWith("/shared/");
}

export default function App() {
  const sharedRoute = isSharedRoute();
  const [checking, setChecking] = useState(!sharedRoute);
  const [session, setSession] = useState<Session | null>(null);
  const [sessionCheckError, setSessionCheckError] = useState<ApiError | undefined>(undefined);

  useEffect(() => {
    if (sharedRoute) return;
    let cancelled = false;
    checkSession()
      .then((result) => {
        if (cancelled) return;
        setSession({
          username: result.username,
          isAdmin: result.isAdmin,
          isSuperAdmin: result.isSuperAdmin,
          mustChangePassword: result.mustChangePassword,
        });
      })
      .catch((err: unknown) => {
        if (cancelled) return;
        const apiErr = err instanceof ApiError ? err : new ApiError("NETWORK", "无法连接到服务器，请检查网络后重试。");
        // NOT_AUTHENTICATED(没有会话)是预期状态,不算错误,登录页保持空态;
        // 其它情况(网络错误等)带着提示落到登录页,见 LoginPage 的
        // initialError。
        if (apiErr.code !== "NOT_AUTHENTICATED") {
          setSessionCheckError(apiErr);
        }
      })
      .finally(() => {
        if (!cancelled) setChecking(false);
      });
    return () => {
      cancelled = true;
    };
  }, []);

  function handleLoggedIn(username: string, result: LoginResult) {
    setSession({ username, isAdmin: result.isAdmin, isSuperAdmin: result.isSuperAdmin, mustChangePassword: result.mustChangePassword });
  }

  function handleLoggedOut() {
    setSession(null);
  }

  // 改密成功后本地把 mustChangePassword 直接置为 false,不重新拉取
  // /api/v1/auth/session(docs/slices/19-web-change-password.md §3)。
  function handlePasswordChanged() {
    setSession((s) => (s ? { ...s, mustChangePassword: false } : s));
  }

  if (sharedRoute) {
    return (
      <BrowserRouter>
        <Routes>
          <Route path="/shared/:token/*" element={<SharedFolderPage />} />
        </Routes>
      </BrowserRouter>
    );
  }

  if (checking) {
    return <SessionCheck />;
  }

  if (session?.mustChangePassword) {
    return <ForcedChangePassword onChanged={handlePasswordChanged} onLoggedOut={handleLoggedOut} />;
  }

  const authContext: AuthOutletContext | null = session
    ? {
        username: session.username,
        isAdmin: session.isAdmin,
        isSuperAdmin: session.isSuperAdmin,
        onLoggedOut: handleLoggedOut,
      }
    : null;

  return (
    <BrowserRouter>
      <Routes>
        <Route
          path="/login"
          element={
            session ? (
              <Navigate to="/" replace />
            ) : (
              <LoginPage onLoggedIn={handleLoggedIn} initialError={sessionCheckError} />
            )
          }
        />
        <Route element={authContext ? <Outlet context={authContext} /> : <Navigate to="/login" replace />}>
          <Route path="/" element={<HomeShell />} />
          <Route path="/trash" element={<TrashPage />} />
          <Route path="/s3-credentials" element={<S3CredentialsPage />} />
          <Route path="/s3-buckets" element={<S3BucketsPage />} />
          <Route path="/s3-sync" element={<S3SyncPage />} />
          <Route path="/admin" element={<AdminLayout />}>
            <Route index element={<AdminDashboardPage />} />
            <Route path="users" element={<UserManagementPage />} />
            <Route path="devices" element={<DeviceManagementPage />} />
          </Route>
        </Route>
        <Route path="*" element={<Navigate to="/" replace />} />
      </Routes>
    </BrowserRouter>
  );
}
