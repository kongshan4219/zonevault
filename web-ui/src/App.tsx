import { useEffect, useState } from "react";
import LoginPage from "./LoginPage";
import HomeShell from "./HomeShell";
import AdminPlaceholder from "./AdminPlaceholder";
import SessionCheck from "./SessionCheck";
import { ApiError, checkSession, type LoginResult } from "./api";

// 没有引入路由:docs/slices/01-login.md §3 决策 8 定下的先例——切片 02
// (docs/slices/02-home-shell.md)、切片 03(docs/slices/03-session-restore.md)
// 都延续同样的取舍,继续用本地状态切视图。
//
// 应用启动时始终先经过 "checking":用现有 zv_session Cookie 校验一次会话
// (docs/slices/03-session-restore.md),再决定落到 home 还是 login,取代
// 切片 01/02 时期"默认渲染登录视图,刷新即登出"的临时状态。
type View = "checking" | "login" | "home" | "admin-placeholder";

interface Session {
  username: string;
  isAdmin: boolean;
}

export default function App() {
  const [view, setView] = useState<View>("checking");
  const [session, setSession] = useState<Session | null>(null);
  const [sessionCheckError, setSessionCheckError] = useState<ApiError | undefined>(undefined);

  useEffect(() => {
    let cancelled = false;
    checkSession()
      .then((result) => {
        if (cancelled) return;
        setSession({ username: result.username, isAdmin: result.isAdmin });
        setView("home");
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
        setView("login");
      });
    return () => {
      cancelled = true;
    };
  }, []);

  function handleLoggedIn(username: string, result: LoginResult) {
    setSession({ username, isAdmin: result.isAdmin });
    setView("home");
  }

  function handleLoggedOut() {
    setSession(null);
    setView("login");
  }

  if (view === "checking") {
    return <SessionCheck />;
  }

  if (view === "login" || !session) {
    return <LoginPage onLoggedIn={handleLoggedIn} initialError={sessionCheckError} />;
  }

  if (view === "admin-placeholder") {
    return <AdminPlaceholder onBack={() => setView("home")} />;
  }

  return (
    <HomeShell
      username={session.username}
      isAdmin={session.isAdmin}
      onLoggedOut={handleLoggedOut}
      onOpenAdmin={() => setView("admin-placeholder")}
    />
  );
}
