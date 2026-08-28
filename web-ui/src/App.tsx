import { useState } from "react";
import LoginPage from "./LoginPage";
import PlaceholderHome from "./PlaceholderHome";

// 没有引入路由:本切片明确不新增路由依赖,改用本地状态切换视图
// (docs/slices/01-login.md §3 决策 8)。刷新页面会回到登录视图,是因为目前
// 还没有会话状态检测接口——这是暂时的状态,不是 bug。
type View = "login" | "home";

export default function App() {
  const [view, setView] = useState<View>("login");

  return view === "login" ? (
    <LoginPage onLoggedIn={() => setView("home")} />
  ) : (
    <PlaceholderHome onLoggedOut={() => setView("login")} />
  );
}
