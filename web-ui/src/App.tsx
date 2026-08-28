import { useState } from "react";
import LoginPage from "./LoginPage";
import HomeShell from "./HomeShell";
import AdminPlaceholder from "./AdminPlaceholder";
import type { LoginResult } from "./api";

// 没有引入路由:docs/slices/01-login.md §3 决策 8 定下的先例——切片 02
// (docs/slices/02-home-shell.md)延续同样的取舍,继续用本地状态切视图。
// 刷新页面会回到登录视图,是因为目前还没有会话状态检测接口,这是暂时的状态。
type View = "login" | "home" | "admin-placeholder";

interface Session {
  username: string;
  isAdmin: boolean;
}

export default function App() {
  const [view, setView] = useState<View>("login");
  const [session, setSession] = useState<Session | null>(null);

  function handleLoggedIn(username: string, result: LoginResult) {
    setSession({ username, isAdmin: result.isAdmin });
    setView("home");
  }

  function handleLoggedOut() {
    setSession(null);
    setView("login");
  }

  if (view === "login" || !session) {
    return <LoginPage onLoggedIn={handleLoggedIn} />;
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
